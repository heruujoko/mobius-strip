package herdr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

// fakeHerdr keeps one linked plugin, like herdr's own list.
type fakeHerdr struct {
	version  string
	root     string
	disabled bool
	warnings []string
	program  string
	fail     map[string]string // command prefix to standard error
	calls    []string
}

func (f *fakeHerdr) Run(ctx context.Context, name string, args ...string) (string, string, error) {
	call := strings.Join(args, " ")
	f.calls = append(f.calls, call)
	if _, ok := ctx.Deadline(); !ok {
		return "", "", errors.New("no timeout")
	}
	for prefix, stderr := range f.fail {
		if strings.HasPrefix(call, prefix) {
			return "", stderr, errors.New("exit status 1")
		}
	}
	switch {
	case call == "--version":
		return "herdr " + f.version + "\n", "", nil
	case strings.HasPrefix(call, "plugin link "):
		f.root, f.disabled, f.warnings = args[2], false, nil
	case call == "plugin uninstall mobius":
		f.root = ""
	case call == "plugin list --json":
		plugins := []any{map[string]any{"plugin_id": "other", "plugin_root": "/other", "enabled": true}}
		if f.root != "" {
			plugins = append(plugins, map[string]any{"plugin_id": "mobius", "plugin_root": f.root, "enabled": !f.disabled, "warnings": f.warnings,
				"actions": []any{map[string]any{"command": []string{f.program, "herdr", "open"}}}})
		}
		out, _ := json.Marshal(map[string]any{"result": map[string]any{"plugins": plugins}})
		return string(out), "", nil
	}
	return "", "", nil
}

func setup(t *testing.T) (*Manager, *fakeHerdr, *bytes.Buffer) {
	t.Helper()
	home := t.TempDir()
	exe := filepath.Join(home, `my "bin"`, "mobius")
	if err := os.Mkdir(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := &fakeHerdr{version: "0.9.5", program: exe, fail: map[string]string{}}
	out := &bytes.Buffer{}
	return &Manager{Home: home, Herdr: "/usr/bin/herdr", Exe: exe, Version: "v1.2.3", Runner: f, Out: out}, f, out
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

func wantState(t *testing.T, m *Manager, want State) {
	t.Helper()
	if got, err := m.Status(context.Background()); err != nil || got != want {
		t.Fatalf("status %v, %v; want %v", got, err, want)
	}
}

func wantError(t *testing.T, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error; want %q", parts)
	}
	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			t.Errorf("error %q lacks %q", err, p)
		}
	}
	if strings.ContainsAny(err.Error(), "\x1b\n") {
		t.Errorf("error %q is not clean", err)
	}
}

