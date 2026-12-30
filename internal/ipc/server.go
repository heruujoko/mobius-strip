package ipc

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/heruujoko/mobius-strip/internal/arsenal"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/engine"
	"github.com/heruujoko/mobius-strip/internal/store"
)

const (
	maxBodyBytes            = 4 << 20
	defaultLockTTLSec       = 600
	maxLockTTLSec           = 86400
	defaultSessionActiveTTL = 5 * time.Minute

	HeaderMobiusSession     = "X-Mobius-Session"
	HeaderMobiusSourceToken = "X-Mobius-Source-Token"

	defaultApprovalsLimit = 100
	maxApprovalsLimit     = 500
)

type Server struct {
	engine     *engine.Engine
	socketPath string
	httpAddr   string

	mu          sync.Mutex
	apiToken    string
	started     bool
	unixLn      net.Listener
	httpLn      net.Listener
	unixSrv     *http.Server
	httpSrv     *http.Server
	shutdownCtx context.Context
	shutdownFn  context.CancelFunc
	wg          sync.WaitGroup
}

func NewServer(eng *engine.Engine, socketPath, httpAddr string) *Server {
	var token string
	if eng != nil {
		token = strings.TrimSpace(eng.Config().Daemon.APIToken)
	}
	return &Server{
		engine:     eng,
		socketPath: socketPath,
		httpAddr:   httpAddr,
		apiToken:   token,
	}
}

func (s *Server) SetAPIToken(token string) {
	s.mu.Lock()
	s.apiToken = strings.TrimSpace(token)
	s.mu.Unlock()
}

func (s *Server) apiTokenValue() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.apiToken
}

func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return errors.New("ipc server already started")
	}

	s.shutdownCtx, s.shutdownFn = context.WithCancel(ctx)

	if s.socketPath != "" {
		if err := os.MkdirAll(filepath.Dir(s.socketPath), 0o700); err != nil {
			return fmt.Errorf("create socket dir: %w", err)
		}
		if fi, err := os.Lstat(s.socketPath); err == nil {
			if fi.Mode()&os.ModeSocket == 0 {
				return fmt.Errorf("socket path %q exists and is not a unix socket", s.socketPath)
			}
			if err := os.Remove(s.socketPath); err != nil {
				return fmt.Errorf("remove stale socket: %w", err)
			}
		}
		ln, err := net.Listen("unix", s.socketPath)
		if err != nil {
			return fmt.Errorf("listen unix %q: %w", s.socketPath, err)
		}
		if err := os.Chmod(s.socketPath, 0o600); err != nil {
			_ = ln.Close()
			return fmt.Errorf("chmod unix socket: %w", err)
		}
		s.unixLn = ln
		s.unixSrv = &http.Server{
			Handler:           s.internalMux(),
			ReadHeaderTimeout: 5 * time.Second,
		}
	}

	if s.httpAddr != "" {
		ln, err := net.Listen("tcp", s.httpAddr)
		if err != nil {
			if s.unixLn != nil {
				_ = s.unixLn.Close()
				_ = os.Remove(s.socketPath)
			}
			return fmt.Errorf("listen http %q: %w", s.httpAddr, err)
		}
		s.httpLn = ln
		s.httpSrv = &http.Server{
			Handler:           s.publicMux(),
			ReadHeaderTimeout: 5 * time.Second,
		}
	}

	if s.unixSrv != nil {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			_ = s.unixSrv.Serve(s.unixLn)
		}()
	}
	if s.httpSrv != nil {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			_ = s.httpSrv.Serve(s.httpLn)
		}()
	}

	s.started = true
	return nil
}

func (s *Server) HTTPAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.httpLn != nil {
		return s.httpLn.Addr().String()
	}
	return s.httpAddr
}

func (s *Server) SocketPath() string {
	return s.socketPath
}

