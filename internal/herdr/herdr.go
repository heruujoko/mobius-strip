// Package herdr installs, removes, checks and opens the mobius board as a
// plugin of herdr, a terminal workspace manager (https://herdr.dev).
package herdr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2"

	"github.com/heruujoko/mobius-strip/internal/termtext"
)

const (
	pluginID       = "mobius"
	minVersion     = "0.7.4" // the first herdr with popup panes
	commandTimeout = 15 * time.Second
	maxDetail      = 500
)

// State tells whether the plugin is installed.
type State int

const (
	StateUnknown State = iota
	StateInstalled
	StateNotInstalled
)

// Runner runs a herdr command. setup.OSCmdRunner implements it.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (stdout string, stderr string, err error)
}

// Manager controls the plugin for one user.
type Manager struct {
	Home    string
	Herdr   string // path of the herdr program, empty when it is missing
	Exe     string // program the plugin starts; needed only by Install
	Version string // version of mobius
	Runner  Runner
	Out     io.Writer
}

var errMissing = errors.New("herdr was not found on PATH; install it from https://herdr.dev, then try again")

// Find returns the herdr program. HERDR_BIN_PATH, which herdr sets for its
// plugins, wins over PATH. The result is empty when herdr is missing.
func Find(getenv func(string) string, lookPath func(string) (string, error)) string {
	for _, name := range []string{getenv("HERDR_BIN_PATH"), "herdr"} {
		if name == "" {
			continue
		}
		if path, err := lookPath(name); err == nil {
			return path
		}
	}
	return ""
}

// Dir is the folder of the generated plugin.
func (m *Manager) Dir() string { return filepath.Join(m.Home, ".mobius", "herdr-plugin") }

type command struct {
	ID        string   `toml:"id"`
	Title     string   `toml:"title"`
	Placement string   `toml:"placement,omitempty"`
	Width     string   `toml:"width,omitempty"`
	Height    string   `toml:"height,omitempty"`
	Command   []string `toml:"command"`
}

type manifest struct {
	ID              string    `toml:"id"`
	Name            string    `toml:"name"`
	Version         string    `toml:"version"`
	Description     string    `toml:"description"`
	MinHerdrVersion string    `toml:"min_herdr_version"`
	Platforms       []string  `toml:"platforms"`
	Actions         []command `toml:"actions"`
	Panes           []command `toml:"panes"`
}

func (m *Manager) manifest() ([]byte, error) {
	// herdr's PATH may lack the install folder, so the path must be absolute.
	if !filepath.IsAbs(m.Exe) || !utf8.ValidString(m.Exe) {
		return nil, fmt.Errorf("the mobius program path %q is not a valid absolute path; install mobius elsewhere", m.Exe)
	}
	return toml.Marshal(manifest{
		ID: pluginID, Name: "mobius", Version: pluginVersion(m.Version),
		Description:     "Outer loop board",
		MinHerdrVersion: minVersion,
		Platforms:       []string{"linux", "macos"},
		Actions: []command{
			{ID: "open", Title: "Open the mobius board", Command: []string{m.Exe, "herdr", "open"}},
			{ID: "open-tab", Title: "Open the mobius board in a tab", Command: []string{m.Exe, "herdr", "open", "--tab"}},
		},
		Panes: []command{
			{ID: "board", Title: "mobius board", Placement: "popup", Width: "90%", Height: "90%", Command: []string{m.Exe, "board"}},
		},
	})
}

var semver = regexp.MustCompile(`^\d+\.\d+\.\d+([-+][0-9A-Za-z.+-]+)?$`)

func pluginVersion(version string) string {
	if v := strings.TrimPrefix(version, "v"); semver.MatchString(v) {
		return v
	}
	return "0.0.0" // a build without a release version
}

// Install writes the plugin and links it into herdr. Repeating it refreshes
// both, for example after mobius moved.
func (m *Manager) Install(ctx context.Context) error {
	if m.Herdr == "" {
		return errMissing
	}
	if err := m.checkVersion(ctx); err != nil {
		return err
	}
	data, err := m.manifest()
	if err != nil {
		return err
	}
	if err := writeManifest(m.Dir(), data); err != nil {
		return fmt.Errorf("write the plugin; check the permissions of %s: %w", m.Dir(), err)
	}
	if _, err := m.run(ctx, "plugin", "link", m.Dir()); err != nil {
		return fmt.Errorf("%w; fix the problem, then run \"mobius herdr install\" again", err)
	}
	fmt.Fprint(m.Out, `Installed the mobius plugin in herdr.

To open the board with a key, add this to ~/.config/herdr/config.toml:

[[keys.command]]
key = "prefix+m"
type = "plugin_action"
command = "mobius.open"
description = "mobius board"

Then reload the configuration with: herdr server reload-config
The action mobius.open-tab opens the board in a tab instead of a popup.
`)
	return nil
}

var versionNumber = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

// checkVersion refuses a herdr without popup panes. An unknown version passes,
// because herdr compares min_herdr_version itself when it links the plugin.
func (m *Manager) checkVersion(ctx context.Context) error {
	out, err := m.run(ctx, "--version")
	if err != nil {
		return err
	}
	found := versionNumber.FindString(out)
	if found != "" && olderThan(found, minVersion) {
		return fmt.Errorf("herdr %s is too old; mobius needs %s or newer, so update herdr first", found, minVersion)
	}
	return nil
}

func olderThan(a, b string) bool {
	x, y := versionNumber.FindStringSubmatch(a), versionNumber.FindStringSubmatch(b)
	for i := 1; i <= 3; i++ {
		p, _ := strconv.Atoi(x[i])
		q, _ := strconv.Atoi(y[i])
		if p != q {
			return p < q
		}
	}
	return false
}

