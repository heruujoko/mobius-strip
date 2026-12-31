package integration

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// These tests run the real install.sh against a local fake release server,
// with a temporary HOME and a PATH that holds only stubs and links to the
// standard tools the script may use. Nothing here touches the real network,
// home folder or service manager.
//
// INSTALL_TEST_SHELL selects the shell that runs the script (default "sh").
// The script reads a terminal path from MOBIUS_INSTALL_TTY (undocumented,
// test-only), so the "ask" cases do not need a pseudo-terminal.

const (
	oldVersion  = "v1.0.0"
	testVersion = "v1.2.3"

	linuxMobius  = "mobius_linux_amd64.tar.gz"
	linuxDesktop = "mobius-desktop_linux_amd64.tar.gz"
)

// stubMobius has the installed program's fixed interface. It logs service and
// herdr calls, the latter with its version and whether the window is there,
// captures standard input, and installs a plugin that is only a marker file.
// MOBIUS_TEST_HERDR_DO runs before that.
func stubMobius(version string) string {
	return `#!/bin/sh
cat >>"$MOBIUS_TEST_LOG.stdin"
case "$1" in
version) echo "mobius ` + version + `" ;;
service)
	echo "service $2" >>"$MOBIUS_TEST_LOG"
	case "$2" in
	install) exit "${MOBIUS_TEST_INSTALL_RC:-0}" ;;
	uninstall) exit "${MOBIUS_TEST_UNINSTALL_RC:-0}" ;;
	status) exit "${MOBIUS_TEST_STATUS:-4}" ;;
	esac
	;;
herdr)
	# Like the real one, an older mobius exits 1 for a command it does not know.
	[ -z "${MOBIUS_TEST_NO_HERDR:-}" ] || exit 1
	window="no window"
	[ ! -e "${0%/*}/mobius-desktop" ] || window=window
	echo "herdr $2, ` + version + `, $window" >>"$MOBIUS_TEST_LOG"
	plugin=${HERDR_APP_HOME:-$HOME/.config/herdr-app}/mods/mobius
	eval "${MOBIUS_TEST_HERDR_DO:-}"
	echo "add this shortcut"
	mkdir -p "$plugin" && echo v1 >"$plugin/.mobius-mod"
	;;
esac
`
}

func stubDesktop(version string) string { return "#!/bin/sh\necho desktop " + version + "\n" }

// mvStub runs `before` with $last set to the destination, then the real mv.
func mvStub(before string) string {
	return "#!/bin/sh\nfor last in \"$@\"; do :; done\n" + before + "\nexec /bin/mv \"$@\"\n"
}

// logRemoval makes mv log the version of mobius, and whether the window is
// there, when the script removes the plugin.
const logRemoval = `case "$last" in */.mobius-removed)
	window="no window"
	[ ! -e "$MOBIUS_INSTALL_DIR/mobius-desktop" ] || window=window
	echo "plugin removed, $("$MOBIUS_INSTALL_DIR/mobius" version </dev/null), $window" >>"$MOBIUS_TEST_LOG" ;;
esac`

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, []byte(body), mode))
}

func contains(t *testing.T, what, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			t.Errorf("%s does not contain %q:\n%s", what, sub, s)
		}
	}
}

func lacks(t *testing.T, what, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			t.Errorf("%s contains %q:\n%s", what, sub, s)
		}
	}
}

// --- fake releases ---

// file is a regular executable archive entry.
func file(name, body string) tar.Header {
	return tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(body)),
		PAXRecords: map[string]string{"TEST.body": body}}
}

func makeTarGz(t *testing.T, entries ...tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, h := range entries {
		body := h.PAXRecords["TEST.body"]
		h.PAXRecords = nil
		must(t, tw.WriteHeader(&h))
		_, err := tw.Write([]byte(body))
		must(t, err)
	}
	must(t, tw.Close())
	must(t, gz.Close())
	return buf.Bytes()
}

type release struct {
	version string
	files   map[string][]byte
}

func newRelease(t *testing.T, version string) *release {
	t.Helper()
	r := &release{version: version, files: map[string][]byte{}}
	for _, system := range []string{"linux_amd64", "linux_arm64", "darwin_amd64", "darwin_arm64"} {
		// The trailing comment tells the systems' files apart.
		r.files["mobius_"+system+".tar.gz"] = makeTarGz(t,
			file("mobius", stubMobius(version)+"# "+system+"\n"), file("LICENSE", "license\n"))
		r.files["mobius-desktop_"+system+".tar.gz"] = makeTarGz(t,
			file("mobius-desktop", stubDesktop(version)), file("LICENSE", "license\n"))
	}
	r.sums()
	return r
}

// sums regenerates checksums.txt from the current files.
func (r *release) sums() {
	delete(r.files, "checksums.txt")
	var b strings.Builder
	for name, body := range r.files {
		fmt.Fprintf(&b, "%x  %s\n", sha256.Sum256(body), name)
	}
	r.files["checksums.txt"] = []byte(b.String())
}

// repack replaces the Linux daemon archive and keeps its checksum valid.
func (r *release) repack(archive []byte) {
	r.files[linuxMobius] = archive
	r.sums()
}

func (r *release) damage(name string) { r.files[name][len(r.files[name])-1] ^= 0xff }

// editSums rewrites checksums.txt; edit gets the Linux daemon's own line.
func (r *release) editSums(edit func(all, line string) string) {
	all := string(r.files["checksums.txt"])
	line := regexp.MustCompile(`(?m)^\w+  ` + regexp.QuoteMeta(linuxMobius) + `\n`).FindString(all)
	r.files["checksums.txt"] = []byte(edit(all, line))
}

// --- sandbox ---

type testEnv struct {
	t                           *testing.T
	root, home, dir, tmp, stubs string
	log, app                    string            // app is the folder of the herdr app; it need not exist
	vars                        map[string]string // an empty value means unset
	requests                    atomic.Int64
}

type result struct {
	out, err string
	code     int
}

// tools is everything from the system that install.sh and the stubs may use.
var tools = []string{"sh", "curl", "tar", "gzip", "awk", "cat", "chmod", "cmp", "cp", "grep",
	"ls", "mkdir", "mktemp", "mv", "rm", "sed", "sleep", "touch", "tr"}

func systemTool(name string) string {
	for _, d := range []string{"/usr/bin", "/bin"} {
		if p := filepath.Join(d, name); isExecutable(p) {
			return p
		}
	}
	p, _ := exec.LookPath(name)
	return p
}

func isExecutable(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0
}

// newTestEnv makes the sandbox and serves testVersion as the latest release.
func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell required")
	}
	root := t.TempDir()
	at := func(name string) string { return filepath.Join(root, name) }
	e := &testEnv{t: t, root: root, home: at("home"), dir: at("install"), tmp: at("tmp"), stubs: at("stubs"), log: at("calls.log"), app: at("herdr-app")}
	e.vars = map[string]string{
		"HOME": e.home, "PATH": e.stubs, "TMPDIR": e.tmp, "LC_ALL": "C",
		"MOBIUS_TEST_LOG": e.log, "MOBIUS_INSTALL_DIR": e.dir, "HERDR_APP_HOME": e.app, "MOBIUS_INSTALL_TTY": at("no-such-terminal"),
	}
	for _, d := range []string{e.home, e.tmp, e.stubs} {
		must(t, os.MkdirAll(d, 0o700))
	}
	sha := "sha256sum"
	if systemTool(sha) == "" {
		sha = "shasum"
	}
	for _, tool := range append([]string{sha}, tools...) {
		p := systemTool(tool)
		if p == "" {
			t.Skipf("%s required", tool)
		}
		must(t, os.Symlink(p, filepath.Join(e.stubs, tool)))
	}
	e.stub("uname", `#!/bin/sh
case "$1" in
-m) echo "${FAKE_UNAME_M:-x86_64}" ;;
*) echo "${FAKE_UNAME_S:-Linux}" ;;
esac
`)
	e.stub("claude", "#!/bin/sh\n")
	e.stub("gh", "#!/bin/sh\n")
	e.stub("ldd", `#!/bin/sh
[ -z "${FAKE_LDD_MISSING:-}" ] || echo "	libwebkit2gtk-4.1.so.0 => not found"
`)
	e.stub("herdr-app", "#!/bin/sh\n")
	writeFile(t, filepath.Join(e.home, ".mobius", "mobius.toml"), "secret = \"x\"\n", 0o600)
	writeFile(t, filepath.Join(e.home, ".mobius", "logs", "outer.log"), "log\n", 0o600)
	e.serve(testVersion, newRelease(t, testVersion))
	return e
}

