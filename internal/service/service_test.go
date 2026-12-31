package service

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeRunner records every command and answers through an optional handler.
type fakeRunner struct {
	calls   []string
	handler func(call string) (string, string, error)
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) (string, string, error) {
	call := strings.TrimSpace(name + " " + strings.Join(args, " "))
	f.calls = append(f.calls, call)
	if f.handler != nil {
		return f.handler(call)
	}
	return "", "", nil
}

type harness struct {
	m      *Manager
	runner *fakeRunner
	out    *bytes.Buffer
	errw   *bytes.Buffer
	home   string
	sleeps []time.Duration
}

func newHarness(t *testing.T, goos string) *harness {
	t.Helper()
	home := t.TempDir()
	h := &harness{runner: &fakeRunner{}, out: &bytes.Buffer{}, errw: &bytes.Buffer{}, home: home}
	h.m = &Manager{
		GOOS:          goos,
		Home:          home,
		User:          "alice",
		UID:           501,
		XDGRuntimeDir: "/run/user/501",
		Exe:           "/opt/mobius/bin/mobius",
		Path:          "/usr/local/bin:/usr/bin:/bin",
		Runner:        h.runner,
		Sleep:         func(d time.Duration) { h.sleeps = append(h.sleeps, d) },
		Out:           h.out,
		Err:           h.errw,
	}
	return h
}

func (h *harness) unitPath() string {
	return filepath.Join(h.home, ".config", "systemd", "user", UnitName)
}

func (h *harness) plistPath() string {
	return filepath.Join(h.home, "Library", "LaunchAgents", Label+".plist")
}

func TestRenderUnit(t *testing.T) {
	got, err := RenderUnit("/opt/my app/100%/$HOME/${HOME}/mobius", "/home/a b%x$HOME", "/usr/bin:/opt/a b")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"Type=simple",
		"Restart=on-failure",
		"RestartSec=10",
		"WantedBy=default.target",
		`ExecStart="/opt/my app/100%%/$HOME/${HOME}/mobius" outer`,
		`Environment="PATH=/usr/bin:/opt/a b"`,
		"EnvironmentFile=-/home/a b%%x$HOME/.mobius/service.env",
	}
	for _, w := range want {
		if !strings.Contains(got, w+"\n") {
			t.Errorf("unit missing line %q:\n%s", w, got)
		}
	}
}

func TestRenderUnitRejectsProgramPathsSystemdRefuses(t *testing.T) {
	for _, exe := range []string{`/a"b/mobius`, `/a'b/mobius`, `/a\b/mobius`, "/a*b/mobius", "/a?b/mobius", "/a[b/mobius", "mobius"} {
		if _, err := RenderUnit(exe, "/home/a", "/bin"); err == nil {
			t.Errorf("RenderUnit accepted program path %q", exe)
		}
	}
}

func TestRenderUnitEscapesEnvironmentFilePattern(t *testing.T) {
	got, err := RenderUnit("/bin/mobius", `/home/a"b\c*d?e[f]`, "/bin")
	if err != nil {
		t.Fatal(err)
	}
	if want := `EnvironmentFile=-/home/a"b\\c\*d\?e\[f]/.mobius/service.env` + "\n"; !strings.Contains(got, want) {
		t.Errorf("unit missing %q:\n%s", want, got)
	}
}

func TestRenderOmitsEmptyPath(t *testing.T) {
	unit, err := RenderUnit("/bin/mobius", "/home/a", "")
	if err != nil || strings.Contains(unit, "Environment=") {
		t.Errorf("unit: %v\n%s", err, unit)
	}
	plist, err := RenderPlist("/bin/mobius", "", "/home/a/o.log")
	if err != nil || strings.Contains(plist, "EnvironmentVariables") {
		t.Errorf("plist: %v\n%s", err, plist)
	}
}

