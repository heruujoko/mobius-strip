package herdr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeApp struct {
	calls  []string
	stderr string
	err    error
}

func (f *fakeApp) Run(ctx context.Context, name string, args ...string) (string, string, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if _, ok := ctx.Deadline(); !ok {
		return "", "", errors.New("no timeout")
	}
	return "", f.stderr, f.err
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, []byte(text), mode))
}

// setup returns a manager for an app folder that exists, with a mobius in a
// folder whose name needs escaping.
func setup(t *testing.T) (*Manager, *fakeApp, *bytes.Buffer) {
	t.Helper()
	root := t.TempDir()
	exe := filepath.Join(root, "my \"bin\" \\ ${x}`</script>\u2028\n'", "mobius")
	write(t, exe, "#!/bin/sh\n", 0o755)
	write(t, filepath.Join(root, "app", "keys.json"), "{}", 0o600)
	f, out := &fakeApp{}, &bytes.Buffer{}
	return &Manager{AppDir: filepath.Join(root, "app"), HerdrApp: "/usr/bin/herdr-app", Exe: exe, Version: "v1.2.3", Runner: f, Out: out}, f, out
}

// snapshot describes everything below root, with the time and inode of each
// file, so that a file written again with the same content shows.
func snapshot(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	must(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		b.WriteString(strings.TrimPrefix(path, root) + " " + info.Mode().String())
		if !d.IsDir() {
			b.WriteString(" " + info.ModTime().String())
		}
		b.WriteString("\n")
		return nil
	}))
	return b.String()
}

func wantState(t *testing.T, m *Manager, want State) {
	t.Helper()
	if got, err := m.Status(); err != nil || got != want {
		t.Fatalf("status %v, %v; want %v", got, err, want)
	}
}

func wantBroken(t *testing.T, m *Manager, text string) {
	t.Helper()
	if got, err := m.Status(); got != StateUnknown || err == nil || !strings.Contains(err.Error(), text) || !strings.Contains(err.Error(), "mobius herdr install") {
		t.Fatalf("status %v, %v; want an error with %q", got, err, text)
	}
}

func TestInstallAndUninstall(t *testing.T) {
	m, app, out := setup(t)
	ctx := context.Background()
	before := snapshot(t, m.AppDir)
	wantState(t, m, StateNotInstalled)
	must(t, m.Install(ctx))
	wantState(t, m, StateInstalled)
	if want := "/usr/bin/herdr-app check " + m.Dir(); len(app.calls) != 1 || app.calls[0] != want {
		t.Errorf("ran %q, want %q", app.calls, want)
	}
	for _, text := range []string{"ctrl-shift-p", `"mobius"`, `"ctrl-shift-m": {"command": "pane.split", "args": {"direction": "right", "mod": "mobius", "props": {"beside": true}}}`, "beside the terminal", "in a tab", "keys.json"} {
		if !strings.Contains(out.String(), text) {
			t.Errorf("no %q in %q", text, out)
		}
	}

	first := snapshot(t, m.AppDir)
	time.Sleep(10 * time.Millisecond)
	must(t, m.Install(ctx))
	if got := snapshot(t, m.AppDir); got != first {
		t.Errorf("a repeated install wrote something:\n%s\nbefore:\n%s", got, first)
	}

	// The app adds its own files.
	write(t, filepath.Join(m.Dir(), "gpui-kit.d.ts"), "x", 0o600)
	must(t, m.Uninstall())
	wantState(t, m, StateNotInstalled)
	must(t, os.Remove(filepath.Join(m.AppDir, "mods"))) // empty
	if got := snapshot(t, m.AppDir); got != before {
		t.Errorf("uninstall left:\n%s\nbefore:\n%s", got, before)
	}
	out.Reset()
	must(t, m.Uninstall())
	if !strings.Contains(out.String(), "nothing to remove") {
		t.Errorf("got %q", out)
	}
}

