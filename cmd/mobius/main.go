package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/coder/websocket"
	"github.com/heruujoko/mobius-strip/internal/arsenal"
	"github.com/heruujoko/mobius-strip/internal/bus"
	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/driver"
	"github.com/heruujoko/mobius-strip/internal/engine"
	"github.com/heruujoko/mobius-strip/internal/hook"
	"github.com/heruujoko/mobius-strip/internal/ipc"
	"github.com/heruujoko/mobius-strip/internal/manager"
	"github.com/heruujoko/mobius-strip/internal/mcp"
	"github.com/heruujoko/mobius-strip/internal/mockkit"
	"github.com/heruujoko/mobius-strip/internal/setup"
	"github.com/heruujoko/mobius-strip/internal/store"
)

const defaultHTTPURL = "http://127.0.0.1:7744"

// version is set for releases with -ldflags "-X main.version=v1.2.3".
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		printRootUsage(os.Stdout)
		return 1
	}

	switch args[0] {
	case "-h", "--help", "help":
		printRootUsage(os.Stdout)
		return 0
	case "version", "--version":
		fmt.Printf("mobius %s\n", version)
		return 0
	case "init":
		return runInit(args[1:])
	case "doctor":
		return runDoctor(args[1:])
	case "daemon":
		return runDaemon(args[1:])
	case "outer":
		return runOuter(args[1:])
	case "service":
		return runService(args[1:])
	case "board":
		return runBoard(args[1:])
	case "herdr":
		return runHerdr(args[1:])
	case "settings":
		return runSettings(args[1:])
	case "hook":
		return runHook(args[1:])
	case "mcp":
		return runMCP(args[1:])
	case "ingester":
		return runIngester(args[1:])
	case "status":
		return runStatus(args[1:])
	case "arsenal":
		return runArsenal(args[1:])
	case "watch":
		return runWatch(args[1:])
	case "gate":
		return runGate(args[1:])
	case "signal":
		return runSignal(args[1:])
	case "mock":
		return runMock(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "mobius: unknown command %q\n\n", args[0])
		printRootUsage(os.Stderr)
		return 1
	}
}

func printRootUsage(w io.Writer) {
	fmt.Fprintln(w, `mobius — cross-harness Möbius orchestration daemon & CLI

Usage:
  mobius <command> [flags]

Commands:
  init     Guided global setup (~/.mobius/), plugin extraction, and opt-in harness wiring
  doctor   Read-only diagnostics, zero-token smoke checks, and optional --live-llm probe
  daemon   Start the local mobiusd daemon (Unix socket + HTTP/WS API + optional managers)
  outer    Start the outer loop daemon and dashboard
  service  Install, remove or check the background service that runs "mobius outer"
  board    Show the outer loop board in the terminal
  herdr    Install, remove or check the board in the herdr app
  settings Change allowed settings in mobius.toml or ingester/setting.toml
  hook     Execute the fast PreToolUse / PostToolUse hook shim for Claude Code or agy
  mcp      Run the stdio JSON-RPC 2.0 MCP server bridging agents to mobiusd
  ingester List, create, open, or test an ingester
  status   Show daemon health, work items, tasks, awaiting gates, and deliveries
  arsenal  Show live Arsenal capacity, quota magazines, and global WIP slots
  watch    Tail live WebSocket bus events from mobiusd as NDJSON
  gate     Inspect or decide human-in-the-loop Policy Gate candidates
  signal   Push unified SignalIn payloads into mobiusd
  mock     Run built-in multi-source mock scenarios via the reference Outer Adapter kit
  version  Print the version

Run "mobius <command> --help" for command-specific flags.`)
}

// --- init & doctor ---

