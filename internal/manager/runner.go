package manager

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/driver"
	"github.com/heruujoko/mobius-strip/internal/engine"
)

const (
	defaultWakeTimeout       = 2 * time.Minute
	defaultRateLimitCooldown = 15 * time.Minute
)

// RunnerConfig configures the Outer and Inner Loop Manager execution runner.
type RunnerConfig struct {
	Engine         *engine.Engine
	OuterDriver    driver.HarnessDriver
	InnerDriver    driver.HarnessDriver
	OuterArsenalID string
	InnerArsenalID string
	OuterModel     string
	InnerModel     string
	SocketPath     string
	WorkDir        string
	WakeTimeout    time.Duration
	NowFunc        func() time.Time
}

// Runner wakes Outer and Inner Loop Manager harness processes on scheduled batches.
type Runner struct {
	engine         *engine.Engine
	outerDriver    driver.HarnessDriver
	innerDriver    driver.HarnessDriver
	outerArsenalID string
	innerArsenalID string
	outerModel     string
	innerModel     string
	socketPath     string
	workDir        string
	wakeTimeout    time.Duration
	nowFn          func() time.Time
}

func NewRunner(cfg RunnerConfig) *Runner {
	wakeTimeout := cfg.WakeTimeout
	if wakeTimeout <= 0 {
		wakeTimeout = defaultWakeTimeout
	}
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	outerModel := strings.TrimSpace(cfg.OuterModel)
	innerModel := strings.TrimSpace(cfg.InnerModel)
	socketPath := strings.TrimSpace(cfg.SocketPath)
	if cfg.Engine != nil {
		engCfg := cfg.Engine.Config()
		if outerModel == "" && cfg.OuterArsenalID != "" {
			if a, ok := engCfg.Arsenal[cfg.OuterArsenalID]; ok {
				outerModel = a.Model
			}
		}
		if innerModel == "" && cfg.InnerArsenalID != "" {
			if a, ok := engCfg.Arsenal[cfg.InnerArsenalID]; ok {
				innerModel = a.Model
			}
		}
		if socketPath == "" {
			socketPath = engCfg.Daemon.SocketPath
		}
	}

	return &Runner{
		engine:         cfg.Engine,
		outerDriver:    cfg.OuterDriver,
		innerDriver:    cfg.InnerDriver,
		outerArsenalID: strings.TrimSpace(cfg.OuterArsenalID),
		innerArsenalID: strings.TrimSpace(cfg.InnerArsenalID),
		outerModel:     outerModel,
		innerModel:     innerModel,
		socketPath:     socketPath,
		workDir:        strings.TrimSpace(cfg.WorkDir),
		wakeTimeout:    wakeTimeout,
		nowFn:          nowFn,
	}
}

func (r *Runner) HandleOuterWake(ctx context.Context, batch engine.WakeBatch) error {
	if r == nil || r.engine == nil {
		return errors.New("outer wake runner missing engine")
	}
	if r.outerDriver == nil {
		return errors.New("outer wake runner missing outer driver")
	}

	snap, err := BuildOuterSnapshot(ctx, r.engine.Store(), batch)
	if err != nil {
		return fmt.Errorf("build outer snapshot: %w", err)
	}
	prompt := BuildOuterPrompt(snap)
	return r.runManager(ctx, r.outerDriver, domain.SessionRoleOuterMgr, r.outerArsenalID, r.outerModel, prompt)
}

func (r *Runner) HandleInnerWake(ctx context.Context, batch engine.WakeBatch) error {
	if r == nil || r.engine == nil {
		return errors.New("inner wake runner missing engine")
	}
	if r.innerDriver == nil {
		return errors.New("inner wake runner missing inner driver")
	}

	snap, err := BuildInnerSnapshot(ctx, r.engine.Store(), r.engine.Registry(), batch)
	if err != nil {
		return fmt.Errorf("build inner snapshot: %w", err)
	}
	prompt := BuildInnerPrompt(snap)
	return r.runManager(ctx, r.innerDriver, domain.SessionRoleInnerMgr, r.innerArsenalID, r.innerModel, prompt)
}

func (r *Runner) runManager(
	ctx context.Context,
	drv driver.HarnessDriver,
	role domain.SessionRole,
	arsenalID string,
	model string,
	prompt string,
) error {
	wakeCtx, cancel := context.WithTimeout(ctx, r.wakeTimeout)
	defer cancel()

	spec := driver.SpawnSpec{
		Harness:    drv.Name(),
		Model:      model,
		Role:       role,
		ArsenalID:  arsenalID,
		WorkDir:    r.workDir,
		Prompt:     prompt,
		SocketPath: r.socketPath,
		Timeout:    r.wakeTimeout,
	}

	handle, err := drv.Spawn(wakeCtx, spec)
	if err != nil {
		return fmt.Errorf("spawn %s (%s): %w", role, drv.Name(), err)
	}

	res := handle.Wait(wakeCtx)
	if res.RateLimited {
		resetAt := r.now().Add(defaultRateLimitCooldown)
		if res.ResetAt != nil {
			resetAt = res.ResetAt.UTC()
		}
		if arsenalID != "" && r.engine.Registry() != nil {
			r.engine.Registry().MarkRateLimited(arsenalID, resetAt)
		}
		return fmt.Errorf("%s (%s) rate limited until %s", role, drv.Name(), resetAt.Format(time.RFC3339))
	}
	if res.Err != nil {
		return fmt.Errorf("%s (%s) failed (exit=%d): %w", role, drv.Name(), res.ExitCode, res.Err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("%s (%s) exited with code %d", role, drv.Name(), res.ExitCode)
	}
	return nil
}

func (r *Runner) now() time.Time {
	if r.nowFn != nil {
		return r.nowFn().UTC()
	}
	return time.Now().UTC()
}

// WireScheduler builds a LoopScheduler configured from DaemonConfig and connected
// to the Runner's Outer and Inner wake handlers.
func WireScheduler(cfg config.Config, eng *engine.Engine, runner *Runner) *engine.LoopScheduler {
	debounce := time.Duration(cfg.Daemon.DebounceSeconds) * time.Second
	if debounce < 0 {
		debounce = 0
	}
	return engine.NewLoopScheduler(engine.SchedulerConfig{
		Broker:          eng.Broker(),
		Store:           eng.Store(),
		Debounce:        debounce,
		MaxWakesPerHour: cfg.Daemon.MaxWakesPerHour,
		OuterHandler:    runner.HandleOuterWake,
		InnerHandler:    runner.HandleInnerWake,
	})
}