// serve replaces the release server. /latest redirects to latest, if set.
func (e *testEnv) serve(latest string, rels ...*release) {
	e.t.Helper()
	files := map[string][]byte{}
	for _, rel := range rels {
		for name, body := range rel.files {
			files["/download/"+rel.version+"/"+name] = body
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.requests.Add(1)
		if r.URL.Path == "/latest" && latest != "" {
			http.Redirect(w, r, "/tag/"+latest, http.StatusFound)
		} else if body, ok := files[r.URL.Path]; ok {
			w.Write(body)
		} else {
			http.NotFound(w, r)
		}
	}))
	e.t.Cleanup(srv.Close)
	e.vars["MOBIUS_RELEASE_URL"] = srv.URL
}

// stub replaces a tool. It removes the old one first, which may be a link to the real tool.
func (e *testEnv) stub(name, body string) {
	e.t.Helper()
	e.unstub(name)
	writeFile(e.t, filepath.Join(e.stubs, name), body, 0o755)
}

func (e *testEnv) unstub(names ...string) {
	for _, name := range names {
		os.Remove(filepath.Join(e.stubs, name))
	}
}

// answer makes the script find a terminal with this typed on it.
func (e *testEnv) answer(typed string) {
	e.vars["MOBIUS_INSTALL_TTY"] = filepath.Join(e.root, "tty")
	writeFile(e.t, e.vars["MOBIUS_INSTALL_TTY"], typed, 0o600)
}

// seed writes previously installed programs.
func (e *testEnv) seed(withDesktop bool) {
	writeFile(e.t, filepath.Join(e.dir, "mobius"), stubMobius(oldVersion), 0o755)
	if withDesktop {
		writeFile(e.t, filepath.Join(e.dir, "mobius-desktop"), stubDesktop(oldVersion), 0o755)
	}
}

// installed is the UI in place: "headless", "desktop", "herdr" or "desktop+herdr".
func (e *testEnv) installed() string {
	var uis []string
	for ui, path := range map[string]string{"desktop": filepath.Join(e.dir, "mobius-desktop"), "herdr": e.marker()} {
		if _, err := os.Stat(path); err == nil {
			uis = append(uis, ui)
		}
	}
	if len(uis) == 0 {
		return "headless"
	}
	slices.Sort(uis)
	return strings.Join(uis, "+")
}

// seedUI is seed for a UI as installed describes it.
func (e *testEnv) seedUI(ui string) {
	e.seed(strings.Contains(ui, "desktop"))
	if strings.Contains(ui, "herdr") {
		writeFile(e.t, e.marker(), "v1\n", 0o600)
		writeFile(e.t, filepath.Join(e.app, "mods", "mobius", "main.js"), "x", 0o600)
	}
}

func (e *testEnv) marker() string { return filepath.Join(e.app, "mods", "mobius", ".mobius-mod") }

func (e *testEnv) command(ctx context.Context, args ...string) *exec.Cmd {
	shell := os.Getenv("INSTALL_TEST_SHELL")
	if shell == "" {
		shell = "sh"
	}
	cmd := exec.CommandContext(ctx, shell, args...)
	cmd.Dir = e.root
	for k, v := range e.vars {
		if v != "" {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	// Its own process group, as in a terminal, so signals reach the children too.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd
}

func (e *testEnv) exec(stdin []byte, args ...string) result {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := e.command(ctx, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		e.t.Fatal(err)
	}
	return result{out.String(), errOut.String(), cmd.ProcessState.ExitCode()}
}

func (e *testEnv) run(args ...string) result {
	e.t.Helper()
	return e.exec(nil, append([]string{scriptPath(e.t)}, args...)...)
}

// pipe feeds the script on standard input, as `curl | sh` does.
func (e *testEnv) pipe(script []byte, args ...string) result {
	e.t.Helper()
	return e.exec(script, append([]string{"-s", "--"}, args...)...)
}

func scriptPath(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs("../../install.sh")
	must(t, err)
	return p
}

func readScript(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(scriptPath(t))
	must(t, err)
	return string(b)
}

func (e *testEnv) calls() string {
	b, _ := os.ReadFile(e.log)
	return string(b)
}

// snapshot describes every file under root: name, mode and contents.
func snapshot(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s %v", strings.TrimPrefix(p, root), info.Mode())
		if info.Mode().IsRegular() {
			body, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, " %s", body)
		}
		b.WriteString("\n")
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return "absent"
	}
	must(t, err)
	return b.String()
}

// wantPrograms checks that the install folder holds exactly these programs
// (no LICENSE, no staging files), executable and at this version.
func (e *testEnv) wantPrograms(version string, names ...string) {
	e.t.Helper()
	entries, _ := os.ReadDir(e.dir)
	var got []string
	for _, x := range entries {
		got = append(got, x.Name())
	}
	if strings.Join(got, " ") != strings.Join(names, " ") {
		e.t.Errorf("install folder = %v, want %v", got, names)
		return
	}
	for _, name := range names {
		p := filepath.Join(e.dir, name)
		if !isExecutable(p) {
			e.t.Errorf("%s is not executable", name)
		}
		body, err := os.ReadFile(p)
		must(e.t, err)
		contains(e.t, name, string(body), version)
	}
}

// --- scenarios ---

// scenario is one run of the script. Every run must also leave the home folder
// (with ~/.mobius) alone, clean up its temporary files and print no colour codes.
type scenario struct {
	name  string
	seed  string // programs installed before: "", "mobius" or "both"
	vars  map[string]string
	setup func(e *testEnv)
	args  string // split at spaces

	code     int
	out, err []string // must appear on that stream
	not      []string // must appear on neither
	calls    []string // service calls that must happen
	notCalls []string // and must not

	unchanged bool   // the install folder is as before, and no service or plugin was changed
	offline   bool   // nothing was requested from the server
	version   string // otherwise, the installed version (default testVersion)
	window    bool   // and whether the window is there too
	check     func(e *testEnv, r result)
}

func runScenarios(t *testing.T, cases []scenario) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newTestEnv(t)
			if c.seed != "" {
				e.seed(c.seed == "both")
			}
			for k, v := range c.vars {
				e.vars[k] = v
			}
			if c.setup != nil {
				c.setup(e)
			}
			before, home, app := snapshot(t, e.dir), snapshot(t, e.home), snapshot(t, e.app)

			r := e.run(strings.Fields(c.args)...)

			if r.code != c.code {
				t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", r.code, c.code, r.out, r.err)
			}
			contains(t, "stdout", r.out, c.out...)
			contains(t, "stderr", r.err, c.err...)
			lacks(t, "output", r.out+r.err, append(c.not, "\x1b")...)
			contains(t, "calls", e.calls(), c.calls...)
			lacks(t, "calls", e.calls(), c.notCalls...)
			if got := snapshot(t, e.home); got != home {
				t.Errorf("home folder changed:\nbefore:\n%s\nafter:\n%s", home, got)
			}
			if got := snapshot(t, e.tmp); strings.Count(got, "\n") != 1 {
				t.Errorf("temporary files left:\n%s", got)
			}
			if n := e.requests.Load(); c.offline && n != 0 {
				t.Errorf("%d downloads, want none", n)
			}
			switch {
			case c.unchanged:
				if got := snapshot(t, e.dir); got != before {
					t.Errorf("install folder changed:\nbefore:\n%s\nafter:\n%s", before, got)
				}
				if got := snapshot(t, e.app); got != app {
					t.Errorf("herdr app folder changed:\nbefore:\n%s\nafter:\n%s", app, got)
				}
				lacks(t, "calls", e.calls(), "service", "herdr")
			case c.check == nil:
				version, names := testVersion, []string{"mobius"}
				if c.version != "" {
					version = c.version
				}
				if c.window {
					names = append(names, "mobius-desktop")
				}
				e.wantPrograms(version, names...)
			}
			if c.check != nil {
				c.check(e, r)
			}
		})
	}
}

