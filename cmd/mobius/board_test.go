package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/heruujoko/mobius-strip/internal/board"
)

// boardHome points HOME at a new folder with this mobius.toml.
func boardHome(t *testing.T, config string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MOBIUS_API_TOKEN", "")
	if err := os.Mkdir(filepath.Join(home, ".mobius"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".mobius", "mobius.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
}

func runBoardTest(terminal bool, show func(*board.Client) error, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := runBoardWith(args, &out, &errb, terminal, show)
	return code, out.String(), errb.String()
}

func TestBoardArguments(t *testing.T) {
	boardHome(t, "")
	show := func(*board.Client) error { t.Error("started the board"); return nil }
	for _, args := range [][]string{{"extra"}, {"--nope"}, {"--url"}, {"--url", ""}, {"--url", "http://example.com"}, {"--url", "https://127.0.0.1:7745"}} {
		if code, _, errOut := runBoardTest(true, show, args...); code != 2 || !strings.Contains(errOut, "Usage:") {
			t.Errorf("%v: exit %d, %q", args, code, errOut)
		}
	}
	for _, arg := range []string{"-h", "--help"} {
		if code, out, _ := runBoardTest(false, show, arg); code != 0 || !strings.Contains(out, "mobius board") {
			t.Errorf("%s: exit %d, %q", arg, code, out)
		}
	}
	if code, _, errOut := runBoardTest(false, show); code != 1 || strings.Count(errOut, "\n") != 1 || !strings.Contains(errOut, "terminal") {
		t.Errorf("no terminal: exit %d, %q", code, errOut)
	}
}

func TestBoardAddressAndToken(t *testing.T) {
	var auth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		w.Write([]byte("{}"))
	}))
	defer server.Close()
	_, port, _ := strings.Cut(strings.TrimPrefix(server.URL, "http://"), ":")
	show := func(c *board.Client) error { _, err := c.Board(context.Background()); return err }

	boardHome(t, "[outer]\nhttp_addr = \"0.0.0.0:"+port+"\"\n[daemon]\napi_token = \"from-file\"\n")
	if code, _, errOut := runBoardTest(true, show); code != 0 || auth != "Bearer from-file" {
		t.Errorf("exit %d, %q, authorization %q", code, errOut, auth)
	}
	t.Setenv("MOBIUS_API_TOKEN", "from-env")
	if code, _, errOut := runBoardTest(true, show); code != 0 || auth != "Bearer from-env" {
		t.Errorf("exit %d, %q, authorization %q", code, errOut, auth)
	}

	boardHome(t, "[outer]\nhttp_addr = \"192.168.1.5:7745\"\n")
	code, _, errOut := runBoardTest(true, func(*board.Client) error { t.Error("connected"); return nil })
	if code != 1 || !strings.Contains(errOut, "--url") {
		t.Errorf("remote address: exit %d, %q", code, errOut)
	}
	if code, _, errOut := runBoardTest(true, show, "--url", server.URL); code != 0 {
		t.Errorf("--url: exit %d, %q", code, errOut)
	}
}

