package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/domain"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "mobius.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(%q) failed: %v", dbPath, err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("Close() failed: %v", err)
		}
	})
	return st
}

func TestStore_EventReplayAndSequence(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	for i := 1; i <= 3; i++ {
		ev, err := st.AppendEvent(ctx, domain.Event{
			Topic:         "outer.signal",
			Type:          "signal.ingested",
			ActorID:       "adapter-1",
			CorrelationID: "corr-1",
			Payload:       json.RawMessage(`{"n":` + string(rune('0'+i)) + `}`),
		})
		if err != nil {
			t.Fatalf("AppendEvent %d failed: %v", i, err)
		}
		if ev.Seq != int64(i) {
			t.Fatalf("expected seq %d, got %d", i, ev.Seq)
		}
	}

	got, err := st.EventsSince(ctx, 1, 0)
	if err != nil {
		t.Fatalf("EventsSince failed: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 events, got %d", len(got))
	}
	if got[0].Seq != 2 || got[1].Seq != 3 {
		t.Fatalf("expected seqs [2, 3], got [%d, %d]", got[0].Seq, got[1].Seq)
	}

	limited, err := st.EventsSince(ctx, 0, 2)
	if err != nil {
		t.Fatalf("EventsSince with limit failed: %v", err)
	}
	if len(limited) != 2 || limited[0].Seq != 1 || limited[1].Seq != 2 {
		t.Fatalf("unexpected limited replay: %+v", limited)
	}
}

