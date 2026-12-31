package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heruujoko/mobius-strip/internal/herdr"
)

func runHerdrTest(m *herdr.Manager, err error, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := runHerdrWith(args, &out, &errb, func(bool) (*herdr.Manager, error) {
		if m != nil {
			m.Out = &out
		}
		return m, err
	})
	return code, out.String(), errb.String()
}

func TestHerdrArguments(t *testing.T) {
	for _, args := range [][]string{{}, {"bogus"}, {"install", "extra"}, {"status", "--json"}, {"open"}} {
		if code, _, errOut := runHerdrTest(nil, errors.New("must not run"), args...); code != 2 || !strings.Contains(errOut, "Usage:") {
			t.Errorf("%v: exit %d, %q", args, code, errOut)
		}
	}
	if code, out, _ := runHerdrTest(nil, nil, "--help"); code != 0 || !strings.Contains(out, "mobius herdr install") {
		t.Errorf("--help: exit %d, %q", code, out)
	}
	if code, _, errOut := runHerdrTest(nil, errors.New("go run"), "install"); code != 1 || !strings.Contains(errOut, "go run") {
		t.Errorf("no program path: exit %d, %q", code, errOut)
	}
}

func TestHerdrExitCodes(t *testing.T) {
	appDir := t.TempDir()
	exe := filepath.Join(t.TempDir(), "mobius")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var fail error
	m := &herdr.Manager{AppDir: appDir, HerdrApp: "/usr/bin/herdr-app", Exe: exe, Version: "dev",
		Runner: &stubRunner{handler: func(string) (string, string, error) { return "", "", fail }}}
	check := func(want int, text string, args ...string) {
		t.Helper()
		code, out, errOut := runHerdrTest(m, nil, args...)
		if code != want || !strings.Contains(out+errOut, text) {
			t.Errorf("%v: exit %d, %q %q; want %d, %q", args, code, out, errOut, want, text)
		}
	}
	check(4, "not installed", "status")
	check(0, `"mod": "mobius"`, "install")
	check(0, "is installed", "status")
	fail = errors.New("exit status 1")
	check(1, "mobius herdr install:", "install")
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	check(1, "mobius herdr status:", "status")
	check(0, "Removed", "uninstall")
	check(0, "nothing to remove", "uninstall")
	if err := os.MkdirAll(m.Dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	check(4, "not made by mobius", "status")
	check(0, "left alone", "uninstall")
	check(1, "not made by mobius", "install")
}

func TestHerdrManagerFollowsTheEnvironment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HERDR_APP_HOME", "")
	if m, err := newHerdrManager(false); err != nil || m.Dir() != filepath.Join(home, ".config", "herdr-app", "mods", "mobius") {
		t.Errorf("got %+v, %v", m, err)
	}
	t.Setenv("HERDR_APP_HOME", "/x/app")
	if m, err := newHerdrManager(false); err != nil || m.AppDir != "/x/app" {
		t.Errorf("got %+v, %v", m, err)
	}
	t.Setenv("HERDR_APP_HOME", "x")
	if _, err := newHerdrManager(false); err == nil {
		t.Error("accepted a relative path")
	}
}
