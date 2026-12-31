package outer

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"github.com/pelletier/go-toml/v2"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/driver"
	"github.com/heruujoko/mobius-strip/internal/ingester"
	"github.com/heruujoko/mobius-strip/internal/store"
)

var (
	ErrBusy        = errors.New("ingester is busy; wait for its current run")
	ErrUnknown     = errors.New("unknown ingester; check its name")
	ErrDisabled    = errors.New("ingester is disabled or invalid; fix its settings")
	ErrHourlyLimit = errors.New("hourly run limit reached; wait or change max_runs_per_hour")
)

type Agent interface {
	Run(context.Context, driver.SpawnSpec) (driver.ClaudeResult, error)
}

// DriverAgent wraps a Claude harness driver and hides its potentially sensitive output.
type DriverAgent struct{ Driver driver.HarnessDriver }
type rateLimitError struct{ reset time.Time }
type safeError struct{ message string }

func (e safeError) Error() string { return e.message }

func (e rateLimitError) Error() string {
	return "Claude rate limit reached; retry after " + e.reset.UTC().Format(time.RFC3339)
}
func (a DriverAgent) Run(ctx context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
	if a.Driver == nil {
		return driver.ClaudeResult{}, safeError{"Claude driver unavailable; check the installation"}
	}
	h, err := a.Driver.Spawn(ctx, spec)
	if err != nil {
		return driver.ClaudeResult{}, safeError{"could not start Claude; check the installation"}
	}
	r := h.Wait(ctx)
	if r.RateLimited {
		reset := time.Now().Add(15 * time.Minute)
		if r.ResetAt != nil {
			reset = *r.ResetAt
		}
		return driver.ClaudeResult{}, rateLimitError{reset}
	}
	if ctx.Err() != nil {
		return driver.ClaudeResult{}, ctx.Err()
	}
	result, parseErr := driver.ParseClaudeResult(r.ResultLine)
	if parseErr == nil && result.IsError {
		text := strings.ToLower(result.Text)
		if strings.Contains(text, "login") || strings.Contains(text, "log in") || strings.Contains(text, "authentication") || strings.Contains(text, "api key") || strings.Contains(text, "api_key") {
			return driver.ClaudeResult{}, safeError{"Claude is not logged in; run claude and sign in"}
		}
		return driver.ClaudeResult{}, safeError{"Claude reported an error; retry the run"}
	}
	if r.Err != nil || r.ExitCode != 0 {
		return driver.ClaudeResult{}, safeError{"Claude run failed; check the installation and retry"}
	}
	if parseErr != nil {
		return driver.ClaudeResult{}, safeError{"Claude result missing; retry the run"}
	}

	return result, nil
}

type Options struct {
	Store         *store.Store
	Agent         Agent
	Home          string
	MobiusBinary  string
	SocketPath    string
	HTTPAddr      string
	DBPath        string
	APITokenSet   bool
	Logger        *slog.Logger
	LoadConfig    func() (config.Config, error)
	LoadIngesters func(string) ([]ingester.Ingester, error)
	LoadGrading   func(string) (string, bool, error)
	Now           func() time.Time
	Tick          <-chan time.Time
	WithTimeout   func(context.Context, time.Duration) (context.Context, context.CancelFunc)
}
type Service struct {
	opts      Options
	runs      *RunTable
	mu        sync.Mutex
	ctx       context.Context
	cancel    context.CancelFunc
	started   bool
	busy      map[string]bool
	states    map[string]string
	messages  map[string]string
	ingesters []ingester.Ingester
	cfg       config.Config
	loadErr   string
	reset     time.Time
	wg        sync.WaitGroup
	loopDone  chan struct{}
}

