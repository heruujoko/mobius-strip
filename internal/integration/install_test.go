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

// stubMobius has the installed program's fixed interface. It logs service
// calls and captures standard input.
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
esac
`
}

func stubDesktop(version string) string { return "#!/bin/sh\necho desktop " + version + "\n" }

// mvStub runs `before` with $last set to the destination, then the real mv.
func mvStub(before string) string {
	return "#!/bin/sh\nfor last in \"$@\"; do :; done\n" + before + "\nexec /bin/mv \"$@\"\n"
}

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
	log                         string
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
	e := &testEnv{t: t, root: root, home: at("home"), dir: at("install"), tmp: at("tmp"), stubs: at("stubs"), log: at("calls.log")}
	e.vars = map[string]string{
		"HOME": e.home, "PATH": e.stubs, "TMPDIR": e.tmp, "LC_ALL": "C",
		"MOBIUS_TEST_LOG": e.log, "MOBIUS_INSTALL_DIR": e.dir, "MOBIUS_INSTALL_TTY": at("no-such-terminal"),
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

	unchanged bool   // the install folder is as before, and no service call was made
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
			before, home := snapshot(t, e.dir), snapshot(t, e.home)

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
				lacks(t, "calls", e.calls(), "service")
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
			out: []string{"--ui", "--no-ui", "--service", "--version", "--uninstall", "--help", "MOBIUS_INSTALL_DIR", "MOBIUS_RELEASE_URL"}},
		{name: "relative install folder", args: "--no-ui", vars: map[string]string{"MOBIUS_INSTALL_DIR": "relative/bin"},
			code: 1, err: []string{"absolute", "MOBIUS_INSTALL_DIR"}, unchanged: true, offline: true},
		{name: "version suffix", args: "--no-ui --version v1.2.3-rc.1", version: "v1.2.3-rc.1",
			setup: func(e *testEnv) { e.serve("", newRelease(e.t, "v1.2.3-rc.1")) }},
	}
	for name, args := range map[string]string{
		"ui and no-ui": "--ui --no-ui", "no-ui and ui": "--no-ui --ui", "unknown option": "--frobnicate",
		"version without value": "--version", "empty version": "--version=", "not a version": "--version latest",
		"two parts": "--version v1.2", "no v": "--version 1.2.3", "path in version": "--version v1.2.3/../../x",
		"stray word": "--version v1.2.3 x", "uninstall with ui": "--uninstall --ui",
	} {
		cases = append(cases, scenario{name: name, args: args, code: 2, err: []string{"--help"}, unchanged: true, offline: true})
	}
	runScenarios(t, cases)

	// These hold white space, which scenario.args cannot.
	for _, version := range []string{"v1.2.3 x", "v1.2.3\n/../x"} {
		e := newTestEnv(t)
		if r := e.run("--no-ui", "--version", version); r.code != 2 || e.requests.Load() != 0 {
			t.Errorf("version %q: exit %d after %d downloads, want 2 and none", version, r.code, e.requests.Load())
		}
	}
}

func TestInstallDefaultFolderIsHomeLocalBin(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	e.vars["MOBIUS_INSTALL_DIR"] = ""
	e.dir = filepath.Join(e.home, ".local", "bin")
	if r := e.run("--no-ui"); r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.err)
	}
	e.wantPrograms(testVersion, "mobius")
}

func TestInstallWindow(t *testing.T) {
	t.Parallel()
	const question = "Install the desktop window too?"
	x11 := map[string]string{"DISPLAY": ":0"}
	mac := map[string]string{"FAKE_UNAME_S": "Darwin", "FAKE_UNAME_M": "arm64"}
	macSSH := map[string]string{"FAKE_UNAME_S": "Darwin", "FAKE_UNAME_M": "arm64", "SSH_CONNECTION": "1.2.3.4 5 6.7.8.9 22"}
	cases := []scenario{
		{name: "off", args: "--no-ui", out: []string{"mobius " + testVersion}},
		{name: "on", args: "--ui", window: true},
		{name: "no terminal leaves it out", vars: x11, out: []string{"--ui"}, not: []string{question}},
		{name: "option beats the terminal", args: "--no-ui", not: []string{question}, setup: func(e *testEnv) { e.answer("y\n") }},
	}
	for _, c := range []struct {
		name, typed string
		vars        map[string]string
		window      bool
	}{
		{"yes", "y\n", nil, true},
		{"yes as a word", "yes\n", nil, true},
		{"no", "n\n", x11, false},
		{"empty with a screen", "\n", x11, true},
		{"empty with a wayland screen", "\n", map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, true},
		{"empty without a screen", "\n", nil, false},
		{"junk follows the default", "maybe\n", x11, true},
		{"end of file follows the default", "", nil, false},
		{"empty on a mac", "\n", mac, true},
		{"empty on a mac over ssh", "\n", macSSH, false},
	} {
		cases = append(cases, scenario{name: "asked, " + c.name, vars: c.vars, window: c.window,
			setup: func(e *testEnv) { e.answer(c.typed) }, out: []string{question}})
	}
	runScenarios(t, cases)
}

func TestInstallUpgradeAndService(t *testing.T) {
	t.Parallel()
	twoReleases := func(e *testEnv) { e.serve("v1.2.4", newRelease(e.t, "v1.2.3"), newRelease(e.t, "v1.2.4")) }
	installed, notInstalled := []string{"service install"}, []string{"service install"}
	runScenarios(t, []scenario{
		{name: "window is upgraded too", seed: "both", out: []string{"mobius " + oldVersion, testVersion}, window: true},
		{name: "no window is added", seed: "mobius"},
		{name: "no-ui removes the window", seed: "both", args: "--no-ui", out: []string{"Removed the desktop window."}},
		{name: "no-ui cannot remove the window", args: "--no-ui", seed: "mobius",
			setup: func(e *testEnv) {
				writeFile(e.t, filepath.Join(e.dir, "mobius-desktop", "file"), "a folder is not removed\n", 0o644)
			},
			err: []string{"could not remove", "mobius-desktop"}, not: []string{"Removed the desktop window."},
			check: func(e *testEnv, _ result) {
				if b, _ := os.ReadFile(filepath.Join(e.dir, "mobius")); !strings.Contains(string(b), testVersion) {
					e.t.Error("mobius was not upgraded")
				}
			}},
		{name: "latest follows the redirect", setup: twoReleases, args: "--no-ui", version: "v1.2.4"},
		{name: "explicit version beats latest", setup: twoReleases, args: "--no-ui --version v1.2.3", version: "v1.2.3"},

		{name: "service option", args: "--no-ui --service", calls: installed},
		{name: "running service is refreshed", seed: "mobius", vars: map[string]string{"MOBIUS_TEST_STATUS": "0"},
			calls: []string{"service status", "service install"}},
		{name: "stopped service is refreshed", seed: "mobius", vars: map[string]string{"MOBIUS_TEST_STATUS": "3"},
			calls: []string{"service status", "service install"}},
		{name: "absent service stays absent", seed: "mobius", vars: map[string]string{"MOBIUS_TEST_STATUS": "4"}, notCalls: notInstalled},
		// The programs match each other, so a service failure keeps them.
		{name: "service install fails", args: "--no-ui --service", vars: map[string]string{"MOBIUS_TEST_INSTALL_RC": "1"},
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
		{"bad checksum", "--no-ui", "checksum mismatch", func(_ *testing.T, r *release) { r.damage(linuxMobius) }},
		{"bad window checksum", "--ui", "checksum mismatch", func(_ *testing.T, r *release) { r.damage(linuxDesktop) }},
		{"missing archive", "--no-ui", "download failed", func(_ *testing.T, r *release) { delete(r.files, linuxMobius) }},
		{"missing window archive", "--ui", "download failed", func(_ *testing.T, r *release) { delete(r.files, linuxDesktop) }},
		{"missing checksums.txt", "--no-ui", "download failed", func(_ *testing.T, r *release) { delete(r.files, "checksums.txt") }},
		{"no checksum entry", "--no-ui", "no entry", func(_ *testing.T, r *release) {
			r.editSums(func(all, line string) string { return strings.Replace(all, line, "", 1) })
		}},
		{"only a longer name has a checksum", "--no-ui", "no entry", func(_ *testing.T, r *release) {
			r.editSums(func(all, _ string) string { return strings.Replace(all, "  "+linuxMobius, "  old-"+linuxMobius, 1) })
		}},
		{"duplicate checksum entry", "--no-ui", "2 entries", func(_ *testing.T, r *release) {
			r.editSums(func(all, line string) string { return all + line })
		}},
		{"malformed checksum", "--no-ui", "malformed", func(_ *testing.T, r *release) {
			r.editSums(func(_, _ string) string { return "nothex  " + linuxMobius + "\n" })
		}},
		{"program is a symlink", "--no-ui", "regular file", func(t *testing.T, r *release) {
			r.repack(makeTarGz(t, tar.Header{Name: "mobius", Typeflag: tar.TypeSymlink, Linkname: "/bin/sh"}))
		}},
		{"program not at the top level", "--no-ui", "top level", func(t *testing.T, r *release) {
			r.repack(makeTarGz(t, file("sub/mobius", "x"), file("LICENSE", "l")))
		}},
		{"program twice", "--no-ui", "more than once", func(t *testing.T, r *release) {
			r.repack(makeTarGz(t, file("mobius", "x"), file("mobius", "y")))
		}},
		{"not an archive", "--no-ui", "archive", func(_ *testing.T, r *release) { r.repack([]byte("not a tarball")) }},
		{"program does not run", "--no-ui", "does not run", func(t *testing.T, r *release) {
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
		scenario{name: "first install creates no folder", args: "--no-ui", code: 1, err: []string{"checksum"}, unchanged: true,
			setup: func(e *testEnv) {
				rel := newRelease(e.t, testVersion)
				rel.damage(linuxMobius)
				e.serve(testVersion, rel)
			}},
		scenario{name: "latest does not redirect", seed: "mobius", args: "--no-ui", code: 1, err: []string{"--version"}, unchanged: true,
			setup: func(e *testEnv) { e.serve("", newRelease(e.t, testVersion)) }},
		scenario{name: "latest is not a version", args: "--no-ui", code: 1, err: []string{"nightly"}, unchanged: true,
			setup: func(e *testEnv) { e.serve("nightly", newRelease(e.t, testVersion)) }},
	)
	for name, vars := range map[string]map[string]string{
		"operating system": {"FAKE_UNAME_S": "FreeBSD"},
		"processor":        {"FAKE_UNAME_M": "riscv64"},
	} {
		for _, seed := range []string{"both", ""} {
			cases = append(cases, scenario{name: "unsupported " + name + " over " + seed, seed: seed, args: "--ui", vars: vars,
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
		cases = append(cases, scenario{name: c[2], args: "--no-ui", vars: map[string]string{"FAKE_UNAME_S": c[0], "FAKE_UNAME_M": c[1]},
			check: func(e *testEnv, _ result) { e.wantPrograms("# "+c[2], "mobius") }})
	}
	runScenarios(t, cases)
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
		{name: "leading dot slash", args: "--no-ui", setup: pack(file("./mobius", program))},
		{name: "entries outside the folder", args: "--no-ui",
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
		{name: "window fails, daemon is restored", seed: "both", args: "--ui", setup: mv(failWindow),
			code: 1, err: []string{"mobius-desktop", "restored"}, unchanged: true},
		{name: "window fails on a first install", args: "--ui", setup: mv(failWindow),
			code: 1, err: []string{"mobius-desktop"}, check: func(e *testEnv, _ result) { e.wantPrograms("") }},
		{name: "daemon fails", seed: "mobius", args: "--no-ui", setup: mv(failDaemon), code: 1, err: []string{"untouched"}, unchanged: true},
		{name: "restoring fails, the backup is kept", seed: "both", args: "--ui", setup: mv(failWindowAndRestore),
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
		{name: "folder is not writable", seed: "mobius", args: "--no-ui", code: 1, err: []string{"install", "permissions"}, unchanged: true,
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
			{name: name + " during a download", seed: "both", args: "--ui", code: code, unchanged: true,
				setup: func(e *testEnv) { e.stub("curl", "#!/bin/sh\n"+kill+"\nexec sleep 30\n") }},
			// Each of these restores the old programs, so a new daemon never meets an old window.
			{name: name + " before the daemon is replaced", seed: "both", args: "--ui --service", code: code, unchanged: true, err: undone, setup: at("mobius")},
			{name: name + " between the replacements", seed: "both", args: "--ui --service", code: code, unchanged: true, err: undone, setup: at("mobius-desktop")},
			{name: name + " while the window is removed", seed: "both", args: "--no-ui", code: code, unchanged: true, err: undone, setup: at(".mobius-desktop.old.*")},
			{name: name + " while a window is added", seed: "mobius", args: "--ui", code: code, unchanged: true, err: undone, setup: at("mobius-desktop")},
			{name: name + " in a first install", args: "--ui", code: code, err: undone, setup: at("mobius-desktop"),
				check: func(e *testEnv, _ result) { e.wantPrograms("") }},
		})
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
		name, arg string
		setup     func(*testEnv)
		code      int
	}{
		{"between the replacements", "--ui", hangupAt("mobius-desktop"), 129},
		{"while the window is removed", "--no-ui", hangupAt(".mobius-desktop.old.*"), 129},
		// The next write raises SIGPIPE before any hangup arrives.
		{"reader closes first, during a download", "--ui", func(e *testEnv) {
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
			cmd := e.command(ctx, scriptPath(t), c.arg)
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
		{name: "another mobius first on PATH", args: "--no-ui", err: []string{"other/mobius", "instead"},
			setup: other(func(e *testEnv, p string) { writeFile(e.t, p, "#!/bin/sh\n", 0o755) })},
		{name: "an identical copy first on PATH", args: "--no-ui", err: []string{"other/mobius", "instead"},
			setup: other(func(e *testEnv, p string) { writeFile(e.t, p, stubMobius(testVersion)+"# linux_amd64\n", 0o755) })},
		{name: "a link to the new mobius first on PATH", args: "--no-ui", not: []string{"instead"},
			setup: other(func(e *testEnv, p string) { must(e.t, os.Symlink(filepath.Join(e.dir, "mobius"), p)) })},
		{name: "folder on PATH", args: "--no-ui", not: []string{"instead", "not on your PATH", "warning"},
			setup: func(e *testEnv) { e.vars["PATH"] += ":" + e.dir }},
		{name: "folder not on PATH", args: "--no-ui", err: []string{"install is not on your PATH"}},
		{name: "claude and gh missing", args: "--no-ui", err: []string{"'claude'", "'gh'"},
			setup: func(e *testEnv) { e.unstub("claude", "gh") }},
		{name: "window libraries missing", args: "--ui", vars: missing, window: true,
			err: []string{"libwebkit2gtk-4.1.so.0"}, out: []string{"apt install", "dnf install", "pacman -S"}},
		{name: "window libraries not checked on a mac", args: "--ui", window: true, not: []string{"apt install"},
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
		{name: "default download", args: "--no-ui --version v1.2.3", setup: curl, vars: github, code: 1, unchanged: true,
			calls: append(https, releases+"/download/v1.2.3/checksums.txt")},
		{name: "default latest", args: "--no-ui", setup: curl, vars: github, code: 1, unchanged: true, calls: append(https, releases+"/latest")},
		// Mirrors and tests may use plain HTTP.
		{name: "override", args: "--no-ui --version v1.2.3", setup: curl, vars: map[string]string{"MOBIUS_RELEASE_URL": "http://127.0.0.1:1/base/"},
			code: 1, unchanged: true, calls: []string{"http://127.0.0.1:1/base/download/v1.2.3/checksums.txt"}, notCalls: []string{"--proto"}},
	})
}

// --- uninstall ---

func TestInstallUninstall(t *testing.T) {
	t.Parallel()
	gone := func(e *testEnv, _ result) { e.wantPrograms("") }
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
	if r := e.pipe([]byte(script), "--no-ui", "--service"); r.code != 0 {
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
			e.pipe([]byte(cut), "--ui", "--service")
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
