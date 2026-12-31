package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/heruujoko/mobius-strip/internal/settings"
	"github.com/heruujoko/mobius-strip/internal/termtext"
)

const settingsUsage = `Usage:
  mobius settings set [--json] KEY=VALUE...

Change allowed settings in ~/.mobius/mobius.toml or ~/.mobius/ingesters/NAME/ingester.toml.
One call changes one file, with all its keys or none.

Allowed keys:
  outer.auto_signal_inner        true or false
  outer.run_timeout              duration from 10s to 30m
  outer.max_runs_per_hour        whole number of at least 1
  outer.grading_model            model name (must not start with '-')
  ingester.NAME.enabled          true or false
  ingester.NAME.schedule         duration of at least 1m
  ingester.NAME.model            model name (must not start with '-')
  ingester.NAME.settings.repos   comma-separated owner/repo list (empty clears)

  --json  Print {"ok": true} or {"error": {"kind": "invalid" | "other", "message": "..."}}.
Exit codes: 0 ok, 1 error, 2 usage.
`

func runSettings(args []string) int {
	return runSettingsWith(args, os.Stdout, os.Stderr)
}

func runSettingsWith(args []string, out, errw io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(errw, "mobius settings: expected \"set\"\n\n"+settingsUsage)
		return 2
	}
	if args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(out, settingsUsage)
		return 0
	}
	if args[0] != "set" {
		fmt.Fprintf(errw, "mobius settings: unknown subcommand %q\n\n%s", termtext.Line(args[0]), settingsUsage)
		return 2
	}

	fs := flag.NewFlagSet("settings set", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	jsonFlag := fs.Bool("json", false, "")
	usageError := func(err error) int {
		fmt.Fprintf(errw, "mobius settings set: %s\n\n%s", termtext.Line(err.Error()), settingsUsage)
		return 2
	}
	if err := fs.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(out, settingsUsage)
		return 0
	} else if err != nil {
		return usageError(err)
	}
	if fs.NArg() == 0 {
		return usageError(errors.New("expected at least one KEY=VALUE"))
	}

	assignments := make([]settings.Assignment, 0, fs.NArg())
	for _, raw := range fs.Args() {
		key, value, ok := strings.Cut(raw, "=")
		if !ok || key == "" {
			return usageError(errors.New("expected KEY=VALUE arguments"))
		}
		assignments = append(assignments, settings.Assignment{Key: key, Value: value})
	}

	fail := func(err error) int {
		msg := termtext.Line(err.Error())
		if *jsonFlag {
			boardJSON(out, map[string]any{"error": map[string]string{"kind": settings.ErrorKind(err), "message": msg}})
		} else {
			fmt.Fprintf(errw, "mobius settings set: %s\n", msg)
		}
		return 1
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return fail(fmt.Errorf("find the home folder; set HOME: %w", err))
	}
	if err := settings.Set(home, assignments, settings.Options{}); err != nil {
		return fail(err)
	}
	if *jsonFlag {
		boardJSON(out, map[string]any{"ok": true})
	} else {
		fmt.Fprintln(out, "Saved settings.")
	}
	return 0
}
