package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"github.com/heruujoko/mobius-strip/internal/herdr"
	"github.com/heruujoko/mobius-strip/internal/service"
	"github.com/heruujoko/mobius-strip/internal/setup"
)

const herdrUsage = `Usage:
  mobius herdr install       Install the board in the herdr app, or refresh it
  mobius herdr uninstall     Remove it
  mobius herdr status        Show its state

This is the desktop program from https://herdr.dev/app, not the terminal herdr.
Its folder is HERDR_APP_HOME, else ~/.config/herdr-app.

Exit codes of status: 0 installed, 4 not installed, 1 error.
`

func runHerdr(args []string) int {
	return runHerdrWith(args, os.Stdout, os.Stderr, newHerdrManager)
}

// newHerdrManager describes the current user and process. Only install needs a
// program path that stays valid.
func newHerdrManager(install bool) (*herdr.Manager, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("find the home folder; set HOME: %w", err)
	}
	appDir, err := herdr.AppDir(os.Getenv, home)
	if err != nil {
		return nil, err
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
	return &herdr.Manager{
		AppDir:   appDir,
		HerdrApp: herdr.Find(home, exec.LookPath),
		Exe:      exe,
		Version:  version,
		Runner:   setup.OSCmdRunner{},
		Out:      os.Stdout,
	}, nil
}

func runHerdrWith(args []string, out, errw io.Writer, newManager func(install bool) (*herdr.Manager, error)) int {
	for _, arg := range args {
		if arg == "-h" || arg == "--help" || arg == "help" {
			fmt.Fprint(out, herdrUsage)
			return 0
		}
	}
	if len(args) != 1 || (args[0] != "install" && args[0] != "uninstall" && args[0] != "status") {
		fmt.Fprint(errw, "mobius herdr: expected one of install, uninstall or status\n\n"+herdrUsage)
		return 2
	}
	verb := args[0]
	fail := func(err error) int {
		fmt.Fprintf(errw, "mobius herdr %s: %v\n", verb, err)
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
		err = m.Uninstall()
	case "status":
		state, statusErr := m.Status()
		if statusErr != nil {
			return fail(statusErr)
		}
		if state == herdr.StateInstalled {
			fmt.Fprintln(out, "The mobius board is installed in the herdr app.")
			return 0
		}
		if m.Foreign() {
			fmt.Fprintf(out, "The mobius board is not installed: %s was not made by mobius.\n", m.Dir())
		} else {
			fmt.Fprintln(out, "The mobius board is not installed in the herdr app. Install it with \"mobius herdr install\".")
		}
		return 4
	}
	if err != nil {
		return fail(err)
	}
	return 0
}
