// Package service installs, removes and inspects the background service that
// runs "mobius outer": a systemd user unit on Linux, a LaunchAgent on macOS.
package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// State is the condition of the background service.
type State int

const (
	StateUnknown State = iota
	StateRunning
	StateStopped
	StateNotInstalled
)

// Runner runs a service manager command. setup.OSCmdRunner implements it.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (stdout string, stderr string, err error)
}

// Manager controls the service for one user. Every outside effect goes through
// its fields, so tests never reach a real service manager.
type Manager struct {
	GOOS          string
	Home          string
	User          string
	UID           int
	XDGRuntimeDir string
	XDGConfigHome string
	Exe           string // program the service starts; needed only by Install
	Path          string // PATH to filter and store in the service
	Runner        Runner
	Sleep         func(time.Duration)
	Out           io.Writer
	Err           io.Writer
}

// Install writes the service file and starts the service. Repeating it
// refreshes the file and restarts the service.
func (m *Manager) Install(ctx context.Context) error {
	switch m.GOOS {
	case "linux":
		return m.installSystemd(ctx)
	case "darwin":
		return m.installLaunchd(ctx)
	}
	return m.unsupported()
}

// Uninstall stops and removes the service. A missing service is a success.
func (m *Manager) Uninstall(ctx context.Context) error {
	path, err := m.servicePath()
	if err != nil {
		return err
	}
	exists, err := fileExists(path)
	if err != nil {
		return err
	}
	if !exists {
		fmt.Fprintln(m.Out, "The mobius service is not installed; nothing to remove.")
		return nil
	}
	if m.GOOS == "darwin" {
		err = m.uninstallLaunchd(ctx, path)
	} else {
		err = m.uninstallSystemd(ctx, path)
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(m.Out, "Removed the mobius service. ~/.mobius was left in place.")
	return nil
}

// Status reports whether the service is running, stopped or not installed.
func (m *Manager) Status(ctx context.Context) (State, error) {
	path, err := m.servicePath()
	if err != nil {
		return StateUnknown, err
	}
	exists, err := fileExists(path)
	if err != nil {
		return StateUnknown, err
	}
	if !exists {
		return StateNotInstalled, nil
	}
	if m.GOOS == "darwin" {
		return m.statusLaunchd(ctx)
	}
	return m.statusSystemd(ctx)
}

func (m *Manager) servicePath() (string, error) {
	switch m.GOOS {
	case "linux":
		return m.unitPath(), nil
	case "darwin":
		return m.plistPath(), nil
	}
	return "", m.unsupported()
}

func (m *Manager) unsupported() error {
	return fmt.Errorf("background services are supported on Linux and macOS, not %s; run \"mobius outer\" yourself instead", m.GOOS)
}

// commandError describes a failed command. It uses only standard error:
// "launchctl print" writes the service's environment to standard output.
func commandError(name, stderr string, err error) error {
	if detail := strings.TrimSpace(stderr); detail != "" {
		return fmt.Errorf("%s failed: %s (%w)", name, detail, err)
	}
	return fmt.Errorf("%s failed: %w", name, err)
}

func fileExists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect service file; check its permissions: %w", err)
	}
	return true, nil
}

// writeFileAtomic replaces path in one step, creating its folder if needed.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".mobius-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // does nothing once the rename succeeds
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// FilterPath keeps the absolute folders of a PATH value, without duplicates.
// Relative entries would mean something else in the service's working folder.
func FilterPath(path string) string {
	seen := map[string]bool{}
	var keep []string
	for _, dir := range strings.Split(path, ":") {
		if !filepath.IsAbs(dir) {
			continue
		}
		if dir = filepath.Clean(dir); !seen[dir] {
			seen[dir] = true
			keep = append(keep, dir)
		}
	}
	return strings.Join(keep, ":")
}

// checkText rejects values that a service file cannot hold on one line.
func checkText(what, value string) error {
	if !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) {
		return fmt.Errorf("%s %q contains a line break, another control character or invalid UTF-8; rename that folder or remove it, then try again", what, value)
	}
	return nil
}

func checkAbs(what, value string) error {
	if !filepath.IsAbs(value) {
		return fmt.Errorf("%s %q is not an absolute path", what, value)
	}
	return checkText(what, value)
}

// ResolveInput holds what ResolveExecutable needs to know about the process.
type ResolveInput struct {
	Argv0      string
	Executable func() (string, error)       // normally os.Executable
	LookPath   func(string) (string, error) // normally exec.LookPath
}

// goRunPath matches programs built by "go run": in a temporary go-build
// folder, or in the Go build cache as <2 hex>/<64 hex>-d/<name>.
var goRunPath = regexp.MustCompile(`/go-build[0-9]*/|/[0-9a-f]{2}/[0-9a-f]{64}-d/[^/]+$`)

// ResolveExecutable returns the absolute path the program was started from.
// It keeps symbolic links, because a package manager points a stable link at a
// versioned file that the next upgrade deletes. os.Executable follows links on
// Linux, so it serves to confirm the path and as the fallback.
func ResolveExecutable(in ResolveInput) (string, error) {
	real, err := in.Executable()
	if err != nil {
		return "", fmt.Errorf("find the mobius program; start it by its full path: %w", err)
	}
	exe := real
	if started, ok := startedFrom(in); ok && sameFile(started, real) {
		exe = started
	}
	if goRunPath.MatchString(exe) || goRunPath.MatchString(real) {
		return "", errors.New("this program was built by \"go run\" and its file is temporary; build or install mobius first, then run \"mobius service install\" from the installed program")
	}
	return exe, nil
}

func startedFrom(in ResolveInput) (string, bool) {
	path := in.Argv0
	if !strings.Contains(path, "/") {
		var err error
		if path, err = in.LookPath(path); err != nil {
			return "", false
		}
	}
	path, err := filepath.Abs(path)
	return path, err == nil
}

func sameFile(a, b string) bool {
	ai, errA := os.Stat(a)
	bi, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ai, bi)
}

func isNotFound(err error) bool { return errors.Is(err, exec.ErrNotFound) }
