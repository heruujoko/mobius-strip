package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// UnitName is the systemd user unit.
const UnitName = "mobius-outer.service"

// RenderUnit returns the systemd unit. path must already be filtered; an empty
// one leaves PATH to systemd.
//
// The directives follow different rules, checked against systemd 262:
//   - "%" starts a specifier in all three, so it is doubled.
//   - "$" is literal in all three. Doubling it, as for ExecStart arguments,
//     would name a different program.
//   - ExecStart and Environment are unquoted and unescaped. Even so, systemd
//     refuses a program path with quotes, backslashes or glob characters.
//   - EnvironmentFile takes the rest of the line as a glob pattern, where
//     quotes are ordinary characters.
func RenderUnit(exe, home, path string) (string, error) {
	if err := errors.Join(checkAbs("program path", exe), checkAbs("home folder", home), checkText("PATH", path)); err != nil {
		return "", err
	}
	if strings.ContainsAny(exe, `"'\*?[`) {
		return "", fmt.Errorf("systemd cannot run %s, because its path contains a quote, a backslash or one of *?[; install mobius in another folder and try again", exe)
	}
	environment := ""
	if path != "" {
		environment = "Environment=" + systemdQuote("PATH="+path) + "\n"
	}
	envFile := strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, `%`, `%%`).Replace(serviceEnvPath(home))
	return `# Written by "mobius service install". Running it again replaces this file.
[Unit]
Description=mobius outer loop

[Service]
Type=simple
ExecStart=` + systemdQuote(exe) + ` outer
` + environment + `EnvironmentFile=-` + envFile + `
Restart=on-failure
RestartSec=10

[Install]
WantedBy=default.target
`, nil
}

func systemdQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(s) + `"`
}

func serviceEnvPath(home string) string {
	return filepath.Join(home, ".mobius", "service.env")
}

func (m *Manager) unitPath() string {
	config := m.XDGConfigHome
	if !filepath.IsAbs(config) {
		config = filepath.Join(m.Home, ".config")
	}
	return filepath.Join(config, "systemd", "user", UnitName)
}

func (m *Manager) installSystemd(ctx context.Context) error {
	if m.XDGRuntimeDir == "" {
		return m.noSession("XDG_RUNTIME_DIR is not set")
	}
	unit, err := RenderUnit(m.Exe, m.Home, FilterPath(m.Path))
	if err != nil {
		return err
	}
	path := m.unitPath()
	existed, err := fileExists(path)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(path, []byte(unit), 0o644); err != nil {
		return fmt.Errorf("write service file; check the folder's permissions: %w", err)
	}
	m.warnServiceEnv()

	if err := m.systemctl(ctx, "daemon-reload"); err != nil {
		if existed {
			return fmt.Errorf("%w\nThe service file %s was rewritten but not loaded; a running service still uses its old settings", err, path)
		}
		// Without systemd, a leftover file could not be uninstalled later.
		if rmErr := os.Remove(path); rmErr != nil {
			return fmt.Errorf("%w\nThe service is not enabled, but its file could not be removed; delete %s", err, path)
		}
		return fmt.Errorf("%w\nThe service file was removed again, so the service is not installed", err)
	}
	if err := m.systemctl(ctx, "enable", UnitName); err != nil {
		return fmt.Errorf("%w\nThe service file %s is written, but the service is not enabled and was not restarted. Fix the error and run \"mobius service install\" again", err, path)
	}
	if err := m.systemctl(ctx, "restart", UnitName); err != nil {
		return fmt.Errorf("%w\nThe service file %s is written and the service is enabled but not started. See \"journalctl --user -u mobius-outer\", then run \"mobius service install\" again", err, path)
	}
	if _, stderr, err := m.Runner.Run(ctx, "loginctl", "enable-linger", m.User); err != nil && !m.lingerEnabled(ctx) {
		fmt.Fprintf(m.Err, "warning: %v\nThe service is running, but it stops when you log out and does not start at boot. To change that, run:\n  sudo loginctl enable-linger %s\n",
			commandError("loginctl enable-linger", stderr, err), m.User)
	}
	fmt.Fprintf(m.Out, "Installed and started the mobius service (%s).\nLogs: journalctl --user -u mobius-outer\n", path)
	return nil
}