func TestInstallArguments(t *testing.T) {
	t.Parallel()
	cases := []scenario{
		{name: "help", args: "--help", unchanged: true, offline: true,
			out: []string{"--ui UI", "desktop", "herdr", "headless", "--service", "--version", "--uninstall", "--help", "MOBIUS_INSTALL_DIR", "MOBIUS_RELEASE_URL"}},
		{name: "relative install folder", args: "--ui headless", vars: map[string]string{"MOBIUS_INSTALL_DIR": "relative/bin"},
			code: 1, err: []string{"absolute", "MOBIUS_INSTALL_DIR"}, unchanged: true, offline: true},
		{name: "version suffix", args: "--ui headless --version v1.2.3-rc.1", version: "v1.2.3-rc.1",
			setup: func(e *testEnv) { e.serve("", newRelease(e.t, "v1.2.3-rc.1")) }},
	}
	for name, args := range map[string]string{
		"two uis": "--ui desktop --ui headless", "two uis, joined": "--ui=headless --ui=herdr", "unknown option": "--frobnicate",
		"removed option":        "--no-ui",
		"version without value": "--version", "empty version": "--version=", "not a version": "--version latest",
		"two parts": "--version v1.2", "no v": "--version 1.2.3", "path in version": "--version v1.2.3/../../x",
		"stray word": "--version v1.2.3 x", "uninstall with ui": "--uninstall --ui desktop",
	} {
		cases = append(cases, scenario{name: name, args: args, code: 2, err: []string{"--help"}, unchanged: true, offline: true})
	}
	for name, args := range map[string]string{
		"ui without value": "--ui", "empty ui": "--ui=", "unknown ui": "--ui window", "unknown ui, joined": "--ui=Herdr",
		"option as ui": "--ui --service",
	} {
		cases = append(cases, scenario{name: name, args: args, code: 2, err: []string{"desktop, herdr or headless", "--help"}, unchanged: true, offline: true})
	}
	cases = append(cases,
		scenario{name: "same ui twice", args: "--ui headless --ui=headless"},
		scenario{name: "joined ui", args: "--ui=desktop", window: true})
	runScenarios(t, cases)

	// These hold white space, which scenario.args cannot.
	for _, version := range []string{"v1.2.3 x", "v1.2.3\n/../x"} {
		e := newTestEnv(t)
		if r := e.run("--ui", "headless", "--version", version); r.code != 2 || e.requests.Load() != 0 {
			t.Errorf("version %q: exit %d after %d downloads, want 2 and none", version, r.code, e.requests.Load())
		}
	}
}

func TestInstallDefaultFolderIsHomeLocalBin(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	e.vars["MOBIUS_INSTALL_DIR"] = ""
	e.dir = filepath.Join(e.home, ".local", "bin")
	if r := e.run("--ui", "headless"); r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.err)
	}
	e.wantPrograms(testVersion, "mobius")
}

const question = "Which UI do you want?"

func TestInstallFirstUI(t *testing.T) {
	t.Parallel()
	x11 := map[string]string{"DISPLAY": ":0"}
	mac := map[string]string{"FAKE_UNAME_S": "Darwin", "FAKE_UNAME_M": "arm64"}
	macSSH := map[string]string{"FAKE_UNAME_S": "Darwin", "FAKE_UNAME_M": "arm64", "SSH_CONNECTION": "1.2.3.4 5 6.7.8.9 22"}
	noHerdr := func(e *testEnv) { e.unstub("herdr-app") }
	is := func(ui string) func(*testEnv, result) {
		return func(e *testEnv, _ result) {
			if got := e.installed(); got != ui {
				e.t.Errorf("UI = %s, want %s", got, ui)
			}
			names := []string{"mobius"}
			if ui == "desktop" {
				names = append(names, "mobius-desktop")
			}
			e.wantPrograms(testVersion, names...)
		}
	}
	cases := []scenario{
		{name: "headless", args: "--ui headless", check: is("headless"), notCalls: []string{"herdr"},
			out: []string{"mobius " + testVersion, "UI: headless", "it prints the dashboard address (default http://127.0.0.1:7745)", "service install", "run this installer again"}, not: []string{"mobius-desktop", "mobius board"}},
		{name: "desktop", args: "--ui desktop", check: is("desktop"),
			out: []string{"UI: desktop window", "'mobius-desktop'", "run this installer again"}, not: []string{"mobius board", "7745"}},
		{name: "herdr", args: "--ui herdr", check: is("herdr"), calls: []string{"herdr install, " + testVersion + ", no window"},
			out: []string{"add this shortcut", "UI: herdr app plugin", "ctrl-shift-p", "\"mobius\"", "run this installer again"}, not: []string{"mobius-desktop", "7745"}},
		{name: "no terminal is headless", vars: x11, out: []string{"--ui desktop", "--ui herdr"}, not: []string{question}, check: is("headless")},
		{name: "option beats the terminal", args: "--ui headless", not: []string{question}, setup: func(e *testEnv) { e.answer("1\n") }, check: is("headless")},
		{name: "asked, three bad answers", setup: func(e *testEnv) { e.answer("4\nwindow\ny\n1\n") }, code: 2,
			out: []string{question}, err: []string{"nothing was changed", "--ui herdr"}, unchanged: true, offline: true},
	}
	for _, c := range []struct {
		name, typed string
		vars        map[string]string
		setup       func(*testEnv)
		def, ui     string
	}{
		{"1", "1\n", nil, nil, "2", "desktop"},
		{"2", "2\n", x11, nil, "1", "herdr"},
		{"3", "3\n", x11, nil, "1", "headless"},
		{"desktop", "desktop\n", nil, nil, "2", "desktop"},
		{"herdr", "Herdr\n", x11, nil, "1", "herdr"},
		{"headless", " HEADLESS \n", x11, nil, "1", "headless"},
		{"third answer counts", "y\n12\n3\n", x11, nil, "1", "headless"},
		{"end of file after junk", "maybe\n", x11, nil, "1", "desktop"},
		{"empty with a screen", "\n", x11, noHerdr, "1", "desktop"},
		{"empty with a wayland screen", "\n", map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, nil, "1", "desktop"},
		{"empty with herdr only", "\n", nil, nil, "2", "herdr"},
		{"empty with nothing", "\n", nil, noHerdr, "3", "headless"},
		{"end of file", "", nil, noHerdr, "3", "headless"},
		{"end of file with a screen", "", x11, nil, "1", "desktop"},
		{"empty on a mac", "\n", mac, nil, "1", "desktop"},
		{"empty on a mac over ssh", "\n", macSSH, nil, "2", "herdr"},
	} {
		s := scenario{name: "asked, " + c.name, vars: c.vars, check: is(c.ui), not: []string{"(installed)"},
			setup: func(e *testEnv) {
				e.answer(c.typed)
				if c.setup != nil {
					c.setup(e)
				}
			},
			out: []string{question, "Choice [" + c.def + "]: "}}
		if c.setup != nil {
			s.out = append(s.out, "2) Herdr app plugin (herdr app not found)\n")
		} else {
			s.not = append(s.not, "not found")
		}
		cases = append(cases, s)
	}
	runScenarios(t, cases)
}

// Every way from one UI to another, by option, by menu and without a choice.
func TestInstallSwitchUI(t *testing.T) {
	t.Parallel()
	uis := []string{"desktop", "herdr", "headless"}
	lines := map[string]string{"desktop": "1) Desktop window", "herdr": "2) Herdr app plugin", "headless": "3) Headless (background program and browser dashboard)"}
	var cases []scenario
	for _, from := range append(uis, "desktop+herdr") {
		// ends checks the result, and the new mobius's plugin calls with what they found.
		ends := func(to string) func(*testEnv, result) {
			var want []string
			if strings.Contains(to, "herdr") {
				// The window goes only after the plugin works.
				window := "no window"
				if strings.Contains(from, "desktop") {
					window = "window"
				}
				want = []string{"herdr install, " + testVersion + ", " + window}
			} else if strings.Contains(from, "herdr") {
				// The plugin goes only after the new programs are there.
				window := "no window"
				if to == "desktop" {
					window = "window"
				}
				want = []string{"plugin removed, mobius " + testVersion + ", " + window}
			}
			return func(e *testEnv, _ result) {
				if got := e.installed(); got != to {
					e.t.Errorf("UI = %s, want %s", got, to)
				}
				var got []string
				for _, line := range strings.Split(e.calls(), "\n") {
					if strings.HasPrefix(line, "herdr") || strings.HasPrefix(line, "plugin removed") {
						got = append(got, line)
					}
				}
				if !slices.Equal(got, want) {
					e.t.Errorf("plugin calls = %q, want %q", got, want)
				}
				names := []string{"mobius"}
				if strings.Contains(to, "desktop") {
					names = append(names, "mobius-desktop")
				}
				e.wantPrograms(testVersion, names...)
			}
		}
		seed := func(e *testEnv) { e.seedUI(from); e.stub("mv", mvStub(logRemoval)) }
		for i, to := range uis {
			cases = append(cases,
				scenario{name: from + " to " + to, args: "--ui " + to, setup: seed, check: ends(to), not: []string{question}},
				scenario{name: from + " to " + to + ", asked", check: ends(to), out: []string{question},
					setup: func(e *testEnv) { seed(e); e.answer(fmt.Sprintln(i + 1)) }})
		}
		def := from
		if from == "desktop+herdr" {
			def = "desktop"
		}
		asked := scenario{name: from + ", default", check: ends(def), vars: map[string]string{"DISPLAY": ":0"},
			setup: func(e *testEnv) { seed(e); e.answer("\n") },
			out:   []string{fmt.Sprintf("Choice [%d]: ", slices.Index(uis, def)+1)}}
		for _, ui := range uis {
			if strings.Contains(from, ui) {
				asked.out = append(asked.out, lines[ui]+" (installed)\n")
			} else {
				asked.out = append(asked.out, lines[ui]+"\n")
			}
		}
		cases = append(cases, asked,
			scenario{name: from + ", no terminal", setup: seed, check: ends(from), not: []string{question, "Remov"}, out: []string{"keeping the installed UI"}})
	}
	runScenarios(t, cases)
}