func TestInstallStatusUninstall(t *testing.T) {
	m, f, out := setup(t)
	ctx := context.Background()
	wantState(t, m, StateNotInstalled)
	for range 2 {
		if err := m.Install(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"[[keys.command]]", `key = "prefix+m"`, `type = "plugin_action"`, `command = "mobius.open"`, "herdr server reload-config"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q", want)
		}
	}
	wantState(t, m, StateInstalled)
	if info, _ := os.Stat(m.Dir()); info.Mode().Perm() != 0o700 {
		t.Errorf("folder mode %v", info.Mode())
	}
	if files, _ := os.ReadDir(m.Dir()); len(files) != 1 {
		t.Errorf("left files behind: %v", files)
	}
	if exists(filepath.Join(m.Home, ".config")) {
		t.Error("touched herdr's configuration")
	}
	for range 2 {
		if err := m.Uninstall(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if exists(m.Dir()) || f.root != "" || !strings.Contains(out.String(), "nothing to remove") {
		t.Errorf("folder left: %v, linked: %q, output %q", exists(m.Dir()), f.root, out)
	}
	wantState(t, m, StateNotInstalled)
}

func TestManifest(t *testing.T) {
	m, _, _ := setup(t)
	if err := m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(m.Dir(), "herdr-plugin.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var got manifest
	if err := toml.Unmarshal(data, &got); err != nil {
		t.Fatalf("%v in\n%s", err, data)
	}
	if got.ID != "mobius" || got.Version != "1.2.3" || got.MinHerdrVersion != "0.7.4" || !slices.Equal(got.Platforms, []string{"linux", "macos"}) {
		t.Errorf("manifest %+v", got)
	}
	if len(got.Actions) != 2 || got.Actions[0].ID != "open" || !slices.Equal(got.Actions[0].Command, []string{m.Exe, "herdr", "open"}) ||
		got.Actions[1].ID != "open-tab" || !slices.Equal(got.Actions[1].Command, []string{m.Exe, "herdr", "open", "--tab"}) {
		t.Errorf("actions %+v", got.Actions)
	}
	if len(got.Panes) != 1 {
		t.Fatalf("panes %+v", got.Panes)
	}
	if p := got.Panes[0]; p.ID != "board" || p.Placement != "popup" || p.Width != "90%" || p.Height != "90%" || !slices.Equal(p.Command, []string{m.Exe, "board"}) {
		t.Errorf("pane %+v", p)
	}
	for version, want := range map[string]string{"dev": "0.0.0", "": "0.0.0", "v2.0.0-rc.1": "2.0.0-rc.1", "1.0.0": "1.0.0"} {
		if got := pluginVersion(version); got != want {
			t.Errorf("version %q became %q", version, got)
		}
	}
}

func TestInstallFailures(t *testing.T) {
	ctx := context.Background()
	m, f, _ := setup(t)
	m.Herdr = ""
	wantError(t, m.Install(ctx), "herdr was not found", "https://herdr.dev")
	m.Herdr = "/usr/bin/herdr"
	f.version = "0.7.3"
	wantError(t, m.Install(ctx), "0.7.3", "too old", "0.7.4")
	if exists(m.Dir()) {
		t.Error("wrote the plugin for an unusable herdr")
	}
	f.version = "0.10.0"
	f.fail["plugin link"] = "Error: \x1b[31mbad\nthing " + strings.Repeat("x", 5000)
	err := m.Install(ctx)
	wantError(t, err, "Error: bad thing", "again")
	if len(err.Error()) > 1000 {
		t.Errorf("message of %d bytes", len(err.Error()))
	}
	delete(f.fail, "plugin link")
	if err := m.Install(ctx); err != nil {
		t.Errorf("a repeat must work: %v", err)
	}
	m.Exe = "mobius"
	wantError(t, m.Install(ctx), "absolute")
}

func TestStatusProblems(t *testing.T) {
	m, f, _ := setup(t)
	ctx := context.Background()
	if err := m.Install(ctx); err != nil {
		t.Fatal(err)
	}
	problem := func(parts ...string) {
		t.Helper()
		_, err := m.Status(ctx)
		wantError(t, err, parts...)
	}
	f.disabled = true
	problem("disabled")
	f.disabled = false
	f.warnings = []string{"manifest unavailable:\n\x1b[31mgone"}
	problem("manifest unavailable: gone")
	f.warnings = nil
	f.program = "/gone/mobius"
	problem("/gone/mobius", "no longer exists")
	f.fail["plugin list"] = `{"error":{"code":"x","message":"server is \u001b[31mbusy"}}`
	problem("server is busy")
	m.Herdr = ""
	wantState(t, m, StateNotInstalled)
}

func TestUnexpectedList(t *testing.T) {
	m, _, _ := setup(t)
	for _, answer := range []string{"", "text", "{}"} {
		m.Runner = runnerFunc(func() (string, string, error) { return answer, "", nil })
		if _, err := m.Status(context.Background()); err == nil {
			t.Errorf("answer %q is not an error", answer)
		}
	}
}

type runnerFunc func() (string, string, error)

func (f runnerFunc) Run(context.Context, string, ...string) (string, string, error) { return f() }

func TestUninstallKeepsFilesOnFailure(t *testing.T) {
	for _, step := range []string{"plugin list", "plugin uninstall"} {
		m, f, _ := setup(t)
		ctx := context.Background()
		if err := m.Install(ctx); err != nil {
			t.Fatal(err)
		}
		f.fail[step] = "broken"
		wantError(t, m.Uninstall(ctx), "broken")
		if !exists(m.Dir()) {
			t.Errorf("%s failed, but the folder is gone", step)
		}
		delete(f.fail, step)
		if err := m.Uninstall(ctx); err != nil || exists(m.Dir()) {
			t.Errorf("repeat after %s: %v", step, err)
		}
	}
}

func TestUninstallWithoutHerdr(t *testing.T) {
	m, _, out := setup(t)
	if err := m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.Herdr = ""
	if err := m.Uninstall(context.Background()); err != nil || exists(m.Dir()) || !strings.Contains(out.String(), "herdr was not found") {
		t.Errorf("%v, folder left %v, output %q", err, exists(m.Dir()), out)
	}
}

func TestPluginFromAnotherFolderStays(t *testing.T) {
	m, f, out := setup(t)
	f.root = t.TempDir()
	wantState(t, m, StateNotInstalled)
	if err := m.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.root == "" || !strings.Contains(out.String(), "left alone") {
		t.Errorf("removed a foreign plugin; output %q", out)
	}
}

func TestSymbolicLinksAreResolved(t *testing.T) {
	m, f, _ := setup(t)
	real := m.Home
	m.Home = filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, m.Home); err != nil {
		t.Fatal(err)
	}
	if err := m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.root = filepath.Join(real, ".mobius", "herdr-plugin")
	wantState(t, m, StateInstalled)
	// herdr still lists a plugin whose folder was deleted by hand.
	os.RemoveAll(m.Dir())
	if err := m.Uninstall(context.Background()); err != nil || f.root != "" {
		t.Errorf("%v, still linked: %q", err, f.root)
	}
}

func TestOpen(t *testing.T) {
	m, f, _ := setup(t)
	ctx := context.Background()
	if err := errors.Join(m.Open(ctx, false), m.Open(ctx, true)); err != nil {
		t.Fatal(err)
	}
	want := []string{"plugin pane open --plugin mobius --entrypoint board", "plugin pane open --plugin mobius --entrypoint board --placement tab --focus"}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls %q", f.calls)
	}
	f.fail["plugin pane"] = `{"id":"cli:plugin","error":{"code":"server_not_running","message":"no herdr server is running"}}`
	wantError(t, m.Open(ctx, false), "no herdr server is running")
	m.Herdr = ""
	wantError(t, m.Open(ctx, false), "herdr was not found")
}

func TestFind(t *testing.T) {
	look := func(known ...string) func(string) (string, error) {
		return func(name string) (string, error) {
			if slices.Contains(known, name) {
				return "/found/" + filepath.Base(name), nil
			}
			return "", errors.New("missing")
		}
	}
	env := func(string) string { return "/opt/herdr-1" }
	none := func(string) string { return "" }
	if got := Find(env, look("/opt/herdr-1", "herdr")); got != "/found/herdr-1" {
		t.Errorf("HERDR_BIN_PATH: %q", got)
	}
	if got := Find(env, look("herdr")); got != "/found/herdr" {
		t.Errorf("stale HERDR_BIN_PATH: %q", got)
	}
	if got := Find(none, look()); got != "" {
		t.Errorf("missing: %q", got)
	}
}
