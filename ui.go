package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// Palette tuned for dark terminals, 256-color.
var (
	styleRunning = lipgloss.NewStyle().Foreground(lipgloss.Color("10")).Bold(true)
	styleIdle    = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
	styleDormant = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	styleID      = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	styleAge     = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	styleTitle   = lipgloss.NewStyle().Foreground(lipgloss.Color("15"))
	styleBranch  = lipgloss.NewStyle().Foreground(lipgloss.Color("208")) // "(Branch)" suffix = fork marker
	styleGit     = lipgloss.NewStyle().Foreground(lipgloss.Color("39"))  // git branch = cyan
	styleTool    = lipgloss.NewStyle().Foreground(lipgloss.Color("14"))
	styleQueue   = lipgloss.NewStyle().Foreground(lipgloss.Color("13"))
	styleHeader  = lipgloss.NewStyle().Foreground(lipgloss.Color("250")).Bold(true)
	styleProject = lipgloss.NewStyle().Foreground(lipgloss.Color("177")).Bold(true)
	styleFooter  = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	styleCursor  = lipgloss.NewStyle().Background(lipgloss.Color("237"))
	styleTree    = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
)

type tickMsg time.Time
type watchMsg WatchEvent
type watchClosedMsg struct{}

// rowKind distinguishes rows in the rendered list.
type rowKind int

const (
	rowProject rowKind = iota // project header; not selectable
	rowSession                // session summary + detail; selectable
)

type row struct {
	kind    rowKind
	project *Project
	node    *ForkNode // set for rowSession
	height  int       // visible lines this row consumes
}

type tuiModel struct {
	title    string               // e.g. "claude-logs · all projects" or a single dir label
	projects map[string]*Project  // keyed by dir
	ordered  []*Project           // sorted for render (most-recently-active first)
	rows     []row                // flat list of render rows
	sessIdx  []int                // row indices that are selectable (rowSession)
	cursor   int                  // index into sessIdx
	offset   int                  // first visible line in rows
	width    int
	height   int
	now      time.Time

	watcher *Watcher
	events  <-chan WatchEvent

	// nameCollides[name] > 1 means the header should display a qualifier.
	nameCollides map[string]int
}

// RunTUI starts the interactive dashboard.
// projects must already be loaded. The watcher tails each project's directory.
func RunTUI(title string, projects []*Project) error {
	m := newModel(title, projects)

	dirs := make([]string, 0, len(projects))
	for _, p := range projects {
		dirs = append(dirs, p.Dir)
	}
	if w, err := NewWatcher(dirs...); err == nil {
		m.watcher = w
		m.events = w.Events()
		defer w.Close()
	} else {
		fmt.Fprintf(os.Stderr, "warn: watcher disabled: %v\n", err)
	}

	p := tea.NewProgram(m, tea.WithAltScreen())
	_, err := p.Run()
	return err
}

// RenderPreview renders one frame at a given size for non-TTY testing.
func RenderPreview(title string, projects []*Project, width, height int) string {
	m := newModel(title, projects)
	m.width = width
	m.height = height
	return m.View() + "\n"
}

func newModel(title string, projects []*Project) tuiModel {
	m := tuiModel{
		title:    title,
		projects: make(map[string]*Project, len(projects)),
		now:      time.Now(),
	}
	for _, p := range projects {
		m.projects[p.Dir] = p
	}
	m.rebuild()
	return m
}

// rebuild regenerates ordered/rows/sessIdx from the current project set.
// Keeps the cursor roughly in place if possible.
func (m *tuiModel) rebuild() {
	// Sort projects: most recent activity first. Single-project case keeps
	// the one project pinned.
	m.ordered = m.ordered[:0]
	for _, p := range m.projects {
		m.ordered = append(m.ordered, p)
	}
	sort.Slice(m.ordered, func(i, j int) bool {
		ti, tj := m.ordered[i].LastActivity(), m.ordered[j].LastActivity()
		return ti.After(tj)
	})

	// Detect name collisions so we can annotate headers with a qualifier.
	nameCount := map[string]int{}
	for _, p := range m.ordered {
		nameCount[p.Name]++
	}
	m.nameCollides = nameCount

	m.rows = m.rows[:0]
	m.sessIdx = m.sessIdx[:0]
	for _, p := range m.ordered {
		m.rows = append(m.rows, row{kind: rowProject, project: p, height: 1})
		for _, n := range p.Forest.Flat() {
			m.sessIdx = append(m.sessIdx, len(m.rows))
			m.rows = append(m.rows, row{kind: rowSession, project: p, node: n, height: 2})
		}
		// blank row between projects as a visual gap
		if len(m.ordered) > 1 {
			m.rows = append(m.rows, row{kind: rowProject, project: nil, height: 1})
		}
	}
	if m.cursor >= len(m.sessIdx) {
		m.cursor = len(m.sessIdx) - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
	m.clampOffset()
}

func (m tuiModel) Init() tea.Cmd {
	if m.events != nil {
		return tea.Batch(tickCmd(), listenCmd(m.events))
	}
	return tickCmd()
}

func tickCmd() tea.Cmd {
	return tea.Tick(2*time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func listenCmd(ch <-chan WatchEvent) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return watchClosedMsg{}
		}
		return watchMsg(ev)
	}
}

