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

func TestPolicyGate_UntrustedCriticalSpoofAndInjectionFailClosed(t *testing.T) {
	cfg := config.Default().Policy
	eval := NewPolicyEvaluator(cfg).WithTrustedSources(config.Default().Triage.TrustedSources)

	// Untrusted social signal spoofing severity_hint=critical must fail closed.
	spoofCand := domain.Candidate{
		ID:       "cand_spoof",
		Kind:     domain.SignalKindIncident,
		Severity: domain.SeverityCritical,
		Title:    "Fake critical outage",
	}
	spoofSignals := []domain.SignalIn{
		{
			ID:           "sig_spoof",
			Source:       "social",
			SeverityHint: domain.SeverityCritical,
			TrustLevel:   domain.TrustUntrusted,
		},
	}
	res := eval.EvaluatePromotionDetailed(spoofCand, spoofSignals)
	if res.Decision != GateAwaitHuman {
		t.Fatalf("expected GateAwaitHuman for untrusted critical spoof, got %q (reason=%q)", res.Decision, res.Reason)
	}
	if !hasRiskFlag(res.RiskFlags, "untrusted_source") {
		t.Fatalf("expected risk_flags to include untrusted_source, got %v", res.RiskFlags)
	}

	// Non-empty source not in trusted_sources fails closed even if TrustLevel is empty.
	unlistedSource := eval.EvaluatePromotionDetailed(spoofCand, []domain.SignalIn{
		{
			ID:           "sig_unlisted",
			Source:       "jira-cross-team",
			SeverityHint: domain.SeverityCritical,
		},
	})
	if unlistedSource.Decision != GateAwaitHuman || !hasRiskFlag(unlistedSource.RiskFlags, "untrusted_source") {
		t.Fatalf("expected fail-closed untrusted_source for unlisted source, got %+v", unlistedSource)
	}

	// Suspected prompt injection fails closed with both flags when untrusted.
	injRes := eval.EvaluatePromotionDetailed(spoofCand, []domain.SignalIn{
		{
			ID:                 "sig_inj",
			Source:             "social",
			SeverityHint:       domain.SeverityCritical,
			TrustLevel:         domain.TrustUntrusted,
			SuspectedInjection: true,
		},
	})
	if injRes.Decision != GateAwaitHuman {
		t.Fatalf("expected GateAwaitHuman for suspected injection, got %q", injRes.Decision)
	}
	if !hasRiskFlag(injRes.RiskFlags, "suspected_injection") || !hasRiskFlag(injRes.RiskFlags, "untrusted_source") {
		t.Fatalf("expected suspected_injection and untrusted_source flags, got %v", injRes.RiskFlags)
	}

	// Even when RequireTrustedSourceForAutoPromote=false, suspected_injection MUST still fail closed!
	noTrustReq := NewPolicyEvaluator(config.PolicyConfig{
		AutoPromoteSeverities:              []string{"critical"},
		RequireTrustedSourceForAutoPromote: false,
	}).WithTrustedSources(config.Default().Triage.TrustedSources)
	injNoTrust := noTrustReq.EvaluatePromotionDetailed(spoofCand, []domain.SignalIn{
		{
			ID:                 "sig_inj2",
			Source:             "pagerduty",
			SeverityHint:       domain.SeverityCritical,
			TrustLevel:         domain.TrustTrusted,
			SuspectedInjection: true,
		},
	})
	if injNoTrust.Decision != GateAwaitHuman || !hasRiskFlag(injNoTrust.RiskFlags, "suspected_injection") {
		t.Fatalf("expected suspected_injection to always fail closed, got %+v", injNoTrust)
	}

	// Trusted critical signal DOES auto-promote.
	trustedRes := eval.EvaluatePromotionDetailed(spoofCand, []domain.SignalIn{
		{
			ID:           "sig_pd",
			Source:       "pagerduty",
			SeverityHint: domain.SeverityCritical,
			TrustLevel:   domain.TrustTrusted,
		},
	})
	if trustedRes.Decision != GateAutoPromote {
		t.Fatalf("expected GateAutoPromote for trusted critical signal, got %+v", trustedRes)
	}
	if len(trustedRes.RiskFlags) != 0 {
		t.Fatalf("expected no risk flags for trusted signal, got %v", trustedRes.RiskFlags)
	}
}

func hasRiskFlag(flags []string, target string) bool {
	for _, f := range flags {
		if f == target {
			return true
		}
	}
	return false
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
