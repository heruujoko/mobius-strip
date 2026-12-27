package driver

import (
	"context"
	"errors"
	"strings"

	"github.com/heruujoko/mobius-strip/internal/domain"
)

// AgyDriver executes headless Antigravity (`agy`) CLI invocations.
type AgyDriver struct {
	runner *execRunner
}

func NewAgyDriver(opts DriverOptions) *AgyDriver {
	if strings.TrimSpace(opts.Binary) == "" {
		opts.Binary = "agy"
	}
	return &AgyDriver{
		runner: newExecRunner("agy", opts),
	}
}

func (d *AgyDriver) Name() string { return "agy" }

func (d *AgyDriver) Spawn(ctx context.Context, spec SpawnSpec) (RunHandle, error) {
	args := []string{"-p", spec.Prompt}
	if model := strings.TrimSpace(spec.Model); model != "" {
		args = append(args, "--model", model)
	}
	return d.runner.launch(ctx, spec, args, nil)
}

func (d *AgyDriver) Resume(ctx context.Context, sessionID string, spec SpawnSpec) (RunHandle, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		sessionID = strings.TrimSpace(spec.SessionID)
	}
	if sessionID == "" {
		return nil, errors.New("agy resume requires non-empty sessionID")
	}
	spec.SessionID = sessionID
	args := []string{"-p", spec.Prompt}
	if model := strings.TrimSpace(spec.Model); model != "" {
		args = append(args, "--model", model)
	}
	return d.runner.launch(ctx, spec, args, []string{"MOBIUS_RESUME_SESSION=" + sessionID})
}

func (d *AgyDriver) Cancel(ctx context.Context, sessionID string) error {
	return d.runner.cancel(ctx, sessionID)
}

func (d *AgyDriver) ProbeQuota(ctx context.Context) (domain.MagazineStatus, error) {
	return d.runner.probeQuota(ctx)
}
