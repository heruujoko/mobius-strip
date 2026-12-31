package outer

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/heruujoko/mobius-strip/internal/dashboard"
	"github.com/heruujoko/mobius-strip/internal/ipc"
)

// NewHTTPHandler exposes the dashboard and public API, never the internal tools.
func NewHTTPHandler(s *Service, httpAddr, apiToken string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeOuterJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	api := http.NewServeMux()
	api.HandleFunc("GET /v1/outer/board", func(w http.ResponseWriter, r *http.Request) {
		board, err := s.Snapshot(r.Context())
		if err != nil {
			outerError(w, 500, "cannot load board; check the store")
			return
		}
		writeOuterJSON(w, 200, board)
	})
	api.HandleFunc("GET /v1/outer/settings", func(w http.ResponseWriter, r *http.Request) {
		settings, err := s.Settings()
		if err != nil {
			outerError(w, 500, err.Error())
			return
		}
		writeOuterJSON(w, 200, settings)
	})
	api.HandleFunc("POST /v1/outer/ingesters/{name}/run", func(w http.ResponseWriter, r *http.Request) {
		err := s.RunNow(r.PathValue("name"))
		if err == nil {
			writeOuterJSON(w, 202, map[string]bool{"ok": true})
			return
		}
		status := 503
		switch {
		case errors.Is(err, ErrBusy):
			status = 409
		case errors.Is(err, ErrUnknown):
			status = 404
		case errors.Is(err, ErrDisabled):
			status = 422
		case errors.Is(err, ErrHourlyLimit):
			status = 429
		}
		outerError(w, status, err.Error())
	})
	mux.Handle("/v1/", ipc.PublicMiddleware(api, func() string { return strings.TrimSpace(apiToken) }))
	mux.Handle("/internal/", http.NotFoundHandler())
	mux.Handle("/", dashboard.Handler())
	host, _, err := net.SplitHostPort(httpAddr)
	loopback := err == nil && (strings.EqualFold(host, "localhost") || (net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback()))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if loopback {
			h := r.Host
			if split, _, err := net.SplitHostPort(h); err == nil {
				h = split
			} else {
				h = strings.Trim(h, "[]")
			}
			ip := net.ParseIP(h)
			if !strings.EqualFold(h, "localhost") && (ip == nil || !ip.IsLoopback()) {
				outerError(w, 403, "non-loopback Host forbidden")
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}
func writeOuterJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func outerError(w http.ResponseWriter, status int, message string) {
	writeOuterJSON(w, status, map[string]string{"error": message})
}