func (m tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.clampOffset()
	case tea.KeyMsg:
		switch msg.String() {
		case "q", "ctrl+c", "esc":
			return m, tea.Quit
		case "up", "k":
			if m.cursor > 0 {
				m.cursor--
				m.ensureVisible()
			}
		case "down", "j":
			if m.cursor < len(m.sessIdx)-1 {
				m.cursor++
				m.ensureVisible()
			}
		case "home", "g":
			m.cursor = 0
			m.offset = 0
		case "end", "G":
			m.cursor = len(m.sessIdx) - 1
			m.ensureVisible()
		case "r":
			m.reloadAll()
		}
	case tickMsg:
		m.now = time.Now()
		for _, p := range m.projects {
			for _, s := range p.Sessions {
				s.FinalizeStatus(m.now)
			}
		}
		return m, tickCmd()
	case watchMsg:
		m.handleWatch(WatchEvent(msg))
		return m, listenCmd(m.events)
	case watchClosedMsg:
		m.events = nil
	}
	return m, nil
}

func (m *tuiModel) handleWatch(ev WatchEvent) {
	dir := filepath.Clean(filepath.Dir(ev.Path))
	p := m.projects[dir]

	switch ev.Op {
	case WatchCreate:
		recs, err := ParseFile(ev.Path)
		if err != nil {
			return
		}
		s := Aggregate(ev.Path, recs)
		if fi, err := os.Stat(ev.Path); err == nil {
			s.Offset = fi.Size()
		}
		if p == nil {
			// New project appearing mid-session. Watcher wasn't following it
			// but the event leaked through somehow — build a fresh Project.
			p = &Project{Dir: dir, Sessions: map[string]*SessionState{}}
			m.projects[dir] = p
		}
		p.Sessions[ev.Path] = s
		p.Rebuild()
		m.rebuild()

	case WatchWrite:
		if p == nil {
			return
		}
		s, ok := p.Sessions[ev.Path]
		if !ok {
			m.handleWatch(WatchEvent{Path: ev.Path, Op: WatchCreate})
			return
		}
		recs, newOffset, err := ParseFileFrom(ev.Path, s.Offset)
		if err != nil {
			return
		}
		for _, r := range recs {
			s.Apply(r)
		}
		s.Offset = newOffset
		s.FinalizeStatus(time.Now())
		p.Rebuild()
		m.rebuild()

	case WatchRemove:
		if p == nil {
			return
		}
		if _, ok := p.Sessions[ev.Path]; ok {
			delete(p.Sessions, ev.Path)
			if len(p.Sessions) == 0 {
				delete(m.projects, dir)
			} else {
				p.Rebuild()
			}
			m.rebuild()
		}
	}
}

func (m *tuiModel) reloadAll() {
	for dir := range m.projects {
		if fresh := LoadProject(dir); fresh != nil {
			m.projects[dir] = fresh
		}
	}
	m.rebuild()
}

func (m tuiModel) viewportLines() int {
	h := m.height - 3 // header + blank + footer
	if h < 2 {
		h = 2
	}
	return h
}

// ensureVisible scrolls so the selected session's starting line is on screen.
func (m *tuiModel) ensureVisible() {
	if len(m.sessIdx) == 0 {
		return
	}
	rowIdx := m.sessIdx[m.cursor]
	line := m.lineOfRow(rowIdx)
	cap := m.viewportLines()

	if line < m.offset {
		m.offset = line
	} else if line+m.rows[rowIdx].height > m.offset+cap {
		m.offset = line + m.rows[rowIdx].height - cap
	}
	m.clampOffset()
}

// lineOfRow computes cumulative line position of rowIdx in the rendered list.
func (m tuiModel) lineOfRow(rowIdx int) int {
	total := 0
	for i := 0; i < rowIdx && i < len(m.rows); i++ {
		total += m.rows[i].height
	}
	return total
}

func (m tuiModel) totalLines() int {
	t := 0
	for _, r := range m.rows {
		t += r.height
	}
	return t
}