func (s *Server) Close(ctx context.Context) error {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return nil
	}
	s.started = false
	cancel := s.shutdownFn
	unixSrv := s.unixSrv
	httpSrv := s.httpSrv
	sockPath := s.socketPath
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}

	var firstErr error
	if unixSrv != nil {
		if err := unixSrv.Shutdown(ctx); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if httpSrv != nil {
		if err := httpSrv.Shutdown(ctx); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	s.wg.Wait()

	if sockPath != "" {
		if fi, err := os.Lstat(sockPath); err == nil && fi.Mode()&os.ModeSocket != 0 {
			_ = os.Remove(sockPath)
		}
	}
	return firstErr
}

func (s *Server) internalMux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /internal/hook", s.handleHook)
	mux.HandleFunc("POST /internal/mcp/whoami", s.handleMCPWhoami)
	mux.HandleFunc("POST /internal/mcp/bind_task", s.handleMCPBindTask)
	mux.HandleFunc("POST /internal/mcp/send", s.handleMCPSend)
	mux.HandleFunc("POST /internal/mcp/inbox", s.handleMCPInbox)
	mux.HandleFunc("POST /internal/mcp/status", s.handleMCPStatus)
	mux.HandleFunc("POST /internal/mcp/lock", s.handleMCPLock)
	mux.HandleFunc("POST /internal/mcp/unlock", s.handleMCPUnlock)
	mux.HandleFunc("POST /internal/mcp/report_delivery", s.handleMCPReportDelivery)
	mux.HandleFunc("POST /internal/mcp/intent", s.handleMCPIntent)
	mux.HandleFunc("GET /internal/mcp/plate", s.handleMCPPlate)
	return mux
}

func (s *Server) publicMux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)

	v1 := http.NewServeMux()
	v1.HandleFunc("POST /v1/signals", s.handlePostSignal)
	v1.HandleFunc("GET /v1/signals", s.handleListSignals)
	v1.HandleFunc("GET /v1/events", s.handleListEvents)
	v1.HandleFunc("GET /v1/stream", s.handleStream)
	v1.HandleFunc("GET /v1/gates", s.handleListGates)
	v1.HandleFunc("POST /v1/gates/{id}/decide", s.handleDecideGate)
	v1.HandleFunc("GET /v1/approvals", s.handleListApprovals)
	v1.HandleFunc("GET /v1/approvals/{id}", s.handleGetApproval)
	v1.HandleFunc("POST /v1/approvals/{id}/respond", s.handleRespondApproval)
	v1.HandleFunc("GET /v1/plate", s.handleGetPlate)
	v1.HandleFunc("GET /v1/deliveries", s.handleListDeliveries)
	v1.HandleFunc("GET /v1/tasks", s.handleListTasks)
	v1.HandleFunc("GET /v1/work_items", s.handleListWorkItems)

	mux.Handle("/v1/", s.publicMiddleware(v1))
	return mux
}

func (s *Server) publicMiddleware(next http.Handler) http.Handler {
	return PublicMiddleware(next, s.apiTokenValue)
}

// PublicMiddleware applies the shared public API origin, content type, and token checks.
func PublicMiddleware(next http.Handler, tokenValue func() string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
				writeError(w, http.StatusForbidden, errors.New("cross-origin request forbidden"))
				return
			}
		}

		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch:
			ct := strings.TrimSpace(r.Header.Get("Content-Type"))
			mediaType, _, err := mime.ParseMediaType(ct)
			if err != nil || !strings.EqualFold(mediaType, "application/json") {
				writeError(w, http.StatusUnsupportedMediaType, errors.New("Content-Type must be application/json"))
				return
			}
		}

		if token := tokenValue(); token != "" {
			if !hasValidBearerToken(r.Header.Get("Authorization"), token) {
				writeError(w, http.StatusUnauthorized, errors.New("missing or invalid bearer token"))
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}

func hasValidBearerToken(authHeader, expectedToken string) bool {
	if expectedToken == "" {
		return true
	}
	const prefix = "Bearer "
	if len(authHeader) <= len(prefix) || !strings.EqualFold(authHeader[:len(prefix)], prefix) {
		return false
	}
	provided := authHeader[len(prefix):]
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expectedToken)) == 1
}

func enforceHeaderSession(r *http.Request, reqSessionID string) error {
	hdr := strings.TrimSpace(r.Header.Get(HeaderMobiusSession))
	if hdr == "" {
		return nil
	}
	if strings.TrimSpace(reqSessionID) != hdr {
		return errors.New("session_id does not match X-Mobius-Session header")
	}
	return nil
}

// --- Internal Unix Socket Handlers ---

