package board

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/outer"
)

var testNow = time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

// fakeAPI is a daemon whose answers a test can change.
type fakeAPI struct {
	mu          sync.Mutex
	board       outer.Board
	settings    outer.SettingsView
	down        bool
	runs        []string
	runError    string
	assigns     []string
	repopulates []string
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		panic(http.ErrAbortHandler) // drops the connection
	}
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/repopulate"):
		f.repopulates = append(f.repopulates, r.URL.Path)
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/v1/outer/cards/"):
		var body struct {
			ProjectID string `json:"project_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.assigns = append(f.assigns, r.URL.Path+"="+body.ProjectID)
		cardID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/outer/cards/"), "/project")
		for i := range f.board.Columns {
			for j := range f.board.Columns[i].Cards {
				if f.board.Columns[i].Cards[j].ID == cardID {
					f.board.Columns[i].Cards[j].ProjectID = body.ProjectID
					f.board.Columns[i].Cards[j].ProjectManual = true
				}
			}
		}
		json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	case r.Method == http.MethodPost:
		f.runs = append(f.runs, r.URL.Path)
		if f.runError != "" {
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]string{"error": f.runError})
		}
	case r.URL.Path == "/v1/outer/settings":
		json.NewEncoder(w).Encode(f.settings)
	default:
		json.NewEncoder(w).Encode(f.board)
	}
}

// change edits the answers while the server may still use them.
func (f *fakeAPI) change(edit func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	edit()
}

func card(id, grade, title string) outer.Card {
	c := outer.Card{ID: id, Title: title, SourceRef: "acme/app#" + id, URL: "https://github.com/acme/app/issues/" + id, Body: "Body of " + id, GradeReason: "Reason " + id}
	c.Grade = domain.Grade(grade)
	return c
}

func newFakeAPI() *fakeAPI {
	next, finished := testNow.Add(5*time.Minute), testNow.Add(-2*time.Hour)
	return &fakeAPI{
		board: outer.Board{
			Columns: []outer.Column{{ID: "outer", Cards: []outer.Card{card("1", "P0", "Login broken"), card("2", "P2", "Slow page"), card("3", "", "日本語の長いタイトルはここにあります、とても長い")}}},
			Ingesters: []outer.IngesterStatus{{Name: "github", Enabled: true, State: "waiting", NextRun: &next,
				LastRun: &outer.LastRun{Status: "success", Found: 3, CostUSD: 0.125, FinishedAt: &finished}}},
		},
		settings: outer.SettingsView{
			ConfigDir: "/home/a/.mobius",
			General:   outer.GeneralSettings{GradingModel: "sonnet"},
			Ingester: outer.SharedIngesterConfig{
				Dir:            "/home/a/.mobius/ingester",
				Harness:        "codex",
				Model:          "gpt-5.4",
				Schedule:       "15m0s",
				SettingsSource: "override",
				AgentsSource:   "override",
			},
			Ingesters: []outer.IngesterSettings{
				{
					Name:            "github",
					File:            "github.md",
					Enabled:         true,
					AllowedCommands: []string{"gh issue list"},
					Skill:           "Read issues",
				},
				{
					Name:       "clickup",
					File:       "clickup.md",
					Enabled:    false,
					MCPServers: []string{"clickup"},
					Skill:      "Read tasks",
				},
			},
			Grading: outer.GradingSettings{Text: "P0 is urgent"},
		},
	}
}

func newModel(t *testing.T, api *fakeAPI) *Model {
	t.Helper()
	m := New(testClient(t, api.ServeHTTP))
	m.now = func() time.Time { return testNow }
	m.open = func(string) error { t.Error("opened a page"); return nil }
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	return m
}

// finish runs a command and feeds its message back, like Bubble Tea does.
func finish(m *Model, cmd tea.Cmd) {
	for cmd != nil {
		_, cmd = m.Update(cmd())
	}
}

func press(m *Model, keys ...string) tea.Cmd {
	special := map[string]tea.Key{"enter": {Code: tea.KeyEnter}, "esc": {Code: tea.KeyEscape}, "tab": {Code: tea.KeyTab}, "up": {Code: tea.KeyUp}, "down": {Code: tea.KeyDown}, "left": {Code: tea.KeyLeft}, "right": {Code: tea.KeyRight}, "end": {Code: tea.KeyEnd}, "home": {Code: tea.KeyHome}, "pgdown": {Code: tea.KeyPgDown}, "ctrl+c": {Code: 'c', Mod: tea.ModCtrl}}
	var cmd tea.Cmd
	for _, k := range keys {
		key, ok := special[k]
		if !ok {
			key = tea.Key{Code: rune(k[0]), Text: k}
		}
		_, cmd = m.Update(tea.KeyPressMsg(key))
	}
	return cmd
}

var sgr = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// screen returns the drawn text and checks that it fits the terminal.
func screen(t *testing.T, m *Model) string {
	t.Helper()
	text := sgr.ReplaceAllString(m.View().Content, "")
	lines := strings.Split(text, "\n")
	if len(lines) > m.height {
		t.Fatalf("%d lines on a %dx%d terminal:\n%s", len(lines), m.width, m.height, text)
	}
	for _, line := range lines {
		if w := m.cells.StringWidth(line); w > m.width {
			t.Fatalf("line of %d cells on a %dx%d terminal: %q", w, m.width, m.height, line)
		}
	}
	return text
}

func wantText(t *testing.T, m *Model, wants ...string) {
	t.Helper()
	got := screen(t, m)
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
}

func isQuit(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

func TestBoardShowsCardsAndStatus(t *testing.T) {
	m := newModel(t, newFakeAPI())
	wantText(t, m, "Loading")
	finish(m, m.poll())
	wantText(t, m, "[Loops]", "Ingesters", "Settings",
		"OUTER 1/3", "> P0 Login broken", "acme/app#1", "P2 Slow page", "Ungraded · acme/app#3", "TODO", "Inner loop not built", "q quit")
	// Ingester status rows now live on the dedicated Ingesters tab.
	finish(m, press(m, "tab"))
	wantText(t, m, "[Ingesters]", "github", "Waiting", "in 5 min", "success · 3 found · $0.12 · 2 hr ago",
		"Skills folder: /home/a/.mobius/ingester",
		"Entry file: /home/a/.mobius/ingester/AGENTS.md",
		"mobius ingester open",
		"github · Enabled",
		"File: /home/a/.mobius/ingester/github.md",
		"Allowed commands: gh issue list",
		"clickup · Disabled",
		"File: /home/a/.mobius/ingester/clickup.md",
		"MCP servers: clickup")
	if got := screen(t, m); strings.Contains(got, "Read issues") || strings.Contains(got, "Read tasks") {
		t.Errorf("inline skill instructions should not be dumped on Ingesters tab:\n%s", got)
	}
}

func TestDetails(t *testing.T) {
	m := newModel(t, newFakeAPI())
	finish(m, m.poll())
	press(m, "down", "enter")
	wantText(t, m, "Card details", "Slow page", "Board", "Loops", "P2 · Reason 2", "https://github.com/acme/app/issues/2", "Body of 2", "esc back")
	if isQuit(press(m, "esc")) || m.details {
		t.Error("esc must go back to the board")
	}
	press(m, "right", "enter")
	if m.details {
		t.Error("an empty column has no details")
	}
}

func TestSettingsPage(t *testing.T) {
	m := newModel(t, newFakeAPI())
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 60})
	finish(m, m.poll())
	finish(m, press(m, "tab")) // Loops -> Ingesters
	finish(m, press(m, "tab")) // Ingesters -> Settings
	wantText(t, m, "[Settings]", "Read only", "/home/a/.mobius", "Grading model: sonnet", "API token set: No",
		"Harness: codex", "Model: gpt-5.4", "Schedule: 15m0s", "Skills folder: /home/a/.mobius/ingester",
		"P0 is urgent")
	if got := screen(t, m); strings.Contains(got, "Run time limit") || strings.Contains(got, "Max runs per hour") {
		t.Errorf("removed limit shown in settings:\n%s", got)
	}
	if isQuit(press(m, "esc")) || m.page != loopsPage {
		t.Error("esc must go back to the board")
	}
}

func TestProjectsSwitchMoveAndRepopulate(t *testing.T) {
	api := newFakeAPI()
	api.board.Projects = []outer.ProjectSummary{
		{ID: "proj_bill", Name: "Billing", Description: "Payments", Mode: domain.ProjectModeInherit, CardCount: 1},
		{ID: "proj_old", Name: "Legacy", Description: "Archive", Mode: domain.ProjectModeFreeze, CardCount: 0},
	}
	api.board.Columns[0].Cards[1].ProjectID = "proj_bill"
	m := newModel(t, api)
	finish(m, m.poll())

	// Loops shows only uncategorized cards (cards 1 and 3).
	wantText(t, m, "OUTER 1/2", "Login broken")
	if strings.Contains(screen(t, m), "Slow page") {
		t.Fatal("Loops board should only show uncategorized cards")
	}

	// Switch to Billing project via ']'.
	press(m, "]")
	wantText(t, m, "Billing", "INHERIT", "OUTER 1/1", "Slow page")

	// Repopulate on active project via 'P'.
	finish(m, press(m, "P"))
	wantText(t, m, "Repopulate requested.")
	if len(api.repopulates) != 1 || api.repopulates[0] != "/v1/outer/projects/proj_bill/repopulate" {
		t.Fatalf("repopulates = %v", api.repopulates)
	}

	// Move card 2 back to Loops via 'm' inside details.
	press(m, "enter")
	wantText(t, m, "Board", "Billing")
	finish(m, press(m, "m"))
	if len(api.assigns) != 1 || api.assigns[0] != "/v1/outer/cards/2/project=" {
		t.Fatalf("assigns = %v", api.assigns)
	}

	// Switch to Legacy (FREEZE) project and verify P refuses to call API.
	press(m, "esc", "]")
	wantText(t, m, "Legacy", "FREEZE", "OUTER 0")
	press(m, "P")
	wantText(t, m, "frozen")
	if len(api.repopulates) != 1 {
		t.Fatalf("frozen project triggered repopulate: %v", api.repopulates)
	}

	// Switch back to Loops via '[' '['.
	press(m, "[", "[")
	wantText(t, m, "OUTER 1/3", "Slow page")
}

func TestQuitKeys(t *testing.T) {
	for _, keys := range [][]string{{"q"}, {"ctrl+c"}, {"esc"}, {"enter", "q"}, {"tab", "q"}, {"enter", "ctrl+c"}} {
		m := newModel(t, newFakeAPI())
		finish(m, m.poll())
		if !isQuit(press(m, keys...)) {
			t.Errorf("%v does not quit", keys)
		}
	}
}

func TestSelectionFollowsTheCard(t *testing.T) {
	api := newFakeAPI()
	m := newModel(t, api)
	finish(m, m.poll())
	press(m, "down", "enter")
	api.change(func() {
		api.board.Columns[0].Cards = append([]outer.Card{card("9", "P0", "New one")}, api.board.Columns[0].Cards...)
	})
	finish(m, m.poll())
	if m.cardID != "2" || m.card != 2 || !m.details {
		t.Fatalf("selected %q at %d, details %v", m.cardID, m.card, m.details)
	}
	api.change(func() { api.board.Columns[0].Cards = api.board.Columns[0].Cards[:1] })
	finish(m, m.poll())
	if m.cardID != "9" || m.details {
		t.Fatalf("after the card is gone: selected %q, details %v", m.cardID, m.details)
	}
	api.change(func() { api.board.Columns[0].Cards = nil })
	finish(m, m.poll())
	wantText(t, m, "Nothing found yet.")
	press(m, "down", "up", "end", "enter", "o")
}

func TestRunNow(t *testing.T) {
	api := newFakeAPI()
	m := newModel(t, api)
	finish(m, m.poll())
	cmd := press(m, "r")
	wantText(t, m, "Starting…")
	if press(m, "r") != nil {
		t.Error("a second run started while the first is on its way")
	}
	finish(m, cmd)
	wantText(t, m, "Run requested for github.")
	if len(api.runs) != 1 || api.runs[0] != "/v1/outer/ingesters/github/run" {
		t.Fatalf("runs %v", api.runs)
	}
	m.now = func() time.Time { return testNow.Add(6 * time.Second) }
	if strings.Contains(screen(t, m), "Run requested") {
		t.Error("the message stays")
	}
	api.change(func() { api.runError = "ingester is\x1b[2J busy" })
	finish(m, press(m, "r"))
	wantText(t, m, "Could not start github: ingester is busy")
}

func TestRunPicker(t *testing.T) {
	api := newFakeAPI()
	api.board.Ingesters = []outer.IngesterStatus{{Name: "a", Enabled: true}, {Name: "off"}, {Name: "b/\u202ex", Enabled: true}}
	m := newModel(t, api)
	finish(m, m.poll())
	press(m, "r")
	wantText(t, m, "Run which ingester now?", "> a", "b/x")
	if strings.Contains(screen(t, m), "off") {
		t.Error("offers a disabled ingester")
	}
	press(m, "esc")
	if m.picking || len(api.runs) != 0 {
		t.Error("esc must cancel")
	}
	finish(m, press(m, "r", "down", "enter"))
	if len(api.runs) != 1 || api.runs[0] != "/v1/outer/ingesters/b/\u202ex/run" {
		t.Errorf("runs %q", api.runs)
	}
	press(m, "r", "down")
	api.change(func() { api.board.Ingesters = api.board.Ingesters[:2] })
	finish(m, m.poll())
	if m.picking {
		t.Error("the marked ingester is gone, so the list must close")
	}
	api.change(func() { api.board.Ingesters = nil })
	finish(m, m.poll())
	press(m, "r")
	wantText(t, m, "No ingester enabled.")
}

func TestOpenSource(t *testing.T) {
	api := newFakeAPI()
	api.board.Columns[0].Cards[1].URL = "file:///etc/passwd"
	m := newModel(t, api)
	finish(m, m.poll())
	var opened []string
	m.open = func(u string) error { opened = append(opened, u); return errors.New("xdg-open failed") }
	cmd := press(m, "o")
	if len(opened) != 0 {
		t.Error("opening blocks the board")
	}
	finish(m, cmd)
	if len(opened) != 1 || opened[0] != "https://github.com/acme/app/issues/1" {
		t.Errorf("opened %q", opened)
	}
	wantText(t, m, "Could not open the source: xdg-open failed")
	if press(m, "down", "o") != nil {
		t.Error("tries to open a file")
	}
	wantText(t, m, "no http or https address")
}

func TestDaemonStopsAndReturns(t *testing.T) {
	api := newFakeAPI()
	api.down = true
	m := newModel(t, api)
	finish(m, m.poll())
	wantText(t, m, "Daemon unreachable", "mobius outer", "mobius service install")
	finish(m, press(m, "tab"))
	wantText(t, m, "Daemon unreachable", "mobius outer")
	finish(m, press(m, "tab"))
	wantText(t, m, "Daemon unreachable", "mobius outer")
	press(m, "tab")
	api.change(func() { api.down = false })
	finish(m, m.poll())
	wantText(t, m, "Login broken")
	api.change(func() { api.down = true })
	finish(m, m.poll())
	wantText(t, m, "Login broken", "Daemon unreachable. Showing the last board; it may be out of date.")
	api.change(func() { api.down = false })
	finish(m, m.poll())
	if strings.Contains(screen(t, m), "unreachable") {
		t.Error("the notice stays after the daemon returned")
	}
}

func TestAuthenticationIsExplained(t *testing.T) {
	m := New(testClient(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	finish(m, m.poll())
	wantText(t, m, "Authentication required.", "MOBIUS_API_TOKEN", "daemon.api_token")
	if strings.Contains(screen(t, m), "secret") {
		t.Error("shows the token")
	}
}

func TestPollsNeverOverlap(t *testing.T) {
	m := newModel(t, newFakeAPI())
	first := m.poll()
	if m.poll() != nil {
		t.Fatal("second poll during the first")
	}
	m.Update(tickMsg{})
	if !m.polling || !m.pollAgain {
		t.Fatal("lost the state of the running poll")
	}
	_, again := m.Update(first())
	if again == nil || !m.polling {
		t.Fatal("the waiting poll did not start")
	}
	if _, more := m.Update(again()); more != nil || m.polling {
		t.Fatal("polls without end")
	}
	if _, cmd := m.Update(tickMsg{}); cmd == nil || !m.polling {
		t.Fatal("a tick must start the next poll")
	}
}

func TestNotices(t *testing.T) {
	api := newFakeAPI()
	api.board.AutoSignalInner = true
	m := newModel(t, api)
	finish(m, m.poll())
	wantText(t, m, "Automatic handoff is enabled")
	api.change(func() { api.board.Ingesters[0].Enabled = false })
	finish(m, m.poll())
	wantText(t, m, "No ingester enabled. Check a source in /home/a/.mobius/ingester/AGENTS.md")
	api.change(func() { api.board.Error = "bad config" })
	finish(m, m.poll())
	wantText(t, m, "bad config")
}

func TestScrolling(t *testing.T) {
	api := newFakeAPI()
	var body strings.Builder
	for i := range 200 {
		fmt.Fprintf(&body, "line %d\n", i)
	}
	api.board.Columns[0].Cards[0].Body = body.String() + "THE END"
	for i := range 50 {
		api.board.Columns[0].Cards = append(api.board.Columns[0].Cards, card(fmt.Sprint(100+i), "P3", fmt.Sprintf("More %d", i)))
	}
	m := newModel(t, api)
	finish(m, m.poll())
	press(m, "end")
	wantText(t, m, "> P3 More 49", "OUTER 53/53")
	press(m, "home", "enter", "end")
	wantText(t, m, "THE END")
	top := m.detailsTop
	press(m, "down", "pgdown")
	if m.detailsTop != top {
		t.Error("scrolls past the end")
	}
	press(m, "up")
	if m.detailsTop != top-1 {
		t.Error("cannot scroll back at once")
	}
	m.Update(tea.WindowSizeMsg{Width: 200, Height: 300})
	wantText(t, m, "Login broken", "THE END")
}

// TestEveryPageAtEverySize also covers criterion 2: nothing hostile is drawn.
func TestEveryPageAtEverySize(t *testing.T) {
	sizes := [][2]int{{1, 1}, {10, 3}, {24, 9}, {30, 10}, {40, 12}, {60, 14}, {80, 24}, {97, 31}, {143, 40}, {200, 50}, {260, 80}}
	apis := map[string]http.HandlerFunc{"hostile": hostileAPI, "wide": func(w http.ResponseWriter, r *http.Request) {
		wide := strings.Repeat("日本👨\u200d👩\u200d👧é👍🏽", 40)
		data, _ := json.Marshal(wide)
		s := string(data)
		if r.URL.Path == "/v1/outer/settings" {
			fmt.Fprintf(w, `{"config_dir":%s,"ingester":{"dir":%s,"harness":%s,"model":%s,"schedule":%s},"ingesters":[{"name":%s,"file":%s,"skill":%s,"mcp_servers":[%s]}],"grading":{"text":%s}}`, s, s, s, s, s, s, s, s, s, s)
			return
		}
		fmt.Fprintf(w, `{"error":%s,"columns":[{"id":"outer","cards":[{"id":"1","title":%s,"body":%s,"source_ref":%s,"url":"https://x.test/`+strings.Repeat("a", 500)+`"}]}],"ingesters":[{"name":%s,"enabled":true,"error":%s},{"name":"b","enabled":true}]}`, s, s, s, s, s, s)
	}}
	apis["wide in a modern terminal"] = apis["wide"]
	for name, api := range apis {
		m := New(testClient(t, api))
		if name == "wide in a modern terminal" {
			m.Update(tea.ModeReportMsg{Mode: ansi.ModeUnicodeCore, Value: ansi.ModeReset})
			if m.cells != ansi.GraphemeWidth {
				t.Fatal("ignores the answer of the terminal")
			}
		}
		m.now = func() time.Time { return testNow }
		m.open = func(string) error { return nil }
		m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
		finish(m, m.poll())
		if m.board == nil || m.settings == nil {
			t.Fatal(m.boardErr, m.settingsErr)
		}
		for _, keys := range [][]string{nil, {"]"}, {"]", "enter"}, {"right"}, {"right", "right", "right", "right", "right"}, {"enter"}, {"enter", "end"}, {"o"}, {"r"}, {"r", "down"}, {"tab"}, {"tab", "end"}, {"tab", "tab"}, {"tab", "tab", "end"}} {
			m.page, m.details, m.picking, m.column, m.projectID, m.message, m.polling = loopsPage, false, false, 0, "", "", false
			press(m, keys...)
			for _, size := range sizes {
				m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
				got := screen(t, m)
				// Every row between the frames is as wide as the screen.
				for _, line := range strings.Split(got, "\n") {
					if strings.ContainsAny(line, "│╭╰") && m.cells.StringWidth(line) != size[0] {
						t.Errorf("%s %v %v: broken frame %q", name, keys, size, line)
					}
				}
				if name == "hostile" {
					checkClean(t, fmt.Sprint(keys, size), got)
				}
				if size[0] >= 40 && size[1] >= 12 {
					if strings.Contains(got, "terminal larger to see") {
						t.Errorf("%v %v is refused", keys, size)
					}
					if len(keys) == 1 && keys[0] == "right" && !strings.Contains(got, "TODO") {
						t.Errorf("%v: the selected column is hidden:\n%s", size, got)
					}
				}
			}
			m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
		}
	}
}

func TestWideScreenShowsAllColumns(t *testing.T) {
	m := newModel(t, newFakeAPI())
	finish(m, m.poll())
	m.Update(tea.WindowSizeMsg{Width: 200, Height: 40})
	wantText(t, m, append([]string{}, columns...)...)
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 12})
	press(m, "right", "right", "right", "right", "right", "right")
	wantText(t, m, "DONE", "Inner loop not built")
	press(m, "left", "left", "left", "left", "left", "left")
	wantText(t, m, "P0 Login broken")
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestProgram runs the whole program and looks at the bytes a terminal gets.
func TestProgram(t *testing.T) {
	m := New(testClient(t, hostileAPI))
	in, keys := io.Pipe()
	defer keys.Close()
	var out lockedBuffer
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	p := tea.NewProgram(m, tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(&out), tea.WithWindowSize(100, 30),
		tea.WithEnvironment([]string{"TERM=xterm-256color", "NO_COLOR=1"}), tea.WithoutSignalHandler())
	done := make(chan error, 1)
	go func() { _, err := p.Run(); done <- err }()
	waitFor := func(text string) {
		t.Helper()
		for !strings.Contains(out.String(), text) {
			if ctx.Err() != nil {
				t.Fatalf("no %q in %q", text, out.String())
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitFor("OUTER 1/1")
	io.WriteString(keys, "\r")
	waitFor("Card details")
	io.WriteString(keys, "q")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"\x1b]52", "\x1bP", "\u202e", "\u009b", "ZXZpbA", "\x1b[31m"} {
		if strings.Contains(out.String(), bad) {
			t.Errorf("%q reached the terminal: %q", bad, out.String())
		}
	}
}

func TestDisabledAndQueuedStates(t *testing.T) {
	api := newFakeAPI()
	api.board.Ingesters = []outer.IngesterStatus{
		{Name: "a", State: "disabled"},
		{Name: "b", State: "failed"},
		{Name: "c", Enabled: true, State: "queued"},
	}
	m := newModel(t, api)
	finish(m, m.poll())
	finish(m, press(m, "tab"))
	wantText(t, m, "a  Disabled  Next run", "b  Failed (disabled)", "c  Queued  Next run")
	if !busy(api.board.Ingesters[2]) {
		t.Fatal("queued state should be treated as busy")
	}
}