func New(o Options) *Service {
	if o.Agent == nil {
		o.Agent = DriverAgent{Driver: driver.NewClaudeDriver(driver.DriverOptions{})}
	}
	if o.LoadConfig == nil {
		o.LoadConfig = func() (config.Config, error) { return config.Default(), nil }
	}
	if o.LoadIngesters == nil {
		o.LoadIngesters = ingester.Load
	}
	if o.LoadGrading == nil {
		o.LoadGrading = ingester.LoadGrading
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.WithTimeout == nil {
		o.WithTimeout = context.WithTimeout
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Service{opts: o, runs: NewRunTable(), busy: map[string]bool{}, states: map[string]string{}, messages: map[string]string{}, loopDone: make(chan struct{})}
}
func (s *Service) ToolHandler() http.Handler {
	return NewToolHandler(s.runs, s.opts.Store, s.opts.Logger)
}
func (s *Service) Start(ctx context.Context) error {
	if s.opts.Store == nil {
		return errors.New("outer store missing; configure the store")
	}
	if ctx == nil {
		return errors.New("context missing; provide a context")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return errors.New("outer service already started")
	}
	if _, err := s.opts.Store.FailInterruptedRuns(ctx); err != nil {
		return fmt.Errorf("mark interrupted runs failed: %w", err)
	}
	s.ctx, s.cancel = context.WithCancel(ctx)
	s.started = true
	go s.loop()
	return nil
}
func (s *Service) loop() {
	defer close(s.loopDone)
	ch := s.opts.Tick
	var t *time.Ticker
	if ch == nil {
		t = time.NewTicker(time.Second)
		defer t.Stop()
		ch = t.C
	}
	for {
		select {
		case <-s.ctx.Done():
			s.mu.Lock()
			s.mu.Unlock()
			s.wg.Wait()
			return
		case _, ok := <-ch:
			if !ok {
				s.mu.Lock()
				s.cancel()
				s.mu.Unlock()
				s.wg.Wait()
				return
			}
			s.tick(s.ctx)
		}
	}
}
func (s *Service) Stop() {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return
	}
	s.cancel()
	done := s.loopDone
	s.mu.Unlock()
	<-done
}
func (s *Service) waitIdle() { s.wg.Wait() }
func cleanError(err error) string {
	if err == nil {
		return ""
	}
	v := strings.Join(strings.Fields(err.Error()), " ")
	return limitChars(v, 300)
}
func (s *Service) loadBasic() ([]ingester.Ingester, config.Config, error) {
	cfg, err := s.opts.LoadConfig()
	if err != nil {
		return nil, config.Config{}, configError(err)
	}
	if err = cfg.Validate(); err != nil {
		return nil, config.Config{}, validationError(err)
	}
	list, err := s.opts.LoadIngesters(s.opts.Home)
	if err != nil {
		return nil, cfg, errors.New("cannot load ingesters; check ingester files")
	}
	return list, cfg, nil
}
func (s *Service) load() ([]ingester.Ingester, config.Config, string, error) {
	list, cfg, err := s.loadBasic()
	if err != nil {
		return nil, cfg, "", err
	}
	rules, _, err := s.opts.LoadGrading(s.opts.Home)
	if err != nil {
		return list, cfg, "", errors.New("cannot load grading rules; fix grading.md")
	}
	return list, cfg, rules, nil
}
func (s *Service) refresh() ([]ingester.Ingester, config.Config, string, error) {
	list, cfg, rules, err := s.load()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.loadErr = cleanError(err)
		return nil, cfg, "", err
	}
	s.ingesters = list
	s.cfg = cfg
	s.loadErr = ""
	return list, cfg, rules, nil
}
func (s *Service) tick(ctx context.Context) {
	list, _, _, err := s.refresh()
	if err != nil {
		return
	}
	type dueIngester struct {
		ingester ingester.Ingester
		last     *domain.OuterRun
	}
	var due []dueIngester
	for _, in := range list {
		if !in.Enabled || in.Err != nil {
			continue
		}
		last, err := s.opts.Store.LastOuterRun(ctx, in.Name, "fetch")
		if err != nil {
			continue
		}
		if last == nil || !s.opts.Now().Before(last.StartedAt.Add(in.Schedule)) {
			lastRun, err := s.opts.Store.LastIngesterRun(ctx, in.Name)
			if err != nil {
				continue
			}
			due = append(due, dueIngester{ingester: in, last: lastRun})
		}
	}
	sort.SliceStable(due, func(i, j int) bool {
		if due[i].last == nil {
			return due[j].last != nil
		}
		if due[j].last == nil {
			return false
		}
		return due[i].last.StartedAt.Before(due[j].last.StartedAt)
	})
	for _, item := range due {
		_ = s.runNow(item.ingester.Name)
	}
}
func (s *Service) RunNow(name string) error { return s.runNow(name) }
func (s *Service) runNow(name string) error {
	list, cfg, rules, err := s.refresh()
	if err != nil {
		return fmt.Errorf("%w: %s", ErrDisabled, cleanError(err))
	}
	var found *ingester.Ingester
	for i := range list {
		if list[i].Name == name {
			found = &list[i]
			break
		}
	}
	if found == nil {
		return ErrUnknown
	}
	if found.Err != nil || !found.Enabled {
		return ErrDisabled
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started || s.ctx.Err() != nil {
		return errors.New("outer service is stopped; start it first")
	}
	if s.busy[name] {
		return ErrBusy
	}
	if s.opts.Now().Before(s.reset) {
		s.messages[name] = rateLimitError{s.reset}.Error()
		return errors.New(s.messages[name])
	}
	n, err := s.opts.Store.CountOuterRunsSince(s.ctx, s.opts.Now().Add(-time.Hour))
	if err != nil {
		return errors.New("cannot check run limit; check the store")
	}
	if n >= cfg.Outer.MaxRunsPerHour {
		s.messages[name] = ErrHourlyLimit.Error()
		return ErrHourlyLimit
	}
	// Choose and reserve under the same lock so ingesters share the hourly limit.
	kind := "fetch"
	var pending []domain.SignalIn
	last, e := s.opts.Store.LastIngesterRun(s.ctx, name)
	if e != nil {
		return errors.New("cannot check last run; check the store")
	}
	if last != nil && last.Kind == "fetch" {
		problems, e := s.opts.Store.ListProblems(s.ctx, name)
		if e != nil {
			return errors.New("cannot load ungraded problems; check the store")
		}
		for _, p := range problems {
			if !p.Grade.Valid() {
				pending = append(pending, p)
			}
		}
		if len(pending) > 0 {
			kind = "grade"
		}
	}
	run, err := s.reserveLocked(s.ctx, name, kind, cfg.Outer.MaxRunsPerHour)
	if err != nil {
		return err
	}
	s.busy[name] = true
	s.states[name] = "fetching"
	if kind == "grade" {
		s.states[name] = "grading"
	}
	s.messages[name] = ""
	s.wg.Add(1)
	go s.execute(*found, cfg, rules, run, pending)
	return nil
}
func (s *Service) reserveLocked(ctx context.Context, name, kind string, max int) (domain.OuterRun, error) {
	if s.opts.Now().Before(s.reset) {
		return domain.OuterRun{}, rateLimitError{s.reset}
	}
	n, err := s.opts.Store.CountOuterRunsSince(ctx, s.opts.Now().Add(-time.Hour))
	if err != nil {
		return domain.OuterRun{}, errors.New("cannot check run limit; check the store")
	}
	if n >= max {
		return domain.OuterRun{}, ErrHourlyLimit
	}
	var id [16]byte
	if _, err = rand.Read(id[:]); err != nil {
		return domain.OuterRun{}, errors.New("cannot create run ID; retry")
	}
	run := domain.OuterRun{ID: fmt.Sprintf("outer_%x", id), Ingester: name, Kind: kind, Status: "running", StartedAt: s.opts.Now().UTC()}
	if err = s.opts.Store.SaveOuterRun(ctx, run); err != nil {
		return domain.OuterRun{}, errors.New("cannot save run; check the store")
	}
	s.opts.Logger.Info("outer run started", "ingester", run.Ingester, "kind", run.Kind)
	return run, nil
}
func (s *Service) finish(run domain.OuterRun, found int, cost float64, err error) {
	now := s.opts.Now().UTC()
	run.FinishedAt = &now
	run.Found = found
	run.CostUSD = cost
	run.Status = "succeeded"
	if err != nil {
		run.Status = "failed"
		run.Error = cleanError(err)
	}
	if e := s.opts.Store.SaveOuterRun(context.Background(), run); e != nil {
		s.opts.Logger.Error("cannot save outer run; check the store")
	}
	s.opts.Logger.Info("outer run finished", "ingester", run.Ingester, "kind", run.Kind, "status", run.Status, "found", run.Found, "cost_usd", run.CostUSD, "duration", now.Sub(run.StartedAt), "error", run.Error)
	if err != nil {
		s.mu.Lock()
		var rate rateLimitError
		if errors.As(err, &rate) && rate.reset.After(s.reset) {
			s.reset = rate.reset
		}
		s.messages[run.Ingester] = cleanError(err)
		s.mu.Unlock()
	}
}
func (s *Service) execute(in ingester.Ingester, cfg config.Config, rules string, run domain.OuterRun, pending []domain.SignalIn) {
	defer s.wg.Done()
	defer func() { s.mu.Lock(); delete(s.busy, in.Name); delete(s.states, in.Name); s.mu.Unlock() }()
	timeout, _ := time.ParseDuration(cfg.Outer.RunTimeout)
	ctx, cancel := s.opts.WithTimeout(s.ctx, timeout)
	if run.Kind == "grade" {
		found, cost, err := s.gradeBatch(ctx, pending[:min(20, len(pending))], rules, cfg.Outer.GradingModel, run.ID)
		if ctx.Err() != nil {
			err = safeAgentError(ctx, err)
		}
		cancel()
		s.finish(run, found, cost, err)
		return
	}
	found, cost, err := s.fetch(ctx, in, run)
	if ctx.Err() != nil {
		err = safeAgentError(ctx, err)
	}
	cancel()
	s.finish(run, found, cost, err)
	if s.ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	s.states[in.Name] = "grading"
	s.mu.Unlock()
	s.grade(s.ctx, in, cfg, rules)
}

type Board struct {
	AutoSignalInner bool             `json:"auto_signal_inner"`
	Error           string           `json:"error"`
	Columns         []Column         `json:"columns"`
	Ingesters       []IngesterStatus `json:"ingesters"`
}
type Column struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Cards []Card `json:"cards"`
}
type Card struct {
	ID          string       `json:"id"`
	Grade       domain.Grade `json:"grade"`
	GradeReason string       `json:"grade_reason"`
	Title       string       `json:"title"`
	Body        string       `json:"body"`
	SourceRef   string       `json:"source_ref"`
	URL         string       `json:"url"`
	Author      string       `json:"author"`
	Ingester    string       `json:"ingester"`
	UpdatedAt   time.Time    `json:"updated_at"`
}
type IngesterStatus struct {
	Name    string     `json:"name"`
	Enabled bool       `json:"enabled"`
	State   string     `json:"state"`
	NextRun *time.Time `json:"next_run"`
	LastRun *LastRun   `json:"last_run"`
	Error   string     `json:"error"`
}
type LastRun struct {
	Status     string     `json:"status"`
	Found      int        `json:"found"`
	CostUSD    float64    `json:"cost_usd"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Error      string     `json:"error"`
}

func (s *Service) Snapshot(ctx context.Context) (Board, error) {
	_, _, _, _ = s.refresh()
	s.mu.Lock()
	list := append([]ingester.Ingester(nil), s.ingesters...)
	cfg := s.cfg
	loadErr := s.loadErr
	states := map[string]string{}
	messages := map[string]string{}
	for k, v := range s.states {
		states[k] = v
	}
	for k, v := range s.messages {
		messages[k] = v
	}
	s.mu.Unlock()
	b := Board{AutoSignalInner: cfg.Outer.AutoSignalInner, Error: loadErr, Columns: []Column{}, Ingesters: []IngesterStatus{}}
	for _, x := range [][2]string{{"outer", "Outer"}, {"todo", "TODO"}, {"in_progress", "In progress"}, {"in_review", "In review"}, {"ready", "Ready"}, {"done", "Done"}} {
		b.Columns = append(b.Columns, Column{ID: x[0], Title: x[1], Cards: []Card{}})
	}
	problems, err := s.opts.Store.ListProblems(ctx, "")
	if err != nil {
		return b, fmt.Errorf("load board problems: %w", err)
	}
	for _, p := range problems {
		updated := p.ReceivedAt
		if revisionTime, parseErr := time.Parse(time.RFC3339Nano, p.Revision); parseErr == nil {
			updated = revisionTime
		}
		b.Columns[0].Cards = append(b.Columns[0].Cards, Card{p.ID, p.Grade, p.GradeReason, p.Summary, p.Body, p.SourceRef, p.URL, p.Author, p.Ingester, updated})
	}
	sort.SliceStable(b.Columns[0].Cards, func(i, j int) bool {
		a, c := b.Columns[0].Cards[i].Grade, b.Columns[0].Cards[j].Grade
		if a == c {
			return b.Columns[0].Cards[i].UpdatedAt.After(b.Columns[0].Cards[j].UpdatedAt)
		}
		if a == "" {
			return false
		}
		if c == "" {
			return true
		}
		return a < c
	})
	for _, in := range list {
		item := IngesterStatus{Name: in.Name, Enabled: in.Enabled, State: "waiting", Error: messages[in.Name]}
		if item.Error != "" && !strings.Contains(item.Error, "commands failed; some problems may be missing") {
			item.State = "failed"
		}
		if v := states[in.Name]; v != "" {
			item.State = v
		}
		if in.Err != nil {
			item.State = "failed"
			item.Error = cleanError(in.Err)
		}
		if loadErr != "" {
			item.State = "failed"
			item.Error = loadErr
		}
		last, e := s.opts.Store.LastOuterRun(ctx, in.Name, "fetch")
		if e != nil {
			return b, e
		}
		if last != nil {
			next := last.StartedAt.Add(in.Schedule)
			item.NextRun = &next
			cost, costErr := s.opts.Store.OuterGradeCostSince(ctx, in.Name, last.StartedAt)
			if costErr != nil {
				return b, costErr
			}
			item.LastRun = &LastRun{last.Status, last.Found, last.CostUSD + cost, last.FinishedAt, last.Error}
			if last.Status == "failed" && item.State == "waiting" {
				item.State = "failed"
				if item.Error == "" {
					item.Error = last.Error
				}
			}
		}
		if !in.Enabled && in.Err == nil && states[in.Name] == "" {
			item.State = "disabled"
			item.NextRun = nil
		}
		b.Ingesters = append(b.Ingesters, item)
	}
	return b, nil
}

// validationError avoids leaking the dynamic arsenal name or harness value.
func validationError(err error) error {
	if strings.HasPrefix(err.Error(), "arsenal.") {
		return errors.New("invalid arsenal configuration; fix mobius.toml")
	}
	return err
}
func configError(err error) error {
	var strict *toml.StrictMissingError
	if errors.As(err, &strict) && len(strict.Errors) > 0 {
		e := strict.Errors[0]
		line, _ := e.Position()
		name := strings.Join(e.Key(), ".")
		return fmt.Errorf("unknown setting %q on line %d; fix mobius.toml", limitChars(name, 100), line)
	}
	var decode *toml.DecodeError
	if errors.As(err, &decode) {
		line, _ := decode.Position()
		return fmt.Errorf("invalid TOML on line %d; fix mobius.toml", line)
	}
	return validationError(err)
}
