package driver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/heruujoko/mobius-strip/internal/arsenal"
	"github.com/heruujoko/mobius-strip/internal/domain"
)

const (
	defaultRateLimitFallback = 15 * time.Minute
	maxCapturedOutputBytes   = 2 * 1024 * 1024
	maxStreamLineBytes       = 8 * 1024 * 1024
)

var (
	rateLimitRe  = regexp.MustCompile(`(?i)(?:http(?:/\d(?:\.\d)?)?\s+429\b|\bstatus(?:[_\s-]*code)?["'\s:=]+429\b|\berror(?:[_\s-]*code)?["'\s:=]+429\b|\b429\s+too\s+many\b)|rate[\s_-]*limit|quota[\s_-]*exceeded|usage[\s_-]*limit|too many requests`)
	rfc3339Re    = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
	retryAfterRe = regexp.MustCompile(`(?i)retry[\s_-]*after[:\s]+(\d+)(?:\s*(s|sec|seconds|m|min|minutes|h|hr|hours))?`)
	inDurationRe = regexp.MustCompile(`(?i)\bin\s+(\d+)\s*(s|sec|seconds|m|min|minutes|h|hr|hours)\b`)
)

// CmdFactory constructs an *exec.Cmd; injectable for deterministic unit testing.
type CmdFactory func(ctx context.Context, name string, args ...string) *exec.Cmd

// DriverOptions configures ClaudeDriver and AgyDriver.
type DriverOptions struct {
	Binary        string
	CmdFactory    CmdFactory
	OnCmdPrepared func(cmd *exec.Cmd)
	QuotaProbe    arsenal.QuotaProbe
	NowFunc       func() time.Time
}

// ClaudeDriver executes headless Claude Code CLI invocations.
type ClaudeDriver struct {
	runner *execRunner
}

func NewClaudeDriver(opts DriverOptions) *ClaudeDriver {
	if strings.TrimSpace(opts.Binary) == "" {
		opts.Binary = "claude"
	}
	return &ClaudeDriver{
		runner: newExecRunner("claude", opts),
	}
}

func (d *ClaudeDriver) Name() string { return "claude" }

func (d *ClaudeDriver) Spawn(ctx context.Context, spec SpawnSpec) (RunHandle, error) {
	args := claudeArgs(spec, "")
	return d.runner.launch(ctx, spec, args, nil)
}

func (d *ClaudeDriver) Resume(ctx context.Context, sessionID string, spec SpawnSpec) (RunHandle, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		sessionID = strings.TrimSpace(spec.SessionID)
	}
	if sessionID == "" {
		return nil, errors.New("claude resume requires non-empty sessionID")
	}
	spec.SessionID = sessionID
	args := claudeArgs(spec, sessionID)
	return d.runner.launch(ctx, spec, args, nil)
}

func claudeArgs(spec SpawnSpec, resume string) []string {
	args := []string{"-p"}
	if spec.Restricted == nil {
		args = append(args, spec.Prompt)
	}
	if resume != "" {
		args = append(args, "--resume", resume)
	}
	args = append(args, "--output-format", "stream-json", "--verbose")
	if model := strings.TrimSpace(spec.Model); model != "" {
		args = append(args, "--model", model)
	}
	if restricted := spec.Restricted; restricted != nil {
		args = append(args, "--tools", "", "--strict-mcp-config", "--setting-sources", "", "--no-session-persistence", "--disable-slash-commands", "--permission-mode", "dontAsk", "--system-prompt", restricted.SystemPrompt)
		if restricted.MCPConfig != "" {
			args = append(args, "--mcp-config", restricted.MCPConfig)
		}
		if len(restricted.AllowedTools) > 0 {
			args = append(args, "--allowedTools", strings.Join(restricted.AllowedTools, ","))
		}
		if restricted.JSONSchema != "" {
			args = append(args, "--json-schema", restricted.JSONSchema)
		}
	}
	return args
}

