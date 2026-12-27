package engine

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/arsenal"
	"github.com/heruujoko/mobius-strip/internal/bus"
	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/store"
)

func setupTestEngine(t *testing.T) (*Engine, *store.Store, *bus.Broker, *arsenal.Registry) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "engine.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
	})

	cfg := config.Default()
	cfg.Arsenal = map[string]config.ArsenalConfig{
		"claude_worker": {
			Harness:                  "claude",
			Model:                    "sonnet",
			MaxSlots:                 2,
			ReserveFloorPct:          10,
			CountInteractiveSessions: true,
			Tags:                     []string{"backend", "tests"},
			SoftBudgetTurns:          100,
		},
		"agy_worker": {
			Harness:                  "agy",
			Model:                    "pro",
			MaxSlots:                 2,
			ReserveFloorPct:          10,
			CountInteractiveSessions: true,
			Tags:                     []string{"frontend", "architecture"},
			SoftBudgetTurns:          100,
		},
	}

	broker := bus.NewBroker(st)
	reg := arsenal.NewRegistry(cfg.Plate, cfg.Arsenal, st)
	reg.SetProbe("claude_worker", &arsenal.StaticProbe{
		Status: domain.MagazineStatus{RemainingPct: 80, Confidence: domain.ConfidenceMeasured, Source: "test"},
	})
	reg.SetProbe("agy_worker", &arsenal.StaticProbe{
		Status: domain.MagazineStatus{RemainingPct: 90, Confidence: domain.ConfidenceMeasured, Source: "test"},
	})

	policy := NewPolicyEvaluator(cfg.Policy)
	eng := New(cfg, st, broker, reg, policy, NoopV1DeploySlot{})
	return eng, st, broker, reg
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return b
}

func TestEngine_IngestSignalAndPromoteFlow(t *testing.T) {
	ctx := context.Background()
	eng, st, _, _ := setupTestEngine(t)

	// 1. Ingest a feature signal (idempotently).
	sig, created, err := eng.IngestSignal(ctx, domain.SignalIn{
		IdempotencyKey: "jira:PROJ-101:1",
		Source:         "jira-cross-team",
		SourceRef:      "PROJ-101",
		Kind:           domain.SignalKindFeature,
		Author:         "alice@team",
		Summary:        "Add CSV export streaming",
		SeverityHint:   domain.SeverityMedium,
	})
	if err != nil {
		t.Fatalf("IngestSignal failed: %v", err)
	}
	if !created || sig.ID == "" {
		t.Fatalf("expected newly created signal, got created=%v id=%q", created, sig.ID)
	}

	// Duplicate ingest must be a no-op with created=false.
	dup, dupCreated, err := eng.IngestSignal(ctx, domain.SignalIn{
		IdempotencyKey: "jira:PROJ-101:1",
		Source:         "jira-cross-team",
		SourceRef:      "PROJ-101",
		Kind:           domain.SignalKindFeature,
		Summary:        "Add CSV export streaming",
	})
	if err != nil || dupCreated || dup.ID != sig.ID {
		t.Fatalf("expected idempotent duplicate signal, got created=%v id=%q err=%v", dupCreated, dup.ID, err)
	}

	// 2. Outer intent propose_candidate -> Policy Gate puts feature in awaiting_gate.
	rawRes, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "outer:propose:1",
		Loop:           domain.LoopOuter,
		Kind:           "propose_candidate",
		ActorID:        "outer_mgr",
		Payload: mustJSON(t, ProposeCandidatePayload{
			Title:     "Stream CSV exports",
			Rationale: "Requested by enterprise users",
			Priority:  50,
			SignalIDs: []string{sig.ID},
			Kind:      domain.SignalKindFeature,
			Severity:  domain.SeverityMedium,
		}),
	})
	if err != nil {
		t.Fatalf("propose_candidate failed: %v", err)
	}
	res, ok := rawRes.(ProposeCandidateResult)
	if !ok {
		t.Fatalf("expected ProposeCandidateResult, got %T", rawRes)
	}
	if res.Decision != GateAwaitHuman {
		t.Fatalf("expected GateAwaitHuman, got %q", res.Decision)
	}
	if res.Candidate.Status != domain.CandidateAwaitingGate {
		t.Fatalf("expected candidate status awaiting_gate, got %q", res.Candidate.Status)
	}
	if res.WorkItem != nil {
		t.Fatal("expected nil WorkItem before human approval")
	}

	// Verify signal transitioned to clustered.
	updatedSig, err := st.GetSignal(ctx, sig.ID)
	if err != nil || updatedSig.Status != domain.SignalClustered {
		t.Fatalf("expected signal status clustered, got %q err=%v", updatedSig.Status, err)
	}

	// Replaying the same intent idempotency key is an idempotent no-op.
	dupRes, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "outer:propose:1",
		Loop:           domain.LoopOuter,
		Kind:           "propose_candidate",
		ActorID:        "outer_mgr",
		Payload: mustJSON(t, ProposeCandidatePayload{
			Title:     "Stream CSV exports",
			SignalIDs: []string{sig.ID},
		}),
	})
	if err != nil || dupRes != nil {
		t.Fatalf("expected idempotent no-op (nil, nil), got (%v, %v)", dupRes, err)
	}

	// 3. Human approves at Policy Gate -> WorkItem created with inherited ReplyTargets.
	wi, err := eng.DecideGate(ctx, res.Candidate.ID, "approve", "operator", "looks good")
	if err != nil {
		t.Fatalf("DecideGate(approve) failed: %v", err)
	}
	if wi == nil || wi.Status != domain.WorkItemPromoted {
		t.Fatalf("expected promoted WorkItem, got %+v", wi)
	}
	if len(wi.ReplyTargets) != 1 || wi.ReplyTargets[0].Source != "jira-cross-team" || wi.ReplyTargets[0].SourceRef != "PROJ-101" {
		t.Fatalf("expected inherited reply targets from signal, got %+v", wi.ReplyTargets)
	}

	// Verify inner.work_item event was published.
	events, err := st.EventsSince(ctx, 0, 0)
	if err != nil {
		t.Fatalf("EventsSince failed: %v", err)
	}
	foundWorkItemEv := false
	for _, ev := range events {
		if ev.Topic == "inner.work_item" && ev.CorrelationID == wi.ID {
			foundWorkItemEv = true
		}
	}
	if !foundWorkItemEv {
		t.Fatal("expected inner.work_item event in event log")
	}
}