func (s *Server) handleHook(w http.ResponseWriter, r *http.Request) {
	var req engine.ToolActivityInput
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	res, err := s.engine.HandleToolActivity(r.Context(), req)
	if err != nil {
		writeError(w, statusForError(err), err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleMCPWhoami(w http.ResponseWriter, r *http.Request) {
	var req WhoamiRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(req.SessionID) == "" {
		writeError(w, http.StatusBadRequest, errors.New("session_id is required"))
		return
	}
	if err := enforceHeaderSession(r, req.SessionID); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}

	st := s.engine.Store()
	sess, err := st.GetSession(r.Context(), req.SessionID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		sess = domain.SessionBinding{SessionID: req.SessionID}
	}

	if req.Harness != "" {
		sess.Harness = req.Harness
	}
	if req.Mode != "" {
		sess.Mode = req.Mode
	} else if sess.Mode == "" {
		sess.Mode = domain.SessionModeInteractive
	}
	if req.Role != "" {
		sess.Role = req.Role
	} else if sess.Role == "" {
		sess.Role = domain.SessionRoleWorker
	}
	if req.ArsenalID != "" {
		sess.ArsenalID = req.ArsenalID
	}
	if req.TaskID != "" {
		sess.TaskID = req.TaskID
	}
	if req.RepoRoot != "" {
		sess.RepoRoot = req.RepoRoot
	}
	if req.Branch != "" {
		sess.Branch = req.Branch
	}
	sess.LastSeenAt = time.Now().UTC()

	if err := st.UpsertSession(r.Context(), sess); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) handleMCPBindTask(w http.ResponseWriter, r *http.Request) {
	var req BindTaskRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(req.SessionID) == "" || strings.TrimSpace(req.TaskID) == "" {
		writeError(w, http.StatusBadRequest, errors.New("session_id and task_id are required"))
		return
	}
	if err := enforceHeaderSession(r, req.SessionID); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}

	st := s.engine.Store()
	task, err := st.GetTask(r.Context(), req.TaskID)
	if err != nil {
		writeError(w, statusForError(err), err)
		return
	}

	if task.SessionID != "" && task.SessionID != req.SessionID {
		now := time.Now().UTC()
		existingSess, sessErr := st.GetSession(r.Context(), task.SessionID)
		if sessErr == nil {
			if now.Sub(existingSess.LastSeenAt) < defaultSessionActiveTTL {
				writeError(w, http.StatusConflict, fmt.Errorf("task already bound to active session %q", task.SessionID))
				return
			}
		} else if errors.Is(sessErr, store.ErrNotFound) {
			if (task.Status == domain.TaskAssigned || task.Status == domain.TaskInProgress) && now.Sub(task.UpdatedAt) < defaultSessionActiveTTL {
				writeError(w, http.StatusConflict, fmt.Errorf("task already bound to active session %q", task.SessionID))
				return
			}
		} else {
			writeError(w, http.StatusInternalServerError, sessErr)
			return
		}
	}

	sess, err := st.GetSession(r.Context(), req.SessionID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		sess = domain.SessionBinding{SessionID: req.SessionID}
	}

	if req.Harness != "" {
		sess.Harness = req.Harness
	}
	if req.Mode != "" {
		sess.Mode = req.Mode
	} else if sess.Mode == "" {
		sess.Mode = domain.SessionModeInteractive
	}
	if req.Role != "" {
		sess.Role = req.Role
	} else if sess.Role == "" {
		sess.Role = domain.SessionRoleWorker
	}
	if req.ArsenalID != "" {
		sess.ArsenalID = req.ArsenalID
	} else if sess.ArsenalID == "" && task.ArsenalID != "" {
		sess.ArsenalID = task.ArsenalID
	}
	if req.RepoRoot != "" {
		sess.RepoRoot = req.RepoRoot
	} else if sess.RepoRoot == "" && task.RepoRoot != "" {
		sess.RepoRoot = task.RepoRoot
	}
	if req.Branch != "" {
		sess.Branch = req.Branch
	} else if sess.Branch == "" && task.Branch != "" {
		sess.Branch = task.Branch
	}
	sess.TaskID = task.ID
	sess.LastSeenAt = time.Now().UTC()

	if err := st.UpsertSession(r.Context(), sess); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	task.SessionID = sess.SessionID
	if task.RepoRoot == "" && sess.RepoRoot != "" {
		task.RepoRoot = sess.RepoRoot
	}
	if task.Branch == "" && sess.Branch != "" {
		task.Branch = sess.Branch
	}
	task.UpdatedAt = time.Now().UTC()
	if err := st.SaveTask(r.Context(), task); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	writeJSON(w, http.StatusOK, BindTaskResponse{
		Session: sess,
		Task:    task,
	})
}

func (s *Server) handleMCPSend(w http.ResponseWriter, r *http.Request) {
	var req SendMessageRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := enforceHeaderSession(r, req.FromActor); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	msg, err := s.engine.SendMessage(r.Context(), req.ToSession, req.FromActor, req.Urgency, req.Body)
	if err != nil {
		writeError(w, statusForError(err), err)
		return
	}
	writeJSON(w, http.StatusOK, msg)
}

func (s *Server) handleMCPInbox(w http.ResponseWriter, r *http.Request) {
	var req InboxRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(req.SessionID) == "" {
		writeError(w, http.StatusBadRequest, errors.New("session_id is required"))
		return
	}
	if err := enforceHeaderSession(r, req.SessionID); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}

	st := s.engine.Store()
	msgs, err := st.ListInbox(r.Context(), req.SessionID, req.IncludeAcked)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if msgs == nil {
		msgs = []domain.MailboxMessage{}
	}

	if req.Ack && len(msgs) > 0 {
		ids := make([]string, 0, len(msgs))
		for _, m := range msgs {
			if m.AckedAt == nil {
				ids = append(ids, m.ID)
			}
		}
		if len(ids) > 0 {
			if err := st.AckMessages(r.Context(), req.SessionID, ids); err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
		}
	}

	writeJSON(w, http.StatusOK, InboxResponse{Messages: msgs})
}