func TestInstallHerdrState(t *testing.T) {
	t.Parallel()
	const refreshed = "herdr install, " + testVersion
	noApp := func(e *testEnv) { e.unstub("herdr-app") }
	is := func(ui string) func(*testEnv, result) {
		return func(e *testEnv, _ result) {
			if got := e.installed(); got != ui {
				e.t.Errorf("UI = %s, want %s", got, ui)
			}
			if _, err := os.Stat(filepath.Join(e.app, "mods", ".mobius-removed")); err == nil {
				e.t.Error("the removed plugin is still there")
			}
		}
	}
	// foreign makes something at the plugin's place that is not ours.
	foreign := func(create func(e *testEnv, plugin string)) func(*testEnv) {
		return func(e *testEnv) {
			e.seed(true)
			must(e.t, os.MkdirAll(filepath.Join(e.app, "mods"), 0o755))
			create(e, filepath.Join(e.app, "mods", "mobius"))
		}
	}
	unmarked := foreign(func(e *testEnv, plugin string) { writeFile(e.t, filepath.Join(plugin, "main.js"), "theirs", 0o600) })
	linked := foreign(func(e *testEnv, plugin string) {
		writeFile(e.t, filepath.Join(e.app, "theirs", ".mobius-mod"), "v1\n", 0o600)
		must(e.t, os.Symlink(filepath.Join(e.app, "theirs"), plugin))
	})
	linkedMarker := foreign(func(e *testEnv, plugin string) {
		writeFile(e.t, filepath.Join(e.app, "keys.json"), "{}", 0o600)
		must(e.t, os.MkdirAll(plugin, 0o755))
		must(e.t, os.Symlink(filepath.Join(e.app, "keys.json"), filepath.Join(plugin, ".mobius-mod")))
	})
	cannotRemove := func(ui string) func(*testEnv) {
		return func(e *testEnv) {
			e.seedUI(ui)
			e.stub("mv", mvStub(`case "$last" in */.mobius-removed) exit 1 ;; esac`))
		}
	}
	notFound := []string{"the herdr app was not found", "https://herdr.dev/app", "Nothing was changed"}
	fails := map[string]string{"MOBIUS_TEST_HERDR_DO": "exit 1"}
	cases := []scenario{
		// The marker alone decides, whatever mobius can do.
		{name: "older mobius, kept", setup: func(e *testEnv) {
			e.seedUI("herdr")
			writeFile(e.t, filepath.Join(e.dir, "mobius"), "#!/bin/sh\nexit 1\n", 0o755)
		}, out: []string{"keeping the installed UI: herdr app plugin"}, calls: []string{refreshed}, check: is("herdr")},
		{name: "broken mobius, removed", args: "--ui headless", setup: func(e *testEnv) {
			e.seedUI("herdr")
			writeFile(e.t, filepath.Join(e.dir, "mobius"), "junk", 0o644)
		}, out: []string{"Removed the herdr app plugin."}, notCalls: []string{"herdr"}, check: is("headless")},
		{name: "missing mobius, removed", args: "--ui desktop", setup: func(e *testEnv) {
			e.seedUI("herdr")
			must(e.t, os.RemoveAll(e.dir))
		}, notCalls: []string{"herdr"}, check: is("desktop")},
		{name: "new mobius without the command, removed", args: "--ui headless", vars: map[string]string{"MOBIUS_TEST_NO_HERDR": "1"},
			setup: func(e *testEnv) { e.seedUI("herdr") }, check: is("headless")},
		{name: "left by an interrupted removal", args: "--ui headless", setup: func(e *testEnv) {
			e.seedUI("herdr")
			writeFile(e.t, filepath.Join(e.app, "mods", ".mobius-removed", "main.js"), "x", 0o600)
		}, check: is("headless")},

		{name: "herdr app missing", seed: "both", args: "--ui herdr", setup: noApp, code: 1, err: notFound, unchanged: true, offline: true},
		{name: "herdr app missing on a first install", args: "--ui herdr", setup: noApp, code: 1, err: notFound, unchanged: true, offline: true},
		{name: "herdr app missing, asked", seed: "both", setup: func(e *testEnv) { noApp(e); e.answer("2\n") }, code: 1, err: notFound, unchanged: true, offline: true},
		{name: "only the terminal herdr", args: "--ui herdr", setup: func(e *testEnv) { noApp(e); e.stub("herdr", "#!/bin/sh\n") },
			code: 1, err: notFound, unchanged: true, offline: true},
		{name: "relative app folder", args: "--ui herdr", vars: map[string]string{"HERDR_APP_HOME": "app"},
			code: 1, err: []string{"HERDR_APP_HOME", "absolute"}, unchanged: true, offline: true},
		{name: "relative app folder, other UI", args: "--ui headless", vars: map[string]string{"HERDR_APP_HOME": "app"}},
		{name: "app folder is enough", args: "--ui herdr", setup: func(e *testEnv) { noApp(e); must(e.t, os.MkdirAll(e.app, 0o755)) },
			calls: []string{refreshed}, check: is("herdr")},

		{name: "plugin install fails", seed: "both", args: "--ui herdr --service", vars: fails,
			code: 1, err: []string{"mobius herdr install", "run this installer again", "window was kept"}, not: []string{"Done."},
			calls: []string{"service install"}, check: is("desktop")},
		{name: "plugin install fails without a window", args: "--ui herdr", vars: fails,
			code: 1, err: []string{"mobius herdr install"}, not: []string{"window was kept"}},
		{name: "plugin refresh fails", setup: func(e *testEnv) { e.seedUI("desktop+herdr") }, vars: fails,
			code: 1, err: []string{"mobius herdr install"}, check: is("desktop+herdr")},
		{name: "plugin removal fails, to desktop", setup: cannotRemove("herdr"), args: "--ui desktop",
			code: 1, err: []string{"mobius herdr uninstall"}, not: []string{"Done."}, check: is("desktop+herdr")},
		{name: "plugin removal fails, to headless", setup: cannotRemove("herdr"), args: "--ui headless",
			code: 1, err: []string{"mobius herdr uninstall"}, check: is("herdr")},
		{name: "service fails, the plugin is installed", seed: "both", args: "--ui herdr --service", vars: map[string]string{"MOBIUS_TEST_INSTALL_RC": "1"},
			code: 1, err: []string{"service is not"}, calls: []string{refreshed}, check: is("herdr")},
		{name: "service and plugin fail", seed: "both", args: "--ui herdr --service",
			vars: map[string]string{"MOBIUS_TEST_INSTALL_RC": "1", "MOBIUS_TEST_HERDR_DO": "exit 1"},
			code: 1, err: []string{"service is not", "mobius herdr install"}, check: is("desktop")},
		{name: "window cannot be removed after the plugin works", seed: "mobius", args: "--ui herdr",
			setup: func(e *testEnv) { writeFile(e.t, filepath.Join(e.dir, "mobius-desktop", "file"), "x", 0o644) },
			code:  1, err: []string{"mobius-desktop", "by hand"}, check: func(*testEnv, result) {}},
		// The programs are replaced first, so their failure leaves the plugin alone.
		{name: "download fails", setup: func(e *testEnv) { e.seedUI("herdr"); e.serve(testVersion) }, args: "--ui desktop",
			code: 1, unchanged: true},
	}
	for name, setup := range map[string]func(*testEnv){"unmarked folder": unmarked, "linked folder": linked, "linked marker": linkedMarker} {
		var app string
		same := func(e *testEnv, _ result) {
			if got := snapshot(e.t, e.app); got != app {
				e.t.Errorf("changed:\n%s\nbefore:\n%s", got, app)
			}
		}
		cases = append(cases, scenario{name: name + " is not ours", args: "--ui headless",
			setup: func(e *testEnv) { setup(e); app = snapshot(e.t, e.app) }, not: []string{"herdr app plugin"}, check: same})
	}
	runScenarios(t, cases)

	t.Run("default app folder", func(t *testing.T) {
		t.Parallel()
		e := newTestEnv(t)
		e.vars["HERDR_APP_HOME"] = ""
		e.app = filepath.Join(e.home, ".config", "herdr-app")
		e.unstub("herdr-app")
		if r := e.run("--ui", "herdr"); r.code != 1 {
			t.Fatalf("exit %d without the app", r.code)
		}
		// PATH may lack the folder that the app installs itself into.
		writeFile(t, filepath.Join(e.home, ".local", "bin", "herdr-app"), "#!/bin/sh\n", 0o755)
		for _, ui := range []string{"herdr", "headless", "herdr"} {
			if r := e.run("--ui", ui); r.code != 0 || e.installed() != ui {
				t.Fatalf("exit %d, UI = %s, want %s: %s", r.code, e.installed(), ui, r.err)
			}
		}
		if r := e.run("--uninstall"); r.code != 0 || e.installed() != "headless" {
			t.Errorf("uninstall: exit %d, UI = %s: %s", r.code, e.installed(), r.err)
		}
	})
}

