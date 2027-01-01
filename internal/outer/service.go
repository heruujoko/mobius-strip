package outer

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/driver"
	"github.com/heruujoko/mobius-strip/internal/ingester"
	"github.com/heruujoko/mobius-strip/internal/store"
	"github.com/pelletier/go-toml/v2"
)

var (
	ErrBusy     = errors.New("ingester is busy; wait for its current run")
	ErrUnknown  = errors.New("unknown ingester; check its name")
	ErrDisabled = errors.New("ingester is disabled or invalid; fix its settings")
)

type Agent interface {
	Run(context.Context, driver.SpawnSpec) (driver.ClaudeResult, error)
}

// DriverAgent wraps a harness driver (claude, codex, or agy) and hides its
// potentially sensitive output behind safe errors.
type DriverAgent struct{ Driver driver.HarnessDriver }

type rateLimitError struct {
	reset   time.Time
	harness string
}

type safeError struct{ message string }

func (e safeError) Error() string { return e.message }

func (e rateLimitError) Error() string {
	return harnessDisplayName(e.harness) + " rate limit reached; retry after " + e.reset.UTC().Format(time.RFC3339)
}

func (a DriverAgent) Run(ctx context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
	harness := strings.TrimSpace(spec.Harness)
	if a.Driver != nil && harness == "" {
		harness = a.Driver.Name()
	}
	if harness == "" {
		harness = "claude"
	}
	display := harnessDisplayName(harness)
	if a.Driver == nil {
		return driver.ClaudeResult{}, safeError{display + " driver unavailable; check the installation"}
	}
	h, err := a.Driver.Spawn(ctx, spec)
	if err != nil {
		return driver.ClaudeResult{}, safeError{"could not start " + display + "; check the installation"}
	}
	r := h.Wait(ctx)
	if r.RateLimited {
		reset := time.Now().Add(15 * time.Minute)
		if r.ResetAt != nil {
			reset = *r.ResetAt
		}
		return driver.ClaudeResult{}, rateLimitError{reset: reset, harness: harness}
	}
	if ctx.Err() != nil {
		return driver.ClaudeResult{}, ctx.Err()
	}

	var (
		result   driver.ClaudeResult
		parseErr error
	)
	switch strings.ToLower(harness) {
	case "codex":
		result, parseErr = driver.ParseCodexResult(r.ResultLine, r.Output)
	case "agy":
		result, parseErr = driver.ParseAgyResult(r.Output)
	default:
		result, parseErr = driver.ParseClaudeResult(r.ResultLine)
	}

	if parseErr == nil && result.IsError {
		text := strings.ToLower(result.Text)
		if strings.Contains(text, "login") || strings.Contains(text, "log in") || strings.Contains(text, "authentication") || strings.Contains(text, "api key") || strings.Contains(text, "api_key") || strings.Contains(text, "unauthorized") {
			return driver.ClaudeResult{}, safeError{fmt.Sprintf("%s is not logged in; run %s and sign in", display, strings.ToLower(harness))}
		}
		return driver.ClaudeResult{}, safeError{display + " reported an error; retry the run"}
	}
	if r.Err != nil || r.ExitCode != 0 {
		return driver.ClaudeResult{}, safeError{display + " run failed; check the installation and retry"}
	}
	if parseErr != nil {
		return driver.ClaudeResult{}, safeError{display + " result missing; retry the run"}
	}

	return result, nil
}

type Options struct {
	Store         *store.Store
	Agent         Agent
	Agents        map[string]Agent
	Home          string
	MobiusBinary  string
	SocketPath    string
	HTTPAddr      string
	DBPath        string
	APITokenSet   bool
	Logger        *slog.Logger
	LoadConfig    func() (config.Config, error)
	LoadIngesters func(string) (ingester.Config, []ingester.Ingester, error)
	LoadGrading   func(string) (string, bool, error)
	Now           func() time.Time
	Tick          <-chan time.Time
}

type workKind int

