package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseConfig_DefaultsAndValidation(t *testing.T) {
	raw := `
[daemon]
http_addr = "127.0.0.1:7744"

[plate]
max_concurrent_tasks = 3
low_mag_steer_pct = 15

[arsenal.claude_worker]
harness = "claude"
model = "sonnet"
max_slots = 2
reserve_floor_pct = 10
quota_probe = "builtin:claude"
`
	cfg, err := Parse(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("expected valid config, got err: %v", err)
	}
	if cfg.Plate.SizeMinMagazinePct["S"] != 10 ||
		cfg.Plate.SizeMinMagazinePct["M"] != 25 ||
		cfg.Plate.SizeMinMagazinePct["L"] != 45 ||
		cfg.Plate.SizeMinMagazinePct["XL"] != 65 {
		t.Fatalf("unexpected default size_min_magazine_pct: %+v", cfg.Plate.SizeMinMagazinePct)
	}
	if cfg.Daemon.HookTimeoutMs != 50 {
		t.Fatalf("expected default hook timeout 50ms, got %d", cfg.Daemon.HookTimeoutMs)
	}
	if cfg.Daemon.DebounceSeconds != 15 {
		t.Fatalf("expected default debounce_seconds 15, got %d", cfg.Daemon.DebounceSeconds)
	}
	if cfg.Daemon.MaxWakesPerHour != 30 {
		t.Fatalf("expected default max_wakes_per_hour 30, got %d", cfg.Daemon.MaxWakesPerHour)
	}
	if !strings.HasSuffix(cfg.Daemon.SocketPath, filepath.Join(".mobius", "mobius.sock")) {
		t.Fatalf("expected default socket path under ~/.mobius/mobius.sock, got %q", cfg.Daemon.SocketPath)
	}
	if !strings.HasSuffix(cfg.Daemon.DBPath, filepath.Join(".mobius", "mobius.db")) {
		t.Fatalf("expected default db path under ~/.mobius/mobius.db, got %q", cfg.Daemon.DBPath)
	}
	if len(cfg.Policy.AutoPromoteSeverities) != 1 || cfg.Policy.AutoPromoteSeverities[0] != "critical" {
		t.Fatalf("expected default auto_promote_severities [critical], got %v", cfg.Policy.AutoPromoteSeverities)
	}
	if cfg.Policy.AutoMergePR {
		t.Fatal("expected default auto_merge_pr false")
	}
}

func TestParseConfig_RejectsUnknownField(t *testing.T) {
	raw := `
[daemon]
bogus_key = true
`
	if _, err := Parse(strings.NewReader(raw)); err == nil {
		t.Fatal("expected error for unknown TOML key, got nil")
	}
}

func TestParseConfig_RejectsInvalidArsenal(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "unsupported harness",
			raw: `
[arsenal.bad]
harness = "unknown_harness"
max_slots = 1
`,
		},
		{
			name: "zero slots",
			raw: `
[arsenal.bad]
harness = "claude"
max_slots = 0
`,
		},
		{
			name: "reserve floor out of range",
			raw: `
[arsenal.bad]
harness = "agy"
max_slots = 1
reserve_floor_pct = 100
`,
		},
		{
			name: "negative reserve floor",
			raw: `
[arsenal.bad]
harness = "mock"
max_slots = 1
reserve_floor_pct = -1
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse(strings.NewReader(tc.raw)); err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
		})
	}
}

func TestParseConfig_ValidationBounds(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "hook timeout too low",
			raw:  "[daemon]\nhook_timeout_ms = 0\n",
		},
		{
			name: "hook timeout too high",
			raw:  "[daemon]\nhook_timeout_ms = 5001\n",
		},
		{
			name: "max_concurrent_tasks zero",
			raw:  "[plate]\nmax_concurrent_tasks = 0\n",
		},
		{
			name: "low_mag_steer_pct negative",
			raw:  "[plate]\nlow_mag_steer_pct = -1\n",
		},
		{
			name: "low_mag_steer_pct 100",
			raw:  "[plate]\nlow_mag_steer_pct = 100\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse(strings.NewReader(tc.raw)); err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
		})
	}
}

func TestLoadFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mobius.toml")
	content := `
[daemon]
http_addr = "127.0.0.1:8899"

[arsenal.mock_worker]
harness = "mock"
max_slots = 2
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile failed: %v", err)
	}
	if cfg.Daemon.HTTPAddr != "127.0.0.1:8899" {
		t.Fatalf("expected http_addr 127.0.0.1:8899, got %q", cfg.Daemon.HTTPAddr)
	}
}