func (m *tuiModel) clampOffset() {
	max := m.totalLines() - m.viewportLines()
	if max < 0 {
		max = 0
	}
	if m.offset > max {
		m.offset = max
	}
	if m.offset < 0 {
		m.offset = 0
	}
}

func (m tuiModel) View() string {
	if m.width == 0 {
		return "loading…"
	}
	var b strings.Builder
	b.WriteString(m.header())
	b.WriteByte('\n')
	b.WriteString(m.list())
	// Fill any remaining vertical space so the footer sticks to the bottom.
	pad := m.viewportLines() - m.visibleLines()
	for i := 0; i < pad; i++ {
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	b.WriteString(m.footer())
	return b.String()
}

func (m tuiModel) visibleLines() int {
	total := 0
	for i := 0; i < len(m.rows); i++ {
		start := m.lineOfRow(i)
		if start >= m.offset+m.viewportLines() {
			break
		}
		if start+m.rows[i].height <= m.offset {
			continue
		}
		total += m.rows[i].height
	}
	if total > m.viewportLines() {
		total = m.viewportLines()
	}
	return total
}

func (m tuiModel) header() string {
	totalSess, running := 0, 0
	for _, p := range m.projects {
		n, r := p.Counts()
		totalSess += n
		running += r
	}
	parts := []string{fmt.Sprintf("%d sessions", totalSess)}
	if running > 0 {
		parts = append(parts, styleRunning.Render(fmt.Sprintf("%d●", running)))
	}
	if m.events == nil {
		parts = append(parts, styleDormant.Render("(no-watch)"))
	}
	head := styleHeader.Render(m.title) + "  " + strings.Join(parts, " · ")
	return truncateANSI(head, m.width)
}

func (m tuiModel) footer() string {
	return styleFooter.Render("q quit · j/k move · g/G top/bottom · r reload")
}

// list renders the visible slice of rows.
func (m tuiModel) list() string {
	var b strings.Builder
	cap := m.viewportLines()
	cursorRowIdx := -1
	if len(m.sessIdx) > 0 {
		cursorRowIdx = m.sessIdx[m.cursor]
	}

	lines := 0
	for i := 0; i < len(m.rows); i++ {
		start := m.lineOfRow(i)
		if start+m.rows[i].height <= m.offset {
			continue
		}
		if start >= m.offset+cap {
			break
		}
		r := m.rows[i]
		switch r.kind {
		case rowProject:
			if r.project == nil {
				// spacer between projects
				b.WriteByte('\n')
				lines++
				continue
			}
			b.WriteString(truncateANSI(m.projectHeader(r.project), m.width))
			b.WriteByte('\n')
			lines++
		case rowSession:
			summary, detail := m.renderSession(r.project, r.node, i == cursorRowIdx)
			b.WriteString(summary)
			b.WriteByte('\n')
			b.WriteString(detail)
			b.WriteByte('\n')
			lines += 2
		}
		if lines >= cap {
			break
		}
	}
	return b.String()
}

func (m tuiModel) projectHeader(p *Project) string {
	n, running := p.Counts()
	counts := fmt.Sprintf("%d", n)
	if running > 0 {
		counts += "/" + styleRunning.Render(fmt.Sprintf("%d●", running))
	}
	name := p.Name
	qualifier := ""
	if m.nameCollides != nil && m.nameCollides[name] > 1 {
		qualifier = " " + styleDormant.Render("("+ProjectQualifier(p)+")")
	}
	return styleProject.Render("▣ "+name) + qualifier + "  " + styleDormant.Render(counts)
}

func (m tuiModel) renderSession(_ *Project, n *ForkNode, selected bool) (string, string) {
	s := n.Session

	// Tree indent inside a fork family.
	treePrefix := "  "
	if n.Depth > 0 {
		treePrefix = "  " + strings.Repeat("  ", n.Depth-1) + styleTree.Render("└ ")
	}

	glyph := statusGlyphTUI(s.Status)
	id := styleID.Render(shortID(s.ID))
	age := styleAge.Render(rightPad(sinceShort(m.now, s.LastActivity), 5))
	branch := renderBranch(s.GitBranch)
	title := renderTitle(s)

	qBadge := ""
	if s.QueueDepth > 0 {
		qBadge = " " + styleQueue.Render(fmt.Sprintf("+%d", s.QueueDepth))
	}

	summary := fmt.Sprintf("%s%s %s %s %s %s%s", treePrefix, glyph, id, age, branch, title, qBadge)

	var detail string
	if s.CurrentTool != nil {
		ct := s.CurrentTool
		d := styleTool.Render("▶ " + ct.Name)
		if ct.InputSummary != "" {
			d += styleTool.Render(": ") + ct.InputSummary
		}
		if !ct.StartedAt.IsZero() {
			d += styleAge.Render("  " + sinceShort(m.now, ct.StartedAt))
		}
		detail = d
	} else if s.AwaitingUser {
		detail = styleTool.Render("▶ awaiting assistant")
	} else if top := s.TopRecent(2); len(top) > 0 {
		parts := make([]string, 0, len(top))
		for _, e := range top {
			tag := e.Name
			if e.Summary != "" {
				tag += ":" + e.Summary
			}
			if e.DurationMs > 0 {
				tag += "·" + durationString(e.DurationMs)
			}
			parts = append(parts, tag)
		}
		detail = styleDormant.Render("· " + strings.Join(parts, "  "))
	}
	detailPad := "    "
	if n.Depth > 0 {
		detailPad = "    " + strings.Repeat("  ", n.Depth-1) + "  "
	}
	detail = styleTree.Render(detailPad) + detail

	summary = truncateANSI(summary, m.width)
	detail = truncateANSI(detail, m.width)

	if selected {
		summary = styleCursor.Render(padRight(summary, m.width))
	}
	return summary, detail
}

// renderBranch formats git branch as a fixed-width cyan tag. "HEAD" is shown
// verbatim (signal that this session is on a detached HEAD / worktree).
const branchWidth = 8

func renderBranch(b string) string {
	if b == "" {
		return styleGit.Render(rightPad("-", branchWidth))
	}
	r := []rune(b)
	if len(r) > branchWidth {
		b = string(r[:branchWidth-1]) + "…"
	}
	return styleGit.Render(rightPad(b, branchWidth))
}

func renderTitle(s *SessionState) string {
	title := s.Title
	if title == "" {
		title = "(untitled)"
	}
	if idx := strings.LastIndex(title, "(Branch)"); idx >= 0 {
		head := strings.TrimRight(title[:idx], " ")
		return styleTitle.Render(head) + " " + styleBranch.Render("(Branch)")
	}
	return styleTitle.Render(title)
}

func statusGlyphTUI(st Status) string {
	switch st {
	case StatusRunning:
		return styleRunning.Render("●")
	case StatusIdle:
		return styleIdle.Render("○")
	default:
		return styleDormant.Render("·")
	}
}

func sinceShort(now, t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := now.Sub(t)
	// Sub-second negative drift is clock skew with the session writer, not
	// a real future timestamp. Clamp.
	if d < 0 && d > -5*time.Second {
		return "now"
	}
	if d < 0 {
		return "future"
	}
	switch {
	case d < 5*time.Second:
		return "now"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours())/24)
	}
}

