package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"runtime"
	"syscall"
	"time"

	"github.com/heruujoko/mobius-strip/internal/service"
	"github.com/heruujoko/mobius-strip/internal/setup"
)

const serviceUsage = `Usage:
  mobius service install    Install the background service, or refresh and restart it
  mobius service uninstall  Stop and remove the background service
  mobius service status     Show its state

The service runs "mobius outer" as the current user.
Exit codes of status: 0 running, 3 installed but stopped, 4 not installed, 1 error.
`

func runService(args []string) int {
	return runServiceWith(args, os.Stdout, os.Stderr, newServiceManager)
}

// newServiceManager describes the current user and process. Only install needs
// a program path that stays valid.
func newServiceManager(install bool) (*service.Manager, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("find the home folder; set HOME: %w", err)
	}
	name := os.Getenv("USER")
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	exe := ""
	if install {
		exe, err = service.ResolveExecutable(service.ResolveInput{
			Argv0: os.Args[0], Executable: os.Executable, LookPath: exec.LookPath,
		})
		if err != nil {
			return nil, err
		}
	}
	return &service.Manager{
		GOOS:          runtime.GOOS,
		Home:          home,
		User:          name,
		UID:           os.Getuid(),
		XDGRuntimeDir: os.Getenv("XDG_RUNTIME_DIR"),
		XDGConfigHome: os.Getenv("XDG_CONFIG_HOME"),
		Exe:           exe,
		Path:          os.Getenv("PATH"),
		Runner:        setup.OSCmdRunner{},
		Sleep:         time.Sleep,
		Out:           os.Stdout,
		Err:           os.Stderr,
	}, nil
}

func runServiceWith(args []string, out, errw io.Writer, newManager func(install bool) (*service.Manager, error)) int {
	for _, arg := range args {
		if arg == "-h" || arg == "--help" || arg == "help" {
			fmt.Fprint(out, serviceUsage)
			return 0
		}
	}
	if len(args) != 1 || (args[0] != "install" && args[0] != "uninstall" && args[0] != "status") {
		fmt.Fprint(errw, "mobius service: expected one of install, uninstall or status\n\n"+serviceUsage)
		return 2
	}
	verb := args[0]
	fail := func(err error) int {
		fmt.Fprintf(errw, "mobius service %s: %v\n", verb, err)
		return 1
	}
	m, err := newManager(verb == "install")
	if err != nil {
		return fail(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch verb {
	case "install":
		err = m.Install(ctx)
	case "uninstall":
		err = m.Uninstall(ctx)
	case "status":
		state, statusErr := m.Status(ctx)
		if statusErr != nil {
			return fail(statusErr)
		}
		switch state {
		case service.StateRunning:
			fmt.Fprintln(out, "The mobius service is running.")
			return 0
		case service.StateStopped:
			fmt.Fprintln(out, "The mobius service is installed but stopped. Start it with \"mobius service install\".")
			return 3
		case service.StateNotInstalled:
			fmt.Fprintln(out, "The mobius service is not installed. Install it with \"mobius service install\".")
			return 4
		}
		err = fmt.Errorf("unknown state %d", state)
	}
	if err != nil {
		return fail(err)
	}
	return 0
}