const (
	workIngester workKind = iota
	workRepopulate
)

type workItem struct {
	kind workKind
	name string
}

type Service struct {
	opts          Options
	defaultAgents map[string]Agent
	runs          *RunTable

	mu        sync.Mutex
	ctx       context.Context
	cancel    context.CancelFunc
	started   bool
	active    string
	queue     []workItem
	queued    map[string]bool
	states    map[string]string
	messages  map[string]string
	ingCfg    ingester.Config
	ingesters []ingester.Ingester
	cfg       config.Config
	loadErr   string
	reset     time.Time

	repopulateQueued     bool
	repopulateRunning    bool
	repopulateLastMoved  int
	repopulateLastErr    string
	repopulateFinishedAt *time.Time

	notify     chan struct{}
	wg         sync.WaitGroup
	loopDone   chan struct{}
	workerDone chan struct{}
}

func New(o Options) *Service {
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
	if o.Logger == nil {
		o.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	defaults := map[string]Agent{
		"claude": DriverAgent{Driver: driver.NewClaudeDriver(driver.DriverOptions{})},
		"codex":  DriverAgent{Driver: driver.NewCodexDriver(driver.DriverOptions{})},
		"agy":    DriverAgent{Driver: driver.NewAgyDriver(driver.DriverOptions{})},
	}
	return &Service{
		opts:          o,
		defaultAgents: defaults,
		runs:          NewRunTable(),
		queued:        map[string]bool{},
		states:        map[string]string{},
		messages:      map[string]string{},
		notify:        make(chan struct{}, 1),
		loopDone:      make(chan struct{}),
		workerDone:    make(chan struct{}),
	}
}

func (s *Service) agentFor(harness string) Agent {
	h := strings.ToLower(strings.TrimSpace(harness))
	if h == "" {
		h = "claude"
	}
	if s.opts.Agents != nil {
		if a, ok := s.opts.Agents[h]; ok && a != nil {
			return a
		}
	}
	if s.opts.Agent != nil {
		return s.opts.Agent
	}
	if a, ok := s.defaultAgents[h]; ok {
		return a
	}
	return s.defaultAgents["claude"]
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
	go s.worker()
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
			<-s.workerDone
			s.wg.Wait()
			return
		case _, ok := <-ch:
			if !ok {
				s.mu.Lock()
				s.cancel()
				s.mu.Unlock()
				<-s.workerDone
				s.wg.Wait()
				return
			}
			s.tick(s.ctx)
		}
	}
}

func (s *Service) worker() {
	defer close(s.workerDone)
	for {
		s.mu.Lock()
		if s.ctx.Err() != nil {
			s.drainQueueLocked()
			s.mu.Unlock()
			return
		}
		if len(s.queue) == 0 {
			s.mu.Unlock()
			select {
			case <-s.ctx.Done():
				s.mu.Lock()
				s.drainQueueLocked()
				s.mu.Unlock()
				return
			case <-s.notify:
				continue
			}
		}
		item := s.queue[0]
		s.queue = s.queue[1:]
		if item.kind == workRepopulate {
			s.repopulateQueued = false
			s.repopulateRunning = true
			s.repopulateLastErr = ""
			s.mu.Unlock()

			moved, repErr := s.runRepopulate(item.name)

			s.mu.Lock()
			s.repopulateRunning = false
			now := s.opts.Now().UTC()
			s.repopulateFinishedAt = &now
			if repErr != nil {
				s.repopulateLastErr = cleanError(repErr)
				var rate rateLimitError
				if errors.As(repErr, &rate) && rate.reset.After(s.reset) {
					s.reset = rate.reset
				}
			} else {
				s.repopulateLastMoved = moved
				s.repopulateLastErr = ""
			}
			s.mu.Unlock()
			s.wg.Done()
			continue
		}
		name := item.name
		delete(s.queued, name)
		s.active = name
		s.mu.Unlock()

		s.runQueuedItem(name)

		s.mu.Lock()
		s.active = ""
		delete(s.states, name)
		s.mu.Unlock()
		s.wg.Done()
	}
}

