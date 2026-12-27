package domain

import (
	"errors"
	"fmt"
)

var ErrInvalidTransition = errors.New("invalid state transition")

var signalTransitions = map[SignalStatus]map[SignalStatus]bool{
	SignalIngested: {
		SignalClustered: true,
		SignalDismissed: true,
	},
}

var candidateTransitions = map[CandidateStatus]map[CandidateStatus]bool{
	CandidateTriaging: {
		CandidateAwaitingGate: true,
		CandidateAutoPromoted: true,
		CandidateDeferred:     true,
		CandidateDismissed:    true,
	},
	CandidateAwaitingGate: {
		CandidateAutoPromoted: true,
		CandidateDeferred:     true,
		CandidateDismissed:    true,
		CandidateTriaging:     true,
	},
	CandidateDeferred: {
		CandidateTriaging:     true,
		CandidateAwaitingGate: true,
		CandidateDismissed:    true,
	},
}

var workItemTransitions = map[WorkItemStatus]map[WorkItemStatus]bool{
	WorkItemPromoted: {
		WorkItemPlanning:  true,
		WorkItemActive:    true,
		WorkItemCancelled: true,
	},
	WorkItemPlanning: {
		WorkItemActive:    true,
		WorkItemCancelled: true,
	},
	WorkItemActive: {
		WorkItemDelivered: true,
		WorkItemCancelled: true,
	},
}

var taskTransitions = map[TaskStatus]map[TaskStatus]bool{
	TaskQueued: {
		TaskReady:  true,
		TaskFailed: true,
	},
	TaskReady: {
		TaskAssigned: true,
		TaskBlocked:  true,
		TaskFailed:   true,
	},
	TaskAssigned: {
		TaskInProgress: true,
		TaskReady:      true,
		TaskPreempted:  true,
		TaskBlocked:    true,
		TaskFailed:     true,
	},
	TaskInProgress: {
		TaskBlocked:   true,
		TaskPreempted: true,
		TaskInReview:  true,
		TaskMerged:    true,
		TaskFailed:    true,
	},
	TaskBlocked: {
		TaskReady:      true,
		TaskInProgress: true,
		TaskFailed:     true,
	},
	TaskPreempted: {
		TaskReady:    true,
		TaskAssigned: true,
		TaskFailed:   true,
	},
	TaskInReview: {
		TaskInProgress: true,
		TaskBlocked:    true,
		TaskMerged:     true,
		TaskFailed:     true,
	},
	TaskFailed: {
		TaskReady: true,
	},
}

var deliveryTransitions = map[DeliveryStatus]map[DeliveryStatus]bool{
	DeliveryAssembled: {
		DeliveryNotified: true,
	},
}

var approvalTransitions = map[ApprovalStatus]map[ApprovalStatus]bool{
	ApprovalPending: {
		ApprovalApproved:      true,
		ApprovalDeferred:      true,
		ApprovalRejected:      true,
		ApprovalInfoRequested: true,
		ApprovalExpired:       true,
	},
}

func ValidateSignalTransition(from, to SignalStatus) error {
	if allowed := signalTransitions[from]; allowed != nil && allowed[to] {
		return nil
	}
	return fmt.Errorf("%w: signal %s -> %s", ErrInvalidTransition, from, to)
}

func ValidateCandidateTransition(from, to CandidateStatus) error {
	if allowed := candidateTransitions[from]; allowed != nil && allowed[to] {
		return nil
	}
	return fmt.Errorf("%w: candidate %s -> %s", ErrInvalidTransition, from, to)
}

func ValidateWorkItemTransition(from, to WorkItemStatus) error {
	if allowed := workItemTransitions[from]; allowed != nil && allowed[to] {
		return nil
	}
	return fmt.Errorf("%w: work item %s -> %s", ErrInvalidTransition, from, to)
}

func ValidateTaskTransition(from, to TaskStatus) error {
	if allowed := taskTransitions[from]; allowed != nil && allowed[to] {
		return nil
	}
	return fmt.Errorf("%w: task %s -> %s", ErrInvalidTransition, from, to)
}

func ValidateDeliveryTransition(from, to DeliveryStatus) error {
	if allowed := deliveryTransitions[from]; allowed != nil && allowed[to] {
		return nil
	}
	return fmt.Errorf("%w: delivery %s -> %s", ErrInvalidTransition, from, to)
}

func ValidateApprovalTransition(from, to ApprovalStatus) error {
	if allowed := approvalTransitions[from]; allowed != nil && allowed[to] {
		return nil
	}
	return fmt.Errorf("%w: approval %s -> %s", ErrInvalidTransition, from, to)
}
