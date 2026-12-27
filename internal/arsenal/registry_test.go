package arsenal

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "arsenal.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
	})
	return st
}

func TestRegistry_LowMagGunSkippedForLargeTaskUsedForSmall(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	plate := config.Default().Plate
	arsenals := map[string]config.ArsenalConfig{
		"claude_worker": {
			Harness:         "claude",
			Model:           "sonnet",
			MaxSlots:        2,
			ReserveFloorPct: 10,
			Tags:            []string{"backend", "refactor"},
		},
		"agy_worker": {
			Harness:         "agy",
			Model:           "pro",
			MaxSlots:        2,
			ReserveFloorPct: 10,
			Tags:            []string{"architecture", "frontend"},
		},
	}

	reg := NewRegistry(plate, arsenals, st)
	// claude_worker: 22% mag - 10% reserve = 12% usable (ok for S>=10, too low for L>=45)
	reg.SetProbe("claude_worker", &StaticProbe{
		Status: domain.MagazineStatus{
			RemainingPct: 22,
			Confidence:   domain.ConfidenceMeasured,
			Source:       "cli_probe",
		},
	})
	// agy_worker: 82% mag - 10% reserve = 72% usable
	reg.SetProbe("agy_worker", &StaticProbe{
		Status: domain.MagazineStatus{
			RemainingPct: 82,
			Confidence:   domain.ConfidenceMeasured,
			Source:       "cli_probe",
		},
	})

	// Large task requires 45% usable: claude_worker must be skipped even if backend tag is preferred.
	selectedL, eligibleL, err := reg.SelectForTask(ctx, domain.SizeL, []string{"backend"})
	if err != nil {
		t.Fatalf("SelectForTask(L) unexpected err: %v", err)
	}
	if selectedL.ID != "agy_worker" {
		t.Fatalf("expected agy_worker for SizeL, got %q", selectedL.ID)
	}
	if len(eligibleL) != 1 {
		t.Fatalf("expected 1 eligible arsenal for SizeL, got %d", len(eligibleL))
	}

	// Small task requires 10% usable: claude_worker (12% usable) is eligible and wins on backend tag match.
	selectedS, eligibleS, err := reg.SelectForTask(ctx, domain.SizeS, []string{"backend"})
	if err != nil {
		t.Fatalf("SelectForTask(S) unexpected err: %v", err)
	}
	if selectedS.ID != "claude_worker" {
		t.Fatalf("expected claude_worker for SizeS with backend tag, got %q", selectedS.ID)
	}
	if len(eligibleS) != 2 {
		t.Fatalf("expected 2 eligible arsenals for SizeS, got %d", len(eligibleS))
	}

	// XL task requires 65%: agy_worker (72%) still eligible.
	selectedXL, _, err := reg.SelectForTask(ctx, domain.SizeXL, nil)
	if err != nil {
		t.Fatalf("SelectForTask(XL) unexpected err: %v", err)
	}
	if selectedXL.ID != "agy_worker" {
		t.Fatalf("expected agy_worker for SizeXL, got %q", selectedXL.ID)
	}
}