func TestEngine_DispatchRejectsBranchCollision(t *testing.T) {
	ctx := context.Background()
	eng, st, _, _ := setupTestEngine(t)

	// Auto-promote a critical bug to get a WorkItem quickly.
	sig, _, err := eng.IngestSignal(ctx, domain.SignalIn{
		IdempotencyKey: "pager:inc-1",
		Source:         "pagerduty",
		SourceRef:      "INC-1",
		Kind:           domain.SignalKindBug,
		Summary:        "Auth service crash",
		SeverityHint:   domain.SeverityCritical,
	})
	if err != nil {
		t.Fatalf("IngestSignal failed: %v", err)
	}
	rawProp, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "prop-crit-1",
		Loop:           domain.LoopOuter,
		Kind:           "propose_candidate",
		ActorID:        "outer_mgr",
		Payload: mustJSON(t, ProposeCandidatePayload{
			Title:     "Fix auth crash",
			SignalIDs: []string{sig.ID},
			Kind:      domain.SignalKindBug,
			Severity:  domain.SeverityCritical,
		}),
	})
	if err != nil {
		t.Fatalf("propose_candidate failed: %v", err)
	}
	wi := rawProp.(ProposeCandidateResult).WorkItem
	if wi == nil {
		t.Fatal("expected auto-promoted WorkItem for critical bug")
	}

	// Decompose into 2 independent ready tasks.
	_, err = eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "decomp-1",
		Loop:           domain.LoopInner,
		Kind:           "decompose_work_item",
		ActorID:        "inner_mgr",
		Payload: mustJSON(t, DecomposeWorkItemPayload{
			WorkItemID: wi.ID,
			Tasks: []TaskSpec{
				{ID: "t_1", Title: "Fix handler", Size: domain.SizeS, Priority: 10},
				{ID: "t_2", Title: "Add regression test", Size: domain.SizeS, Priority: 10},
			},
		}),
	})
	if err != nil {
		t.Fatalf("decompose_work_item failed: %v", err)
	}

	// Dispatch t_1 on (/repo/app, feat/fix-auth) -> succeeds.
	_, err = eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "disp-1",
		Loop:           domain.LoopInner,
		Kind:           "dispatch",
		ActorID:        "inner_mgr",
		Payload: mustJSON(t, DispatchPayload{
			TaskID:    "t_1",
			ArsenalID: "claude_worker",
			SessionID: "sess_1",
			RepoRoot:  "/repo/app",
			Branch:    "feat/fix-auth",
		}),
	})
	if err != nil {
		t.Fatalf("first dispatch failed: %v", err)
	}

	// Dispatch t_2 on the exact same (repo_root, branch) -> must fail with ErrBranchLockConflict and publish bus.conflict.
	_, err = eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "disp-2",
		Loop:           domain.LoopInner,
		Kind:           "dispatch",
		ActorID:        "inner_mgr",
		Payload: mustJSON(t, DispatchPayload{
			TaskID:    "t_2",
			ArsenalID: "agy_worker",
			SessionID: "sess_2",
			RepoRoot:  "/repo/app",
			Branch:    "feat/fix-auth",
		}),
	})
	if !errors.Is(err, ErrBranchLockConflict) {
		t.Fatalf("expected ErrBranchLockConflict, got %v", err)
	}

	events, err := st.EventsSince(ctx, 0, 0)
	if err != nil {
		t.Fatalf("EventsSince failed: %v", err)
	}
	foundConflict := false
	for _, ev := range events {
		if ev.Topic == "bus.conflict" {
			foundConflict = true
		}
	}
	if !foundConflict {
		t.Fatal("expected bus.conflict event published on branch collision")
	}
}

