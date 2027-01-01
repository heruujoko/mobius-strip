package outer

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/driver"
	"github.com/heruujoko/mobius-strip/internal/ingester"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHTTPRoutesAndProtection(t *testing.T) {
	s, _, _ := fixture(t)
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	h := NewHTTPHandler(s, "127.0.0.1:7745", "secret-token")
	cases := []struct {
		method, path, host, origin, token, content string
		status                                     int
	}{
		{"GET", "/healthz", "localhost:7745", "", "", "", 200},
		{"GET", "/v1/outer/board", "localhost:7745", "", "secret-token", "", 200},
		{"GET", "/v1/outer/settings", "localhost:7745", "", "secret-token", "", 200},
		{"GET", "/v1/outer/board", "evil.example:7745", "", "secret-token", "", 403},
		{"GET", "/v1/outer/board", "localhost:7745", "http://evil.example", "secret-token", "", 403},
		{"GET", "/v1/outer/board", "localhost:7745", "", "", "", 401},
		{"POST", "/v1/outer/ingesters/missing/run", "localhost:7745", "", "secret-token", "application/json", 404},
		{"POST", "/v1/outer/ingesters/test/run", "localhost:7745", "", "secret-token", "text/plain", 415},
		{"POST", "/internal/outer/runs/x/submit", "localhost:7745", "", "", "", 404},
	}
	for _, tc := range cases {
		t.Run(tc.method+tc.path+tc.host+tc.origin+tc.content, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, "http://localhost:7745"+tc.path, nil)
			r.Host = tc.host
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("Content-Type", tc.content)
			if tc.token != "" {
				r.Header.Set("Authorization", "Bearer "+tc.token)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
			if strings.Contains(w.Body.String(), "secret-token") {
				t.Fatal("token exposed")
			}
			if tc.status >= 400 && strings.HasPrefix(tc.path, "/v1/") {
				var v map[string]any
				if json.Unmarshal(w.Body.Bytes(), &v) != nil || v["error"] == nil {
					t.Fatalf("invalid error: %s", w.Body.String())
				}
			}
		})
	}
}

func TestHTTPRunStatuses(t *testing.T) {
	s, _, a := fixture(t)
	entered := make(chan struct{})
	a.run = func(ctx context.Context, _ driver.SpawnSpec) (driver.ClaudeResult, error) {
		close(entered)
		<-ctx.Done()
		return driver.ClaudeResult{}, ctx.Err()
	}
	h := NewHTTPHandler(s, "127.0.0.1:7745", "")
	post := func(name string) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "http://localhost:7745/v1/outer/ingesters/"+name+"/run", nil)
		r.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(w, r)
		return w.Code
	}
	if code := post("test"); code != 503 {
		t.Fatalf("stopped: %d", code)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if code := post("test"); code != 202 {
		t.Fatalf("start: %d", code)
	}
	<-entered
	if code := post("test"); code != 409 {
		t.Fatalf("busy: %d", code)
	}
	s.Stop()
	s2, _, _ := fixture(t)
	s2.opts.LoadIngesters = func(string) (ingester.Config, []ingester.Ingester, error) {
		return ingester.Config{Harness: "claude", Model: "sonnet", Schedule: time.Hour}, []ingester.Ingester{{Name: "disabled", File: "disabled.md"}}, nil
	}
	h = NewHTTPHandler(s2, "127.0.0.1:7745", "")
	if code := post("disabled"); code != 422 {
		t.Fatalf("disabled: %d", code)
	}
	s3, st, _ := fixture(t)
	if err := s3.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s3.Stop()
	for i := 0; i < 35; i++ {
		if err := st.SaveOuterRun(context.Background(), domain.OuterRun{ID: fmt.Sprint(i), Ingester: "test", Kind: "fetch", Status: "succeeded", StartedAt: s3.opts.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	h = NewHTTPHandler(s3, "127.0.0.1:7745", "")
	if code := post("test"); code != 202 {
		t.Fatalf("after 35 runs: %d, want 202", code)
	}
}

func TestLoopbackHostAddresses(t *testing.T) {
	h := NewHTTPHandler(nil, "127.0.0.2:7745", "")
	for _, tc := range []struct {
		host   string
		status int
	}{
		{"127.0.0.2:7745", 200}, {"[::1]:7745", 200}, {"localhost:7745", 200}, {"127.0.0.1.evil.test:7745", 403}, {"192.0.2.1:7745", 403},
	} {
		t.Run(tc.host, func(t *testing.T) {
			r := httptest.NewRequest("GET", "http://localhost/healthz", nil)
			r.Host = tc.host
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("got %d want %d", w.Code, tc.status)
			}
		})
	}
}

func TestHTTPSettingsViewShape(t *testing.T) {
	s, _, _ := fixture(t)
	s.opts.LoadIngesters = func(string) (ingester.Config, []ingester.Ingester, error) {
		return ingester.Config{
			Dir:                "/tmp/.mobius/ingester",
			Harness:            "codex",
			Model:              "gpt-5.4",
			Schedule:           15 * 60 * 1e9,
			SettingsOverridden: true,
			AgentsOverridden:   true,
		}, []ingester.Ingester{
			{
				Name:            "clickup",
				File:            "clickup.md",
				Enabled:         true,
				MCPServers:      []string{"clickup"},
				AllowedTools:    []string{"clickup:get_tasks"},
				Skill:           "Read ClickUp tasks",
				SkillOverridden: true,
			},
		}, nil
	}
	h := NewHTTPHandler(s, "127.0.0.1:7745", "")
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "http://localhost:7745/v1/outer/settings", nil)
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	shared, ok := payload["ingester"].(map[string]any)
	if !ok {
		t.Fatalf("missing top-level ingester block: %s", w.Body.String())
	}
	if shared["harness"] != "codex" || shared["model"] != "gpt-5.4" || shared["schedule"] != "15m0s" || shared["dir"] != "/tmp/.mobius/ingester" || shared["settings_source"] != "override" || shared["agents_source"] != "override" {
		t.Fatalf("unexpected shared ingester settings: %+v", shared)
	}
	list, ok := payload["ingesters"].([]any)
	if !ok || len(list) != 1 {
		t.Fatalf("unexpected ingesters list: %s", w.Body.String())
	}
	item := list[0].(map[string]any)
	if item["name"] != "clickup" || item["file"] != "clickup.md" || item["enabled"] != true || item["skill_source"] != "override" {
		t.Fatalf("unexpected ingester item: %+v", item)
	}
	if _, hasOldSettings := item["settings"]; hasOldSettings {
		t.Fatalf("legacy per-source settings map must not appear: %+v", item)
	}
}
