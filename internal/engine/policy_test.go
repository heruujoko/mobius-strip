package engine

import (
	"context"
	"testing"

	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
)

func TestPolicyGate_FeatureRequiresHuman_CriticalBugAutoPromotes(t *testing.T) {
	eval := NewPolicyEvaluator(config.Default().Policy)

	featureCand := domain.Candidate{
		ID:       "cand_feature",
		Kind:     domain.SignalKindFeature,
		Severity: domain.SeverityMedium,
		Title:    "Add dark mode",
	}
	decision, reason := eval.EvaluatePromotion(featureCand, nil)
	if decision != GateAwaitHuman {
		t.Fatalf("expected GateAwaitHuman for feature/medium, got %q (reason=%q)", decision, reason)
	}
	if reason == "" {
		t.Fatal("expected non-empty rationale for GateAwaitHuman")
	}

	critBug := domain.Candidate{
		ID:       "cand_bug",
		Kind:     domain.SignalKindBug,
		Severity: domain.SeverityCritical,
		Title:    "Production checkout panic",
	}
	decision, reason = eval.EvaluatePromotion(critBug, nil)
	if decision != GateAutoPromote {
		t.Fatalf("expected GateAutoPromote for critical bug, got %q (reason=%q)", decision, reason)
	}
	if reason == "" {
		t.Fatal("expected non-empty rationale for GateAutoPromote")
	}
}

func TestPolicyGate_LinkedSignalSeverityAndConfiguredKindAutoPromote(t *testing.T) {
	eval := NewPolicyEvaluator(config.PolicyConfig{
		AutoPromoteKinds:      []string{"incident"},
		AutoPromoteSeverities: []string{"critical"},
	})

	// Medium candidate linked to a critical signal auto-promotes.
	cand := domain.Candidate{
		ID:       "cand_linked",
		Kind:     domain.SignalKindBug,
		Severity: domain.SeverityMedium,
	}
	signals := []domain.SignalIn{
		{ID: "sig_1", SeverityHint: domain.SeverityCritical},
	}
	decision, _ := eval.EvaluatePromotion(cand, signals)
	if decision != GateAutoPromote {
		t.Fatalf("expected GateAutoPromote when linked signal is critical, got %q", decision)
	}

	// Incident kind auto-promotes even with low severity.
	incident := domain.Candidate{
		ID:       "cand_inc",
		Kind:     domain.SignalKindIncident,
		Severity: domain.SeverityLow,
	}
	decision, _ = eval.EvaluatePromotion(incident, nil)
	if decision != GateAutoPromote {
		t.Fatalf("expected GateAutoPromote for configured auto-promote kind, got %q", decision)
	}
}

func TestDeploySlot_V1NoopPassesThroughToDeliveryOut(t *testing.T) {
	slot := NoopV1DeploySlot{}
	if slot.Name() == "" {
		t.Fatal("expected non-empty DeploySlot name")
	}
	state, err := slot.OnDelivered(context.Background(), domain.Delivery{
		ID:         "del_1",
		WorkItemID: "wi_1",
		Status:     domain.DeliveryAssembled,
	})
	if err != nil {
		t.Fatalf("OnDelivered unexpected error: %v", err)
	}
	if state != domain.DeploySlotSkippedV1 {
		t.Fatalf("expected %q, got %q", domain.DeploySlotSkippedV1, state)
	}
}