// systemdVerify loads a unit with the real parser, which starts nothing, and
// returns the messages and parsed settings.
func systemdVerify(t *testing.T, unit string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, UnitName)
	if err := os.WriteFile(file, []byte(unit), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("systemd-analyze", "--user", "verify", file)
	cmd.Env = append(os.Environ(), "HOME="+dir, "XDG_RUNTIME_DIR="+dir, "SYSTEMD_LOG_LEVEL=debug")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestSystemdReadsRenderedUnit(t *testing.T) {
	if _, err := exec.LookPath("systemd-analyze"); err != nil {
		t.Skip("systemd-analyze is not available")
	}
	program := func(t *testing.T, folder string) string {
		exe := filepath.Join(t.TempDir(), folder, "mobius")
		if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return exe
	}
	for name, folder := range map[string]string{
		"dollar": "a$HOME", "braces": "a${HOME}", "space": "a b", "percent": "100%h", "all": "a $HOME ${HOME} 100%h",
	} {
		t.Run(name, func(t *testing.T) {
			exe := program(t, folder)
			home := filepath.Dir(exe)
			unit, err := RenderUnit(exe, home, home+":/usr/bin")
			if err != nil {
				t.Fatal(err)
			}
			out, err := systemdVerify(t, unit)
			if err != nil {
				t.Fatalf("systemd refuses the unit: %v\n%s\n%s", err, unit, out)
			}
			for _, want := range []string{"Environment: PATH=" + home + ":/usr/bin\n", "EnvironmentFile: -" + home + "/.mobius/service.env\n"} {
				if !strings.Contains(out, want) {
					t.Errorf("systemd did not read %q:\n%s", want, out)
				}
			}
			// Without the program the check must fail, or it proves nothing.
			if err := os.Remove(exe); err != nil {
				t.Fatal(err)
			}
			if _, err := systemdVerify(t, unit); err == nil {
				t.Error("systemd-analyze accepted a missing program")
			}
		})
	}
	// In PATH and the home folder these characters are fine. In the program
	// path systemd refuses them even when escaped, so RenderUnit does too.
	for name, folder := range map[string]string{"quote": `a"b`, "backslash": `a\b`} {
		t.Run(name, func(t *testing.T) {
			exe := program(t, folder)
			unit, err := RenderUnit(program(t, "ok"), "/home/a", filepath.Dir(exe))
			if err != nil {
				t.Fatal(err)
			}
			out, err := systemdVerify(t, unit)
			if want := "Environment: PATH=" + filepath.Dir(exe) + "\n"; err != nil || !strings.Contains(out, want) {
				t.Errorf("systemd did not read %q: %v\n%s", want, err, out)
			}
			if _, err := systemdVerify(t, "[Service]\nExecStart="+systemdQuote(exe)+" outer\n"); err == nil {
				t.Error("systemd accepts this program path now; RenderUnit need not refuse it")
			}
		})
	}
}

func TestRenderUnitEscapesPathValue(t *testing.T) {
	got, err := RenderUnit("/bin/mobius", "/home/a", `/odd"dir%:/x\y`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `Environment="PATH=/odd\"dir%%:/x\\y"`+"\n") {
		t.Errorf("PATH not escaped:\n%s", got)
	}
}

func TestRenderRejectsControlCharacters(t *testing.T) {
	cases := []struct{ exe, home, path string }{
		{"/bin/mo\nbius", "/home/a", "/bin"},
		{"/bin/mobius", "/home/a\r", "/bin"},
		{"/bin/mobius", "/home/a", "/bin\n/x"},
	}
	for _, c := range cases {
		if _, err := RenderUnit(c.exe, c.home, c.path); err == nil {
			t.Errorf("RenderUnit(%q,%q,%q) accepted a control character", c.exe, c.home, c.path)
		}
		if _, err := RenderPlist(c.exe, c.path, filepath.Join(c.home, "o.log")); err == nil {
			t.Errorf("RenderPlist(%q,%q,%q) accepted a control character", c.exe, c.path, c.home)
		}
	}
}

func TestFilterPath(t *testing.T) {
	got := FilterPath("/usr/bin::relative/bin:/usr/bin:./x:/opt/a b:/opt/a b/")
	if got != "/usr/bin:/opt/a b" {
		t.Errorf("FilterPath = %q", got)
	}
	if FilterPath("") != "" || FilterPath("rel:also/rel") != "" {
		t.Error("FilterPath should be empty when nothing is absolute")
	}
}

func TestRenderPlist(t *testing.T) {
	got, err := RenderPlist("/opt/a&b/mobius", "/usr/bin:/opt/<x>", "/home/u/.mobius/logs/outer.log")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"<key>Label</key>",
		"<string>" + Label + "</string>",
		"<string>/opt/a&amp;b/mobius</string>",
		"<string>outer</string>",
		"<key>RunAtLoad</key>",
		"<true/>",
		"<key>SuccessfulExit</key>",
		"<false/>",
		"<key>PATH</key>",
		"<string>/usr/bin:/opt/&lt;x&gt;</string>",
		"<key>StandardOutPath</key>",
		"<key>StandardErrorPath</key>",
		"<string>/home/u/.mobius/logs/outer.log</string>",
	}
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("plist missing %q:\n%s", w, got)
		}
	}
	if strings.Count(got, "/home/u/.mobius/logs/outer.log") != 2 {
		t.Errorf("both outputs must go to the log file:\n%s", got)
	}
}

