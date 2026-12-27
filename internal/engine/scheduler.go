package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/heruujoko/mobius-strip/internal/bus"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/store"
)

const (
	defaultLoopChannelBuffer = 256
	deadLetterTimeout        = 2 * time.Second
)

// WakeBatch carries the debounced or immediate trigger events for a manager wake.
type WakeBatch struct {
	Loop        domain.LoopKind `json:"loop"`
	Reason      string          `json:"reason"`
	Events      []domain.Event  `json:"events"`
	TriggeredAt time.Time       `json:"triggered_at"`
}

// WakeHandler handles a scheduled wake batch for the Outer or Inner Loop Manager.
type WakeHandler func(ctx context.Context, batch WakeBatch) error

// SchedulerConfig configures a LoopScheduler instance.
type SchedulerConfig struct {
	Broker          *bus.Broker
	Store           *store.Store
	Debounce        time.Duration
	MaxWakesPerHour int
	StartSeq        int64
	OuterHandler    WakeHandler
	InnerHandler    WakeHandler
	NowFunc         func() time.Time
}

// LoopScheduler subscribes to bus events and schedules debounced, circuit-broken
// wakes for the Outer and Inner Loop Managers.
type LoopScheduler struct {
	broker          *bus.Broker
	store           *store.Store
	debounce        time.Duration
	maxWakesPerHour int
	startSeq        int64
	outerHandler    WakeHandler
	innerHandler    WakeHandler

	mu      sync.Mutex
	nowFn   func() time.Time
	running bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

type triggerItem struct {
	event     domain.Event
	reason    string
	immediate bool
}

func NewLoopScheduler(cfg SchedulerConfig) *LoopScheduler {
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &LoopScheduler{
		broker:          cfg.Broker,
		store:           cfg.Store,
		debounce:        cfg.Debounce,
		maxWakesPerHour: cfg.MaxWakesPerHour,
		startSeq:        cfg.StartSeq,
		outerHandler:    cfg.OuterHandler,
		innerHandler:    cfg.InnerHandler,
		nowFn:           nowFn,
	}
}

func (s *LoopScheduler) SetNowFunc(fn func() time.Time) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	s.nowFn = fn
	s.mu.Unlock()
}

func (s *LoopScheduler) Start(ctx context.Context) error {
	if s.broker == nil {
		return errors.New("loop scheduler requires non-nil broker")
	}

	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return errors.New("loop scheduler already started")
	}
	runCtx, cancel := context.WithCancel(ctx)
	subCh, err := s.broker.Subscribe(runCtx, s.startSeq)
	if err != nil {
		cancel()
		s.mu.Unlock()
		return err
	}
	s.running = true
	s.cancel = cancel

	outerCh := make(chan triggerItem, defaultLoopChannelBuffer)
	innerCh := make(chan triggerItem, defaultLoopChannelBuffer)

	s.wg.Add(3)
	go s.runRouter(runCtx, subCh, outerCh, innerCh)
	go s.runLoop(runCtx, domain.LoopOuter, outerCh, s.outerHandler)
	go s.runLoop(runCtx, domain.LoopInner, innerCh, s.innerHandler)
	s.mu.Unlock()

	return nil
}

func (s *LoopScheduler) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	running := s.running
	s.mu.Unlock()

	if !running {
		return
	}
	if cancel != nil {
		cancel()
	}
	s.wg.Wait()

	s.mu.Lock()
	s.running = false
	s.cancel = nil
	s.mu.Unlock()
}

func (s *LoopScheduler) runRouter(ctx context.Context, subCh <-chan domain.Event, outerCh, innerCh chan<- triggerItem) {
	defer s.wg.Done()
	defer close(outerCh)
	defer close(innerCh)

	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-subCh:
			if !ok {
				return
			}
			loop, reason, immediate, match := classifyTriggerEvent(ev)
			if !match {
				continue
			}
			item := triggerItem{
				event:     ev,
				reason:    reason,
				immediate: immediate,
			}
			var target chan<- triggerItem
			if loop == domain.LoopOuter {
				target = outerCh
			} else {
				target = innerCh
			}
			select {
			case target <- item:
			case <-ctx.Done():
				return
			}
		}
	}
}

