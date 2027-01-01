package outer

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heruujoko/mobius-strip/internal/store"
)

func TestSubmitMixedAndTotals(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	runs := NewRunTable()
	if err := runs.Begin(context.Background(), ActiveRun{ID: "r", Ingester: "trusted"}); err != nil {
		t.Fatal(err)
	}
	body := `{"problems":[{"source":"github","source_ref":"a","revision":"1","summary":"ok","url":"javascript:alert(1)","kind":"bad","ingester":"spoof"},{"summary":"missing"}]}`
	rec := httptest.NewRecorder()
	NewToolHandler(runs, st, nil).ServeHTTP(rec, httptest.NewRequest("POST", "/internal/outer/runs/r/submit", strings.NewReader(body)))
	if rec.Code != 200 {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	var result struct {
		New      int   `json:"new"`
		Rejected int   `json:"rejected"`
		Errors   []any `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.New != 1 || result.Rejected != 1 || len(result.Errors) != 1 {
		t.Fatalf("result %+v", result)
	}
	problems, err := st.ListProblems(context.Background(), "trusted")
	if err != nil || len(problems) != 1 {
		t.Fatalf("problems %v %v", problems, err)
	}
	if problems[0].Ingester != "trusted" || problems[0].URL != "" || problems[0].Kind != "feedback" {
		t.Fatalf("problem %+v", problems[0])
	}
	tot := runs.End("r")
	if tot.New != 1 || tot.Rejected != 1 {
		t.Fatalf("totals %+v", tot)
	}
}

func TestSubmitLimitsAndClose(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	runs := NewRunTable()
	if err := runs.Begin(context.Background(), ActiveRun{ID: "r", Ingester: "source"}); err != nil {
		t.Fatal(err)
	}
	h := NewToolHandler(runs, st, nil)
	send := func(v any) *httptest.ResponseRecorder {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/internal/outer/runs/r/submit", strings.NewReader(string(b))))
		return w
	}
	item := map[string]any{"source": "source", "source_ref": "a", "revision": "1", "summary": strings.Repeat("界", 301), "body": strings.Repeat("é", 4001), "url": "https://example.com/a", "kind": "bug"}
	w := send(map[string]any{"problems": []any{item}})
	if w.Code != 200 {
		t.Fatal(w.Body)
	}
	ps, err := st.ListProblems(context.Background(), "source")
	if err != nil || len(ps) != 1 {
		t.Fatalf("%v %v", ps, err)
	}
	if len([]rune(ps[0].Summary)) != 300 || len([]rune(ps[0].Body)) != 4000 || ps[0].URL != "https://example.com/a" {
		t.Fatalf("bad content limits or URL")
	}
	if w = send(map[string]any{"problems": make([]any, 201)}); w.Code != 400 {
		t.Fatalf("oversize status %d", w.Code)
	}
	if w = send(map[string]any{"resolved": []string{"a"}}); w.Code != 200 {
		t.Fatal(w.Body)
	}
	tot := runs.End("r")
	if tot.New != 1 || tot.Closed != 1 || tot.SubmitCalls != 2 {
		t.Fatalf("totals %+v", tot)
	}
	ps, err = st.ListProblems(context.Background(), "source")
	if err != nil || len(ps) != 0 {
		t.Fatalf("closed problem remains: %v %v", ps, err)
	}
}

func TestSubmitEmptyCallIncrementsSubmitCalls(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	runs := NewRunTable()
	if err := runs.Begin(context.Background(), ActiveRun{ID: "r", Ingester: "clickup"}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	NewToolHandler(runs, st, nil).ServeHTTP(rec, httptest.NewRequest("POST", "/internal/outer/runs/r/submit", strings.NewReader(`{"problems":[],"resolved":[]}`)))
	if rec.Code != 200 {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	tot := runs.End("r")
	if tot.SubmitCalls != 1 || tot.New != 0 || tot.Closed != 0 {
		t.Fatalf("unexpected empty submit totals: %+v", tot)
	}
}