func TestLinuxInstall(t *testing.T) {
	h := newHarness(t, "linux")
	if err := h.m.Install(context.Background()); err != nil {
		t.Fatalf("Install: %v", err)
	}
	wantCalls := []string{
		"systemctl --user daemon-reload",
		"systemctl --user enable " + UnitName,
		"systemctl --user restart " + UnitName,
		"loginctl enable-linger alice",
	}
	if strings.Join(h.runner.calls, "|") != strings.Join(wantCalls, "|") {
		t.Errorf("calls = %v, want %v", h.runner.calls, wantCalls)
	}
	fi, err := os.Stat(h.unitPath())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("unit mode = %v, want 0644", fi.Mode().Perm())
	}
	entries, _ := os.ReadDir(filepath.Dir(h.unitPath()))
	if len(entries) != 1 {
		t.Errorf("temp files left behind: %v", entries)
	}
	// Repeating is safe and rewrites the file.
	if err := h.m.Install(context.Background()); err != nil {
		t.Fatalf("second Install: %v", err)
	}
}

func TestLinuxInstallHonoursXDGConfigHome(t *testing.T) {
	h := newHarness(t, "linux")
	xdg := filepath.Join(h.home, "custom cfg")
	h.m.XDGConfigHome = xdg
	if err := h.m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(xdg, "systemd", "user", UnitName)); err != nil {
		t.Errorf("unit not under XDG_CONFIG_HOME: %v", err)
	}
}

func TestLinuxInstallLingerFailure(t *testing.T) {
	const showUser = "loginctl show-user alice --property=Linger --value"
	failed := errors.New("exit status 1")
	cases := []struct {
		name    string
		stdout  string
		showErr error
		warn    bool
	}{
		{"already on", "yes\n", nil, false},
		{"off", "no\n", nil, true},
		{"unknown", "", failed, true},
		{"failed with output", "yes\n", failed, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, "linux")
			h.runner.handler = func(call string) (string, string, error) {
				switch call {
				case "loginctl enable-linger alice":
					return "", "Could not enable linger: Access denied", failed
				case showUser:
					return c.stdout, "", c.showErr
				}
				return "", "", nil
			}
			if err := h.m.Install(context.Background()); err != nil {
				t.Fatalf("a lingering failure must not fail install: %v", err)
			}
			wantCalls := []string{
				"systemctl --user daemon-reload",
				"systemctl --user enable " + UnitName,
				"systemctl --user restart " + UnitName,
				"loginctl enable-linger alice",
				showUser,
			}
			if strings.Join(h.runner.calls, "|") != strings.Join(wantCalls, "|") {
				t.Errorf("calls = %v, want %v", h.runner.calls, wantCalls)
			}
			if !c.warn {
				if h.errw.Len() != 0 {
					t.Errorf("no warning expected, got %q", h.errw.String())
				}
				return
			}
			for _, want := range []string{"Access denied", "stops when you log out", "sudo loginctl enable-linger alice"} {
				if !strings.Contains(h.errw.String(), want) {
					t.Errorf("warning must contain %q, got %q", want, h.errw.String())
				}
			}
		})
	}
}

