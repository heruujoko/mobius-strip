package domain

import "testing"

func TestCandidateTransitions(t *testing.T) {
	valid := [][2]CandidateStatus{
		{CandidateTriaging, CandidateAwaitingGate},
		{CandidateTriaging, CandidateAutoPromoted},
		{CandidateTriaging, CandidateDeferred},
		{CandidateTriaging, CandidateDismissed},
		{CandidateAwaitingGate, CandidateAutoPromoted},
		{CandidateAwaitingGate, CandidateDeferred},
		{CandidateAwaitingGate, CandidateDismissed},
		{CandidateAwaitingGate, CandidateTriaging},
		{CandidateDeferred, CandidateTriaging},
		{CandidateDeferred, CandidateAwaitingGate},
		{CandidateDeferred, CandidateDismissed},
	}
	for _, pair := range valid {
		if err := ValidateCandidateTransition(pair[0], pair[1]); err != nil {
			t.Errorf("expected %s -> %s valid, got %v", pair[0], pair[1], err)
		}
	}

	invalid := [][2]CandidateStatus{
		{CandidateDismissed, CandidateAutoPromoted},
		{CandidateDismissed, CandidateTriaging},
		{CandidateAutoPromoted, CandidateDeferred},
		{CandidateTriaging, CandidateTriaging},
	}
	for _, pair := range invalid {
		if err := ValidateCandidateTransition(pair[0], pair[1]); err == nil {
			t.Errorf("expected %s -> %s rejected, got nil", pair[0], pair[1])
		}
	}
}

func TestWorkItemTransitions(t *testing.T) {
	valid := [][2]WorkItemStatus{
		{WorkItemPromoted, WorkItemPlanning},
		{WorkItemPromoted, WorkItemActive},
		{WorkItemPromoted, WorkItemCancelled},
		{WorkItemPlanning, WorkItemActive},
		{WorkItemPlanning, WorkItemCancelled},
		{WorkItemActive, WorkItemDelivered},
		{WorkItemActive, WorkItemCancelled},
	}
	for _, pair := range valid {
		if err := ValidateWorkItemTransition(pair[0], pair[1]); err != nil {
			t.Errorf("expected %s -> %s valid, got %v", pair[0], pair[1], err)
		}
	}

	invalid := [][2]WorkItemStatus{
		{WorkItemDelivered, WorkItemActive},
		{WorkItemCancelled, WorkItemPlanning},
		{WorkItemPromoted, WorkItemDelivered},
	}
	for _, pair := range invalid {
		if err := ValidateWorkItemTransition(pair[0], pair[1]); err == nil {
			t.Errorf("expected %s -> %s rejected, got nil", pair[0], pair[1])
		}
	}
}

func TestTaskTransitions(t *testing.T) {
	valid := [][2]TaskStatus{
		{TaskQueued, TaskReady},
		{TaskReady, TaskAssigned},
		{TaskAssigned, TaskInProgress},
		{TaskInProgress, TaskBlocked},
		{TaskInProgress, TaskPreempted},
		{TaskInProgress, TaskInReview},
		{TaskInProgress, TaskMerged},
		{TaskInProgress, TaskFailed},
		{TaskPreempted, TaskReady},
		{TaskBlocked, TaskReady},
		{TaskInReview, TaskMerged},
		{TaskInReview, TaskInProgress},
		{TaskFailed, TaskReady},
	}
	for _, pair := range valid {
		if err := ValidateTaskTransition(pair[0], pair[1]); err != nil {
			t.Errorf("expected %s -> %s valid, got %v", pair[0], pair[1], err)
		}
	}

	invalid := [][2]TaskStatus{
		{TaskMerged, TaskInProgress},
		{TaskMerged, TaskFailed},
		{TaskQueued, TaskMerged},
		{TaskReady, TaskMerged},
	}
	for _, pair := range invalid {
		if err := ValidateTaskTransition(pair[0], pair[1]); err == nil {
			t.Errorf("expected %s -> %s rejected, got nil", pair[0], pair[1])
		}
	}
}

func TestDeliveryTransitions(t *testing.T) {
	if err := ValidateDeliveryTransition(DeliveryAssembled, DeliveryNotified); err != nil {
		t.Fatalf("expected assembled -> notified valid, got %v", err)
	}
	if err := ValidateDeliveryTransition(DeliveryNotified, DeliveryAssembled); err == nil {
		t.Fatal("expected notified -> assembled rejected")
	}
}

func TestTaskSizeValidation(t *testing.T) {
	for _, s := range []TaskSize{SizeS, SizeM, SizeL, SizeXL} {
		if !s.Valid() {
			t.Fatalf("expected %q valid", s)
		}
	}
	if TaskSize("XXL").Valid() {
		t.Fatal("expected XXL invalid")
	}
	if TaskSize("").Valid() {
		t.Fatal("expected empty size invalid")
	}
}

func TestApprovalTransitions(t *testing.T) {
	valid := [][2]ApprovalStatus{
		{ApprovalPending, ApprovalApproved},
		{ApprovalPending, ApprovalDeferred},
		{ApprovalPending, ApprovalRejected},
		{ApprovalPending, ApprovalInfoRequested},
		{ApprovalPending, ApprovalExpired},
	}
	for _, pair := range valid {
		if err := ValidateApprovalTransition(pair[0], pair[1]); err != nil {
			t.Errorf("expected %s -> %s valid, got %v", pair[0], pair[1], err)
		}
	}

	terminals := []ApprovalStatus{
		ApprovalApproved,
		ApprovalDeferred,
		ApprovalRejected,
		ApprovalInfoRequested,
		ApprovalExpired,
	}
	targets := []ApprovalStatus{
		ApprovalPending,
		ApprovalApproved,
		ApprovalDeferred,
		ApprovalRejected,
		ApprovalInfoRequested,
		ApprovalExpired,
	}
	for _, from := range terminals {
		for _, to := range targets {
			if err := ValidateApprovalTransition(from, to); err == nil {
				t.Errorf("expected %s -> %s rejected, got nil", from, to)
			}
		}
	}
	if err := ValidateApprovalTransition(ApprovalPending, ApprovalPending); err == nil {
		t.Error("expected pending -> pending rejected, got nil")
	}
}
