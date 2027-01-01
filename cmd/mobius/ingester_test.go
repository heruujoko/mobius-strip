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

func TestNewIngesterNoOverwriteAndUpdatesAgents(t *testing.T) {
	home := t.TempDir()
	if got := runIngester([]string{"new", "example", "--home", home}); got != 0 {
		t.Fatalf("new: %d", got)
	}
	dir := filepath.Join(home, ".mobius", "ingester")
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode: %v %v", info, err)
	}
	for _, n := range []string{"AGENTS.md", "setting.toml", "github.md", "clickup.md", "example.md"} {
		info, err := os.Stat(filepath.Join(dir, n))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", n, info, err)
		}
	}
	agentsData, err := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(agentsData), "- [ ] [example](example.md)") {
		t.Fatalf("AGENTS.md missing checklist entry:\n%s", agentsData)
	}
	if !strings.Contains(string(agentsData), "## Adding a Source") {
		t.Fatalf("AGENTS.md lost docs section:\n%s", agentsData)
	}
	if got := runIngester([]string{"new", "--home", home, "example"}); got == 0 {
		t.Fatal("overwrote existing ingester")
	}
	if got := runIngester([]string{"new", "../bad", "--home", home}); got == 0 {
		t.Fatal("accepted invalid name")
	}

	// list works and prints shared config + sources in AGENTS.md order.
	var listOut bytes.Buffer
	if err := listIngesters(home, &listOut); err != nil {
		t.Fatalf("listIngesters: %v", err)
	}
	for _, want := range []string{"claude", "sonnet", "15m0s", "github", "clickup", "example"} {
		if !strings.Contains(listOut.String(), want) {
			t.Errorf("list output missing %q:\n%s", want, listOut.String())
		}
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

func TestNewIngesterInsertsOutsideMultiLineComments(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".mobius", "ingester")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	agents := `# Ingesters

## Sources

<!--
- [x] [github](github.md)
-->

## Adding a Source
Docs here.
`
	agentsPath := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(agentsPath, []byte(agents), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := runIngester([]string{"new", "github", "--home", home}); got != 0 {
		t.Fatalf("mobius ingester new github returned %d, want 0", got)
	}
	raw, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatal(err)
	}
	// Verify the new entry was inserted outside the HTML comment block by listing ingesters.
	var listOut bytes.Buffer
	if err := listIngesters(home, &listOut); err != nil {
		t.Fatalf("listIngesters after new: %v\nAGENTS.md:\n%s", err, raw)
	}
	if !strings.Contains(listOut.String(), "github") {
		t.Fatalf("new github source not active outside comment:\nAGENTS.md:\n%s\nlist:\n%s", raw, listOut.String())
	}
}

func TestNewIngesterPreservesSymlinkAndFileMode(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".mobius", "ingester")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	targetDir := t.TempDir()
	targetPath := filepath.Join(targetDir, "AGENTS.md")
	agents := "# Ingesters\n\n## Sources\n\n- [ ] [github](github.md)\n"
	if err := os.WriteFile(targetPath, []byte(agents), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(targetPath, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "github.md"), []byte("---\nallowed_commands: [\"gh issue list\"]\n---\nGH\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "AGENTS.md")
	if err := os.Symlink(targetPath, linkPath); err != nil {
		t.Fatal(err)
	}

	if got := runIngester([]string{"new", "linear", "--home", home}); got != 0 {
		t.Fatalf("mobius ingester new linear returned %d, want 0", got)
	}

	// AGENTS.md must remain a symlink pointing to targetPath.
	linfo, err := os.Lstat(linkPath)
	if err != nil {
		t.Fatalf("lstat link: %v", err)
	}
	if linfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("AGENTS.md symlink was overwritten with a regular file")
	}
	// Target file must contain the new entry and keep 0640 mode.
	tinfo, err := os.Stat(targetPath)
	if err != nil {
		t.Fatalf("stat target: %v", err)
	}
	if perm := tinfo.Mode().Perm(); perm != 0o640 {
		t.Fatalf("target mode = %o, want 0640", perm)
	}
	data, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "- [ ] [linear](linear.md)") {
		t.Fatalf("target AGENTS.md missing linear entry:\n%s", data)
	}
}
