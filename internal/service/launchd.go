package service

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Label is the LaunchAgent label.
const Label = "io.github.heruujoko.mobius.outer"

// launchd gives a stopping service 20 s before it kills it, so wait longer.
const (
	unloadPoll  = 250 * time.Millisecond
	unloadPolls = 100
)

// RenderPlist returns the LaunchAgent. path must already be filtered; an empty
// one leaves PATH to launchd.
func RenderPlist(exe, path, logFile string) (string, error) {
	if err := errors.Join(checkAbs("program path", exe), checkAbs("log file", logFile), checkText("PATH", path)); err != nil {
		return "", err
	}
	environment := ""
	if path != "" {
		environment = `	<key>EnvironmentVariables</key>
	<dict>
		<key>PATH</key>
		<string>` + xmlText(path) + `</string>
	</dict>
`
	}
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- Written by "mobius service install". Running it again replaces this file. -->
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + Label + `</string>
	<key>ProgramArguments</key>
	<array>
		<string>` + xmlText(exe) + `</string>
		<string>outer</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
` + environment + `	<key>StandardOutPath</key>
	<string>` + xmlText(logFile) + `</string>
	<key>StandardErrorPath</key>
	<string>` + xmlText(logFile) + `</string>
</dict>
</plist>
`, nil
}

func xmlText(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s)) // a strings.Builder never fails
	return b.String()
}

func (m *Manager) plistPath() string {
	return filepath.Join(m.Home, "Library", "LaunchAgents", Label+".plist")
}

func (m *Manager) domain() string { return fmt.Sprintf("gui/%d", m.UID) }
func (m *Manager) target() string { return m.domain() + "/" + Label }

func (m *Manager) refuseRoot() error {
	if m.UID == 0 {
		return errors.New("a LaunchAgent belongs to a normal user, not root; run the command again without sudo, or run \"mobius outer\" yourself")
	}
	return nil
}

func (m *Manager) installLaunchd(ctx context.Context) error {
	if err := m.refuseRoot(); err != nil {
		return err
	}
	logFile := filepath.Join(m.Home, ".mobius", "logs", "outer.log")
	plist, err := RenderPlist(m.Exe, FilterPath(m.Path), logFile)
	if err != nil {
		return err
	}
	if err := prepareLog(logFile); err != nil {
		return fmt.Errorf("prepare the log file; check the permissions of ~/.mobius: %w", err)
	}
	path := m.plistPath()
	if err := writeFileAtomic(path, []byte(plist), 0o644); err != nil {
		return fmt.Errorf("write service file; check the folder's permissions: %w", err)
	}
	if err := m.unload(ctx); err != nil {
		return fmt.Errorf("%w\nThe service file %s is written, but the new settings are not in use. Run \"mobius service install\" again", err, path)
	}
	if _, stderr, err := m.Runner.Run(ctx, "launchctl", "bootstrap", m.domain(), path); err != nil {
		return fmt.Errorf("%w\nThe service file %s is written, but the service is not running; macOS starts it at your next login. Starting it now needs a graphical login session for this user, which SSH alone does not provide. Or run \"mobius outer\" yourself",
			commandError("launchctl bootstrap", stderr, err), path)
	}
	fmt.Fprintf(m.Out, "Installed and started the mobius service (%s).\nLogs: %s\n", path, logFile)
	return nil
}

// prepareLog creates the log file first, because launchd would make it
// readable by other users.
func prepareLog(logFile string) error {
	dir := filepath.Dir(logFile)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(f.Chmod(0o600), f.Close())
}

func (m *Manager) uninstallLaunchd(ctx context.Context, path string) error {
	if err := m.refuseRoot(); err != nil {
		return err
	}
	if err := m.unload(ctx); err != nil {
		return fmt.Errorf("%w\nThe service is still installed. Run \"mobius service uninstall\" again", err)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("the service is stopped, but its file could not be removed; delete it yourself: %w", err)
	}
	return nil
}

// unload stops any loaded copy and waits until launchd has let go of it:
// "bootout" returns early, and "bootstrap" fails while the old copy remains.
func (m *Manager) unload(ctx context.Context) error {
	// A failure usually means "not loaded". The check below decides.
	_, bootoutErr, _ := m.Runner.Run(ctx, "launchctl", "bootout", m.target())
	for range unloadPolls {
		_, loaded, err := m.printService(ctx)
		if err != nil {
			return err
		}
		if !loaded {
			return nil
		}
		m.Sleep(unloadPoll)
	}
	detail := ""
	if s := strings.TrimSpace(bootoutErr); s != "" {
		detail = " (launchctl bootout: " + s + ")"
	}
	return fmt.Errorf("the old copy of the service is still loaded after %v%s", unloadPoll*unloadPolls, detail)
}

func (m *Manager) statusLaunchd(ctx context.Context) (State, error) {
	if err := m.refuseRoot(); err != nil {
		return StateUnknown, err
	}
	info, loaded, err := m.printService(ctx)
	if err != nil {
		return StateUnknown, err
	}
	if loaded {
		// The first "state" is the service's own; nested sections follow it.
		for line := range strings.Lines(info) {
			if state, ok := strings.CutPrefix(strings.TrimSpace(line), "state = "); ok {
				if state == "running" {
					return StateRunning, nil
				}
				break
			}
		}
	}
	return StateStopped, nil
}

// printService asks launchd about the service. The output holds the service's
// environment, so callers must not show it.
func (m *Manager) printService(ctx context.Context) (info string, loaded bool, err error) {
	stdout, stderr, err := m.Runner.Run(ctx, "launchctl", "print", m.target())
	if err == nil {
		return stdout, true, nil
	}
	low := strings.ToLower(stderr)
	// The second message means that the user has no graphical session.
	if strings.Contains(low, "could not find") || strings.Contains(low, "domain does not support") {
		return "", false, nil
	}
	return "", false, commandError("launchctl print", stderr, err)
}
