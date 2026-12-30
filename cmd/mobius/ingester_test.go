package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heruujoko/mobius-strip/internal/driver"
	"github.com/heruujoko/mobius-strip/plugins"
)

type testIngesterAgent struct{}

func (testIngesterAgent) Run(ctx context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
	return driver.ClaudeResult{}, nil
}

func TestNewIngesterNoOverwrite(t *testing.T) {
	home := t.TempDir()
	if got := runIngester([]string{"new", "example", "--home", home}); got != 0 {
		t.Fatalf("new: %d", got)
	}
	dir := filepath.Join(home, ".mobius", "ingesters", "example")
	for _, n := range []string{"SKILL.md", "ingester.toml"} {
		info, err := os.Stat(filepath.Join(dir, n))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("%s: %v %v", n, info, err)
		}
	}
	if info, _ := os.Stat(dir); info.Mode().Perm() != 0700 {
		t.Fatalf("directory mode: %v", info.Mode())
	}
	if got := runIngester([]string{"new", "--home", home, "example"}); got == 0 {
		t.Fatal("overwrote existing ingester")
	}
	if got := runIngester([]string{"new", "../bad", "--home", home}); got == 0 {
		t.Fatal("accepted invalid name")
	}
}

func TestIngesterSkillEmbedded(t *testing.T) {
	data, err := plugins.HarnessFS.ReadFile("harness/skills/create-ingester/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"name: create-ingester", "description:", "tokens", "read-only"} {
		if !strings.Contains(string(data), s) {
			t.Errorf("missing %s", s)
		}
	}
}

func TestIngesterFetchUsesTemporaryStore(t *testing.T) {
	home := t.TempDir()
	if got := runIngester([]string{"new", "sample", "--home", home}); got != 0 {
		t.Fatal(got)
	}
	db := filepath.Join(home, ".mobius", "outer.db")
	if err := os.WriteFile(db, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	// The fake agent makes no tool calls, so FetchOnce must fail while still cleaning up.
	err := testIngesterFetch(context.Background(), home, "sample", testIngesterAgent{}, io.Discard)
	if err == nil {
		t.Fatal("expected failed fetch")
	}
	data, err := os.ReadFile(db)
	if err != nil || string(data) != "untouched" {
		t.Fatalf("real database changed: %q %v", data, err)
	}
}

type submittingAgent struct{ socket string }

func (a *submittingAgent) Run(ctx context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
	var cfg struct {
		Servers map[string]struct {
			Args []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(spec.Restricted.MCPConfig), &cfg); err != nil {
		return driver.ClaudeResult{}, err
	}
	args := cfg.Servers["mobius"].Args
	a.socket = args[len(args)-1]
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", a.socket)
	}}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr}
	body := `{"problems":[{"source":"example","source_ref":"ref\u001b[31m","revision":"1","summary":"Hello\u001b[0m","kind":"bug","url":"https://example.com/"}]}`
	req, err := http.NewRequestWithContext(ctx, "POST", "http://unix/internal/outer/runs/"+spec.SessionID+"/submit", strings.NewReader(body))
	if err != nil {
		return driver.ClaudeResult{}, err
	}
	res, err := client.Do(req)
	if err != nil {
		return driver.ClaudeResult{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return driver.ClaudeResult{}, fmt.Errorf("submit returned %s", res.Status)
	}
	return driver.ClaudeResult{CostUSD: 0.125}, nil
}

func TestIngesterFetchSuccessAndCleanup(t *testing.T) {
	home := t.TempDir()
	if runIngester([]string{"new", "sample", "--home", home}) != 0 {
		t.Fatal("new failed")
	}
	a := &submittingAgent{}
	var output bytes.Buffer
	if err := testIngesterFetch(context.Background(), home, "sample", a, &output); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ref[31m", "Hello[0m", "bug", "https://example.com/", "1 problems", "$0.125000", "Nothing was saved."} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("missing %q in %q", want, output.String())
		}
	}
	if strings.Contains(output.String(), "\x1b") {
		t.Fatal("terminal control character printed")
	}
	if _, err := os.Stat(filepath.Dir(a.socket)); !os.IsNotExist(err) {
		t.Fatalf("temporary directory remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".mobius", "outer.db")); !os.IsNotExist(err) {
		t.Fatalf("real database created: %v", err)
	}
}
