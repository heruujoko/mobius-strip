// Package herdr installs, removes and checks the mobius board as a mod of the
// herdr app (https://herdr.dev/app). The terminal herdr is another program.
package herdr

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/heruujoko/mobius-strip/internal/termtext"
)

const (
	program      = "herdr-app"
	markerName   = ".mobius-mod" // proves that the folder is ours; install.sh reads it too
	configName   = "config.js"
	configPrefix = "export const MOBIUS = "
	checkTimeout = 30 * time.Second
	maxDetail    = 500
)

//go:embed mod/*
var assets embed.FS

// State tells whether the mod is installed.
type State int

const (
	StateUnknown State = iota
	StateInstalled
	StateNotInstalled
)

// Runner runs herdr-app. setup.OSCmdRunner implements it.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (stdout string, stderr string, err error)
}

// Manager controls the mod for one user.
type Manager struct {
	AppDir   string // folder of the herdr app's settings and mods
	HerdrApp string // path of the herdr-app program, empty when it is missing
	Exe      string // program the mod runs; needed only by Install
	Version  string // version of mobius
	Runner   Runner
	Out      io.Writer
}

// AppDir returns the folder that the herdr app uses.
func AppDir(getenv func(string) string, home string) (string, error) {
	dir := getenv("HERDR_APP_HOME")
	if dir == "" {
		return filepath.Join(home, ".config", "herdr-app"), nil
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("HERDR_APP_HOME is %q, which is not an absolute path; correct or unset it", dir)
	}
	return filepath.Clean(dir), nil
}

// Find returns the herdr-app program, or nothing when it is missing. The app
// installs itself into ~/.local/bin, which PATH may lack.
func Find(home string, lookPath func(string) (string, error)) string {
	for _, name := range []string{program, filepath.Join(home, ".local", "bin", program)} {
		if path, err := lookPath(name); err == nil {
			return path
		}
	}
	return ""
}

// Dir is the folder of the mod.
func (m *Manager) Dir() string { return filepath.Join(m.AppDir, "mods", "mobius") }

type file struct {
	name string
	data []byte
}

// embedded returns the files that are the same on every machine. main.js is
// last, because the app loads the mod when it changes.
func embedded() []file {
	entries, err := fs.ReadDir(assets, "mod")
	if err != nil {
		panic(err)
	}
	var files []file
	for _, e := range entries {
		data, err := assets.ReadFile("mod/" + e.Name())
		if err != nil {
			panic(err)
		}
		files = append(files, file{e.Name(), data})
	}
	slices.SortStableFunc(files, func(a, b file) int {
		switch {
		case a.name == "main.js":
			return 1
		case b.name == "main.js":
			return -1
		}
		return 0
	})
	return files
}

// config is the module that tells the mod where mobius is. A JSON string is
// also a JavaScript string, so any path is safe in it.
func config(exe string) ([]byte, error) {
	// The app's PATH may lack the install folder, so the path must be absolute.
	if !filepath.IsAbs(exe) || !utf8.ValidString(exe) {
		return nil, fmt.Errorf("the mobius program path %q is not a valid absolute path; install mobius elsewhere", exe)
	}
	path, err := json.Marshal(exe)
	if err != nil {
		return nil, err
	}
	return []byte(configPrefix + string(path) + ";\n"), nil
}

// folder tells what is at Dir: nothing, our mod, or something else.
type folder int

const (
	folderAbsent folder = iota
	folderOurs
	folderForeign
)

func (m *Manager) folder() (folder, error) {
	info, err := os.Lstat(m.Dir())
	if errors.Is(err, fs.ErrNotExist) {
		return folderAbsent, nil
	}
	if err != nil {
		return folderForeign, fmt.Errorf("look at the mod; check the permissions of %s: %w", m.AppDir, err)
	}
	if !info.IsDir() { // also a symbolic link
		return folderForeign, nil
	}
	marker, err := os.Lstat(filepath.Join(m.Dir(), markerName))
	if errors.Is(err, fs.ErrNotExist) || err == nil && !marker.Mode().IsRegular() {
		return folderForeign, nil
	}
	if err != nil {
		return folderForeign, fmt.Errorf("look at the mod; check the permissions of %s: %w", m.Dir(), err)
	}
	return folderOurs, nil
}

// Install writes the mod. Repeating it refreshes the files that changed.
func (m *Manager) Install(ctx context.Context) error {
	if info, err := os.Stat(m.AppDir); m.HerdrApp == "" && (err != nil || !info.IsDir()) {
		return errors.New("the herdr app was not found; install it from https://herdr.dev/app, then try again (the terminal herdr is another program)")
	}
	cfg, err := config(m.Exe)
	if err != nil {
		return err
	}
	state, err := m.folder()
	if err != nil {
		return err
	}
	if state == folderForeign {
		return fmt.Errorf("%s exists but was not made by mobius; move it away, then try again (nothing was changed)", m.Dir())
	}
	if err := m.write(state, append([]file{{configName, cfg}}, embedded()...)); err != nil {
		return fmt.Errorf("write the mod; check the permissions of %s, then run \"mobius herdr install\" again: %w", m.Dir(), err)
	}
	if err := m.check(ctx); err != nil {
		return err
	}
	fmt.Fprint(m.Out, `Installed the mobius board in the herdr app.

To open it, press ctrl-shift-p for the command palette and type "mobius".
It offers the board beside the terminal and in a tab.
To open it with a key, add this to the "global" section of keys.json:

  "ctrl-shift-m": {"command": "pane.split", "args": {"direction": "right", "mod": "mobius", "props": {"beside": true}}}

`)
	return nil
}

