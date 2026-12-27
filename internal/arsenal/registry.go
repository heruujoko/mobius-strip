package arsenal

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/store"
)

const (
	HealthReady       = "ready"
	HealthRateLimited = "rate_limited"
	HealthOffline     = "offline"

	defaultSessionStaleTTL = 5 * time.Minute
	defaultProbeCacheTTL   = 10 * time.Second
	maxDurationSamples     = 50
)

var (
	ErrNoEligibleArsenal = errors.New("no eligible arsenal available")
	ErrUnknownArsenal    = errors.New("unknown arsenal")
)

type ArsenalSnapshot struct {
	ID                    string                `json:"id"`
	Harness               string                `json:"harness"`
	Model                 string                `json:"model"`
	Tags                  []string              `json:"tags"`
	MaxSlots              int                   `json:"max_slots"`
	SlotsBusy             int                   `json:"slots_busy"`
	SlotsAvailable        int                   `json:"slots_available"`
	Health                string                `json:"health"`
	Magazine              domain.MagazineStatus `json:"magazine"`
	UsableMagazinePct     int                   `json:"usable_magazine_pct"`
	ReserveFloorPct       int                   `json:"reserve_floor_pct"`
	MedianTaskDurationSec int                   `json:"median_task_duration_sec"`
}

type PlateSnapshot struct {
	GlobalWIPCap     int               `json:"global_wip_cap"`
	ActiveTasksCount int               `json:"active_tasks_count"`
	GlobalWIPFree    int               `json:"global_wip_free"`
	Arsenals         []ArsenalSnapshot `json:"arsenals"`
}

type Registry struct {
	plate    config.PlateConfig
	arsenals map[string]config.ArsenalConfig
	store    *store.Store

	mu              sync.RWMutex
	probes          map[string]QuotaProbe
	ledgers         map[string]*LedgerProbe
	cachedMag       map[string]domain.MagazineStatus
	cachedMagAt     map[string]time.Time
	probeCacheTTL   time.Duration
	cooldownUntil   map[string]time.Time
	offline         map[string]bool
	durations       map[string][]time.Duration
	sessionStaleTTL time.Duration
	nowFn           func() time.Time
}

func NewRegistry(plate config.PlateConfig, arsenals map[string]config.ArsenalConfig, st *store.Store) *Registry {
	if len(plate.SizeMinMagazinePct) == 0 {
		plate.SizeMinMagazinePct = config.Default().Plate.SizeMinMagazinePct
	}

	arsenalCopy := make(map[string]config.ArsenalConfig, len(arsenals))
	probes := make(map[string]QuotaProbe, len(arsenals))
	ledgers := make(map[string]*LedgerProbe, len(arsenals))

	for id, cfg := range arsenals {
		arsenalCopy[id] = cfg
		ledger := NewLedgerProbe(cfg.SoftBudgetTurns, defaultLedgerWindow)
		ledgers[id] = ledger

		probeSpec := strings.TrimSpace(cfg.QuotaProbe)
		switch {
		case probeSpec == "", strings.HasPrefix(probeSpec, "builtin:"):
			probes[id] = BuiltinProbe(cfg.Harness, ledger)
		default:
			probes[id] = NewCommandProbe(probeSpec, defaultCommandProbeTimeout)
		}
	}

	return &Registry{
		plate:           plate,
		arsenals:        arsenalCopy,
		store:           st,
		probes:          probes,
		ledgers:         ledgers,
		cachedMag:       make(map[string]domain.MagazineStatus, len(arsenals)),
		cachedMagAt:     make(map[string]time.Time, len(arsenals)),
		probeCacheTTL:   defaultProbeCacheTTL,
		cooldownUntil:   make(map[string]time.Time),
		offline:         make(map[string]bool),
		durations:       make(map[string][]time.Duration),
		sessionStaleTTL: defaultSessionStaleTTL,
		nowFn:           func() time.Time { return time.Now().UTC() },
	}
}

func (r *Registry) SetProbe(arsenalID string, p QuotaProbe) {
	r.mu.Lock()
	r.probes[arsenalID] = p
	delete(r.cachedMag, arsenalID)
	delete(r.cachedMagAt, arsenalID)
	r.mu.Unlock()
}

func (r *Registry) SetProbeCacheTTL(d time.Duration) {
	if d < 0 {
		return
	}
	r.mu.Lock()
	r.probeCacheTTL = d
	r.mu.Unlock()
}

func (r *Registry) SetNowFunc(fn func() time.Time) {
	if fn == nil {
		return
	}
	r.mu.Lock()
	r.nowFn = fn
	for _, l := range r.ledgers {
		l.SetNowFunc(fn)
	}
	r.mu.Unlock()
}