func TestInstallRepairsAndRemovesOldFiles(t *testing.T) {
	m, _, _ := setup(t)
	ctx := context.Background()
	must(t, m.Install(ctx))
	at := func(name string) string { return filepath.Join(m.Dir(), name) }

	write(t, at("main.js"), "old", 0o644)
	wantBroken(t, m, "main.js")
	must(t, m.Install(ctx))
	wantState(t, m, StateInstalled)
	must(t, os.Remove(at("model.js")))
	wantBroken(t, m, "model.js")
	must(t, os.Remove(at(configName)))
	must(t, m.Install(ctx))
	write(t, at(configName), "export const MOBIUS = nonsense;\n", 0o644)
	wantBroken(t, m, configName)
	must(t, m.Install(ctx))

	// A link in our folder is replaced, never written through.
	target := filepath.Join(m.AppDir, "target")
	write(t, target, "theirs", 0o600)
	must(t, os.Remove(at("mod.json")))
	must(t, os.Symlink(target, at("mod.json")))
	must(t, m.Install(ctx))
	wantState(t, m, StateInstalled)

	// An older version had a file that this one lacks. Other names in the
	// marker, and files that are not in it, are not ours to remove.
	write(t, at(markerName), "v0.9.0\nmain.js\ngone.js\n../../target\n..\n", 0o644)
	write(t, at("gone.js"), "x", 0o644)
	write(t, at("notes.txt"), "x", 0o644)
	must(t, m.Install(ctx))
	if _, err := os.Stat(at("gone.js")); err == nil {
		t.Error("gone.js is still there")
	}
	for _, path := range []string{target, at("notes.txt")} {
		if _, err := os.Stat(path); err != nil {
			t.Error(err)
		}
	}
	if data, _ := os.ReadFile(target); string(data) != "theirs" {
		t.Errorf("wrote through a link: %q", data)
	}
	if data, _ := os.ReadFile(at(markerName)); !strings.HasPrefix(string(data), "v1.2.3\n") || strings.Contains(string(data), "gone.js") {
		t.Errorf("marker %q", data)
	}

	must(t, os.Chmod(m.Exe, 0o644))
	wantBroken(t, m, "cannot run")
	must(t, os.Remove(m.Exe))
	wantBroken(t, m, "no longer exists")
}

func TestForeignFolderIsLeftAlone(t *testing.T) {
	for name, create := range map[string]func(t *testing.T, m *Manager){
		"folder":       func(t *testing.T, m *Manager) { write(t, filepath.Join(m.Dir(), "main.js"), "theirs", 0o644) },
		"empty folder": func(t *testing.T, m *Manager) { must(t, os.MkdirAll(m.Dir(), 0o755)) },
		"file":         func(t *testing.T, m *Manager) { write(t, m.Dir(), "theirs", 0o644) },
		"link to a marked folder": func(t *testing.T, m *Manager) {
			real := filepath.Join(m.AppDir, "real")
			write(t, filepath.Join(real, markerName), "v1\n", 0o644)
			must(t, os.MkdirAll(filepath.Dir(m.Dir()), 0o755))
			must(t, os.Symlink(real, m.Dir()))
		},
		"marker is a link": func(t *testing.T, m *Manager) {
			must(t, os.MkdirAll(m.Dir(), 0o755))
			must(t, os.Symlink(filepath.Join(m.AppDir, "keys.json"), filepath.Join(m.Dir(), markerName)))
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, app, out := setup(t)
			create(t, m)
			before := snapshot(t, m.AppDir)
			if err := m.Install(context.Background()); err == nil || !strings.Contains(err.Error(), m.Dir()) {
				t.Errorf("install: %v", err)
			}
			wantState(t, m, StateNotInstalled)
			if !m.Foreign() {
				t.Error("not reported as foreign")
			}
			must(t, m.Uninstall())
			if !strings.Contains(out.String(), "left alone") {
				t.Errorf("uninstall said %q", out)
			}
			if got := snapshot(t, m.AppDir); got != before || len(app.calls) != 0 {
				t.Errorf("changed:\n%s\nbefore:\n%s\ncalls %q", got, before, app.calls)
			}
		})
	}
}