// truncateANSI trims a string with embedded ANSI escapes to target visible width.
// Appends a reset only when any escape was actually emitted.
func truncateANSI(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= w {
		return s
	}
	runes := []rune(s)
	var out []rune
	width := 0
	inEscape := false
	sawEscape := false
	for _, r := range runes {
		if inEscape {
			out = append(out, r)
			if r == 'm' {
				inEscape = false
			}
			continue
		}
		if r == '\x1b' {
			inEscape = true
			sawEscape = true
			out = append(out, r)
			continue
		}
		rw := runeWidth(r)
		if width+rw > w {
			break
		}
		width += rw
		out = append(out, r)
	}
	result := string(out)
	if sawEscape {
		result += "\x1b[0m"
	}
	return result
}

func runeWidth(r rune) int {
	if r == 0 {
		return 0
	}
	if r >= 0x1100 && (r <= 0x115F ||
		(r >= 0x2E80 && r <= 0x303E) ||
		(r >= 0x3041 && r <= 0x33FF) ||
		(r >= 0x3400 && r <= 0x4DBF) ||
		(r >= 0x4E00 && r <= 0x9FFF) ||
		(r >= 0xA000 && r <= 0xA4CF) ||
		(r >= 0xAC00 && r <= 0xD7A3) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0xFE30 && r <= 0xFE4F) ||
		(r >= 0xFF00 && r <= 0xFF60) ||
		(r >= 0xFFE0 && r <= 0xFFE6) ||
		(r >= 0x1F300 && r <= 0x1FAFF)) {
		return 2
	}
	return 1
}

func rightPad(s string, n int) string {
	if lipgloss.Width(s) >= n {
		return s
	}
	return s + strings.Repeat(" ", n-lipgloss.Width(s))
}

func padRight(s string, w int) string {
	gap := w - lipgloss.Width(s)
	if gap <= 0 {
		return s
	}
	return s + strings.Repeat(" ", gap)
}
