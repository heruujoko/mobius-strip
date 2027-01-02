package board

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/outer"
)

// columns are the steps of the whole loop. Only the first one has cards.
var columns = []string{"OUTER", "TODO", "IN PROGRESS", "IN REVIEW", "READY", "DONE"}

const (
	columnWidth   = 24 // narrowest useful column
	cardsWidth    = 32 // the same for the column with cards
	minWidth      = 24
	minBodyHeight = 4
)

// Only the 16 terminal colours are used, so the board follows the user's
// theme. Nothing depends on colour alone.
var (
	plain    = lipgloss.NewStyle()
	bold     = plain.Bold(true)
	faint    = plain.Faint(true)
	reverse  = plain.Reverse(true)
	accent   = plain.Foreground(lipgloss.Color("6")).Bold(true)
	attn     = plain.Foreground(lipgloss.Color("3"))
	failure  = plain.Foreground(lipgloss.Color("1"))
	gradeFor = map[string]lipgloss.Style{
		"P0": plain.Foreground(lipgloss.Color("1")).Bold(true),
		"P1": plain.Foreground(lipgloss.Color("3")).Bold(true),
		"P2": plain.Foreground(lipgloss.Color("4")),
		"P3": plain.Foreground(lipgloss.Color("2")),
	}
)

func (m *Model) View() tea.View {
	v := tea.NewView(strings.Join(m.lines(), "\n"))
	v.AltScreen = true
	return v
}

// lines draws the screen. It never returns more than the terminal can show.
func (m *Model) lines() []string {
	if m.width <= 0 || m.height <= 0 {
		return nil
	}
	var out []string
	if m.width < minWidth || m.bodyHeight() < minBodyHeight {
		out = m.wrap("Make the terminal larger to see the board. q quits.", m.width)
	} else {
		out = append(out, m.header())
		out = append(out, m.notices()...)
		out = append(out, m.body(m.bodyHeight())...)
		out = append(out, m.footer()...)
	}
	out = out[:min(len(out), m.height)]
	for i := range out {
		out[i] = m.cut(out[i], m.width)
	}
	return out
}

func (m *Model) bodyHeight() int {
	return m.height - 1 - len(m.notices()) - len(m.footer())
}

func (m *Model) header() string {
	tabs := []string{" Loops ", " Ingesters ", " Settings "}
	for i := range tabs {
		if page(i) == m.page {
			tabs[i] = reverse.Render("[" + strings.TrimSpace(tabs[i]) + "]")
		}
	}
	return accent.Render("mobius") + "  " + strings.Join(tabs, " ")
}

// notices returns the result of the last key and the state of the daemon.
func (m *Model) notices() []string {
	limit := max(3, m.height/5)
	var out []string
	if m.message != "" && m.now().Before(m.messageUntil) {
		out = m.wrap(m.message, m.width)
		out = out[:min(len(out), limit-1)]
	}
	text := ""
	switch {
	case m.board == nil: // the body explains it
	case m.boardErr != nil:
		text = m.problem() + " Showing the last board; it may be out of date."
	case m.board.Error != "":
		text = m.board.Error
	case len(m.enabled()) == 0:
		text = "No ingester enabled. Check a source in " + m.configDir() + "/ingester/AGENTS.md to enable it."
	case m.board.AutoSignalInner:
		text = "Automatic handoff is enabled, but it has no effect until the inner loop is built."
	}
	if text != "" {
		out = append(out, m.wrap(text, m.width)...)
	}
	out = out[:min(len(out), limit)]
	for i := range out {
		out[i] = attn.Render(out[i])
	}
	return out
}

func (m *Model) problem() string {
	switch {
	case errors.Is(m.boardErr, errUnreachable):
		return "Daemon unreachable."
	case errors.Is(m.boardErr, errAuth):
		return "Authentication required."
	}
	return "Could not load the board: " + strings.TrimSuffix(m.boardErr.Error(), ".") + "."
}

func (m *Model) configDir() string {
	if m.settings != nil && m.settings.ConfigDir != "" {
		return m.settings.ConfigDir
	}
	return "~/.mobius"
}