func TestEngine_LowMagEmitsAutomaticSteerOnce(t *testing.T) {
	ctx := context.Background()
	eng, _, _, reg := setupTestEngine(t)

	// Drop claude_worker magazine below default LowMagSteerPct (15%).
	reg.SetProbe("claude_worker", &arsenal.StaticProbe{
		Status: domain.MagazineStatus{
			RemainingPct: 12,
			Confidence:   domain.ConfidenceMeasured,
			Source:       "cli_probe",
		},
	})

	// First tool activity should detect low mag and immediately deliver a one-shot STEER message.
	res1, err := eng.HandleToolActivity(ctx, ToolActivityInput{
		SessionID: "sess_low_1",
		Harness:   "claude",
		Mode:      domain.SessionModeHeadless,
		Role:      domain.SessionRoleWorker,
		ArsenalID: "claude_worker",
		TaskID:    "t_low",
		Event:     "pre",
		ToolName:  "edit_file",
	})
	if err != nil {
		t.Fatalf("first HandleToolActivity failed: %v", err)
	}
	if !res1.LowMagazine {
		t.Fatal("expected LowMagazine=true")
	}
	if res1.UrgentMessage == nil {
		t.Fatal("expected automatic STEER message on low magazine")
	}
	if res1.UrgentMessage.Urgency != domain.UrgencySteer {
		t.Fatalf("expected UrgencySteer, got %q", res1.UrgentMessage.Urgency)
	}
	if !strings.Contains(res1.UrgentMessage.Body, "Magazine low (12% left)") {
		t.Fatalf("unexpected low-mag steer body: %q", res1.UrgentMessage.Body)
	}

	// Subsequent tool activity while still low-mag must NOT spam duplicate STEER messages.
	res2, err := eng.HandleToolActivity(ctx, ToolActivityInput{
		SessionID: "sess_low_1",
		Harness:   "claude",
		Event:     "pre",
		ToolName:  "run_command",
	})
	if err != nil {
		t.Fatalf("second HandleToolActivity failed: %v", err)
	}
	if !res2.LowMagazine {
		t.Fatal("expected LowMagazine=true on second call")
	}
	if res2.UrgentMessage != nil {
		t.Fatalf("expected no duplicate STEER message on second tool call, got %+v", res2.UrgentMessage)
	}
}

