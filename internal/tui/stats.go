package tui

import (
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/stats"
)

// statsState is the window of the statistics.
type statsState struct {
	pages []stats.Section // nil until they were worked out
	cur   int
	err   string
	busy  bool // they are being worked out
	at    time.Time
	stale bool // something that they go by changed since
	room  int  // the lines on screen
}

// It takes a second or so to work them out, and the backup changes all the
// time while it is read.
const (
	statsRest  = 2 * time.Second
	statsEvery = time.Minute // while something is transferred
)

type msgStats struct {
	of  *stats.Stats
	err error
}

func (m *Model) openStats() tea.Cmd {
	m.modal, m.modalScroll, m.stats.cur = ModalStats, 0, 0
	return m.cmdStats()
}

// cmdStats works the statistics out, with what the transfers that go on did so
// far.
func (m *Model) cmdStats() tea.Cmd {
	s := &m.stats
	if s.busy {
		s.stale = true
		return nil
	}
	s.busy, s.stale = true, false
	ctx, seen, matched, entries, going := m.ctx, m.watch, slices.Clone(m.malMatched), m.backupEntries(), m.going()
	return func() tea.Msg {
		for _, j := range going {
			m.noteWork(j, false)
		}
		src, err := stats.Read(ctx, seen, matched, entries())
		return msgStats{stats.Of(src), err}
	}
}

func (m *Model) handleStats(msg msgStats) {
	s := &m.stats
	s.busy, s.at, s.pages, s.err = false, time.Now(), msg.of.Sections(), ""
	if msg.err != nil {
		s.err = msg.err.Error()
	}
}

// statsTick works them out again when there is reason to, for who sees them.
func (m *Model) statsTick(now time.Time) tea.Cmd {
	s := &m.stats
	if m.modal != ModalStats || s.busy {
		return nil
	}
	if ago := now.Sub(s.at); s.stale && ago >= statsRest || ago >= statsEvery && len(m.going()) > 0 {
		return m.cmdStats()
	}
	return nil
}

func (m *Model) handleStatsKey(key string) (tea.Model, tea.Cmd) {
	s := &m.stats
	turn := func(by int) {
		if n := len(s.pages); n > 0 {
			s.cur, m.modalScroll = (s.cur+by+n)%n, 0
		}
	}
	page := max(1, s.room-2)
	switch key {
	case "esc", "q", "H":
		m.modal = ModalNone
	case "right", "l", "tab":
		turn(1)
	case "left", "h", "shift+tab":
		turn(-1)
	case "up", "k":
		m.modalScroll = max(0, m.modalScroll-1)
	case "down", "j":
		m.modalScroll++
	case "pgup", "ctrl+b":
		m.modalScroll = max(0, m.modalScroll-page)
	case "pgdown", "ctrl+f", " ":
		m.modalScroll += page
	case "home", "g":
		m.modalScroll = 0
	case "end", "G":
		m.modalScroll = 1 << 20 // as far as there is
	case "D": // the pages speak of it
		return m, m.openBackup()
	}
	return m, nil
}

func paintWith(st interface{ Render(...string) string }) func(string) string {
	return func(s string) string { return st.Render(s) }
}

var statsInk = stats.Ink{
	Title:  paintWith(styleSection),
	Strong: paintWith(styleRowNormal.Bold(true)),
	Text:   paintWith(styleRowNormal),
	Muted:  paintWith(styleMuted),
	Bar:    paintWith(styleAccent.Bold(false)),
}

func (m *Model) viewStatsModal(w, h, boxW, innerW int) string {
	s := &m.stats
	title, hint := i18n.T("Statistics"), i18n.T("←→ Page · D Backup · ↑↓ Scroll · Esc")
	if s.pages == nil {
		return m.renderListModal(w, h, boxW, title, []string{styleCyan.Render(m.spin()) + styleMuted.Render(i18n.T(" Counting…"))}, hint, inView{first: -1})
	}
	page := s.pages[s.cur]
	var head, lines []string
	if h < 24 { // no room for the names of all
		head = []string{tapSides(styleTabActive, "‹ "+page.Name+" ›", innerW)}
	} else {
		names := make([]string, len(s.pages))
		for i, p := range s.pages {
			names[i] = p.Name
		}
		head = append(sectionNames(names, s.cur, innerW), "")
	}
	if s.err != "" {
		lines = append(lines, styleRed.Render(glyphErr+" "+s.err), "")
	}
	lines = append(lines, page.Draw(innerW, statsInk)...)
	s.room = max(1, h-2-modalPadV(h)*2-len(head))
	return m.renderListModal(w, h, boxW, title, lines, hint, inView{first: -1, head: head, fill: true})
}
