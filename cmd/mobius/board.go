package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/heruujoko/mobius-strip/internal/board"
)

const boardUsage = `Usage:
  mobius board [--url URL]

Show the outer loop board of the daemon on this machine in the terminal.

  --url URL  Loopback address of the daemon, such as http://127.0.0.1:7745
             (default: outer.http_addr in ~/.mobius/mobius.toml)

The API token comes from MOBIUS_API_TOKEN, else daemon.api_token.
`

func runBoard(args []string) int {
	return runBoardWith(args, os.Stdout, os.Stderr, isTerminal(os.Stdin) && isTerminal(os.Stdout), func(c *board.Client) error {
		_, err := tea.NewProgram(board.New(c)).Run()
		return err
	})
}

func runBoardWith(args []string, out, errw io.Writer, terminal bool, show func(*board.Client) error) int {
	fs := flag.NewFlagSet("board", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	urlFlag := fs.String("url", "", "")
	usageError := func(err error) int {
		fmt.Fprintf(errw, "mobius board: %v\n\n%s", err, boardUsage)
		return 2
	}
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(out, boardUsage)
		return 0
	} else if err != nil {
		return usageError(err)
	}
	if fs.NArg() != 0 {
		return usageError(errors.New("unexpected arguments"))
	}
	urlSet := false
	fs.Visit(func(*flag.Flag) { urlSet = true })
	if urlSet {
		if _, err := board.NewClient(*urlFlag, ""); err != nil {
			return usageError(err)
		}
	}
	fail := func(err error) int {
		fmt.Fprintf(errw, "mobius board: %v\n", err)
		return 1
	}
	if !terminal {
		return fail(errors.New("this command needs a terminal; run it in one, or open the dashboard in a browser"))
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fail(fmt.Errorf("find the home folder; set HOME: %w", err))
	}
	cfg, err := outerConfigLoader(filepath.Join(home, ".mobius", "mobius.toml"), home)()
	if err != nil {
		return fail(fmt.Errorf("load config: %w", err))
	}
	address := *urlFlag
	if !urlSet {
		if address, err = board.URLFromAddr(cfg.Outer.HTTPAddr); err != nil {
			return fail(err)
		}
	}
	token := cfg.Daemon.APIToken
	if env := strings.TrimSpace(os.Getenv("MOBIUS_API_TOKEN")); env != "" {
		token = env
	}
	client, err := board.NewClient(address, token)
	if err != nil {
		return fail(err)
	}
	if err := show(client); err != nil && !errors.Is(err, tea.ErrInterrupted) {
		return fail(err)
	}
	return 0
}

// isTerminal needs no extra library: of the character devices, only /dev/null
// is a likely replacement for a terminal.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(info, null)
}
