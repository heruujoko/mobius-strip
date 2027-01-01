package settings

import (
	"context"
	"os"
	"path/filepath"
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

func ingesterSettingPath(home string) string {
	return filepath.Join(home, ".mobius", "ingester", "setting.toml")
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
				{Key: "outer.grading_model", Value: "opus"},
			},
			check: func(t *testing.T, cfg config.Config, raw string) {
				if !cfg.Outer.AutoSignalInner || cfg.Outer.GradingModel != "opus" {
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
			assign:  []Assignment{{Key: "outer.grading_model", Value: "haiku"}},
			check: func(t *testing.T, cfg config.Config, raw string) {
				if cfg.Outer.GradingModel != "haiku" {
					t.Fatalf("grading_model = %q", cfg.Outer.GradingModel)
				}
			},
		},
		{
			name:    "commented file",
			initial: "# top comment\n# another comment\n",
			assign:  []Assignment{{Key: "outer.auto_signal_inner", Value: "true"}},
			check: func(t *testing.T, cfg config.Config, raw string) {
				if !cfg.Outer.AutoSignalInner {
					t.Fatalf("auto_signal_inner = %v", cfg.Outer.AutoSignalInner)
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
				if !cfg.Outer.AutoSignalInner || cfg.Outer.GradingModel != "claude-opus-4-6[1m]" {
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

func TestSetSharedIngesterKeysInVariousStates(t *testing.T) {
	cases := []struct {
		name    string
		missing bool
		initial string
		assign  []Assignment
		check   func(t *testing.T, home string, cfg ingester.Config, raw string)
	}{
		{
			name:    "absent ingester dir auto-seeds and preserves comments",
			missing: true,
			assign: []Assignment{
				{Key: "ingester.harness", Value: "codex"},
				{Key: "ingester.model", Value: "gpt-5.4"},
				{Key: "ingester.schedule", Value: "5m"},
			},
			check: func(t *testing.T, home string, cfg ingester.Config, raw string) {
				if cfg.Harness != "codex" || cfg.Model != "gpt-5.4" || cfg.Schedule != 5*time.Minute {
					t.Fatalf("unexpected ingester config: %+v", cfg)
				}
				if !strings.Contains(raw, `# "claude" | "codex" | "agy"`) {
					t.Fatalf("seeded comment lost:\n%s", raw)
				}
				if _, err := os.Stat(filepath.Join(home, ".mobius", "ingester", "AGENTS.md")); err != nil {
					t.Fatalf("expected auto-seeded AGENTS.md: %v", err)
				}
			},
		},
		{
			name:    "empty setting.toml in seeded dir",
			initial: "",
			assign:  []Assignment{{Key: "ingester.schedule", Value: "1m"}},
			check: func(t *testing.T, _ string, cfg ingester.Config, _ string) {
				if cfg.Schedule != time.Minute || cfg.Harness != "claude" || cfg.Model != "sonnet" {
					t.Fatalf("unexpected config: %+v", cfg)
				}
			},
		},
		{
			name:    "commented setting.toml preserves comments",
			initial: "# shared ingester config\nharness = \"claude\" # keep\n",
			assign:  []Assignment{{Key: "ingester.harness", Value: "agy"}, {Key: "ingester.model", Value: "gemini-2.5-pro"}},
			check: func(t *testing.T, _ string, cfg ingester.Config, raw string) {
				if cfg.Harness != "agy" || cfg.Model != "gemini-2.5-pro" {
					t.Fatalf("unexpected config: %+v", cfg)
				}
				if !strings.Contains(raw, "# shared ingester config\nharness = \"agy\" # keep\n") {
					t.Fatalf("comments lost:\n%s", raw)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			p := ingesterSettingPath(home)
			if !tc.missing {
				if err := ingester.EnsureSeeded(home); err != nil {
					t.Fatal(err)
				}
				writeFileMode(t, p, tc.initial, 0o600)
			}
			if err := Set(home, tc.assign, Options{}); err != nil {
				t.Fatalf("Set failed: %v", err)
			}
			raw := readFile(t, p)
			cfg, _, err := ingester.Load(home)
			if err != nil {
				t.Fatalf("ingester.Load failed: %v\n%s", err, raw)
			}
			tc.check(t, home, cfg, raw)
		})
	}
}

func TestTOMLLayoutsAndFormattingPreserved(t *testing.T) {
	t.Run("dotted keys edit and sibling insert", func(t *testing.T) {
		home := t.TempDir()
		p := mobiusPath(home)
		initial := "outer.grading_model = \"sonnet\" # keep\ndaemon.max_wakes_per_hour = 10\n"
		writeFileMode(t, p, initial, 0o600)
		err := Set(home, []Assignment{
			{Key: "outer.grading_model", Value: "opus"},
			{Key: "outer.auto_signal_inner", Value: "true"},
		}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		got := readFile(t, p)
		want := "outer.grading_model = \"opus\" # keep\nouter.auto_signal_inner = true\ndaemon.max_wakes_per_hour = 10\n"
		if got != want {
			t.Fatalf("got:\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("quoted keys preserved", func(t *testing.T) {
		home := t.TempDir()
		p := mobiusPath(home)
		initial := "[\"outer\"]\n\"grading_model\" = 'sonnet'\n'auto_signal_inner' = false\n"
		writeFileMode(t, p, initial, 0o600)
		err := Set(home, []Assignment{
			{Key: "outer.grading_model", Value: "opus"},
			{Key: "outer.auto_signal_inner", Value: "true"},
		}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		got := readFile(t, p)
		want := "[\"outer\"]\n\"grading_model\" = \"opus\"\n'auto_signal_inner' = true\n"
		if got != want {
			t.Fatalf("got:\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("CRLF line endings preserved", func(t *testing.T) {
		home := t.TempDir()
		p := mobiusPath(home)
		initial := "# crlf\r\n[outer]\r\ngrading_model = \"sonnet\"\r\n"
		writeFileMode(t, p, initial, 0o600)
		err := Set(home, []Assignment{
			{Key: "outer.grading_model", Value: "opus"},
			{Key: "outer.auto_signal_inner", Value: "true"},
		}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		got := readFile(t, p)
		want := "# crlf\r\n[outer]\r\ngrading_model = \"opus\"\r\nauto_signal_inner = true\r\n"
		if got != want {
			t.Fatalf("got:\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("no final newline preserved on edit and insert", func(t *testing.T) {
		home := t.TempDir()
		p := mobiusPath(home)
		initial := "[outer]\ngrading_model = \"sonnet\""
		writeFileMode(t, p, initial, 0o600)
		if err := Set(home, []Assignment{{Key: "outer.grading_model", Value: "haiku"}}, Options{}); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, p); got != "[outer]\ngrading_model = \"haiku\"" {
			t.Fatalf("got %q", got)
		}
		if err := Set(home, []Assignment{{Key: "outer.auto_signal_inner", Value: "true"}}, Options{}); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, p); got != "[outer]\ngrading_model = \"haiku\"\nauto_signal_inner = true" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("inline table refused with file and key", func(t *testing.T) {
		home := t.TempDir()
		p := mobiusPath(home)
		initial := "outer = { grading_model = \"sonnet\" }\n"
		writeFileMode(t, p, initial, 0o600)
		err := Set(home, []Assignment{{Key: "outer.grading_model", Value: "opus"}}, Options{})
		if err == nil || !strings.Contains(err.Error(), "outer.grading_model") || !strings.Contains(err.Error(), "mobius.toml") {
			t.Fatalf("expected refusal naming file and key, got: %v", err)
		}
		if got := readFile(t, p); got != initial {
			t.Fatalf("file was modified: %q", got)
		}
	})

	t.Run("array table refused directly by editor", func(t *testing.T) {
		_, err := editTOML([]byte("[[outer]]\ngrading_model = \"sonnet\"\n"), "/x/mobius.toml", []fieldEdit{
			{displayKey: "outer.grading_model", table: []string{"outer"}, leaf: "grading_model", valueTOML: "\"opus\""},
		})
		if err == nil || !strings.Contains(err.Error(), "outer.grading_model") || !strings.Contains(err.Error(), "mobius.toml") {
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
		{name: "legacy per-source enabled key", assign: []Assignment{{Key: "ingester.github.enabled", Value: "true"}}, wantKind: "invalid"},
		{name: "legacy per-source repos key", assign: []Assignment{{Key: "ingester.github-issues.settings.repos", Value: "a/b"}}, wantKind: "invalid"},
		{name: "legacy per-source schedule key", assign: []Assignment{{Key: "ingester.github.schedule", Value: "5m"}}, wantKind: "invalid"},
		{name: "unknown key", assign: []Assignment{{Key: "foo.bar", Value: secret}}, wantKind: "invalid"},
		{name: "two files in one call", assign: []Assignment{{Key: "outer.grading_model", Value: "opus"}, {Key: "ingester.harness", Value: "codex"}}, wantKind: "invalid"},
		{name: "duplicate key", assign: []Assignment{{Key: "ingester.harness", Value: "codex"}, {Key: "ingester.harness", Value: "agy"}}, wantKind: "invalid"},
		{name: "empty assignments", assign: nil, wantKind: "invalid"},
		{name: "bad bool", assign: []Assignment{{Key: "outer.auto_signal_inner", Value: "yes"}}, wantKind: "invalid"},
		{name: "bad harness", assign: []Assignment{{Key: "ingester.harness", Value: "unknown"}}, wantKind: "invalid"},
		{name: "model starts with dash", assign: []Assignment{{Key: "outer.grading_model", Value: "-opus"}}, wantKind: "invalid"},
		{name: "ingester model starts with dash", assign: []Assignment{{Key: "ingester.model", Value: "--bad"}}, wantKind: "invalid"},
		{name: "ingester schedule too short", assign: []Assignment{{Key: "ingester.schedule", Value: "59s"}}, wantKind: "invalid"},
		{name: "broken mobius toml hides secret", initial: "[daemon]\napi_token = \"" + secret + "\n", assign: []Assignment{{Key: "outer.grading_model", Value: "opus"}}, wantKind: "invalid"},
		{name: "unknown key in mobius toml hides secret", initial: "[daemon]\napi_token = \"" + secret + "\"\nunknown_field = \"" + secret + "\"\n", assign: []Assignment{{Key: "outer.grading_model", Value: "opus"}}, wantKind: "invalid"},
		{name: "bad arsenal hides secret", initial: "[arsenal." + secret + "]\nharness = \"nope\"\nmax_slots = 1\n", assign: []Assignment{{Key: "outer.grading_model", Value: "opus"}}, wantKind: "invalid"},
		{name: "broken ingester setting.toml", ingester: true, initial: "harness = [broken\n", assign: []Assignment{{Key: "ingester.model", Value: "opus"}}, wantKind: "invalid"},
		{name: "unknown field in setting.toml", ingester: true, initial: "harness = \"claude\"\nunknown = 1\n", assign: []Assignment{{Key: "ingester.model", Value: "opus"}}, wantKind: "invalid"},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			p := mobiusPath(home)
			if tc.ingester {
				p = ingesterSettingPath(home)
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
		writeFileMode(t, realFile, "[outer]\ngrading_model = \"sonnet\"\n", 0o640)
		linkPath := mobiusPath(home)
		if err := os.MkdirAll(filepath.Dir(linkPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realFile, linkPath); err != nil {
			t.Fatal(err)
		}
		if err := Set(home, []Assignment{{Key: "outer.grading_model", Value: "opus"}}, Options{}); err != nil {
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
		if got := readFile(t, realFile); got != "[outer]\ngrading_model = \"opus\"\n" {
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
		if err := Set(home, []Assignment{{Key: "outer.grading_model", Value: "opus"}}, Options{}); err == nil {
			t.Fatal("expected error for dangling symlink")
		}
		if _, err := os.Stat(missing); !os.IsNotExist(err) {
			t.Fatal("dangling symlink target should not have been created")
		}
	})

	t.Run("existing file changed meanwhile stops", func(t *testing.T) {
		home := t.TempDir()
		p := mobiusPath(home)
		writeFileMode(t, p, "[outer]\ngrading_model = \"sonnet\"\n", 0o600)
		concurrent := "[outer]\ngrading_model = \"haiku\"\n"
		err := Set(home, []Assignment{{Key: "outer.grading_model", Value: "opus"}}, Options{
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
		concurrent := "[outer]\ngrading_model = \"haiku\"\n"
		err := Set(home, []Assignment{{Key: "outer.grading_model", Value: "opus"}}, Options{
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
		initial := "[outer]\ngrading_model = \"sonnet\"\n"
		writeFileMode(t, p, initial, 0o600)
		dir := filepath.Dir(p)
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		err := Set(home, []Assignment{{Key: "outer.grading_model", Value: "opus"}}, Options{})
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

func TestDiffCheckAndRepairInvalidSetting(t *testing.T) {
	t.Run("mobius diff check rejects unexpected change", func(t *testing.T) {
		oldBytes := []byte("[daemon]\napi_token = \"s3cret\"\n[outer]\ngrading_model = \"sonnet\"\n")
		tampered := []byte("[daemon]\napi_token = \"changed\"\n[outer]\ngrading_model = \"opus\"\n")
		parsed, err := parseAssignments([]Assignment{{Key: "outer.grading_model", Value: "opus"}})
		if err != nil {
			t.Fatal(err)
		}
		err = validateMobius(mobiusPath(t.TempDir()), oldBytes, true, tampered, parsed)
		if err == nil || strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "changed") {
			t.Fatalf("unexpected diff check result: %v", err)
		}
	})

	t.Run("invalid schedule can be repaired", func(t *testing.T) {
		home := t.TempDir()
		if err := ingester.EnsureSeeded(home); err != nil {
			t.Fatal(err)
		}
		p := ingesterSettingPath(home)
		writeFileMode(t, p, "harness = \"claude\"\nmodel = \"sonnet\"\nschedule = \"10s\"\n", 0o600)
		if err := Set(home, []Assignment{{Key: "ingester.schedule", Value: "5m"}}, Options{}); err != nil {
			t.Fatalf("expected repair to succeed, got: %v", err)
		}
		if got := readFile(t, p); got != "harness = \"claude\"\nmodel = \"sonnet\"\nschedule = \"5m\"\n" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("ingester diff check rejects unexpected change", func(t *testing.T) {
		home := t.TempDir()
		oldBytes := []byte("harness = \"claude\"\nmodel = \"sonnet\"\nschedule = \"10s\"\n")
		tampered := []byte("harness = \"codex\"\nmodel = \"sonnet\"\nschedule = \"5m\"\n")
		parsed, err := parseAssignments([]Assignment{{Key: "ingester.schedule", Value: "5m"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := validateIngester(home, ingesterSettingPath(home), oldBytes, true, tampered, parsed); err == nil {
			t.Fatal("expected diff check to reject unexpected harness change")
		}
	})
}

type fakeOuterAgent struct {
	specs chan driver.SpawnSpec
}

func (a *fakeOuterAgent) Run(_ context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
	a.specs <- spec
	return driver.ClaudeResult{}, nil
}

func TestRunningOuterServicePicksUpChanges(t *testing.T) {
	home := t.TempDir()
	cfgPath := mobiusPath(home)
	writeFileMode(t, cfgPath, "[outer]\nauto_signal_inner = false\ngrading_model = \"sonnet\"\n", 0o600)

	st, err := store.Open(filepath.Join(t.TempDir(), "outer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	agent := &fakeOuterAgent{specs: make(chan driver.SpawnSpec, 10)}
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
	if before.General.AutoSignalInner || before.General.GradingModel != "sonnet" || before.Ingester.Harness != "claude" {
		t.Fatalf("unexpected initial settings: %+v", before)
	}
	if len(before.Ingesters) != 2 || before.Ingesters[0].Enabled || before.Ingesters[1].Enabled {
		t.Fatalf("unexpected initial ingesters: %+v", before.Ingesters)
	}

	if err := Set(home, []Assignment{
		{Key: "outer.auto_signal_inner", Value: "true"},
		{Key: "outer.grading_model", Value: "opus"},
	}, Options{}); err != nil {
		t.Fatal(err)
	}
	if err := Set(home, []Assignment{
		{Key: "ingester.harness", Value: "codex"},
		{Key: "ingester.model", Value: "gpt-5.4"},
		{Key: "ingester.schedule", Value: "5m"},
	}, Options{}); err != nil {
		t.Fatal(err)
	}
	// Enable github in AGENTS.md.
	agentsPath := filepath.Join(home, ".mobius", "ingester", "AGENTS.md")
	agentsBytes := strings.Replace(readFile(t, agentsPath), "- [ ] [github](github.md)", "- [x] [github](github.md)", 1)
	if err := os.WriteFile(agentsPath, []byte(agentsBytes), 0o600); err != nil {
		t.Fatal(err)
	}

	after, err := svc.Settings()
	if err != nil {
		t.Fatal(err)
	}
	if !after.General.AutoSignalInner || after.General.GradingModel != "opus" {
		t.Fatalf("service did not pick up mobius.toml change: %+v", after.General)
	}
	if after.Ingester.Harness != "codex" || after.Ingester.Model != "gpt-5.4" || after.Ingester.Schedule != "5m0s" {
		t.Fatalf("service did not pick up setting.toml change: %+v", after.Ingester)
	}

	tick <- time.Now()
	select {
	case spec := <-agent.specs:
		if spec.Harness != "codex" || spec.Model != "gpt-5.4" {
			t.Fatalf("fake agent ran with harness=%q model=%q, want codex/gpt-5.4", spec.Harness, spec.Model)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("running service did not trigger newly enabled ingester on tick")
	}
}