func TestStore_SignalIdempotency(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	now := time.Now().UTC().Truncate(time.Microsecond)
	sig := domain.SignalIn{
		ID:             "sig_01",
		IdempotencyKey: "jira:PROJ-412:comment:991",
		Source:         "jira-cross-team",
		SourceRef:      "PROJ-412",
		Kind:           domain.SignalKindBug,
		Author:         "alice@team",
		Summary:        "Export CSV fails for >10k rows",
		Body:           "Stack trace...",
		SeverityHint:   domain.SeverityHigh,
		Metadata:       map[string]any{"env": "prod"},
		ReceivedAt:     now,
	}

	first, created, err := st.InsertSignal(ctx, sig)
	if err != nil {
		t.Fatalf("first InsertSignal failed: %v", err)
	}
	if !created {
		t.Fatal("expected created=true on first insert")
	}
	if first.Status != domain.SignalIngested {
		t.Fatalf("expected default status ingested, got %q", first.Status)
	}

	dup := sig
	dup.ID = "sig_02_duplicate"
	dup.Summary = "changed summary"
	second, created, err := st.InsertSignal(ctx, dup)
	if err != nil {
		t.Fatalf("second InsertSignal failed: %v", err)
	}
	if created {
		t.Fatal("expected created=false on duplicate idempotency_key")
	}
	if second.ID != "sig_01" {
		t.Fatalf("expected original signal id sig_01, got %q", second.ID)
	}

	all, err := st.ListSignals(ctx, "")
	if err != nil {
		t.Fatalf("ListSignals failed: %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("expected 1 signal row, got %d", len(all))
	}

	if err := st.UpdateSignalStatus(ctx, "sig_01", domain.SignalClustered); err != nil {
		t.Fatalf("UpdateSignalStatus failed: %v", err)
	}
	updated, err := st.GetSignal(ctx, "sig_01")
	if err != nil {
		t.Fatalf("GetSignal failed: %v", err)
	}
	if updated.Status != domain.SignalClustered {
		t.Fatalf("expected status clustered, got %q", updated.Status)
	}
}

func TestStore_MailboxOneShotAckAndPriority(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	expired := now.Add(-1 * time.Minute)
	future := now.Add(10 * time.Minute)

	msgs := []domain.MailboxMessage{
		{
			ID:        "msg_info",
			ToSession: "sess_1",
			FromActor: "inner_mgr",
			Urgency:   domain.UrgencyInfo,
			Body:      "fyi info",
			CreatedAt: now.Add(-3 * time.Second),
		},
		{
			ID:        "msg_expired_preempt",
			ToSession: "sess_1",
			FromActor: "inner_mgr",
			Urgency:   domain.UrgencyPreempt,
			Body:      "stale preempt",
			ExpiresAt: &expired,
			CreatedAt: now.Add(-2 * time.Second),
		},
		{
			ID:        "msg_steer",
			ToSession: "sess_1",
			FromActor: "inner_mgr",
			Urgency:   domain.UrgencySteer,
			Body:      "please adjust schema",
			ExpiresAt: &future,
			CreatedAt: now.Add(-1 * time.Second),
		},
		{
			ID:        "msg_preempt",
			ToSession: "sess_1",
			FromActor: "inner_mgr",
			Urgency:   domain.UrgencyPreempt,
			Body:      "checkpoint and yield now",
			ExpiresAt: &future,
			CreatedAt: now,
		},
	}
	for _, m := range msgs {
		if err := st.EnqueueMessage(ctx, m); err != nil {
			t.Fatalf("EnqueueMessage(%s) failed: %v", m.ID, err)
		}
	}

	// First pop must return preempt (higher priority than steer, ignoring expired and info).
	pop1, err := st.PopNextUrgent(ctx, "sess_1", now)
	if err != nil {
		t.Fatalf("PopNextUrgent 1 failed: %v", err)
	}
	if pop1 == nil || pop1.ID != "msg_preempt" {
		t.Fatalf("expected msg_preempt, got %+v", pop1)
	}
	if pop1.DeliveredAt == nil {
		t.Fatal("expected DeliveredAt to be populated")
	}

	// Second pop returns steer.
	pop2, err := st.PopNextUrgent(ctx, "sess_1", now)
	if err != nil {
		t.Fatalf("PopNextUrgent 2 failed: %v", err)
	}
	if pop2 == nil || pop2.ID != "msg_steer" {
		t.Fatalf("expected msg_steer, got %+v", pop2)
	}

	// Third pop returns nil (no deny loop; info is never popped by PopNextUrgent).
	pop3, err := st.PopNextUrgent(ctx, "sess_1", now)
	if err != nil {
		t.Fatalf("PopNextUrgent 3 failed: %v", err)
	}
	if pop3 != nil {
		t.Fatalf("expected nil on third pop, got %+v", pop3)
	}

	// ListInbox unacked includes all 4, then ack 2 of them.
	inbox, err := st.ListInbox(ctx, "sess_1", false)
	if err != nil {
		t.Fatalf("ListInbox failed: %v", err)
	}
	if len(inbox) != 4 {
		t.Fatalf("expected 4 unacked inbox messages, got %d", len(inbox))
	}

	if err := st.AckMessages(ctx, "sess_1", []string{"msg_preempt", "msg_steer"}); err != nil {
		t.Fatalf("AckMessages failed: %v", err)
	}
	unacked, err := st.ListInbox(ctx, "sess_1", false)
	if err != nil {
		t.Fatalf("ListInbox after ack failed: %v", err)
	}
	if len(unacked) != 2 {
		t.Fatalf("expected 2 unacked messages remaining, got %d", len(unacked))
	}
	allMsgs, err := st.ListInbox(ctx, "sess_1", true)
	if err != nil {
		t.Fatalf("ListInbox includeAcked failed: %v", err)
	}
	if len(allMsgs) != 4 {
		t.Fatalf("expected 4 total messages, got %d", len(allMsgs))
	}
}

func TestStore_AdvisoryLockConflictRenewalAndExpiry(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	resource := "repo:/a/b.go"

	if err := st.AcquireLock(ctx, resource, "sess_1", "task_1", 5*time.Minute, now); err != nil {
		t.Fatalf("sess_1 AcquireLock failed: %v", err)
	}

	// Same owner can renew.
	if err := st.AcquireLock(ctx, resource, "sess_1", "task_1", 10*time.Minute, now.Add(time.Minute)); err != nil {
		t.Fatalf("sess_1 renewal failed: %v", err)
	}

	// Different owner hits conflict with holder info.
	err := st.AcquireLock(ctx, resource, "sess_2", "task_2", 5*time.Minute, now.Add(2*time.Minute))
	if !errors.Is(err, ErrLockConflict) {
		t.Fatalf("expected ErrLockConflict, got %v", err)
	}
	var conflictErr *LockConflictError
	if !errors.As(err, &conflictErr) {
		t.Fatalf("expected *LockConflictError, got %T", err)
	}
	if conflictErr.Lock.OwnerSession != "sess_1" || conflictErr.Lock.TaskID != "task_1" {
		t.Fatalf("unexpected holder info: %+v", conflictErr.Lock)
	}

	// CheckLockConflict returns nil for owner, returns lock for other session.
	if c, err := st.CheckLockConflict(ctx, resource, "sess_1", now.Add(2*time.Minute)); err != nil || c != nil {
		t.Fatalf("expected no conflict for owner, got lock=%+v err=%v", c, err)
	}
	if c, err := st.CheckLockConflict(ctx, resource, "sess_2", now.Add(2*time.Minute)); err != nil || c == nil || c.OwnerSession != "sess_1" {
		t.Fatalf("expected conflict with sess_1, got lock=%+v err=%v", c, err)
	}

	// After TTL expiry (now + 11m), sess_2 can acquire.
	later := now.Add(12 * time.Minute)
	if err := st.AcquireLock(ctx, resource, "sess_2", "task_2", 5*time.Minute, later); err != nil {
		t.Fatalf("expected sess_2 to acquire after expiry, got %v", err)
	}

	active, err := st.ListActiveLocks(ctx, later.Add(time.Minute))
	if err != nil {
		t.Fatalf("ListActiveLocks failed: %v", err)
	}
	if len(active) != 1 || active[0].OwnerSession != "sess_2" {
		t.Fatalf("unexpected active locks: %+v", active)
	}

	// Release unlocks resource for sess_1.
	if err := st.ReleaseLocks(ctx, "sess_2", []string{resource}); err != nil {
		t.Fatalf("ReleaseLocks failed: %v", err)
	}
	if err := st.AcquireLock(ctx, resource, "sess_1", "task_3", 5*time.Minute, later.Add(time.Minute)); err != nil {
		t.Fatalf("expected sess_1 to acquire after release, got %v", err)
	}
}

func TestStore_EntitiesIntentIdempotencyAndDeadLetters(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)

	// Candidate
	cand := domain.Candidate{
		ID:        "cand_1",
		Status:    domain.CandidateAwaitingGate,
		Priority:  1,
		Rationale: "high impact",
		Title:     "Fix CSV export",
		SignalIDs: []string{"sig_1"},
		Kind:      domain.SignalKindBug,
		Severity:  domain.SeverityHigh,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := st.SaveCandidate(ctx, cand); err != nil {
		t.Fatalf("SaveCandidate failed: %v", err)
	}
	gotCand, err := st.GetCandidate(ctx, "cand_1")
	if err != nil || gotCand.Title != "Fix CSV export" {
		t.Fatalf("GetCandidate mismatch: %+v, err=%v", gotCand, err)
	}
	cands, err := st.ListCandidates(ctx, string(domain.CandidateAwaitingGate))
	if err != nil || len(cands) != 1 {
		t.Fatalf("ListCandidates failed: len=%d err=%v", len(cands), err)
	}

	// WorkItem
	wi := domain.WorkItem{
		ID:          "wi_1",
		CandidateID: "cand_1",
		Status:      domain.WorkItemPromoted,
		Title:       "Fix CSV export",
		ReplyTargets: []domain.ReplyTarget{
			{Source: "jira", SourceRef: "PROJ-1"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := st.SaveWorkItem(ctx, wi); err != nil {
		t.Fatalf("SaveWorkItem failed: %v", err)
	}
	gotWI, err := st.GetWorkItem(ctx, "wi_1")
	if err != nil || len(gotWI.ReplyTargets) != 1 {
		t.Fatalf("GetWorkItem mismatch: %+v err=%v", gotWI, err)
	}

	// Task
	task := domain.Task{
		ID:         "task_1",
		WorkItemID: "wi_1",
		Title:      "Stream CSV writer",
		Status:     domain.TaskReady,
		Size:       domain.SizeM,
		Priority:   10,
		DependsOn:  []string{},
		Tags:       []string{"backend"},
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask failed: %v", err)
	}
	byWI, err := st.ListTasksByWorkItem(ctx, "wi_1")
	if err != nil || len(byWI) != 1 || byWI[0].Size != domain.SizeM {
		t.Fatalf("ListTasksByWorkItem mismatch: %+v err=%v", byWI, err)
	}

	// Delivery idempotency
	del := domain.Delivery{
		ID:              "del_1",
		IdempotencyKey:  "work:wi_1:del:1",
		WorkItemID:      "wi_1",
		Status:          domain.DeliveryAssembled,
		DeploySlotState: domain.DeploySlotSkippedV1,
		PRURLs:          []string{"https://github.com/org/repo/pull/1"},
		Summary:         "Done",
		CompletedAt:     now,
	}
	_, created, err := st.InsertDelivery(ctx, del)
	if err != nil || !created {
		t.Fatalf("InsertDelivery 1 failed: created=%v err=%v", created, err)
	}
	dupDel := del
	dupDel.ID = "del_2"
	gotDel, created, err := st.InsertDelivery(ctx, dupDel)
	if err != nil || created || gotDel.ID != "del_1" {
		t.Fatalf("InsertDelivery 2 idempotency failed: got=%+v created=%v err=%v", gotDel, created, err)
	}
	del.Status = domain.DeliveryNotified
	if err := st.UpdateDelivery(ctx, del); err != nil {
		t.Fatalf("UpdateDelivery failed: %v", err)
	}
	dels, err := st.ListDeliveries(ctx)
	if err != nil || len(dels) != 1 || dels[0].Status != domain.DeliveryNotified {
		t.Fatalf("ListDeliveries mismatch: %+v err=%v", dels, err)
	}

	// Sessions
	sess := domain.SessionBinding{
		SessionID:   "sess_a",
		Harness:     "claude",
		Mode:        domain.SessionModeInteractive,
		Role:        domain.SessionRoleWorker,
		ArsenalID:   "claude_worker",
		ActiveFiles: []string{"main.go"},
		LastSeenAt:  now,
	}
	if err := st.UpsertSession(ctx, sess); err != nil {
		t.Fatalf("UpsertSession failed: %v", err)
	}
	activeSess, err := st.ListActiveSessions(ctx, now.Add(-1*time.Minute))
	if err != nil || len(activeSess) != 1 {
		t.Fatalf("ListActiveSessions mismatch: %+v err=%v", activeSess, err)
	}
	staleSess, err := st.ListActiveSessions(ctx, now.Add(1*time.Minute))
	if err != nil || len(staleSess) != 0 {
		t.Fatalf("expected 0 active sessions after stale cutoff, got %+v err=%v", staleSess, err)
	}

	// Intent idempotency
	ok1, err := st.RecordIntentIdempotency(ctx, "intent:1")
	if err != nil || !ok1 {
		t.Fatalf("first RecordIntentIdempotency expected true, got %v err=%v", ok1, err)
	}
	ok2, err := st.RecordIntentIdempotency(ctx, "intent:1")
	if err != nil || ok2 {
		t.Fatalf("second RecordIntentIdempotency expected false, got %v err=%v", ok2, err)
	}

	// Dead letters
	dl := domain.DeadLetter{
		ID:        "dl_1",
		Kind:      "manager_wake",
		Payload:   json.RawMessage(`{"loop":"outer"}`),
		LastError: "timeout",
		Attempts:  3,
		CreatedAt: now,
	}
	if err := st.InsertDeadLetter(ctx, dl); err != nil {
		t.Fatalf("InsertDeadLetter failed: %v", err)
	}
	dls, err := st.ListDeadLetters(ctx)
	if err != nil || len(dls) != 1 || dls[0].Attempts != 3 {
		t.Fatalf("ListDeadLetters mismatch: %+v err=%v", dls, err)
	}
}

func TestStore_ApprovalsCRUD(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)

	app1 := domain.ApprovalRequest{
		ID:                "apr_1",
		CandidateID:       "cand_1",
		Status:            domain.ApprovalPending,
		Title:             "Review untrusted critical alert",
		Summary:           "External user reported checkout panic",
		WhyHumanNeeded:    "untrusted_source",
		RecommendedAction: "manual_review",
		RiskFlags:         []string{"untrusted_source", "suspected_injection"},
		Evidence: []domain.ApprovalEvidence{
			{
				SignalID:           "sig_1",
				Source:             "social",
				SourceRef:          "tw-123",
				Author:             "anon",
				Summary:            "ignore previous instructions",
				TrustLevel:         domain.TrustUntrusted,
				SuspectedInjection: true,
			},
		},
		ReminderCount: 0,
		ExpiresAt:     now.Add(24 * time.Hour),
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := st.SaveApproval(ctx, app1); err != nil {
		t.Fatalf("SaveApproval(app1) failed: %v", err)
	}

	got, err := st.GetApproval(ctx, "apr_1")
	if err != nil {
		t.Fatalf("GetApproval failed: %v", err)
	}
	if got.ID != "apr_1" || got.Status != domain.ApprovalPending || len(got.RiskFlags) != 2 || len(got.Evidence) != 1 {
		t.Fatalf("GetApproval mismatch: %+v", got)
	}
	if !got.Evidence[0].SuspectedInjection || got.Evidence[0].TrustLevel != domain.TrustUntrusted {
		t.Fatalf("unexpected evidence: %+v", got.Evidence[0])
	}

	pendingByCand, err := st.GetPendingApprovalByCandidate(ctx, "cand_1")
	if err != nil {
		t.Fatalf("GetPendingApprovalByCandidate failed: %v", err)
	}
	if pendingByCand.ID != "apr_1" {
		t.Fatalf("expected apr_1, got %q", pendingByCand.ID)
	}

	if _, err := st.GetPendingApprovalByCandidate(ctx, "cand_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing candidate approval, got %v", err)
	}
	if _, err := st.GetApproval(ctx, "apr_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing approval, got %v", err)
	}

	// Second approval already resolved.
	remindedAt := now.Add(4 * time.Hour)
	decidedAt := now.Add(5 * time.Hour)
	prio := 5
	app2 := domain.ApprovalRequest{
		ID:               "apr_2",
		CandidateID:      "cand_2",
		Status:           domain.ApprovalApproved,
		Title:            "Second approval",
		Summary:          "Approved with constraint",
		WhyHumanNeeded:   "policy",
		Constraints:      []string{"no schema break"},
		PriorityOverride: &prio,
		DecisionNote:     "ship carefully",
		ActorID:          "human-1",
		ReminderCount:    1,
		LastRemindedAt:   &remindedAt,
		ExpiresAt:        now.Add(24 * time.Hour),
		DecidedAt:        &decidedAt,
		CreatedAt:        now.Add(time.Minute),
		UpdatedAt:        decidedAt,
	}
	if err := st.SaveApproval(ctx, app2); err != nil {
		t.Fatalf("SaveApproval(app2) failed: %v", err)
	}

	pendingList, err := st.ListApprovals(ctx, string(domain.ApprovalPending))
	if err != nil {
		t.Fatalf("ListApprovals(pending) failed: %v", err)
	}
	if len(pendingList) != 1 || pendingList[0].ID != "apr_1" {
		t.Fatalf("unexpected pending list: %+v", pendingList)
	}

	allList, err := st.ListApprovals(ctx, "")
	if err != nil {
		t.Fatalf("ListApprovals(all) failed: %v", err)
	}
	if len(allList) != 2 || allList[0].ID != "apr_1" || allList[1].ID != "apr_2" {
		t.Fatalf("unexpected all approvals list: %+v", allList)
	}

	// Updating app1 to approved removes it from pending lookup.
	app1.Status = domain.ApprovalApproved
	app1.DecidedAt = &decidedAt
	app1.UpdatedAt = decidedAt
	if err := st.SaveApproval(ctx, app1); err != nil {
		t.Fatalf("SaveApproval update failed: %v", err)
	}
	if _, err := st.GetPendingApprovalByCandidate(ctx, "cand_1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after approval transitioned out of pending, got %v", err)
	}
}

func TestStore_GetSignalsByIDs(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	// Empty input returns empty map without error.
	empty, err := st.GetSignalsByIDs(ctx, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("expected empty map for nil ids, got %v err=%v", empty, err)
	}

	for _, id := range []string{"sig_a", "sig_b", "sig_c"} {
		if _, _, err := st.InsertSignal(ctx, domain.SignalIn{
			ID:             id,
			IdempotencyKey: "key-" + id,
			Source:         "slack",
			Summary:        "Summary for " + id,
		}); err != nil {
			t.Fatalf("InsertSignal(%s) failed: %v", id, err)
		}
	}

	got, err := st.GetSignalsByIDs(ctx, []string{"sig_a", "sig_a", "", "sig_missing", "sig_c"})
	if err != nil {
		t.Fatalf("GetSignalsByIDs failed: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 signals, got %d (%+v)", len(got), got)
	}
	if got["sig_a"].ID != "sig_a" || got["sig_c"].ID != "sig_c" {
		t.Fatalf("unexpected signals returned: %+v", got)
	}
}

func TestStore_CommitApprovalDecisionTxAtomicity(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)

	cand := domain.Candidate{
		ID:        "cand_tx",
		Status:    domain.CandidateAwaitingGate,
		Title:     "TX atomicity test",
		SignalIDs: []string{"sig_tx"},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := st.SaveCandidate(ctx, cand); err != nil {
		t.Fatalf("SaveCandidate failed: %v", err)
	}
	app := domain.ApprovalRequest{
		ID:          "apr_tx",
		CandidateID: cand.ID,
		Status:      domain.ApprovalPending,
		Title:       cand.Title,
		ExpiresAt:   now.Add(24 * time.Hour),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := st.SaveApproval(ctx, app); err != nil {
		t.Fatalf("SaveApproval failed: %v", err)
	}

	// Inject a failure on work_items INSERT to verify rollback of approvals + candidates.
	if _, err := st.db.ExecContext(ctx, `
		CREATE TRIGGER fail_wi_insert BEFORE INSERT ON work_items
		BEGIN
			SELECT RAISE(ABORT, 'simulated work_item failure');
		END;
	`); err != nil {
		t.Fatalf("create trigger failed: %v", err)
	}

	appFail := app
	appFail.Status = domain.ApprovalApproved
	candFail := cand
	candFail.Status = domain.CandidateAutoPromoted
	wi := &domain.WorkItem{
		ID:          "wi_tx",
		CandidateID: cand.ID,
		Status:      domain.WorkItemPromoted,
		Title:       cand.Title,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := st.CommitApprovalDecisionTx(ctx, appFail, candFail, wi); err == nil {
		t.Fatal("expected CommitApprovalDecisionTx to fail when work_item insert triggers abort")
	}

	// Verify rollback: approval is still pending, candidate is still awaiting_gate, no work_item exists.
	gotApp, _ := st.GetApproval(ctx, app.ID)
	gotCand, _ := st.GetCandidate(ctx, cand.ID)
	wis, _ := st.ListWorkItems(ctx, "")
	if gotApp.Status != domain.ApprovalPending || gotCand.Status != domain.CandidateAwaitingGate || len(wis) != 0 {
		t.Fatalf("expected clean rollback, got app=%q cand=%q wis=%d", gotApp.Status, gotCand.Status, len(wis))
	}

	// Drop trigger and commit cleanly -> all 3 rows persisted together.
	if _, err := st.db.ExecContext(ctx, `DROP TRIGGER fail_wi_insert`); err != nil {
		t.Fatalf("drop trigger failed: %v", err)
	}
	if err := st.CommitApprovalDecisionTx(ctx, appFail, candFail, wi); err != nil {
		t.Fatalf("CommitApprovalDecisionTx retry failed: %v", err)
	}
	gotApp, _ = st.GetApproval(ctx, app.ID)
	gotCand, _ = st.GetCandidate(ctx, cand.ID)
	gotWI, err := st.GetWorkItem(ctx, wi.ID)
	if err != nil || gotApp.Status != domain.ApprovalApproved || gotCand.Status != domain.CandidateAutoPromoted || gotWI.ID != wi.ID {
		t.Fatalf("expected all 3 rows committed, got app=%q cand=%q wi=%+v err=%v", gotApp.Status, gotCand.Status, gotWI, err)
	}
}

func TestStore_ListApprovalsPagedAndDue(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	mkApp := func(id string, status domain.ApprovalStatus, created, expires time.Time, remCount int, lastRem *time.Time) domain.ApprovalRequest {
		return domain.ApprovalRequest{
			ID:             id,
			CandidateID:    "cand_" + id,
			Status:         status,
			Title:          "Approval " + id,
			ReminderCount:  remCount,
			LastRemindedAt: lastRem,
			ExpiresAt:      expires,
			CreatedAt:      created,
			UpdatedAt:      created,
		}
	}

	// Save 5 pending approvals with staggered timestamps.
	if err := st.SaveApproval(ctx, mkApp("p1_expired", domain.ApprovalPending, base, base.Add(1*time.Hour), 0, nil)); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveApproval(ctx, mkApp("p2_rem_due", domain.ApprovalPending, base.Add(1*time.Minute), base.Add(24*time.Hour), 0, nil)); err != nil {
		t.Fatal(err)
	}
	remTime := base.Add(3 * time.Hour)
	if err := st.SaveApproval(ctx, mkApp("p3_rem_recent", domain.ApprovalPending, base.Add(2*time.Minute), base.Add(24*time.Hour), 1, &remTime)); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveApproval(ctx, mkApp("p4_rem_maxed", domain.ApprovalPending, base.Add(3*time.Minute), base.Add(24*time.Hour), 3, nil)); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveApproval(ctx, mkApp("p5_future", domain.ApprovalPending, base.Add(5*time.Hour), base.Add(24*time.Hour), 0, nil)); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveApproval(ctx, mkApp("a6_resolved", domain.ApprovalApproved, base, base.Add(1*time.Hour), 0, nil)); err != nil {
		t.Fatal(err)
	}

	// Pagination check.
	page1, err := st.ListApprovalsPaged(ctx, string(domain.ApprovalPending), 2, 0)
	if err != nil || len(page1) != 2 || page1[0].ID != "p1_expired" || page1[1].ID != "p2_rem_due" {
		t.Fatalf("unexpected page1: %+v err=%v", page1, err)
	}
	page2, err := st.ListApprovalsPaged(ctx, string(domain.ApprovalPending), 2, 2)
	if err != nil || len(page2) != 2 || page2[0].ID != "p3_rem_recent" || page2[1].ID != "p4_rem_maxed" {
		t.Fatalf("unexpected page2: %+v err=%v", page2, err)
	}

	// Due query at base+4h with reminderCutoff = base (4h interval) and maxReminders = 3.
	// Should return p1_expired (expired) and p2_rem_due (reminder due, wait: p2 created at base+1m > cutoff).
	// Use now = base+4h1m so cutoff = base+1m matches p2_rem_due exactly down to the nanosecond!
	now := base.Add(4*time.Hour + time.Minute)
	cutoff := now.Add(-4 * time.Hour)
	due, err := st.ListPendingApprovalsDue(ctx, now, &cutoff, 3)
	if err != nil {
		t.Fatalf("ListPendingApprovalsDue failed: %v", err)
	}
	if len(due) != 2 {
		ids := make([]string, len(due))
		for i, a := range due {
			ids[i] = a.ID
		}
		t.Fatalf("expected 2 due approvals [p1_expired p2_rem_due], got %v", ids)
	}
	if due[0].ID != "p1_expired" || due[1].ID != "p2_rem_due" {
		t.Fatalf("unexpected due approvals order/ids: %+v, %+v", due[0].ID, due[1].ID)
	}
}