func TestRegistry_ThreeTierMagazineFallback(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	plate := config.Default().Plate
	arsenals := map[string]config.ArsenalConfig{
		"claude_worker": {
			Harness:         "claude",
			Model:           "sonnet",
			MaxSlots:        2,
			ReserveFloorPct: 10,
			SoftBudgetTurns: 100,
		},
	}

	reg := NewRegistry(plate, arsenals, st)
	reg.SetNowFunc(func() time.Time { return now })

	// Burn 40 turns in ledger -> ledger estimates 60% remaining.
	reg.RecordTurnBurn("claude_worker", 40)

	// Tier 1 (Measured) overrides Tier 2 (Estimated ledger).
	reg.SetProbe("claude_worker", &StaticProbe{
		Status: domain.MagazineStatus{
			RemainingPct: 85,
			Confidence:   domain.ConfidenceMeasured,
			Source:       "cli_probe",
		},
	})
	mag := reg.RefreshMagazine(ctx, "claude_worker")
	if mag.Confidence != domain.ConfidenceMeasured || mag.RemainingPct != 85 {
		t.Fatalf("expected measured 85%%, got %+v", mag)
	}

	// When probe returns Unknown, Tier 2 (Estimated ledger) kicks in -> 60%.
	reg.SetProbe("claude_worker", &StaticProbe{
		Status: domain.MagazineStatus{
			Confidence: domain.ConfidenceUnknown,
			Source:     "cli_probe",
		},
	})
	mag = reg.RefreshMagazine(ctx, "claude_worker")
	if mag.Confidence != domain.ConfidenceEstimated || mag.RemainingPct != 60 {
		t.Fatalf("expected estimated 60%% from ledger, got %+v", mag)
	}

	// Tier 3 (Reactive rate-limit) drops magazine to 0% until resetAt.
	resetAt := now.Add(30 * time.Minute)
	reg.MarkRateLimited("claude_worker", resetAt)

	mag = reg.RefreshMagazine(ctx, "claude_worker")
	if mag.RemainingPct != 0 || mag.Confidence != domain.ConfidenceMeasured || mag.Source != "rate_limit_event" {
		t.Fatalf("expected reactive 0%% rate_limit_event, got %+v", mag)
	}
	if mag.ResetAt == nil || !mag.ResetAt.Equal(resetAt) {
		t.Fatalf("expected reset_at=%v, got %v", resetAt, mag.ResetAt)
	}

	// Selection must reject rate-limited arsenal.
	if _, _, err := reg.SelectForTask(ctx, domain.SizeS, nil); !errors.Is(err, ErrNoEligibleArsenal) {
		t.Fatalf("expected ErrNoEligibleArsenal while rate limited, got %v", err)
	}

	// Advance time past resetAt -> recovers to ledger estimated 60%.
	now = resetAt.Add(1 * time.Second)
	mag = reg.RefreshMagazine(ctx, "claude_worker")
	if mag.Confidence != domain.ConfidenceEstimated || mag.RemainingPct != 60 {
		t.Fatalf("expected recovery to estimated 60%% after resetAt, got %+v", mag)
	}
	if _, _, err := reg.SelectForTask(ctx, domain.SizeS, nil); err != nil {
		t.Fatalf("expected eligible arsenal after resetAt, got %v", err)
	}
}

