package dashboard

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAssetsAndSecurityHeaders(t *testing.T) {
	for _, path := range []string{"/", "/style.css", "/app.js"} {
		t.Run(path, func(t *testing.T) {
			w := httptest.NewRecorder()
			Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d", w.Code)
			}
			want := "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
			if got := w.Header().Get("Content-Security-Policy"); got != want {
				t.Errorf("CSP = %q", got)
			}
			if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("nosniff = %q", got)
			}
			body, _ := io.ReadAll(w.Result().Body)
			s := string(body)
			if path == "/" && (strings.Contains(s, "<style") || strings.Contains(s, "<script>") || strings.Contains(s, " style=")) {
				t.Error("inline style or script")
			}
			if path == "/app.js" {
				for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "ingester.toml"} {
					if strings.Contains(s, bad) {
						t.Errorf("unexpected string %q in app.js", bad)
					}
				}
				for _, want := range []string{"AGENTS.md", "queued", "Skills folder", "MCP servers", "Allowed tools"} {
					if !strings.Contains(s, want) {
						t.Errorf("missing expected string %q in app.js", want)
					}
				}
			}
		})
	}
}
