package config

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/pelletier/go-toml/v2"
)

type Config struct {
	Outer   OuterConfig              `toml:"outer"`
	Daemon  DaemonConfig             `toml:"daemon"`
	Plate   PlateConfig              `toml:"plate"`
	Triage  TriageConfig             `toml:"triage"`
	Policy  PolicyConfig             `toml:"policy"`
	Arsenal map[string]ArsenalConfig `toml:"arsenal"`
}

type OuterConfig struct {
	AutoSignalInner bool   `toml:"auto_signal_inner"`
	HTTPAddr        string `toml:"http_addr"`
	SocketPath      string `toml:"socket_path"`
	DBPath          string `toml:"db_path"`
	RunTimeout      string `toml:"run_timeout"`
	MaxRunsPerHour  int    `toml:"max_runs_per_hour"`
	GradingModel    string `toml:"grading_model"`
}

type TriageConfig struct {
	TrustedSources            []string          `toml:"trusted_sources"`
	SourceTokens              map[string]string `toml:"source_tokens"`
	IgnoreSources             []string          `toml:"ignore_sources"`
	IgnoreAuthors             []string          `toml:"ignore_authors"`
	MinSummaryLen             int               `toml:"min_summary_len"`
	DedupeSimilarityThreshold float64           `toml:"dedupe_similarity_threshold"`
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
	RequireTrustedSourceForAutoPromote bool     `toml:"require_trusted_source_for_auto_promote"`
	AutoPromoteKinds                   []string `toml:"auto_promote_kinds"`
	AutoPromoteSeverities              []string `toml:"auto_promote_severities"`
	AutoMergePR                        bool     `toml:"auto_merge_pr"`
	ApprovalTTLHours                   int      `toml:"approval_ttl_hours"`
	ApprovalReminderHours              int      `toml:"approval_reminder_hours"`
	ApprovalMaxReminders               int      `toml:"approval_max_reminders"`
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
		Outer: OuterConfig{HTTPAddr: "127.0.0.1:7745", SocketPath: filepath.Join(base, "outer.sock"), DBPath: filepath.Join(base, "outer.db"), RunTimeout: "5m", MaxRunsPerHour: 30, GradingModel: "sonnet"},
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
		Triage: TriageConfig{
			TrustedSources:            []string{"pagerduty", "monitoring", "oncall"},
			SourceTokens:              map[string]string{},
			IgnoreSources:             []string{},
			IgnoreAuthors:             []string{},
			MinSummaryLen:             5,
			DedupeSimilarityThreshold: 0.60,
		},
		Policy: PolicyConfig{
			RequireTrustedSourceForAutoPromote: true,
			AutoPromoteKinds:                   []string{},
			AutoPromoteSeverities:              []string{"critical"},
			AutoMergePR:                        false,
			ApprovalTTLHours:                   24,
			ApprovalReminderHours:              4,
			ApprovalMaxReminders:               3,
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
	timeout, err := time.ParseDuration(c.Outer.RunTimeout)
	if err != nil || timeout < 10*time.Second || timeout > 30*time.Minute {
		return errors.New("outer.run_timeout must be a duration between 10s and 30m; edit mobius.toml")
	}
	if c.Outer.MaxRunsPerHour < 1 {
		return errors.New("outer.max_runs_per_hour must be at least 1; edit mobius.toml")
	}
	if c.Daemon.HookTimeoutMs <= 0 || c.Daemon.HookTimeoutMs > 5000 {
		return errors.New("daemon.hook_timeout_ms must be between 1 and 5000")
	}
	if c.Plate.MaxConcurrentTasks <= 0 {
		return errors.New("plate.max_concurrent_tasks must be > 0")
	}
	if c.Plate.LowMagSteerPct < 0 || c.Plate.LowMagSteerPct >= 100 {
		return errors.New("plate.low_mag_steer_pct must be in [0,99]")
	}
	if c.Triage.MinSummaryLen < 0 {
		return errors.New("triage.min_summary_len must be >= 0")
	}
	if math.IsNaN(c.Triage.DedupeSimilarityThreshold) || c.Triage.DedupeSimilarityThreshold < 0 || c.Triage.DedupeSimilarityThreshold > 1 {
		return errors.New("triage.dedupe_similarity_threshold must be in [0,1]")
	}
	if c.Policy.ApprovalTTLHours <= 0 {
		return errors.New("policy.approval_ttl_hours must be > 0")
	}
	if c.Policy.ApprovalReminderHours < 0 {
		return errors.New("policy.approval_reminder_hours must be >= 0")
	}
	if c.Policy.ApprovalMaxReminders < 0 {
		return errors.New("policy.approval_max_reminders must be >= 0")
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
