package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/term"

	"github.com/heruujoko/mobius-strip/internal/board"
	"github.com/heruujoko/mobius-strip/internal/termtext"
)

const boardUsage = `Usage:
  mobius board [--url URL]
  mobius board [--url URL] [--json] [--run NAME]

Show the outer loop board of the daemon on this machine in the terminal.

  --json     Print the board and the settings as one JSON object instead, or
             {"error": {"kind": ..., "message": ...}} and exit 1. The kinds are
             unreachable, auth, config and other.
  --run NAME Run an enabled ingester now, without showing the board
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
	jsonFlag := fs.Bool("json", false, "")
	runFlag := fs.String("run", "", "")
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
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	urlSet, runSet := set["url"], set["run"]
	if runSet && *runFlag == "" {
		return usageError(errors.New("--run needs the name of an ingester"))
	}
	if urlSet {
		if _, err := board.NewClient(*urlFlag, ""); err != nil {
			return usageError(err)
		}
	}
	failKind := func(kind string, err error) int {
		if *jsonFlag {
			boardJSON(out, map[string]any{"error": map[string]string{"kind": kind, "message": err.Error()}})
		} else {
			fmt.Fprintf(errw, "mobius board: %v\n", err)
		}
		return 1
	}
	fail := func(err error) int { return failKind(board.ErrorKind(err), err) }
	if !*jsonFlag && !runSet && !terminal {
		return fail(errors.New("this command needs a terminal; run it in one, or open the dashboard in a browser"))
	}
	client, err := newBoardClient(*urlFlag)
	if err != nil {
		return failKind("config", err)
	}
	ctx := context.Background()
	switch {
	case runSet:
		if err := client.RunEnabled(ctx, *runFlag); err != nil {
			return fail(err)
		}
		if *jsonFlag {
			boardJSON(out, map[string]any{"ok": true})
		} else {
			fmt.Fprintf(out, "Run requested for %s.\n", termtext.Line(*runFlag))
		}
	case *jsonFlag:
		b, err := client.Board(ctx)
		if err != nil {
			return fail(err)
		}
		settings, err := client.Settings(ctx)
		if err != nil {
			return fail(err)
		}
		boardJSON(out, map[string]any{"board": b, "settings": settings})
	default:
		if err := show(client); err != nil && !errors.Is(err, tea.ErrInterrupted) {
			return fail(err)
		}
	}
	return 0
}

// newBoardClient connects to address, or without one to the daemon that
// mobius.toml describes.
func newBoardClient(address string) (*board.Client, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("find the home folder; set HOME: %w", err)
	}
	cfg, err := outerConfigLoader(filepath.Join(home, ".mobius", "mobius.toml"), home)()
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	if address == "" {
		if address, err = board.URLFromAddr(cfg.Outer.HTTPAddr); err != nil {
			return nil, err
		}
	}
	token := cfg.Daemon.APIToken
	if env := strings.TrimSpace(os.Getenv("MOBIUS_API_TOKEN")); env != "" {
		token = env
	}
	return board.NewClient(address, token)
}

func boardJSON(out io.Writer, v any) {
	_ = json.NewEncoder(out).Encode(v) // a closed output leaves nobody to tell
}

func isTerminal(f *os.File) bool { return term.IsTerminal(f.Fd()) }
