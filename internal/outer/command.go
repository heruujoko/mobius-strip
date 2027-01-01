package outer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/heruujoko/mobius-strip/internal/store"
)

// ActiveRun is a fetch run whose tools are currently available.
type ActiveRun struct {
	ID, Ingester    string
	AllowedCommands []string
	WorkDir         string
}
type SubmitTotals struct {
	New, Changed, Unchanged, Closed, Rejected, SubmitCalls, CommandsOK, CommandsFailed int
	FirstCommand                                                                       string
}
type activeRun struct {
	ActiveRun
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	mu     sync.Mutex
	totals SubmitTotals
}
type RunTable struct {
	mu   sync.Mutex
	runs map[string]*activeRun
}

func NewRunTable() *RunTable { return &RunTable{runs: make(map[string]*activeRun)} }
func (t *RunTable) Begin(ctx context.Context, run ActiveRun) error {
	if ctx == nil || ctx.Err() != nil || strings.TrimSpace(run.ID) == "" || strings.TrimSpace(run.Ingester) == "" || strings.Contains(run.ID, "/") {
		return errors.New("invalid run; provide an active context, run ID and ingester")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.runs[run.ID]; ok {
		return errors.New("run already active; use a unique ID")
	}
	run.AllowedCommands = slices.Clone(run.AllowedCommands)
	c, cancel := context.WithCancel(ctx)
	t.runs[run.ID] = &activeRun{ActiveRun: run, ctx: c, cancel: cancel}
	return nil
}
func (t *RunTable) End(id string) SubmitTotals {
	t.mu.Lock()
	r := t.runs[id]
	if r != nil {
		delete(t.runs, id)
		r.cancel()
	}
	t.mu.Unlock()
	if r == nil {
		return SubmitTotals{}
	}
	r.wg.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.totals
}
func (t *RunTable) acquire(id string) *activeRun {
	t.mu.Lock()
	defer t.mu.Unlock()
	r := t.runs[id]
	if r == nil || r.ctx.Err() != nil {
		return nil
	}
	r.wg.Add(1)
	return r
}

// Allowed checks for an exact word prefix, without invoking a shell.
func Allowed(argv, allowed []string) bool { return matchedCommand(argv, allowed) != "" }
func matchedCommand(argv, allowed []string) string {
	for _, a := range allowed {
		want := strings.Fields(a)
		if len(want) > 0 && len(argv) >= len(want) && slices.Equal(argv[:len(want)], want) {
			return strings.Join(want, " ")
		}
	}
	return ""
}

type toolHandler struct {
	runs           *RunTable
	st             *store.Store
	log            *slog.Logger
	commandTimeout time.Duration
}

func NewToolHandler(runs *RunTable, st *store.Store, log *slog.Logger) http.Handler {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &toolHandler{runs: runs, st: st, log: log, commandTimeout: 60 * time.Second}
}
func (h *toolHandler) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "use POST", http.StatusMethodNotAllowed)
		return
	}
	path := strings.Split(strings.TrimPrefix(req.URL.Path, "/internal/outer/runs/"), "/")
	if !strings.HasPrefix(req.URL.Path, "/internal/outer/runs/") || len(path) != 2 || (path[1] != "command" && path[1] != "submit") {
		http.NotFound(w, req)
		return
	}
	r := h.runs.acquire(path[0])
	if r == nil {
		http.Error(w, "run is not active; start a fetch run", http.StatusNotFound)
		return
	}
	defer r.wg.Done()
	req.Body = http.MaxBytesReader(w, req.Body, 2<<20)
	ctx, cancel := context.WithCancel(r.ctx)
	stop := context.AfterFunc(req.Context(), cancel)
	defer func() { stop(); cancel() }()
	if path[1] == "command" {
		h.command(ctx, w, req, r)
	} else {
		h.submit(ctx, w, req, r)
	}
}
func jsonReply(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

type cappedBuffer struct {
	buf       bytes.Buffer
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	remaining := 256*1024 - b.buf.Len()
	if remaining < len(p) {
		b.truncated = true
	}
	if remaining > 0 {
		_, _ = b.buf.Write(p[:min(remaining, len(p))])
	}
	return n, nil
}
func (h *toolHandler) command(ctx context.Context, w http.ResponseWriter, req *http.Request, r *activeRun) {
	var in struct {
		Argv []string `json:"argv"`
	}
	if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
		http.Error(w, "invalid command request; provide argv", http.StatusBadRequest)
		return
	}
	match := matchedCommand(in.Argv, r.AllowedCommands)
	if match == "" {
		http.Error(w, "command not allowed; use an allowed command", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, h.commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, in.Argv[0], in.Argv[1:]...)
	cmd.Dir = r.WorkDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 500 * time.Millisecond
	var out, errout cappedBuffer
	cmd.Stdout = &out
	cmd.Stderr = &errout
	start := time.Now()
	err := cmd.Run()
	r.mu.Lock()
	if r.totals.FirstCommand == "" {
		r.totals.FirstCommand = in.Argv[0]
	}
	if err != nil || ctx.Err() != nil {
		r.totals.CommandsFailed++
	} else {
		r.totals.CommandsOK++
	}
	r.mu.Unlock()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	exit := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			exit = ee.ExitCode()
		} else {
			h.log.Info("ingester command failed", "ingester", r.Ingester, "command", match, "duration", time.Since(start))
			http.Error(w, "command could not run; check the configured executable and working directory", http.StatusInternalServerError)
			return
		}
	}
	h.log.Info("ingester command finished", "ingester", r.Ingester, "command", match, "exit_code", exit, "duration", time.Since(start))
	jsonReply(w, map[string]any{"exit_code": exit, "stdout": out.buf.String(), "stderr": errout.buf.String(), "truncated": out.truncated || errout.truncated})
}
