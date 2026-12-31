package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	if isTerminal(null) || isTerminal(file) {
		t.Error("a file is not a terminal")
	}
}