func TestEngine_AllTasksMergedClosesMobiusLoop(t *testing.T) {
	ctx := context.Background()
	eng, st, _, _ := setupTestEngine(t)

	// Ingest signal and auto-promote via critical severity.
	sig, _, err := eng.IngestSignal(ctx, domain.SignalIn{
		IdempotencyKey: "slack:C123:ts999",
		Source:         "slack",
		SourceRef:      "C123/ts999",
		Kind:           domain.SignalKindBug,
		Summary:        "Fix payment retry loop",
		SeverityHint:   domain.SeverityCritical,
	})
	if err != nil {
		t.Fatalf("IngestSignal failed: %v", err)
	}
	rawProp, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "prop-loop-1",
		Loop:           domain.LoopOuter,
		Kind:           "propose_candidate",
		ActorID:        "outer_mgr",
		Payload: mustJSON(t, ProposeCandidatePayload{
			Title:     "Fix payment retry loop",
			SignalIDs: []string{sig.ID},
			Kind:      domain.SignalKindBug,
			Severity:  domain.SeverityCritical,
		}),
	})
	if err != nil {
		t.Fatalf("propose_candidate failed: %v", err)
	}
	// Untrusted slack signal fails closed at Policy Gate; approve at human gate to preserve ReplyTargets.
	propRes := rawProp.(ProposeCandidateResult)
	if propRes.Decision != GateAwaitHuman {
		t.Fatalf("expected untrusted slack signal to await human gate, got %q", propRes.Decision)
	}
	wi, err := eng.DecideGate(ctx, propRes.Candidate.ID, "approve", "operator", "approved critical slack report")
	if err != nil || wi == nil {
		t.Fatalf("DecideGate(approve) failed: wi=%+v err=%v", wi, err)
	}

	// Decompose into a 2-step DAG: t_a -> t_b.
	rawTasks, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "decomp-dag-1",
		Loop:           domain.LoopInner,
		Kind:           "decompose_work_item",
		ActorID:        "inner_mgr",
		Payload: mustJSON(t, DecomposeWorkItemPayload{
			WorkItemID: wi.ID,
			Tasks: []TaskSpec{
				{ID: "t_a", Title: "Core retry backoff", Size: domain.SizeS, Priority: 10},
				{ID: "t_b", Title: "Integration tests", Size: domain.SizeS, Priority: 5, DependsOn: []string{"t_a"}},
			},
		}),
	})
	if err != nil {
		t.Fatalf("decompose_work_item failed: %v", err)
	}
	tasks := rawTasks.([]domain.Task)
	if tasks[0].Status != domain.TaskReady || tasks[1].Status != domain.TaskQueued {
		t.Fatalf("expected t_a=ready and t_b=queued, got %q and %q", tasks[0].Status, tasks[1].Status)
	}

	// Dispatch & merge t_a.
	if _, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "disp-a",
		Loop:           domain.LoopInner,
		Kind:           "dispatch",
		ActorID:        "inner_mgr",
		Payload: mustJSON(t, DispatchPayload{
			TaskID:    "t_a",
			SessionID: "sess_a",
			RepoRoot:  "/repo/pay",
			Branch:    "fix/retry-a",
		}),
	}); err != nil {
		t.Fatalf("dispatch t_a failed: %v", err)
	}
	if _, _, err := eng.UpdateTaskStatus(ctx, "t_a", domain.TaskInProgress, "", "", ""); err != nil {
		t.Fatalf("t_a in_progress failed: %v", err)
	}
	_, delOut1, err := eng.UpdateTaskStatus(ctx, "t_a", domain.TaskMerged, "https://github.com/org/pay/pull/10", "PAY-1", "merged backoff")
	if err != nil {
		t.Fatalf("t_a merged failed: %v", err)
	}
	if delOut1 != nil {
		t.Fatal("expected nil DeliveryOut while t_b is still pending")
	}

	// Verify t_b was automatically unblocked to ready!
	tb, err := st.GetTask(ctx, "t_b")
	if err != nil || tb.Status != domain.TaskReady {
		t.Fatalf("expected t_b unblocked to ready, got %q err=%v", tb.Status, err)
	}

	// Dispatch & merge t_b -> closes Möbius loop!
	if _, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "disp-b",
		Loop:           domain.LoopInner,
		Kind:           "dispatch",
		ActorID:        "inner_mgr",
		Payload: mustJSON(t, DispatchPayload{
			TaskID:    "t_b",
			SessionID: "sess_b",
			RepoRoot:  "/repo/pay",
			Branch:    "fix/retry-b",
		}),
	}); err != nil {
		t.Fatalf("dispatch t_b failed: %v", err)
	}
	if _, _, err := eng.UpdateTaskStatus(ctx, "t_b", domain.TaskInProgress, "", "", ""); err != nil {
		t.Fatalf("t_b in_progress failed: %v", err)
	}
	_, delOut2, err := eng.UpdateTaskStatus(ctx, "t_b", domain.TaskMerged, "https://github.com/org/pay/pull/11", "PAY-2", "all payment retries fixed")
	if err != nil {
		t.Fatalf("t_b merged failed: %v", err)
	}
	if delOut2 == nil {
		t.Fatal("expected non-nil DeliveryOut when final task merges")
	}
	if delOut2.WorkItemID != wi.ID || delOut2.Status != domain.DeliveryOutDelivered {
		t.Fatalf("unexpected DeliveryOut header: %+v", delOut2)
	}
	if len(delOut2.PRURLs) != 2 {
		t.Fatalf("expected 2 merged PR URLs, got %v", delOut2.PRURLs)
	}
	if len(delOut2.ReplyTargets) != 1 || delOut2.ReplyTargets[0].Source != "slack" || delOut2.ReplyTargets[0].SourceRef != "C123/ts999" {
		t.Fatalf("expected original signal ReplyTargets, got %+v", delOut2.ReplyTargets)
	}

	// Verify WorkItem transitioned to delivered and Delivery recorded DeploySlotSkippedV1 + notified.
	updatedWI, err := st.GetWorkItem(ctx, wi.ID)
	if err != nil || updatedWI.Status != domain.WorkItemDelivered {
		t.Fatalf("expected WorkItem delivered, got %q err=%v", updatedWI.Status, err)
	}
	deliveries, err := st.ListDeliveries(ctx)
	if err != nil || len(deliveries) != 1 {
		t.Fatalf("expected 1 persisted delivery, got %d err=%v", len(deliveries), err)
	}
	if deliveries[0].DeploySlotState != domain.DeploySlotSkippedV1 || deliveries[0].Status != domain.DeliveryNotified {
		t.Fatalf("expected deploy_slot=skipped_v1 & status=notified, got %+v", deliveries[0])
	}

	// Verify bus.delivery event emitted with DeliveryOut payload.
	events, err := st.EventsSince(ctx, 0, 0)
	if err != nil {
		t.Fatalf("EventsSince failed: %v", err)
	}
	foundDeliveryEv := false
	for _, ev := range events {
		if ev.Topic == "bus.delivery" && ev.Type == "delivery.out" {
			var decoded domain.DeliveryOut
			if err := json.Unmarshal(ev.Payload, &decoded); err != nil {
				t.Fatalf("unmarshal bus.delivery payload: %v", err)
			}
			if decoded.WorkItemID == wi.ID && len(decoded.PRURLs) == 2 {
				foundDeliveryEv = true
			}
		}
	}
	if !foundDeliveryEv {
		t.Fatal("expected bus.delivery event with DeliveryOut payload")
	}
}