func (s *Server) handleMCPStatus(w http.ResponseWriter, r *http.Request) {
	var req TaskStatusRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(req.TaskID) == "" || strings.TrimSpace(string(req.Status)) == "" {
		writeError(w, http.StatusBadRequest, errors.New("task_id and status are required"))
		return
	}
	task, delOut, err := s.engine.UpdateTaskStatus(r.Context(), req.TaskID, req.Status, req.PRURL, req.TicketRef, req.Summary)
	if err != nil {
		writeError(w, statusForError(err), err)
		return
	}
	writeJSON(w, http.StatusOK, TaskStatusResponse{
		Task:        task,
		DeliveryOut: delOut,
	})
}

func (s *Server) handleMCPLock(w http.ResponseWriter, r *http.Request) {
	var req LockRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(req.SessionID) == "" || len(req.Paths) == 0 {
		writeError(w, http.StatusBadRequest, errors.New("session_id and non-empty paths are required"))
		return
	}
	if err := enforceHeaderSession(r, req.SessionID); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}

	ttlSec := req.TTLSeconds
	if ttlSec <= 0 {
		ttlSec = defaultLockTTLSec
	}
	if ttlSec > maxLockTTLSec {
		ttlSec = maxLockTTLSec
	}
	ttl := time.Duration(ttlSec) * time.Second

	repoRoot := strings.TrimSpace(req.RepoRoot)
	taskID := strings.TrimSpace(req.TaskID)
	st := s.engine.Store()
	if repoRoot == "" || taskID == "" {
		if sess, err := st.GetSession(r.Context(), req.SessionID); err == nil {
			if repoRoot == "" {
				repoRoot = sess.RepoRoot
			}
			if taskID == "" {
				taskID = sess.TaskID
			}
		}
	}

	now := time.Now().UTC()
	acquired := make([]string, 0, len(req.Paths))
	for _, rawPath := range req.Paths {
		key := buildLockResourceKey(repoRoot, rawPath)
		if key == "" {
			continue
		}
		if err := st.AcquireLock(r.Context(), key, req.SessionID, taskID, ttl, now); err != nil {
			if len(acquired) > 0 {
				_ = st.ReleaseLocks(r.Context(), req.SessionID, acquired)
			}
			writeError(w, statusForError(err), err)
			return
		}
		acquired = append(acquired, key)
	}

	writeJSON(w, http.StatusOK, LockResponse{
		Acquired:  acquired,
		ExpiresAt: now.Add(ttl),
	})
}

func (s *Server) handleMCPUnlock(w http.ResponseWriter, r *http.Request) {
	var req UnlockRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(req.SessionID) == "" {
		writeError(w, http.StatusBadRequest, errors.New("session_id is required"))
		return
	}
	if err := enforceHeaderSession(r, req.SessionID); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}

	st := s.engine.Store()
	repoRoot := strings.TrimSpace(req.RepoRoot)
	if repoRoot == "" && len(req.Paths) > 0 {
		if sess, err := st.GetSession(r.Context(), req.SessionID); err == nil {
			repoRoot = sess.RepoRoot
		}
	}

	var keys []string
	for _, p := range req.Paths {
		if k := buildLockResourceKey(repoRoot, p); k != "" {
			keys = append(keys, k)
		}
	}
	if err := st.ReleaseLocks(r.Context(), req.SessionID, keys); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, UnlockResponse{Released: true})
}