func (d *ClaudeDriver) Cancel(ctx context.Context, sessionID string) error {
	return d.runner.cancel(ctx, sessionID)
}

func (d *ClaudeDriver) ProbeQuota(ctx context.Context) (domain.MagazineStatus, error) {
	return d.runner.probeQuota(ctx)
}

// execRunner implements shared headless process lifecycle, env injection,
// /dev/null stdin protection, process-group cancellation, and rate-limit parsing.
type execRunner struct {
	name          string
	binary        string
	cmdFactory    CmdFactory
	onCmdPrepared func(cmd *exec.Cmd)
	quotaProbe    arsenal.QuotaProbe
	nowFn         func() time.Time

	mu     sync.Mutex
	seq    int
	active map[string]context.CancelFunc
}

func newExecRunner(name string, opts DriverOptions) *execRunner {
	factory := opts.CmdFactory
	if factory == nil {
		factory = exec.CommandContext
	}
	nowFn := opts.NowFunc
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &execRunner{
		name:          name,
		binary:        opts.Binary,
		cmdFactory:    factory,
		onCmdPrepared: opts.OnCmdPrepared,
		quotaProbe:    opts.QuotaProbe,
		nowFn:         nowFn,
		active:        make(map[string]context.CancelFunc),
	}
}

func (r *execRunner) launch(ctx context.Context, spec SpawnSpec, args []string, driverExtraEnv []string) (RunHandle, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	r.mu.Lock()
	sessionID := strings.TrimSpace(spec.SessionID)
	if sessionID == "" {
		r.seq++
		sessionID = fmt.Sprintf("%s_sess_%d", r.name, r.seq)
	}
	spec.SessionID = sessionID
	r.mu.Unlock()

	var (
		runCtx context.Context
		cancel context.CancelFunc
	)
	if spec.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, spec.Timeout)
	} else {
		runCtx, cancel = context.WithCancel(ctx)
	}

	devNull, err := os.Open(os.DevNull)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("open %s: %w", os.DevNull, err)
	}

	cmd := r.cmdFactory(runCtx, r.binary, args...)
	if strings.TrimSpace(spec.WorkDir) != "" {
		cmd.Dir = spec.WorkDir
	}
	cmd.Stdin = devNull
	if spec.Stdin != "" {
		cmd.Stdin = strings.NewReader(spec.Stdin)
	}
	cmd.Env = buildMobiusEnv(os.Environ(), r.name, spec, driverExtraEnv)

	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	} else {
		cmd.SysProcAttr.Setpgid = true
	}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		}
		return nil
	}
	cmd.WaitDelay = 500 * time.Millisecond

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = devNull.Close()
		cancel()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		_ = devNull.Close()
		cancel()
		return nil, fmt.Errorf("stderr pipe: %w", err)
	}

	if r.onCmdPrepared != nil {
		r.onCmdPrepared(cmd)
	}

	if err := cmd.Start(); err != nil {
		_ = devNull.Close()
		cancel()
		return nil, fmt.Errorf("start %s: %w", r.name, err)
	}
	_ = devNull.Close()

	r.mu.Lock()
	r.active[sessionID] = cancel
	r.mu.Unlock()

	handle := &procRunHandle{
		runner:    r,
		sessionID: sessionID,
		cancel:    cancel,
		done:      make(chan struct{}),
	}

	go func() {
		defer func() {
			cancel()
			r.mu.Lock()
			delete(r.active, sessionID)
			r.mu.Unlock()
			close(handle.done)
		}()

		var (
			outMu       sync.Mutex
			outBuf      bytes.Buffer
			rateLimited bool
			resetAt     *time.Time
			resultLine  string
		)

		scanStream := func(rc io.Reader, capture bool) {
			reader := bufio.NewReader(rc)
			for {
				data, oversized, readErr := readStreamLine(reader)
				if oversized {
					if readErr != nil {
						break
					}
					continue
				}
				line := string(data)
				line = strings.TrimSuffix(line, "\r")
				if len(line) > 0 {
					var matched bool
					var parsedReset *time.Time
					if capture && r.name == "claude" {
						var event struct {
							Type          string `json:"type"`
							IsError       bool   `json:"is_error"`
							Result        string `json:"result"`
							RateLimitInfo struct {
								Status   string `json:"status"`
								ResetsAt int64  `json:"resetsAt"`
							} `json:"rate_limit_info"`
						}
						if json.Unmarshal([]byte(line), &event) == nil {
							switch event.Type {
							case "result":
								resultLine = line
								if event.IsError {
									matched, parsedReset = detectRateLimit(event.Result, r.now())
								}
							case "rate_limit_event":
								if event.RateLimitInfo.Status == "rejected" {
									matched = true
									if event.RateLimitInfo.ResetsAt > 0 {
										t := time.Unix(event.RateLimitInfo.ResetsAt, 0).UTC()
										parsedReset = &t
									}
								}
							}
						}
					} else {
						matched, parsedReset = detectRateLimit(line, r.now())
					}
					outMu.Lock()
					if capture && outBuf.Len() < maxCapturedOutputBytes {
						if outBuf.Len() > 0 {
							outBuf.WriteByte('\n')
						}
						rem := maxCapturedOutputBytes - outBuf.Len()
						if len(line) > rem {
							outBuf.WriteString(line[:rem])
						} else {
							outBuf.WriteString(line)
						}
					}
					if matched {
						rateLimited = true
						if parsedReset != nil {
							resetCopy := parsedReset.UTC()
							resetAt = &resetCopy
						}
					}
					outMu.Unlock()
				}
				if readErr != nil {
					break
				}
			}
		}

		var ioWG sync.WaitGroup
		ioWG.Add(2)
		go func() {
			defer ioWG.Done()
			scanStream(stdoutPipe, true)
		}()
		go func() {
			defer ioWG.Done()
			scanStream(stderrPipe, false)
		}()

		ioWG.Wait()
		waitErr := cmd.Wait()

		exitCode := 0
		if waitErr != nil {
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				exitCode = exitErr.ExitCode()
			} else {
				exitCode = -1
			}
		}

		if rateLimited && resetAt == nil {
			fallback := r.now().Add(defaultRateLimitFallback)
			resetAt = &fallback
		}

		handle.result = RunResult{
			SessionID:   sessionID,
			ExitCode:    exitCode,
			Output:      outBuf.String(),
			ResultLine:  resultLine,
			RateLimited: rateLimited,
			ResetAt:     resetAt,
			Err:         waitErr,
		}
	}()

	return handle, nil
}

