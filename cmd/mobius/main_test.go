package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/heruujoko/mobius-strip/internal/config"
)

func TestLoadDaemonConfig(t *testing.T) {
	dir := t.TempDir()

	// Missing default file -> returns config.Default().
	missingPath := filepath.Join(dir, "does-not-exist.toml")
	cfg, err := loadDaemonConfig("", missingPath)
	if err != nil {
		t.Fatalf("expected nil error for missing default config, got %v", err)
	}
	def := config.Default()
	if cfg.Daemon.HTTPAddr != def.Daemon.HTTPAddr || cfg.Daemon.SocketPath != def.Daemon.SocketPath {
		t.Fatalf("expected default config, got %+v vs %+v", cfg.Daemon, def.Daemon)
	}

	// Valid default file -> loads it.
	validPath := filepath.Join(dir, "mobius.toml")
	content := "[daemon]\nhttp_addr = \"127.0.0.1:9999\"\napi_token = \"test-tok\"\n"
	if err := os.WriteFile(validPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadDaemonConfig("", validPath)
	if err != nil {
		t.Fatalf("expected valid config to load, got %v", err)
	}
	if loaded.Daemon.HTTPAddr != "127.0.0.1:9999" || loaded.Daemon.APIToken != "test-tok" {
		t.Fatalf("loaded config mismatch: %+v", loaded.Daemon)
	}

	// Unreadable parent directory (regular file in path -> ENOTDIR even as root/CI) -> non-nil error.
	regularFile := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(regularFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	badDefaultPath := filepath.Join(regularFile, "mobius.toml")
	if _, err := loadDaemonConfig("", badDefaultPath); err == nil {
		t.Fatalf("expected error for non-ENOENT stat failure on %s, got nil", badDefaultPath)
	}
}