func (m *Model) footer() []string {
	keys := []string{"arrows/hjkl move", "[/] boards", "enter details", "m assign", "P repopulate", "o open", "r run now", "tab next tab", "esc/q quit"}
	switch {
	case m.picking:
		keys = []string{"up/down choose", "enter run", "esc cancel", "q quit"}
	case m.page == ingestersPage:
		keys = []string{"up/down scroll", "r run now", "tab settings", "esc loops", "q quit"}
	case m.page == settingsPage:
		keys = []string{"up/down scroll", "tab loops", "esc back", "q quit"}
	case m.details:
		keys = []string{"up/down scroll", "m move board", "o open source", "r run now", "tab next tab", "esc back", "q quit"}
	}
	var out []string
	line := ""
	for _, k := range keys {
		if line != "" && m.cells.StringWidth(line+"  "+k) > m.width {
			out, line = append(out, line), ""
		}
		if line != "" {
			line += "  "
		}
		line += k
	}
	out = append(out, line)
	for i := range out {
		out[i] = faint.Render(out[i])
	}
	return out
}

func (m *Model) body(height int) []string {
	switch {
	case m.picking:
		return m.picker(height)
	case m.page == ingestersPage:
		return m.scrollBox("Ingesters", m.ingestersLines(), m.ingestersTop, height)
	case m.page == settingsPage:
		return m.scrollBox("Settings", m.settingsLines(), m.settingTop, height)
	case m.board == nil:
		return m.box("Loops", m.waitingLines(), m.width, height, false)
	case m.details:
		return m.scrollBox("Card details", m.detailLines(), m.detailsTop, height)
	}
	var top []string
	if height >= 4 {
		if bar := m.projectBar(); bar != "" {
			top = append(top, bar)
		}
	}
	return append(top, m.columns(height-len(top))...)
}

func (m *Model) projectBar() string {
	if m.board == nil {
		return ""
	}
	if len(m.board.Projects) == 0 && !m.board.Repopulate.Running && !m.board.Repopulate.Queued && m.board.Repopulate.LastError == "" {
		return ""
	}
	var parts []string
	if p := m.projectByID(m.projectID); p != nil {
		parts = append(parts, accent.Render("Project: "+p.Name), bold.Render("["+projectModeLabel(p.Mode)+"]"))
		if desc := strings.TrimSpace(strings.ReplaceAll(p.Description, "\n", " ")); desc != "" {
			parts = append(parts, faint.Render(desc))
		}
	} else {
		parts = append(parts, accent.Render("Board: Loops"), faint.Render(fmt.Sprintf("%d projects", len(m.board.Projects))))
	}
	switch {
	case m.board.Repopulate.Running:
		parts = append(parts, attn.Render("Repopulating…"))
	case m.board.Repopulate.Queued:
		parts = append(parts, attn.Render("Repopulate queued"))
	case m.board.Repopulate.LastError != "":
		parts = append(parts, failure.Render("Repopulate error: "+m.board.Repopulate.LastError))
	}
	return strings.Join(parts, "  ")
}

func projectModeLabel(mode domain.ProjectMode) string {
	switch mode {
	case domain.ProjectModeIngestOnly:
		return "INGEST ONLY"
	case domain.ProjectModeFreeze:
		return "FREEZE"
	default:
		return "INHERIT"
	}
}

// waitingLines explains why there is nothing to show yet.
func (m *Model) waitingLines() []string {
	w := m.textWidth()
	switch {
	case m.boardErr == nil:
		return []string{"Loading…"}
	case errors.Is(m.boardErr, errAuth):
		return append([]string{bold.Render("Authentication required."), ""},
			m.wrap("Set MOBIUS_API_TOKEN or daemon.api_token in "+m.configDir()+"/mobius.toml to the token of the daemon, then start mobius board again.", w)...)
	case !errors.Is(m.boardErr, errUnreachable):
		return m.wrap(m.problem()+" Trying again…", w)
	}
	lines := m.wrap("Daemon unreachable at "+m.client.base.Host+". Start it with one of:", w)
	lines = append(lines, "  mobius outer", "  mobius service install")
	return append(lines, m.wrap("The board connects by itself.", w)...)
}

// textWidth is the space inside a box that is as wide as the screen.
func (m *Model) textWidth() int { return m.width - 4 }

