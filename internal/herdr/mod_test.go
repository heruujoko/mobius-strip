package herdr

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// installMod installs the mod into a new app folder, with this mobius.
func installMod(t *testing.T, exe string) *Manager {
	t.Helper()
	m, _, _ := setup(t)
	if exe != "" {
		m.Exe = exe
	}
	m.HerdrApp = ""
	must(t, m.Install(context.Background()))
	return m
}

// The mod runs in node with stand-ins for the app's modules, which record what
// is drawn. That covers loading, running and recovering, not the real drawing.
func TestModBehavior(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node required")
	}
	m := installMod(t, "/opt/mobius")
	root := t.TempDir()
	must(t, os.CopyFS(filepath.Join(root, "mod"), os.DirFS(m.Dir())))
	write(t, filepath.Join(root, "package.json"), `{"type":"module"}`, 0o644)
	for _, name := range []string{"gpui-kit", "gpui-base", "herdr"} {
		write(t, filepath.Join(root, "node_modules", name, "package.json"), `{"type":"module","exports":"./index.js"}`, 0o644)
		write(t, filepath.Join(root, "node_modules", name, "index.js"), `export * from "../../fake.js";`, 0o644)
	}
	must(t, os.CopyFS(root, os.DirFS("testdata")))
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, node, filepath.Join(root, "behavior.js")).CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

// The real app draws the mod once for every state. Its check does not wait for
// a program, so a subclass sets the state.
func TestModDrawsInTheRealApp(t *testing.T) {
	home, err := os.UserHomeDir()
	must(t, err)
	app := Find(home, exec.LookPath)
	if app == "" {
		t.Skip("herdr-app required")
	}
	states, err := os.ReadFile("testdata/states.js")
	must(t, err)
	names := []string{"loading", "board", "details", "narrow", "narrowDetails", "short", "zoomed",
		"ingesters400", "ingesters1200",
		"projectBoard400", "projectBoard1200", "projectFrozen400", "projectFrozen1200", "projectRepopulating1200",
		"projectCreate400", "projectCreate1200", "projectEdit1200", "projectDetailsFrozen1200",
		"settings", "narrowSettings",
		"settingsDrafts400", "settingsDrafts1200", "settingsSaving400", "settingsSaving1200", "settingsError400", "settingsError1200",
		"offline", "unreachable", "auth", "config", "missing", "output", "empty", "nothingEnabled", "odd",
		"compact300", "compact400", "compact639", "wide1200", "compactDetails", "compactLoading", "compactMissing", "compactOffline", "compactEmpty", "compactNothingEnabled"}
	check := func(t *testing.T, dir string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, app, "check", dir)
		// The app must not see the user's own folder.
		cmd.Env = append(os.Environ(), "HOME="+t.TempDir(), "HERDR_APP_HOME="+t.TempDir())
		out, err := cmd.CombinedOutput()
		if err != nil || strings.Contains(string(out), "WARN") || strings.Contains(string(out), "ERROR") {
			t.Errorf("%v\n%s", err, out)
		}
	}
	t.Run("as installed", func(t *testing.T) { check(t, installMod(t, "").Dir()) })
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			dir := installMod(t, "").Dir()
			must(t, os.Rename(filepath.Join(dir, "main.js"), filepath.Join(dir, "real.js")))
			write(t, filepath.Join(dir, "states.js"), string(states), 0o644)
			write(t, filepath.Join(dir, "main.js"), `import Mobius from "./real.js";
import { states } from "./states.js";
export default class extends Mobius {
  init(props, cx) { super.init(props, cx); Object.assign(this, states.`+name+`()); this.syncInputs(); }
}
`, 0o644)
			check(t, dir)
		})
	}
}