func TestRegistry_InteractiveSessionCountsTowardSlots(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	plate := config.Default().Plate
	arsenals := map[string]config.ArsenalConfig{
		"claude_worker": {
			Harness:                  "claude",
			Model:                    "sonnet",
			MaxSlots:                 2,
			ReserveFloorPct:          10,
			CountInteractiveSessions: true,
		},
		"agy_worker": {
			Harness:                  "agy",
			Model:                    "pro",
			MaxSlots:                 2,
			ReserveFloorPct:          10,
			CountInteractiveSessions: false,
		},
	}

	reg := NewRegistry(plate, arsenals, st)
	reg.SetNowFunc(func() time.Time { return now })

	// Interactive claude session without explicit ArsenalID matches by harness.
	if err := st.UpsertSession(ctx, domain.SessionBinding{
		SessionID:  "sess_interactive_claude",
		Harness:    "claude",
		Mode:       domain.SessionModeInteractive,
		Role:       domain.SessionRoleWorker,
		LastSeenAt: now.Add(-10 * time.Second),
	}); err != nil {
		t.Fatalf("upsert interactive claude session: %v", err)
	}

	// Interactive agy session should NOT count when count_interactive_sessions = false.
	if err := st.UpsertSession(ctx, domain.SessionBinding{
		SessionID:  "sess_interactive_agy",
		Harness:    "agy",
		Mode:       domain.SessionModeInteractive,
		Role:       domain.SessionRoleWorker,
		LastSeenAt: now.Add(-10 * time.Second),
	}); err != nil {
		t.Fatalf("upsert interactive agy session: %v", err)
	}

	// Active task bound to headless session on claude_worker must NOT be double-counted.
	if err := st.UpsertSession(ctx, domain.SessionBinding{
		SessionID:  "sess_headless_1",
		Harness:    "claude",
		Mode:       domain.SessionModeHeadless,
		Role:       domain.SessionRoleWorker,
		ArsenalID:  "claude_worker",
		TaskID:     "task_1",
		LastSeenAt: now.Add(-5 * time.Second),
	}); err != nil {
		t.Fatalf("upsert headless session: %v", err)
	}
	if err := st.SaveTask(ctx, domain.Task{
		ID:         "task_1",
		WorkItemID: "wi_1",
		Title:      "Active task",
		Status:     domain.TaskInProgress,
		Size:       domain.SizeM,
		ArsenalID:  "claude_worker",
		SessionID:  "sess_headless_1",
	}); err != nil {
		t.Fatalf("save active task: %v", err)
	}

	snap, err := reg.PlateSnapshot(ctx)
	if err != nil {
		t.Fatalf("PlateSnapshot failed: %v", err)
	}
	if snap.ActiveTasksCount != 1 {
		t.Fatalf("expected ActiveTasksCount=1, got %d", snap.ActiveTasksCount)
	}
	if snap.GlobalWIPFree != plate.MaxConcurrentTasks-1 {
		t.Fatalf("expected GlobalWIPFree=%d, got %d", plate.MaxConcurrentTasks-1, snap.GlobalWIPFree)
	}

	byID := map[string]ArsenalSnapshot{}
	for _, a := range snap.Arsenals {
		byID[a.ID] = a
	}

	cw := byID["claude_worker"]
	if cw.SlotsBusy != 2 || cw.SlotsAvailable != 0 {
		t.Fatalf("expected claude_worker busy=2 avail=0 (1 interactive + 1 deduplicated active task), got busy=%d avail=%d", cw.SlotsBusy, cw.SlotsAvailable)
	}

	aw := byID["agy_worker"]
	if aw.SlotsBusy != 0 || aw.SlotsAvailable != 2 {
		t.Fatalf("expected agy_worker busy=0 avail=2 (interactive ignored), got busy=%d avail=%d", aw.SlotsBusy, aw.SlotsAvailable)
	}
}

func TestCommandProbe_ParsesJSONAndHandlesErrors(t *testing.T) {
	ctx := context.Background()

	good := NewCommandProbe(`printf '{"remaining_pct":73,"confidence":"measured","window":"5h","source":"custom"}'`, 2*time.Second)
	st, err := good.Probe(ctx)
	if err != nil {
		t.Fatalf("good CommandProbe failed: %v", err)
	}
	if st.RemainingPct != 73 || st.Confidence != domain.ConfidenceMeasured {
		t.Fatalf("unexpected status: %+v", st)
	}

	bad := NewCommandProbe(`printf 'not-json'`, 2*time.Second)
	st, err = bad.Probe(ctx)
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
	if st.Confidence != domain.ConfidenceUnknown {
		t.Fatalf("expected ConfidenceUnknown on parse failure, got %q", st.Confidence)
	}
}

func TestRegistry_LowMagazineAndDurationMedian(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	plate := config.Default().Plate // LowMagSteerPct = 15
	arsenals := map[string]config.ArsenalConfig{
		"claude_worker": {
			Harness:         "claude",
			Model:           "sonnet",
			MaxSlots:        2,
			ReserveFloorPct: 10,
		},
	}
	reg := NewRegistry(plate, arsenals, st)
	reg.SetProbe("claude_worker", &StaticProbe{
		Status: domain.MagazineStatus{
			RemainingPct: 14,
			Confidence:   domain.ConfidenceMeasured,
		},
	})
	low, mag := reg.IsLowMagazine(ctx, "claude_worker")
	if !low || mag.RemainingPct != 14 {
		t.Fatalf("expected IsLowMagazine=true at 14%%, got low=%v mag=%+v", low, mag)
	}

	reg.RecordTaskDuration("claude_worker", 10*time.Second)
	reg.RecordTaskDuration("claude_worker", 50*time.Second)
	reg.RecordTaskDuration("claude_worker", 20*time.Second)

	summary, err := reg.SlotSummary(ctx, "claude_worker")
	if err != nil {
		t.Fatalf("SlotSummary failed: %v", err)
	}
	if summary.MedianTaskDurationSec != 20 {
		t.Fatalf("expected median duration 20s, got %d", summary.MedianTaskDurationSec)
	}
}

