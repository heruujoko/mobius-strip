package mcp

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIngesterToolsOnly(t *testing.T) {
	s := NewIngesterServer("/nonexistent", "run")
	resp := s.handleRequest(context.Background(), rpcRequest{ID: json.RawMessage(`1`), Method: "tools/list"})
	tools := resp.Result.(map[string]any)["tools"].([]toolDefinition)
	if len(tools) != 2 || tools[0].Name != "mobius_run_command" || tools[1].Name != "mobius_submit" {
		t.Fatalf("tools %+v", tools)
	}
	res := s.callTool(context.Background(), "mobius_whoami", json.RawMessage(`{}`))
	if !res.IsError {
		t.Fatal("normal tool available to ingester")
	}
}

func TestIngesterSocketRoundTrip(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "mobius-mcp-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "outer.sock")
	listener, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/outer/runs/run-1/submit" || r.Method != "POST" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"new":1}`))
	})}
	go srv.Serve(listener)
	defer srv.Close()
	s := NewIngesterServer(sock, "run-1")
	res := s.callTool(context.Background(), "mobius_submit", json.RawMessage(`{"problems":[]}`))
	if res.IsError || len(res.Content) != 1 || !strings.Contains(res.Content[0].Text, `"new":1`) {
		t.Fatalf("result %+v", res)
	}
}