func TestEngine_DecomposeRejectsCycle(t *testing.T) {
	ctx := context.Background()
	eng, _, _, _ := setupTestEngine(t)

	sig, _, _ := eng.IngestSignal(ctx, domain.SignalIn{
		IdempotencyKey: "cyc-1",
		Source:         "pagerduty",
		SourceRef:      "1",
		Kind:           domain.SignalKindBug,
		Summary:        "Cycle check",
		SeverityHint:   domain.SeverityCritical,
	})
	rawProp, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "prop-cyc",
		Loop:           domain.LoopOuter,
		Kind:           "propose_candidate",
		ActorID:        "outer_mgr",
		Payload: mustJSON(t, ProposeCandidatePayload{
			Title:     "Cycle check",
			SignalIDs: []string{sig.ID},
			Kind:      domain.SignalKindBug,
			Severity:  domain.SeverityCritical,
		}),
	})
	if err != nil {
		t.Fatalf("propose_candidate failed: %v", err)
	}
	wi := rawProp.(ProposeCandidateResult).WorkItem

	_, err = eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "decomp-cyc",
		Loop:           domain.LoopInner,
		Kind:           "decompose_work_item",
		ActorID:        "inner_mgr",
		Payload: mustJSON(t, DecomposeWorkItemPayload{
			WorkItemID: wi.ID,
			Tasks: []TaskSpec{
				{ID: "a", Title: "A", Size: domain.SizeS, DependsOn: []string{"b"}},
				{ID: "b", Title: "B", Size: domain.SizeS, DependsOn: []string{"a"}},
			},
		}),
	})
	if !errors.Is(err, ErrTaskCycle) {
		t.Fatalf("expected ErrTaskCycle, got %v", err)
	}
}

func TestEngine_HandleToolActivityFileLockConflict(t *testing.T) {
	ctx := context.Background()
	eng, st, _, _ := setupTestEngine(t)

	now := time.Now().UTC()
	if err := st.AcquireLock(ctx, "file:/repo/app:main.go", "sess_owner", "t_owner", 10*time.Minute, now); err != nil {
		t.Fatalf("AcquireLock failed: %v", err)
	}

	res, err := eng.HandleToolActivity(ctx, ToolActivityInput{
		SessionID:  "sess_other",
		Harness:    "agy",
		RepoRoot:   "/repo/app",
		Event:      "pre",
		ToolName:   "edit_file",
		WritePaths: []string{"main.go"},
	})
	if err != nil {
		t.Fatalf("HandleToolActivity failed: %v", err)
	}
	if res.LockConflict == nil || res.LockConflict.OwnerSession != "sess_owner" {
		t.Fatalf("expected file lock conflict held by sess_owner, got %+v", res.LockConflict)
	}
}

