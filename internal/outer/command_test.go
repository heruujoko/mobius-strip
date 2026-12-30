package outer

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAllowed(t *testing.T) {
	allowed := []string{"gh issue list", "gh issue view"}
	for _, tc := range []struct {
		argv []string
		ok   bool
	}{
		{[]string{"gh", "issue", "list", "-R", "o/r"}, true}, {[]string{"gh", "issue", "delete"}, false}, {[]string{"gh"}, false}, {[]string{"id"}, false}, {[]string{"ghx", "issue", "list"}, false},
	} {
		if got := Allowed(tc.argv, allowed); got != tc.ok {
			t.Errorf("%v: got %v", tc.argv, got)
		}
	}
}

func TestCommandLiteralTruncationAndEndedRun(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "fake")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\nhead -c 270000 /dev/zero\n"), 0700); err != nil {
		t.Fatal(err)
	}
	runs := NewRunTable()
	if err := runs.Begin(context.Background(), ActiveRun{ID: "run", Ingester: "test", WorkDir: dir, AllowedCommands: []string{exe}}); err != nil {
		t.Fatal(err)
	}
	handler := NewToolHandler(runs, nil, nil)
	raw, _ := json.Marshal(map[string]any{"argv": []string{exe, ";", "$(id)"}})
	req := httptest.NewRequest("POST", "/internal/outer/runs/run/command", bytes.NewReader(raw))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var result struct {
		Stdout    string `json:"stdout"`
		Truncated bool   `json:"truncated"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(result.Stdout, ";\n$(id)\n") || !result.Truncated || len(result.Stdout) != 256*1024 {
		t.Fatalf("wrong output: prefix %q length %d truncated %v", result.Stdout[:min(len(result.Stdout), 20)], len(result.Stdout), result.Truncated)
	}
	runs.End("run")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("POST", "/internal/outer/runs/run/command", bytes.NewReader(raw)))
	if rec.Code == 200 {
		t.Fatal("ended run accepted")
	}
}

func TestCancelStopsCommand(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "wait")
	marker := filepath.Join(dir, "ready")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\ntouch '"+marker+"'\nsleep 30 &\nwait\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runs := NewRunTable()
	if err := runs.Begin(ctx, ActiveRun{ID: "r", Ingester: "test", WorkDir: dir, AllowedCommands: []string{exe}}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		NewToolHandler(runs, nil, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/internal/outer/runs/r/command", strings.NewReader(`{"argv":["`+exe+`"]}`)))
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("command did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("command did not stop")
	}
}

func TestCommandTimeoutAndOrphanPipe(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "linger")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nsleep 30 &\nwait\n"), 0700); err != nil {
		t.Fatal(err)
	}
	runs := NewRunTable()
	if err := runs.Begin(context.Background(), ActiveRun{ID: "r", Ingester: "test", WorkDir: dir, AllowedCommands: []string{exe}}); err != nil {
		t.Fatal(err)
	}
	defer runs.End("r")
	h := NewToolHandler(runs, nil, nil).(*toolHandler)
	h.commandTimeout = 200 * time.Millisecond
	rec := httptest.NewRecorder()
	start := time.Now()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/internal/outer/runs/r/command", strings.NewReader(`{"argv":["`+exe+`"]}`)))
	if time.Since(start) > 3*time.Second {
		t.Fatal("timeout failed to stop process group")
	}
	if rec.Code != 200 {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	var result struct {
		ExitCode int `json:"exit_code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.ExitCode == 0 {
		t.Fatalf("timeout returned %+v, %v", result, err)
	}
	// A grandchild may inherit the pipe after its parent has already exited.
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nsleep 30 &\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	h.commandTimeout = 3 * time.Second
	rec = httptest.NewRecorder()
	start = time.Now()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/internal/outer/runs/r/command", strings.NewReader(`{"argv":["`+exe+`"]}`)))
	if time.Since(start) > 2*time.Second {
		t.Fatal("inherited pipe blocked command")
	}
}

func TestRejectUnallowedAndCanceledRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	runs := NewRunTable()
	if err := runs.Begin(ctx, ActiveRun{ID: "r", Ingester: "source", AllowedCommands: []string{"gh issue list"}}); err != nil {
		t.Fatal(err)
	}
	handler := NewToolHandler(runs, nil, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("POST", "/internal/outer/runs/r/command", strings.NewReader(`{"argv":["gh","issue","delete"]}`)))
	if rec.Code != 403 {
		t.Fatalf("unallowed returned %d", rec.Code)
	}
	cancel()
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("POST", "/internal/outer/runs/r/command", strings.NewReader(`{"argv":["gh","issue","list"]}`)))
	if rec.Code != 404 {
		t.Fatalf("canceled run returned %d", rec.Code)
	}
	runs.End("r")
}