type countingProbe struct {
	calls  int
	status domain.MagazineStatus
}

func (p *countingProbe) Probe(_ context.Context) (domain.MagazineStatus, error) {
	p.calls++
	return p.status, nil
}

func TestRegistry_CachesMeasuredProbeWithinTTL(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	plate := config.Default().Plate
	arsenals := map[string]config.ArsenalConfig{
		"claude_worker": {
			Harness:         "claude",
			Model:           "sonnet",
			MaxSlots:        2,
			ReserveFloorPct: 10,
			SoftBudgetTurns: 100,
		},
	}

	reg := NewRegistry(plate, arsenals, st)
	reg.SetNowFunc(func() time.Time { return now })

	probe := &countingProbe{
		status: domain.MagazineStatus{
			RemainingPct: 75,
			Confidence:   domain.ConfidenceMeasured,
			Source:       "cli_probe",
		},
	}
	reg.SetProbe("claude_worker", probe)

	// 3 calls within the default 10s cache TTL must invoke the probe only once.
	for i := 0; i < 3; i++ {
		mag := reg.RefreshMagazine(ctx, "claude_worker")
		if mag.Confidence != domain.ConfidenceMeasured || mag.RemainingPct != 75 {
			t.Fatalf("call %d: unexpected magazine status %+v", i, mag)
		}
		now = now.Add(2 * time.Second)
	}
	if probe.calls != 1 {
		t.Fatalf("expected counting probe to be called once within TTL, got %d", probe.calls)
	}

	// Advance simulated clock past TTL -> probe must be invoked a 2nd time.
	now = now.Add(15 * time.Second)
	mag := reg.RefreshMagazine(ctx, "claude_worker")
	if mag.Confidence != domain.ConfidenceMeasured || mag.RemainingPct != 75 {
		t.Fatalf("post-TTL call: unexpected magazine status %+v", mag)
	}
	if probe.calls != 2 {
		t.Fatalf("expected counting probe to be called a 2nd time after TTL expiry, got %d", probe.calls)
	}

	// Rate-limit cooldown must override cached measured value immediately.
	resetAt := now.Add(5 * time.Minute)
	reg.MarkRateLimited("claude_worker", resetAt)
	magRL := reg.RefreshMagazine(ctx, "claude_worker")
	if magRL.RemainingPct != 0 || magRL.Source != "rate_limit_event" {
		t.Fatalf("expected rate_limit_event override, got %+v", magRL)
	}

	// Once cooldown expires, probe must be called fresh (not returning cached 0%).
	now = resetAt.Add(1 * time.Second)
	magRecovered := reg.RefreshMagazine(ctx, "claude_worker")
	if magRecovered.RemainingPct != 75 || probe.calls != 3 {
		t.Fatalf("expected fresh probe call after cooldown expiry, got mag=%+v calls=%d", magRecovered, probe.calls)
	}

	// Custom TTL and RecordTurnBurn cache invalidation.
	reg.SetProbeCacheTTL(1 * time.Minute)
	now = now.Add(30 * time.Second)
	_ = reg.RefreshMagazine(ctx, "claude_worker")
	if probe.calls != 3 {
		t.Fatalf("expected cached result within 1m custom TTL, got calls=%d", probe.calls)
	}
	reg.RecordTurnBurn("claude_worker", 1)
	_ = reg.RefreshMagazine(ctx, "claude_worker")
	if probe.calls != 4 {
		t.Fatalf("expected RecordTurnBurn to invalidate cached probe, got calls=%d", probe.calls)
	}
}