func runInit(args []string) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	yes := fs.Bool("yes", false, "Accept defaults non-interactively")
	dryRun := fs.Bool("dry-run", false, "Preview config and wiring changes without mutating disk")
	force := fs.Bool("force", false, "Overwrite existing ~/.mobius/mobius.toml (creates timestamped backup)")
	wireHarnesses := fs.String("wire-harnesses", "", "Harness wiring mode: auto, ask, or none (default: auto with --yes, else ask)")
	uninstallHooks := fs.Bool("uninstall-hooks", false, "Remove Mobius hooks/MCP from Claude and agy while preserving mobius.toml")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	homeDir, _ := os.UserHomeDir()
	execPath, _ := os.Executable()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	opts := setup.InitOptions{
		HomeDir:        homeDir,
		MobiusExecPath: execPath,
		Yes:            *yes,
		DryRun:         *dryRun,
		Force:          *force,
		UninstallHooks: *uninstallHooks,
		WireHarnesses:  *wireHarnesses,
	}
	if err := setup.RunInit(ctx, opts, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "mobius init: %v\n", err)
		return 1
	}
	return 0
}

func runDoctor(args []string) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	cfgPath := fs.String("config", "", "Path to mobius.toml (default: ~/.mobius/mobius.toml)")
	smoke := fs.Bool("smoke", true, "Run ephemeral zero-token real round-trip smoke checks")
	liveLLM := fs.Bool("live-llm", false, "Run opt-in 20s headless CLI auth probes against configured harnesses")
	jsonOut := fs.Bool("json", false, "Output report as JSON")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	homeDir, _ := os.UserHomeDir()
	execPath, _ := os.Executable()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	rep := setup.RunDoctor(ctx, setup.DoctorOptions{
		HomeDir:        homeDir,
		ConfigPath:     strings.TrimSpace(*cfgPath),
		MobiusExecPath: execPath,
		Smoke:          *smoke,
		LiveLLM:        *liveLLM,
	})
	if *jsonOut {
		printJSON(rep)
	} else {
		setup.FormatDoctorReport(rep, os.Stdout)
	}
	if !rep.OK {
		return 1
	}
	return 0
}

// --- daemon ---

