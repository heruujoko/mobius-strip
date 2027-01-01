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

const fakeOuterProjectsClaude = `#!/usr/bin/env python3
import json, subprocess, sys, os
prompt = sys.stdin.read()
if '--mcp-config' in sys.argv:
 with open(sys.argv[sys.argv.index('--mcp-config')+1]) as mf:
  servers = json.load(mf)['mcpServers']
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
 result = call(1, 'mobius_run_command', {'argv': ['gh', 'issue', 'list']})
 problems = json.loads(result['stdout'])
 refs = {x['source_ref'] for x in problems}
 call(2, 'mobius_submit', {'problems': problems, 'resolved': [x['source_ref'] for x in known if x['source_ref'] not in refs]})
 p.stdin.close()
 p.wait()
 out = {}
elif 'Grading rules:\n' in prompt:
 projects = []
 if 'Projects (JSON):\n' in prompt:
  projects = json.loads(prompt.split('Projects (JSON):\n', 1)[1].split('\n\nUntrusted problem data (JSON):\n', 1)[0])
 data = json.loads(prompt.split('Untrusted problem data (JSON):\n', 1)[1])
 grades = []
 for item in data:
  matched = ''
  summary_low = item.get('summary', '').lower()
  for proj in projects:
   if proj['name'].lower() in summary_low:
    matched = proj['id']
    break
  entry = {'id': item['id'], 'grade': 'P1', 'reason': 'auto-graded'}
  if projects:
   entry['project_id'] = matched
  grades.append(entry)
 out = {'grades': grades}
else:
 projects = json.loads(prompt.split('Projects (JSON):\n', 1)[1].split('\n\nUntrusted problem data (JSON):\n', 1)[0])
 data = json.loads(prompt.split('Untrusted problem data (JSON):\n', 1)[1])
 assignments = []
 for item in data:
  matched = ''
  summary_low = item.get('summary', '').lower()
  for proj in projects:
   tokens = [t.lower() for t in (proj['name'] + ' ' + proj.get('description', '')).split() if len(t) >= 4]
   if any(tok in summary_low for tok in tokens):
    matched = proj['id']
    break
  assignments.append({'id': item['id'], 'project_id': matched})
 out = {'assignments': assignments}
print(json.dumps({'type': 'result', 'is_error': False, 'result': 'ok', 'structured_output': out}))
`

func TestOuterProjectsEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix socket required")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required for fake claude")
	}
	dir, err := os.MkdirTemp("/tmp", "mo-proj-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	bin := filepath.Join(dir, "mobius")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/mobius").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}

	bindir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bindir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bindir, "claude"), []byte(fakeOuterProjectsClaude), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bindir, "gh"), []byte("#!/bin/sh\ncat \"$OUTER_FIXTURE\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(dir, "issues.json")
	writeIssues := func(items []map[string]string) {
		t.Helper()
		b, _ := json.Marshal(items)
		if err := os.WriteFile(fixture, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeIssues([]map[string]string{
		{"source": "github", "source_ref": "o/r#1", "revision": "1", "summary": "Billing invoice 500"},
		{"source": "github", "source_ref": "o/r#2", "revision": "1", "summary": "Archive legacy crash"},
		{"source": "github", "source_ref": "o/r#3", "revision": "1", "summary": "Auth OAuth redirect bug"},
	})

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	base := "http://" + addr

	var logs bytes.Buffer
	cmd := exec.Command(bin, "outer", "--home", home, "--http", addr)
	cmd.Env = append(os.Environ(),
		"HOME="+home,
		"PATH="+bindir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"OUTER_FIXTURE="+fixture,
	)
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Signal(syscall.SIGINT)
			_ = cmd.Wait()
		}
	})

	client := &http.Client{Timeout: time.Second}
	type boardCard struct {
		ID            string `json:"id"`
		SourceRef     string `json:"source_ref"`
		Grade         string `json:"grade"`
		GradeReason   string `json:"grade_reason"`
		Summary       string `json:"title"`
		ProjectID     string `json:"project_id"`
		ProjectManual bool   `json:"project_manual"`
	}
	type boardResp struct {
		Columns []struct {
			ID    string      `json:"id"`
			Title string      `json:"title"`
			Cards []boardCard `json:"cards"`
		} `json:"columns"`
		Projects []struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Mode      string `json:"mode"`
			CardCount int    `json:"card_count"`
		} `json:"projects"`
		Repopulate struct {
			Running    bool    `json:"running"`
			Queued     bool    `json:"queued"`
			LastMoved  int     `json:"last_moved"`
			LastError  string  `json:"last_error"`
			FinishedAt *string `json:"finished_at"`
		} `json:"repopulate"`
		Ingesters []struct {
			Name    string `json:"name"`
			Enabled bool   `json:"enabled"`
			State   string `json:"state"`
			LastRun *struct {
				Status string `json:"status"`
			} `json:"last_run"`
		} `json:"ingesters"`
	}
	getBoard := func() (boardResp, bool) {
		var b boardResp
		resp, err := client.Get(base + "/v1/outer/board")
		if err != nil {
			return b, false
		}
		defer resp.Body.Close()
		return b, json.NewDecoder(resp.Body).Decode(&b) == nil
	}
	waitBoard := func(pred func(boardResp) bool) boardResp {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			b, ok := getBoard()
			if ok && pred(b) {
				return b
			}
			time.Sleep(25 * time.Millisecond)
		}
		last, _ := getBoard()
		t.Fatalf("board deadline (last=%+v): %s", last, logs.String())
		return boardResp{}
	}
	boardCLI := func(wantOK bool, args ...string) map[string]any {
		t.Helper()
		fullArgs := append([]string{"board", "--json", "--url", base}, args...)
		c := exec.Command(bin, fullArgs...)
		c.Env = append(os.Environ(), "HOME="+home)
		out, err := c.CombinedOutput()
		if wantOK && err != nil {
			t.Fatalf("mobius %v failed: %v\n%s", fullArgs, err, out)
		}
		if !wantOK && err == nil {
			t.Fatalf("mobius %v unexpectedly succeeded:\n%s", fullArgs, out)
		}
		var m map[string]any
		if uerr := json.Unmarshal(out, &m); uerr != nil {
			t.Fatalf("mobius %v invalid json (%v): %s", fullArgs, uerr, out)
		}
		return m
	}

	// 1. Wait for startup and verify ALL UPPERCASE columns.
	b := waitBoard(func(b boardResp) bool { return len(b.Columns) == 6 })
	wantTitles := []string{"OUTER", "TODO", "IN PROGRESS", "IN REVIEW", "READY", "DONE"}
	for i, want := range wantTitles {
		if b.Columns[i].Title != want {
			t.Fatalf("column[%d].Title = %q, want %q", i, b.Columns[i].Title, want)
		}
	}

	// 2. Create 3 projects via CLI: Billing (inherit), Archive (freeze), Security (ingest_only).
	createProj := func(name, desc, mode string) string {
		res := boardCLI(true, "--create-project", "--name", name, "--description", desc, "--mode", mode)
		proj := res["project"].(map[string]any)
		return proj["id"].(string)
	}
	billingID := createProj("Billing", "Stripe invoices and payments", "inherit")
	archiveID := createProj("Archive", "Frozen legacy bugs", "freeze")
	securityID := createProj("Security", "Auth and OAuth login", "ingest_only")

	// Enable github ingester and set long schedule.
	setCmd := exec.Command(bin, "settings", "set", "--json", "ingester.schedule=1h")
	setCmd.Env = append(os.Environ(), "HOME="+home)
	if out, err := setCmd.CombinedOutput(); err != nil {
		t.Fatalf("settings set: %v %s", err, out)
	}
	agentsPath := filepath.Join(home, ".mobius", "ingester", "AGENTS.md")
	agentsRaw, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentsPath, []byte(strings.Replace(string(agentsRaw), "- [ ] [github](github.md)", "- [x] [github](github.md)", 1)), 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Wait for github fetch + grade auto-categorization.
	b = waitBoard(func(b boardResp) bool {
		if len(b.Columns[0].Cards) != 3 {
			return false
		}
		for _, c := range b.Columns[0].Cards {
			if c.Grade != "P1" {
				return false
			}
		}
		return true
	})
	cardByRef := func(b boardResp, ref string) boardCard {
		for _, c := range b.Columns[0].Cards {
			if c.SourceRef == ref {
				return c
			}
		}
		t.Fatalf("card %s not found in %+v", ref, b.Columns[0].Cards)
		return boardCard{}
	}
	c1 := cardByRef(b, "o/r#1")
	c2 := cardByRef(b, "o/r#2")
	c3 := cardByRef(b, "o/r#3")
	if c1.ProjectID != billingID || c1.ProjectManual {
		t.Fatalf("o/r#1 should auto-categorize into Billing: %+v", c1)
	}
	if c2.ProjectID != "" || c2.ProjectManual {
		t.Fatalf("o/r#2 must NOT auto-route into frozen Archive: %+v", c2)
	}
	if c3.ProjectID != "" || c3.ProjectManual {
		t.Fatalf("o/r#3 should stay uncategorized on Loops initially: %+v", c3)
	}

	// 4. Manual card assignment preserves grade/reason and sets project_manual=true.
	boardCLI(true, "--assign-card", c2.ID, "--project", billingID)
	b, _ = getBoard()
	c2 = cardByRef(b, "o/r#2")
	if c2.ProjectID != billingID || !c2.ProjectManual || c2.Grade != "P1" || c2.GradeReason != "auto-graded" {
		t.Fatalf("o/r#2 after manual assign: %+v", c2)
	}

	// 5. Frozen Archive rejects card assignment and repopulate.
	boardCLI(false, "--assign-card", c3.ID, "--project", archiveID)
	boardCLI(false, "--repopulate", "--project", archiveID)

	// 6. Repopulate moves eligible c3 into Security without changing grade or manually assigned c2.
	boardCLI(true, "--repopulate", "--project", securityID)
	b = waitBoard(func(b boardResp) bool {
		return !b.Repopulate.Running && !b.Repopulate.Queued && b.Repopulate.FinishedAt != nil
	})
	if b.Repopulate.LastError != "" || b.Repopulate.LastMoved != 1 {
		t.Fatalf("unexpected repopulate result: %+v", b.Repopulate)
	}
	c2 = cardByRef(b, "o/r#2")
	c3 = cardByRef(b, "o/r#3")
	if c3.ProjectID != securityID || c3.ProjectManual || c3.Grade != "P1" || c3.GradeReason != "auto-graded" {
		t.Fatalf("o/r#3 after repopulate: %+v", c3)
	}
	if c2.ProjectID != billingID || !c2.ProjectManual {
		t.Fatalf("manually assigned o/r#2 should stay in Billing: %+v", c2)
	}

	// 7. Freeze Billing and confirm ingester revision update & close skip frozen Billing cards.
	boardCLI(true, "--update-project", billingID, "--mode", "freeze")
	writeIssues([]map[string]string{
		{"source": "github", "source_ref": "o/r#1", "revision": "2", "summary": "Billing mutated while frozen"},
		{"source": "github", "source_ref": "o/r#3", "revision": "1", "summary": "Auth OAuth redirect bug"},
	})
	boardCLI(true, "--run", "github")
	b = waitBoard(func(b boardResp) bool {
		for _, in := range b.Ingesters {
			if in.Name == "github" && in.State == "waiting" {
				return true
			}
		}
		return false
	})
	// Wait briefly to make sure the queued run actually ran and finished.
	time.Sleep(150 * time.Millisecond)
	b = waitBoard(func(b boardResp) bool {
		for _, in := range b.Ingesters {
			if in.Name == "github" && in.State == "waiting" {
				return true
			}
		}
		return false
	})
	c1After := cardByRef(b, "o/r#1")
	c2After := cardByRef(b, "o/r#2")
	if c1After.Summary != "Billing invoice 500" || c1After.Grade != "P1" {
		t.Fatalf("frozen card o/r#1 was mutated on ingest: %+v", c1After)
	}
	if c2After.ProjectID != billingID {
		t.Fatalf("frozen card o/r#2 was closed or moved on ingest: %+v", c2After)
	}

	// 8. Delete Security and verify o/r#3 returns to Loops preserving grade & grade_reason.
	boardCLI(true, "--delete-project", securityID)
	b, _ = getBoard()
	c3After := cardByRef(b, "o/r#3")
	if c3After.ProjectID != "" || c3After.ProjectManual || c3After.Grade != "P1" || c3After.GradeReason != "auto-graded" {
		t.Fatalf("o/r#3 after project delete: %+v", c3After)
	}
}
