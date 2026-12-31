package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/service"
)

type stubRunner struct {
	handler func(call string) (string, string, error)
}

func (s *stubRunner) Run(_ context.Context, name string, args ...string) (string, string, error) {
	call := strings.TrimSpace(name + " " + strings.Join(args, " "))
	if s.handler != nil {
		return s.handler(call)
	}
	return "", "", nil
}

func testManager(t *testing.T, r *stubRunner) *service.Manager {
	t.Helper()
	return &service.Manager{
		GOOS: "linux", Home: t.TempDir(), User: "alice", UID: 1000,
		XDGRuntimeDir: "/run/user/1000", Exe: "/opt/mobius", Path: "/usr/bin",
		Runner: r, Sleep: func(time.Duration) {},
	}
}

func runServiceTest(t *testing.T, m *service.Manager, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	factory := func(bool) (*service.Manager, error) {
		m.Out, m.Err = &out, &errb
		return m, nil
	}
	code := runServiceWith(args, &out, &errb, factory)
	return code, out.String(), errb.String()
}

func TestServiceUsageErrorsExit2(t *testing.T) {
	m := testManager(t, &stubRunner{})
	for _, args := range [][]string{{}, {"bogus"}, {"install", "extra"}, {"status", "--nope"}} {
		code, _, errOut := runServiceTest(t, m, args...)
		if code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
		if !strings.Contains(errOut, "service") {
			t.Errorf("%v: usage should be printed to stderr, got %q", args, errOut)
		}
	}
	if code, _, _ := runServiceTest(t, m, "--help"); code != 0 {
		t.Errorf("--help exit %d, want 0", code)
	}
}

func TestServiceStatusExitCodes(t *testing.T) {
	r := &stubRunner{}
	m := testManager(t, r)
	if code, out, _ := runServiceTest(t, m, "status"); code != 4 || !strings.Contains(out, "not installed") {
		t.Errorf("not installed: code %d out %q", code, out)
	}
	if code, _, _ := runServiceTest(t, m, "install"); code != 0 {
		t.Fatalf("install exit %d", code)
	}
	r.handler = func(string) (string, string, error) { return "active\n", "", nil }
	if code, out, _ := runServiceTest(t, m, "status"); code != 0 || !strings.Contains(out, "running") {
		t.Errorf("running: code %d out %q", code, out)
	}
	r.handler = func(string) (string, string, error) { return "inactive\n", "", errors.New("exit status 3") }
	if code, out, _ := runServiceTest(t, m, "status"); code != 3 || !strings.Contains(out, "stopped") {
		t.Errorf("stopped: code %d out %q", code, out)
	}
	r.handler = func(string) (string, string, error) { return "", "", errors.New("boom") }
	if code, _, errOut := runServiceTest(t, m, "status"); code != 1 || errOut == "" {
		t.Errorf("error: code %d err %q", code, errOut)
	}
}

func TestServiceInstallAndUninstallExit(t *testing.T) {
	m := testManager(t, &stubRunner{})
	if code, _, _ := runServiceTest(t, m, "uninstall"); code != 0 {
		t.Errorf("uninstall of missing service exit %d, want 0", code)
	}
	if code, _, _ := runServiceTest(t, m, "install"); code != 0 {
		t.Errorf("install exit %d", code)
	}
	unit := filepath.Join(m.Home, ".config", "systemd", "user", service.UnitName)
	if _, err := os.Stat(unit); err != nil {
		t.Errorf("unit not written: %v", err)
	}
	m.XDGRuntimeDir = ""
	if code, _, errOut := runServiceTest(t, m, "install"); code != 1 || !strings.Contains(errOut, "mobius outer") {
		t.Errorf("no session: code %d err %q", code, errOut)
	}
}

func TestServiceFactoryError(t *testing.T) {
	var out, errb bytes.Buffer
	code := runServiceWith([]string{"install"}, &out, &errb, func(bool) (*service.Manager, error) {
		return nil, errors.New("go run temporary build")
	})
	if code != 1 || !strings.Contains(errb.String(), "go run") {
		t.Errorf("code %d err %q", code, errb.String())
	}
}