func runDaemon(args []string) int {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	cfgPath := fs.String("config", "", "Path to mobius.toml configuration file")
	socketPath := fs.String("socket", "", "Override Unix domain socket path")
	httpAddr := fs.String("http", "", "Override local HTTP/WS listen address (e.g. 127.0.0.1:7744)")
	dbPath := fs.String("db", "", "Override SQLite database path")
	enableManagers := fs.Bool("enable-managers", false, "Enable Outer and Inner Loop Manager runners via LoopScheduler")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	defaultCfgPath := expandHomePath("~/.mobius/mobius.toml")
	cfg, err := loadDaemonConfig(*cfgPath, defaultCfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mobius daemon: load config: %v\n", err)
		return 1
	}
	if strings.TrimSpace(*cfgPath) == "" {
		if _, statErr := os.Stat(defaultCfgPath); statErr == nil {
			fmt.Fprintf(os.Stderr, "mobius daemon: loaded config from %s\n", defaultCfgPath)
		}
	}

	if strings.TrimSpace(*socketPath) != "" {
		cfg.Daemon.SocketPath = strings.TrimSpace(*socketPath)
	}
	if strings.TrimSpace(*httpAddr) != "" {
		cfg.Daemon.HTTPAddr = strings.TrimSpace(*httpAddr)
	}
	if strings.TrimSpace(*dbPath) != "" {
		cfg.Daemon.DBPath = strings.TrimSpace(*dbPath)
	}
	if envToken := strings.TrimSpace(os.Getenv("MOBIUS_API_TOKEN")); envToken != "" {
		cfg.Daemon.APIToken = envToken
	}

	cfg.Daemon.SocketPath = expandHomePath(cfg.Daemon.SocketPath)
	cfg.Daemon.DBPath = expandHomePath(cfg.Daemon.DBPath)

	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "mobius daemon: invalid config: %v\n", err)
		return 1
	}

	st, err := store.Open(cfg.Daemon.DBPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mobius daemon: open store: %v\n", err)
		return 1
	}
	defer func() { _ = st.Close() }()

	broker := bus.NewBroker(st)
	reg := arsenal.NewRegistry(cfg.Plate, cfg.Arsenal, st)
	pol := engine.NewPolicyEvaluator(cfg.Policy)
	eng := engine.New(cfg, st, broker, reg, pol, engine.NoopV1DeploySlot{})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	srv := ipc.NewServer(eng, cfg.Daemon.SocketPath, cfg.Daemon.HTTPAddr)
	if err := srv.Start(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "mobius daemon: start server: %v\n", err)
		return 1
	}

	eng.StartApprovalWatchdog(ctx, 1*time.Minute)

	var sched *engine.LoopScheduler
	if *enableManagers {
		cwd, _ := os.Getwd()
		outerID, outerDrv := selectManagerDriver(cfg, []string{"outer", "triage"}, "claude")
		innerID, innerDrv := selectManagerDriver(cfg, []string{"inner", "orchestrator"}, "agy")
		runner := manager.NewRunner(manager.RunnerConfig{
			Engine:         eng,
			OuterDriver:    outerDrv,
			InnerDriver:    innerDrv,
			OuterArsenalID: outerID,
			InnerArsenalID: innerID,
			SocketPath:     cfg.Daemon.SocketPath,
			WorkDir:        cwd,
		})
		sched = manager.WireScheduler(cfg, eng, runner)
		if err := sched.Start(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "mobius daemon: start scheduler: %v\n", err)
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = srv.Close(shutdownCtx)
			cancel()
			return 1
		}
	}

	fmt.Fprintf(os.Stderr, "mobiusd listening unix=%s http=%s db=%s managers=%v\n",
		srv.SocketPath(), srv.HTTPAddr(), cfg.Daemon.DBPath, *enableManagers)

	<-ctx.Done()

	if sched != nil {
		sched.Stop()
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Close(shutdownCtx); err != nil {
		fmt.Fprintf(os.Stderr, "mobius daemon: shutdown error: %v\n", err)
		return 1
	}
	return 0
}

func loadDaemonConfig(explicitPath, defaultPath string) (config.Config, error) {
	if trimmed := strings.TrimSpace(explicitPath); trimmed != "" {
		return config.LoadFile(trimmed)
	}
	_, err := os.Stat(defaultPath)
	if err == nil {
		return config.LoadFile(defaultPath)
	}
	if errors.Is(err, os.ErrNotExist) {
		return config.Default(), nil
	}
	return config.Config{}, fmt.Errorf("stat default config %s: %w", defaultPath, err)
}