func (s *Service) drainQueueLocked() {
	for _, item := range s.queue {
		if item.kind == workRepopulate {
			s.repopulateQueued = false
		} else {
			delete(s.queued, item.name)
			delete(s.states, item.name)
		}
		s.wg.Done()
	}
	s.queue = nil
}

func (s *Service) signalWorker() {
	select {
	case s.notify <- struct{}{}:
	default:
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
	s.signalWorker()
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

func (s *Service) loadBasic() (ingester.Config, []ingester.Ingester, config.Config, error) {
	cfg, err := s.opts.LoadConfig()
	if err != nil {
		return ingester.Config{}, nil, config.Config{}, configError(err)
	}
	if err = cfg.Validate(); err != nil {
		return ingester.Config{}, nil, config.Config{}, validationError(err)
	}
	ingCfg, list, err := s.opts.LoadIngesters(s.opts.Home)
	if err != nil {
		return ingCfg, nil, cfg, fmt.Errorf("cannot load ingesters: %s", cleanError(err))
	}
	return ingCfg, list, cfg, nil
}

func (s *Service) load() (ingester.Config, []ingester.Ingester, config.Config, string, error) {
	ingCfg, list, cfg, err := s.loadBasic()
	if err != nil {
		return ingCfg, nil, cfg, "", err
	}
	rules, _, err := s.opts.LoadGrading(s.opts.Home)
	if err != nil {
		return ingCfg, list, cfg, "", errors.New("cannot load grading rules; fix grading.md")
	}
	return ingCfg, list, cfg, rules, nil
}

func (s *Service) refresh() (ingester.Config, []ingester.Ingester, config.Config, string, error) {
	ingCfg, list, cfg, rules, err := s.load()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.loadErr = cleanError(err)
		return ingCfg, nil, cfg, "", err
	}
	s.ingCfg = ingCfg
	s.ingesters = list
	s.cfg = cfg
	s.loadErr = ""
	return ingCfg, list, cfg, rules, nil
}

func (s *Service) tick(ctx context.Context) {
	ingCfg, list, _, _, err := s.refresh()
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
		if last == nil || !s.opts.Now().Before(last.StartedAt.Add(ingCfg.Schedule)) {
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
		_ = s.enqueue(item.ingester.Name)
	}
}

func (s *Service) RunNow(name string) error { return s.runNow(name) }

func (s *Service) runNow(name string) error {
	_, list, _, _, err := s.refresh()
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
	return s.enqueue(name)
}

func (s *Service) enqueue(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started || s.ctx.Err() != nil {
		return errors.New("outer service is stopped; start it first")
	}
	if s.active == name || s.queued[name] {
		return ErrBusy
	}
	if s.opts.Now().Before(s.reset) {
		msg := rateLimitError{reset: s.reset, harness: s.ingCfg.Harness}.Error()
		s.messages[name] = msg
		return errors.New(msg)
	}
	s.queue = append(s.queue, workItem{kind: workIngester, name: name})
	s.queued[name] = true
	s.states[name] = "queued"
	s.messages[name] = ""
	s.wg.Add(1)
	s.signalWorker()
	return nil
}

func (s *Service) runQueuedItem(name string) {
	if s.ctx.Err() != nil {
		return
	}
	ingCfg, list, cfg, rules, err := s.refresh()
	if err != nil {
		s.setMessage(name, cleanError(err))
		return
	}
	var found *ingester.Ingester
	for i := range list {
		if list[i].Name == name {
			found = &list[i]
			break
		}
	}
	if found == nil || !found.Enabled || found.Err != nil {
		return
	}

	kind := "fetch"
	var pending []domain.SignalIn
	last, e := s.opts.Store.LastIngesterRun(s.ctx, name)
	if e != nil {
		s.setMessage(name, "cannot check last run; check the store")
		return
	}
	if last != nil && last.Kind == "fetch" {
		problems, e := s.opts.Store.ListProblems(s.ctx, name)
		if e != nil {
			s.setMessage(name, "cannot load ungraded problems; check the store")
			return
		}
		frozen := s.frozenProjectIDs(s.ctx)
		for _, p := range problems {
			if !p.Grade.Valid() && !frozen[p.ProjectID] {
				pending = append(pending, p)
			}
		}
		if len(pending) > 0 {
			kind = "grade"
		}
	}

	model := ingCfg.Model
	if kind == "grade" {
		model = cfg.Outer.GradingModel
	}

	s.mu.Lock()
	run, err := s.reserveLocked(s.ctx, name, kind, ingCfg.Harness, model)
	if err == nil {
		if kind == "grade" {
			s.states[name] = "grading"
		} else {
			s.states[name] = "fetching"
		}
		s.messages[name] = ""
	}
	s.mu.Unlock()
	if err != nil {
		s.setMessage(name, cleanError(err))
		return
	}

	if run.Kind == "grade" {
		foundCount, cost, gradeErr := s.gradeBatch(s.ctx, ingCfg.Harness, pending[:min(20, len(pending))], rules, cfg.Outer.GradingModel, run.ID)
		if s.ctx.Err() != nil {
			gradeErr = safeAgentError(s.ctx, ingCfg.Harness, gradeErr)
		}
		s.finish(run, ingCfg.Harness, cfg.Outer.GradingModel, foundCount, cost, gradeErr)
		return
	}

	foundCount, cost, fetchErr := s.fetch(s.ctx, ingCfg, *found, run)
	if s.ctx.Err() != nil {
		fetchErr = safeAgentError(s.ctx, ingCfg.Harness, fetchErr)
	}
	s.finish(run, ingCfg.Harness, ingCfg.Model, foundCount, cost, fetchErr)
	if s.ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	s.states[name] = "grading"
	s.mu.Unlock()
	s.grade(s.ctx, *found, ingCfg, cfg, rules)
}

func (s *Service) reserveLocked(ctx context.Context, name, kind string, harnessAndModel ...string) (domain.OuterRun, error) {
	harness := s.ingCfg.Harness
	model := s.ingCfg.Model
	if len(harnessAndModel) > 0 && harnessAndModel[0] != "" {
		harness = harnessAndModel[0]
	}
	if len(harnessAndModel) > 1 && harnessAndModel[1] != "" {
		model = harnessAndModel[1]
	}
	if harness == "" {
		harness = "claude"
	}
	if s.opts.Now().Before(s.reset) {
		return domain.OuterRun{}, rateLimitError{reset: s.reset, harness: harness}
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return domain.OuterRun{}, errors.New("cannot create run ID; retry")
	}
	run := domain.OuterRun{ID: fmt.Sprintf("outer_%x", id), Ingester: name, Kind: kind, Status: "running", StartedAt: s.opts.Now().UTC()}
	if err := s.opts.Store.SaveOuterRun(ctx, run); err != nil {
		return domain.OuterRun{}, errors.New("cannot save run; check the store")
	}
	s.opts.Logger.Info("outer run started", "ingester", run.Ingester, "harness", harness, "model", model, "kind", run.Kind)
	return run, nil
}

func (s *Service) finish(run domain.OuterRun, harness, model string, found int, cost float64, err error) {
	if harness == "" {
		harness = "claude"
	}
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
	s.opts.Logger.Info("outer run finished",
		"ingester", run.Ingester,
		"harness", harness,
		"model", model,
		"kind", run.Kind,
		"status", run.Status,
		"found", run.Found,
		"cost_usd", run.CostUSD,
		"duration", now.Sub(run.StartedAt),
		"error", run.Error,
	)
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

type Board struct {
	AutoSignalInner bool             `json:"auto_signal_inner"`
	Error           string           `json:"error"`
	Columns         []Column         `json:"columns"`
	Ingesters       []IngesterStatus `json:"ingesters"`
	Projects        []ProjectSummary `json:"projects"`
	Repopulate      RepopulateStatus `json:"repopulate"`
}
type ProjectSummary struct {
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Mode        domain.ProjectMode `json:"mode"`
	CardCount   int                `json:"card_count"`
}
type RepopulateStatus struct {
	Running    bool       `json:"running"`
	Queued     bool       `json:"queued"`
	LastMoved  int        `json:"last_moved"`
	LastError  string     `json:"last_error,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}
type Column struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Cards []Card `json:"cards"`
}
type Card struct {
	ID            string       `json:"id"`
	Grade         domain.Grade `json:"grade"`
	GradeReason   string       `json:"grade_reason"`
	Title         string       `json:"title"`
	Body          string       `json:"body"`
	SourceRef     string       `json:"source_ref"`
	URL           string       `json:"url"`
	Author        string       `json:"author"`
	Ingester      string       `json:"ingester"`
	ProjectID     string       `json:"project_id,omitempty"`
	ProjectManual bool         `json:"project_manual,omitempty"`
	UpdatedAt     time.Time    `json:"updated_at"`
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
	_, _, _, _, _ = s.refresh()
	s.mu.Lock()
	ingCfg := s.ingCfg
	list := slices.Clone(s.ingesters)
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
	repop := RepopulateStatus{
		Running:   s.repopulateRunning,
		Queued:    s.repopulateQueued,
		LastMoved: s.repopulateLastMoved,
		LastError: s.repopulateLastErr,
	}
	if s.repopulateFinishedAt != nil {
		t := *s.repopulateFinishedAt
		repop.FinishedAt = &t
	}
	s.mu.Unlock()
	b := Board{
		AutoSignalInner: cfg.Outer.AutoSignalInner,
		Error:           loadErr,
		Columns:         []Column{},
		Ingesters:       []IngesterStatus{},
		Projects:        []ProjectSummary{},
		Repopulate:      repop,
	}
	for _, x := range [][2]string{{"outer", "OUTER"}, {"todo", "TODO"}, {"in_progress", "IN PROGRESS"}, {"in_review", "IN REVIEW"}, {"ready", "READY"}, {"done", "DONE"}} {
		b.Columns = append(b.Columns, Column{ID: x[0], Title: x[1], Cards: []Card{}})
	}
	problems, err := s.opts.Store.ListProblems(ctx, "")
	if err != nil {
		return b, fmt.Errorf("load board problems: %w", err)
	}
	projectCounts := make(map[string]int)
	for _, p := range problems {
		updated := p.ReceivedAt
		if revisionTime, parseErr := time.Parse(time.RFC3339Nano, p.Revision); parseErr == nil {
			updated = revisionTime
		}
		if p.ProjectID != "" {
			projectCounts[p.ProjectID]++
		}
		b.Columns[0].Cards = append(b.Columns[0].Cards, Card{
			ID:            p.ID,
			Grade:         p.Grade,
			GradeReason:   p.GradeReason,
			Title:         p.Summary,
			Body:          p.Body,
			SourceRef:     p.SourceRef,
			URL:           p.URL,
			Author:        p.Author,
			Ingester:      p.Ingester,
			ProjectID:     p.ProjectID,
			ProjectManual: p.ProjectManual,
			UpdatedAt:     updated,
		})
	}
	projects, err := s.opts.Store.ListProjects(ctx)
	if err != nil {
		return b, fmt.Errorf("load board projects: %w", err)
	}
	for _, p := range projects {
		b.Projects = append(b.Projects, ProjectSummary{
			ID:          p.ID,
			Name:        p.Name,
			Description: p.Description,
			Mode:        p.Mode,
			CardCount:   projectCounts[p.ID],
		})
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
			if ingCfg.Schedule > 0 {
				next := last.StartedAt.Add(ingCfg.Schedule)
				item.NextRun = &next
			}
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
