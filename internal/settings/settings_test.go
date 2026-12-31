package settings

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/driver"
	"github.com/heruujoko/mobius-strip/internal/ingester"
	"github.com/heruujoko/mobius-strip/internal/outer"
	"github.com/heruujoko/mobius-strip/internal/store"
)

func mobiusPath(home string) string {
	return filepath.Join(home, ".mobius", "mobius.toml")
}

func ingesterPath(home, name string) string {
	return filepath.Join(home, ".mobius", "ingesters", name, "ingester.toml")
}

func writeFileMode(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSetAllMobiusKeysInVariousStates(t *testing.T) {
	cases := []struct {
		name    string
		missing bool
		initial string
		assign  []Assignment
		check   func(t *testing.T, cfg config.Config, raw string)
	}{
		{
			name:    "missing file",
			missing: true,
			assign: []Assignment{
				{Key: "outer.auto_signal_inner", Value: "true"},
				{Key: "outer.run_timeout", Value: "2m"},
				{Key: "outer.max_runs_per_hour", Value: "12"},
				{Key: "outer.grading_model", Value: "opus"},
			},
			check: func(t *testing.T, cfg config.Config, raw string) {
				if !cfg.Outer.AutoSignalInner || cfg.Outer.RunTimeout != "2m" || cfg.Outer.MaxRunsPerHour != 12 || cfg.Outer.GradingModel != "opus" {
					t.Fatalf("unexpected outer config: %+v", cfg.Outer)
				}
				if strings.Contains(raw, "daemon") || strings.Contains(raw, "http_addr") {
					t.Fatalf("missing file should contain only changed keys:\n%s", raw)
				}
			},
		},
		{
			name:    "empty file",
			initial: "",
			assign:  []Assignment{{Key: "outer.run_timeout", Value: "10s"}},
			check: func(t *testing.T, cfg config.Config, raw string) {
				if cfg.Outer.RunTimeout != "10s" {
					t.Fatalf("run_timeout = %q", cfg.Outer.RunTimeout)
				}
			},
		},
		{
			name:    "commented file",
			initial: "# top comment\n# another comment\n",
			assign:  []Assignment{{Key: "outer.max_runs_per_hour", Value: "1"}},
			check: func(t *testing.T, cfg config.Config, raw string) {
				if cfg.Outer.MaxRunsPerHour != 1 {
					t.Fatalf("max_runs_per_hour = %d", cfg.Outer.MaxRunsPerHour)
				}
				if !strings.Contains(raw, "# top comment\n# another comment\n") {
					t.Fatalf("comments lost:\n%s", raw)
				}
			},
		},
		{
			name: "complete file preserves order comments and secrets",
			initial: strings.Join([]string{
				"# header comment",
				"[daemon] # daemon section",
				`api_token = "super-secret-token"`,
				`http_addr = "127.0.0.1:7744"`,
				"",
				"[outer]",
				"auto_signal_inner = false # keep comment",
				`run_timeout = "5m"`,
				"max_runs_per_hour = 30",
				`grading_model = "sonnet"`,
				"",
				"[plate]",
				"max_concurrent_tasks = 4",
				"",
			}, "\n"),
			assign: []Assignment{
				{Key: "outer.auto_signal_inner", Value: "true"},
				{Key: "outer.grading_model", Value: "claude-opus-4-6[1m]"},
			},
			check: func(t *testing.T, cfg config.Config, raw string) {
				if !cfg.Outer.AutoSignalInner || cfg.Outer.GradingModel != "claude-opus-4-6[1m]" || cfg.Outer.RunTimeout != "5m" || cfg.Outer.MaxRunsPerHour != 30 {
					t.Fatalf("unexpected outer config: %+v", cfg.Outer)
				}
				if cfg.Daemon.APIToken != "super-secret-token" || cfg.Plate.MaxConcurrentTasks != 4 {
					t.Fatalf("other keys changed: %+v", cfg)
				}
				for _, keep := range []string{"# header comment", "[daemon] # daemon section", "auto_signal_inner = true # keep comment", "[plate]\nmax_concurrent_tasks = 4"} {
					if !strings.Contains(raw, keep) {
						t.Fatalf("missing %q in:\n%s", keep, raw)
					}
				}
				if strings.Index(raw, "[daemon]") > strings.Index(raw, "[outer]") || strings.Index(raw, "[outer]") > strings.Index(raw, "[plate]") {
					t.Fatalf("section order changed:\n%s", raw)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			p := mobiusPath(home)
			if !tc.missing {
				writeFileMode(t, p, tc.initial, 0o600)
			}
			if err := Set(home, tc.assign, Options{}); err != nil {
				t.Fatalf("Set failed: %v", err)
			}
			raw := readFile(t, p)
			cfg, err := config.LoadFile(p)
			if err != nil {
				t.Fatalf("LoadFile failed: %v\n%s", err, raw)
			}
			tc.check(t, cfg, raw)
			if tc.missing {
				info, err := os.Stat(p)
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode().Perm() != 0o600 {
					t.Fatalf("new file mode = %o, want 0600", info.Mode().Perm())
				}
				dinfo, err := os.Stat(filepath.Dir(p))
				if err != nil {
					t.Fatal(err)
				}
				if dinfo.Mode().Perm() != 0o700 {
					t.Fatalf("new dir mode = %o, want 0700", dinfo.Mode().Perm())
				}
			}
		})
	}
}

func TestSetAllIngesterKeysInVariousStates(t *testing.T) {
	cases := []struct {
		name    string
		missing bool
		initial string
		assign  []Assignment
		check   func(t *testing.T, in ingester.Ingester, raw string)
	}{
		{
			name:    "missing file enables github-issues with repos",
			missing: true,
			assign: []Assignment{
				{Key: "ingester.github-issues.enabled", Value: "true"},
				{Key: "ingester.github-issues.schedule", Value: "5m"},
				{Key: "ingester.github-issues.model", Value: "haiku"},
				{Key: "ingester.github-issues.settings.repos", Value: "owner/repo-a, org/repo_b.js"},
			},
			check: func(t *testing.T, in ingester.Ingester, raw string) {
				if !in.Enabled || in.Schedule != 5*time.Minute || in.Model != "haiku" {
					t.Fatalf("unexpected ingester: %+v", in)
				}
				want := []any{"owner/repo-a", "org/repo_b.js"}
				if !reflect.DeepEqual(in.Settings["repos"], want) {
					t.Fatalf("repos = %#v, want %#v", in.Settings["repos"], want)
				}
				if strings.Contains(raw, "allowed_commands") {
					t.Fatalf("missing file should only include changed keys:\n%s", raw)
				}
			},
		},
		{
			name:    "empty file",
			initial: "",
			assign:  []Assignment{{Key: "ingester.github-issues.schedule", Value: "1m"}},
			check: func(t *testing.T, in ingester.Ingester, _ string) {
				if in.Schedule != time.Minute {
					t.Fatalf("schedule = %v", in.Schedule)
				}
			},
		},
		{
			name:    "commented file",
			initial: "# ingester notes\n# keep me\n",
			assign:  []Assignment{{Key: "ingester.github-issues.model", Value: "opus"}},
			check: func(t *testing.T, in ingester.Ingester, raw string) {
				if in.Model != "opus" || !strings.Contains(raw, "# ingester notes\n# keep me\n") {
					t.Fatalf("got model=%q raw=%q", in.Model, raw)
				}
			},
		},
		{
			name:    "complete file clear repos list",
			initial: "enabled = false\nschedule = \"15m\"\nmodel = \"sonnet\"\nallowed_commands = [\"gh issue list\"]\n\n[settings]\nrepos = [\n  \"owner/one\", # old\n  \"owner/two\",\n]\n",
			assign:  []Assignment{{Key: "ingester.github-issues.settings.repos", Value: ""}},
			check: func(t *testing.T, in ingester.Ingester, raw string) {
				if !reflect.DeepEqual(in.Settings["repos"], []any{}) {
					t.Fatalf("repos = %#v, want empty", in.Settings["repos"])
				}
				if !strings.Contains(raw, `allowed_commands = ["gh issue list"]`) {
					t.Fatalf("allowed_commands lost:\n%s", raw)
				}
			},
		},
		{
			name:    "add root key before first table header",
			initial: "[settings]\nrepos = [\"owner/one\"]\n",
			assign:  []Assignment{{Key: "ingester.github-issues.enabled", Value: "true"}},
			check: func(t *testing.T, in ingester.Ingester, raw string) {
				if !in.Enabled {
					t.Fatalf("expected enabled, got %+v\n%s", in, raw)
				}
				if strings.Index(raw, "enabled = true") > strings.Index(raw, "[settings]") {
					t.Fatalf("root key placed after [settings]:\n%s", raw)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			p := ingesterPath(home, "github-issues")
			if !tc.missing {
				writeFileMode(t, p, tc.initial, 0o600)
			}
			if err := Set(home, tc.assign, Options{}); err != nil {
				t.Fatalf("Set failed: %v", err)
			}
			raw := readFile(t, p)
			list, err := ingester.Load(home)
			if err != nil {
				t.Fatal(err)
			}
			var found ingester.Ingester
			for _, in := range list {
				if in.Name == "github-issues" {
					found = in
				}
			}
			if found.Err != nil {
				t.Fatalf("loaded ingester has error: %v\n%s", found.Err, raw)
			}
			tc.check(t, found, raw)
		})
	}
}

func TestTOMLLayoutsAndFormattingPreserved(t *testing.T) {
	t.Run("dotted keys edit and sibling insert", func(t *testing.T) {
		home := t.TempDir()
		p := mobiusPath(home)
		initial := "outer.grading_model = \"sonnet\" # keep\nouter.max_runs_per_hour = 5\ndaemon.max_wakes_per_hour = 10\n"
		writeFileMode(t, p, initial, 0o600)
		err := Set(home, []Assignment{
			{Key: "outer.grading_model", Value: "opus"},
			{Key: "outer.run_timeout", Value: "3m"},
		}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		got := readFile(t, p)
		want := "outer.grading_model = \"opus\" # keep\nouter.max_runs_per_hour = 5\nouter.run_timeout = \"3m\"\ndaemon.max_wakes_per_hour = 10\n"
		if got != want {
			t.Fatalf("got:\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("quoted keys preserved", func(t *testing.T) {
		home := t.TempDir()
		p := mobiusPath(home)
		initial := "[\"outer\"]\n\"run_timeout\" = '5m'\n'max_runs_per_hour' = 7\n"
		writeFileMode(t, p, initial, 0o600)
		err := Set(home, []Assignment{
			{Key: "outer.run_timeout", Value: "1m"},
			{Key: "outer.max_runs_per_hour", Value: "9"},
		}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		got := readFile(t, p)
		want := "[\"outer\"]\n\"run_timeout\" = \"1m\"\n'max_runs_per_hour' = 9\n"
		if got != want {
			t.Fatalf("got:\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("quoted dotted keys preserved", func(t *testing.T) {
		home := t.TempDir()
		p := ingesterPath(home, "github-issues")
		initial := "'settings'.\"repos\" = [\"a/b\"] # note\n"
		writeFileMode(t, p, initial, 0o600)
		if err := Set(home, []Assignment{{Key: "ingester.github-issues.settings.repos", Value: "c/d,e/f"}}, Options{}); err != nil {
			t.Fatal(err)
		}
		got := readFile(t, p)
		want := "'settings'.\"repos\" = [\"c/d\", \"e/f\"] # note\n"
		if got != want {
			t.Fatalf("got:\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("multi-line array edit and trailing comment", func(t *testing.T) {
		home := t.TempDir()
		p := ingesterPath(home, "github-issues")
		initial := "enabled = true\n[settings]\nrepos = [\n  \"a/b\",\n  \"c/d\",\n] # keep tail\n"
		writeFileMode(t, p, initial, 0o600)
		if err := Set(home, []Assignment{{Key: "ingester.github-issues.settings.repos", Value: "x/y"}}, Options{}); err != nil {
			t.Fatal(err)
		}
		got := readFile(t, p)
		want := "enabled = true\n[settings]\nrepos = [\"x/y\"] # keep tail\n"
		if got != want {
			t.Fatalf("got:\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("CRLF line endings preserved", func(t *testing.T) {
		home := t.TempDir()
		p := mobiusPath(home)
		initial := "# crlf\r\n[outer]\r\nrun_timeout = \"5m\"\r\n"
		writeFileMode(t, p, initial, 0o600)
		err := Set(home, []Assignment{
			{Key: "outer.run_timeout", Value: "2m"},
			{Key: "outer.max_runs_per_hour", Value: "8"},
		}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		got := readFile(t, p)
		want := "# crlf\r\n[outer]\r\nrun_timeout = \"2m\"\r\nmax_runs_per_hour = 8\r\n"
		if got != want {
			t.Fatalf("got:\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("no final newline preserved on edit and insert", func(t *testing.T) {
		home := t.TempDir()
		p := mobiusPath(home)
		initial := "[outer]\nrun_timeout = \"5m\""
		writeFileMode(t, p, initial, 0o600)
		if err := Set(home, []Assignment{{Key: "outer.run_timeout", Value: "4m"}}, Options{}); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, p); got != "[outer]\nrun_timeout = \"4m\"" {
			t.Fatalf("got %q", got)
		}
		if err := Set(home, []Assignment{{Key: "outer.grading_model", Value: "haiku"}}, Options{}); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, p); got != "[outer]\nrun_timeout = \"4m\"\ngrading_model = \"haiku\"" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("inline table refused with file and key", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			pathFn  func(string) string
			initial string
			assign  Assignment
		}{
			{
				name:    "mobius outer inline table edit",
				pathFn:  mobiusPath,
				initial: "outer = { run_timeout = \"5m\" }\n",
				assign:  Assignment{Key: "outer.run_timeout", Value: "2m"},
			},
			{
				name:    "mobius outer inline table add",
				pathFn:  mobiusPath,
				initial: "outer = { run_timeout = \"5m\" }\n",
				assign:  Assignment{Key: "outer.grading_model", Value: "opus"},
			},
			{
				name:    "ingester settings inline table",
				pathFn:  func(h string) string { return ingesterPath(h, "github-issues") },
				initial: "settings = { repos = [\"a/b\"] }\n",
				assign:  Assignment{Key: "ingester.github-issues.settings.repos", Value: "c/d"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				home := t.TempDir()
				p := tc.pathFn(home)
				writeFileMode(t, p, tc.initial, 0o600)
				err := Set(home, []Assignment{tc.assign}, Options{})
				if err == nil {
					t.Fatal("expected refusal for inline table")
				}
				if !strings.Contains(err.Error(), tc.assign.Key) || !strings.Contains(err.Error(), filepath.Base(p)) {
					t.Fatalf("error should name file and key, got: %v", err)
				}
				if got := readFile(t, p); got != tc.initial {
					t.Fatalf("file was modified: %q", got)
				}
			})
		}
	})

	t.Run("insert into empty table header with comment", func(t *testing.T) {
		home := t.TempDir()
		p := mobiusPath(home)
		initial := "[outer] # comment\n\n[daemon]\nmax_wakes_per_hour = 5\n"
		writeFileMode(t, p, initial, 0o600)
		if err := Set(home, []Assignment{{Key: "outer.grading_model", Value: "opus"}}, Options{}); err != nil {
			t.Fatal(err)
		}
		got := readFile(t, p)
		want := "[outer] # comment\ngrading_model = \"opus\"\n\n[daemon]\nmax_wakes_per_hour = 5\n"
		if got != want {
			t.Fatalf("got:\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("insert after multi-line value", func(t *testing.T) {
		home := t.TempDir()
		p := ingesterPath(home, "github-issues")
		initial := "allowed_commands = [\n  \"gh issue list\",\n  \"gh issue view\",\n]\n"
		writeFileMode(t, p, initial, 0o600)
		if err := Set(home, []Assignment{{Key: "ingester.github-issues.model", Value: "opus"}}, Options{}); err != nil {
			t.Fatal(err)
		}
		got := readFile(t, p)
		want := "allowed_commands = [\n  \"gh issue list\",\n  \"gh issue view\",\n]\nmodel = \"opus\"\n"
		if got != want {
			t.Fatalf("got:\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("setting with dot inside single quoted key is not treated as table", func(t *testing.T) {
		home := t.TempDir()
		p := mobiusPath(home)
		initial := "[outer]\n\"outer.run_timeout\" = \"5m\"\n"
		writeFileMode(t, p, initial, 0o600)
		err := Set(home, []Assignment{{Key: "outer.run_timeout", Value: "2m"}}, Options{})
		if err == nil {
			t.Fatal("expected unknown field error from real loader")
		}
		if got := readFile(t, p); got != initial {
			t.Fatalf("file was modified: %q", got)
		}
	})

	t.Run("multi-line string value replaced cleanly", func(t *testing.T) {
		home := t.TempDir()
		p := mobiusPath(home)
		initial := "[outer]\ngrading_model = \"\"\"\nsonnet\"\"\" # comment\n"
		writeFileMode(t, p, initial, 0o600)
		if err := Set(home, []Assignment{{Key: "outer.grading_model", Value: "opus"}}, Options{}); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, p); got != "[outer]\ngrading_model = \"opus\" # comment\n" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("append new table to file without trailing newline", func(t *testing.T) {
		home := t.TempDir()
		p := ingesterPath(home, "github-issues")
		initial := "model = \"sonnet\""
		writeFileMode(t, p, initial, 0o600)
		if err := Set(home, []Assignment{
			{Key: "ingester.github-issues.enabled", Value: "true"},
			{Key: "ingester.github-issues.settings.repos", Value: "owner/repo"},
		}, Options{}); err != nil {
			t.Fatal(err)
		}
		want := "model = \"sonnet\"\nenabled = true\n\n[settings]\nrepos = [\"owner/repo\"]\n"
		if got := readFile(t, p); got != want {
			t.Fatalf("got:\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("array table refused directly by editor", func(t *testing.T) {
		_, err := editTOML([]byte("[[outer]]\nrun_timeout = \"5m\"\n"), "/x/mobius.toml", []fieldEdit{
			{displayKey: "outer.run_timeout", table: []string{"outer"}, leaf: "run_timeout", valueTOML: "\"2m\""},
		})
		if err == nil || !strings.Contains(err.Error(), "outer.run_timeout") || !strings.Contains(err.Error(), "mobius.toml") {
			t.Fatalf("expected array table refusal naming file and key, got: %v", err)
		}
	})
}

func TestInvalidRefusalsLeaveFileUntouchedAndHideSecrets(t *testing.T) {
	const secret = "top-secret-api-token-xyz"

	badCases := []struct {
		name     string
		initial  string
		ingester bool
		assign   []Assignment
		wantKind string
	}{
		{name: "read-only http_addr", assign: []Assignment{{Key: "outer.http_addr", Value: "0.0.0.0:9999"}}, wantKind: "invalid"},
		{name: "read-only db_path", assign: []Assignment{{Key: "outer.db_path", Value: "/tmp/x.db"}}, wantKind: "invalid"},
		{name: "read-only api_token", assign: []Assignment{{Key: "daemon.api_token", Value: secret}}, wantKind: "invalid"},
		{name: "read-only allowed_commands", assign: []Assignment{{Key: "ingester.github-issues.allowed_commands", Value: "sh"}}, wantKind: "invalid"},
		{name: "unknown key", assign: []Assignment{{Key: "foo.bar", Value: secret}}, wantKind: "invalid"},
		{name: "bad ingester name", assign: []Assignment{{Key: "ingester.BAD.enabled", Value: "false"}}, wantKind: "invalid"},
		{name: "path traversal ingester name", assign: []Assignment{{Key: "ingester.../evil.enabled", Value: "false"}}, wantKind: "invalid"},
		{name: "other ingester settings key", assign: []Assignment{{Key: "ingester.github-issues.settings.other", Value: "x"}}, wantKind: "invalid"},
		{name: "two files in one call", assign: []Assignment{{Key: "outer.grading_model", Value: "opus"}, {Key: "ingester.github-issues.enabled", Value: "false"}}, wantKind: "invalid"},
		{name: "two ingesters in one call", assign: []Assignment{{Key: "ingester.a.enabled", Value: "false"}, {Key: "ingester.b.enabled", Value: "false"}}, wantKind: "invalid"},
		{name: "duplicate key", assign: []Assignment{{Key: "outer.grading_model", Value: "haiku"}, {Key: "outer.grading_model", Value: "opus"}}, wantKind: "invalid"},
		{name: "empty assignments", assign: nil, wantKind: "invalid"},
		{name: "bad bool", assign: []Assignment{{Key: "outer.auto_signal_inner", Value: "yes"}}, wantKind: "invalid"},
		{name: "timeout too short", assign: []Assignment{{Key: "outer.run_timeout", Value: "9s"}}, wantKind: "invalid"},
		{name: "timeout too long", assign: []Assignment{{Key: "outer.run_timeout", Value: "31m"}}, wantKind: "invalid"},
		{name: "timeout bad syntax", assign: []Assignment{{Key: "outer.run_timeout", Value: "fast"}}, wantKind: "invalid"},
		{name: "max_runs zero", assign: []Assignment{{Key: "outer.max_runs_per_hour", Value: "0"}}, wantKind: "invalid"},
		{name: "max_runs negative", assign: []Assignment{{Key: "outer.max_runs_per_hour", Value: "-3"}}, wantKind: "invalid"},
		{name: "max_runs float", assign: []Assignment{{Key: "outer.max_runs_per_hour", Value: "2.5"}}, wantKind: "invalid"},
		{name: "max_runs underscore", assign: []Assignment{{Key: "outer.max_runs_per_hour", Value: "1_0"}}, wantKind: "invalid"},
		{name: "model starts with dash", assign: []Assignment{{Key: "outer.grading_model", Value: "-opus"}}, wantKind: "invalid"},
		{name: "model empty", assign: []Assignment{{Key: "outer.grading_model", Value: ""}}, wantKind: "invalid"},
		{name: "model whitespace", assign: []Assignment{{Key: "outer.grading_model", Value: "opus 4"}}, wantKind: "invalid"},
		{name: "ingester schedule too short", assign: []Assignment{{Key: "ingester.github-issues.schedule", Value: "59s"}}, wantKind: "invalid"},
		{name: "ingester model starts with dash", assign: []Assignment{{Key: "ingester.github-issues.model", Value: "--bad"}}, wantKind: "invalid"},
		{name: "repo missing slash", assign: []Assignment{{Key: "ingester.github-issues.settings.repos", Value: "justrepo"}}, wantKind: "invalid"},
		{name: "repo trailing comma", assign: []Assignment{{Key: "ingester.github-issues.settings.repos", Value: "a/b,"}}, wantKind: "invalid"},
		{name: "repo double slash", assign: []Assignment{{Key: "ingester.github-issues.settings.repos", Value: "a/b/c"}}, wantKind: "invalid"},
		{name: "repo dash owner", assign: []Assignment{{Key: "ingester.github-issues.settings.repos", Value: "-a/b"}}, wantKind: "invalid"},
		{name: "repo spaces only", assign: []Assignment{{Key: "ingester.github-issues.settings.repos", Value: "   "}}, wantKind: "invalid"},
		{name: "enable github-issues without repos", ingester: true, assign: []Assignment{{Key: "ingester.github-issues.enabled", Value: "true"}}, wantKind: "invalid"},
		{name: "unknown ingester", ingester: true, assign: []Assignment{{Key: "ingester.does-not-exist.schedule", Value: "5m"}}, wantKind: "invalid"},
		{name: "broken mobius toml hides secret", initial: "[daemon]\napi_token = \"" + secret + "\n", assign: []Assignment{{Key: "outer.grading_model", Value: "opus"}}, wantKind: "invalid"},
		{name: "unknown key in mobius toml hides secret", initial: "[daemon]\napi_token = \"" + secret + "\"\nunknown_field = \"" + secret + "\"\n", assign: []Assignment{{Key: "outer.grading_model", Value: "opus"}}, wantKind: "invalid"},
		{name: "bad arsenal hides secret", initial: "[arsenal." + secret + "]\nharness = \"nope\"\nmax_slots = 1\n", assign: []Assignment{{Key: "outer.grading_model", Value: "opus"}}, wantKind: "invalid"},
		{name: "broken ingester toml", ingester: true, initial: "enabled = [broken\n", assign: []Assignment{{Key: "ingester.github-issues.model", Value: "opus"}}, wantKind: "invalid"},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			p := mobiusPath(home)
			if tc.ingester {
				p = ingesterPath(home, "github-issues")
			}
			if tc.initial != "" {
				writeFileMode(t, p, tc.initial, 0o600)
			}
			err := Set(home, tc.assign, Options{})
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked secret: %v", err)
			}
			if got := ErrorKind(err); got != tc.wantKind {
				t.Fatalf("ErrorKind(%v) = %q, want %q", err, got, tc.wantKind)
			}
			if tc.initial != "" {
				if got := readFile(t, p); got != tc.initial {
					t.Fatalf("file was modified:\ngot:  %q\nwant: %q", got, tc.initial)
				}
			} else if _, statErr := os.Stat(p); !os.IsNotExist(statErr) {
				t.Fatalf("file should not have been created: %s", p)
			}
		})
	}
}

func TestSymlinkModeConcurrentChangeAndReadOnlyDir(t *testing.T) {
	t.Run("follows symlink and keeps mode", func(t *testing.T) {
		home := t.TempDir()
		realDir := t.TempDir()
		realFile := filepath.Join(realDir, "real-mobius.toml")
		writeFileMode(t, realFile, "[outer]\nrun_timeout = \"5m\"\n", 0o640)
		linkPath := mobiusPath(home)
		if err := os.MkdirAll(filepath.Dir(linkPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realFile, linkPath); err != nil {
			t.Fatal(err)
		}
		if err := Set(home, []Assignment{{Key: "outer.run_timeout", Value: "2m"}}, Options{}); err != nil {
			t.Fatal(err)
		}
		linfo, err := os.Lstat(linkPath)
		if err != nil {
			t.Fatal(err)
		}
		if linfo.Mode()&os.ModeSymlink == 0 {
			t.Fatal("symlink was replaced with a regular file")
		}
		rinfo, err := os.Stat(realFile)
		if err != nil {
			t.Fatal(err)
		}
		if rinfo.Mode().Perm() != 0o640 {
			t.Fatalf("mode = %o, want 0640", rinfo.Mode().Perm())
		}
		if got := readFile(t, realFile); got != "[outer]\nrun_timeout = \"2m\"\n" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("dangling symlink refused", func(t *testing.T) {
		home := t.TempDir()
		linkPath := mobiusPath(home)
		if err := os.MkdirAll(filepath.Dir(linkPath), 0o700); err != nil {
			t.Fatal(err)
		}
		missing := filepath.Join(t.TempDir(), "missing.toml")
		if err := os.Symlink(missing, linkPath); err != nil {
			t.Fatal(err)
		}
		if err := Set(home, []Assignment{{Key: "outer.run_timeout", Value: "2m"}}, Options{}); err == nil {
			t.Fatal("expected error for dangling symlink")
		}
		if _, err := os.Stat(missing); !os.IsNotExist(err) {
			t.Fatal("dangling symlink target should not have been created")
		}
	})

	t.Run("existing file changed meanwhile stops", func(t *testing.T) {
		home := t.TempDir()
		p := mobiusPath(home)
		writeFileMode(t, p, "[outer]\nrun_timeout = \"5m\"\n", 0o600)
		concurrent := "[outer]\nrun_timeout = \"10m\"\n"
		err := Set(home, []Assignment{{Key: "outer.run_timeout", Value: "2m"}}, Options{
			BeforeReplace: func(path string) {
				_ = os.WriteFile(path, []byte(concurrent), 0o600)
			},
		})
		if err == nil {
			t.Fatal("expected error when file changed meanwhile")
		}
		if ErrorKind(err) != "other" {
			t.Fatalf("kind = %q, want other (%v)", ErrorKind(err), err)
		}
		if got := readFile(t, p); got != concurrent {
			t.Fatalf("concurrent write was overwritten: %q", got)
		}
	})

	t.Run("missing file created meanwhile stops", func(t *testing.T) {
		home := t.TempDir()
		concurrent := "[outer]\nrun_timeout = \"10m\"\n"
		err := Set(home, []Assignment{{Key: "outer.run_timeout", Value: "2m"}}, Options{
			BeforeReplace: func(path string) {
				_ = os.MkdirAll(filepath.Dir(path), 0o700)
				_ = os.WriteFile(path, []byte(concurrent), 0o600)
			},
		})
		if err == nil {
			t.Fatal("expected error when file appeared meanwhile")
		}
		if got := readFile(t, mobiusPath(home)); got != concurrent {
			t.Fatalf("newly created file was overwritten: %q", got)
		}
	})

	t.Run("read-only folder leaves file untouched", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("permission test requires non-root unix")
		}
		home := t.TempDir()
		p := mobiusPath(home)
		initial := "[outer]\nrun_timeout = \"5m\"\n"
		writeFileMode(t, p, initial, 0o600)
		dir := filepath.Dir(p)
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		err := Set(home, []Assignment{{Key: "outer.run_timeout", Value: "2m"}}, Options{})
		if err == nil {
			t.Fatal("expected error for read-only folder")
		}
		if ErrorKind(err) != "other" {
			t.Fatalf("kind = %q, want other (%v)", ErrorKind(err), err)
		}
		if got := readFile(t, p); got != initial {
			t.Fatalf("file was modified: %q", got)
		}
	})
}

func TestDiffCheckRejectsUnexpectedChanges(t *testing.T) {
	oldBytes := []byte("[daemon]\napi_token = \"s3cret\"\n[outer]\nrun_timeout = \"5m\"\n")
	tampered := []byte("[daemon]\napi_token = \"changed\"\n[outer]\nrun_timeout = \"2m\"\n")
	parsed, err := parseAssignments([]Assignment{{Key: "outer.run_timeout", Value: "2m"}})
	if err != nil {
		t.Fatal(err)
	}
	err = validateMobius(mobiusPath(t.TempDir()), oldBytes, true, tampered, parsed)
	if err == nil {
		t.Fatal("expected diff check to reject unexpected daemon.api_token change")
	}
	if strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "changed") {
		t.Fatalf("diff error leaked value: %v", err)
	}
}

type fakeOuterAgent struct {
	models chan string
}

func (a *fakeOuterAgent) Run(_ context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
	a.models <- spec.Model
	return driver.ClaudeResult{}, nil
}

func TestRunningOuterServicePicksUpChanges(t *testing.T) {
	home := t.TempDir()
	cfgPath := mobiusPath(home)
	writeFileMode(t, cfgPath, "[outer]\nauto_signal_inner = false\nrun_timeout = \"5m\"\nmax_runs_per_hour = 5\ngrading_model = \"sonnet\"\n", 0o600)

	st, err := store.Open(filepath.Join(t.TempDir(), "outer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	agent := &fakeOuterAgent{models: make(chan string, 10)}
	tick := make(chan time.Time, 1)
	svc := outer.New(outer.Options{
		Store:        st,
		Agent:        agent,
		Home:         home,
		MobiusBinary: "mobius",
		SocketPath:   filepath.Join(t.TempDir(), "outer.sock"),
		Tick:         tick,
		Now:          func() time.Time { return time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC) },
		LoadConfig: func() (config.Config, error) {
			return config.LoadFile(cfgPath)
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer svc.Stop()

	before, err := svc.Settings()
	if err != nil {
		t.Fatal(err)
	}
	if before.General.AutoSignalInner || before.General.RunTimeout != "5m" || before.General.MaxRunsPerHour != 5 || before.General.GradingModel != "sonnet" {
		t.Fatalf("unexpected initial general settings: %+v", before.General)
	}
	if len(before.Ingesters) != 1 || before.Ingesters[0].Enabled {
		t.Fatalf("unexpected initial ingesters: %+v", before.Ingesters)
	}

	if err := Set(home, []Assignment{
		{Key: "outer.auto_signal_inner", Value: "true"},
		{Key: "outer.run_timeout", Value: "2m"},
		{Key: "outer.max_runs_per_hour", Value: "12"},
		{Key: "outer.grading_model", Value: "opus"},
	}, Options{}); err != nil {
		t.Fatal(err)
	}
	if err := Set(home, []Assignment{
		{Key: "ingester.github-issues.enabled", Value: "true"},
		{Key: "ingester.github-issues.schedule", Value: "5m"},
		{Key: "ingester.github-issues.model", Value: "haiku"},
		{Key: "ingester.github-issues.settings.repos", Value: "owner/repo"},
	}, Options{}); err != nil {
		t.Fatal(err)
	}

	after, err := svc.Settings()
	if err != nil {
		t.Fatal(err)
	}
	if !after.General.AutoSignalInner || after.General.RunTimeout != "2m" || after.General.MaxRunsPerHour != 12 || after.General.GradingModel != "opus" {
		t.Fatalf("service did not pick up mobius.toml change: %+v", after.General)
	}
	if len(after.Ingesters) != 1 || !after.Ingesters[0].Enabled || after.Ingesters[0].Schedule != "5m0s" || after.Ingesters[0].Model != "haiku" {
		t.Fatalf("service did not pick up ingester.toml change: %+v", after.Ingesters)
	}
	snap, err := svc.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.AutoSignalInner || len(snap.Ingesters) != 1 || !snap.Ingesters[0].Enabled {
		t.Fatalf("snapshot did not reflect changes: %+v", snap)
	}

	tick <- time.Now()
	select {
	case model := <-agent.models:
		if model != "haiku" {
			t.Fatalf("fake agent ran with model %q, want haiku", model)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("running service did not trigger newly enabled ingester on tick")
	}
}

func TestRepairInvalidIngesterFile(t *testing.T) {
	t.Run("enabling with empty repos can be repaired by adding repo", func(t *testing.T) {
		home := t.TempDir()
		p := ingesterPath(home, "github-issues")
		writeFileMode(t, p, "enabled = true\nschedule = \"5m\"\n[settings]\nrepos = []\n", 0o600)
		if err := Set(home, []Assignment{{Key: "ingester.github-issues.settings.repos", Value: "owner/repo"}}, Options{}); err != nil {
			t.Fatalf("expected repair to succeed, got: %v", err)
		}
		got := readFile(t, p)
		want := "enabled = true\nschedule = \"5m\"\n[settings]\nrepos = [\"owner/repo\"]\n"
		if got != want {
			t.Fatalf("got:\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("enabling with empty repos can be repaired by disabling", func(t *testing.T) {
		home := t.TempDir()
		p := ingesterPath(home, "github-issues")
		writeFileMode(t, p, "enabled = true\n[settings]\nrepos = []\n", 0o600)
		if err := Set(home, []Assignment{{Key: "ingester.github-issues.enabled", Value: "false"}}, Options{}); err != nil {
			t.Fatalf("expected repair to succeed, got: %v", err)
		}
		if got := readFile(t, p); got != "enabled = false\n[settings]\nrepos = []\n" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("invalid schedule can be repaired", func(t *testing.T) {
		home := t.TempDir()
		p := ingesterPath(home, "github-issues")
		writeFileMode(t, p, "enabled = false\nschedule = \"10s\"\n", 0o600)
		if err := Set(home, []Assignment{{Key: "ingester.github-issues.schedule", Value: "5m"}}, Options{}); err != nil {
			t.Fatalf("expected repair to succeed, got: %v", err)
		}
		if got := readFile(t, p); got != "enabled = false\nschedule = \"5m\"\n" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("enabled without allowed_commands can be repaired by disabling", func(t *testing.T) {
		home := t.TempDir()
		p := ingesterPath(home, "github-issues")
		writeFileMode(t, p, "enabled = true\nallowed_commands = []\n[settings]\nrepos = [\"owner/repo\"]\n", 0o600)
		if err := Set(home, []Assignment{{Key: "ingester.github-issues.enabled", Value: "false"}}, Options{}); err != nil {
			t.Fatalf("expected repair to succeed, got: %v", err)
		}
		if got := readFile(t, p); got != "enabled = false\nallowed_commands = []\n[settings]\nrepos = [\"owner/repo\"]\n" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("still refused when edit does not fix invalid file", func(t *testing.T) {
		home := t.TempDir()
		p := ingesterPath(home, "github-issues")
		initial := "enabled = true\n[settings]\nrepos = []\n"
		writeFileMode(t, p, initial, 0o600)
		err := Set(home, []Assignment{{Key: "ingester.github-issues.model", Value: "opus"}}, Options{})
		if err == nil {
			t.Fatal("expected refusal when new file is still invalid")
		}
		if ErrorKind(err) != "invalid" {
			t.Fatalf("kind = %q, want invalid (%v)", ErrorKind(err), err)
		}
		if got := readFile(t, p); got != initial {
			t.Fatalf("file was modified: %q", got)
		}
	})

	t.Run("still refused when old file has unknown field or broken TOML", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			initial string
		}{
			{name: "unknown field", initial: "enabled = true\nunknown = 1\n[settings]\nrepos = []\n"},
			{name: "broken syntax", initial: "enabled = [true\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				home := t.TempDir()
				p := ingesterPath(home, "github-issues")
				writeFileMode(t, p, tc.initial, 0o600)
				if err := Set(home, []Assignment{{Key: "ingester.github-issues.enabled", Value: "false"}}, Options{}); err == nil {
					t.Fatal("expected refusal for undecodable file")
				}
				if got := readFile(t, p); got != tc.initial {
					t.Fatalf("file was modified: %q", got)
				}
			})
		}
	})

	t.Run("diff check rejects unexpected change when repairing invalid file", func(t *testing.T) {
		home := t.TempDir()
		oldBytes := []byte("enabled = true\nschedule = \"10s\"\nmodel = \"sonnet\"\n[settings]\nrepos = []\n")
		tampered := []byte("enabled = true\nschedule = \"5m\"\nmodel = \"haiku\"\n[settings]\nrepos = [\"owner/repo\"]\n")
		parsed, err := parseAssignments([]Assignment{
			{Key: "ingester.github-issues.schedule", Value: "5m"},
			{Key: "ingester.github-issues.settings.repos", Value: "owner/repo"},
		})
		if err != nil {
			t.Fatal(err)
		}
		err = validateIngester(home, "github-issues", ingesterPath(home, "github-issues"), oldBytes, true, tampered, parsed)
		if err == nil {
			t.Fatal("expected diff check to reject unexpected model change")
		}
	})
}