func selectManagerDriver(cfg config.Config, preferredTags []string, fallbackHarness string) (string, driver.HarnessDriver) {
	ids := make([]string, 0, len(cfg.Arsenal))
	for id := range cfg.Arsenal {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var chosenID string
	var chosenHarness string

	for _, id := range ids {
		a := cfg.Arsenal[id]
		if hasAnyTag(a.Tags, preferredTags) {
			chosenID = id
			chosenHarness = a.Harness
			break
		}
	}
	if chosenID == "" {
		for _, id := range ids {
			if strings.EqualFold(cfg.Arsenal[id].Harness, fallbackHarness) {
				chosenID = id
				chosenHarness = cfg.Arsenal[id].Harness
				break
			}
		}
	}
	if chosenID == "" && len(ids) > 0 {
		chosenID = ids[0]
		chosenHarness = cfg.Arsenal[ids[0]].Harness
	}
	if chosenHarness == "" {
		chosenHarness = fallbackHarness
	}

	switch strings.ToLower(chosenHarness) {
	case "agy":
		return chosenID, driver.NewAgyDriver(driver.DriverOptions{})
	case "mock":
		return chosenID, driver.NewMockDriver("mock")
	default:
		return chosenID, driver.NewClaudeDriver(driver.DriverOptions{})
	}
}

func hasAnyTag(tags, wanted []string) bool {
	for _, t := range tags {
		for _, w := range wanted {
			if strings.EqualFold(strings.TrimSpace(t), w) {
				return true
			}
		}
	}
	return false
}

// --- hook ---

func runHook(args []string) int {
	fs := flag.NewFlagSet("hook", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	harness := fs.String("harness", "claude", "Harness name: claude or agy")
	event := fs.String("event", "pre", "Hook event: pre or post")
	socketPath := fs.String("socket", "", "Unix domain socket path (overrides MOBIUS_SOCK)")
	timeoutMs := fs.Int("timeout-ms", 50, "Daemon IPC timeout in milliseconds")
	outerGuard := fs.Bool("outer-guard", false, "Enforce outer-loop tool allowlist for agy PreToolUse")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if *outerGuard {
		return hook.RunOuterGuard(os.Stdin, os.Stdout, os.Getenv("MOBIUS_OUTER_ALLOW"))
	}

	sock := resolveSocketPath(*socketPath)
	opts := hook.Options{
		Harness:      *harness,
		Event:        *event,
		SocketPath:   sock,
		TimeoutMs:    *timeoutMs,
		Managed:      strings.TrimSpace(os.Getenv("MOBIUS_MANAGED")) == "1",
		EnvSessionID: strings.TrimSpace(os.Getenv("MOBIUS_SESSION_ID")),
		EnvArsenalID: strings.TrimSpace(os.Getenv("MOBIUS_ARSENAL_ID")),
		EnvTaskID:    strings.TrimSpace(os.Getenv("MOBIUS_TASK_ID")),
	}
	return hook.Run(context.Background(), opts, os.Stdin, os.Stdout)
}

// --- mcp ---

func runMCP(args []string) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	socketPath := fs.String("socket", "", "Unix domain socket path (overrides MOBIUS_SOCK)")
	ingesterRun := fs.String("ingester-run", "", "Expose fetch tools for an active outer run")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var srv *mcp.Server
	if *ingesterRun != "" {
		if strings.TrimSpace(*socketPath) == "" {
			fmt.Fprintln(os.Stderr, "mobius mcp: --ingester-run requires --socket")
			return 2
		}
		srv = mcp.NewIngesterServer(*socketPath, *ingesterRun)
	} else {
		client := ipc.NewUnixClient(resolveSocketPath(*socketPath), 10*time.Second)
		srv = mcp.NewServer(client, mcp.DefaultsFromEnv())
	}
	if err := srv.Serve(ctx, os.Stdin, os.Stdout); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(os.Stderr, "mobius mcp: %v\n", err)
		return 1
	}
	return 0
}

// --- status ---

func runStatus(args []string) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	httpURL := fs.String("http", defaultHTTPURL, "mobiusd HTTP base URL")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client := ipc.NewHTTPClient(*httpURL, 10*time.Second)
	health, err := client.Healthz(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mobius status: daemon unreachable: %v\n", err)
		return 1
	}
	workItems, err := client.ListWorkItems(ctx, "")
	if err != nil {
		fmt.Fprintf(os.Stderr, "mobius status: list work items: %v\n", err)
		return 1
	}
	tasks, err := client.ListTasks(ctx, "")
	if err != nil {
		fmt.Fprintf(os.Stderr, "mobius status: list tasks: %v\n", err)
		return 1
	}
	gates, err := client.ListGates(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mobius status: list gates: %v\n", err)
		return 1
	}
	deliveries, err := client.ListDeliveries(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mobius status: list deliveries: %v\n", err)
		return 1
	}

	fmt.Printf("Health: ok=%v (%s)\n", health.OK, *httpURL)
	fmt.Printf("Awaiting Gates: %d\n", len(gates))
	for _, g := range gates {
		fmt.Printf("  - %s [%s/%s prio=%d] %s\n", g.ID, g.Kind, g.Severity, g.Priority, g.Title)
	}

	fmt.Printf("Work Items: %d\n", len(workItems))
	for _, wi := range workItems {
		fmt.Printf("  - %s [%s] %s\n", wi.ID, wi.Status, wi.Title)
	}

	fmt.Printf("Tasks: %d\n", len(tasks))
	for _, t := range tasks {
		arsenalLabel := t.ArsenalID
		if arsenalLabel == "" {
			arsenalLabel = "-"
		}
		fmt.Printf("  - %s [%s size=%s arsenal=%s] %s\n", t.ID, t.Status, t.Size, arsenalLabel, t.Title)
	}

	fmt.Printf("Deliveries: %d\n", len(deliveries))
	for _, d := range deliveries {
		fmt.Printf("  - %s [%s deploy=%s prs=%d] %s\n", d.ID, d.Status, d.DeploySlotState, len(d.PRURLs), d.Summary)
	}
	return 0
}

