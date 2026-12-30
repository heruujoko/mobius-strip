package main

import (
	"os"
	"path/filepath"
	"strings"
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