// readStreamLine retains at most one bounded line while draining any excess.
func readStreamLine(r *bufio.Reader) ([]byte, bool, error) {
	var line []byte
	oversized := false
	for {
		chunk, err := r.ReadSlice('\n')
		if len(chunk) > 0 && chunk[len(chunk)-1] == '\n' {
			chunk = chunk[:len(chunk)-1]
		}
		if !oversized {
			if len(chunk) > maxStreamLineBytes-len(line) {
				line = nil
				oversized = true
			} else {
				needed := len(line) + len(chunk)
				if needed > cap(line) {
					size := max(needed, cap(line)*2)
					if size > maxStreamLineBytes {
						size = maxStreamLineBytes
					}
					next := make([]byte, len(line), size)
					copy(next, line)
					line = next
				}
				line = append(line, chunk...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return line, oversized, err
	}
}

func (r *execRunner) cancel(_ context.Context, sessionID string) error {
	r.mu.Lock()
	cancelFn := r.active[sessionID]
	delete(r.active, sessionID)
	r.mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	return nil
}

func (r *execRunner) probeQuota(ctx context.Context) (domain.MagazineStatus, error) {
	if r.quotaProbe != nil {
		return r.quotaProbe.Probe(ctx)
	}
	return domain.MagazineStatus{
		RemainingPct: 100,
		Confidence:   domain.ConfidenceUnknown,
		Source:       "driver:" + r.name,
	}, nil
}

func (r *execRunner) now() time.Time {
	if r.nowFn != nil {
		return r.nowFn().UTC()
	}
	return time.Now().UTC()
}

type procRunHandle struct {
	runner    *execRunner
	sessionID string
	cancel    context.CancelFunc
	done      chan struct{}
	result    RunResult
}

func (h *procRunHandle) SessionID() string {
	return h.sessionID
}

func (h *procRunHandle) Wait(ctx context.Context) RunResult {
	select {
	case <-h.done:
		return h.result
	case <-ctx.Done():
		h.cancel()
		<-h.done
		res := h.result
		if res.Err == nil {
			res.Err = ctx.Err()
		}
		return res
	}
}

func (h *procRunHandle) Cancel() error {
	return h.runner.cancel(context.Background(), h.sessionID)
}

// buildMobiusEnv merges parent environment variables with Mobius runtime variables
// and any extra variables without ever logging environment contents.
func buildMobiusEnv(base []string, driverName string, spec SpawnSpec, driverExtra []string) []string {
	overrides := make(map[string]string)

	harness := strings.TrimSpace(spec.Harness)
	if harness == "" {
		harness = driverName
	}
	role := strings.TrimSpace(string(spec.Role))
	if role == "" {
		role = string(domain.SessionRoleWorker)
	}

	overrides["MOBIUS_SESSION_ID"] = spec.SessionID
	overrides["MOBIUS_SOCK"] = spec.SocketPath
	if spec.Restricted != nil {
		overrides["MOBIUS_MANAGED"] = "0"
	} else {
		overrides["MOBIUS_MANAGED"] = "1"
	}
	overrides["MOBIUS_HARNESS"] = harness
	overrides["MOBIUS_ROLE"] = role
	overrides["MOBIUS_ARSENAL_ID"] = spec.ArsenalID
	overrides["MOBIUS_TASK_ID"] = spec.TaskID

	applyKV := func(pairs []string) {
		for _, kv := range pairs {
			if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
				overrides[k] = v
			}
		}
	}
	applyKV(driverExtra)
	applyKV(spec.ExtraEnv)

	result := make([]string, 0, len(base)+len(overrides))
	seen := make(map[string]struct{}, len(overrides))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			result = append(result, kv)
			continue
		}
		if val, replaced := overrides[k]; replaced {
			result = append(result, k+"="+val)
			seen[k] = struct{}{}
			continue
		}
		result = append(result, kv)
	}
	for k, v := range overrides {
		if _, already := seen[k]; !already {
			result = append(result, k+"="+v)
		}
	}
	return result
}

