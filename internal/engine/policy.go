package engine

import (
	"fmt"
	"strings"

	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
)

type GateDecision string

const (
	GateAutoPromote GateDecision = "auto_promote"
	GateAwaitHuman  GateDecision = "await_human"
)

type PolicyEvaluation struct {
	Decision          GateDecision `json:"decision"`
	Reason            string       `json:"reason"`
	RiskFlags         []string     `json:"risk_flags,omitempty"`
	RecommendedAction string       `json:"recommended_action,omitempty"`
}

type PolicyEvaluator struct {
	autoKinds            map[string]struct{}
	autoSeverities       map[string]struct{}
	trustedSources       map[string]struct{}
	requireTrustedSource bool
}

func NewPolicyEvaluator(cfg config.PolicyConfig) *PolicyEvaluator {
	kinds := make(map[string]struct{}, len(cfg.AutoPromoteKinds))
	for _, k := range cfg.AutoPromoteKinds {
		if norm := normalizeToken(k); norm != "" {
			kinds[norm] = struct{}{}
		}
	}
	sevs := make(map[string]struct{}, len(cfg.AutoPromoteSeverities))
	for _, s := range cfg.AutoPromoteSeverities {
		if norm := normalizeToken(s); norm != "" {
			sevs[norm] = struct{}{}
		}
	}
	return &PolicyEvaluator{
		autoKinds:            kinds,
		autoSeverities:       sevs,
		trustedSources:       make(map[string]struct{}),
		requireTrustedSource: cfg.RequireTrustedSourceForAutoPromote,
	}
}

func (p *PolicyEvaluator) WithTrustedSources(sources []string) *PolicyEvaluator {
	if p == nil {
		return nil
	}
	trusted := make(map[string]struct{}, len(sources))
	for _, s := range sources {
		if norm := normalizeToken(s); norm != "" {
			trusted[norm] = struct{}{}
		}
	}
	p.trustedSources = trusted
	return p
}

func (p *PolicyEvaluator) HasTrustedSources() bool {
	return p != nil && len(p.trustedSources) > 0
}

func (p *PolicyEvaluator) EvaluatePromotion(c domain.Candidate, signals []domain.SignalIn) (GateDecision, string) {
	ev := p.EvaluatePromotionDetailed(c, signals)
	return ev.Decision, ev.Reason
}

func (p *PolicyEvaluator) EvaluatePromotionDetailed(c domain.Candidate, signals []domain.SignalIn) PolicyEvaluation {
	if p == nil {
		return PolicyEvaluation{
			Decision:          GateAwaitHuman,
			Reason:            fmt.Sprintf("awaiting human approval at Policy Gate (kind=%q, severity=%q)", c.Kind, c.Severity),
			RecommendedAction: "review",
		}
	}

	var (
		hasInjection bool
		hasUntrusted bool
	)
	for _, sig := range signals {
		if sig.SuspectedInjection {
			hasInjection = true
		}
		if p.requireTrustedSource {
			if sig.TrustLevel == domain.TrustUntrusted {
				hasUntrusted = true
			} else if src := normalizeToken(sig.Source); src != "" && !p.isTrustedSource(src) {
				hasUntrusted = true
			}
		}
	}

	var riskFlags []string
	if hasInjection {
		riskFlags = append(riskFlags, "suspected_injection")
	}
	if hasUntrusted {
		riskFlags = append(riskFlags, "untrusted_source")
	}
	if len(riskFlags) > 0 {
		return PolicyEvaluation{
			Decision:          GateAwaitHuman,
			Reason:            fmt.Sprintf("awaiting human approval at Policy Gate: fail-closed due to risk flags [%s] (kind=%q, severity=%q)", strings.Join(riskFlags, ", "), c.Kind, c.Severity),
			RiskFlags:         riskFlags,
			RecommendedAction: "manual_review",
		}
	}

	if kind := normalizeToken(string(c.Kind)); kind != "" {
		if _, ok := p.autoKinds[kind]; ok {
			return PolicyEvaluation{
				Decision:          GateAutoPromote,
				Reason:            fmt.Sprintf("auto-promoted by policy: kind %q is in auto_promote_kinds", c.Kind),
				RecommendedAction: "auto_promote",
			}
		}
	}
	if sev := normalizeToken(string(c.Severity)); sev != "" {
		if _, ok := p.autoSeverities[sev]; ok {
			return PolicyEvaluation{
				Decision:          GateAutoPromote,
				Reason:            fmt.Sprintf("auto-promoted by policy: severity %q is in auto_promote_severities", c.Severity),
				RecommendedAction: "auto_promote",
			}
		}
	}
	for _, sig := range signals {
		if sev := normalizeToken(string(sig.SeverityHint)); sev != "" {
			if _, ok := p.autoSeverities[sev]; ok {
				return PolicyEvaluation{
					Decision:          GateAutoPromote,
					Reason:            fmt.Sprintf("auto-promoted by policy: linked signal %s has severity %q", sig.ID, sig.SeverityHint),
					RecommendedAction: "auto_promote",
				}
			}
		}
	}

	return PolicyEvaluation{
		Decision:          GateAwaitHuman,
		Reason:            fmt.Sprintf("awaiting human approval at Policy Gate (kind=%q, severity=%q)", c.Kind, c.Severity),
		RecommendedAction: "review",
	}
}

func (p *PolicyEvaluator) isTrustedSource(normalizedSource string) bool {
	_, ok := p.trustedSources[normalizedSource]
	return ok
}

func normalizeToken(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}
