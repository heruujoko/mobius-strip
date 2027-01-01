package outer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/heruujoko/mobius-strip/internal/domain"
)

type problemInput struct {
	Source    string            `json:"source"`
	SourceRef string            `json:"source_ref"`
	Revision  string            `json:"revision"`
	Summary   string            `json:"summary"`
	Body      string            `json:"body"`
	URL       string            `json:"url"`
	Author    string            `json:"author"`
	Kind      domain.SignalKind `json:"kind"`
}
type submitError struct {
	Index int    `json:"index"`
	Error string `json:"error"`
}

func limitChars(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
func (h *toolHandler) submit(ctx context.Context, w http.ResponseWriter, req *http.Request, r *activeRun) {
	var in struct {
		Problems []problemInput `json:"problems"`
		Resolved []string       `json:"resolved"`
	}
	if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
		http.Error(w, "invalid submission; provide problems and resolved arrays", http.StatusBadRequest)
		return
	}
	if len(in.Problems) > 200 {
		http.Error(w, "too many problems; submit at most 200 per call", http.StatusBadRequest)
		return
	}
	if h.st == nil {
		http.Error(w, "problem store unavailable; check the daemon", http.StatusServiceUnavailable)
		return
	}
	totals := SubmitTotals{SubmitCalls: 1}
	errs := make([]submitError, 0)
	for i, p := range in.Problems {
		if strings.TrimSpace(p.Source) == "" || strings.TrimSpace(p.SourceRef) == "" || strings.TrimSpace(p.Revision) == "" || strings.TrimSpace(p.Summary) == "" {
			totals.Rejected++
			errs = append(errs, submitError{i, "source, source_ref, revision and summary are required"})
			continue
		}
		switch p.Kind {
		case domain.SignalKindFeature, domain.SignalKindBug, domain.SignalKindIncident, domain.SignalKindFeedback, domain.SignalKindQuestion:
		default:
			p.Kind = domain.SignalKindFeedback
		}
		u, e := url.Parse(p.URL)
		if e != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			p.URL = ""
		}
		_, outcome, err := h.st.UpsertProblem(ctx, domain.SignalIn{Ingester: r.Ingester, Source: p.Source, SourceRef: p.SourceRef, Revision: p.Revision, Summary: limitChars(p.Summary, 300), Body: limitChars(p.Body, 4000), URL: p.URL, Author: p.Author, Kind: p.Kind})
		if err != nil {
			totals.Rejected++
			errs = append(errs, submitError{i, "could not save problem; check the store and retry"})
			continue
		}
		switch outcome {
		case "new":
			totals.New++
		case "changed":
			totals.Changed++
		case "unchanged":
			totals.Unchanged++
		}
	}
	if len(in.Resolved) > 0 {
		closed, err := h.st.CloseProblems(ctx, r.Ingester, in.Resolved)
		if err != nil {
			r.mu.Lock()
			addTotals(&r.totals, totals)
			r.mu.Unlock()
			http.Error(w, "could not close problems; check the store and retry", http.StatusInternalServerError)
			return
		}
		totals.Closed = closed
	}
	r.mu.Lock()
	addTotals(&r.totals, totals)
	r.mu.Unlock()
	jsonReply(w, map[string]any{"new": totals.New, "changed": totals.Changed, "unchanged": totals.Unchanged, "closed": totals.Closed, "rejected": totals.Rejected, "errors": errs})
}
func addTotals(a *SubmitTotals, b SubmitTotals) {
	a.New += b.New
	a.Changed += b.Changed
	a.Unchanged += b.Unchanged
	a.Closed += b.Closed
	a.Rejected += b.Rejected
	a.SubmitCalls += b.SubmitCalls
}
