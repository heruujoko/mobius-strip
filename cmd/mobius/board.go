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
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/termtext"
)

const boardUsage = `Usage:
  mobius board [--url URL]
  mobius board [--url URL] [--json] [--run NAME]
  mobius board [--url URL] [--json] --create-project --name NAME [--description TEXT] [--mode MODE]
  mobius board [--url URL] [--json] --update-project ID [--name NAME] [--description TEXT] [--mode MODE]
  mobius board [--url URL] [--json] --delete-project ID
  mobius board [--url URL] [--json] --assign-card CARD_ID --project PROJECT_ID
  mobius board [--url URL] [--json] --repopulate [--project PROJECT_ID]

Show the outer loop board of the daemon on this machine in the terminal.

  --json               Print JSON output, or {"error": {"kind": ..., "message": ...}} and exit 1.
  --run NAME           Run an enabled ingester now, without showing the board
  --create-project     Create a project board (requires --name)
  --update-project ID  Update a project board (--name, --description, and/or --mode)
  --delete-project ID  Delete a project board and return its cards to Loops
  --assign-card ID     Assign a card to --project (use "" for Loops)
  --repopulate         Re-evaluate and reassign eligible cards (optional --project)
  --name NAME          Project name
  --description TEXT   Project description
  --mode MODE          Project mode: inherit, ingest_only, or freeze
  --project ID         Target project ID (empty string "" for Loops)
  --url URL            Loopback address of the daemon, such as http://127.0.0.1:7745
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
	createProjectFlag := fs.Bool("create-project", false, "")
	updateProjectFlag := fs.String("update-project", "", "")
	deleteProjectFlag := fs.String("delete-project", "", "")
	assignCardFlag := fs.String("assign-card", "", "")
	repopulateFlag := fs.Bool("repopulate", false, "")
	nameFlag := fs.String("name", "", "")
	descFlag := fs.String("description", "", "")
	modeFlag := fs.String("mode", "", "")
	projectFlag := fs.String("project", "", "")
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
	urlSet := set["url"]
	runSet := set["run"]
	createSet := *createProjectFlag
	updateSet := set["update-project"]
	deleteSet := set["delete-project"]
	assignSet := set["assign-card"]
	repopulateSet := *repopulateFlag

	actions := 0
	for _, active := range []bool{runSet, createSet, updateSet, deleteSet, assignSet, repopulateSet} {
		if active {
			actions++
		}
	}
	if actions > 1 {
		return usageError(errors.New("use only one action flag at a time"))
	}
	if runSet && *runFlag == "" {
		return usageError(errors.New("--run needs the name of an ingester"))
	}
	if createSet && strings.TrimSpace(*nameFlag) == "" {
		return usageError(errors.New("--create-project requires --name"))
	}
	if updateSet {
		if strings.TrimSpace(*updateProjectFlag) == "" {
			return usageError(errors.New("--update-project needs a project ID"))
		}
		if !set["name"] && !set["description"] && !set["mode"] {
			return usageError(errors.New("--update-project requires --name, --description, or --mode"))
		}
	}
	if deleteSet && strings.TrimSpace(*deleteProjectFlag) == "" {
		return usageError(errors.New("--delete-project needs a project ID"))
	}
	if assignSet {
		if strings.TrimSpace(*assignCardFlag) == "" {
			return usageError(errors.New("--assign-card needs a card ID"))
		}
		if !set["project"] {
			return usageError(errors.New("--assign-card requires --project"))
		}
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
	if !*jsonFlag && actions == 0 && !terminal {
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
	case createSet:
		proj, err := client.CreateProject(ctx, *nameFlag, *descFlag, domain.ProjectMode(*modeFlag))
		if err != nil {
			return fail(err)
		}
		if *jsonFlag {
			boardJSON(out, map[string]any{"ok": true, "project": proj})
		} else {
			fmt.Fprintf(out, "Created project %s (%s).\n", proj.Name, proj.ID)
		}
	case updateSet:
		var (
			namePtr *string
			descPtr *string
			modePtr *domain.ProjectMode
		)
		if set["name"] {
			v := *nameFlag
			namePtr = &v
		}
		if set["description"] {
			v := *descFlag
			descPtr = &v
		}
		if set["mode"] {
			v := domain.ProjectMode(*modeFlag)
			modePtr = &v
		}
		proj, err := client.UpdateProject(ctx, *updateProjectFlag, namePtr, descPtr, modePtr)
		if err != nil {
			return fail(err)
		}
		if *jsonFlag {
			boardJSON(out, map[string]any{"ok": true, "project": proj})
		} else {
			fmt.Fprintf(out, "Updated project %s.\n", proj.Name)
		}
	case deleteSet:
		if err := client.DeleteProject(ctx, *deleteProjectFlag); err != nil {
			return fail(err)
		}
		if *jsonFlag {
			boardJSON(out, map[string]any{"ok": true})
		} else {
			fmt.Fprintf(out, "Deleted project %s.\n", termtext.Line(*deleteProjectFlag))
		}
	case assignSet:
		if err := client.AssignCardProject(ctx, *assignCardFlag, *projectFlag); err != nil {
			return fail(err)
		}
		if *jsonFlag {
			boardJSON(out, map[string]any{"ok": true})
		} else {
			fmt.Fprintln(out, "Updated card board.")
		}
	case repopulateSet:
		if err := client.Repopulate(ctx, *projectFlag); err != nil {
			return fail(err)
		}
		if *jsonFlag {
			boardJSON(out, map[string]any{"ok": true})
		} else {
			fmt.Fprintln(out, "Repopulate requested.")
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