func TestInstallUpgradeAndService(t *testing.T) {
	t.Parallel()
	twoReleases := func(e *testEnv) { e.serve("v1.2.4", newRelease(e.t, "v1.2.3"), newRelease(e.t, "v1.2.4")) }
	installed, notInstalled := []string{"service install"}, []string{"service install"}
	runScenarios(t, []scenario{
		{name: "window is upgraded too", seed: "both", out: []string{"mobius " + oldVersion, testVersion}, window: true},
		{name: "no window is added", seed: "mobius"},
		{name: "headless removes the window", seed: "both", args: "--ui headless", out: []string{"Removed the desktop window."}},
		{name: "headless cannot remove the window", args: "--ui headless", seed: "mobius",
			setup: func(e *testEnv) {
				writeFile(e.t, filepath.Join(e.dir, "mobius-desktop", "file"), "a folder is not removed\n", 0o644)
			},
			err: []string{"could not remove", "mobius-desktop"}, not: []string{"Removed the desktop window."},
			check: func(e *testEnv, _ result) {
				if b, _ := os.ReadFile(filepath.Join(e.dir, "mobius")); !strings.Contains(string(b), testVersion) {
					e.t.Error("mobius was not upgraded")
				}
			}},
		{name: "latest follows the redirect", setup: twoReleases, args: "--ui headless", version: "v1.2.4"},
		{name: "explicit version beats latest", setup: twoReleases, args: "--ui headless --version v1.2.3", version: "v1.2.3"},

		{name: "service option", args: "--ui headless --service", calls: installed},
		{name: "running service is refreshed", seed: "mobius", vars: map[string]string{"MOBIUS_TEST_STATUS": "0"},
			calls: []string{"service status", "service install"}},
		{name: "stopped service is refreshed", seed: "mobius", vars: map[string]string{"MOBIUS_TEST_STATUS": "3"},
			calls: []string{"service status", "service install"}},
		{name: "absent service stays absent", seed: "mobius", vars: map[string]string{"MOBIUS_TEST_STATUS": "4"}, notCalls: notInstalled},
		// The programs match each other, so a service failure keeps them.
		{name: "service install fails", args: "--ui headless --service", vars: map[string]string{"MOBIUS_TEST_INSTALL_RC": "1"},
			code: 1, err: []string{"programs are installed", "service is not", "mobius service install"}},
		{name: "service refresh fails", seed: "both", vars: map[string]string{"MOBIUS_TEST_STATUS": "0", "MOBIUS_TEST_INSTALL_RC": "1"},
			code: 1, err: []string{"programs are installed", "service is not"}, window: true},
	})
}

func TestInstallFailuresLeaveOldProgramsUntouched(t *testing.T) {
	t.Parallel()
	var cases []scenario
	for _, c := range []struct {
		name, args, want string
		spoil            func(t *testing.T, r *release)
	}{
		{"bad checksum", "--ui headless", "checksum mismatch", func(_ *testing.T, r *release) { r.damage(linuxMobius) }},
		{"bad window checksum", "--ui desktop", "checksum mismatch", func(_ *testing.T, r *release) { r.damage(linuxDesktop) }},
		{"missing archive", "--ui headless", "download failed", func(_ *testing.T, r *release) { delete(r.files, linuxMobius) }},
		{"missing window archive", "--ui desktop", "download failed", func(_ *testing.T, r *release) { delete(r.files, linuxDesktop) }},
		{"missing checksums.txt", "--ui headless", "download failed", func(_ *testing.T, r *release) { delete(r.files, "checksums.txt") }},
		{"no checksum entry", "--ui headless", "no entry", func(_ *testing.T, r *release) {
			r.editSums(func(all, line string) string { return strings.Replace(all, line, "", 1) })
		}},
		{"only a longer name has a checksum", "--ui headless", "no entry", func(_ *testing.T, r *release) {
			r.editSums(func(all, _ string) string { return strings.Replace(all, "  "+linuxMobius, "  old-"+linuxMobius, 1) })
		}},
		{"duplicate checksum entry", "--ui headless", "2 entries", func(_ *testing.T, r *release) {
			r.editSums(func(all, line string) string { return all + line })
		}},
		{"malformed checksum", "--ui headless", "malformed", func(_ *testing.T, r *release) {
			r.editSums(func(_, _ string) string { return "nothex  " + linuxMobius + "\n" })
		}},
		{"program is a symlink", "--ui headless", "regular file", func(t *testing.T, r *release) {
			r.repack(makeTarGz(t, tar.Header{Name: "mobius", Typeflag: tar.TypeSymlink, Linkname: "/bin/sh"}))
		}},
		{"program not at the top level", "--ui headless", "top level", func(t *testing.T, r *release) {
			r.repack(makeTarGz(t, file("sub/mobius", "x"), file("LICENSE", "l")))
		}},
		{"program twice", "--ui headless", "more than once", func(t *testing.T, r *release) {
			r.repack(makeTarGz(t, file("mobius", "x"), file("mobius", "y")))
		}},
		{"not an archive", "--ui headless", "archive", func(_ *testing.T, r *release) { r.repack([]byte("not a tarball")) }},
		{"program does not run", "--ui headless", "does not run", func(t *testing.T, r *release) {
			r.repack(makeTarGz(t, file("mobius", "#!/bin/sh\nexit 1\n")))
		}},
	} {
		cases = append(cases, scenario{name: c.name, seed: "both", args: c.args, code: 1, err: []string{c.want}, unchanged: true,
			setup: func(e *testEnv) {
				rel := newRelease(e.t, testVersion)
				c.spoil(e.t, rel)
				e.serve(testVersion, rel)
			}})
	}
	cases = append(cases,
		scenario{name: "first install creates no folder", args: "--ui headless", code: 1, err: []string{"checksum"}, unchanged: true,
			setup: func(e *testEnv) {
				rel := newRelease(e.t, testVersion)
				rel.damage(linuxMobius)
				e.serve(testVersion, rel)
			}},
		scenario{name: "latest does not redirect", seed: "mobius", args: "--ui headless", code: 1, err: []string{"--version"}, unchanged: true,
			setup: func(e *testEnv) { e.serve("", newRelease(e.t, testVersion)) }},
		scenario{name: "latest is not a version", args: "--ui headless", code: 1, err: []string{"nightly"}, unchanged: true,
			setup: func(e *testEnv) { e.serve("nightly", newRelease(e.t, testVersion)) }},
	)
	for name, vars := range map[string]map[string]string{
		"operating system": {"FAKE_UNAME_S": "FreeBSD"},
		"processor":        {"FAKE_UNAME_M": "riscv64"},
	} {
		for _, seed := range []string{"both", ""} {
			cases = append(cases, scenario{name: "unsupported " + name + " over " + seed, seed: seed, args: "--ui desktop", vars: vars,
				code: 1, err: []string{"unsupported " + name}, unchanged: true, offline: true})
		}
	}
	runScenarios(t, cases)
}

