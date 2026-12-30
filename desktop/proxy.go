package main

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
)

const retryPath = "/_mobius_desktop/retry.js"
const unavailableStylePath = "/_mobius_desktop/unavailable.css"
const unavailableStyle = `:root{color-scheme:dark}body{margin:0;min-height:100vh;display:grid;place-items:center;background:#0a0b0e;color:#eef1f5;font:16px/1.6 system-ui,-apple-system,sans-serif}p{max-width:40rem;margin:2rem;padding:0 1rem;text-align:center}code{color:#ffa984}`
const retryScript = `setInterval(async () => { try { const response = await fetch('/healthz', {cache: 'no-store'}); if (response.ok) location.reload(); } catch (_) {} }, 1000);`
const unavailablePage = `<!doctype html><html><head><meta charset="utf-8"><title>mobius</title><link rel="stylesheet" href="/_mobius_desktop/unavailable.css"></head><body><p>Cannot connect to the daemon. Start <code>mobius outer</code>; this window will reconnect automatically.</p><script src="/_mobius_desktop/retry.js"></script></body></html>`

func daemonURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return nil, fmt.Errorf("invalid daemon URL: use an HTTP loopback address such as http://127.0.0.1:7745")
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		port := u.Port()
		if port == "" {
			u.Host = "127.0.0.1"
		} else {
			u.Host = net.JoinHostPort("127.0.0.1", port)
		}
	} else if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("daemon URL must use a loopback address; use http://127.0.0.1:7745")
	}
	return u, nil
}

func newProxy(target *url.URL, token string) http.Handler {
	p := httputil.NewSingleHostReverseProxy(target)
	director := p.Director
	p.Director = func(r *http.Request) {
		director(r)
		r.Host = target.Host
		if strings.EqualFold(r.Header.Get("Origin"), "wails://wails") {
			r.Header.Del("Origin")
		}
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
	}
	p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, _ error) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodGet && r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
			fmt.Fprint(w, unavailablePage)
			return
		}
		http.Error(w, "Cannot connect to the daemon. Start mobius outer and try again.", http.StatusBadGateway)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == unavailableStylePath {
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			fmt.Fprint(w, unavailableStyle)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == retryPath {
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			fmt.Fprint(w, retryScript)
			return
		}
		p.ServeHTTP(w, r)
	})
}