func (m *Model) clampScroll() {
	visible := m.bodyHeight() - 2
	if m.details && m.board != nil {
		m.detailsTop = max(0, min(m.detailsTop, len(m.detailLines())-visible))
	}
	if m.page == ingestersPage {
		m.ingestersTop = max(0, min(m.ingestersTop, len(m.ingestersLines())-visible))
	}
	if m.page == settingsPage {
		m.settingTop = max(0, min(m.settingTop, len(m.settingsLines())-visible))
	}
}

func (m *Model) scrollBox(title string, lines []string, top, height int) []string {
	visible := height - 2
	if len(lines) > visible {
		end := min(len(lines), top+visible)
		title += fmt.Sprintf(" %d-%d of %d", top+1, end, len(lines))
		lines = lines[top:end]
	}
	return m.box(title, lines, m.width, height, true)
}

// statuses returns one line for each ingester, and one for its error.
func (m *Model) statuses(limit int) []string {
	var out []string
	for i, in := range m.board.Ingesters {
		state := capitalize(in.State)
		if state == "" {
			state = "Waiting"
		}
		if m.running[m.board.names[i]] {
			state = "Starting…"
		}
		style := plain
		switch {
		case busy(in) || m.running[m.board.names[i]]:
			style = attn
		case in.State == "failed":
			style = failure
		}
		result, failed := "No runs yet", in.Error
		if last := in.LastRun; last != nil {
			status := last.Status
			if status == "" {
				status = "unknown"
			}
			result = fmt.Sprintf("%s · %d found · $%.2f", status, last.Found, last.CostUSD)
			if last.FinishedAt != nil {
				result += " · " + m.relative(last.FinishedAt)
			}
			if failed == "" {
				failed = last.Error
			}
		}
		if !in.Enabled && state != "Disabled" {
			state += " (disabled)"
		}
		out = append(out, bold.Render(in.Name)+"  "+style.Render(state)+"  Next run: "+m.relative(in.NextRun)+"  Last: "+result)
		if failed != "" {
			out = append(out, failure.Render("  Error: "+failed))
		}
	}
	if len(out) > limit {
		more := len(out) - limit
		out = out[:limit]
		if limit > 1 {
			out[limit-1] = faint.Render(fmt.Sprintf("… %d more lines; make the terminal larger", more+1))
		}
	}
	return out
}

func (m *Model) columns(height int) []string {
	count := max(1, min(len(columns), 1+(m.width-cardsWidth)/columnWidth))
	first := max(0, m.column-count+1)
	width := m.width / count
	if first == 0 {
		// Cards get the space that the empty columns do not need.
		width = min(width, columnWidth)
	}
	rest := m.width - count*width
	rows := make([]string, height)
	for i := first; i < first+count; i++ {
		w := width
		if i == first {
			w += rest
		}
		title, lines := columns[i], []string(nil)
		if i == 0 {
			title, lines = m.outerColumn(w-4, height-2)
		} else {
			lines = m.wrap("Inner loop not built yet", w-4)
			for j := range lines {
				lines[j] = faint.Render(lines[j])
			}
		}
		for j, line := range m.box(title, lines, w, height, i == m.column) {
			rows[j] += line
		}
	}
	return rows
}

func (m *Model) outerColumn(width, height int) (string, []string) {
	cards := m.cards()
	if len(cards) == 0 {
		return "OUTER 0", m.wrap("Nothing found yet.", width)
	}
	perPage := max(1, height/2)
	first := m.card / perPage * perPage
	var lines []string
	for i := first; i < min(len(cards), first+perPage); i++ {
		c := cards[i]
		grade, ref := gradeName(c), c.SourceRef
		badge := grade
		if grade == "Ungraded" {
			badge, ref = "--", grade+" · "+ref
		}
		if i == m.card {
			// The marker shows the selection without colour or styles too.
			style := bold
			if m.column == 0 {
				style = reverse
			}
			lines = append(lines, style.Render(m.fit("> "+badge+" "+cardTitle(c), width)))
		} else {
			lines = append(lines, "  "+gradeFor[grade].Render(badge)+" "+cardTitle(c))
		}
		lines = append(lines, faint.Render("     "+ref))
	}
	return fmt.Sprintf("OUTER %d/%d", m.card+1, len(cards)), lines
}

