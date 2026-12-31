package driver

import (
	"context"
	"fmt"
	"sync"

	"github.com/heruujoko/mobius-strip/internal/domain"
)

// MockDriver is a programmable deterministic HarnessDriver for 0-token tests and simulations.
type MockDriver struct {
	DriverName  string
	OnSpawn     func(ctx context.Context, spec SpawnSpec) RunResult
	OnResume    func(ctx context.Context, sessionID string, spec SpawnSpec) RunResult
	QuotaStatus domain.MagazineStatus
	QuotaErr    error

	mu        sync.Mutex
	seq       int
	spawned   []SpawnSpec
	resumed   []SpawnSpec
	cancelled []string
	active    map[string]context.CancelFunc
}

func NewMockDriver(name string) *MockDriver {
	if name == "" {
		name = "mock"
	}
	return &MockDriver{
		DriverName: name,
		active:     make(map[string]context.CancelFunc),
	}
}

func (m *MockDriver) Name() string {
	if m == nil || m.DriverName == "" {
		return "mock"
	}
	return m.DriverName
}

func (m *MockDriver) Spawn(ctx context.Context, spec SpawnSpec) (RunHandle, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.Lock()
	if m.active == nil {
		m.active = make(map[string]context.CancelFunc)
	}
	if spec.SessionID == "" {
		m.seq++
		spec.SessionID = fmt.Sprintf("%s_sess_%d", m.Name(), m.seq)
	}
	specCopy := cloneSpec(spec)
	m.spawned = append(m.spawned, specCopy)
	handler := m.OnSpawn
	m.mu.Unlock()

	return m.startRun(ctx, specCopy, func(runCtx context.Context) RunResult {
		if handler != nil {
			res := handler(runCtx, specCopy)
			if res.SessionID == "" {
				res.SessionID = specCopy.SessionID
			}
			return res
		}
		return RunResult{SessionID: specCopy.SessionID, ExitCode: 0}
	}), nil
}

func (m *MockDriver) Resume(ctx context.Context, sessionID string, spec SpawnSpec) (RunHandle, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.Lock()
	if m.active == nil {
		m.active = make(map[string]context.CancelFunc)
	}
	if sessionID == "" {
		sessionID = spec.SessionID
	}
	if sessionID == "" {
		m.seq++
		sessionID = fmt.Sprintf("%s_sess_%d", m.Name(), m.seq)
	}
	spec.SessionID = sessionID
	specCopy := cloneSpec(spec)
	m.resumed = append(m.resumed, specCopy)
	resumeHandler := m.OnResume
	spawnHandler := m.OnSpawn
	m.mu.Unlock()

	return m.startRun(ctx, specCopy, func(runCtx context.Context) RunResult {
		var res RunResult
		switch {
		case resumeHandler != nil:
			res = resumeHandler(runCtx, sessionID, specCopy)
		case spawnHandler != nil:
			res = spawnHandler(runCtx, specCopy)
		default:
			res = RunResult{SessionID: sessionID, ExitCode: 0}
		}
		if res.SessionID == "" {
			res.SessionID = sessionID
		}
		return res
	}), nil
}

func (m *MockDriver) Cancel(_ context.Context, sessionID string) error {
	m.mu.Lock()
	m.cancelled = append(m.cancelled, sessionID)
	cancelFn := m.active[sessionID]
	delete(m.active, sessionID)
	m.mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	return nil
}

func (m *MockDriver) ProbeQuota(_ context.Context) (domain.MagazineStatus, error) {
	m.mu.Lock()
	st := m.QuotaStatus
	err := m.QuotaErr
	m.mu.Unlock()

	if err != nil {
		return domain.MagazineStatus{Confidence: domain.ConfidenceUnknown, Source: "mock"}, err
	}
	if st.Confidence == "" {
		st.Confidence = domain.ConfidenceUnknown
		if st.RemainingPct == 0 {
			st.RemainingPct = 100
		}
	}
	if st.Source == "" {
		st.Source = "mock"
	}
	return st, nil
}

func (m *MockDriver) Spawned() []SpawnSpec {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]SpawnSpec, len(m.spawned))
	for i, s := range m.spawned {
		out[i] = cloneSpec(s)
	}
	return out
}

func (m *MockDriver) Resumed() []SpawnSpec {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]SpawnSpec, len(m.resumed))
	for i, s := range m.resumed {
		out[i] = cloneSpec(s)
	}
	return out
}

func (m *MockDriver) Cancelled() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.cancelled))
	copy(out, m.cancelled)
	return out
}

func (m *MockDriver) startRun(ctx context.Context, spec SpawnSpec, fn func(context.Context) RunResult) *mockRunHandle {
	var (
		runCtx context.Context
		cancel context.CancelFunc
	)
	if spec.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, spec.Timeout)
	} else {
		runCtx, cancel = context.WithCancel(ctx)
	}

	m.mu.Lock()
	m.active[spec.SessionID] = cancel
	m.mu.Unlock()

	handle := &mockRunHandle{
		driver:    m,
		sessionID: spec.SessionID,
		cancel:    cancel,
		done:      make(chan struct{}),
	}

	go func() {
		defer func() {
			cancel()
			m.mu.Lock()
			delete(m.active, spec.SessionID)
			m.mu.Unlock()
			close(handle.done)
		}()
		handle.result = fn(runCtx)
	}()

	return handle
}

type mockRunHandle struct {
	driver    *MockDriver
	sessionID string
	cancel    context.CancelFunc
	done      chan struct{}
	result    RunResult
}

func (h *mockRunHandle) SessionID() string {
	return h.sessionID
}

func (h *mockRunHandle) Wait(ctx context.Context) RunResult {
	select {
	case <-h.done:
		return h.result
	case <-ctx.Done():
		h.cancel()
		return RunResult{
			SessionID: h.sessionID,
			ExitCode:  -1,
			Err:       ctx.Err(),
		}
	}
}

func (h *mockRunHandle) Cancel() error {
	return h.driver.Cancel(context.Background(), h.sessionID)
}

func cloneSpec(s SpawnSpec) SpawnSpec {
	cp := s
	if s.Restricted != nil {
		r := *s.Restricted
		r.AllowedTools = append([]string(nil), s.Restricted.AllowedTools...)
		cp.Restricted = &r
	}
	if len(s.ExtraEnv) > 0 {
		cp.ExtraEnv = make([]string, len(s.ExtraEnv))
		copy(cp.ExtraEnv, s.ExtraEnv)
	}
	return cp
}