func TestEngine_PreemptAndDismissAndGateDecisions(t *testing.T) {
	ctx := context.Background()
	eng, st, _, _ := setupTestEngine(t)

	// Test dismiss_signal
	sig1, _, err := eng.IngestSignal(ctx, domain.SignalIn{
		IdempotencyKey: "dismiss-1",
		Source:         "twitter",
		SourceRef:      "tw-1",
		Kind:           domain.SignalKindFeedback,
		Summary:        "Spam mention",
	})
	if err != nil {
		t.Fatalf("IngestSignal failed: %v", err)
	}
	if _, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "int-dismiss-1",
		Loop:           domain.LoopOuter,
		Kind:           "dismiss_signal",
		ActorID:        "outer_mgr",
		Payload:        mustJSON(t, DismissSignalPayload{SignalID: sig1.ID, Reason: "spam"}),
	}); err != nil {
		t.Fatalf("dismiss_signal failed: %v", err)
	}
	gotSig, err := st.GetSignal(ctx, sig1.ID)
	if err != nil || gotSig.Status != domain.SignalDismissed {
		t.Fatalf("expected dismissed signal, got %q err=%v", gotSig.Status, err)
	}

	// Test preempt intent on an active task
	sig2, _, _ := eng.IngestSignal(ctx, domain.SignalIn{
		IdempotencyKey: "preempt-1",
		Source:         "pagerduty",
		SourceRef:      "INC-9",
		Kind:           domain.SignalKindBug,
		Summary:        "Hotfix",
		SeverityHint:   domain.SeverityCritical,
	})
	rawProp, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "prop-preempt",
		Loop:           domain.LoopOuter,
		Kind:           "propose_candidate",
		ActorID:        "outer_mgr",
		Payload: mustJSON(t, ProposeCandidatePayload{
			Title:     "Hotfix",
			SignalIDs: []string{sig2.ID},
			Kind:      domain.SignalKindBug,
			Severity:  domain.SeverityCritical,
		}),
	})
	if err != nil {
		t.Fatalf("propose_candidate failed: %v", err)
	}
	wi := rawProp.(ProposeCandidateResult).WorkItem
	_, _ = eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "decomp-preempt",
		Loop:           domain.LoopInner,
		Kind:           "decompose_work_item",
		ActorID:        "inner_mgr",
		Payload: mustJSON(t, DecomposeWorkItemPayload{
			WorkItemID: wi.ID,
			Tasks:      []TaskSpec{{ID: "t_pre", Title: "Work", Size: domain.SizeS}},
		}),
	})
	_, _ = eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "disp-preempt",
		Loop:           domain.LoopInner,
		Kind:           "dispatch",
		ActorID:        "inner_mgr",
		Payload: mustJSON(t, DispatchPayload{
			TaskID:    "t_pre",
			SessionID: "sess_pre",
			RepoRoot:  "/repo/x",
			Branch:    "feat/x",
		}),
	})
	if _, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "preempt-task-1",
		Loop:           domain.LoopInner,
		Kind:           "preempt",
		ActorID:        "inner_mgr",
		Payload:        mustJSON(t, PreemptPayload{TaskID: "t_pre", Reason: "P0 incoming"}),
	}); err != nil {
		t.Fatalf("preempt intent failed: %v", err)
	}
	tPre, err := st.GetTask(ctx, "t_pre")
	if err != nil || tPre.Status != domain.TaskPreempted {
		t.Fatalf("expected TaskPreempted, got %q err=%v", tPre.Status, err)
	}
	// Session should receive PREEMPT urgent message on next tool activity.
	act, err := eng.HandleToolActivity(ctx, ToolActivityInput{
		SessionID: "sess_pre",
		Harness:   "claude",
		Event:     "pre",
		ToolName:  "edit_file",
	})
	if err != nil || act.UrgentMessage == nil || act.UrgentMessage.Urgency != domain.UrgencyPreempt {
		t.Fatalf("expected PREEMPT urgent message, got %+v err=%v", act.UrgentMessage, err)
	}
}

func TestEngine_IntentIdempotencyNotBurnedOnError(t *testing.T) {
	ctx := context.Background()
	eng, _, _, _ := setupTestEngine(t)

	// First attempt with invalid payload (missing title) must fail and NOT burn idempotency key "k1".
	_, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "k1",
		Loop:           domain.LoopOuter,
		Kind:           "propose_candidate",
		ActorID:        "outer_mgr",
		Payload:        mustJSON(t, ProposeCandidatePayload{Title: ""}),
	})
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput on invalid payload, got %v", err)
	}

	// Retry with valid payload and SAME idempotency key "k1" must succeed.
	res, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "k1",
		Loop:           domain.LoopOuter,
		Kind:           "propose_candidate",
		ActorID:        "outer_mgr",
		Payload: mustJSON(t, ProposeCandidatePayload{
			Title:     "Valid candidate",
			Rationale: "Retry after validation failure",
			Kind:      domain.SignalKindFeature,
			Severity:  domain.SeverityMedium,
		}),
	})
	if err != nil {
		t.Fatalf("expected retry with same idempotency key to succeed, got %v", err)
	}
	propRes, ok := res.(ProposeCandidateResult)
	if !ok || propRes.Candidate.Title != "Valid candidate" {
		t.Fatalf("unexpected retry result: %#v", res)
	}

	// Third call with same idempotency key "k1" must be deduplicated as (nil, nil).
	dupRes, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "k1",
		Loop:           domain.LoopOuter,
		Kind:           "propose_candidate",
		ActorID:        "outer_mgr",
		Payload: mustJSON(t, ProposeCandidatePayload{
			Title: "Valid candidate",
		}),
	})
	if err != nil || dupRes != nil {
		t.Fatalf("expected deduplicated (nil, nil) on 3rd call, got (%v, %v)", dupRes, err)
	}
}