// --- arsenal ---

func runArsenal(args []string) int {
	fs := flag.NewFlagSet("arsenal", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	httpURL := fs.String("http", defaultHTTPURL, "mobiusd HTTP base URL")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client := ipc.NewHTTPClient(*httpURL, 10*time.Second)
	snap, err := client.PlateSnapshot(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mobius arsenal: %v\n", err)
		return 1
	}

	fmt.Printf("Global WIP: %d/%d active (%d free)\n",
		snap.ActiveTasksCount, snap.GlobalWIPCap, snap.GlobalWIPFree)
	if len(snap.Arsenals) == 0 {
		fmt.Println("No arsenals configured.")
		return 0
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ARSENAL\tHARNESS\tMODEL\tSLOTS\tHEALTH\tMAGAZINE\tUSABLE\tRESERVE")
	for _, a := range snap.Arsenals {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d/%d (%d free)\t%s\t%d%% (%s)\t%d%%\t%d%%\n",
			a.ID,
			a.Harness,
			a.Model,
			a.SlotsBusy,
			a.MaxSlots,
			a.SlotsAvailable,
			a.Health,
			a.Magazine.RemainingPct,
			a.Magazine.Confidence,
			a.UsableMagazinePct,
			a.ReserveFloorPct,
		)
	}
	_ = tw.Flush()
	return 0
}

// --- watch ---

func runWatch(args []string) int {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	httpURL := fs.String("http", defaultHTTPURL, "mobiusd HTTP base URL")
	since := fs.Int64("since", 0, "Replay bus events strictly after this sequence number")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	wsURL, err := httpToWSStreamURL(*httpURL, *since)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mobius watch: %v\n", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var dialOpts *websocket.DialOptions
	if token := strings.TrimSpace(os.Getenv("MOBIUS_API_TOKEN")); token != "" {
		dialOpts = &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": []string{"Bearer " + token}},
		}
	}
	dialCtx, cancelDial := context.WithTimeout(ctx, 10*time.Second)
	conn, _, err := websocket.Dial(dialCtx, wsURL, dialOpts)
	cancelDial()
	if err != nil {
		fmt.Fprintf(os.Stderr, "mobius watch: connect %s: %v\n", wsURL, err)
		return 1
	}
	defer conn.CloseNow()

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			if ctx.Err() != nil || websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				_ = conn.Close(websocket.StatusNormalClosure, "bye")
				return 0
			}
			fmt.Fprintf(os.Stderr, "mobius watch: read error: %v\n", err)
			return 1
		}
		fmt.Println(string(data))
	}
}

// --- gate ---

type stringSliceFlag []string

func (s *stringSliceFlag) String() string {
	return strings.Join(*s, ",")
}

func (s *stringSliceFlag) Set(val string) error {
	trimmed := strings.TrimSpace(val)
	if trimmed != "" {
		*s = append(*s, trimmed)
	}
	return nil
}