func (r *Registry) SetSessionStaleTTL(ttl time.Duration) {
	if ttl <= 0 {
		return
	}
	r.mu.Lock()
	r.sessionStaleTTL = ttl
	r.mu.Unlock()
}

func (r *Registry) SetOffline(arsenalID string, isOffline bool) {
	r.mu.Lock()
	r.offline[arsenalID] = isOffline
	r.mu.Unlock()
}

func (r *Registry) RecordTurnBurn(arsenalID string, turns int) {
	if arsenalID == "" || turns <= 0 {
		return
	}
	r.mu.Lock()
	ledger := r.ledgers[arsenalID]
	delete(r.cachedMag, arsenalID)
	delete(r.cachedMagAt, arsenalID)
	r.mu.Unlock()
	if ledger != nil {
		ledger.RecordTurns(turns)
	}
}

func (r *Registry) MarkRateLimited(arsenalID string, resetAt time.Time) {
	if arsenalID == "" {
		return
	}
	r.mu.Lock()
	r.cooldownUntil[arsenalID] = resetAt.UTC()
	delete(r.cachedMag, arsenalID)
	delete(r.cachedMagAt, arsenalID)
	r.mu.Unlock()
}

func (r *Registry) RecordTaskDuration(arsenalID string, d time.Duration) {
	if arsenalID == "" || d < 0 {
		return
	}
	r.mu.Lock()
	samples := append(r.durations[arsenalID], d)
	if len(samples) > maxDurationSamples {
		samples = samples[len(samples)-maxDurationSamples:]
	}
	r.durations[arsenalID] = samples
	r.mu.Unlock()
}

func (r *Registry) MinMagazineForSize(size domain.TaskSize) int {
	if v, ok := r.plate.SizeMinMagazinePct[string(size)]; ok {
		return v
	}
	if v, ok := config.Default().Plate.SizeMinMagazinePct[string(size)]; ok {
		return v
	}
	return 0
}

func (r *Registry) RefreshMagazine(ctx context.Context, arsenalID string) domain.MagazineStatus {
	r.mu.RLock()
	now := r.nowLocked()
	cooldown, hasCooldown := r.cooldownUntil[arsenalID]
	cached, hasCached := r.cachedMag[arsenalID]
	cachedAt, hasCachedAt := r.cachedMagAt[arsenalID]
	cacheTTL := r.probeCacheTTL
	probe := r.probes[arsenalID]
	ledger := r.ledgers[arsenalID]
	r.mu.RUnlock()

	// Tier 1 (Reactive): active rate-limit cooldown overrides everything.
	if hasCooldown && now.Before(cooldown) {
		resetCopy := cooldown
		st := domain.MagazineStatus{
			RemainingPct: 0,
			Confidence:   domain.ConfidenceMeasured,
			ResetAt:      &resetCopy,
			Source:       "rate_limit_event",
		}
		r.cacheMagazine(arsenalID, st, now)
		return st
	}

	// Return cached Tier 2 (Measured) probe result within probeCacheTTL.
	if hasCached && hasCachedAt &&
		cached.Confidence == domain.ConfidenceMeasured &&
		cached.Source != "rate_limit_event" &&
		cacheTTL > 0 &&
		now.Sub(cachedAt) >= 0 && now.Sub(cachedAt) < cacheTTL {
		return cached
	}

	// Tier 2 (Measured): probe returns measured quota.
	var probeStatus domain.MagazineStatus
	var probeOK bool
	if probe != nil {
		if st, err := probe.Probe(ctx); err == nil {
			st.RemainingPct = clampPct(st.RemainingPct)
			if st.Confidence == domain.ConfidenceMeasured {
				r.cacheMagazine(arsenalID, st, now)
				return st
			}
			probeStatus = st
			probeOK = true
		}
	}

	// Tier 3 (Estimated): local burn ledger when SoftBudgetTurns > 0.
	if ledger != nil && ledger.SoftBudgetTurns > 0 {
		if st, err := ledger.Probe(ctx); err == nil && st.Confidence == domain.ConfidenceEstimated {
			r.cacheMagazine(arsenalID, st, now)
			return st
		}
	}

	// If probe itself yielded an estimated value (e.g. custom/static estimated probe), honor it.
	if probeOK && probeStatus.Confidence == domain.ConfidenceEstimated {
		r.cacheMagazine(arsenalID, probeStatus, now)
		return probeStatus
	}

	// Tier 4 (Unknown): default non-blocking status.
	st := domain.MagazineStatus{
		RemainingPct: 100,
		Confidence:   domain.ConfidenceUnknown,
		Source:       "default",
	}
	r.cacheMagazine(arsenalID, st, now)
	return st
}

