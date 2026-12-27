package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/bus"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/engine"
	"github.com/heruujoko/mobius-strip/internal/store"
)

func newSchedulerTestEnv(t *testing.T) (*store.Store, *bus.Broker) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "scheduler.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, bus.NewBroker(st)
}

func publishSignalEvent(t *testing.T, broker *bus.Broker, id string, sev domain.Severity) {
	t.Helper()
	raw, err := json.Marshal(domain.SignalIn{
		ID:           id,
		Source:       "slack",
		SourceRef:    "C1:" + id,
		Kind:         domain.SignalKindFeature,
		Summary:      "Signal " + id,
		SeverityHint: sev,
	})
	if err != nil {
		t.Fatalf("marshal signal: %v", err)
	}
	_, err = broker.Publish(context.Background(), domain.Event{
		Topic:         "outer.signal",
		Type:          "signal.ingested",
		ActorID:       "slack",
		CorrelationID: id,
		Payload:       raw,
	})
	if err != nil {
		t.Fatalf("publish signal: %v", err)
	}
}

func TestLoopScheduler_DebouncesBurstSignals(t *testing.T) {
	st, broker := newSchedulerTestEnv(t)

	var (
		mu      sync.Mutex
		batches []engine.WakeBatch
	)
	wakeCh := make(chan engine.WakeBatch, 4)

	sched := engine.NewLoopScheduler(engine.SchedulerConfig{
		Broker:          broker,
		Store:           st,
		Debounce:        50 * time.Millisecond,
		MaxWakesPerHour: 10,
		OuterHandler: func(_ context.Context, batch engine.WakeBatch) error {
			mu.Lock()
			batches = append(batches, batch)
			mu.Unlock()
			wakeCh <- batch
			return nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := sched.Start(ctx); err != nil {
		t.Fatalf("start scheduler: %v", err)
	}
	defer sched.Stop()

	for i := 0; i < 5; i++ {
		publishSignalEvent(t, broker, "sig_"+string(rune('a'+i)), domain.SeverityMedium)
		time.Sleep(4 * time.Millisecond)
	}

	select {
	case batch := <-wakeCh:
		if batch.Loop != domain.LoopOuter {
			t.Fatalf("expected outer loop, got %q", batch.Loop)
		}
		if len(batch.Events) != 5 {
			t.Fatalf("expected 5 batched events, got %d", len(batch.Events))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for debounced outer wake")
	}

	// Ensure no duplicate wake fires after the burst.
	select {
	case extra := <-wakeCh:
		t.Fatalf("expected only 1 wake, got extra wake with %d events", len(extra.Events))
	case <-time.After(120 * time.Millisecond):
	}

	mu.Lock()
	defer mu.Unlock()
	if len(batches) != 1 {
		t.Fatalf("expected 1 total wake, got %d", len(batches))
	}
}

func TestLoopScheduler_ImmediateWakeOnCritical(t *testing.T) {
	st, broker := newSchedulerTestEnv(t)

	wakeCh := make(chan engine.WakeBatch, 2)
	sched := engine.NewLoopScheduler(engine.SchedulerConfig{
		Broker:          broker,
		Store:           st,
		Debounce:        2 * time.Second,
		MaxWakesPerHour: 10,
		OuterHandler: func(_ context.Context, batch engine.WakeBatch) error {
			wakeCh <- batch
			return nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := sched.Start(ctx); err != nil {
		t.Fatalf("start scheduler: %v", err)
	}
	defer sched.Stop()

	start := time.Now()
	publishSignalEvent(t, broker, "sig_crit", domain.SeverityCritical)

	select {
	case batch := <-wakeCh:
		elapsed := time.Since(start)
		if elapsed > 150*time.Millisecond {
			t.Fatalf("critical wake took too long: %v (expected <150ms)", elapsed)
		}
		if len(batch.Events) != 1 {
			t.Fatalf("expected 1 event in immediate batch, got %d", len(batch.Events))
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("critical signal did not bypass 2s debounce")
	}
}

func TestLoopScheduler_CircuitBreakerCapsHourlyWakes(t *testing.T) {
	st, broker := newSchedulerTestEnv(t)

	var (
		clockMu sync.Mutex
		now     = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	wakeCh := make(chan engine.WakeBatch, 10)
	sched := engine.NewLoopScheduler(engine.SchedulerConfig{
		Broker:          broker,
		Store:           st,
		Debounce:        10 * time.Millisecond,
		MaxWakesPerHour: 2,
		NowFunc:         nowFn,
		OuterHandler: func(_ context.Context, batch engine.WakeBatch) error {
			wakeCh <- batch
			return nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sub, err := broker.Subscribe(ctx, 0)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	if err := sched.Start(ctx); err != nil {
		t.Fatalf("start scheduler: %v", err)
	}
	defer sched.Stop()

	// Wake 1
	publishSignalEvent(t, broker, "sig_1", domain.SeverityCritical)
	select {
	case <-wakeCh:
	case <-time.After(time.Second):
		t.Fatal("wake 1 timed out")
	}

	// Wake 2
	advance(5 * time.Minute)
	publishSignalEvent(t, broker, "sig_2", domain.SeverityCritical)
	select {
	case <-wakeCh:
	case <-time.After(time.Second):
		t.Fatal("wake 2 timed out")
	}

	// Wake 3 should be suppressed and emit bus.system / scheduler.circuit_open
	advance(5 * time.Minute)
	publishSignalEvent(t, broker, "sig_3", domain.SeverityCritical)

	circuitOpenSeen := false
	deadline := time.After(time.Second)
	for !circuitOpenSeen {
		select {
		case ev := <-sub:
			if ev.Topic == "bus.system" && ev.Type == "scheduler.circuit_open" {
				circuitOpenSeen = true
			}
		case b := <-wakeCh:
			t.Fatalf("expected 3rd wake to be suppressed, got wake with %d events", len(b.Events))
		case <-deadline:
			t.Fatal("timed out waiting for bus.system / scheduler.circuit_open event")
		}
	}

	// Verify no handler call leaked after circuit opened.
	select {
	case b := <-wakeCh:
		t.Fatalf("unexpected wake after circuit open: %+v", b)
	case <-time.After(60 * time.Millisecond):
	}

	// Advance past 1 hour from wake 1 so breaker recovers.
	advance(60 * time.Minute)
	publishSignalEvent(t, broker, "sig_4", domain.SeverityCritical)
	select {
	case batch := <-wakeCh:
		if len(batch.Events) != 1 {
			t.Fatalf("expected recovery wake with 1 event, got %d", len(batch.Events))
		}
	case <-time.After(time.Second):
		t.Fatal("scheduler did not recover after rolling 1-hour window expired")
	}
}

func TestLoopScheduler_RecordsDeadLetterOnHandlerError(t *testing.T) {
	st, broker := newSchedulerTestEnv(t)

	errCh := make(chan struct{}, 1)
	sched := engine.NewLoopScheduler(engine.SchedulerConfig{
		Broker:          broker,
		Store:           st,
		Debounce:        10 * time.Millisecond,
		MaxWakesPerHour: 10,
		InnerHandler: func(_ context.Context, _ engine.WakeBatch) error {
			defer func() { errCh <- struct{}{} }()
			return errors.New("manager spawn exploded")
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := sched.Start(ctx); err != nil {
		t.Fatalf("start scheduler: %v", err)
	}
	defer sched.Stop()

	_, err := broker.Publish(ctx, domain.Event{
		Topic:         "bus.conflict",
		Type:          "conflict.branch_lock",
		ActorID:       "engine",
		CorrelationID: "task_1",
		Payload:       json.RawMessage(`{"task_id":"task_1"}`),
	})
	if err != nil {
		t.Fatalf("publish conflict: %v", err)
	}

	select {
	case <-errCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for inner handler invocation")
	}

	// Poll briefly for dead-letter persistence right after handler returns.
	deadline := time.Now().Add(time.Second)
	for {
		dls, err := st.ListDeadLetters(ctx)
		if err != nil {
			t.Fatalf("list dead letters: %v", err)
		}
		if len(dls) == 1 {
			if dls[0].Kind != "manager_wake" {
				t.Fatalf("expected dead letter kind manager_wake, got %q", dls[0].Kind)
			}
			if dls[0].LastError != "manager spawn exploded" {
				t.Fatalf("unexpected dead letter error: %q", dls[0].LastError)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected 1 dead letter entry, got %d", len(dls))
		}
		time.Sleep(10 * time.Millisecond)
	}
}
