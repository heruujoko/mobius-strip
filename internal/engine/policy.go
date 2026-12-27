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

type PolicyEvaluator struct {
	autoKinds      map[string]struct{}
	autoSeverities map[string]struct{}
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
		autoKinds:      kinds,
		autoSeverities: sevs,
	}
}

func (p *PolicyEvaluator) EvaluatePromotion(c domain.Candidate, signals []domain.SignalIn) (GateDecision, string) {
	if p != nil {
		if kind := normalizeToken(string(c.Kind)); kind != "" {
			if _, ok := p.autoKinds[kind]; ok {
				return GateAutoPromote, fmt.Sprintf("auto-promoted by policy: kind %q is in auto_promote_kinds", c.Kind)
			}
		}
		if sev := normalizeToken(string(c.Severity)); sev != "" {
			if _, ok := p.autoSeverities[sev]; ok {
				return GateAutoPromote, fmt.Sprintf("auto-promoted by policy: severity %q is in auto_promote_severities", c.Severity)
			}
		}
		for _, sig := range signals {
			if sev := normalizeToken(string(sig.SeverityHint)); sev != "" {
				if _, ok := p.autoSeverities[sev]; ok {
					return GateAutoPromote, fmt.Sprintf("auto-promoted by policy: linked signal %s has severity %q", sig.ID, sig.SeverityHint)
				}
			}
		}
	}
	return GateAwaitHuman, fmt.Sprintf("awaiting human approval at Policy Gate (kind=%q, severity=%q)", c.Kind, c.Severity)
}

func normalizeToken(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}
