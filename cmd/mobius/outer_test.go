package main

import (
	"os"
	"path/filepath"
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
	if err = os.WriteFile(path, []byte("[outer]\nmax_runs_per_hour=7\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err = load()
	if err != nil || cfg.Outer.MaxRunsPerHour != 7 {
		t.Fatalf("%+v %v", cfg.Outer, err)
	}
}
