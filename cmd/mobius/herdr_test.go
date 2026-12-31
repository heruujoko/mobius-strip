package main

import (
	"bytes"
	"context"
	"errors"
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
	for _, args := range [][]string{{}, {"bogus"}, {"install", "extra"}, {"status", "--tab"}, {"open", "--nope"}, {"open", "--tab", "x"}, {"--tab"}} {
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
	home := t.TempDir()
	list := `{"result":{"plugins":[]}}`
	var fail error
	var calls []string
	m := &herdr.Manager{Home: home, Herdr: "/usr/bin/herdr", Exe: "/bin/sh", Version: "dev",
		Runner: &stubRunner{handler: func(call string) (string, string, error) {
			calls = append(calls, call)
			if strings.Contains(call, "plugin list") {
				return list, "", fail
			}
			return "", "", fail
		}}}
	check := func(want int, text string, args ...string) {
		t.Helper()
		code, out, errOut := runHerdrTest(m, nil, args...)
		if code != want || !strings.Contains(out+errOut, text) {
			t.Errorf("%v: exit %d, %q %q; want %d, %q", args, code, out, errOut, want, text)
		}
	}
	check(4, "not installed", "status")
	check(0, "mobius.open", "install")
	list = `{"result":{"plugins":[{"plugin_id":"mobius","enabled":true,"plugin_root":"` + home + `/.mobius/herdr-plugin"}]}}`
	check(0, "is installed", "status")
	check(0, "", "open")
	check(0, "", "open", "--tab")
	if last := calls[len(calls)-1]; !strings.HasSuffix(last, "--placement tab --focus") {
		t.Errorf("open --tab ran %q", last)
	}
	fail = context.DeadlineExceeded
	for _, verb := range []string{"status", "install", "uninstall", "open"} {
		check(1, "mobius herdr "+verb+":", verb)
	}
	fail = nil
	check(0, "Removed", "uninstall")
	m.Herdr = ""
	check(4, "herdr was not found", "status")
	check(0, "nothing to remove", "uninstall")
	check(1, "herdr was not found", "install")
}