func (r *Registry) SlotSummary(ctx context.Context, arsenalID string) (ArsenalSnapshot, error) {
	r.mu.RLock()
	_, exists := r.arsenals[arsenalID]
	r.mu.RUnlock()
	if !exists {
		return ArsenalSnapshot{}, fmt.Errorf("%w: %s", ErrUnknownArsenal, arsenalID)
	}

	snap, err := r.PlateSnapshot(ctx)
	if err != nil {
		return ArsenalSnapshot{}, err
	}
	for _, a := range snap.Arsenals {
		if a.ID == arsenalID {
			return a, nil
		}
	}
	return ArsenalSnapshot{}, fmt.Errorf("%w: %s", ErrUnknownArsenal, arsenalID)
}

func (r *Registry) PlateSnapshot(ctx context.Context) (PlateSnapshot, error) {
	r.mu.RLock()
	now := r.nowLocked()
	staleTTL := r.sessionStaleTTL
	ids := make([]string, 0, len(r.arsenals))
	for id := range r.arsenals {
		ids = append(ids, id)
	}
	r.mu.RUnlock()

	sort.Strings(ids)

	var (
		activeSessions []domain.SessionBinding
		activeTasks    []domain.Task
		err            error
	)
	if r.store != nil {
		activeSessions, err = r.store.ListActiveSessions(ctx, now.Add(-staleTTL))
		if err != nil {
			return PlateSnapshot{}, fmt.Errorf("list active sessions: %w", err)
		}
		assigned, err := r.store.ListTasks(ctx, string(domain.TaskAssigned))
		if err != nil {
			return PlateSnapshot{}, fmt.Errorf("list assigned tasks: %w", err)
		}
		inProgress, err := r.store.ListTasks(ctx, string(domain.TaskInProgress))
		if err != nil {
			return PlateSnapshot{}, fmt.Errorf("list in_progress tasks: %w", err)
		}
		activeTasks = append(assigned, inProgress...)
	}

	arsenalSnaps := make([]ArsenalSnapshot, 0, len(ids))
	for _, id := range ids {
		r.mu.RLock()
		cfg := r.arsenals[id]
		isOffline := r.offline[id]
		cooldown, hasCooldown := r.cooldownUntil[id]
		medianSec := medianDurationSec(r.durations[id])
		r.mu.RUnlock()

		busy := countBusySlots(id, cfg, activeTasks, activeSessions)
		avail := cfg.MaxSlots - busy
		if avail < 0 {
			avail = 0
		}

		health := HealthReady
		if isOffline {
			health = HealthOffline
		} else if hasCooldown && now.Before(cooldown) {
			health = HealthRateLimited
		}

		mag := r.RefreshMagazine(ctx, id)
		usable := usableMagazine(mag, cfg.ReserveFloorPct)

		tagsCopy := make([]string, len(cfg.Tags))
		copy(tagsCopy, cfg.Tags)

		arsenalSnaps = append(arsenalSnaps, ArsenalSnapshot{
			ID:                    id,
			Harness:               cfg.Harness,
			Model:                 cfg.Model,
			Tags:                  tagsCopy,
			MaxSlots:              cfg.MaxSlots,
			SlotsBusy:             busy,
			SlotsAvailable:        avail,
			Health:                health,
			Magazine:              mag,
			UsableMagazinePct:     usable,
			ReserveFloorPct:       cfg.ReserveFloorPct,
			MedianTaskDurationSec: medianSec,
		})
	}

	wipFree := r.plate.MaxConcurrentTasks - len(activeTasks)
	if wipFree < 0 {
		wipFree = 0
	}

	return PlateSnapshot{
		GlobalWIPCap:     r.plate.MaxConcurrentTasks,
		ActiveTasksCount: len(activeTasks),
		GlobalWIPFree:    wipFree,
		Arsenals:         arsenalSnaps,
	}, nil
}

func (r *Registry) SelectForTask(ctx context.Context, size domain.TaskSize, preferTags []string) (*ArsenalSnapshot, []ArsenalSnapshot, error) {
	if !size.Valid() {
		return nil, nil, fmt.Errorf("invalid task size %q", size)
	}

	snap, err := r.PlateSnapshot(ctx)
	if err != nil {
		return nil, nil, err
	}

	return r.SelectFromSnapshot(snap, size, preferTags)
}