type optionalIntFlag struct {
	set bool
	val int
}

func (f *optionalIntFlag) String() string {
	if !f.set {
		return ""
	}
	return strconv.Itoa(f.val)
}

func (f *optionalIntFlag) Set(s string) error {
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return err
	}
	f.val = v
	f.set = true
	return nil
}

func runGate(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(os.Stderr, `Usage:
  mobius gate inbox   [--http http://127.0.0.1:7744]
  mobius gate respond <approval_id> --decision <approve|defer|reject|request_info> [--http ...] [--note ...] [--question ...] [--constraint ...] [--priority N] [--actor ...]
  mobius gate watch   [--http http://127.0.0.1:7744] [--since 0]
  mobius gate list    [--http http://127.0.0.1:7744]
  mobius gate approve <candidate_id> [--http ...] [--note ...] [--actor ...]
  mobius gate defer   <candidate_id> [--http ...] [--note ...] [--actor ...]
  mobius gate reject  <candidate_id> [--http ...] [--note ...] [--actor ...]`)
		if len(args) > 0 {
			return 0
		}
		return 2
	}

	sub := args[0]
	rest := reorderFlagsFirst(args[1:], map[string]bool{
		"http":       true,
		"note":       true,
		"actor":      true,
		"decision":   true,
		"question":   true,
		"constraint": true,
		"priority":   true,
		"since":      true,
	})

	fs := flag.NewFlagSet("gate "+sub, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	httpURL := fs.String("http", defaultHTTPURL, "mobiusd HTTP base URL")
	note := fs.String("note", "", "Decision rationale note")
	actor := fs.String("actor", "operator", "Actor ID recording the gate decision")
	decision := fs.String("decision", "", "Decision for respond: approve, defer, reject, or request_info")
	question := fs.String("question", "", "Question for Outer Manager when decision=request_info")
	since := fs.Int64("since", 0, "Replay bus.gate events strictly after this sequence number (for watch)")
	var constraints stringSliceFlag
	fs.Var(&constraints, "constraint", "Approval constraint forwarded to Inner Manager (repeatable)")
	var priorityOverride optionalIntFlag
	fs.Var(&priorityOverride, "priority", "Override WorkItem priority when decision=approve")

	if err := fs.Parse(rest); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if sub == "watch" {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()

		adapter := mockkit.NewAdapter(*httpURL)
		gateCh, errCh := adapter.SubscribeGatePrompts(ctx, *since)
		for {
			select {
			case err, ok := <-errCh:
				if ok && err != nil {
					fmt.Fprintf(os.Stderr, "mobius gate watch: %v\n", err)
					return 1
				}
				return 0
			case ev, ok := <-gateCh:
				if !ok {
					return 0
				}
				raw, err := json.Marshal(ev)
				if err != nil {
					continue
				}
				fmt.Println(string(raw))
			case <-ctx.Done():
				return 0
			}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := ipc.NewHTTPClient(*httpURL, 10*time.Second)

	switch sub {
	case "inbox":
		approvals, err := client.ListApprovals(ctx, string(domain.ApprovalPending))
		if err != nil {
			fmt.Fprintf(os.Stderr, "mobius gate inbox: %v\n", err)
			return 1
		}
		if len(approvals) == 0 {
			fmt.Println("No pending approvals in inbox.")
			return 0
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "APPROVAL_ID\tCANDIDATE_ID\tRISK_FLAGS\tRECOMMENDED\tEVIDENCE\tEXPIRES_AT\tWHY_HUMAN_NEEDED")
		for _, a := range approvals {
			flags := "-"
			if len(a.RiskFlags) > 0 {
				flags = strings.Join(a.RiskFlags, ",")
			}
			rec := a.RecommendedAction
			if rec == "" {
				rec = "-"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n",
				a.ID,
				a.CandidateID,
				flags,
				rec,
				len(a.Evidence),
				a.ExpiresAt.UTC().Format(time.RFC3339),
				a.WhyHumanNeeded,
			)
		}
		_ = tw.Flush()
		return 0

	case "respond":
		if fs.NArg() < 1 {
			fmt.Fprintln(os.Stderr, "mobius gate respond: missing <approval_id>")
			return 2
		}
		if strings.TrimSpace(*decision) == "" {
			fmt.Fprintln(os.Stderr, "mobius gate respond: --decision is required (approve|defer|reject|request_info)")
			return 2
		}
		approvalID := fs.Arg(0)
		req := ipc.ApprovalRespondRequest{
			Decision:    *decision,
			ActorID:     *actor,
			Note:        *note,
			Question:    *question,
			Constraints: []string(constraints),
		}
		if priorityOverride.set {
			v := priorityOverride.val
			req.PriorityOverride = &v
		}
		resp, err := client.RespondApproval(ctx, approvalID, req)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mobius gate respond: %v\n", err)
			return 1
		}
		printJSON(resp)
		return 0

	case "list":
		cands, err := client.ListGates(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mobius gate list: %v\n", err)
			return 1
		}
		if len(cands) == 0 {
			fmt.Println("No candidates awaiting gate.")
			return 0
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "CANDIDATE\tKIND\tSEVERITY\tPRIO\tTITLE")
		for _, c := range cands {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n", c.ID, c.Kind, c.Severity, c.Priority, c.Title)
		}
		_ = tw.Flush()
		return 0

	case "approve", "defer", "reject":
		if fs.NArg() < 1 {
			fmt.Fprintf(os.Stderr, "mobius gate %s: missing <candidate_id>\n", sub)
			return 2
		}
		candID := fs.Arg(0)
		resp, err := client.DecideGate(ctx, candID, ipc.GateDecideRequest{
			Decision: sub,
			ActorID:  *actor,
			Note:     *note,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "mobius gate %s: %v\n", sub, err)
			return 1
		}
		printJSON(resp)
		return 0

	default:
		fmt.Fprintf(os.Stderr, "mobius gate: unknown subcommand %q\n", sub)
		return 2
	}
}

// --- signal ---

func runSignal(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(os.Stderr, `Usage:
  mobius signal push --file <signal.json|-> [--http http://127.0.0.1:7744]`)
		if len(args) > 0 {
			return 0
		}
		return 2
	}
	if args[0] != "push" {
		fmt.Fprintf(os.Stderr, "mobius signal: unknown subcommand %q\n", args[0])
		return 2
	}

	fs := flag.NewFlagSet("signal push", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	filePath := fs.String("file", "", "Path to signal JSON file (or '-' for stdin)")
	httpURL := fs.String("http", defaultHTTPURL, "mobiusd HTTP base URL")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if strings.TrimSpace(*filePath) == "" {
		fmt.Fprintln(os.Stderr, "mobius signal push: --file is required")
		return 2
	}

	var (
		raw []byte
		err error
	)
	if *filePath == "-" {
		raw, err = io.ReadAll(io.LimitReader(os.Stdin, 4<<20))
	} else {
		raw, err = os.ReadFile(*filePath)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "mobius signal push: read input: %v\n", err)
		return 1
	}

	var sig domain.SignalIn
	if err := json.Unmarshal(raw, &sig); err != nil {
		fmt.Fprintf(os.Stderr, "mobius signal push: parse JSON: %v\n", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	adapter := mockkit.NewAdapter(*httpURL)
	resp, err := adapter.PushSignal(ctx, sig)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mobius signal push: %v\n", err)
		return 1
	}
	printJSON(resp)
	return 0
}

// --- mock ---

func runMock(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(os.Stderr, `Usage:
  mobius mock scenario --name <feature-flow|p0-preempt|low-mag-handoff> [--http http://127.0.0.1:7744] [--wait-delivery] [--timeout 30s]`)
		if len(args) > 0 {
			return 0
		}
		return 2
	}
	if args[0] != "scenario" {
		fmt.Fprintf(os.Stderr, "mobius mock: unknown subcommand %q\n", args[0])
		return 2
	}

	fs := flag.NewFlagSet("mock scenario", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	name := fs.String("name", "feature-flow", "Scenario name: feature-flow, p0-preempt, or low-mag-handoff")
	httpURL := fs.String("http", defaultHTTPURL, "mobiusd HTTP base URL")
	waitDelivery := fs.Bool("wait-delivery", false, "Wait on WS /v1/stream for a DeliveryOut event")
	timeout := fs.Duration("timeout", 30*time.Second, "Timeout when waiting for DeliveryOut")

	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	signals, err := mockkit.ScenarioSignals(*name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mobius mock scenario: %v\n", err)
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	adapter := mockkit.NewAdapter(*httpURL)

	var (
		delCh <-chan domain.DeliveryOut
		errCh <-chan error
	)
	if *waitDelivery {
		var cancelWait context.CancelFunc
		ctx, cancelWait = context.WithTimeout(ctx, *timeout)
		defer cancelWait()

		client := ipc.NewHTTPClient(*httpURL, *timeout)
		health, err := client.Healthz(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mobius mock scenario: healthz: %v\n", err)
			return 1
		}
		delCh, errCh = adapter.SubscribeDeliveries(ctx, health.LatestSeq)
	}

	for _, sig := range signals {
		resp, err := adapter.PushSignal(ctx, sig)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mobius mock scenario: push signal %s: %v\n", sig.Source, err)
			return 1
		}
		fmt.Printf("pushed signal id=%s created=%v source=%s ref=%s severity=%s\n",
			resp.Signal.ID, resp.Created, resp.Signal.Source, resp.Signal.SourceRef, resp.Signal.SeverityHint)
	}

	if !*waitDelivery {
		return 0
	}

	fmt.Fprintln(os.Stderr, "waiting for DeliveryOut on WS /v1/stream...")
	select {
	case err := <-errCh:
		if err != nil {
			fmt.Fprintf(os.Stderr, "mobius mock scenario: stream error: %v\n", err)
			return 1
		}
		return 0
	case del, ok := <-delCh:
		if !ok {
			fmt.Fprintln(os.Stderr, "mobius mock scenario: stream closed before delivery arrived")
			return 1
		}
		printJSON(del)
		return 0
	case <-ctx.Done():
		fmt.Fprintf(os.Stderr, "mobius mock scenario: %v\n", ctx.Err())
		return 1
	}
}

// --- helpers ---

func resolveSocketPath(flagVal string) string {
	if s := strings.TrimSpace(flagVal); s != "" {
		return expandHomePath(s)
	}
	if s := strings.TrimSpace(os.Getenv("MOBIUS_SOCK")); s != "" {
		return expandHomePath(s)
	}
	return expandHomePath(config.Default().Daemon.SocketPath)
}

func expandHomePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || !strings.HasPrefix(p, "~") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

func httpToWSStreamURL(raw string, since int64) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		trimmed = defaultHTTPURL
	}
	if !strings.HasPrefix(trimmed, "http://") && !strings.HasPrefix(trimmed, "https://") &&
		!strings.HasPrefix(trimmed, "ws://") && !strings.HasPrefix(trimmed, "wss://") {
		trimmed = "http://" + trimmed
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid url %q: %w", raw, err)
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/v1/stream"
	q := u.Query()
	q.Set("since", strconv.FormatInt(since, 10))
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func reorderFlagsFirst(args []string, valueFlags map[string]bool) []string {
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positional = append(positional, args[i:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags = append(flags, a)
			trimmed := strings.TrimLeft(a, "-")
			if !strings.Contains(trimmed, "=") && valueFlags[trimmed] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		positional = append(positional, a)
	}
	return append(flags, positional...)
}

func printJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}
