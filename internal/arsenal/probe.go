package arsenal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/heruujoko/mobius-strip/internal/domain"
)

const (
	defaultCommandProbeTimeout = 5 * time.Second
	defaultLedgerWindow        = 5 * time.Hour
	defaultLedgerWindowLabel   = "5h"
)

// QuotaProbe retrieves or estimates an arsenal's remaining quota magazine.
type QuotaProbe interface {
	Probe(ctx context.Context) (domain.MagazineStatus, error)
}

// StaticProbe returns a fixed MagazineStatus (useful for tests and mock harnesses).
type StaticProbe struct {
	Status domain.MagazineStatus
	Err    error
}

func (p *StaticProbe) Probe(_ context.Context) (domain.MagazineStatus, error) {
	if p == nil {
		return domain.MagazineStatus{Confidence: domain.ConfidenceUnknown}, nil
	}
	return p.Status, p.Err
}

// CommandProbe executes a user-configured probe command with a strict timeout
// and parses a domain.MagazineStatus JSON object from stdout.
type CommandProbe struct {
	Command string
	Timeout time.Duration
}

func NewCommandProbe(command string, timeout time.Duration) *CommandProbe {
	if timeout <= 0 {
		timeout = defaultCommandProbeTimeout
	}
	return &CommandProbe{
		Command: strings.TrimSpace(command),
		Timeout: timeout,
	}
}

func (p *CommandProbe) Probe(ctx context.Context) (domain.MagazineStatus, error) {
	unknown := domain.MagazineStatus{
		Confidence: domain.ConfidenceUnknown,
		Source:     "cli_probe",
	}
	if p == nil || p.Command == "" {
		return unknown, errors.New("empty probe command")
	}

	timeout := p.Timeout
	if timeout <= 0 {
		timeout = defaultCommandProbeTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "sh", "-c", p.Command)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	// Discard stderr to avoid leaking sensitive CLI output or environment details.
	if err := cmd.Run(); err != nil {
		return unknown, fmt.Errorf("quota probe command failed: %w", err)
	}

	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 {
		return unknown, errors.New("quota probe produced empty stdout")
	}

	var status domain.MagazineStatus
	if err := json.Unmarshal(raw, &status); err != nil {
		return unknown, fmt.Errorf("parse quota probe JSON: %w", err)
	}
	status.RemainingPct = clampPct(status.RemainingPct)
	if status.Confidence == "" {
		status.Confidence = domain.ConfidenceMeasured
	}
	if status.Source == "" {
		status.Source = "cli_probe"
	}
	return status, nil
}

type burnEntry struct {
	at    time.Time
	turns int
}

// LedgerProbe estimates remaining quota from rolling local turn burn against SoftBudgetTurns.
type LedgerProbe struct {
	SoftBudgetTurns int
	Window          time.Duration
	WindowLabel     string

	mu      sync.Mutex
	nowFn   func() time.Time
	entries []burnEntry
}

func NewLedgerProbe(softBudgetTurns int, window time.Duration) *LedgerProbe {
	label := defaultLedgerWindowLabel
	if window <= 0 {
		window = defaultLedgerWindow
	} else {
		label = window.String()
	}
	return &LedgerProbe{
		SoftBudgetTurns: softBudgetTurns,
		Window:          window,
		WindowLabel:     label,
		nowFn:           func() time.Time { return time.Now().UTC() },
	}
}

func (p *LedgerProbe) SetNowFunc(fn func() time.Time) {
	if p == nil || fn == nil {
		return
	}
	p.mu.Lock()
	p.nowFn = fn
	p.mu.Unlock()
}

func (p *LedgerProbe) RecordTurns(turns int) {
	if p == nil || turns <= 0 {
		return
	}
	p.mu.Lock()
	now := p.nowLocked()
	p.entries = append(p.entries, burnEntry{at: now, turns: turns})
	p.pruneLocked(now)
	p.mu.Unlock()
}

func (p *LedgerProbe) Probe(_ context.Context) (domain.MagazineStatus, error) {
	if p == nil || p.SoftBudgetTurns <= 0 {
		return domain.MagazineStatus{
			RemainingPct: 100,
			Confidence:   domain.ConfidenceUnknown,
			Source:       "token_ledger",
		}, nil
	}

	p.mu.Lock()
	now := p.nowLocked()
	p.pruneLocked(now)
	burned := 0
	for _, e := range p.entries {
		burned += e.turns
	}
	budget := p.SoftBudgetTurns
	label := p.WindowLabel
	p.mu.Unlock()

	rem := clampPct(100 - (burned*100)/budget)
	return domain.MagazineStatus{
		RemainingPct: rem,
		Confidence:   domain.ConfidenceEstimated,
		Window:       label,
		Source:       "token_ledger",
	}, nil
}

func (p *LedgerProbe) nowLocked() time.Time {
	if p.nowFn != nil {
		return p.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (p *LedgerProbe) pruneLocked(now time.Time) {
	window := p.Window
	if window <= 0 {
		window = defaultLedgerWindow
	}
	cutoff := now.Add(-window)
	kept := p.entries[:0]
	for _, e := range p.entries {
		if !e.at.Before(cutoff) {
			kept = append(kept, e)
		}
	}
	p.entries = kept
}

// BuiltinCLIProbe implements the "builtin:<harness>" quota_probe specifier.
// Out of the box it uses the local rolling turn-burn LedgerProbe
// (ConfidenceEstimated, backed by soft_budget_turns), falling back to
// ConfidenceUnknown when soft_budget_turns == 0. Callers may also inject a
// harness-specific CLIProbe extension point to emit ConfidenceMeasured; to
// enable the measured tier from mobius.toml today, configure quota_probe with a
// shell command that prints a domain.MagazineStatus JSON object to stdout.
type BuiltinCLIProbe struct {
	Harness  string
	CLIProbe QuotaProbe
	Ledger   *LedgerProbe
}

// BuiltinProbe constructs a BuiltinCLIProbe backed by the local turn-burn
// ledger (estimated tier unless a CLIProbe is injected).
func BuiltinProbe(harness string, ledger *LedgerProbe) *BuiltinCLIProbe {
	return &BuiltinCLIProbe{
		Harness: harness,
		Ledger:  ledger,
	}
}

func (p *BuiltinCLIProbe) Probe(ctx context.Context) (domain.MagazineStatus, error) {
	if p == nil {
		return domain.MagazineStatus{RemainingPct: 100, Confidence: domain.ConfidenceUnknown}, nil
	}
	if p.CLIProbe != nil {
		if st, err := p.CLIProbe.Probe(ctx); err == nil && st.Confidence == domain.ConfidenceMeasured {
			st.RemainingPct = clampPct(st.RemainingPct)
			return st, nil
		}
	}
	if p.Ledger != nil && p.Ledger.SoftBudgetTurns > 0 {
		if st, err := p.Ledger.Probe(ctx); err == nil && st.Confidence != domain.ConfidenceUnknown {
			return st, nil
		}
	}
	return domain.MagazineStatus{
		RemainingPct: 100,
		Confidence:   domain.ConfidenceUnknown,
		Source:       "builtin:" + p.Harness,
	}, nil
}

func clampPct(v int) int {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}