func (r *Registry) SelectFromSnapshot(snap PlateSnapshot, size domain.TaskSize, preferTags []string) (*ArsenalSnapshot, []ArsenalSnapshot, error) {
	if !size.Valid() {
		return nil, nil, fmt.Errorf("invalid task size %q", size)
	}

	minMag := r.MinMagazineForSize(size)
	eligible := make([]ArsenalSnapshot, 0, len(snap.Arsenals))
	for _, a := range snap.Arsenals {
		if a.Health != HealthReady {
			continue
		}
		if a.SlotsAvailable <= 0 {
			continue
		}
		if a.Magazine.Confidence != domain.ConfidenceUnknown && a.UsableMagazinePct < minMag {
			continue
		}
		eligible = append(eligible, a)
	}

	if len(eligible) == 0 {
		return nil, nil, ErrNoEligibleArsenal
	}

	prefSet := normalizeTagSet(preferTags)
	sort.Slice(eligible, func(i, j int) bool {
		scoreI := tagMatchScore(eligible[i].Tags, prefSet)
		scoreJ := tagMatchScore(eligible[j].Tags, prefSet)
		if scoreI != scoreJ {
			return scoreI > scoreJ
		}
		if eligible[i].UsableMagazinePct != eligible[j].UsableMagazinePct {
			return eligible[i].UsableMagazinePct > eligible[j].UsableMagazinePct
		}
		if eligible[i].SlotsAvailable != eligible[j].SlotsAvailable {
			return eligible[i].SlotsAvailable > eligible[j].SlotsAvailable
		}
		return eligible[i].ID < eligible[j].ID
	})

	best := eligible[0]
	return &best, eligible, nil
}

func (r *Registry) IsLowMagazine(ctx context.Context, arsenalID string) (bool, domain.MagazineStatus) {
	if arsenalID == "" {
		return false, domain.MagazineStatus{RemainingPct: 100, Confidence: domain.ConfidenceUnknown}
	}
	mag := r.RefreshMagazine(ctx, arsenalID)
	if mag.Confidence == domain.ConfidenceUnknown {
		return false, mag
	}
	return mag.RemainingPct <= r.plate.LowMagSteerPct, mag
}

func (r *Registry) cacheMagazine(arsenalID string, st domain.MagazineStatus, at time.Time) {
	r.mu.Lock()
	r.cachedMag[arsenalID] = st
	r.cachedMagAt[arsenalID] = at
	r.mu.Unlock()
}

func (r *Registry) nowLocked() time.Time {
	if r.nowFn != nil {
		return r.nowFn().UTC()
	}
	return time.Now().UTC()
}

func countBusySlots(arsenalID string, cfg config.ArsenalConfig, activeTasks []domain.Task, activeSessions []domain.SessionBinding) int {
	seenSessions := make(map[string]struct{})
	seenTasks := make(map[string]struct{})
	busy := 0

	for _, t := range activeTasks {
		if t.ArsenalID != arsenalID {
			continue
		}
		busy++
		if t.ID != "" {
			seenTasks[t.ID] = struct{}{}
		}
		if t.SessionID != "" {
			seenSessions[t.SessionID] = struct{}{}
		}
	}

	for _, s := range activeSessions {
		if _, dup := seenSessions[s.SessionID]; dup {
			continue
		}
		if s.TaskID != "" {
			if _, dup := seenTasks[s.TaskID]; dup {
				continue
			}
		}
		if s.Mode == domain.SessionModeInteractive && !cfg.CountInteractiveSessions {
			continue
		}
		matches := false
		if s.ArsenalID != "" {
			matches = s.ArsenalID == arsenalID
		} else if s.Mode == domain.SessionModeInteractive {
			matches = s.Harness == cfg.Harness
		}
		if !matches {
			continue
		}
		busy++
		seenSessions[s.SessionID] = struct{}{}
	}

	return busy
}

func usableMagazine(mag domain.MagazineStatus, reserveFloorPct int) int {
	if mag.Confidence == domain.ConfidenceUnknown {
		return 100
	}
	usable := mag.RemainingPct - reserveFloorPct
	if usable < 0 {
		return 0
	}
	return usable
}

func normalizeTagSet(tags []string) map[string]struct{} {
	if len(tags) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(tags))
	for _, t := range tags {
		norm := strings.ToLower(strings.TrimSpace(t))
		if norm != "" {
			set[norm] = struct{}{}
		}
	}
	return set
}

func tagMatchScore(arsenalTags []string, prefSet map[string]struct{}) int {
	if len(prefSet) == 0 || len(arsenalTags) == 0 {
		return 0
	}
	matched := make(map[string]struct{})
	for _, t := range arsenalTags {
		norm := strings.ToLower(strings.TrimSpace(t))
		if _, ok := prefSet[norm]; ok {
			matched[norm] = struct{}{}
		}
	}
	return len(matched)
}

func medianDurationSec(samples []time.Duration) int {
	if len(samples) == 0 {
		return 0
	}
	cp := make([]time.Duration, len(samples))
	copy(cp, samples)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	mid := len(cp) / 2
	var med time.Duration
	if len(cp)%2 == 1 {
		med = cp[mid]
	} else {
		med = (cp[mid-1] + cp[mid]) / 2
	}
	return int(med.Round(time.Second) / time.Second)
}
