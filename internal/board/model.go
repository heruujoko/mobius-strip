package board

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/heruujoko/mobius-strip/internal/outer"
)

const pollInterval = 2 * time.Second

type page int

const (
	loopsPage page = iota
	settingsPage
)

// Model is the state of the terminal board.
type Model struct {
	client *Client
	now    func() time.Time
	open   func(address string) error

	width, height int
	cells         ansi.Method // how the terminal measures joined characters
	page          page

	board       *Board
	boardErr    error // why the last poll failed, nil after a good one
	settings    *outer.SettingsView
	settingsErr error

	polling   bool // a request is on its way
	pollAgain bool // something changed during that request

	column     int
	card       int    // index of the selected card
	cardID     string // finds the selected card again after a refresh
	details    bool
	detailsTop int
	settingTop int

	picking bool   // choosing the ingester to run
	pick    string // original name of the marked ingester
	running map[string]bool

	message      string // result of the last key, shown for a while
	messageUntil time.Time
}

// New returns a board that reads from client.
func New(client *Client) *Model {
	return &Model{client: client, now: time.Now, open: openURL, running: map[string]bool{}}
}

type (
	tickMsg struct{}
	pollMsg struct {
		board       *Board
		boardErr    error
		settings    *outer.SettingsView
		settingsErr error
	}
	runMsg struct {
		name, label string
		err         error
	}
	openMsg struct{ err error }
)

func tick() tea.Cmd {
	return tea.Tick(pollInterval, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m *Model) Init() tea.Cmd { return tea.Batch(m.poll(), tick()) }

// poll reads the board, and the settings when they are needed. Only one poll
// runs at a time; a second one waits for the first.
func (m *Model) poll() tea.Cmd {
	if m.polling {
		m.pollAgain = true
		return nil
	}
	m.polling, m.pollAgain = true, false
	client := m.client
	// The board page needs the settings once, for the configuration folder.
	wantSettings := m.page == settingsPage || m.settings == nil
	return func() tea.Msg {
		var msg pollMsg
		msg.board, msg.boardErr = client.Board(context.Background())
		if wantSettings && !errors.Is(msg.boardErr, errUnreachable) && !errors.Is(msg.boardErr, errAuth) {
			msg.settings, msg.settingsErr = client.Settings(context.Background())
		}
		return msg
	}
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.ModeReportMsg:
		// Bubble Tea switches to whole characters on the same answer. Both
		// must measure alike, or emoji move the frames.
		if msg.Mode == ansi.ModeUnicodeCore && (msg.Value == ansi.ModeReset || msg.Value == ansi.ModeSet || msg.Value == ansi.ModePermanentlySet) {
			m.cells = ansi.GraphemeWidth
		}
	case tickMsg:
		cmd = tick()
		if !m.polling {
			cmd = tea.Batch(m.poll(), cmd)
		}
	case pollMsg:
		m.polling = false
		m.boardErr = msg.boardErr
		if msg.board != nil {
			m.setBoard(msg.board)
		}
		if msg.settings != nil || msg.settingsErr != nil {
			m.settingsErr = msg.settingsErr
		}
		if msg.settings != nil {
			m.settings = msg.settings
		}
		if m.pollAgain {
			cmd = m.poll()
		}
	case runMsg:
		delete(m.running, msg.name)
		if msg.err != nil {
			m.say(15*time.Second, "Could not start %s: %v", msg.label, msg.err)
		} else {
			m.say(5*time.Second, "Run requested for %s.", msg.label)
		}
		cmd = m.poll()
	case openMsg:
		if msg.err != nil {
			m.say(15*time.Second, "Could not open the source: %v", msg.err)
		}
	case tea.KeyPressMsg:
		cmd = m.key(msg.String())
	}
	m.clampScroll()
	return m, cmd
}

func (m *Model) say(d time.Duration, format string, args ...any) {
	m.message, m.messageUntil = fmt.Sprintf(format, args...), m.now().Add(d)
}

// setBoard replaces the board and keeps the same card selected, also when it
// moved to another place.
func (m *Model) setBoard(b *Board) {
	m.board = b
	cards := m.cards()
	i := slices.IndexFunc(cards, func(c outer.Card) bool { return c.ID == m.cardID })
	if i < 0 {
		m.details = false
		i = m.card
	}
	m.selectCard(i)
	if m.picking && !slices.Contains(m.enabled(), m.pick) {
		m.picking = false
	}
}

func (m *Model) selectCard(i int) {
	cards := m.cards()
	m.card, m.cardID = max(0, min(i, len(cards)-1)), ""
	if len(cards) > 0 {
		m.cardID = cards[m.card].ID
	}
}