func TestInstallNeedsTheApp(t *testing.T) {
	m, app, _ := setup(t)
	ctx := context.Background()
	exe := m.Exe
	for _, bad := range []string{"mobius", "/x/\xff/mobius"} {
		m.Exe = bad
		if err := m.Install(ctx); err == nil || !strings.Contains(err.Error(), "path") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	m.Exe = exe

	m.HerdrApp = "" // the folder is enough, but nothing can check the mod
	must(t, m.Install(ctx))
	if len(app.calls) != 0 {
		t.Errorf("ran %q", app.calls)
	}
	m.AppDir = filepath.Join(m.AppDir, "missing")
	if err := m.Install(ctx); err == nil || !strings.Contains(err.Error(), "https://herdr.dev/app") {
		t.Errorf("got %v", err)
	}
	if _, err := os.Stat(m.AppDir); err == nil {
		t.Error("made a folder for a missing app")
	}
	m.HerdrApp = "/usr/bin/herdr-app" // installed but never started
	must(t, m.Install(ctx))
	wantState(t, m, StateInstalled)
}

func TestFailedCheckKeepsTheFiles(t *testing.T) {
	m, app, _ := setup(t)
	app.err, app.stderr = errors.New("exit status 1"), "\x1b[31munknown\nmethod "+strings.Repeat("x", 2000)
	err := m.Install(context.Background())
	if err == nil || !strings.Contains(err.Error(), "check failed: unknown method xxx") || strings.Contains(err.Error(), "\x1b") || len(err.Error()) > 900 {
		t.Errorf("got %v", err)
	}
	wantState(t, m, StateInstalled)
}

func TestAppDirAndFind(t *testing.T) {
	env := ""
	getenv := func(name string) string {
		if name != "HERDR_APP_HOME" {
			t.Errorf("read %s", name)
		}
		return env
	}
	for value, want := range map[string]string{"": "/home/u/.config/herdr-app", "/x/": "/x"} {
		if env = value; true {
			if got, err := AppDir(getenv, "/home/u"); err != nil || got != want {
				t.Errorf("%q: got %q, %v", value, got, err)
			}
		}
	}
	env = "relative"
	if _, err := AppDir(getenv, "/home/u"); err == nil || !strings.Contains(err.Error(), "HERDR_APP_HOME") {
		t.Errorf("got %v", err)
	}
	have := map[string]bool{"/home/u/.local/bin/herdr-app": true}
	look := func(name string) (string, error) {
		if have[name] {
			return "/found/" + name, nil
		}
		return "", exec.ErrNotFound
	}
	if got := Find("/home/u", look); got != "/found//home/u/.local/bin/herdr-app" {
		t.Errorf("got %q", got)
	}
	have["herdr-app"] = true
	if got := Find("/home/u", look); got != "/found/herdr-app" {
		t.Errorf("got %q", got)
	}
	have = nil
	if got := Find("/home/u", look); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestMainIsWrittenLast(t *testing.T) {
	files := embedded()
	if last := files[len(files)-1].name; last != "main.js" || len(files) < 3 {
		t.Errorf("last of %d files is %s", len(files), last)
	}
	var mod struct {
		Place   string
		Palette []struct {
			Title, Command string
			Args           map[string]any
		}
	}
	for _, f := range files {
		if f.name == "mod.json" {
			must(t, json.Unmarshal(f.data, &mod))
		}
	}
	want := `{none [` +
		`{mobius board beside the terminal pane.split map[direction:right mod:mobius props:map[beside:true]]} ` +
		`{mobius board in a tab tab.new map[mod:mobius name:mobius]}]}`
	if got := fmt.Sprint(mod); got != want {
		t.Errorf("mod.json: %s, want %s", got, want)
	}
}