func (m *Manager) write(state folder, files []file) error {
	dir := m.Dir()
	// The first line is the version, the others name our files, so that a later
	// version can remove those it no longer has.
	marker := m.Version + "\n"
	for _, f := range files {
		marker += f.name + "\n"
	}
	var old []string
	if state == folderAbsent {
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return err
		}
		if err := os.Mkdir(dir, 0o755); err != nil {
			return err
		}
		if err := writeFile(dir, file{markerName, []byte(marker)}); err != nil {
			os.Remove(dir) // without the marker it would count as foreign
			return err
		}
	} else {
		data, err := os.ReadFile(filepath.Join(dir, markerName))
		if err != nil {
			return err
		}
		old = strings.Split(string(data), "\n")[1:]
	}
	for _, f := range files {
		if err := writeFile(dir, f); err != nil {
			return err
		}
	}
	for _, name := range old {
		if name == "" || name == "." || name == ".." || name != filepath.Base(name) ||
			slices.ContainsFunc(files, func(f file) bool { return f.name == name }) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return writeFile(dir, file{markerName, []byte(marker)})
}

// check lets the app load the mod once, which finds a mod that this version of
// the app cannot run.
func (m *Manager) check(ctx context.Context) error {
	if m.HerdrApp == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	stdout, stderr, err := m.Runner.Run(ctx, m.HerdrApp, "check", m.Dir())
	if err == nil {
		return nil
	}
	const hint = `the files were kept; update the herdr app and mobius, then run "mobius herdr install" again`
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s check did not finish within %s; %s", program, checkTimeout, hint)
	}
	if detail := limit(stderr + "\n" + stdout); detail != "" {
		return fmt.Errorf("%s check failed: %s (%w); %s", program, detail, err, hint)
	}
	return fmt.Errorf("%s check failed: %w; %s", program, err, hint)
}

// Uninstall removes the mod. A missing mod is a success.
func (m *Manager) Uninstall() error {
	state, err := m.folder()
	if err != nil {
		return err
	}
	switch state {
	case folderAbsent:
		fmt.Fprintln(m.Out, "The mobius board is not installed in the herdr app; nothing to remove.")
		return nil
	case folderForeign:
		fmt.Fprintf(m.Out, "%s was not made by mobius; it was left alone.\n", m.Dir())
		return nil
	}
	// Renamed first: an interrupted removal must not leave a folder without its
	// marker. install.sh does the same.
	trash := filepath.Join(filepath.Dir(m.Dir()), ".mobius-removed")
	err = os.RemoveAll(trash)
	if err == nil {
		err = os.Rename(m.Dir(), trash)
	}
	if err == nil {
		err = os.RemoveAll(trash)
	}
	if err != nil {
		return fmt.Errorf("remove the mod; check the permissions of %s: %w", filepath.Dir(m.Dir()), err)
	}
	fmt.Fprintln(m.Out, "Removed the mobius board from the herdr app. A key in keys.json is yours to remove.")
	return nil
}

// Status reports whether the mod is installed and can work.
func (m *Manager) Status() (State, error) {
	state, err := m.folder()
	if err != nil {
		return StateUnknown, err
	}
	if state != folderOurs {
		return StateNotInstalled, nil
	}
	const repair = `run "mobius herdr install" to repair it`
	for _, f := range embedded() {
		if !same(filepath.Join(m.Dir(), f.name), f.data) {
			return StateUnknown, fmt.Errorf("the mod is installed, but %s is missing or from another version of mobius; %s", f.name, repair)
		}
	}
	data, err := os.ReadFile(filepath.Join(m.Dir(), configName))
	var exe string
	path, found := strings.CutPrefix(strings.TrimSuffix(string(data), ";\n"), configPrefix)
	if err != nil || !found || json.Unmarshal([]byte(path), &exe) != nil {
		return StateUnknown, fmt.Errorf("the mod is installed, but %s is missing or damaged; %s", configName, repair)
	}
	if info, err := os.Stat(exe); err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return StateUnknown, fmt.Errorf("the mod is installed, but its program %s no longer exists or cannot run; %s", termtext.Line(exe), repair)
	}
	return StateInstalled, nil
}

// Foreign tells whether something else has the place of the mod.
func (m *Manager) Foreign() bool {
	state, err := m.folder()
	return err == nil && state == folderForeign
}

func limit(text string) string {
	r := []rune(strings.TrimSpace(termtext.Line(text)))
	if len(r) > maxDetail {
		r = append(r[:maxDetail], '…')
	}
	return string(r)
}

func same(path string, data []byte) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	got, err := os.ReadFile(path)
	return err == nil && bytes.Equal(got, data)
}

// writeFile replaces a file in one step, because the app may read it at any
// time. It leaves an equal file alone, so that the app does not reload.
func writeFile(dir string, f file) error {
	path := filepath.Join(dir, f.name)
	if same(path, f.data) {
		return nil
	}
	tmp, err := os.CreateTemp(dir, ".mobius-*.tmp") // the app ignores hidden files
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // does nothing once the rename succeeds
	_, err = tmp.Write(f.data)
	if chmodErr := tmp.Chmod(0o644); err == nil {
		err = chmodErr
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