// cards returns the cards of the outer column, the only one in use so far.
func (m *Model) cards() []outer.Card {
	if m.board != nil {
		for _, c := range m.board.Columns {
			if c.ID == "outer" {
				return c.Cards
			}
		}
	}
	return nil
}

func (m *Model) selected() *outer.Card {
	cards := m.cards()
	if m.column != 0 || m.card >= len(cards) {
		return nil
	}
	return &cards[m.card]
}

// enabled returns the original names of the ingesters that can run.
func (m *Model) enabled() []string {
	var names []string
	if m.board != nil {
		for i, in := range m.board.Ingesters {
			if in.Enabled {
				names = append(names, m.board.names[i])
			}
		}
	}
	return names
}

// ingester finds the status that belongs to an original name.
func (m *Model) ingester(name string) outer.IngesterStatus {
	return m.board.Ingesters[slices.Index(m.board.names, name)]
}

func (m *Model) key(key string) tea.Cmd {
	switch key {
	case "ctrl+c", "q":
		return tea.Quit
	}
	switch {
	case m.picking:
		return m.pickerKey(key)
	case key == "tab" && m.page == loopsPage:
		m.page = settingsPage
		return m.poll()
	case m.page == settingsPage:
		if key == "tab" || key == "esc" {
			m.page = loopsPage
			return nil
		}
		m.settingTop = m.scroll(key, m.settingTop)
		return nil
	case key == "o":
		return m.openSource()
	case key == "r":
		return m.runKey()
	case m.details:
		if key == "esc" {
			m.details = false
			return nil
		}
		m.detailsTop = m.scroll(key, m.detailsTop)
		return nil
	}
	return m.boardKey(key)
}

func (m *Model) boardKey(key string) tea.Cmd {
	switch key {
	case "esc":
		return tea.Quit
	case "left", "h":
		m.column = max(0, m.column-1)
	case "right", "l":
		m.column = min(len(columns)-1, m.column+1)
	case "enter":
		if m.selected() != nil {
			m.details, m.detailsTop = true, 0
		}
	}
	if m.column != 0 {
		return nil
	}
	switch key {
	case "up", "k":
		m.selectCard(m.card - 1)
	case "down", "j":
		m.selectCard(m.card + 1)
	case "home", "g":
		m.selectCard(0)
	case "end", "G":
		m.selectCard(len(m.cards()) - 1)
	}
	return nil
}

// scroll returns the new first line. clampScroll corrects it to the text.
func (m *Model) scroll(key string, top int) int {
	step := max(1, m.bodyHeight()-3)
	switch key {
	case "up", "k":
		top--
	case "down", "j":
		top++
	case "pgup":
		top -= step
	case "pgdown", "space":
		top += step
	case "home", "g":
		top = 0
	case "end", "G":
		top = 1 << 30
	}
	return top
}

func (m *Model) openSource() tea.Cmd {
	card := m.selected()
	if card == nil {
		return nil
	}
	address, err := sourceURL(card.URL)
	if err != nil {
		m.say(15*time.Second, "Could not open the source: %v", err)
		return nil
	}
	m.say(5*time.Second, "Opening the source in the browser of the machine that runs this board.")
	open := m.open
	return func() tea.Msg { return openMsg{open(address)} }
}

func (m *Model) runKey() tea.Cmd {
	if m.board == nil {
		return nil
	}
	names := m.enabled()
	switch len(names) {
	case 0:
		m.say(5*time.Second, "No ingester enabled.")
		return nil
	case 1:
		return m.run(names[0])
	}
	m.picking, m.pick = true, names[0]
	return nil
}

func (m *Model) pickerKey(key string) tea.Cmd {
	names := m.enabled()
	i := slices.Index(names, m.pick)
	switch key {
	case "esc":
		m.picking = false
	case "up", "k":
		m.pick = names[max(0, i-1)]
	case "down", "j":
		m.pick = names[min(len(names)-1, i+1)]
	case "enter":
		m.picking = false
		return m.run(m.pick)
	}
	return nil
}

func (m *Model) run(name string) tea.Cmd {
	in := m.ingester(name)
	if m.running[name] || busy(in) {
		m.say(5*time.Second, "%s is already running.", in.Name)
		return nil
	}
	m.running[name] = true
	m.message = ""
	client := m.client
	return func() tea.Msg {
		return runMsg{name: name, label: in.Name, err: client.Run(context.Background(), name)}
	}
}

func busy(in outer.IngesterStatus) bool {
	return in.State == "fetching" || in.State == "grading" || in.State == "queued"
}