func TestInstallSupportedSystems(t *testing.T) {
	t.Parallel()
	var cases []scenario
	for _, c := range [][3]string{
		{"Linux", "x86_64", "linux_amd64"}, {"Linux", "aarch64", "linux_arm64"},
		{"Darwin", "x86_64", "darwin_amd64"}, {"Darwin", "arm64", "darwin_arm64"},
	} {
		cases = append(cases, scenario{name: c[2], args: "--ui headless", vars: map[string]string{"FAKE_UNAME_S": c[0], "FAKE_UNAME_M": c[1]},
			check: func(e *testEnv, _ result) { e.wantPrograms("# "+c[2], "mobius") }})
	}
	runScenarios(t, cases)
}

func TestInstallMissingMacOSArchive(t *testing.T) {
	t.Parallel()
	linuxOnly := func(e *testEnv) {
		rel := newRelease(e.t, testVersion)
		for name := range rel.files {
			if strings.Contains(name, "_darwin_") {
				delete(rel.files, name)
			}
		}
		rel.sums()
		e.serve(testVersion, rel)
	}
	missingLinux := func(e *testEnv) {
		rel := newRelease(e.t, testVersion)
		delete(rel.files, linuxMobius)
		rel.sums()
		e.serve(testVersion, rel)
	}
	runScenarios(t, []scenario{
		{name: "darwin with linux-only release", args: "--ui headless",
			vars: map[string]string{"FAKE_UNAME_S": "Darwin", "FAKE_UNAME_M": "arm64"},
			setup: linuxOnly, code: 1, unchanged: true,
			err: []string{"download failed", "no macOS programs yet", "build from source", "README"}},
		{name: "linux missing archive does not mention macOS", args: "--ui headless",
			setup: missingLinux, code: 1, unchanged: true,
			err: []string{"download failed"}, not: []string{"macOS"}},
	})
}

func TestInstallExtractsOnlyTheProgram(t *testing.T) {
	t.Parallel()
	pack := func(entries ...tar.Header) func(e *testEnv) {
		return func(e *testEnv) {
			rel := newRelease(e.t, testVersion)
			rel.repack(makeTarGz(e.t, entries...))
			e.serve(testVersion, rel)
		}
	}
	program := stubMobius(testVersion)
	runScenarios(t, []scenario{
		{name: "leading dot slash", args: "--ui headless", setup: pack(file("./mobius", program))},
		{name: "entries outside the folder", args: "--ui headless",
			setup: func(e *testEnv) {
				pack(file("../evil", "x"), file(filepath.Join(e.root, "evil"), "x"), file("mobius", program), file("LICENSE", "l"))(e)
			},
			check: func(e *testEnv, _ result) {
				e.wantPrograms(testVersion, "mobius")
				if _, err := os.Stat(filepath.Join(e.root, "evil")); err == nil {
					e.t.Error("extracted a file outside the install folder")
				}
			}},
	})
}

func TestInstallReplaceFailures(t *testing.T) {
	t.Parallel()
	failWindow := `case "$last" in */mobius-desktop) echo "mv: simulated failure" >&2; exit 1 ;; esac`
	failDaemon := `case "$last" in */mobius) echo "mv: simulated failure" >&2; exit 1 ;; esac`
	failWindowAndRestore := failWindow + `
case "$*" in *.mobius.old.*) echo "mv: simulated failure" >&2; exit 1 ;; esac`
	mv := func(before string) func(*testEnv) { return func(e *testEnv) { e.stub("mv", mvStub(before)) } }
	runScenarios(t, []scenario{
		{name: "window fails, daemon is restored", seed: "both", args: "--ui desktop", setup: mv(failWindow),
			code: 1, err: []string{"mobius-desktop", "restored"}, unchanged: true},
		{name: "window fails on a first install", args: "--ui desktop", setup: mv(failWindow),
			code: 1, err: []string{"mobius-desktop"}, check: func(e *testEnv, _ result) { e.wantPrograms("") }},
		{name: "daemon fails", seed: "mobius", args: "--ui headless", setup: mv(failDaemon), code: 1, err: []string{"untouched"}, unchanged: true},
		{name: "restoring fails, the backup is kept", seed: "both", args: "--ui desktop", setup: mv(failWindowAndRestore),
			code: 1, not: []string{"were restored"},
			check: func(e *testEnv, r result) {
				kept, _ := filepath.Glob(filepath.Join(e.dir, ".mobius.old.*"))
				if len(kept) != 1 {
					e.t.Fatalf("backups = %v, want one; stderr:\n%s", kept, r.err)
				}
				contains(e.t, "stderr", r.err, kept[0])
				body, err := os.ReadFile(kept[0])
				must(e.t, err)
				contains(e.t, "backup", string(body), oldVersion)
				if other, _ := filepath.Glob(filepath.Join(e.dir, ".mobius*")); len(other) != 1 {
					e.t.Errorf("hidden files = %v, want only the backup", other)
				}
			}},
		{name: "folder is not writable", seed: "mobius", args: "--ui headless", code: 1, err: []string{"install", "permissions"}, unchanged: true,
			setup: func(e *testEnv) {
				if os.Geteuid() == 0 {
					e.t.Skip("root ignores permissions")
				}
				must(e.t, os.Chmod(e.dir, 0o555))
				e.t.Cleanup(func() { os.Chmod(e.dir, 0o755) })
			}},
	})
}

// A signal goes to the whole process group, as Ctrl-C or a closed terminal does. The stubs send it
// themselves, so it lands at an exact point.
func TestInstallSignals(t *testing.T) {
	t.Parallel()
	for name, code := range map[string]int{"HUP": 129, "INT": 130, "TERM": 143} {
		kill := "kill -s " + name + " 0"
		undone := []string{"interrupted", "restored"}
		// at sends the signal just before a file is moved to this name.
		at := func(dest string) func(*testEnv) {
			return func(e *testEnv) { e.stub("mv", mvStub(`case "$last" in */`+dest+`) `+kill+` ;; esac`)) }
		}
		runScenarios(t, []scenario{
			{name: name + " during a download", seed: "both", args: "--ui desktop", code: code, unchanged: true,
				setup: func(e *testEnv) { e.stub("curl", "#!/bin/sh\n"+kill+"\nexec sleep 30\n") }},
			// Each of these restores the old programs, so a new daemon never meets an old window.
			{name: name + " before the daemon is replaced", seed: "both", args: "--ui desktop --service", code: code, unchanged: true, err: undone, setup: at("mobius")},
			{name: name + " between the replacements", seed: "both", args: "--ui desktop --service", code: code, unchanged: true, err: undone, setup: at("mobius-desktop")},
			{name: name + " while the window is removed", seed: "both", args: "--ui headless", code: code, unchanged: true, err: undone, setup: at(".mobius-desktop.old.*")},
			{name: name + " while a window is added", seed: "mobius", args: "--ui desktop", code: code, unchanged: true, err: undone, setup: at("mobius-desktop")},
			{name: name + " in a first install", args: "--ui desktop", code: code, err: undone, setup: at("mobius-desktop"),
				check: func(e *testEnv, _ result) { e.wantPrograms("") }},
		})

		// The programs are final by the plugin step. A UI is left, and the next run finishes.
		for _, c := range []struct{ from, to, during, left string }{
			{"desktop", "herdr", "", "desktop"},
			{"desktop", "herdr", `mkdir -p "$plugin"; : >"$plugin/.mobius-mod"; `, "desktop+herdr"},
			// A removal that has begun is finished first.
			{"herdr", "desktop", "", "desktop"},
			{"herdr", "headless", "", "headless"},
		} {
			runScenarios(t, []scenario{{name: name + " during the plugin step, " + c.from + " to " + c.to + ", leaves " + c.left,
				args: "--ui " + c.to, vars: map[string]string{"MOBIUS_TEST_HERDR_DO": c.during + kill + "; exit 1"},
				setup: func(e *testEnv) { e.seedUI(c.from); at(".mobius-removed")(e) },
				code:  code, err: []string{"interrupted", "again"}, not: []string{"Done."},
				check: func(e *testEnv, _ result) {
					if got := e.installed(); got != c.left {
						e.t.Errorf("UI = %s, want %s", got, c.left)
					}
					e.vars["MOBIUS_TEST_HERDR_DO"] = ""
					if r := e.run("--ui", c.to); r.code != 0 || e.installed() != c.to {
						e.t.Errorf("next run: exit %d, UI = %s, want %s\n%s", r.code, e.installed(), c.to, r.err)
					}
				}}})
		}
	}
}