func (s *LoopScheduler) runLoop(ctx context.Context, loop domain.LoopKind, inCh <-chan triggerItem, handler WakeHandler) {
	defer s.wg.Done()

	var (
		pending       []domain.Event
		pendingReason string
		timer         *time.Timer
		timerC        <-chan time.Time
		wakes         []time.Time
		circuitOpen   bool
	)

	stopTimer := func() {
		if timer == nil {
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer = nil
		timerC = nil
	}
	defer stopTimer()

	flush := func() {
		stopTimer()
		if len(pending) == 0 {
			return
		}
		events := pending
		reason := pendingReason
		pending = nil
		pendingReason = ""
		s.dispatchBatch(ctx, loop, reason, events, handler, &wakes, &circuitOpen)
	}

	for {
		select {
		case <-ctx.Done():
			return
		case item, ok := <-inCh:
			if !ok {
				return
			}
			pending = append(pending, item.event)
			if pendingReason == "" || item.immediate {
				pendingReason = item.reason
			}
			if item.immediate || s.debounce <= 0 {
				flush()
				continue
			}
			if timer == nil {
				timer = time.NewTimer(s.debounce)
				timerC = timer.C
			}
		case <-timerC:
			timer = nil
			timerC = nil
			flush()
		}
	}
}

func (s *LoopScheduler) dispatchBatch(
	ctx context.Context,
	loop domain.LoopKind,
	reason string,
	events []domain.Event,
	handler WakeHandler,
	wakes *[]time.Time,
	circuitOpen *bool,
) {
	now := s.now()
	cutoff := now.Add(-time.Hour)
	kept := (*wakes)[:0]
	for _, ts := range *wakes {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	*wakes = kept

	if s.maxWakesPerHour > 0 && len(*wakes) >= s.maxWakesPerHour {
		if !*circuitOpen {
			*circuitOpen = true
			s.publishCircuitOpen(ctx, loop, reason, len(*wakes), len(events), now)
		}
		return
	}

	*circuitOpen = false
	*wakes = append(*wakes, now)

	if handler == nil {
		return
	}

	batch := WakeBatch{
		Loop:        loop,
		Reason:      reason,
		Events:      events,
		TriggeredAt: now,
	}
	if err := handler(ctx, batch); err != nil {
		s.recordWakeDeadLetter(ctx, batch, err)
	}
}

func (s *LoopScheduler) publishCircuitOpen(
	ctx context.Context,
	loop domain.LoopKind,
	reason string,
	wakesInWindow int,
	suppressedEvents int,
	now time.Time,
) {
	if s.broker == nil {
		return
	}
	payload, err := json.Marshal(map[string]any{
		"loop":              loop,
		"reason":            reason,
		"max_wakes_per_hour": s.maxWakesPerHour,
		"wakes_in_window":   wakesInWindow,
		"suppressed_events": suppressedEvents,
	})
	if err != nil {
		payload = json.RawMessage(`{}`)
	}
	pubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deadLetterTimeout)
	defer cancel()
	_, _ = s.broker.Publish(pubCtx, domain.Event{
		Topic:         "bus.system",
		Type:          "scheduler.circuit_open",
		ActorID:       "loop_scheduler",
		CorrelationID: string(loop),
		Payload:       payload,
		CreatedAt:     now,
	})
}

func (s *LoopScheduler) recordWakeDeadLetter(ctx context.Context, batch WakeBatch, cause error) {
	if s.store == nil {
		return
	}
	seqs := make([]int64, 0, len(batch.Events))
	for _, ev := range batch.Events {
		seqs = append(seqs, ev.Seq)
	}
	raw, err := json.Marshal(map[string]any{
		"loop":         batch.Loop,
		"reason":       batch.Reason,
		"event_count":  len(batch.Events),
		"event_seqs":   seqs,
		"triggered_at": batch.TriggeredAt,
	})
	if err != nil {
		raw = json.RawMessage(`{}`)
	}
	dlCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deadLetterTimeout)
	defer cancel()
	_ = s.store.InsertDeadLetter(dlCtx, domain.DeadLetter{
		ID:        newID("dl"),
		Kind:      "manager_wake",
		Payload:   raw,
		LastError: cause.Error(),
		Attempts:  1,
		CreatedAt: s.now(),
	})
}

func (s *LoopScheduler) now() time.Time {
	s.mu.Lock()
	fn := s.nowFn
	s.mu.Unlock()
	if fn != nil {
		return fn().UTC()
	}
	return time.Now().UTC()
}

func classifyTriggerEvent(ev domain.Event) (domain.LoopKind, string, bool, bool) {
	switch ev.Topic {
	case "outer.signal":
		if ev.Type != "signal.ingested" {
			return "", "", false, false
		}
		if isCriticalSignalPayload(ev.Payload) {
			return domain.LoopOuter, "signal.ingested:critical", true, true
		}
		return domain.LoopOuter, "signal.ingested", false, true

	case "bus.delivery":
		if ev.Type == "delivery.out" {
			return domain.LoopOuter, "delivery.out", false, true
		}

	case "bus.gate":
		if ev.Type == "gate.info_requested" {
			return domain.LoopOuter, "gate.info_requested", true, true
		}

	case "inner.work_item":
		if ev.Type == "work_item.promoted" {
			return domain.LoopInner, "work_item.promoted", false, true
		}

	case "inner.task":
		switch ev.Type {
		case "task.merged", "task.blocked", "task.failed", "task.preempted", "task.ready":
			return domain.LoopInner, ev.Type, false, true
		}

	case "bus.conflict":
		reason := ev.Type
		if reason == "" {
			reason = "conflict"
		}
		return domain.LoopInner, reason, true, true

	case "bus.arsenal":
		reason := ev.Type
		if reason == "" {
			reason = "arsenal.changed"
		}
		return domain.LoopInner, reason, false, true
	}

	return "", "", false, false
}

func isCriticalSignalPayload(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var payload struct {
		SeverityHint string `json:"severity_hint"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(payload.SeverityHint), string(domain.SeverityCritical))
}
