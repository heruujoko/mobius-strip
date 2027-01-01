package main

import (
	"fmt"
	"github.com/heruujoko/mobius-strip/internal/store"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestOuterConfigReloadAndHome(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".mobius", "mobius.toml")
	load := outerConfigLoader(path, home)
	cfg, err := load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Outer.DBPath != filepath.Join(home, ".mobius", "outer.db") {
		t.Fatal(cfg.Outer.DBPath)
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("[outer]\ngrading_model=\"opus\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err = load()
	if err != nil || cfg.Outer.GradingModel != "opus" {
		t.Fatalf("%+v %v", cfg.Outer, err)
	}
}

func TestOuterHTTPAccess(t *testing.T) {
	for _, tc := range []struct {
		addr, token string
		allowed     bool
	}{
		{"127.0.0.1:7745", "", true}, {"[::1]:7745", "", true}, {"localhost:7745", "", true},
		{":7745", "", false}, {"0.0.0.0:7745", "", false}, {"192.168.1.2:7745", "", false},
		{"example.com:7745", "", false}, {":7745", "secret", true},
	} {
		t.Run(tc.addr+tc.token, func(t *testing.T) {
			err := validateOuterHTTPAccess(tc.addr, tc.token)
			if (err == nil) != tc.allowed {
				t.Fatalf("error: %v", err)
			}
			if err != nil && (!strings.Contains(err.Error(), "outer.http_addr") || !strings.Contains(err.Error(), "daemon.api_token")) {
				t.Fatal(err)
			}
		})
	}
}

func TestProtectOuterDatabase(t *testing.T) {
	old := syscall.Umask(0022)
	defer syscall.Umask(old)
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprint(existing), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "private")
			path := filepath.Join(dir, "outer.db")
			if existing {
				if err := os.MkdirAll(dir, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, nil, 0644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path+"-wal", nil, 0644); err != nil {
					t.Fatal(err)
				}
			}
			if err := protectOuterDatabase(path); err != nil {
				t.Fatal(err)
			}
			st, err := store.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			for _, name := range []string{path, path + "-wal", path + "-shm"} {
				fi, err := os.Stat(name)
				if err != nil {
					t.Fatal(err)
				}
				if fi.Mode().Perm() != 0600 {
					t.Fatalf("%s: %o", name, fi.Mode().Perm())
				}
			}
			fi, err := os.Stat(dir)
			if err != nil {
				t.Fatal(err)
			}
			want := os.FileMode(0700)
			if existing {
				want = 0755
			}
			if fi.Mode().Perm() != want {
				t.Fatalf("directory: %o", fi.Mode().Perm())
			}
		})
	}
}

func TestProtectOuterDatabaseRejectsNonRegular(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, nil, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, dir} {
		if err := protectOuterDatabase(path); err == nil {
			t.Fatalf("accepted %s", path)
		}
	}
}

func TestOuterRequiredBinariesFollowsConfiguredHarness(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".mobius", "ingester"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".mobius", "ingester", "setting.toml"), []byte("harness = \"codex\"\nmodel = \"gpt-5.4\"\nschedule = \"15m\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".mobius", "ingester", "AGENTS.md"), []byte("## Sources\n- [x] [github](github.md)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".mobius", "ingester", "github.md"), []byte("---\nallowed_commands: [\"gh issue list\"]\n---\nbody\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	bins := outerRequiredBinaries(home)
	if !bins["codex"] || !bins["gh"] || bins["claude"] {
		t.Fatalf("unexpected required binaries: %v", bins)
	}
}
