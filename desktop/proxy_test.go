package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestDaemonURL(t *testing.T) {
	for _, raw := range []string{"http://127.0.0.1:7745", "http://localhost:7745", "http://[::1]:7745"} {
		if _, err := daemonURL(raw); err != nil {
			t.Errorf("%q: %v", raw, err)
		}
	}
	for _, raw := range []string{"https://127.0.0.1:7745", "http://example.com", "http://127.0.0.1.evil.test", "http://0.0.0.0:7745", "http://user:pass@127.0.0.1", "http://127.0.0.1/path", "http://127.0.0.1/?x=1"} {
		if _, err := daemonURL(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}
func TestProxyRequests(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Seen-Host", r.Host)
		w.Header().Set("X-Seen-Origin", r.Header.Get("Origin"))
		w.Header().Set("X-Seen-Authorization", r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()
	target, _ := url.Parse(server.URL)
	h := newProxy(target, "secret")
	req := httptest.NewRequest("POST", "http://wails.localhost/v1/run", strings.NewReader("{}"))
	req.Header.Set("Origin", "wails://wails")
	req.Header.Set("Content-Type", "application/json")
	out := httptest.NewRecorder()
	h.ServeHTTP(out, req)
	if out.Code != 202 || out.Header().Get("X-Seen-Host") != target.Host || out.Header().Get("X-Seen-Origin") != "" || out.Header().Get("X-Seen-Authorization") != "Bearer secret" {
		t.Fatalf("unexpected response: %d %v", out.Code, out.Header())
	}
	req = httptest.NewRequest("GET", "http://wails.localhost/", nil)
	req.Header.Set("Origin", "https://evil.test")
	out = httptest.NewRecorder()
	h.ServeHTTP(out, req)
	if out.Header().Get("X-Seen-Origin") != "https://evil.test" {
		t.Fatal("foreign origin removed")
	}
}
func TestUnavailableRecovers(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "daemon ready") }))
	addr := server.Listener.Addr().String()
	server.Listener.Close()
	target, _ := url.Parse("http://" + addr)
	h := newProxy(target, "")
	out := httptest.NewRecorder()
	h.ServeHTTP(out, httptest.NewRequest("GET", "http://wails.localhost/", nil))
	if !strings.Contains(out.Body.String(), "mobius outer") {
		t.Fatal("missing start instruction")
	}
	out = httptest.NewRecorder()
	h.ServeHTTP(out, httptest.NewRequest("GET", "http://wails.localhost/_mobius_desktop/retry.js", nil))
	if !strings.Contains(out.Body.String(), "location.reload") {
		t.Fatal("missing retry")
	}
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "daemon ready") }))
	defer server.Close()
	target, _ = url.Parse(server.URL)
	h = newProxy(target, "")
	out = httptest.NewRecorder()
	h.ServeHTTP(out, httptest.NewRequest("GET", "http://wails.localhost/", nil))
	if out.Body.String() != "daemon ready" {
		t.Fatal("did not proxy running daemon")
	}
}

func TestUnavailablePageUsesExternalStylesheet(t *testing.T) {
	target, _ := url.Parse("http://127.0.0.1:1")
	h := newProxy(target, "")
	page := httptest.NewRecorder()
	h.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "http://wails.localhost/", nil))
	if !strings.Contains(page.Body.String(), `href="/_mobius_desktop/unavailable.css"`) || strings.Contains(page.Body.String(), "<style") || strings.Contains(page.Body.String(), " style=") {
		t.Fatal("fallback must use external stylesheet")
	}
	csp := page.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "style-src 'self'") || strings.Contains(csp, "unsafe-inline") {
		t.Fatalf("unexpected CSP: %s", csp)
	}
	css := httptest.NewRecorder()
	h.ServeHTTP(css, httptest.NewRequest(http.MethodGet, "http://wails.localhost/_mobius_desktop/unavailable.css", nil))
	if css.Code != http.StatusOK || !strings.HasPrefix(css.Header().Get("Content-Type"), "text/css") || !strings.Contains(css.Body.String(), "#0a0b0e") || !strings.Contains(css.Body.String(), "#eef1f5") {
		t.Fatalf("fallback stylesheet: %d %s", css.Code, css.Body.String())
	}
}