func (m *Model) detailLines() []string {
	c := m.selected()
	if c == nil {
		return nil
	}
	w := m.textWidth()
	out := styled(bold, m.wrap(cardTitle(*c), w))
	out = append(out, m.wrap(c.SourceRef, w)...)
	boardName := "Loops"
	if p := m.projectByID(c.ProjectID); p != nil {
		boardName = p.Name + " (" + projectModeLabel(p.Mode) + ")"
	} else if c.ProjectID != "" {
		boardName = c.ProjectID
	}
	if c.ProjectManual {
		boardName += " · manual"
	}
	out = append(out, "", accent.Render("Board"))
	out = append(out, m.wrap(boardName, w)...)
	grade := gradeName(*c)
	reason := ""
	if c.GradeReason != "" {
		reason = " · " + c.GradeReason
	}
	out = append(out, "", accent.Render("Grade"))
	out = append(out, m.wrap(grade+reason, w)...)
	out = append(out, "", accent.Render("Source"))
	if address, err := sourceURL(c.URL); err == nil {
		out = append(out, m.wrap(address, w)...)
	} else {
		out = append(out, "No web address.")
	}
	out = append(out, "", accent.Render("Description"))
	body := c.Body
	if body == "" {
		body = "No description."
	}
	return append(out, m.wrap(body, w)...)
}

func (m *Model) ingestersLines() []string {
	w := m.textWidth()
	if m.board == nil {
		return m.waitingLines()
	}
	var out []string
	heading := func(text string) {
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, styled(accent, m.wrap(text, w))...)
	}
	setting := func(label, value string) {
		if value == "" {
			value = "—"
		}
		out = append(out, m.wrap(label+": "+value, w)...)
	}
	heading("Ingester status")
	if len(m.board.Ingesters) == 0 {
		out = append(out, m.wrap("No ingesters configured.", w)...)
	} else {
		out = append(out, m.statuses(1<<30)...)
	}
	if s := m.settings; s != nil {
		dir := strings.TrimRight(s.Ingester.Dir, "/")
		if dir == "" {
			dir = strings.TrimRight(m.configDir(), "/") + "/ingester"
		}
		heading("Skills")
		setting("Skills folder", dir)
		setting("Entry file", dir+"/AGENTS.md · "+sourceName(s.Ingester.AgentsSource))
		out = append(out, styled(faint, m.wrap(`Run "mobius ingester open <name>" to edit a skill file.`, w))...)
		for _, in := range s.Ingesters {
			status := "Disabled"
			if in.Enabled {
				status = "Enabled"
			}
			heading(in.Name + " · " + status)
			filePath := in.File
			if dir != "" && in.File != "" {
				filePath = dir + "/" + in.File
			}
			setting("File", filePath)
			if in.Error != "" {
				out = append(out, styled(failure, m.wrap("Error: "+in.Error, w))...)
			}
			if len(in.AllowedCommands) > 0 {
				setting("Allowed commands", strings.Join(in.AllowedCommands, ", "))
			}
			if len(in.MCPServers) > 0 {
				setting("MCP servers", strings.Join(in.MCPServers, ", "))
			}
			if len(in.AllowedTools) > 0 {
				setting("Allowed tools", strings.Join(in.AllowedTools, ", "))
			}
		}
	}
	return out
}

func (m *Model) settingsLines() []string {
	w := m.textWidth()
	s := m.settings
	if s == nil {
		if m.boardErr == nil && m.settingsErr != nil {
			return m.wrap("Could not load settings: "+m.settingsErr.Error(), w)
		}
		return m.waitingLines()
	}
	var out []string
	if m.settingsErr != nil {
		out = append(styled(attn, m.wrap("Could not refresh the settings: "+m.settingsErr.Error(), w)), "")
	}
	heading := func(text string) {
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, styled(accent, m.wrap(text, w))...)
	}
	setting := func(label, value string) {
		if value == "" {
			value = "—"
		}
		out = append(out, m.wrap(label+": "+value, w)...)
	}
	heading("General · Read only")
	out = append(out, m.wrap("Edit files in "+m.configDir()+" to change settings. Changes apply on the next tick.", w)...)
	g := s.General
	handoff := "Off"
	if g.AutoSignalInner {
		handoff = "On · no effect until the inner loop is built"
	}
	setting("Auto-send to inner loop", handoff)
	setting("Grading model", g.GradingModel)
	setting("HTTP address", g.HTTPAddr)
	setting("Database", g.DBPath)
	setting("API token set", yesNo(g.APITokenSet))
	ig := s.Ingester
	heading("Ingester · " + sourceName(ig.SettingsSource))
	setting("Skills folder", ig.Dir)
	setting("Harness", ig.Harness)
	setting("Model", ig.Model)
	setting("Schedule", ig.Schedule)
	setting("Sources checklist", sourceName(ig.AgentsSource))
	heading("Grading instructions · " + sourceName(s.Grading.Source))
	return append(out, m.wrap(s.Grading.Text, w)...)
}