// lingerEnabled reports whether lingering is known to be on. Without polkit,
// enable-linger is refused even then.
func (m *Manager) lingerEnabled(ctx context.Context) bool {
	stdout, _, err := m.Runner.Run(ctx, "loginctl", "show-user", m.User, "--property=Linger", "--value")
	return err == nil && strings.TrimSpace(stdout) == "yes"
}

func (m *Manager) uninstallSystemd(ctx context.Context, path string) error {
	if m.XDGRuntimeDir == "" {
		return fmt.Errorf("%w\nThe service is still installed", m.noSession("XDG_RUNTIME_DIR is not set"))
	}
	if err := m.systemctl(ctx, "disable", "--now", UnitName); err != nil {
		return fmt.Errorf("%w\nThe service is still installed. If systemd no longer runs on this machine, delete %s", err, path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("the service is stopped and disabled, but its file could not be removed; delete it yourself: %w", err)
	}
	if err := m.systemctl(ctx, "daemon-reload"); err != nil {
		return fmt.Errorf("%w\nThe service is stopped and its file is removed; run \"systemctl --user daemon-reload\" to finish", err)
	}
	return nil
}

func (m *Manager) statusSystemd(ctx context.Context) (State, error) {
	if m.XDGRuntimeDir == "" {
		return StateUnknown, m.noSession("XDG_RUNTIME_DIR is not set")
	}
	// is-active exits non-zero for every state but active, so read its output.
	stdout, stderr, err := m.Runner.Run(ctx, "systemctl", "--user", "is-active", UnitName)
	switch strings.TrimSpace(stdout) {
	case "active", "reloading", "refreshing":
		return StateRunning, nil
	case "inactive", "failed", "activating", "deactivating", "maintenance", "unknown":
		return StateStopped, nil // "activating" is the pause before a restart
	}
	if err == nil {
		err = fmt.Errorf("unexpected answer %q", strings.TrimSpace(stdout))
	}
	return StateUnknown, m.systemctlError("is-active", stderr, err)
}

func (m *Manager) systemctl(ctx context.Context, args ...string) error {
	_, stderr, err := m.Runner.Run(ctx, "systemctl", append([]string{"--user"}, args...)...)
	if err != nil {
		return m.systemctlError(args[0], stderr, err)
	}
	return nil
}

func (m *Manager) systemctlError(verb, stderr string, err error) error {
	low := strings.ToLower(stderr)
	if isNotFound(err) {
		return errors.New("systemctl was not found, so this machine has no systemd to run the service; run \"mobius outer\" yourself, or from your own service manager")
	}
	if strings.Contains(low, "bus") && strings.Contains(low, "connect") || strings.Contains(low, "not been booted with systemd") {
		return m.noSession(strings.TrimSpace(stderr))
	}
	return commandError("systemctl --user "+verb, stderr, err)
}

func (m *Manager) noSession(why string) error {
	return fmt.Errorf("no systemd user session for %s (%s). \"su\" and \"sudo\" do not start one: log in as that user directly, for example over SSH, and try again. Or run \"mobius outer\" yourself", m.User, why)
}

// warnServiceEnv checks only the file's mode; it never opens the file.
func (m *Manager) warnServiceEnv() {
	path := serviceEnvPath(m.Home)
	if fi, err := os.Stat(path); err == nil && fi.Mode().Perm()&0o044 != 0 {
		fmt.Fprintf(m.Err, "warning: other users can read %s, which may hold secrets. Run: chmod 600 ~/.mobius/service.env\n", path)
	}
}