func TestLinuxInstallWithoutUserSession(t *testing.T) {
	h := newHarness(t, "linux")
	h.m.XDGRuntimeDir = ""
	err := h.m.Install(context.Background())
	if err == nil {
		t.Fatal("expected an error without a user systemd session")
	}
	if !strings.Contains(err.Error(), "mobius outer") {
		t.Errorf("error should give the manual command: %v", err)
	}
	if len(h.runner.calls) != 0 {
		t.Errorf("no command should run, got %v", h.runner.calls)
	}
	if _, statErr := os.Stat(h.unitPath()); !os.IsNotExist(statErr) {
		t.Error("no unit file should be written without a session")
	}
}

func TestLinuxInstallWithoutServiceManager(t *testing.T) {
	notFound := &exec.Error{Name: "systemctl", Err: exec.ErrNotFound}
	cases := []struct {
		stderr string
		err    error
		want   string
	}{
		{"Failed to connect to bus: No medium found", errors.New("exit status 1"), "no systemd user session"},
		{"Failed to connect to user scope bus via local transport: Operation not permitted", errors.New("exit status 1"), "no systemd user session"},
		{"System has not been booted with systemd as init system (PID 1). Can't operate.", errors.New("exit status 1"), "no systemd user session"},
		{"", notFound, "systemctl was not found"},
	}
	for _, c := range cases {
		h := newHarness(t, "linux")
		h.runner.handler = func(string) (string, string, error) { return "", c.stderr, c.err }
		err := h.m.Install(context.Background())
		if err == nil {
			t.Fatalf("%q: expected an error", c.stderr)
		}
		for _, s := range []string{c.want, "mobius outer", "not installed"} {
			if !strings.Contains(err.Error(), s) {
				t.Errorf("error should mention %q: %v", s, err)
			}
		}
		if _, statErr := os.Stat(h.unitPath()); !os.IsNotExist(statErr) {
			t.Error("a failed first install must not leave a unit file")
		}
	}
}

func TestLinuxReinstallStepFailureNamesState(t *testing.T) {
	cases := []struct{ fail, state string }{
		{"daemon-reload", "rewritten but not loaded"},
		{"enable", "not enabled"},
		{"restart", "enabled but not started"},
	}
	for _, c := range cases {
		h := newHarness(t, "linux")
		if err := h.m.Install(context.Background()); err != nil {
			t.Fatal(err)
		}
		h.runner.handler = func(call string) (string, string, error) {
			if strings.HasPrefix(call, "systemctl --user "+c.fail) {
				return "", "boom", errors.New("exit status 1")
			}
			return "", "", nil
		}
		err := h.m.Install(context.Background())
		if err == nil {
			t.Fatalf("%s: expected error", c.fail)
		}
		if !strings.Contains(err.Error(), c.state) || !strings.Contains(err.Error(), h.unitPath()) {
			t.Errorf("%s: error should say %q and the file path: %v", c.fail, c.state, err)
		}
		if _, err := os.Stat(h.unitPath()); err != nil {
			t.Errorf("%s: an existing unit must stay: %v", c.fail, err)
		}
	}
}

