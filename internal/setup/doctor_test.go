package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeValidDoctorConfig(t *testing.T, home string, perm os.FileMode, extraTOML string) string {
	t.Helper()
	dir := filepath.Join(home, ".mobius")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sockPath, _ := DefaultSocketPath(home)
	dbPath := filepath.Join(dir, "mobius.db")
	toml := strings.Join([]string{
		"[daemon]",
		`socket_path = "` + sockPath + `"`,
		`http_addr = "127.0.0.1:0"`,
		`db_path = "` + dbPath + `"`,
		extraTOML,
		"",
		"[plate]",
		"max_concurrent_tasks = 3",
		"low_mag_steer_pct = 15",
		"",
		"[arsenal.claude_worker]",
		`harness = "claude"`,
		`model = "sonnet"`,
		"max_slots = 2",
		"reserve_floor_pct = 10",
		`tags = ["outer", "backend"]`,
		"",
		"[arsenal.agy_worker]",
		`harness = "agy"`,
		`model = "gemini-2.5-pro"`,
		"max_slots = 2",
		"reserve_floor_pct = 10",
		`tags = ["inner", "frontend"]`,
		"",
	}, "\n")
	cfgPath := filepath.Join(dir, "mobius.toml")
	if err := os.WriteFile(cfgPath, []byte(toml), perm); err != nil {
		t.Fatal(err)
	}
	return cfgPath
}

func findCheck(rep DoctorReport, id string) (CheckResult, bool) {
	for _, c := range rep.Checks {
		if c.ID == id {
			return c, true
		}
	}
	return CheckResult{}, false
}

func TestDoctor_HealthyFullSetupWithSmoke(t *testing.T) {
	home := t.TempDir()
	cfgPath := writeValidDoctorConfig(t, home, 0o600, "")

	runner := newFakeRunner()
	runner.paths["mobius"] = "/usr/local/bin/mobius"
	runner.paths["claude"] = "/opt/homebrew/bin/claude"
	runner.paths["agy"] = "/opt/homebrew/bin/agy"
	runner.results["claude --version"] = fakeCmdResult{stdout: "2.1.0\n"}
	runner.results["agy --version"] = fakeCmdResult{stdout: "1.4.2\n"}
	runner.results["claude mcp list"] = fakeCmdResult{stdout: "mobius: mobius mcp (Connected)\n"}
	runner.results["claude mcp add -s user mobius -- mobius mcp"] = fakeCmdResult{stdout: "ok\n"}

	if _, err := WireClaude(context.Background(), home, "mobius", runner, false, fixedNow); err != nil {
		t.Fatal(err)
	}
	if _, err := WireAgy(home, "mobius", false, fixedNow); err != nil {
		t.Fatal(err)
	}

	rep := RunDoctor(context.Background(), DoctorOptions{
		HomeDir:    home,
		ConfigPath: cfgPath,
		Smoke:      true,
		LiveLLM:    false,
		Runner:     runner,
	})

	if !rep.OK {
		var buf bytes.Buffer
		FormatDoctorReport(rep, &buf)
		t.Fatalf("expected doctor OK=true, got report:\n%s", buf.String())
	}

	for _, id := range []string{
		"binary.path",
		"config.valid",
		"paths.socket_and_db",
		"harness.claude",
		"harness.agy",
		"wiring.claude",
		"wiring.agy",
		"smoke.mcp_handshake",
		"smoke.hook_latency",
		"smoke.signal_to_gate",
	} {
		chk, ok := findCheck(rep, id)
		if !ok {
			t.Fatalf("missing expected check %q", id)
		}
		if chk.Status != StatusOK {
			t.Fatalf("expected check %q status=ok, got %q (%s / %s)", id, chk.Status, chk.Summary, chk.Detail)
		}
	}

	var buf bytes.Buffer
	FormatDoctorReport(rep, &buf)
	if !strings.Contains(buf.String(), "[OK]") {
		t.Fatalf("expected formatted report to contain [OK], got:\n%s", buf.String())
	}
}

func TestDoctor_BrokenTOMLAndMissingWiringAndLongSocket(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".mobius")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	badPath := filepath.Join(dir, "mobius.toml")
	if err := os.WriteFile(badPath, []byte("[daemon\nbroken = true"), 0o600); err != nil {
		t.Fatal(err)
	}

	runner := newFakeRunner()
	rep := RunDoctor(context.Background(), DoctorOptions{
		HomeDir:    home,
		ConfigPath: badPath,
		Smoke:      false,
		Runner:     runner,
	})
	if rep.OK {
		t.Fatalf("expected OK=false for broken TOML")
	}
	if chk, ok := findCheck(rep, "config.valid"); !ok || chk.Status != StatusFail {
		t.Fatalf("expected config.valid fail, got %+v", chk)
	}

	// Valid TOML with overly long socket path + missing wiring
	longSock := "/" + strings.Repeat("s", 105) + ".sock"
	cfgPath := filepath.Join(dir, "long.toml")
	toml := "[daemon]\nsocket_path = \"" + longSock + "\"\ndb_path = \"" + filepath.Join(dir, "m.db") + "\"\n[arsenal.claude_worker]\nharness = \"claude\"\nmax_slots = 1\nreserve_floor_pct = 10\n"
	if err := os.WriteFile(cfgPath, []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	runner.paths["claude"] = "/opt/homebrew/bin/claude"
	runner.results["claude --version"] = fakeCmdResult{stdout: "2.1.0\n"}
	runner.results["claude mcp list"] = fakeCmdResult{stdout: "no servers\n"}

	rep2 := RunDoctor(context.Background(), DoctorOptions{
		HomeDir:    home,
		ConfigPath: cfgPath,
		Smoke:      false,
		Runner:     runner,
	})
	if rep2.OK {
		t.Fatalf("expected OK=false for long socket path")
	}
	if chk, ok := findCheck(rep2, "paths.socket_and_db"); !ok || chk.Status != StatusFail {
		t.Fatalf("expected paths.socket_and_db fail, got %+v", chk)
	}
	if chk, ok := findCheck(rep2, "wiring.claude"); !ok || chk.Status != StatusWarn {
		t.Fatalf("expected wiring.claude warn, got %+v", chk)
	}
}

