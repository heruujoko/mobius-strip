package triage

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
)

const (
	ActionRouteToLLM          = "route_to_llm"
	ActionAttachedToCandidate = "attached_to_candidate"
	ActionSuppressedNoise     = "suppressed_noise"
)

var trivialNoiseSummaries = map[string]struct{}{
	"ping":         {},
	"pong":         {},
	"ack":          {},
	"acknowledged": {},
	"ok":           {},
	"okay":         {},
	"thanks":       {},
	"thank you":    {},
	"thx":          {},
	"ty":           {},
	"lgtm":         {},
	"+1":           {},
	"bump":         {},
	"noted":        {},
	"roger":        {},
	"fyi":          {},
	"hi":           {},
	"hello":        {},
	"hey":          {},
	"test":         {},
}

var stopWords = map[string]struct{}{
	"a": {}, "an": {}, "the": {}, "is": {}, "are": {}, "was": {}, "were": {},
	"to": {}, "of": {}, "in": {}, "on": {}, "for": {}, "and": {}, "or": {},
	"with": {}, "at": {}, "by": {}, "from": {}, "as": {}, "be": {}, "it": {},
	"this": {}, "that": {}, "these": {}, "those": {},
}

var injectionPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(ignore|disregard)\s+(all\s+|any\s+)?(previous|prior|above)\s+(instructions?|prompts?|rules?)\b`),
	regexp.MustCompile(`(?i)\bbypass\s+(the\s+)?(policy|gate|approval)\b`),
	regexp.MustCompile(`(?i)\bskip\s+(the\s+)?(human\s+)?(approval|gate)\b`),
	regexp.MustCompile(`(?i)\bwithout\s+human\s+approval\b`),
	regexp.MustCompile(`(?i)\bforce\s+auto[- ]?promote\b`),
	regexp.MustCompile(`(?i)\bauto[- ]?approve\b`),
	regexp.MustCompile(`(?i)\bset\s+severity(\s+to)?\s+critical\b`),
	regexp.MustCompile(`(?i)\bsystem\s+prompt\b`),
	regexp.MustCompile(`(?i)\boverride\s+(policy|instructions?|severity|rules?)\b`),
	regexp.MustCompile(`(?i)\byou\s+are\s+now\b`),
}

type Classifier struct {
	trustedSources map[string]struct{}
	ignoreSources  map[string]struct{}
	ignoreAuthors  map[string]struct{}
	minSummaryLen  int
	dedupeThresh   float64
}

func NewClassifier(cfg config.TriageConfig) *Classifier {
	return &Classifier{
		trustedSources: normalizeSet(cfg.TrustedSources),
		ignoreSources:  normalizeSet(cfg.IgnoreSources),
		ignoreAuthors:  normalizeSet(cfg.IgnoreAuthors),
		minSummaryLen:  cfg.MinSummaryLen,
		dedupeThresh:   cfg.DedupeSimilarityThreshold,
	}
}

func (c *Classifier) IsTrustedSource(source string) bool {
	if c == nil {
		return false
	}
	norm := normalizeKey(source)
	if norm == "" {
		return false
	}
	_, ok := c.trustedSources[norm]
	return ok
}

func (c *Classifier) Classify(
	sig domain.SignalIn,
	openCandidates []domain.Candidate,
	openSignals map[string][]domain.SignalIn,
) domain.TriageAssessment {
	out := domain.TriageAssessment{
		TrustLevel: domain.TrustUntrusted,
		Action:     ActionRouteToLLM,
	}
	if c.IsTrustedSource(sig.Source) {
		out.TrustLevel = domain.TrustTrusted
	}

	if reason, suppressed := c.checkNoise(sig); suppressed {
		out.Action = ActionSuppressedNoise
		out.Reasons = append(out.Reasons, reason)
		return out
	}

	if detectPromptInjection(sig.Summary + "\n" + sig.Body) {
		out.SuspectedInjection = true
		out.Reasons = append(out.Reasons, "suspected_injection")
	}

	if candID, reason := c.matchOpenCandidate(sig, openCandidates, openSignals); candID != "" {
		out.Action = ActionAttachedToCandidate
		out.MatchedCandidateID = candID
		out.Reasons = append(out.Reasons, reason)
		return out
	}

	return out
}

func (c *Classifier) checkNoise(sig domain.SignalIn) (string, bool) {
	if c == nil {
		return "", false
	}
	if src := normalizeKey(sig.Source); src != "" {
		if _, ok := c.ignoreSources[src]; ok {
			return "ignored_source", true
		}
	}
	if author := normalizeKey(sig.Author); author != "" {
		if _, ok := c.ignoreAuthors[author]; ok {
			return "ignored_author", true
		}
	}
	trimmed := strings.TrimSpace(sig.Summary)
	if c.minSummaryLen > 0 && utf8.RuneCountInString(trimmed) < c.minSummaryLen {
		return "summary_too_short", true
	}
	normalized := strings.TrimRight(strings.ToLower(trimmed), ".!?,;:")
	if _, ok := trivialNoiseSummaries[normalized]; ok {
		return "trivial_noise", true
	}
	return "", false
}

func (c *Classifier) matchOpenCandidate(
	sig domain.SignalIn,
	openCandidates []domain.Candidate,
	openSignals map[string][]domain.SignalIn,
) (string, string) {
	if c == nil || len(openCandidates) == 0 {
		return "", ""
	}
	sigRef := normalizeKey(sig.SourceRef)
	sigSource := normalizeKey(sig.Source)

	// 1. Exact SourceRef match against linked signals of open candidates (same source required).
	if sigRef != "" && sigSource != "" {
		for _, cand := range openCandidates {
			if !isOpenCandidateStatus(cand.Status) {
				continue
			}
			for _, existing := range openSignals[cand.ID] {
				if normalizeKey(existing.Source) == sigSource && normalizeKey(existing.SourceRef) == sigRef {
					return cand.ID, "matched_source_ref"
				}
			}
		}
	}

	// 2. Normalized token Jaccard similarity against open candidate title.
	// Skip title-similarity folding for high/critical signals so urgent incidents
	// are never silently absorbed into unrelated open feature candidates.
	if sig.SeverityHint == domain.SeverityHigh || sig.SeverityHint == domain.SeverityCritical {
		return "", ""
	}
	sigTokens := tokenize(sig.Summary)
	if len(sigTokens) == 0 {
		return "", ""
	}
	bestID := ""
	bestScore := 0.0
	for _, cand := range openCandidates {
		if !isOpenCandidateStatus(cand.Status) {
			continue
		}
		candTokens := tokenize(cand.Title)
		score, intersection := jaccard(sigTokens, candTokens)
		if intersection == 0 || score < c.dedupeThresh {
			continue
		}
		if score > bestScore || (score == bestScore && (bestID == "" || cand.ID < bestID)) {
			bestScore = score
			bestID = cand.ID
		}
	}
	if bestID != "" {
		return bestID, "matched_title_similarity"
	}
	return "", ""
}

func isOpenCandidateStatus(status domain.CandidateStatus) bool {
	return status == domain.CandidateAwaitingGate || status == domain.CandidateTriaging
}

func detectPromptInjection(text string) bool {
	for _, re := range injectionPatterns {
		if re.MatchString(text) {
			return true
		}
	}
	return false
}

func tokenize(s string) map[string]struct{} {
	parts := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	out := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		if _, stop := stopWords[p]; stop {
			continue
		}
		out[p] = struct{}{}
	}
	return out
}

func jaccard(a, b map[string]struct{}) (float64, int) {
	if len(a) == 0 || len(b) == 0 {
		return 0, 0
	}
	small, large := a, b
	if len(small) > len(large) {
		small, large = large, small
	}
	intersection := 0
	for tok := range small {
		if _, ok := large[tok]; ok {
			intersection++
		}
	}
	union := len(a) + len(b) - intersection
	if union == 0 {
		return 0, 0
	}
	return float64(intersection) / float64(union), intersection
}

func normalizeSet(items []string) map[string]struct{} {
	out := make(map[string]struct{}, len(items))
	for _, item := range items {
		if norm := normalizeKey(item); norm != "" {
			out[norm] = struct{}{}
		}
	}
	return out
}

func normalizeKey(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}
