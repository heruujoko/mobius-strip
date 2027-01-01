package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

const fakeOuterClaude = `#!/usr/bin/env python3
import json, subprocess, sys, os, time
prompt = sys.stdin.read()
if os.environ.get('MOBIUS_MANAGED') != '0':
 raise Exception('expected MOBIUS_MANAGED=0 in outer run, got ' + str(os.environ.get('MOBIUS_MANAGED')))
if '--mcp-config' in sys.argv:
 with open(sys.argv[sys.argv.index('--mcp-config')+1]) as mf:
  servers = json.load(mf)['mcpServers']
 source = 'clickup' if 'clickup' in servers else 'github'
 with open(os.environ['OUTER_CALLS'], 'a') as f:
  f.write('start:' + source + '\n')
 time.sleep(0.05)
 cfg = servers['mobius']
 p = subprocess.Popen([cfg['command']] + cfg['args'], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
 def call(i, name, args):
  p.stdin.write(json.dumps({'jsonrpc': '2.0', 'id': i, 'method': 'tools/call', 'params': {'name': name, 'arguments': args}}) + '\n')
  p.stdin.flush()
  r = json.loads(p.stdout.readline())
  if 'error' in r or r.get('result', {}).get('isError'):
   raise Exception(str(r))
  return json.loads(r['result']['content'][0]['text'])
 known = json.loads(prompt.split('Known problems (JSON):\n', 1)[1])['known_problems']
 if source == 'github':
  result = call(1, 'mobius_run_command', {'argv': ['gh', 'issue', 'list']})
  problems = json.loads(result['stdout'])
 else:
  with open(os.environ['OUTER_CLICKUP_FIXTURE']) as cf:
   problems = json.load(cf)
 refs = {x['source_ref'] for x in problems}
 call(2, 'mobius_submit', {'problems': problems, 'resolved': [x['source_ref'] for x in known if x['source_ref'] not in refs]})
 p.stdin.close()
 p.wait()
 with open(os.environ['OUTER_CALLS'], 'a') as f:
  f.write('end:' + source + '\n')
 out = {}
else:
 data = json.loads(prompt.split('Untrusted problem data (JSON):\n', 1)[1])
 out = {'grades': [{'id': p['id'], 'grade': 'P1', 'reason': 'test grade'} for p in data]}
print(json.dumps({'type': 'result', 'is_error': False, 'result': 'ok', 'structured_output': out}))
`

func TestOuterBinaryEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix socket required")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required for fake claude")
	}
	dir, err := os.MkdirTemp("/tmp", "mo-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	bin := filepath.Join(dir, "mobius")
	build := exec.Command("go", "build", "-o", bin, "../../cmd/mobius")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}

	bindir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bindir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bindir, "claude"), []byte(fakeOuterClaude), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bindir, "gh"), []byte("#!/bin/sh\ncat \"$OUTER_FIXTURE\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	// Configure clickup MCP server in fake user's ~/.claude.json for pre-flight check.
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"mcpServers":{"clickup":{"command":"true"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	fixture := filepath.Join(dir, "issues.json")
	clickupFixture := filepath.Join(dir, "clickup.json")
	calls := filepath.Join(dir, "calls")
	writeIssues := func(n int) {
		t.Helper()
		all := []map[string]string{
			{"source": "github", "source_ref": "o/r#1", "revision": "1", "summary": "first"},
			{"source": "github", "source_ref": "o/r#2", "revision": "1", "summary": "second"},
		}
		b, _ := json.Marshal(all[:n])
		if err := os.WriteFile(fixture, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeClickUp := func(n int) {
		t.Helper()
		all := []map[string]string{
			{"source": "clickup", "source_ref": "cu:task-1", "revision": "1", "summary": "clickup task"},
		}
		b, _ := json.Marshal(all[:n])
		if err := os.WriteFile(clickupFixture, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeIssues(2)
	writeClickUp(1)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	var logs bytes.Buffer
	start := func() *exec.Cmd {
		t.Helper()
		cmd := exec.Command(bin, "outer", "--home", home, "--http", addr)
		cmd.Env = append(os.Environ(),
			"HOME="+home,
			"PATH="+bindir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"OUTER_FIXTURE="+fixture,
			"OUTER_CLICKUP_FIXTURE="+clickupFixture,
			"OUTER_CALLS="+calls,
		)
		cmd.Stderr = &logs
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return cmd
	}
	stop := func(cmd *exec.Cmd) {
		t.Helper()
		if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatalf("stop: %v %s", err, logs.String())
		}
	}

	client := &http.Client{Timeout: time.Second}
	base := "http://" + addr
	type ingesterState struct {
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
		State   string `json:"state"`
		Error   string `json:"error"`
		LastRun *struct {
			Status string `json:"status"`
			Found  int    `json:"found"`
		} `json:"last_run"`
	}
	type board struct {
		Columns []struct {
			Cards []struct {
				Grade    string `json:"grade"`
				Ingester string `json:"ingester"`
			} `json:"cards"`
		} `json:"columns"`
		Ingesters []ingesterState `json:"ingesters"`
	}
	get := func() (board, bool) {
		var b board
		resp, err := client.Get(base + "/v1/outer/board")
		if err != nil {
			return b, false
		}
		defer resp.Body.Close()
		return b, json.NewDecoder(resp.Body).Decode(&b) == nil
	}
	wait := func(pred func(board) bool) board {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			b, ok := get()
			if ok && pred(b) {
				return b
			}
			time.Sleep(25 * time.Millisecond)
		}
		lastB, _ := get()
		t.Fatalf("board deadline (last=%+v): %s", lastB, logs.String())
		return board{}
	}
	byName := func(b board, name string) (ingesterState, bool) {
		for _, in := range b.Ingesters {
			if in.Name == name {
				return in, true
			}
		}
		return ingesterState{}, false
	}
	runSource := func(name string) {
		t.Helper()
		resp, err := client.Post(base+"/v1/outer/ingesters/"+name+"/run", "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 202 {
			t.Fatalf("run %s: %d %s", name, resp.StatusCode, body)
		}
	}

	// 1. Fresh start seeds ~/.mobius/ingester/ with both github & clickup disabled.
	cmd := start()
	t.Cleanup(func() {
		if cmd != nil && cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	wait(func(b board) bool {
		gh, ok1 := byName(b, "github")
		cu, ok2 := byName(b, "clickup")
		return ok1 && ok2 && !gh.Enabled && gh.State == "disabled" && !cu.Enabled && cu.State == "disabled"
	})

	// 2. Set schedule=1h via `mobius settings set` and enable both github + clickup in AGENTS.md.
	setCmd := exec.Command(bin, "settings", "set", "--json", "ingester.schedule=1h")
	setCmd.Env = append(os.Environ(), "HOME="+home)
	if out, err := setCmd.CombinedOutput(); err != nil {
		t.Fatalf("mobius settings set: %v %s", err, out)
	}
	agentsPath := filepath.Join(home, ".mobius", "ingester", "AGENTS.md")
	agentsRaw, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatal(err)
	}
	updatedAgents := strings.Replace(string(agentsRaw), "- [ ] [github](github.md)", "- [x] [github](github.md)", 1)
	updatedAgents = strings.Replace(updatedAgents, "- [ ] [clickup](clickup.md)", "- [x] [clickup](clickup.md)", 1)
	if err := os.WriteFile(agentsPath, []byte(updatedAgents), 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Wait for both github (2 issues) and clickup (1 task) to fetch + grade in series.
	wait(func(b board) bool {
		gh, ok1 := byName(b, "github")
		cu, ok2 := byName(b, "clickup")
		if !ok1 || !ok2 || gh.State != "waiting" || cu.State != "waiting" || gh.LastRun == nil || cu.LastRun == nil {
			return false
		}
		if len(b.Columns) == 0 || len(b.Columns[0].Cards) != 3 {
			return false
		}
		for _, c := range b.Columns[0].Cards {
			if c.Grade != "P1" {
				return false
			}
		}
		return true
	})

	// Verify strict serial execution order: start:github -> end:github -> start:clickup -> end:clickup.
	callLog, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(callLog))
	wantOrder := []string{"start:github", "end:github", "start:clickup", "end:clickup"}
	if fmt.Sprint(lines) != fmt.Sprint(wantOrder) {
		t.Fatalf("serial execution trace = %v, want %v", lines, wantOrder)
	}

	// 4. Manual re-run of github finds 0 new; then closing 1 github issue leaves 2 cards.
	runSource("github")
	wait(func(b board) bool {
		gh, ok := byName(b, "github")
		return ok && gh.State == "waiting" && gh.LastRun != nil && gh.LastRun.Found == 0
	})
	writeIssues(1)
	runSource("github")
	wait(func(b board) bool {
		gh, ok := byName(b, "github")
		return ok && gh.State == "waiting" && len(b.Columns) > 0 && len(b.Columns[0].Cards) == 2
	})

	// 5. MCP-only clickup resolving its last task and submitting 0 open items succeeds cleanly.
	writeClickUp(0)
	runSource("clickup")
	wait(func(b board) bool {
		cu, ok := byName(b, "clickup")
		return ok && cu.State == "waiting" && cu.LastRun != nil && cu.LastRun.Status == "succeeded" && len(b.Columns) > 0 && len(b.Columns[0].Cards) == 1
	})

	// 6. Restart must preserve the remaining card and not re-fetch before schedule.
	stop(cmd)
	before, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	cmd = start()
	wait(func(b board) bool {
		return len(b.Columns) > 0 && len(b.Columns[0].Cards) == 1
	})
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		current, err := os.ReadFile(calls)
		if err != nil || !bytes.Equal(current, before) {
			t.Fatalf("unexpected fetch after restart: %q %v", current, err)
		}
		time.Sleep(25 * time.Millisecond)
	}
	b, _ := get()
	if len(b.Columns[0].Cards) != 1 {
		t.Fatalf("lost cards: %+v", b)
	}
	stop(cmd)
	cmd = nil
}