func TestSecretsNeverReachFilesOrOutput(t *testing.T) {
	secrets := map[string]string{
		"CLAUDE_CODE_OAUTH_TOKEN": "sk-ant-oat-SECRET1",
		"MOBIUS_API_TOKEN":        "mobius-SECRET2",
		"GH_TOKEN":                "ghp_SECRET3",
	}
	for k, v := range secrets {
		t.Setenv(k, v)
	}
	for _, goos := range []string{"linux", "darwin"} {
		h := newHarness(t, goos)
		if goos == "darwin" {
			loaded := 0
			h.runner.handler = darwinLoaded(&loaded)
		}
		envFile := filepath.Join(h.home, ".mobius", "service.env")
		if err := os.MkdirAll(filepath.Dir(envFile), 0o700); err != nil {
			t.Fatal(err)
		}
		body := "CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat-SECRET1\nGH_TOKEN=ghp_SECRET3\n"
		if err := os.WriteFile(envFile, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := h.m.Install(context.Background()); err != nil {
			t.Fatalf("%s: %v", goos, err)
		}
		path := h.unitPath()
		if goos == "darwin" {
			path = h.plistPath()
		}
		file, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		all := string(file) + h.out.String() + h.errw.String() + strings.Join(h.runner.calls, "\n")
		for _, v := range secrets {
			if strings.Contains(all, v) {
				t.Errorf("%s: secret %q leaked", goos, v)
			}
		}
	}
}

func TestLinuxWarnsWhenServiceEnvIsReadableByOthers(t *testing.T) {
	h := newHarness(t, "linux")
	envFile := filepath.Join(h.home, ".mobius", "service.env")
	if err := os.MkdirAll(filepath.Dir(envFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envFile, []byte("X=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(envFile, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.errw.String(), "chmod 600") {
		t.Errorf("expected a chmod 600 warning, got %q", h.errw.String())
	}

	h2 := newHarness(t, "linux")
	envFile2 := filepath.Join(h2.home, ".mobius", "service.env")
	_ = os.MkdirAll(filepath.Dir(envFile2), 0o700)
	_ = os.WriteFile(envFile2, []byte("X=1\n"), 0o600)
	if err := h2.m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h2.errw.String(), "chmod") {
		t.Errorf("no warning expected for a 0600 file: %q", h2.errw.String())
	}
}

func TestLinuxUninstall(t *testing.T) {
	h := newHarness(t, "linux")
	if err := h.m.Uninstall(context.Background()); err != nil {
		t.Fatalf("uninstalling a missing service must succeed: %v", err)
	}
	if len(h.runner.calls) != 0 {
		t.Errorf("nothing to run for a missing service, got %v", h.runner.calls)
	}

	if err := h.m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.runner.calls = nil
	if err := h.m.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"systemctl --user disable --now " + UnitName,
		"systemctl --user daemon-reload",
	}
	if strings.Join(h.runner.calls, "|") != strings.Join(want, "|") {
		t.Errorf("calls = %v, want %v", h.runner.calls, want)
	}
	if _, err := os.Stat(h.unitPath()); !os.IsNotExist(err) {
		t.Error("unit file should be removed")
	}
	if err := h.m.Uninstall(context.Background()); err != nil {
		t.Fatalf("repeat uninstall: %v", err)
	}
}

func TestLinuxUninstallFailureKeepsService(t *testing.T) {
	h := newHarness(t, "linux")
	if err := h.m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.runner.handler = func(string) (string, string, error) {
		return "", "Failed to connect to bus: No medium found", errors.New("exit status 1")
	}
	err := h.m.Uninstall(context.Background())
	if err == nil || !strings.Contains(err.Error(), "still installed") {
		t.Errorf("error should say that the service is still installed: %v", err)
	}
	if _, err := os.Stat(h.unitPath()); err != nil {
		t.Errorf("the unit must stay so uninstall can be repeated: %v", err)
	}
}

func TestLinuxStatus(t *testing.T) {
	h := newHarness(t, "linux")
	st, err := h.m.Status(context.Background())
	if err != nil || st != StateNotInstalled {
		t.Fatalf("missing unit: %v, %v", st, err)
	}
	if err := h.m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		stdout string
		err    error
		want   State
		isErr  bool
	}{
		{"active\n", nil, StateRunning, false},
		{"inactive\n", errors.New("exit status 3"), StateStopped, false},
		{"failed\n", errors.New("exit status 3"), StateStopped, false},
		{"", errors.New("boom"), 0, true},
	}
	for _, c := range cases {
		h.runner.handler = func(call string) (string, string, error) {
			if call != "systemctl --user is-active "+UnitName {
				t.Errorf("unexpected call %q", call)
			}
			return c.stdout, "", c.err
		}
		st, err := h.m.Status(context.Background())
		if c.isErr != (err != nil) || (!c.isErr && st != c.want) {
			t.Errorf("stdout %q: got %v, %v", c.stdout, st, err)
		}
	}
}

func darwinLoaded(loaded *int) func(string) (string, string, error) {
	return func(call string) (string, string, error) {
		if strings.HasPrefix(call, "launchctl print") {
			if *loaded > 0 {
				*loaded--
				return "state = running\n", "", nil
			}
			return "", "Could not find service", errors.New("exit status 113")
		}
		return "", "", nil
	}
}

