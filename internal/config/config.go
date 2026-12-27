package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/pelletier/go-toml/v2"
)

type Config struct {
	Daemon  DaemonConfig             `toml:"daemon"`
	Plate   PlateConfig              `toml:"plate"`
	Policy  PolicyConfig             `toml:"policy"`
	Arsenal map[string]ArsenalConfig `toml:"arsenal"`
}

type DaemonConfig struct {
	SocketPath      string `toml:"socket_path"`
	HTTPAddr        string `toml:"http_addr"`
	DBPath          string `toml:"db_path"`
	APIToken        string `toml:"api_token"`
	HookTimeoutMs   int    `toml:"hook_timeout_ms"`
	DebounceSeconds int    `toml:"debounce_seconds"`
	MaxWakesPerHour int    `toml:"max_wakes_per_hour"`
}

type PlateConfig struct {
	MaxConcurrentTasks int            `toml:"max_concurrent_tasks"`
	LowMagSteerPct     int            `toml:"low_mag_steer_pct"`
	SizeMinMagazinePct map[string]int `toml:"size_min_magazine_pct"`
}

type PolicyConfig struct {
	AutoPromoteKinds      []string `toml:"auto_promote_kinds"`
	AutoPromoteSeverities []string `toml:"auto_promote_severities"`
	AutoMergePR           bool     `toml:"auto_merge_pr"`
}

type ArsenalConfig struct {
	Harness                  string   `toml:"harness"`
	Model                    string   `toml:"model"`
	MaxSlots                 int      `toml:"max_slots"`
	ReserveFloorPct          int      `toml:"reserve_floor_pct"`
	CountInteractiveSessions bool     `toml:"count_interactive_sessions"`
	Tags                     []string `toml:"tags"`
	QuotaProbe               string   `toml:"quota_probe"`
	SoftBudgetTurns          int      `toml:"soft_budget_turns"`
}

func Default() Config {
	home, _ := os.UserHomeDir()
	base := filepath.Join(home, ".mobius")
	return Config{
		Daemon: DaemonConfig{
			SocketPath:      filepath.Join(base, "mobius.sock"),
			HTTPAddr:        "127.0.0.1:7744",
			DBPath:          filepath.Join(base, "mobius.db"),
			HookTimeoutMs:   50,
			DebounceSeconds: 15,
			MaxWakesPerHour: 30,
		},
		Plate: PlateConfig{
			MaxConcurrentTasks: 3,
			LowMagSteerPct:     15,
			SizeMinMagazinePct: map[string]int{"S": 10, "M": 25, "L": 45, "XL": 65},
		},
		Policy: PolicyConfig{
			AutoPromoteKinds:      []string{},
			AutoPromoteSeverities: []string{"critical"},
			AutoMergePR:           false,
		},
		Arsenal: map[string]ArsenalConfig{},
	}
}

func Parse(r io.Reader) (Config, error) {
	cfg := Default()
	dec := toml.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("decode config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func LoadFile(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer f.Close()
	return Parse(f)
}

func (c Config) Validate() error {
	if c.Daemon.HookTimeoutMs <= 0 || c.Daemon.HookTimeoutMs > 5000 {
		return errors.New("daemon.hook_timeout_ms must be between 1 and 5000")
	}
	if c.Plate.MaxConcurrentTasks <= 0 {
		return errors.New("plate.max_concurrent_tasks must be > 0")
	}
	if c.Plate.LowMagSteerPct < 0 || c.Plate.LowMagSteerPct >= 100 {
		return errors.New("plate.low_mag_steer_pct must be in [0,99]")
	}
	for name, a := range c.Arsenal {
		switch a.Harness {
		case "claude", "agy", "mock":
		default:
			return fmt.Errorf("arsenal.%s: unsupported harness %q", name, a.Harness)
		}
		if a.MaxSlots <= 0 {
			return fmt.Errorf("arsenal.%s: max_slots must be > 0", name)
		}
		if a.ReserveFloorPct < 0 || a.ReserveFloorPct >= 100 {
			return fmt.Errorf("arsenal.%s: reserve_floor_pct must be in [0,99]", name)
		}
	}
	return nil
}
