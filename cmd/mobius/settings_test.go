package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runSettingsTest(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := runSettingsWith(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestSettingsCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	for _, args := range [][]string{{"-h"}, {"--help"}, {"help"}, {"set", "--help"}} {
		code, out, _ := runSettingsTest(args...)
		if code != 0 || !strings.Contains(out, "mobius settings set") {
			t.Errorf("%v: exit %d, out=%q", args, code, out)
		}
	}

	for _, args := range [][]string{{}, {"get"}, {"set"}, {"set", "--json"}, {"set", "noequals"}, {"set", "--unknown", "a=b"}} {
		code, _, errOut := runSettingsTest(args...)
		if code != 2 || !strings.Contains(errOut, "Usage:") {
			t.Errorf("%v: exit %d, err=%q", args, code, errOut)
		}
	}

	code, out, errOut := runSettingsTest("set", "--json", "outer.auto_signal_inner=true", "outer.grading_model=opus")
	if code != 0 || errOut != "" {
		t.Fatalf("set ok: exit=%d out=%q err=%q", code, out, errOut)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil || got["ok"] != true {
		t.Fatalf("json ok: err=%v out=%q", err, out)
	}

	cfgPath := filepath.Join(home, ".mobius", "mobius.toml")
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "auto_signal_inner = true") || !strings.Contains(string(data), `grading_model = "opus"`) {
		t.Fatalf("unexpected mobius.toml:\n%s", data)
	}

	// Plain text success and --json error kinds.
	code, out, errOut = runSettingsTest("set", "outer.grading_model=haiku")
	if code != 0 || errOut != "" || !strings.Contains(out, "Saved") {
		t.Fatalf("plain ok: exit=%d out=%q err=%q", code, out, errOut)
	}

	// Shared ingester.* settings auto-seed ~/.mobius/ingester/setting.toml.
	code, out, errOut = runSettingsTest("set", "--json", "ingester.harness=codex", "ingester.model=gpt-5.4", "ingester.schedule=5m")
	if code != 0 || errOut != "" {
		t.Fatalf("ingester set ok: exit=%d out=%q err=%q", code, out, errOut)
	}
	settingData, err := os.ReadFile(filepath.Join(home, ".mobius", "ingester", "setting.toml"))
	if err != nil {
		t.Fatalf("read setting.toml: %v", err)
	}
	for _, want := range []string{`harness = "codex"`, `model = "gpt-5.4"`, `schedule = "5m"`} {
		if !strings.Contains(string(settingData), want) {
			t.Fatalf("setting.toml missing %q:\n%s", want, settingData)
		}
	}

	// Removed per-source and limit keys are rejected as invalid unknown keys.
	for _, kv := range []string{"outer.run_timeout=2m", "outer.max_runs_per_hour=7", "ingester.github.enabled=true", "ingester.harness=nope"} {
		code, out, errOut = runSettingsTest("set", "--json", kv)
		if code != 1 || errOut != "" {
			t.Fatalf("%s: exit=%d out=%q err=%q", kv, code, out, errOut)
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("bad json: %v %q", err, out)
		}
		errObj, _ := got["error"].(map[string]any)
		if errObj["kind"] != "invalid" {
			t.Fatalf("%s: want invalid kind, got %v", kv, got)
		}
	}

	code, out, errOut = runSettingsTest("set", "--json", "daemon.api_token=never-show-this")
	if code != 1 || errOut != "" || strings.Contains(out, "never-show-this") {
		t.Fatalf("secret key: exit=%d out=%q err=%q", code, out, errOut)
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("bad json: %v %q", err, out)
	}
	errObj, _ := got["error"].(map[string]any)
	if errObj["kind"] != "invalid" {
		t.Fatalf("want invalid kind, got %v", got)
	}

	// Inline table produces "other" error.
	if err := os.WriteFile(cfgPath, []byte("outer = { grading_model = \"sonnet\" }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ = runSettingsTest("set", "--json", "outer.grading_model=opus")
	if code != 1 {
		t.Fatalf("inline table exit = %d, out=%q", code, out)
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("bad json: %v %q", err, out)
	}
	errObj, _ = got["error"].(map[string]any)
	if errObj["kind"] != "other" {
		t.Fatalf("want other kind, got %v", got)
	}
}