func (s *Server) handleMCPReportDelivery(w http.ResponseWriter, r *http.Request) {
	var req ReportDeliveryRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := enforceHeaderSession(r, req.SessionID); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}

	taskID := strings.TrimSpace(req.TaskID)
	st := s.engine.Store()

	if taskID == "" && strings.TrimSpace(req.SessionID) != "" {
		if sess, err := st.GetSession(r.Context(), req.SessionID); err == nil && sess.TaskID != "" {
			taskID = sess.TaskID
		}
	}

	if taskID == "" && strings.TrimSpace(req.WorkItemID) != "" {
		tasks, err := st.ListTasksByWorkItem(r.Context(), req.WorkItemID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		var open []domain.Task
		for _, t := range tasks {
			if t.Status != domain.TaskMerged && t.Status != domain.TaskFailed {
				open = append(open, t)
			}
		}
		if len(open) == 1 {
			taskID = open[0].ID
		} else if len(open) > 1 {
			writeError(w, http.StatusBadRequest, errors.New("multiple open tasks for work_item_id; specify task_id"))
			return
		}
	}

	if taskID == "" {
		writeError(w, http.StatusBadRequest, errors.New("task_id (or bound session/work_item_id) is required"))
		return
	}

	task, delOut, err := s.engine.UpdateTaskStatus(r.Context(), taskID, domain.TaskMerged, req.PRURL, req.TicketRef, req.Summary)
	if err != nil {
		writeError(w, statusForError(err), err)
		return
	}
	writeJSON(w, http.StatusOK, TaskStatusResponse{
		Task:        task,
		DeliveryOut: delOut,
	})
}

func (s *Server) handleMCPIntent(w http.ResponseWriter, r *http.Request) {
	var intent domain.Intent
	if err := decodeJSON(r, &intent); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	res, err := s.engine.ApplyIntent(r.Context(), intent)
	if err != nil {
		writeError(w, statusForError(err), err)
		return
	}
	dup := res == nil && intent.IdempotencyKey != ""
	writeJSON(w, http.StatusOK, IntentResponse{
		Result:    res,
		Duplicate: dup,
	})
}

func (s *Server) handleMCPPlate(w http.ResponseWriter, r *http.Request) {
	snap, err := s.engine.Registry().PlateSnapshot(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	st := s.engine.Store()
	assigned, err := st.ListTasks(r.Context(), string(domain.TaskAssigned))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	inProgress, err := st.ListTasks(r.Context(), string(domain.TaskInProgress))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	ready, err := st.ListTasks(r.Context(), string(domain.TaskReady))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	active := make([]domain.Task, 0, len(assigned)+len(inProgress))
	active = append(active, assigned...)
	active = append(active, inProgress...)
	if ready == nil {
		ready = []domain.Task{}
	}

	writeJSON(w, http.StatusOK, PlateResponse{
		Plate:       snap,
		ActiveTasks: active,
		ReadyQueue:  ready,
	})
}

// --- Public Local HTTP + WebSocket Handlers ---

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	latestSeq, err := s.engine.Store().LatestEventSeq(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, HealthResponse{OK: true, LatestSeq: latestSeq})
}

