package setup

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	// MaxUnixSocketPathLen leaves a 4-byte safety margin under macOS's 104-byte sun_path limit.
	MaxUnixSocketPathLen = 100
	harnessProbeTimeout  = 3 * time.Second
)

// CmdRunner abstracts PATH lookup and subprocess execution for testability.
type CmdRunner interface {
	LookPath(file string) (string, error)
	Run(ctx context.Context, name string, args ...string) (stdout string, stderr string, err error)
}

// OSCmdRunner executes real OS commands with /dev/null attached to stdin so
// headless CLI probes (e.g. claude -p / agy -p on macOS) never block waiting for input.
type OSCmdRunner struct{}

// LookPath resolves file on PATH via exec.LookPath.
func (OSCmdRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

// Run executes name args with context cancellation and /dev/null stdin.
func (OSCmdRunner) Run(ctx context.Context, name string, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	devNull, err := os.Open(os.DevNull)
	if err == nil {
		defer devNull.Close()
		cmd.Stdin = devNull
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	return stdout.String(), stderr.String(), runErr
}

// HarnessInfo describes the presence and version of a coding harness CLI.
type HarnessInfo struct {
	Name     string `json:"name"`
	Found    bool   `json:"found"`
	Path     string `json:"path,omitempty"`
	Version  string `json:"version,omitempty"`
	ProbeErr string `json:"probe_err,omitempty"`
}

// EnvReport summarizes the detected local environment for init and doctor.
type EnvReport struct {
	HomeDir            string      `json:"home_dir"`
	ConfigPath         string      `json:"config_path"`
	ConfigExists       bool        `json:"config_exists"`
	DBPath             string      `json:"db_path"`
	SocketPath         string      `json:"socket_path"`
	SocketPathFallback bool        `json:"socket_path_fallback"`
	MobiusPath         string      `json:"mobius_path,omitempty"`
	MobiusOnPath       bool        `json:"mobius_on_path"`
	MobiusCmd          string      `json:"mobius_cmd"`
	Claude             HarnessInfo `json:"claude"`
	Agy                HarnessInfo `json:"agy"`
}

// DefaultSocketPath returns <homeDir>/.mobius/mobius.sock unless it exceeds
// MaxUnixSocketPathLen, in which case it falls back to /tmp/mobius-<uid>.sock.
func DefaultSocketPath(homeDir string) (path string, fallback bool) {
	candidate := filepath.Join(homeDir, ".mobius", "mobius.sock")
	if len(candidate) > MaxUnixSocketPathLen {
		return filepath.Join("/tmp", fmt.Sprintf("mobius-%d.sock", os.Getuid())), true
	}
	return candidate, false
}

// DetectEnv inspects paths, the mobius binary, and Claude Code / agy CLIs.
func DetectEnv(ctx context.Context, homeDir, mobiusExecPath string, runner CmdRunner) EnvReport {
	if runner == nil {
		runner = OSCmdRunner{}
	}
	if strings.TrimSpace(homeDir) == "" {
		homeDir, _ = os.UserHomeDir()
	}

	mobiusDir := filepath.Join(homeDir, ".mobius")
	cfgPath := filepath.Join(mobiusDir, "mobius.toml")
	_, statErr := os.Stat(cfgPath)
	sockPath, sockFallback := DefaultSocketPath(homeDir)

	rep := EnvReport{
		HomeDir:            homeDir,
		ConfigPath:         cfgPath,
		ConfigExists:       statErr == nil,
		DBPath:             filepath.Join(mobiusDir, "mobius.db"),
		SocketPath:         sockPath,
		SocketPathFallback: sockFallback,
		MobiusCmd:          "mobius",
	}

	if p, err := runner.LookPath("mobius"); err == nil && strings.TrimSpace(p) != "" {
		rep.MobiusOnPath = true
		rep.MobiusPath = strings.TrimSpace(p)
		rep.MobiusCmd = "mobius"
	} else if execTrimmed := strings.TrimSpace(mobiusExecPath); execTrimmed != "" {
		rep.MobiusPath = execTrimmed
		rep.MobiusCmd = execTrimmed
	}

	rep.Claude = probeHarness(ctx, "claude", runner)
	rep.Agy = probeHarness(ctx, "agy", runner)
	return rep
}

func probeHarness(ctx context.Context, name string, runner CmdRunner) HarnessInfo {
	info := HarnessInfo{Name: name}
	path, err := runner.LookPath(name)
	if err != nil || strings.TrimSpace(path) == "" {
		return info
	}
	info.Found = true
	info.Path = strings.TrimSpace(path)

	probeCtx, cancel := context.WithTimeout(ctx, harnessProbeTimeout)
	defer cancel()
	stdout, stderr, err := runner.Run(probeCtx, name, "--version")
	if err != nil {
		info.ProbeErr = formatProbeErr(err, stderr)
		return info
	}
	ver := firstLine(stdout)
	if ver == "" {
		ver = firstLine(stderr)
	}
	info.Version = ver
	return info
}

var secretSnippetRe = regexp.MustCompile(`(?i)\b(bearer\s+\S+|(?:api[_-]?key|token|secret|password)\s*[:=]\s*\S+)`)

func formatProbeErr(err error, stderr string) string {
	msg := sanitizeProbeSnippet(err.Error())
	if errLine := sanitizeProbeSnippet(firstLine(stderr)); errLine != "" && !strings.Contains(msg, errLine) {
		msg = msg + ": " + errLine
	}
	const maxLen = 200
	if len(msg) > maxLen {
		msg = msg[:maxLen] + "..."
	}
	return msg
}

func sanitizeProbeSnippet(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	return secretSnippetRe.ReplaceAllString(s, "<redacted>")
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if idx := strings.IndexAny(s, "\r\n"); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return s
}