func TestEngine_PreemptReleasesLocksForRedispatch(t *testing.T) {
	ctx := context.Background()
	eng, st, _, _ := setupTestEngine(t)

	sig, _, err := eng.IngestSignal(ctx, domain.SignalIn{
		IdempotencyKey: "preempt-lock-1",
		Source:         "pagerduty",
		SourceRef:      "INC-55",
		Kind:           domain.SignalKindBug,
		Summary:        "Fix cache invalidation",
		SeverityHint:   domain.SeverityCritical,
	})
	if err != nil {
		t.Fatalf("IngestSignal failed: %v", err)
	}
	rawProp, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "prop-preempt-lock",
		Loop:           domain.LoopOuter,
		Kind:           "propose_candidate",
		ActorID:        "outer_mgr",
		Payload: mustJSON(t, ProposeCandidatePayload{
			Title:     "Fix cache invalidation",
			SignalIDs: []string{sig.ID},
			Kind:      domain.SignalKindBug,
			Severity:  domain.SeverityCritical,
		}),
	})
	if err != nil {
		t.Fatalf("propose_candidate failed: %v", err)
	}
	wi := rawProp.(ProposeCandidateResult).WorkItem
	if _, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "decomp-preempt-lock",
		Loop:           domain.LoopInner,
		Kind:           "decompose_work_item",
		ActorID:        "inner_mgr",
		Payload: mustJSON(t, DecomposeWorkItemPayload{
			WorkItemID: wi.ID,
			Tasks:      []TaskSpec{{ID: "t_pre_lock", Title: "Cache fix", Size: domain.SizeS}},
		}),
	}); err != nil {
		t.Fatalf("decompose failed: %v", err)
	}

	// Dispatch onto (repo, branch) with sess_1.
	if _, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "disp-preempt-lock-1",
		Loop:           domain.LoopInner,
		Kind:           "dispatch",
		ActorID:        "inner_mgr",
		Payload: mustJSON(t, DispatchPayload{
			TaskID:    "t_pre_lock",
			SessionID: "sess_1",
			RepoRoot:  "/repo/cache",
			Branch:    "fix/cache",
		}),
	}); err != nil {
		t.Fatalf("initial dispatch failed: %v", err)
	}

	// Preempt the task.
	if _, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "preempt-lock-cmd",
		Loop:           domain.LoopInner,
		Kind:           "preempt",
		ActorID:        "inner_mgr",
		Payload:        mustJSON(t, PreemptPayload{TaskID: "t_pre_lock", Reason: "yield for P0"}),
	}); err != nil {
		t.Fatalf("preempt failed: %v", err)
	}

	preTask, err := st.GetTask(ctx, "t_pre_lock")
	if err != nil {
		t.Fatalf("GetTask failed: %v", err)
	}
	if preTask.SessionID != "" {
		t.Fatalf("expected cleared SessionID after preempt, got %q", preTask.SessionID)
	}

	// Immediately re-dispatch the preempted task onto the SAME (repo, branch) with sess_2 -> must succeed.
	rawRedisp, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "disp-preempt-lock-2",
		Loop:           domain.LoopInner,
		Kind:           "dispatch",
		ActorID:        "inner_mgr",
		Payload: mustJSON(t, DispatchPayload{
			TaskID:    "t_pre_lock",
			SessionID: "sess_2",
			RepoRoot:  "/repo/cache",
			Branch:    "fix/cache",
		}),
	})
	if err != nil {
		t.Fatalf("re-dispatch after preempt failed: %v", err)
	}
	redisp := rawRedisp.(domain.Task)
	if redisp.Status != domain.TaskAssigned || redisp.SessionID != "sess_2" {
		t.Fatalf("expected task assigned to sess_2, got status=%q session=%q", redisp.Status, redisp.SessionID)
	}
}