// Uninstall removes the plugin from herdr, then its folder. A missing plugin
// is a success. The folder goes last, so a failure can be repeated.
func (m *Manager) Uninstall(ctx context.Context) error {
	_, statErr := os.Lstat(m.Dir())
	removed := statErr == nil
	if m.Herdr != "" {
		p, err := m.find(ctx)
		if err != nil {
			return err
		}
		if p != nil && m.ours(p) {
			if _, err := m.run(ctx, "plugin", "uninstall", pluginID); err != nil {
				return fmt.Errorf("%w; the plugin files were kept, so run \"mobius herdr uninstall\" again", err)
			}
			removed = true
		} else if p != nil {
			fmt.Fprintf(m.Out, "herdr has another plugin named %s, from %s; it was left alone.\n", pluginID, termtext.Line(p.Root))
		}
	}
	if err := os.RemoveAll(m.Dir()); err != nil {
		return fmt.Errorf("remove the plugin files; check the permissions of %s: %w", m.Dir(), err)
	}
	switch {
	case !removed:
		fmt.Fprintln(m.Out, "The mobius plugin is not installed; nothing to remove.")
	case m.Herdr == "":
		fmt.Fprintln(m.Out, "Removed the plugin files. herdr was not found, so it may still list the plugin; if it returns, run \"herdr plugin uninstall mobius\".")
	default:
		fmt.Fprintln(m.Out, "Removed the mobius plugin from herdr. A shortcut in ~/.config/herdr/config.toml is yours to remove.")
	}
	return nil
}

// Status reports whether the plugin is linked and can work.
func (m *Manager) Status(ctx context.Context) (State, error) {
	if m.Herdr == "" {
		return StateNotInstalled, nil
	}
	p, err := m.find(ctx)
	if err != nil {
		return StateUnknown, err
	}
	if p == nil || !m.ours(p) {
		return StateNotInstalled, nil
	}
	if !p.Enabled {
		return StateUnknown, errors.New("the plugin is installed but disabled; run \"mobius herdr install\" to enable it")
	}
	if len(p.Warnings) > 0 {
		return StateUnknown, fmt.Errorf("the plugin is installed but herdr reports: %s; run \"mobius herdr install\" to repair it", limit(strings.Join(p.Warnings, "; ")))
	}
	for _, a := range p.Actions {
		if len(a.Command) == 0 {
			continue
		}
		if info, err := os.Stat(a.Command[0]); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			return StateUnknown, fmt.Errorf("the plugin is installed, but its program %s no longer exists or cannot run; run \"mobius herdr install\" to repair it", termtext.Line(a.Command[0]))
		}
	}
	return StateInstalled, nil
}

// Open shows the board in the running herdr, in a popup or in a new tab.
func (m *Manager) Open(ctx context.Context, tab bool) error {
	if m.Herdr == "" {
		return errMissing
	}
	args := []string{"plugin", "pane", "open", "--plugin", pluginID, "--entrypoint", "board"}
	if tab {
		args = append(args, "--placement", "tab", "--focus")
	}
	_, err := m.run(ctx, args...)
	return err
}

type plugin struct {
	ID       string   `json:"plugin_id"`
	Root     string   `json:"plugin_root"`
	Enabled  bool     `json:"enabled"`
	Warnings []string `json:"warnings"`
	Actions  []struct {
		Command []string `json:"command"`
	} `json:"actions"`
}

// find returns the plugin that herdr knows as mobius, or nil.
func (m *Manager) find(ctx context.Context) (*plugin, error) {
	out, err := m.run(ctx, "plugin", "list", "--json")
	if err != nil {
		return nil, err
	}
	var list struct {
		Result *struct {
			Plugins []plugin `json:"plugins"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil || list.Result == nil {
		return nil, errors.New("herdr plugin list gave an unexpected answer; update herdr, then try again")
	}
	for _, p := range list.Result.Plugins {
		if p.ID == pluginID {
			return &p, nil
		}
	}
	return nil, nil
}

func (m *Manager) ours(p *plugin) bool { return resolve(p.Root) == resolve(m.Dir()) }

// resolve follows symbolic links, also when the last parts no longer exist.
func resolve(path string) string {
	path = filepath.Clean(path)
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	if dir := filepath.Dir(path); dir != path {
		return filepath.Join(resolve(dir), filepath.Base(path))
	}
	return path
}

func (m *Manager) run(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	stdout, stderr, err := m.Runner.Run(ctx, m.Herdr, args...)
	if err == nil {
		return stdout, nil
	}
	name := "herdr " + strings.Join(args, " ")
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", fmt.Errorf("%s did not finish within %s", name, commandTimeout)
	}
	if detail := message(stderr); detail != "" {
		return "", fmt.Errorf("%s failed: %s (%w)", name, detail, err)
	}
	return "", fmt.Errorf("%s failed: %w", name, err)
}

// message returns herdr's own explanation, which is JSON or plain text.
func message(stderr string) string {
	var answer struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(stderr), &answer) == nil && answer.Error.Message != "" {
		stderr = answer.Error.Message
	}
	return limit(stderr)
}

func limit(text string) string {
	r := []rune(strings.TrimSpace(termtext.Line(text)))
	if len(r) > maxDetail {
		r = append(r[:maxDetail], '…')
	}
	return string(r)
}

// writeManifest replaces the manifest in one step, because herdr may read it
// at any time.
func writeManifest(dir string, data []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".herdr-plugin-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // does nothing once the rename succeeds
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, "herdr-plugin.toml"))
}