func TestDarwinInstall(t *testing.T) {
	h := newHarness(t, "darwin")
	loaded := 2
	h.runner.handler = darwinLoaded(&loaded)
	if err := h.m.Install(context.Background()); err != nil {
		t.Fatalf("Install: %v", err)
	}
	target := "gui/501/" + Label
	want := []string{
		"launchctl bootout " + target,
		"launchctl print " + target,
		"launchctl print " + target,
		"launchctl print " + target,
		"launchctl bootstrap gui/501 " + h.plistPath(),
	}
	if strings.Join(h.runner.calls, "|") != strings.Join(want, "|") {
		t.Errorf("calls = %v\nwant   %v", h.runner.calls, want)
	}
	if len(h.sleeps) != 2 {
		t.Errorf("expected 2 injected sleeps while bootout settles, got %d", len(h.sleeps))
	}
	checkMode := func(p string, m os.FileMode) {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != m {
			t.Errorf("%s mode = %v, want %v", p, fi.Mode().Perm(), m)
		}
	}
	checkMode(h.plistPath(), 0o644)
	checkMode(filepath.Join(h.home, ".mobius", "logs"), 0o700)
	checkMode(filepath.Join(h.home, ".mobius", "logs", "outer.log"), 0o600)
}

func TestDarwinInstallBootoutTimeout(t *testing.T) {
	h := newHarness(t, "darwin")
	forever := 1 << 30
	h.runner.handler = darwinLoaded(&forever)
	err := h.m.Install(context.Background())
	if err == nil {
		t.Fatal("expected a timeout error")
	}
	if !strings.Contains(err.Error(), "still loaded") || !strings.Contains(err.Error(), h.plistPath()) {
		t.Errorf("error should explain state: %v", err)
	}
	for _, c := range h.runner.calls {
		if strings.HasPrefix(c, "launchctl bootstrap") {
			t.Error("bootstrap must not run while the old copy is still loaded")
		}
	}
	var total time.Duration
	for _, d := range h.sleeps {
		total += d
	}
	if total == 0 || total > 30*time.Second {
		t.Errorf("wait must be bounded, total sleep %v", total)
	}
}

func TestDarwinInstallBootstrapFailure(t *testing.T) {
	h := newHarness(t, "darwin")
	h.runner.handler = func(call string) (string, string, error) {
		switch {
		case strings.HasPrefix(call, "launchctl print"):
			return "", "Could not find service", errors.New("exit status 113")
		case strings.HasPrefix(call, "launchctl bootstrap"):
			return "", "Bootstrap failed: 125: Domain does not support specified action", errors.New("exit status 125")
		}
		return "", "", nil
	}
	err := h.m.Install(context.Background())
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, s := range []string{"graphical", "next login", "mobius outer"} {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error should mention %q: %v", s, err)
		}
	}
}

func TestDarwinUninstallAndStatus(t *testing.T) {
	h := newHarness(t, "darwin")
	if err := h.m.Uninstall(context.Background()); err != nil {
		t.Fatalf("uninstall of missing service: %v", err)
	}
	st, err := h.m.Status(context.Background())
	if err != nil || st != StateNotInstalled {
		t.Fatalf("status = %v, %v", st, err)
	}

	loaded := 0
	h.runner.handler = darwinLoaded(&loaded)
	if err := h.m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Installed but not loaded.
	st, err = h.m.Status(context.Background())
	if err != nil || st != StateStopped {
		t.Errorf("status not loaded = %v, %v", st, err)
	}
	// Loaded and running.
	h.runner.handler = func(string) (string, string, error) { return "state = running\n\tpid = 42\n", "", nil }
	if st, err = h.m.Status(context.Background()); err != nil || st != StateRunning {
		t.Errorf("status running = %v, %v", st, err)
	}
	// Loaded but waiting.
	h.runner.handler = func(string) (string, string, error) { return "state = waiting\n", "", nil }
	if st, err = h.m.Status(context.Background()); err != nil || st != StateStopped {
		t.Errorf("status waiting = %v, %v", st, err)
	}

	loaded = 0
	h.runner.handler = darwinLoaded(&loaded)
	h.runner.calls = nil
	if err := h.m.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.runner.calls) == 0 || h.runner.calls[0] != "launchctl bootout gui/501/"+Label {
		t.Errorf("uninstall calls = %v", h.runner.calls)
	}
	if _, err := os.Stat(h.plistPath()); !os.IsNotExist(err) {
		t.Error("plist should be removed")
	}
	if err := h.m.Uninstall(context.Background()); err != nil {
		t.Fatalf("repeat uninstall: %v", err)
	}
}