func TestEngine_ConcurrentDispatchEnforcesWIPAndSlots(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "concurrent.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := config.Default()
	cfg.Plate.MaxConcurrentTasks = 2
	cfg.Arsenal = map[string]config.ArsenalConfig{
		"claude_worker": {
			Harness:                  "claude",
			Model:                    "sonnet",
			MaxSlots:                 2,
			ReserveFloorPct:          10,
			CountInteractiveSessions: true,
			SoftBudgetTurns:          100,
		},
	}

	broker := bus.NewBroker(st)
	reg := arsenal.NewRegistry(cfg.Plate, cfg.Arsenal, st)
	reg.SetProbe("claude_worker", &arsenal.StaticProbe{
		Status: domain.MagazineStatus{RemainingPct: 90, Confidence: domain.ConfidenceMeasured, Source: "test"},
	})
	eng := New(cfg, st, broker, reg, NewPolicyEvaluator(cfg.Policy), NoopV1DeploySlot{})

	sig, _, err := eng.IngestSignal(ctx, domain.SignalIn{
		IdempotencyKey: "conc-sig-1",
		Source:         "pagerduty",
		SourceRef:      "INC-99",
		Kind:           domain.SignalKindBug,
		Summary:        "Parallel batch",
		SeverityHint:   domain.SeverityCritical,
	})
	if err != nil {
		t.Fatalf("IngestSignal failed: %v", err)
	}
	rawProp, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "prop-conc",
		Loop:           domain.LoopOuter,
		Kind:           "propose_candidate",
		ActorID:        "outer_mgr",
		Payload: mustJSON(t, ProposeCandidatePayload{
			Title:     "Parallel batch",
			SignalIDs: []string{sig.ID},
			Kind:      domain.SignalKindBug,
			Severity:  domain.SeverityCritical,
		}),
	})
	if err != nil {
		t.Fatalf("propose_candidate failed: %v", err)
	}
	wi := rawProp.(ProposeCandidateResult).WorkItem

	specs := make([]TaskSpec, 6)
	for i := range specs {
		specs[i] = TaskSpec{
			ID:       "t_conc_" + string(rune('1'+i)),
			Title:    "Task",
			Size:     domain.SizeS,
			Priority: 10,
		}
	}
	if _, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "decomp-conc",
		Loop:           domain.LoopInner,
		Kind:           "decompose_work_item",
		ActorID:        "inner_mgr",
		Payload: mustJSON(t, DecomposeWorkItemPayload{
			WorkItemID: wi.ID,
			Tasks:      specs,
		}),
	}); err != nil {
		t.Fatalf("decompose failed: %v", err)
	}

	type outcome struct {
		err error
	}
	start := make(chan struct{})
	results := make(chan outcome, len(specs))
	for i, spec := range specs {
		go func(idx int, taskID string) {
			<-start
			_, err := eng.ApplyIntent(ctx, domain.Intent{
				IdempotencyKey: "disp-conc-" + taskID,
				Loop:           domain.LoopInner,
				Kind:           "dispatch",
				ActorID:        "inner_mgr",
				Payload: mustJSON(t, DispatchPayload{
					TaskID:    taskID,
					SessionID: "sess_conc_" + taskID,
				}),
			})
			results <- outcome{err: err}
		}(i, spec.ID)
	}
	close(start)

	succeeded := 0
	for range specs {
		out := <-results
		if out.err == nil {
			succeeded++
			continue
		}
		if !errors.Is(out.err, ErrWIPCapReached) && !errors.Is(out.err, arsenal.ErrNoEligibleArsenal) {
			t.Fatalf("expected ErrWIPCapReached or ErrNoEligibleArsenal for excess dispatch, got %v", out.err)
		}
	}
	if succeeded != 2 {
		t.Fatalf("expected exactly 2 dispatches to succeed under cap=2, got %d", succeeded)
	}
}

func TestEngine_IngestSignalDeterministicFallbackIdempotencyKey(t *testing.T) {
	ctx := context.Background()
	eng, _, _, _ := setupTestEngine(t)

	sig := domain.SignalIn{
		Source:    "github",
		SourceRef: "org/repo#42",
		Kind:      domain.SignalKindBug,
		Author:    "octocat",
		Summary:   "Crash on startup",
		Body:      "nil pointer dereference in init",
	}

	first, created1, err := eng.IngestSignal(ctx, sig)
	if err != nil {
		t.Fatalf("first IngestSignal failed: %v", err)
	}
	if !created1 {
		t.Fatal("expected first ingest created=true")
	}
	if !strings.HasPrefix(first.IdempotencyKey, "auto:") {
		t.Fatalf("expected auto: prefix on fallback key, got %q", first.IdempotencyKey)
	}

	second, created2, err := eng.IngestSignal(ctx, sig)
	if err != nil {
		t.Fatalf("second IngestSignal failed: %v", err)
	}
	if created2 {
		t.Fatal("expected second identical ingest without idempotency_key to return created=false")
	}
	if second.ID != first.ID {
		t.Fatalf("expected same Signal.ID on deduped retry, got %q vs %q", second.ID, first.ID)
	}
}