func TestIsTerminal(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	file, err := os.Create(filepath.Join(t.TempDir(), "file"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	zero, err := os.Open("/dev/zero") // a character device, like a terminal
	if err != nil {
		t.Fatal(err)
	}
	defer zero.Close()
	if isTerminal(null) || isTerminal(file) || isTerminal(zero) {
		t.Error("a file or device is not a terminal")
	}
	if runtime.GOOS != "linux" {
		return
	}
	pty, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skip(err)
	}
	defer pty.Close()
	if !isTerminal(pty) {
		t.Error("a pseudo-terminal is a terminal")
	}
}

func TestBoardJSON(t *testing.T) {
	var posts []string
	fail := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer s3cret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost:
			posts = append(posts, r.URL.Path)
			if fail {
				w.WriteHeader(http.StatusConflict)
				w.Write([]byte(`{"error":"ingester is busy"}`))
			}
		case strings.HasSuffix(r.URL.Path, "/board"):
			w.Write([]byte(`{"columns":[{"id":"outer","cards":[{"id":"c1","title":"T"}]}],"ingesters":[{"name":"github-issues","enabled":true},{"name":"off"}]}`))
		default:
			w.Write([]byte(`{"config_dir":"/x","general":{"api_token_set":true}}`))
		}
	}))
	defer server.Close()
	config := func(token string) string {
		return "[outer]\nhttp_addr = \"" + strings.TrimPrefix(server.URL, "http://") + "\"\n[daemon]\napi_token = \"" + token + "\"\n"
	}
	show := func(*board.Client) error { t.Error("started the board"); return nil }
	run := func(want int, args ...string) (map[string]any, string) {
		t.Helper()
		code, out, errOut := runBoardTest(false, show, args...)
		if code != want {
			t.Errorf("%v: exit %d, want %d; %q %q", args, code, want, out, errOut)
		}
		if strings.Contains(out+errOut, "s3cret") {
			t.Errorf("%v: the token was printed: %q %q", args, out, errOut)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(out), &got); slices.Contains(args, "--json") && want != 2 && err != nil {
			t.Errorf("%v: %v in %q", args, err, out)
		}
		return got, out + errOut
	}
	wantError := func(got map[string]any, kind, text string) {
		t.Helper()
		e, _ := got["error"].(map[string]any)
		if message, _ := e["message"].(string); e["kind"] != kind || !strings.Contains(message, text) {
			t.Errorf("got %v, want kind %q with %q", got, kind, text)
		}
	}

	boardHome(t, config("s3cret"))
	got, _ := run(0, "--json")
	b, _ := got["board"].(map[string]any)
	s, _ := got["settings"].(map[string]any)
	if len(got) != 2 || b["columns"] == nil || s["config_dir"] != "/x" {
		t.Errorf("got %v", got)
	}

	run(0, "--json", "--run", "github-issues")
	if _, text := run(0, "--run", "github-issues"); !strings.Contains(text, "Run requested for github-issues.") {
		t.Errorf("got %q", text)
	}
	if len(posts) != 2 || posts[0] != "/v1/outer/ingesters/github-issues/run" {
		t.Errorf("sent %q", posts)
	}
	got, _ = run(1, "--json", "--run", "off")
	wantError(got, "other", "disabled")
	got, _ = run(1, "--json", "--run", "--json")
	wantError(got, "other", "no ingester")
	if _, text := run(1, "--run", "nope"); !strings.Contains(text, "mobius board: no ingester") {
		t.Errorf("got %q", text)
	}
	if len(posts) != 2 {
		t.Errorf("sent %q", posts)
	}
	fail = true
	got, _ = run(1, "--json", "--run", "github-issues")
	wantError(got, "other", "ingester is busy")
	run(2, "--json", "--run", "")
	run(2, "--json", "extra")

	boardHome(t, config("wrong"))
	got, _ = run(1, "--json")
	wantError(got, "auth", "token")
	boardHome(t, "not toml")
	got, _ = run(1, "--json")
	wantError(got, "config", "config")
	boardHome(t, "[outer]\nhttp_addr = \"192.168.1.5:7745\"\n")
	got, _ = run(1, "--json")
	wantError(got, "config", "loopback")
	boardHome(t, "[outer]\nhttp_addr = \"127.0.0.1:1\"\n")
	got, _ = run(1, "--json")
	wantError(got, "unreachable", "mobius outer")
}

func TestBoardProjectCLIActions(t *testing.T) {
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body bytes.Buffer
		_, _ = body.ReadFrom(r.Body)
		requests = append(requests, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(body.String()))
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/outer/projects":
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"id":"proj_1","name":"Billing","description":"Stripe","mode":"ingest_only"}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/outer/projects/proj_1":
			w.Write([]byte(`{"id":"proj_1","name":"Billing","description":"Stripe","mode":"freeze"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/outer/projects/proj_1":
			w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/outer/cards/sig_1/project":
			w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/repopulate"):
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	boardHome(t, "[outer]\nhttp_addr = \""+strings.TrimPrefix(server.URL, "http://")+"\"\n")
	show := func(*board.Client) error { t.Error("started the board"); return nil }

	runJSON := func(want int, args ...string) map[string]any {
		t.Helper()
		code, out, errOut := runBoardTest(false, show, args...)
		if code != want {
			t.Fatalf("%v: exit %d want %d; out=%q err=%q", args, code, want, out, errOut)
		}
		var got map[string]any
		if want != 2 {
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatalf("%v: invalid json %v in %q", args, err, out)
			}
		}
		return got
	}

	got := runJSON(0, "--json", "--create-project", "--name", "Billing", "--description", "Stripe", "--mode", "ingest_only")
	if got["ok"] != true {
		t.Fatalf("create-project: %v", got)
	}
	got = runJSON(0, "--json", "--update-project", "proj_1", "--mode", "freeze")
	if got["ok"] != true {
		t.Fatalf("update-project: %v", got)
	}
	got = runJSON(0, "--json", "--assign-card", "sig_1", "--project", "proj_1")
	if got["ok"] != true {
		t.Fatalf("assign-card: %v", got)
	}
	got = runJSON(0, "--json", "--assign-card", "sig_1", "--project", "")
	if got["ok"] != true {
		t.Fatalf("assign-card empty: %v", got)
	}
	got = runJSON(0, "--json", "--repopulate", "--project", "proj_1")
	if got["ok"] != true {
		t.Fatalf("repopulate project: %v", got)
	}
	got = runJSON(0, "--json", "--repopulate")
	if got["ok"] != true {
		t.Fatalf("repopulate global: %v", got)
	}
	got = runJSON(0, "--json", "--delete-project", "proj_1")
	if got["ok"] != true {
		t.Fatalf("delete-project: %v", got)
	}

	// Usage validation errors return exit 2.
	runJSON(2, "--json", "--create-project")
	runJSON(2, "--json", "--update-project", "proj_1")
	runJSON(2, "--json", "--assign-card", "sig_1")
	runJSON(2, "--json", "--delete-project", "")
	runJSON(2, "--json", "--repopulate", "--delete-project", "proj_1")

	if len(requests) != 7 {
		t.Fatalf("requests = %v", requests)
	}
}