// After a hangup nothing may be reading the output, so any write can fail or
// raise SIGPIPE. Restoring and cleaning up must not depend on it.
func TestInstallHangupWithClosedOutput(t *testing.T) {
	t.Parallel()
	// The stub waits here until the test has closed the reader.
	const wait = `touch "$MOBIUS_TEST_LOG.reached"
while [ ! -e "$MOBIUS_TEST_LOG.closed" ]; do sleep 0.01; done`
	hangupAt := func(dest string) func(*testEnv) {
		return func(e *testEnv) {
			e.stub("mv", mvStub("case \"$last\" in */"+dest+")\n"+wait+"\nkill -s HUP 0 ;; esac"))
		}
	}
	for _, c := range []struct {
		name, ui string
		setup    func(*testEnv)
		code     int
	}{
		{"between the replacements", "desktop", hangupAt("mobius-desktop"), 129},
		{"while the window is removed", "headless", hangupAt(".mobius-desktop.old.*"), 129},
		// The next write raises SIGPIPE before any hangup arrives.
		{"reader closes first, during a download", "desktop", func(e *testEnv) {
			e.stub("curl", "#!/bin/sh\n"+wait+"\nexec "+systemTool("curl")+" \"$@\"\n")
		}, 141},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newTestEnv(t)
			e.seed(true)
			c.setup(e)
			before := snapshot(t, e.dir)

			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			cmd := e.command(ctx, scriptPath(t), "--ui", c.ui)
			r, w, err := os.Pipe()
			must(t, err)
			defer r.Close()
			cmd.Stdout, cmd.Stderr = w, w
			err = cmd.Start()
			w.Close()
			must(t, err)
			for ctx.Err() == nil {
				if _, err := os.Stat(e.log + ".reached"); err == nil {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			r.Close()
			writeFile(t, e.log+".closed", "", 0o600)
			cmd.Wait() // the exit code is checked below

			if got := cmd.ProcessState.ExitCode(); got != c.code {
				t.Errorf("exit %d, want %d (%v)", got, c.code, cmd.ProcessState)
			}
			if got := snapshot(t, e.dir); got != before {
				t.Errorf("install folder changed:\nbefore:\n%s\nafter:\n%s", before, got)
			}
			if got := snapshot(t, e.tmp); strings.Count(got, "\n") != 1 {
				t.Errorf("temporary files left:\n%s", got)
			}
		})
	}
}

func TestInstallReports(t *testing.T) {
	t.Parallel()
	missing := map[string]string{"FAKE_LDD_MISSING": "1"}
	// other puts another folder with a mobius before the install folder on PATH.
	other := func(create func(e *testEnv, mobius string)) func(*testEnv) {
		return func(e *testEnv) {
			dir := filepath.Join(e.root, "other")
			must(e.t, os.MkdirAll(dir, 0o755))
			create(e, filepath.Join(dir, "mobius"))
			e.vars["PATH"] += ":" + dir + ":" + e.dir
		}
	}
	runScenarios(t, []scenario{
		{name: "another mobius first on PATH", args: "--ui headless", err: []string{"other/mobius", "instead"},
			setup: other(func(e *testEnv, p string) { writeFile(e.t, p, "#!/bin/sh\n", 0o755) })},
		{name: "an identical copy first on PATH", args: "--ui headless", err: []string{"other/mobius", "instead"},
			setup: other(func(e *testEnv, p string) { writeFile(e.t, p, stubMobius(testVersion)+"# linux_amd64\n", 0o755) })},
		{name: "a link to the new mobius first on PATH", args: "--ui headless", not: []string{"instead"},
			setup: other(func(e *testEnv, p string) { must(e.t, os.Symlink(filepath.Join(e.dir, "mobius"), p)) })},
		{name: "folder on PATH", args: "--ui headless", not: []string{"instead", "not on your PATH", "warning"},
			setup: func(e *testEnv) { e.vars["PATH"] += ":" + e.dir }},
		{name: "folder not on PATH", args: "--ui headless", err: []string{"install is not on your PATH"}},
		{name: "claude and gh missing", args: "--ui headless", err: []string{"'claude'", "'gh'"},
			setup: func(e *testEnv) { e.unstub("claude", "gh") }},
		{name: "window libraries missing", args: "--ui desktop", vars: missing, window: true,
			err: []string{"libwebkit2gtk-4.1.so.0"}, out: []string{"apt install", "dnf install", "pacman -S"}},
		{name: "window libraries not checked on a mac", args: "--ui desktop", window: true, not: []string{"apt install"},
			vars: map[string]string{"FAKE_LDD_MISSING": "1", "FAKE_UNAME_S": "Darwin", "FAKE_UNAME_M": "arm64"}},
	})
}

func TestInstallHTTPSOnlyUnlessOverridden(t *testing.T) {
	t.Parallel()
	const releases = "https://github.com/heruujoko/mobius-strip/releases"
	github := map[string]string{"MOBIUS_RELEASE_URL": ""}
	https := []string{"--proto =https", "--proto-redir =https"}
	// Without MOBIUS_RELEASE_URL the script would use GitHub, so curl is a stub here.
	curl := func(e *testEnv) { e.stub("curl", "#!/bin/sh\necho \"curl $*\" >>\"$MOBIUS_TEST_LOG\"\nexit 22\n") }
	runScenarios(t, []scenario{
		{name: "default download", args: "--ui headless --version v1.2.3", setup: curl, vars: github, code: 1, unchanged: true,
			calls: append(https, releases+"/download/v1.2.3/checksums.txt")},
		{name: "default latest", args: "--ui headless", setup: curl, vars: github, code: 1, unchanged: true, calls: append(https, releases+"/latest")},
		// Mirrors and tests may use plain HTTP.
		{name: "override", args: "--ui headless --version v1.2.3", setup: curl, vars: map[string]string{"MOBIUS_RELEASE_URL": "http://127.0.0.1:1/base/"},
			code: 1, unchanged: true, calls: []string{"http://127.0.0.1:1/base/download/v1.2.3/checksums.txt"}, notCalls: []string{"--proto"}},
	})
}

// --- uninstall ---

func TestInstallUninstall(t *testing.T) {
	t.Parallel()
	gone := func(e *testEnv, _ result) { e.wantPrograms("") }
	noUI := func(e *testEnv, r result) {
		gone(e, r)
		if entries, _ := os.ReadDir(filepath.Join(e.app, "mods")); len(entries) != 0 {
			e.t.Errorf("left in the app: %v", entries)
		}
	}
	runScenarios(t, []scenario{
		{name: "both programs", seed: "both", args: "--uninstall", calls: []string{"service uninstall"}, out: []string{"~/.mobius"}, check: gone},
		{name: "without a window", seed: "mobius", args: "--uninstall", calls: []string{"service uninstall"}, check: gone},
		{name: "repeated", seed: "mobius", args: "--uninstall", out: []string{"Nothing to remove"}, check: gone,
			setup: func(e *testEnv) {
				if r := e.run("--uninstall"); r.code != 0 {
					e.t.Fatalf("first uninstall: exit %d: %s", r.code, r.err)
				}
			}},
		{name: "never installed", args: "--uninstall", out: []string{"Nothing to remove"}, unchanged: true},
		{name: "service cannot be removed", seed: "both", args: "--uninstall", vars: map[string]string{"MOBIUS_TEST_UNINSTALL_RC": "1"},
			code: 1, err: []string{"service"}, version: oldVersion, window: true},

		{name: "with the plugin", args: "--uninstall", setup: func(e *testEnv) { e.seedUI("desktop+herdr") },
			calls: []string{"service uninstall"}, notCalls: []string{"herdr"}, out: []string{"Removed the herdr app plugin."}, check: noUI},
		{name: "without the plugin", seed: "mobius", args: "--uninstall", not: []string{"herdr"}, check: gone},
		{name: "plugin without mobius", args: "--uninstall", setup: func(e *testEnv) { e.seedUI("herdr"); must(e.t, os.RemoveAll(e.dir)) },
			out: []string{"Removed the herdr app plugin."}, not: []string{"Nothing to remove", "mobius-desktop"}, check: noUI},
		{name: "plugin with a broken mobius", args: "--uninstall", setup: func(e *testEnv) {
			e.seedUI("herdr")
			writeFile(e.t, filepath.Join(e.dir, "mobius"), "junk", 0o644)
		}, code: 1, err: []string{"background service", "left in place"}, check: func(e *testEnv, _ result) {
			if e.installed() != "headless" { // the service stops the removal, but not that of the plugin
				e.t.Error("the plugin was kept")
			}
		}},
		{name: "older mobius without the herdr command", args: "--uninstall", vars: map[string]string{"MOBIUS_TEST_NO_HERDR": "1"},
			setup: func(e *testEnv) { e.seedUI("herdr") }, check: noUI},
		{name: "folder that is not ours", args: "--uninstall", out: []string{"Nothing to remove"}, unchanged: true,
			setup: func(e *testEnv) { writeFile(e.t, filepath.Join(e.app, "mods", "mobius", "main.js"), "theirs", 0o600) }},
		{name: "plugin cannot be removed", args: "--uninstall", setup: func(e *testEnv) {
			e.seedUI("desktop+herdr")
			e.stub("mv", mvStub(`case "$last" in */.mobius-removed) exit 1 ;; esac`))
		}, code: 1, err: []string{"herdr app plugin", "left in place"}, unchanged: true},
	})
}

