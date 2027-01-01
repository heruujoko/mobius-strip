package outer

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/heruujoko/mobius-strip/internal/dashboard"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/ipc"
	"github.com/heruujoko/mobius-strip/internal/store"
)

const maxOuterRequestBody = 1 << 20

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
		}
		outerError(w, status, err.Error())
	})
	api.HandleFunc("GET /v1/outer/projects", func(w http.ResponseWriter, r *http.Request) {
		projects, err := s.ListProjects(r.Context())
		if err != nil {
			outerError(w, http.StatusInternalServerError, "cannot load projects; check the store")
			return
		}
		writeOuterJSON(w, http.StatusOK, map[string]any{"projects": projects})
	})
	api.HandleFunc("POST /v1/outer/projects", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name        string             `json:"name"`
			Description string             `json:"description"`
			Mode        domain.ProjectMode `json:"mode"`
		}
		if status, msg := decodeOuterJSON(w, r, &req); status != 0 {
			outerError(w, status, msg)
			return
		}
		proj, err := s.CreateProject(r.Context(), req.Name, req.Description, req.Mode)
		if err != nil {
			writeProjectError(w, err)
			return
		}
		writeOuterJSON(w, http.StatusCreated, proj)
	})
	api.HandleFunc("PATCH /v1/outer/projects/{id}", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name        *string             `json:"name"`
			Description *string             `json:"description"`
			Mode        *domain.ProjectMode `json:"mode"`
		}
		if status, msg := decodeOuterJSON(w, r, &req); status != 0 {
			outerError(w, status, msg)
			return
		}
		proj, err := s.UpdateProject(r.Context(), r.PathValue("id"), req.Name, req.Description, req.Mode)
		if err != nil {
			writeProjectError(w, err)
			return
		}
		writeOuterJSON(w, http.StatusOK, proj)
	})
	api.HandleFunc("DELETE /v1/outer/projects/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := s.DeleteProject(r.Context(), r.PathValue("id")); err != nil {
			writeProjectError(w, err)
			return
		}
		writeOuterJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	api.HandleFunc("POST /v1/outer/projects/{id}/repopulate", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxOuterRequestBody)
		err := s.Repopulate(r.PathValue("id"))
		if err == nil {
			writeOuterJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
			return
		}
		writeRepopulateError(w, err)
	})
	api.HandleFunc("POST /v1/outer/repopulate", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxOuterRequestBody)
		err := s.Repopulate("")
		if err == nil {
			writeOuterJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
			return
		}
		writeRepopulateError(w, err)
	})
	api.HandleFunc("PATCH /v1/outer/cards/{id}/project", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ProjectID *string `json:"project_id"`
		}
		if status, msg := decodeOuterJSON(w, r, &req); status != 0 {
			outerError(w, status, msg)
			return
		}
		if req.ProjectID == nil {
			outerError(w, http.StatusBadRequest, "project_id is required")
			return
		}
		sig, err := s.AssignCardProject(r.Context(), r.PathValue("id"), *req.ProjectID)
		if err != nil {
			writeProjectError(w, err)
			return
		}
		writeOuterJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"card_id":        sig.ID,
			"project_id":     sig.ProjectID,
			"project_manual": sig.ProjectManual,
		})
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

func decodeOuterJSON(w http.ResponseWriter, r *http.Request, dst any) (int, string) {
	r.Body = http.MaxBytesReader(w, r.Body, maxOuterRequestBody)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return http.StatusRequestEntityTooLarge, "request body too large"
		}
		return http.StatusBadRequest, "invalid JSON request body"
	}
	return 0, ""
}

func writeProjectError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInvalidInput):
		outerError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrNotFound), errors.Is(err, ErrUnknown):
		outerError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, store.ErrProjectExists), errors.Is(err, store.ErrProjectFrozen):
		outerError(w, http.StatusConflict, err.Error())
	default:
		outerError(w, http.StatusInternalServerError, "cannot update project; check the store")
	}
}

func writeRepopulateError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrUnknown), errors.Is(err, store.ErrNotFound):
		outerError(w, http.StatusNotFound, "unknown project; check its ID")
	case errors.Is(err, store.ErrProjectFrozen):
		outerError(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrBusy):
		outerError(w, http.StatusConflict, "repopulate is already running or queued")
	default:
		outerError(w, http.StatusServiceUnavailable, err.Error())
	}
}

func writeOuterJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func outerError(w http.ResponseWriter, status int, message string) {
	writeOuterJSON(w, status, map[string]string{"error": message})
}
