package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/ingester"
	"github.com/heruujoko/mobius-strip/internal/outer"
	"github.com/heruujoko/mobius-strip/internal/store"
)

func validateOuterHTTPAccess(addr, token string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid outer.http_addr; use a host:port address: %w", err)
	}
	ip := net.ParseIP(host)
	if token == "" && !(strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())) {
		return errors.New("outer.http_addr is not loopback; set daemon.api_token or MOBIUS_API_TOKEN, or use a loopback address")
	}
	return nil
}

func outerPath(p, home string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}
func outerConfigLoader(path, home string) func() (config.Config, error) {
	return func() (config.Config, error) {
		cfg, err := config.LoadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			cfg = config.Default()
			err = nil
		}
		if err != nil {
			return cfg, err
		}
		defaults := config.Default().Outer
		if cfg.Outer.SocketPath == defaults.SocketPath {
			cfg.Outer.SocketPath = filepath.Join(home, ".mobius", "outer.sock")
		}
		if cfg.Outer.DBPath == defaults.DBPath {
			cfg.Outer.DBPath = filepath.Join(home, ".mobius", "outer.db")
		}
		cfg.Outer.SocketPath = outerPath(cfg.Outer.SocketPath, home)
		cfg.Outer.DBPath = outerPath(cfg.Outer.DBPath, home)
		return cfg, nil
	}
}
func outerSocket(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("create socket directory: %w", err)
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("socket path exists and is not a socket; choose another path")
		}
		c, e := net.DialTimeout("unix", path, 500*time.Millisecond)
		if e == nil {
			c.Close()
			return nil, errors.New("another daemon is using the socket; stop it or choose another socket")
		}
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("remove stale socket: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect socket: %w", err)
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen on socket: %w", err)
	}
	if err = os.Chmod(path, 0600); err != nil {
		l.Close()
		return nil, fmt.Errorf("protect socket: %w", err)
	}
	return l, nil
}

