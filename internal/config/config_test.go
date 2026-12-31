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
	if !cfg.Policy.RequireTrustedSourceForAutoPromote {
		t.Fatal("expected default require_trusted_source_for_auto_promote true")
	}
	if cfg.Policy.ApprovalTTLHours != 24 {
		t.Fatalf("expected default approval_ttl_hours 24, got %d", cfg.Policy.ApprovalTTLHours)
	}
	if cfg.Policy.ApprovalReminderHours != 4 {
		t.Fatalf("expected default approval_reminder_hours 4, got %d", cfg.Policy.ApprovalReminderHours)
	}
	if cfg.Policy.ApprovalMaxReminders != 3 {
		t.Fatalf("expected default approval_max_reminders 3, got %d", cfg.Policy.ApprovalMaxReminders)
	}
	wantTrusted := []string{"pagerduty", "monitoring", "oncall"}
	if len(cfg.Triage.TrustedSources) != len(wantTrusted) {
		t.Fatalf("expected default trusted_sources %v, got %v", wantTrusted, cfg.Triage.TrustedSources)
	}
	for i, src := range wantTrusted {
		if cfg.Triage.TrustedSources[i] != src {
			t.Fatalf("expected trusted_sources[%d]=%q, got %q", i, src, cfg.Triage.TrustedSources[i])
		}
	}
	if cfg.Triage.MinSummaryLen != 5 {
		t.Fatalf("expected default min_summary_len 5, got %d", cfg.Triage.MinSummaryLen)
	}
	if cfg.Triage.DedupeSimilarityThreshold != 0.60 {
		t.Fatalf("expected default dedupe_similarity_threshold 0.60, got %v", cfg.Triage.DedupeSimilarityThreshold)
	}
}

func TestParseConfig_TriageAndApprovalOverrides(t *testing.T) {
	raw := `
[triage]
trusted_sources = ["pagerduty", "datadog"]
ignore_sources = ["noise-bot"]
ignore_authors = ["dependabot"]
min_summary_len = 10
dedupe_similarity_threshold = 0.75

[triage.source_tokens]
pagerduty = "pd-secret-token"

[policy]
require_trusted_source_for_auto_promote = false
approval_ttl_hours = 12
approval_reminder_hours = 2
approval_max_reminders = 5
`
	cfg, err := Parse(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("expected valid config, got err: %v", err)
	}
	if len(cfg.Triage.TrustedSources) != 2 || cfg.Triage.TrustedSources[1] != "datadog" {
		t.Fatalf("unexpected trusted_sources: %v", cfg.Triage.TrustedSources)
	}
	if len(cfg.Triage.IgnoreSources) != 1 || cfg.Triage.IgnoreSources[0] != "noise-bot" {
		t.Fatalf("unexpected ignore_sources: %v", cfg.Triage.IgnoreSources)
	}
	if len(cfg.Triage.IgnoreAuthors) != 1 || cfg.Triage.IgnoreAuthors[0] != "dependabot" {
		t.Fatalf("unexpected ignore_authors: %v", cfg.Triage.IgnoreAuthors)
	}
	if cfg.Triage.MinSummaryLen != 10 {
		t.Fatalf("expected min_summary_len 10, got %d", cfg.Triage.MinSummaryLen)
	}
	if cfg.Triage.DedupeSimilarityThreshold != 0.75 {
		t.Fatalf("expected dedupe_similarity_threshold 0.75, got %v", cfg.Triage.DedupeSimilarityThreshold)
	}
	if cfg.Triage.SourceTokens["pagerduty"] != "pd-secret-token" {
		t.Fatalf("expected source_tokens[pagerduty] loaded, got %q", cfg.Triage.SourceTokens["pagerduty"])
	}
	if cfg.Policy.RequireTrustedSourceForAutoPromote {
		t.Fatal("expected require_trusted_source_for_auto_promote false")
	}
	if cfg.Policy.ApprovalTTLHours != 12 || cfg.Policy.ApprovalReminderHours != 2 || cfg.Policy.ApprovalMaxReminders != 5 {
		t.Fatalf("unexpected approval policy settings: %+v", cfg.Policy)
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
		{
			name: "negative min_summary_len",
			raw:  "[triage]\nmin_summary_len = -1\n",
		},
		{
			name: "dedupe threshold below 0",
			raw:  "[triage]\ndedupe_similarity_threshold = -0.1\n",
		},
		{
			name: "dedupe threshold above 1",
			raw:  "[triage]\ndedupe_similarity_threshold = 1.1\n",
		},
		{
			name: "approval_ttl_hours zero",
			raw:  "[policy]\napproval_ttl_hours = 0\n",
		},
		{
			name: "approval_reminder_hours negative",
			raw:  "[policy]\napproval_reminder_hours = -1\n",
		},
		{
			name: "approval_max_reminders negative",
			raw:  "[policy]\napproval_max_reminders = -1\n",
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

func TestOuterDefaultsAndBounds(t *testing.T) {
	cfg, err := Parse(strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	o := cfg.Outer
	if o.AutoSignalInner || o.HTTPAddr != "127.0.0.1:7745" || !strings.HasSuffix(o.SocketPath, filepath.Join(".mobius", "outer.sock")) || !strings.HasSuffix(o.DBPath, filepath.Join(".mobius", "outer.db")) || o.RunTimeout != "5m" || o.MaxRunsPerHour != 30 || o.GradingModel != "sonnet" {
		t.Fatalf("defaults: %+v", o)
	}
	for _, v := range []string{"run_timeout = '9s'", "run_timeout = '30m1s'", "run_timeout = 'garbage'", "max_runs_per_hour = 0"} {
		if _, err := Parse(strings.NewReader("[outer]\n" + v)); err == nil {
			t.Errorf("accepted %s", v)
		}
	}
	for _, v := range []string{"10s", "30m"} {
		if _, err := Parse(strings.NewReader("[outer]\nrun_timeout='" + v + "'")); err != nil {
			t.Errorf("rejected %s: %v", v, err)
		}
	}
}