func detectRateLimit(line string, now time.Time) (bool, *time.Time) {
	if !rateLimitRe.MatchString(line) {
		return false, nil
	}
	if m := rfc3339Re.FindString(line); m != "" {
		if ts, err := time.Parse(time.RFC3339Nano, m); err == nil {
			utc := ts.UTC()
			return true, &utc
		}
	}
	if sub := retryAfterRe.FindStringSubmatch(line); len(sub) >= 2 {
		if n, err := strconv.Atoi(sub[1]); err == nil && n > 0 {
			unit := ""
			if len(sub) >= 3 {
				unit = sub[2]
			}
			ts := now.UTC().Add(parseDurationUnit(n, unit))
			return true, &ts
		}
	}
	if sub := inDurationRe.FindStringSubmatch(line); len(sub) >= 3 {
		if n, err := strconv.Atoi(sub[1]); err == nil && n > 0 {
			ts := now.UTC().Add(parseDurationUnit(n, sub[2]))
			return true, &ts
		}
	}
	return true, nil
}

func parseDurationUnit(n int, unit string) time.Duration {
	switch strings.ToLower(strings.TrimSpace(unit)) {
	case "m", "min", "minutes":
		return time.Duration(n) * time.Minute
	case "h", "hr", "hours":
		return time.Duration(n) * time.Hour
	default:
		return time.Duration(n) * time.Second
	}
}