func (s *Server) handlePostSignal(w http.ResponseWriter, r *http.Request) {
	var sig domain.SignalIn
	if err := decodeJSON(r, &sig); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	cfg := s.engine.Config()
	normSource := strings.ToLower(strings.TrimSpace(sig.Source))
	expectedToken, hasSourceToken := lookupSourceToken(cfg.Triage.SourceTokens, normSource)
	providedToken := strings.TrimSpace(r.Header.Get(HeaderMobiusSourceToken))
	if hasSourceToken {
		if providedToken == "" || subtle.ConstantTimeCompare([]byte(providedToken), []byte(expectedToken)) != 1 {
			writeError(w, http.StatusUnauthorized, errors.New("missing or invalid source token"))
			return
		}
	} else if len(cfg.Triage.SourceTokens) > 0 && isTrustedSourceConfig(cfg.Triage.TrustedSources, normSource) {
		sig.TrustLevel = domain.TrustUntrusted
	}
	stored, created, err := s.engine.IngestSignal(r.Context(), sig)
	if err != nil {
		writeError(w, statusForError(err), err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, SignalIngestResponse{
		Signal:  stored,
		Created: created,
	})
}

func lookupSourceToken(tokens map[string]string, normSource string) (string, bool) {
	if normSource == "" || len(tokens) == 0 {
		return "", false
	}
	for k, v := range tokens {
		if strings.ToLower(strings.TrimSpace(k)) == normSource {
			trimmed := strings.TrimSpace(v)
			if trimmed == "" {
				return "", false
			}
			return trimmed, true
		}
	}
	return "", false
}

func isTrustedSourceConfig(trusted []string, normSource string) bool {
	if normSource == "" {
		return false
	}
	for _, s := range trusted {
		if strings.ToLower(strings.TrimSpace(s)) == normSource {
			return true
		}
	}
	return false
}

func (s *Server) handleListSignals(w http.ResponseWriter, r *http.Request) {
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	signals, err := s.engine.Store().ListSignals(r.Context(), statusFilter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if signals == nil {
		signals = []domain.SignalIn{}
	}
	writeJSON(w, http.StatusOK, signals)
}

func (s *Server) handleListEvents(w http.ResponseWriter, r *http.Request) {
	sinceSeq, err := parseQueryInt64(r, "since", 0)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	limit, err := parseQueryInt(r, "limit", 0)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	events, err := s.engine.Store().EventsSince(r.Context(), sinceSeq, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if events == nil {
		events = []domain.Event{}
	}
	writeJSON(w, http.StatusOK, events)
}

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	sinceSeq, err := parseQueryInt64(r, "since", 0)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()

	baseCtx, baseCancel := context.WithCancel(r.Context())
	defer baseCancel()

	// Cancel stream if server shuts down.
	s.mu.Lock()
	shutdownCtx := s.shutdownCtx
	s.mu.Unlock()
	if shutdownCtx != nil {
		stop := context.AfterFunc(shutdownCtx, baseCancel)
		defer stop()
	}

	streamCtx := conn.CloseRead(baseCtx)
	ch, err := s.engine.Broker().Subscribe(streamCtx, sinceSeq)
	if err != nil {
		return
	}

	for {
		select {
		case <-streamCtx.Done():
			_ = conn.Close(websocket.StatusNormalClosure, "closed")
			return
		case ev, ok := <-ch:
			if !ok {
				_ = conn.Close(websocket.StatusNormalClosure, "stream ended")
				return
			}
			data, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			writeCtx, cancelWrite := context.WithTimeout(streamCtx, 5*time.Second)
			err = conn.Write(writeCtx, websocket.MessageText, data)
			cancelWrite()
			if err != nil {
				return
			}
		}
	}
}

func (s *Server) handleListGates(w http.ResponseWriter, r *http.Request) {
	cands, err := s.engine.Store().ListCandidates(r.Context(), string(domain.CandidateAwaitingGate))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if cands == nil {
		cands = []domain.Candidate{}
	}
	writeJSON(w, http.StatusOK, cands)
}

func (s *Server) handleDecideGate(w http.ResponseWriter, r *http.Request) {
	candID := strings.TrimSpace(r.PathValue("id"))
	if candID == "" {
		writeError(w, http.StatusBadRequest, errors.New("candidate id is required"))
		return
	}
	var req GateDecideRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	wi, err := s.engine.DecideGate(r.Context(), candID, req.Decision, req.ActorID, req.Note)
	if err != nil {
		writeError(w, statusForError(err), err)
		return
	}
	writeJSON(w, http.StatusOK, GateDecideResponse{
		CandidateID: candID,
		Decision:    req.Decision,
		WorkItem:    wi,
	})
}

func (s *Server) handleListApprovals(w http.ResponseWriter, r *http.Request) {
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	limit, err := parseQueryInt(r, "limit", defaultApprovalsLimit)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if limit <= 0 {
		limit = defaultApprovalsLimit
	}
	if limit > maxApprovalsLimit {
		limit = maxApprovalsLimit
	}
	offset, err := parseQueryInt(r, "offset", 0)
	if err != nil || offset < 0 {
		writeError(w, http.StatusBadRequest, errors.New("invalid offset query param"))
		return
	}
	approvals, err := s.engine.Store().ListApprovalsPaged(r.Context(), statusFilter, limit, offset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if approvals == nil {
		approvals = []domain.ApprovalRequest{}
	}
	writeJSON(w, http.StatusOK, approvals)
}

func (s *Server) handleGetApproval(w http.ResponseWriter, r *http.Request) {
	approvalID := strings.TrimSpace(r.PathValue("id"))
	if approvalID == "" {
		writeError(w, http.StatusBadRequest, errors.New("approval id is required"))
		return
	}
	appr, err := s.engine.Store().GetApproval(r.Context(), approvalID)
	if err != nil {
		writeError(w, statusForError(err), err)
		return
	}
	writeJSON(w, http.StatusOK, appr)
}

func (s *Server) handleRespondApproval(w http.ResponseWriter, r *http.Request) {
	approvalID := strings.TrimSpace(r.PathValue("id"))
	if approvalID == "" {
		writeError(w, http.StatusBadRequest, errors.New("approval id is required"))
		return
	}
	var req ApprovalRespondRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	res, err := s.engine.RespondApproval(r.Context(), approvalID, engine.ApprovalResponseInput{
		Decision:         req.Decision,
		ActorID:          req.ActorID,
		Note:             req.Note,
		Question:         req.Question,
		Constraints:      req.Constraints,
		PriorityOverride: req.PriorityOverride,
	})
	if err != nil {
		writeError(w, statusForError(err), err)
		return
	}
	writeJSON(w, http.StatusOK, ApprovalRespondResponse{
		Approval:  res.Approval,
		Candidate: res.Candidate,
		WorkItem:  res.WorkItem,
	})
}

func (s *Server) handleGetPlate(w http.ResponseWriter, r *http.Request) {
	snap, err := s.engine.Registry().PlateSnapshot(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleListDeliveries(w http.ResponseWriter, r *http.Request) {
	deliveries, err := s.engine.Store().ListDeliveries(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if deliveries == nil {
		deliveries = []domain.Delivery{}
	}
	writeJSON(w, http.StatusOK, deliveries)
}

func (s *Server) handleListTasks(w http.ResponseWriter, r *http.Request) {
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	tasks, err := s.engine.Store().ListTasks(r.Context(), statusFilter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if tasks == nil {
		tasks = []domain.Task{}
	}
	writeJSON(w, http.StatusOK, tasks)
}

func (s *Server) handleListWorkItems(w http.ResponseWriter, r *http.Request) {
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	items, err := s.engine.Store().ListWorkItems(r.Context(), statusFilter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if items == nil {
		items = []domain.WorkItem{}
	}
	writeJSON(w, http.StatusOK, items)
}

// --- Helpers ---

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil {
		return fmt.Errorf("read request body: %w", err)
	}
	if len(bytesTrimSpace(body)) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("decode json: %w", err)
	}
	return nil
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, err error) {
	msg := "internal error"
	if err != nil {
		msg = err.Error()
	}
	writeJSON(w, status, ErrorResponse{Error: msg})
}

func statusForError(err error) int {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, store.ErrLockConflict),
		errors.Is(err, engine.ErrBranchLockConflict),
		errors.Is(err, engine.ErrWIPCapReached),
		errors.Is(err, engine.ErrArsenalIneligible),
		errors.Is(err, arsenal.ErrNoEligibleArsenal):
		return http.StatusConflict
	case errors.Is(err, engine.ErrInvalidInput),
		errors.Is(err, engine.ErrInvalidIntent),
		errors.Is(err, engine.ErrTaskCycle),
		errors.Is(err, domain.ErrInvalidTransition),
		errors.Is(err, arsenal.ErrUnknownArsenal):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

func parseQueryInt64(r *http.Request, key string, def int64) (int64, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid %s query param: %w", key, err)
	}
	return v, nil
}

func parseQueryInt(r *http.Request, key string, def int) (int, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid %s query param: %w", key, err)
	}
	return v, nil
}

func buildLockResourceKey(repoRoot, rawPath string) string {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return ""
	}
	if strings.HasPrefix(p, "file:") || strings.HasPrefix(p, "branch:") {
		return p
	}
	cleaned := filepath.Clean(p)
	if repoRoot != "" && filepath.IsAbs(cleaned) {
		if rel, err := filepath.Rel(repoRoot, cleaned); err == nil && !strings.HasPrefix(rel, "..") && rel != "." {
			cleaned = rel
		}
	}
	return fmt.Sprintf("file:%s:%s", repoRoot, filepath.ToSlash(cleaned))
}