// protectOuterDatabase ensures private SQLite files before the store opens them.
func protectOuterDatabase(path string) error {
	if path == ":memory:" || strings.HasPrefix(path, "file:") {
		return errors.New("database must be a regular file path; choose a filesystem path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("create database directory; check its path and permissions: %w", err)
	}
	for i, name := range []string{path, path + "-wal", path + "-shm"} {
		flags := os.O_RDWR | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
		if i == 0 {
			flags |= os.O_CREATE
		}
		f, err := os.OpenFile(name, flags, 0600)
		if errors.Is(err, os.ErrNotExist) && i != 0 {
			continue
		}
		if err != nil {
			return fmt.Errorf("open database file safely; choose a regular file and check permissions: %w", err)
		}
		info, err := f.Stat()
		if err != nil {
			f.Close()
			return fmt.Errorf("inspect database file; check permissions: %w", err)
		}
		if !info.Mode().IsRegular() {
			f.Close()
			return errors.New("database path or sidecar is not a regular file; choose another path")
		}
		err = f.Chmod(0600)
		closeErr := f.Close()
		if err != nil {
			return fmt.Errorf("protect database file; check permissions: %w", err)
		}
		if closeErr != nil {
			return fmt.Errorf("close database file; check storage: %w", closeErr)
		}
	}
	return nil
}

func outerRequiredBinaries(home string) map[string]bool {
	names := map[string]bool{}
	ingCfg, list, err := ingester.Load(home)
	if err == nil {
		if h := strings.TrimSpace(ingCfg.Harness); h != "" {
			names[h] = true
		}
		for _, in := range list {
			if in.Enabled {
				for _, cmd := range in.AllowedCommands {
					if f := strings.Fields(cmd); len(f) > 0 {
						names[f[0]] = true
					}
				}
			}
		}
	}
	if len(names) == 0 {
		names["claude"] = true
	}
	return names
}

func runOuter(args []string) int {
	fs := flag.NewFlagSet("outer", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	homeDefault, _ := os.UserHomeDir()
	homeFlag := fs.String("home", homeDefault, "Home directory containing .mobius")
	configFlag := fs.String("config", "", "Configuration file")
	httpFlag := fs.String("http", "", "HTTP listen address")
	socketFlag := fs.String("socket", "", "Unix socket path")
	dbFlag := fs.String("db", "", "Database path")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "mobius outer: unexpected arguments")
		return 2
	}
	home := outerPath(*homeFlag, homeDefault)
	path := *configFlag
	if path == "" {
		path = filepath.Join(home, ".mobius", "mobius.toml")
	} else {
		path = outerPath(path, home)
	}
	load := outerConfigLoader(path, home)
	cfg, err := load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "mobius outer: load config: %v\n", err)
		return 1
	}
	if *httpFlag != "" {
		cfg.Outer.HTTPAddr = *httpFlag
	}
	if *socketFlag != "" {
		cfg.Outer.SocketPath = outerPath(*socketFlag, home)
	}
	if *dbFlag != "" {
		cfg.Outer.DBPath = outerPath(*dbFlag, home)
	}
	token := strings.TrimSpace(cfg.Daemon.APIToken)
	if env := strings.TrimSpace(os.Getenv("MOBIUS_API_TOKEN")); env != "" {
		token = env
	}
	if err := validateOuterHTTPAccess(cfg.Outer.HTTPAddr, token); err != nil {
		fmt.Fprintf(os.Stderr, "mobius outer: %v\n", err)
		return 1
	}
	bin, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "mobius outer: locate executable: %v\n", err)
		return 1
	}
	if err := ingester.EnsureSeeded(home); err != nil {
		fmt.Fprintf(os.Stderr, "mobius outer: seed ingester folder: %v\n", err)
		return 1
	}
	for name := range outerRequiredBinaries(home) {
		if _, e := exec.LookPath(name); e != nil {
			fmt.Fprintf(os.Stderr, "mobius outer: warning: %s is not on PATH; install it before running ingesters\n", name)
		}
	}
	if err := protectOuterDatabase(cfg.Outer.DBPath); err != nil {
		fmt.Fprintf(os.Stderr, "mobius outer: %v\n", err)
		return 1
	}
	st, err := store.Open(cfg.Outer.DBPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mobius outer: open database: %v\n", err)
		return 1
	}
	defer st.Close()
	ul, err := outerSocket(cfg.Outer.SocketPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mobius outer: %v\n", err)
		return 1
	}
	defer ul.Close()
	hl, err := net.Listen("tcp", cfg.Outer.HTTPAddr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mobius outer: listen on HTTP address: %v; choose a free port\n", err)
		return 1
	}
	defer hl.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	service := outer.New(outer.Options{Store: st, Home: home, MobiusBinary: bin, SocketPath: cfg.Outer.SocketPath, HTTPAddr: hl.Addr().String(), DBPath: cfg.Outer.DBPath, APITokenSet: token != "", Logger: slog.New(slog.NewTextHandler(os.Stderr, nil)), LoadConfig: load})
	if err := service.Start(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "mobius outer: start service: %v\n", err)
		return 1
	}
	defer service.Stop()
	us := &http.Server{Handler: service.ToolHandler(), ReadHeaderTimeout: 5 * time.Second}
	hs := &http.Server{Handler: outer.NewHTTPHandler(service, cfg.Outer.HTTPAddr, token), ReadHeaderTimeout: 5 * time.Second}
	serveErr := make(chan error, 2)
	go func() { serveErr <- us.Serve(ul) }()
	go func() { serveErr <- hs.Serve(hl) }()
	fmt.Fprintf(os.Stderr, "mobius outer listening http=%s socket=%s\n", hl.Addr(), cfg.Outer.SocketPath)
	code := 0
	select {
	case <-ctx.Done():
	case e := <-serveErr:
		if !errors.Is(e, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "mobius outer: server failed: %v\n", e)
			code = 1
		}
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = hs.Shutdown(shutdown)
	service.Stop()
	_ = us.Shutdown(shutdown)
	return code
}
