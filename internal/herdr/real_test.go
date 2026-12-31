package herdr

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// isolated runs the real herdr with an environment of its own. Nothing is
// inherited, so it can never reach the herdr session of the user.
type isolated struct{ home string }

func (r isolated) command(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = []string{"HOME=" + r.home, "PATH=" + os.Getenv("PATH"), "TERM=xterm-256color", "SHELL=/bin/sh"}
	cmd.Dir = r.home
	return cmd
}

func (r isolated) Run(ctx context.Context, name string, args ...string) (string, string, error) {
	cmd := r.command(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

// realHerdr returns a manager for the real herdr. Its program is a stub that
// opens the pane like "mobius herdr open", and writes "board" to the returned
// file when the pane starts it.
func realHerdr(t *testing.T) (*Manager, string) {
	t.Helper()
	path, err := exec.LookPath("herdr")
	if err != nil {
		t.Skip("herdr is not installed")
	}
	// The path of a Unix socket is limited to about 104 bytes, so this folder
	// must be shorter than t.TempDir().
	home, err := os.MkdirTemp("/tmp", "mh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	marker := filepath.Join(home, "marker")
	stub := "#!/bin/sh\nif [ \"$1\" = board ]; then echo board >> '" + marker + "'; else exec \"$HERDR_BIN_PATH\" plugin pane open --plugin mobius --entrypoint board; fi\n"
	exe := filepath.Join(home, "mobius")
	if err := os.WriteFile(exe, []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Manager{Home: home, Herdr: path, Exe: exe, Version: "dev", Runner: isolated{home}, Out: io.Discard}, marker
}

func TestRealHerdrStopped(t *testing.T) {
	m, _ := realHerdr(t)
	ctx := context.Background()
	wantState(t, m, StateNotInstalled)
	for range 2 {
		if err := m.Install(ctx); err != nil {
			t.Fatal(err)
		}
	}
	wantState(t, m, StateInstalled)
	wantError(t, m.Open(ctx, false), "no herdr server is running")
	os.Rename(m.Exe, m.Exe+".gone")
	_, err := m.Status(ctx)
	wantError(t, err, "no longer exists")
	for range 2 {
		if err := m.Uninstall(ctx); err != nil {
			t.Fatal(err)
		}
	}
	wantState(t, m, StateNotInstalled)
}

func TestRealHerdrRunning(t *testing.T) {
	m, marker := realHerdr(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := isolated{m.Home}
	if err := m.Install(ctx); err != nil {
		t.Fatal(err)
	}

	server := run.command(context.Background(), m.Herdr, "server")
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { server.Wait(); close(exited) }()
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		run.Run(stop, m.Herdr, "server", "stop")
		select {
		case <-exited:
		case <-stop.Done():
			server.Process.Kill()
			<-exited
		}
	})
	waitFor := func(what string, ready func() bool) {
		t.Helper()
		for !ready() {
			select {
			case <-ctx.Done():
				t.Fatalf("%s did not happen", what)
			case <-exited:
				t.Fatal("the herdr server stopped")
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	herdr := func(args ...string) {
		t.Helper()
		if out, stderr, err := run.Run(ctx, m.Herdr, args...); err != nil {
			t.Fatalf("herdr %v: %v: %s%s", args, err, out, stderr)
		}
	}
	waitFor("the start of the server", func() bool { return exists(filepath.Join(m.Home, ".config/herdr/herdr.sock")) })
	waitFor("the first workspace", func() bool {
		_, _, err := run.Run(ctx, m.Herdr, "workspace", "create")
		return err == nil
	})
	boards := func() int {
		data, err := os.ReadFile(marker)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return strings.Count(string(data), "board")
	}

	herdr("plugin", "action", "invoke", "mobius.open")
	waitFor("the popup", func() bool { return boards() == 1 })
	if err := m.Open(ctx, true); err != nil {
		t.Fatal(err)
	}
	waitFor("the tab", func() bool { return boards() == 2 })

	herdr("plugin", "disable", "mobius")
	_, err := m.Status(ctx)
	wantError(t, err, "disabled")
	if err := m.Install(ctx); err != nil {
		t.Fatal(err)
	}
	wantState(t, m, StateInstalled)
	if err := m.Uninstall(ctx); err != nil {
		t.Fatal(err)
	}
	wantState(t, m, StateNotInstalled)
}
