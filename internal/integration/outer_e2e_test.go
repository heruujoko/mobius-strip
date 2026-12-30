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
import json, subprocess, sys, os
prompt=sys.stdin.read()
if '--mcp-config' in sys.argv:
 with open(os.environ['OUTER_CALLS'], 'a') as f: f.write('fetch\n')
 cfg=json.loads(sys.argv[sys.argv.index('--mcp-config')+1])['mcpServers']['mobius']
 p=subprocess.Popen([cfg['command']]+cfg['args'],stdin=subprocess.PIPE,stdout=subprocess.PIPE,text=True)
 def call(i,name,args):
  p.stdin.write(json.dumps({'jsonrpc':'2.0','id':i,'method':'tools/call','params':{'name':name,'arguments':args}})+'\n');p.stdin.flush()
  r=json.loads(p.stdout.readline());
  if 'error' in r or r.get('result',{}).get('isError'): raise Exception(str(r))
  return json.loads(r['result']['content'][0]['text'])
 result=call(1,'mobius_run_command',{'argv':['gh','issue','list']})
 problems=json.loads(result['stdout'])
 known=json.loads(prompt.split('Settings and known problems (JSON):\n',1)[1])['known_problems']
 refs={x['source_ref'] for x in problems}
 call(2,'mobius_submit',{'problems':problems,'resolved':[x['source_ref'] for x in known if x['source_ref'] not in refs]})
 p.stdin.close();p.wait()
 out={}
else:
 data=json.loads(prompt.split('Untrusted problem data (JSON):\n',1)[1])
 out={'grades':[{'id':p['id'],'grade':'P1','reason':'test grade'} for p in data]}
print(json.dumps({'type':'result','is_error':False,'result':'ok','structured_output':out}))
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
	os.MkdirAll(bindir, 0700)
	os.WriteFile(filepath.Join(bindir, "claude"), []byte(fakeOuterClaude), 0700)
	os.WriteFile(filepath.Join(bindir, "gh"), []byte("#!/bin/sh\ncat \"$OUTER_FIXTURE\"\n"), 0700)
	home := filepath.Join(dir, "home")
	path := filepath.Join(home, ".mobius", "ingesters", "github-issues")
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "ingester.toml"), []byte("enabled = true\nschedule = '1h'\n[settings]\nrepos = ['o/r']\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(dir, "issues.json")
	calls := filepath.Join(dir, "calls")
	writeIssues := func(n int) {
		t.Helper()
		all := []map[string]string{{"source": "github", "source_ref": "o/r#1", "revision": "1", "summary": "first"}, {"source": "github", "source_ref": "o/r#2", "revision": "1", "summary": "second"}}
		b, _ := json.Marshal(all[:n])
		if err := os.WriteFile(fixture, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeIssues(2)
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
		cmd.Env = append(os.Environ(), "PATH="+bindir+string(os.PathListSeparator)+os.Getenv("PATH"), "OUTER_FIXTURE="+fixture, "OUTER_CALLS="+calls)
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
	type board struct {
		Columns []struct {
			Cards []struct {
				Grade string `json:"grade"`
			} `json:"cards"`
		} `json:"columns"`
		Ingesters []struct {
			State   string `json:"state"`
			LastRun *struct {
				Found int `json:"found"`
			} `json:"last_run"`
		} `json:"ingesters"`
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
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("board deadline: %s", logs.String())
		return board{}
	}
	cards := func(b board, n int) bool {
		return len(b.Columns) > 0 && len(b.Columns[0].Cards) == n && len(b.Ingesters) > 0 && b.Ingesters[0].State == "waiting" && b.Ingesters[0].LastRun != nil
	}
	run := func() {
		t.Helper()
		resp, err := client.Post(base+"/v1/outer/ingesters/github-issues/run", "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 202 {
			t.Fatalf("run: %d %s", resp.StatusCode, body)
		}
	}
	cmd := start()
	t.Cleanup(func() {
		if cmd != nil && cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	b := wait(func(b board) bool {
		return cards(b, 2) && b.Columns[0].Cards[0].Grade == "P1" && b.Columns[0].Cards[1].Grade == "P1"
	})
	_ = b
	run()
	wait(func(b board) bool { return cards(b, 2) && b.Ingesters[0].LastRun.Found == 0 })
	writeIssues(1)
	run()
	wait(func(b board) bool { return cards(b, 1) })
	stop(cmd)
	before, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	cmd = start()
	wait(func(b board) bool { return cards(b, 1) })
	// Observe longer than the scheduler tick and ensure restart starts no fetch.
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		current, err := os.ReadFile(calls)
		if err != nil || !bytes.Equal(current, before) {
			t.Fatalf("unexpected fetch after restart: %q %v", current, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	b, _ = get()
	if len(b.Columns[0].Cards) != 1 {
		t.Fatal(fmt.Sprintf("lost cards: %+v", b))
	}
	stop(cmd)
	cmd = nil
}