func TestDarwinStatusErrors(t *testing.T) {
	h := newHarness(t, "darwin")
	loaded := 0
	h.runner.handler = darwinLoaded(&loaded)
	if err := h.m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.runner.handler = func(string) (string, string, error) {
		return "GH_TOKEN => ghp_SECRET", "boom", errors.New("exit status 1")
	}
	_, err := h.m.Status(context.Background())
	if err == nil || strings.Contains(err.Error(), "ghp_SECRET") {
		t.Errorf("want an error without launchctl's standard output, got %v", err)
	}
}

func TestDarwinRefusesRoot(t *testing.T) {
	h := newHarness(t, "darwin")
	h.m.UID = 0
	if err := h.m.Install(context.Background()); err == nil || !strings.Contains(err.Error(), "without sudo") {
		t.Errorf("Install as root: %v", err)
	}
	if _, err := os.Stat(h.plistPath()); !os.IsNotExist(err) || len(h.runner.calls) != 0 {
		t.Errorf("nothing may be written or run as root: %v, %v", err, h.runner.calls)
	}
}

func TestUnsupportedOS(t *testing.T) {
	h := newHarness(t, "windows")
	if err := h.m.Install(context.Background()); err == nil {
		t.Error("expected an error on an unsupported OS")
	}
}

func TestWriteFileAtomicReplaces(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "f")
	for _, body := range []string{"one", "two"} {
		if err := writeFileAtomic(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := os.ReadFile(p)
	if string(got) != "two" {
		t.Errorf("content = %q", got)
	}
	entries, _ := os.ReadDir(filepath.Dir(p))
	if len(entries) != 1 {
		t.Errorf("leftover temp files: %v", entries)
	}
}

func TestResolveExecutable(t *testing.T) {
	dir := t.TempDir()
	write := func(parts ...string) string {
		path := filepath.Join(append([]string{dir}, parts...)...)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	versioned := write("Cellar", "1.2.3", "mobius")
	other := write("other", "mobius")
	link := filepath.Join(dir, "mobius")
	if err := os.Symlink(versioned, link); err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(wd, link)
	if err != nil {
		t.Fatal(err)
	}
	goRunTemp := write("go-build123", "b001", "exe", "mobius")
	goRunCache := write("cache", "76", strings.Repeat("0a", 32)+"-d", "mobius")

	cases := []struct {
		name, argv0, onPath, real string
		want                      string // empty means refused
	}{
		{"absolute link is kept", link, "", versioned, link},
		{"relative becomes absolute", relative, "", versioned, link},
		{"bare name uses PATH", "mobius", link, versioned, link},
		{"bare name not on PATH", "mobius", "", versioned, versioned},
		{"PATH has another mobius", "mobius", other, versioned, versioned},
		{"started path is gone", filepath.Join(dir, "gone"), "", versioned, versioned},
		{"go run temporary folder", goRunTemp, "", goRunTemp, ""},
		{"go run build cache", goRunCache, "", goRunCache, ""},
	}
	for _, c := range cases {
		got, err := ResolveExecutable(ResolveInput{
			Argv0:      c.argv0,
			Executable: func() (string, error) { return c.real, nil },
			LookPath: func(string) (string, error) {
				if c.onPath == "" {
					return "", exec.ErrNotFound
				}
				return c.onPath, nil
			},
		})
		if c.want == "" {
			if err == nil || !strings.Contains(err.Error(), "go run") {
				t.Errorf("%s: want a refusal that names go run, got %q, %v", c.name, got, err)
			}
		} else if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}