func TestDoctor_LooseSecretPermissionsWarnAndNoSecretLeakInJSON(t *testing.T) {
	home := t.TempDir()
	secret := "super-secret-api-token-xyz-99999"
	cfgPath := writeValidDoctorConfig(t, home, 0o644, `api_token = "`+secret+`"`)

	runner := newFakeRunner()
	runner.paths["mobius"] = "/usr/local/bin/mobius"
	runner.paths["claude"] = "/opt/homebrew/bin/claude"
	runner.paths["agy"] = "/opt/homebrew/bin/agy"
	runner.results["claude --version"] = fakeCmdResult{stdout: "2.1.0\n"}
	runner.results["agy --version"] = fakeCmdResult{stdout: "1.4.2\n"}
	runner.results["claude mcp list"] = fakeCmdResult{stdout: "mobius\n"}

	rep := RunDoctor(context.Background(), DoctorOptions{
		HomeDir:    home,
		ConfigPath: cfgPath,
		Smoke:      false,
		Runner:     runner,
	})

	chk, ok := findCheck(rep, "config.valid")
	if !ok || chk.Status != StatusWarn {
		t.Fatalf("expected config.valid warn for 0644 perms with api_token, got %+v", chk)
	}
	if !strings.Contains(chk.Fix, "chmod 600") {
		t.Fatalf("expected chmod 600 fix hint, got %q", chk.Fix)
	}

	rawJSON, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawJSON), secret) {
		t.Fatalf("secret leaked in JSON doctor output!")
	}
}

func TestDoctor_LiveLLMPassAndAuthFailure(t *testing.T) {
	home := t.TempDir()
	cfgPath := writeValidDoctorConfig(t, home, 0o600, "")

	runner := newFakeRunner()
	runner.paths["mobius"] = "/usr/local/bin/mobius"
	runner.paths["claude"] = "/opt/homebrew/bin/claude"
	runner.paths["agy"] = "/opt/homebrew/bin/agy"
	runner.results["claude --version"] = fakeCmdResult{stdout: "2.1.0\n"}
	runner.results["agy --version"] = fakeCmdResult{stdout: "1.4.2\n"}
	runner.results["claude mcp list"] = fakeCmdResult{stdout: "mobius\n"}
	runner.results["claude -p Reply with MOBIUS_OK only --output-format stream-json"] = fakeCmdResult{
		stdout: `{"type":"result","result":"MOBIUS_OK"}` + "\n",
	}
	runner.results["agy -p Reply with MOBIUS_OK only"] = fakeCmdResult{
		stderr: "authentication required: please login",
		err:    errors.New("exit status 1"),
	}

	rep := RunDoctor(context.Background(), DoctorOptions{
		HomeDir:    home,
		ConfigPath: cfgPath,
		Smoke:      false,
		LiveLLM:    true,
		Runner:     runner,
	})
	if rep.OK {
		t.Fatalf("expected OK=false when agy live LLM fails auth")
	}

	cChk, ok := findCheck(rep, "live_llm.claude")
	if !ok || cChk.Status != StatusOK {
		t.Fatalf("expected live_llm.claude ok, got %+v", cChk)
	}
	aChk, ok := findCheck(rep, "live_llm.agy")
	if !ok || aChk.Status != StatusFail {
		t.Fatalf("expected live_llm.agy fail, got %+v", aChk)
	}
	if !strings.Contains(strings.ToLower(aChk.Fix), "login") && !strings.Contains(strings.ToLower(aChk.Fix), "auth") {
		t.Fatalf("expected actionable login hint in Fix, got %q", aChk.Fix)
	}
}

func TestDoctor_HarnessVersionProbeFailureFailsCheck(t *testing.T) {
	home := t.TempDir()
	cfgPath := writeValidDoctorConfig(t, home, 0o600, "")

	runner := newFakeRunner()
	runner.paths["mobius"] = "/usr/local/bin/mobius"
	runner.paths["claude"] = "/opt/homebrew/bin/claude"
	runner.paths["agy"] = "/opt/homebrew/bin/agy"
	runner.results["claude --version"] = fakeCmdResult{
		stderr: "permission denied",
		err:    errors.New("exit status 1"),
	}
	runner.results["agy --version"] = fakeCmdResult{stdout: "1.4.2\n"}
	runner.results["claude mcp list"] = fakeCmdResult{stdout: "mobius\n"}

	rep := RunDoctor(context.Background(), DoctorOptions{
		HomeDir:    home,
		ConfigPath: cfgPath,
		Smoke:      false,
		Runner:     runner,
	})
	if rep.OK {
		t.Fatalf("expected DoctorReport.OK=false when claude --version fails")
	}
	chk, ok := findCheck(rep, "harness.claude")
	if !ok || chk.Status != StatusFail {
		t.Fatalf("expected harness.claude StatusFail, got %+v", chk)
	}
	if !strings.Contains(chk.Summary, "--version failed") {
		t.Fatalf("unexpected summary: %q", chk.Summary)
	}
	if !strings.Contains(chk.Detail, "permission denied") {
		t.Fatalf("unexpected detail: %q", chk.Detail)
	}
}