func TestInstallUninstallStopsForRemainingWiring(t *testing.T) {
	t.Parallel()
	const (
		settings = ".claude/settings.json"
		agyHooks = ".gemini/config/hooks.json"
		claude   = ".claude.json"
		agy      = ".gemini/config/mcp_config.json"
		agyOld   = ".gemini/antigravity/mcp_config.json"

		bin    = "/home/u/.local/bin/mobius"
		spaced = "/home/u v/.local/bin/mobius"
	)
	type obj = map[string]any
	hook := func(command, harness string) obj {
		return obj{"PreToolUse": []any{obj{"matcher": "*", "hooks": []any{
			obj{"type": "command", "command": command + " hook --harness " + harness + " --event pre", "timeout": 5}}}}}
	}
	server := func(name, command string, args ...string) obj {
		return obj{"mcpServers": obj{name: obj{"command": command, "args": args}}}
	}
	other := obj{"command": "npx", "args": []string{"-y", "server"}}

	for _, c := range []struct {
		name, file string
		doc        any // a string is written as it is
		stops      bool
	}{
		{"claude hook", settings, obj{"hooks": hook(bin, "claude")}, true},
		{"claude hook, quoted path", settings, obj{"hooks": hook(`"`+spaced+`"`, "claude")}, true},
		{"claude hook, bare name", settings, obj{"hooks": hook("mobius", "claude")}, true},
		{"agy hook", agyHooks, obj{"mobius-strip": hook(bin, "agy")}, true},
		{"agy hook, quoted path", agyHooks, obj{"mobius-strip": hook(`"`+spaced+`"`, "agy")}, true},
		{"unrelated hook", settings, obj{"hooks": hook("/usr/bin/other-tool", "claude"), "note": "mobius is great"}, false},

		{"claude mcp", claude, `{"numStartups":3,"mcpServers":{"mobius":{"type":"stdio","command":"/x/mobius","args":["mcp"],"env":{}}}}`, true},
		{"claude mcp with env first", claude, `{"mcpServers":{"mobius":{"env":{"A":"}\"{"},"args":["mcp"],"command":"/x/mobius"}}}`, true},
		{"claude mcp of one project", claude, obj{"projects": obj{"/src/app": server("mobius", bin, "mcp")}}, true},
		{"claude mcp after escaped text", claude, obj{"history": []string{`say "hi" \`, "\\\\\"", "{[\n"}, "mcpServers": server("mobius", spaced, "mcp")["mcpServers"]}, true},
		{"agy mcp", agy, server("mobius", bin, "mcp"), true},
		{"agy mcp, bare name", agy, server("mobius", "mobius", "mcp"), true},
		{"agy mcp, older file", agyOld, server("mobius", spaced, "mcp"), true},
		{"agy mcp among others", agy, obj{"mcpServers": obj{"a": other, "mobius": obj{"command": bin, "args": []string{"mcp"}}, "z": other}}, true},

		{"unrelated claude mcp", claude, obj{"mcpServers": obj{"other": other, "mobius-docs": obj{"command": "/x/mobius-docs", "args": []string{"mcp"}}}}, false},
		{"unrelated agy mcp", agy, server("other", "/usr/bin/other", "mcp"), false},
		{"fields of two servers", agy, obj{"mcpServers": obj{"a": obj{"command": bin, "args": []string{"x"}}, "b": obj{"command": "b", "args": []string{"mcp"}}}}, false},
		{"entry quoted in chat history", claude, obj{"history": []string{`{"mobius":{"command":"/x/mobius","args":["mcp"]}}`}}, false},
		{"empty file", claude, "", false},
	} {
		var forms []string
		if s, ok := c.doc.(string); ok {
			forms = []string{s}
		} else {
			compact, err := json.Marshal(c.doc)
			must(t, err)
			pretty, err := json.MarshalIndent(c.doc, "", "  ")
			must(t, err)
			forms = []string{string(compact), string(pretty) + "\n"}
		}
		for i, body := range forms {
			s := scenario{name: fmt.Sprintf("%s/form %d", c.name, i), seed: "both", args: "--uninstall",
				setup: func(e *testEnv) { writeFile(e.t, filepath.Join(e.home, c.file), body, 0o644) }}
			if c.stops {
				s.code, s.unchanged = 1, true
				s.err = []string{"mobius init --uninstall-hooks", "by hand", "home/" + c.file, "Nothing was removed"}
			} else {
				s.check = func(e *testEnv, _ result) { e.wantPrograms("") }
			}
			runScenarios(t, []scenario{s})
		}
	}
}

// A long-used ~/.claude.json has megabytes of history on one line.
func TestInstallUninstallReadsALargeClaudeFile(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	e.seed(true)
	text := strings.Repeat(`say \"hi\" {[ `, 200_000)
	writeFile(t, filepath.Join(e.home, ".claude.json"),
		`{"history":["`+text+`"],"mcpServers":{"mobius":{"command":"/x/mobius","args":["mcp"]}}}`, 0o600)
	start := time.Now()
	if r := e.run("--uninstall"); r.code != 1 {
		t.Errorf("exit %d, want 1: %s", r.code, r.err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("took %v", d)
	}
}

// --- the script as a file ---

func TestInstallChildrenDoNotReadTheScript(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	e.seed(false)
	e.vars["MOBIUS_TEST_STATUS"] = "0"
	// Padding, so the shell cannot have read the whole script at once.
	script := readScript(t) + strings.Repeat("# padding\n", 20000)
	if r := e.pipe([]byte(script), "--ui", "herdr", "--service"); r.code != 0 {
		t.Fatalf("exit %d\n%s\n%s", r.code, r.out, r.err)
	}
	if b, err := os.ReadFile(e.log + ".stdin"); err != nil || len(b) != 0 {
		t.Errorf("a child program read %d bytes of standard input (%v)", len(b), err)
	}
	e.wantPrograms(testVersion, "mobius")
}

func TestInstallCutOffScriptDoesNothing(t *testing.T) {
	t.Parallel()
	script := strings.TrimRight(readScript(t), "\n")
	body, isMain := strings.CutSuffix(script, `main "$@"`)
	if !isMain || !strings.HasSuffix(body, "\n") {
		t.Fatal("the last line must be the main call")
	}
	for name, cut := range map[string]string{
		"half": script[:len(script)/2], "just before main": body, "inside main": script[:len(script)-3],
		"inside a function": script[:strings.Index(script, "usage_error() {")+20],
		"first line":        "#!/bin/sh\n", "empty": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newTestEnv(t)
			e.seed(true)
			before := snapshot(t, e.root)
			e.pipe([]byte(cut), "--ui", "desktop", "--service")
			// The root holds the install folder, home, TMPDIR and call log.
			if got := snapshot(t, e.root); got != before {
				t.Errorf("a cut-off script changed something:\n%s", got)
			}
			if e.requests.Load() != 0 {
				t.Error("a cut-off script downloaded something")
			}
		})
	}
}

// shellcheck covers portability in full; this catches the common slips without it.
func TestInstallScriptStyle(t *testing.T) {
	t.Parallel()
	script := readScript(t)
	if !strings.HasPrefix(script, "#!/bin/sh\n") {
		t.Error("the first line must be #!/bin/sh")
	}
	if m := regexp.MustCompile(`[^\n\t\x20-\x7e]`).FindStringIndex(script); m != nil {
		t.Errorf("non-ASCII or control byte at offset %d", m[0])
	}
	notPOSIX := regexp.MustCompile(`^\s*(local|source|declare)\s` + // bash commands
		`|^\s*function\s+\w+\s*(\(\s*\))?\s*\{` + // but not an awk function, which has parameters
		`|\[\[\s|<<<|(^|[\s=(])\$'` +
		`|(\[|\btest)\s[^]]*\s(==|-ef|-nt|-ot)\s` +
		`|\\033|\\e\[|\btput\s`) // colours
	for n, line := range strings.Split(script, "\n") {
		if m := notPOSIX.FindString(line); m != "" && !strings.HasPrefix(strings.TrimSpace(line), "#") {
			t.Errorf("line %d uses %q, which is not portable: %s", n+1, m, line)
		}
	}
}
