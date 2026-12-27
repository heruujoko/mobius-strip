package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeCmdResult struct {
	stdout string
	stderr string
	err    error
}

type fakeRunner struct {
	paths   map[string]string
	results map[string]fakeCmdResult
	calls   []string
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{
		paths:   map[string]string{},
		results: map[string]fakeCmdResult{},
	}
}

func (f *fakeRunner) LookPath(file string) (string, error) {
	if p, ok := f.paths[file]; ok && p != "" {
		return p, nil
	}
	return "", errors.New("executable file not found in $PATH")
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) (string, string, error) {
	key := name
	if len(args) > 0 {
		key = name + " " + strings.Join(args, " ")
	}
	f.calls = append(f.calls, key)
	if res, ok := f.results[key]; ok {
		return res.stdout, res.stderr, res.err
	}
	if res, ok := f.results[name]; ok {
		return res.stdout, res.stderr, res.err
	}
	return "", "", fmt.Errorf("unexpected command: %s", key)
}

func TestDetectEnv_BothHarnessesFound(t *testing.T) {
	home := t.TempDir()
	runner := newFakeRunner()
	runner.paths["mobius"] = "/usr/local/bin/mobius"
	runner.paths["claude"] = "/opt/homebrew/bin/claude"
	runner.paths["agy"] = "/opt/homebrew/bin/agy"
	runner.results["claude --version"] = fakeCmdResult{stdout: "2.1.0 (Claude Code)\n"}
	runner.results["agy --version"] = fakeCmdResult{stdout: "1.4.2\n"}

	rep := DetectEnv(context.Background(), home, "/tmp/build/mobius", runner)
	if !rep.MobiusOnPath {
		t.Fatalf("expected MobiusOnPath=true")
	}
	if rep.MobiusCmd != "mobius" {
		t.Fatalf("expected MobiusCmd=mobius, got %q", rep.MobiusCmd)
	}
	if !rep.Claude.Found || rep.Claude.Version != "2.1.0 (Claude Code)" || rep.Claude.Path != "/opt/homebrew/bin/claude" {
		t.Fatalf("unexpected Claude info: %+v", rep.Claude)
	}
	if !rep.Agy.Found || rep.Agy.Version != "1.4.2" || rep.Agy.Path != "/opt/homebrew/bin/agy" {
		t.Fatalf("unexpected Agy info: %+v", rep.Agy)
	}
	if rep.ConfigExists {
		t.Fatalf("expected ConfigExists=false in fresh TempDir")
	}
	if rep.SocketPathFallback {
		if len(filepath.Join(home, ".mobius", "mobius.sock")) <= 100 {
			t.Fatalf("unexpected socket fallback for short home %q", home)
		}
	}
}

func TestDetectEnv_SingleHarnessAndNoMobiusOnPath(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".mobius")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "mobius.toml"), []byte("[daemon]\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	runner := newFakeRunner()
	runner.paths["agy"] = "/usr/local/bin/agy"
	runner.results["agy --version"] = fakeCmdResult{stdout: "1.9.0\n"}

	execPath := "/Users/dev/bin/mobius"
	rep := DetectEnv(context.Background(), home, execPath, runner)
	if rep.MobiusOnPath {
		t.Fatalf("expected MobiusOnPath=false")
	}
	if rep.MobiusCmd != execPath {
		t.Fatalf("expected MobiusCmd=%q, got %q", execPath, rep.MobiusCmd)
	}
	if rep.Claude.Found {
		t.Fatalf("expected Claude.Found=false")
	}
	if !rep.Agy.Found || rep.Agy.Version != "1.9.0" {
		t.Fatalf("expected Agy found v1.9.0, got %+v", rep.Agy)
	}
	if !rep.ConfigExists {
		t.Fatalf("expected ConfigExists=true")
	}
}

func TestDetectEnv_NeitherHarnessFoundAndLongHomeFallback(t *testing.T) {
	base := t.TempDir()
	// Make sure len(filepath.Join(longHome, ".mobius", "mobius.sock")) > 100
	longSeg := strings.Repeat("a", 95)
	longHome := filepath.Join(base, longSeg)
	runner := newFakeRunner()

	rep := DetectEnv(context.Background(), longHome, "", runner)
	if rep.Claude.Found || rep.Agy.Found {
		t.Fatalf("expected neither harness found, got claude=%+v agy=%+v", rep.Claude, rep.Agy)
	}
	if rep.MobiusCmd != "mobius" {
		t.Fatalf("expected fallback MobiusCmd=mobius, got %q", rep.MobiusCmd)
	}
	if !rep.SocketPathFallback {
		t.Fatalf("expected SocketPathFallback=true for long socket path")
	}
	wantPrefix := filepath.Join("/tmp", fmt.Sprintf("mobius-%d.sock", os.Getuid()))
	if rep.SocketPath != wantPrefix {
		t.Fatalf("expected socket fallback %q, got %q", wantPrefix, rep.SocketPath)
	}
}

func TestBundle_MaterializePluginBundle(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "plugins", "harness")
	customCmd := "/opt/my tools/mobius"

	files, err := MaterializePluginBundle(dest, customCmd)
	if err != nil {
		t.Fatalf("MaterializePluginBundle: %v", err)
	}
	if len(files) < 4 {
		t.Fatalf("expected at least 4 materialized files, got %d: %v", len(files), files)
	}

	required := []string{
		filepath.Join(".claude-plugin", "plugin.json"),
		filepath.Join("hooks", "hooks.json"),
		"plugin.json",
		"hooks.json",
	}
	for _, rel := range required {
		full := filepath.Join(dest, rel)
		data, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("missing materialized file %s: %v", rel, err)
		}
		if strings.HasSuffix(rel, "hooks.json") {
			if !json.Valid(data) {
				t.Fatalf("expected %s to remain valid JSON, got:\n%s", rel, string(data))
			}
			want := fmt.Sprintf(`"%s" hook `, customCmd)
			if !strings.Contains(string(data), want) && !strings.Contains(string(data), fmt.Sprintf(`\"%s\" hook `, customCmd)) {
				t.Fatalf("expected %s to contain %q, got:\n%s", rel, want, string(data))
			}
			if strings.Contains(string(data), `"mobius hook `) {
				t.Fatalf("expected %s not to retain raw mobius hook command, got:\n%s", rel, string(data))
			}
		}
	}
}

func TestBundle_MaterializePluginBundle_DefaultCmd(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "plugins", "harness")
	if _, err := MaterializePluginBundle(dest, "mobius"); err != nil {
		t.Fatalf("MaterializePluginBundle: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dest, "hooks", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"mobius hook --harness claude --event pre"`) {
		t.Fatalf("unexpected hooks.json:\n%s", string(data))
	}
}

func TestDetectEnv_HarnessVersionProbeFailure(t *testing.T) {
	home := t.TempDir()
	runner := newFakeRunner()
	runner.paths["claude"] = "/opt/homebrew/bin/claude"
	runner.results["claude --version"] = fakeCmdResult{
		stderr: "dyld: library not loaded",
		err:    errors.New("exit status 134"),
	}

	rep := DetectEnv(context.Background(), home, "", runner)
	if !rep.Claude.Found {
		t.Fatalf("expected Claude.Found=true when LookPath succeeds")
	}
	if rep.Claude.ProbeErr == "" {
		t.Fatalf("expected ProbeErr populated when --version fails, got %+v", rep.Claude)
	}
	if !strings.Contains(rep.Claude.ProbeErr, "dyld: library not loaded") {
		t.Fatalf("expected sanitized stderr snippet in ProbeErr, got %q", rep.Claude.ProbeErr)
	}
}