func (m *Model) picker(height int) []string {
	names := m.enabled()
	marked := slices.Index(names, m.pick)
	visible := max(1, height-2)
	first := marked / visible * visible
	var lines []string
	for i := first; i < min(len(names), first+visible); i++ {
		in := m.ingester(names[i])
		text := in.Name + "  " + capitalize(in.State)
		if i == marked {
			lines = append(lines, reverse.Render(m.fit("> "+text, m.textWidth())))
		} else {
			lines = append(lines, "  "+text)
		}
	}
	return m.box("Run which ingester now?", lines, m.width, height, true)
}

// relative follows the wording of the dashboard.
func (m *Model) relative(t *time.Time) string {
	if t == nil {
		return "Not scheduled"
	}
	secs := t.Sub(m.now()).Seconds()
	abs := math.Abs(secs)
	value, unit := abs/60, "min"
	switch {
	case abs < 45 && secs >= 0:
		return "now"
	case abs < 45:
		return "just now"
	case abs >= 86400:
		value, unit = abs/86400, "day"
	case abs >= 3600:
		value, unit = abs/3600, "hr"
	}
	if secs > 0 {
		return fmt.Sprintf("in %.0f %s", math.Round(value), unit)
	}
	return fmt.Sprintf("%.0f %s ago", math.Round(value), unit)
}

func gradeName(c outer.Card) string {
	if _, ok := gradeFor[string(c.Grade)]; ok {
		return string(c.Grade)
	}
	return "Ungraded"
}

func cardTitle(c outer.Card) string {
	if strings.TrimSpace(c.Title) == "" {
		return "Untitled"
	}
	return c.Title
}

func sourceName(value string) string {
	if value == "override" {
		return "Your override"
	}
	return "Default"
}

func yesNo(v bool) string {
	if v {
		return "Yes"
	}
	return "No"
}

func capitalize(s string) string {
	r := []rune(s)
	if len(r) > 0 {
		r[0] = unicode.ToUpper(r[0])
	}
	return string(r)
}

func styled(style lipgloss.Style, lines []string) []string {
	for i := range lines {
		lines[i] = style.Render(lines[i])
	}
	return lines
}

// wrap breaks text into lines of at most width cells.
func (m *Model) wrap(text string, width int) []string {
	return strings.Split(m.cells.Wrap(text, max(1, width), ""), "\n")
}

// cut shortens one line to at most width cells.
func (m *Model) cut(line string, width int) string {
	return m.cells.Truncate(line, width, "…")
}

// fit makes one line exactly width cells wide.
func (m *Model) fit(line string, width int) string {
	line = m.cut(line, width)
	return line + strings.Repeat(" ", max(0, width-m.cells.StringWidth(line)))
}

// box draws a frame of exactly width by height cells with the title in its
// top border.
func (m *Model) box(title string, lines []string, width, height int, active bool) []string {
	border := faint
	if active {
		border = accent
	}
	inner := width - 4
	title = m.cut(title, inner)
	out := []string{border.Render("╭ ") + bold.Render(title) + border.Render(" "+strings.Repeat("─", inner-m.cells.StringWidth(title))+"╮")}
	for i := range height - 2 {
		line := ""
		if i < len(lines) {
			line = lines[i]
		}
		out = append(out, border.Render("│")+" "+m.fit(line, inner)+" "+border.Render("│"))
	}
	return append(out, border.Render("╰"+strings.Repeat("─", width-2)+"╯"))
}
