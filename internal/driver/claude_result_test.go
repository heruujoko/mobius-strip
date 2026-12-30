package driver_test

import (
	"context"
	"encoding/json"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/driver"
)

func TestRestrictedClaudeArgumentsAndStdin(t *testing.T) {
	var args []string
	d := driver.NewClaudeDriver(driver.DriverOptions{CmdFactory: func(ctx context.Context, _ string, a ...string) *exec.Cmd {
		args = append([]string(nil), a...)
		return exec.CommandContext(ctx, "sh", "-c", "cat")
	}})
	spec := driver.SpawnSpec{Model: "sonnet", Prompt: "must not appear in args", Stdin: "input prompt", Restricted: &driver.RestrictedClaude{SystemPrompt: "system", MCPConfig: `{"mcpServers":{}}`, AllowedTools: []string{"mcp__x__a", "mcp__x__b"}, JSONSchema: `{"type":"object"}`}}
	h, err := d.Spawn(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	res := h.Wait(context.Background())
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	want := []string{"-p", "--output-format", "stream-json", "--verbose", "--model", "sonnet", "--tools", "", "--strict-mcp-config", "--setting-sources", "", "--no-session-persistence", "--disable-slash-commands", "--permission-mode", "dontAsk", "--system-prompt", "system", "--mcp-config", `{"mcpServers":{}}`, "--allowedTools", "mcp__x__a,mcp__x__b", "--json-schema", `{"type":"object"}`}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("args = %#v, want %#v", args, want)
	}
	if res.Output != spec.Stdin {
		t.Errorf("stdin = %q", res.Output)
	}
}

func TestParseClaudeResult(t *testing.T) {
	output := "{\"type\":\"system\"}\n{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"total_cost_usd\":0.0004,\"structured_output\":{\"grades\":[]},\"result\":\"done\"}\n"
	got, err := driver.ParseClaudeResult(output)
	if err != nil {
		t.Fatal(err)
	}
	if got.IsError || got.Subtype != "success" || got.Text != "done" || got.CostUSD != 0.0004 || !json.Valid(got.StructuredOutput) || string(got.StructuredOutput) != `{"grades":[]}` {
		t.Fatalf("unexpected result: %+v", got)
	}
	if _, err := driver.ParseClaudeResult(`{"type":"assistant"}`); err == nil {
		t.Fatal("missing result accepted")
	}
}

func TestClaudeRateLimitEvents(t *testing.T) {
	cases := []struct {
		line    string
		limited bool
		reset   int64
	}{
		{`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed"}}`, false, 0},
		{`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1798661400}}`, true, 1798661400},
		{`{"type":"user","message":{"content":"429 too many requests"}}`, false, 0},
		{`{"type":"result","is_error":false,"result":"429 too many requests"}`, false, 0},
		{`{"type":"result","is_error":true,"result":"429 too many requests"}`, true, 0},
	}
	for _, tc := range cases {
		t.Run(tc.line, func(t *testing.T) {
			d := driver.NewClaudeDriver(driver.DriverOptions{CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
				return exec.CommandContext(ctx, "printf", "%s\n", tc.line)
			}})
			h, err := d.Spawn(context.Background(), driver.SpawnSpec{})
			if err != nil {
				t.Fatal(err)
			}
			res := h.Wait(context.Background())
			if res.Err != nil || res.RateLimited != tc.limited {
				t.Fatalf("result: %+v", res)
			}
			if tc.reset != 0 && (res.ResetAt == nil || !res.ResetAt.Equal(time.Unix(tc.reset, 0))) {
				t.Fatalf("reset: %v", res.ResetAt)
			}
		})
	}
}

func TestClaudeResultSurvivesOversizedLinesAndOutputCap(t *testing.T) {
	// Both a non-result line and the final result exceed the old scanner limit.
	script := `printf '{"type":"assistant","data":"'; head -c 2200000 /dev/zero | tr '\000' x; printf '"}\n'; printf '{"type":"result","result":"'; head -c 1100000 /dev/zero | tr '\000' y; printf '","is_error":false}\n'`
	d := driver.NewClaudeDriver(driver.DriverOptions{CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", script)
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	h, err := d.Spawn(ctx, driver.SpawnSpec{})
	if err != nil {
		t.Fatal(err)
	}
	res := h.Wait(ctx)
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if len(res.Output) > 2*1024*1024 {
		t.Fatalf("captured output too large: %d", len(res.Output))
	}
	parsed, err := driver.ParseClaudeResult(res.ResultLine)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Text) != 1100000 || !strings.HasPrefix(parsed.Text, "yyy") {
		t.Fatalf("result text length %d", len(parsed.Text))
	}
}

func TestClaudeDrainsOverlongStreamsAndKeepsResult(t *testing.T) {
	script := `head -c 2200000 /dev/zero | tr '\000' x; printf '\n'; head -c 20000000 /dev/zero | tr '\000' x; printf '\n'; head -c 20000000 /dev/zero | tr '\000' x >&2; printf '\n' >&2; printf '{"type":"result","result":"ok"}\n'`
	d := driver.NewClaudeDriver(driver.DriverOptions{CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", script)
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h, err := d.Spawn(ctx, driver.SpawnSpec{})
	if err != nil {
		t.Fatal(err)
	}
	res := h.Wait(ctx)
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	parsed, err := driver.ParseClaudeResult(res.ResultLine)
	if err != nil || parsed.Text != "ok" {
		t.Fatalf("result: %+v, %v", parsed, err)
	}
}

func TestClaudeOversizedResultIsDiscarded(t *testing.T) {
	script := `printf '{"type":"result","result":"'; head -c 9000000 /dev/zero | tr '\000' x; printf '"}\n'`
	d := driver.NewClaudeDriver(driver.DriverOptions{CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", script)
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h, err := d.Spawn(ctx, driver.SpawnSpec{})
	if err != nil {
		t.Fatal(err)
	}
	res := h.Wait(ctx)
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if _, err := driver.ParseClaudeResult(res.ResultLine); err == nil {
		t.Fatal("oversized result was retained")
	}
}
