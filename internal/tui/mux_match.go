package tui

import (
	"context"
	"path"
	"slices"
	"sync/atomic"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/transfer"
)

// muxMatch is the list, over the matches of a merge, where a video is given a
// file of the sources by hand, or a file its video.
type muxMatch struct {
	id     string // of what is being matched
	ep     string // its episode
	name   string // with that
	video  bool   // or else a file of the sources
	list   []mux.Candidate
	cur    int
	alike  []mux.Match // others that would follow from the one in focus
	byHand bool        // it was given one before
}

// withEpisode puts the episode before a name, as narrow screens cut the end.
func withEpisode(ep, name string) string {
	if ep == "" {
		return name
	}
	return ep + " · " + name
}

// matchByHand opens the list for the row in focus.
func (m *Model) matchByHand() {
	s := &m.mux
	if s.hold == nil || s.cur >= len(s.review.rows) {
		return
	}
	r := &s.review.rows[s.cur]
	l := &muxMatch{id: r.id, video: r.job != nil || r.video, ep: r.ep, name: withEpisode(r.ep, r.file)}
	_ = s.hold.use(func() {
		l.list, l.cur = s.hold.plan.Candidates(r.id)
		l.byHand = s.hold.plan.ByHand(r.id)
	})
	if len(l.list) == 0 {
		return
	}
	s.match, m.modalScroll = l, 0
	m.seeAlike()
}

// seeAlike finds what would follow from the match in focus.
func (m *Model) seeAlike() {
	s := &m.mux
	if s.hold != nil {
		_ = s.hold.use(func() { s.match.alike = s.hold.plan.Alike(s.match.list[s.match.cur].Match) })
	}
}

func (m *Model) handleMuxMatchKey(key string) {
	s := &m.mux
	l := s.match
	last := len(l.list) - 1
	at := l.cur
	change := func(fn func(p *mux.Plan)) {
		if s.hold == nil {
			return
		}
		_ = s.hold.use(func() {
			fn(s.hold.plan)
			s.review.setRows(s.hold.plan, s.req)
		})
	}
	switch key {
	case "esc", "backspace", "left", "h", "q", "m", "M":
		s.match, m.modalScroll = nil, 0
		return
	case "up", "k":
		l.cur--
	case "down", "j":
		l.cur++
	case "pgup":
		l.cur -= 8
	case "pgdown":
		l.cur += 8
	case "g", "home":
		l.cur = 0
	case "G", "end":
		l.cur = last
	case "enter", " ", "a", "A":
		one := l.list[l.cur].Match
		give := []mux.Match{one}
		if key == "a" || key == "A" {
			give = append(give, l.alike...)
		}
		was := s.review.rows
		change(func(p *mux.Plan) { p.Match(give...) })
		s.cur = nextUnmatched(was, s.cur, s.review.rows, one.Video)
		s.match, m.modalScroll = nil, 0
		return
	case "x", "delete":
		if !l.byHand {
			return
		}
		change(func(p *mux.Plan) { p.Unmatch(l.id) })
		s.cur = max(0, slices.IndexFunc(s.review.rows, func(r muxRow) bool { return r.id == l.id }))
		s.match, m.modalScroll = nil, 0
		return
	}
	if l.cur = min(max(0, l.cur), last); l.cur != at {
		m.seeAlike()
	}
}

// nextUnmatched is the row to go to after a video was matched: that of the next
// one that has no match, when it had none, or else its own.
func nextUnmatched(was []muxRow, at int, rows []muxRow, video string) int {
	index := func(id string) int {
		return slices.IndexFunc(rows, func(r muxRow) bool { return r.id == id })
	}
	if at < len(was) && was[at].job == nil {
		for _, r := range was[at+1:] {
			if i := index(r.id); r.job == nil && r.video && i >= 0 && rows[i].job == nil {
				return i
			}
		}
	}
	return max(0, index(video))
}

// unread is how many of the marked episodes were matched by hand and not checked
// yet.
func (v *muxPlanView) unread() int {
	n := 0
	for i := range v.rows {
		if r := &v.rows[i]; r.unread && !r.off {
			n++
		}
	}
	return n
}

// checkByHand reads what was matched by hand, as checkMux does with the rest.
// Stopping it goes back to the matches.
func (m *Model) checkByHand() tea.Cmd {
	first := ""
	for _, r := range m.mux.review.rows {
		if r.unread && first == "" {
			first = r.id
		}
	}
	return m.checkAgain(i18n.T("Reading the tracks…"), m.mux.req, first, func(ctx context.Context, plan *mux.Plan, tell func(string)) bool {
		if plan.Analyze(ctx) != nil {
			return false
		}
		plan.FindOST(ctx, tell)
		return true
	})
}

// missed is of how many episodes something couldn't be read.
func (v *muxPlanView) missed() int {
	n := 0
	for i := range v.rows {
		if v.rows[i].missed {
			n++
		}
	}
	return n
}

// readMissed reads those once more, and nothing else. Stopping it leaves them as
// they were.
func (m *Model) readMissed() tea.Cmd {
	at := ""
	if s := &m.mux; s.cur < len(s.review.rows) {
		at = s.review.rows[s.cur].id
	}
	return m.checkAgain(i18n.T("Reading again what couldn't be read…"), m.mux.req, at, func(ctx context.Context, plan *mux.Plan, _ func(string)) bool {
		return plan.ReadAgain(ctx) == nil
	})
}

// checkAgain reads more of the checked plan, if there is what to read, and looks at
// what sending it as req asks does. The marks of the rows stay, and the one called
// at is in focus then. Stopped, all is as it was.
func (m *Model) checkAgain(doing string, req muxRequest, at string, read func(ctx context.Context, plan *mux.Plan, tell func(string)) bool) tea.Cmd {
	s := &m.mux
	hold, was, before := s.hold, s.req, s.review
	s.seq++
	seq := s.seq
	ctx, cancel := context.WithCancel(hold.ctx)
	status := new(atomic.Pointer[string])
	tell := func(t string) { status.Store(&t) }
	tell(doing)
	s.status, s.cancel, s.hold = status, cancel, nil
	s.phase, s.again = muxChecking, true
	m.modalScroll = 0
	return func() tea.Msg {
		defer cancel()
		msg := msgMuxChecked{seq: seq, req: req, hold: hold, at: at}
		err := hold.use(func() {
			hold.plan.SetStatus(tell)
			done := read == nil || read(ctx, hold.plan, tell)
			if done {
				msg.view = newMuxPlanView(ctx, hold.plan, req, before.rows...)
			}
			if !done || ctx.Err() != nil {
				msg.view, msg.req, msg.stopped = before, was, true
				msg.view.setRows(hold.plan, was)
			}
		})
		if err != nil {
			hold.cancel()
			return msgMuxChecked{seq: seq, err: err}
		}
		return msg
	}
}

// viewMuxMatch lists what the row in focus can be matched with, folder by folder.
func (m *Model) viewMuxMatch(w, h, boxW, innerW int) string {
	l := m.mux.match
	ask := i18n.T("Which file goes with this episode?")
	if !l.video {
		ask = i18n.T("Which episode is this file of?")
	}
	var lines []string
	for _, line := range capLines(wrapName(l.name, innerW), 4, innerW) {
		lines = append(lines, styleCyan.Render(line))
	}
	lines = append(lines, wrapped(styleDim, ask, innerW, 0)...)
	apart := slices.ContainsFunc(l.list, func(c mux.Candidate) bool { return c.Kinds != l.list[0].Kinds })
	kinds := func(c mux.Candidate) string {
		switch {
		case !apart:
			return ""
		case c.Kinds[0] && c.Kinds[1]:
			return i18n.T("Audio and subtitles")
		case c.Kinds[transfer.MuxSubtitle]:
			return i18n.T("Subtitles")
		}
		return i18n.T("Audio")
	}
	keep := inView{first: -1, top: l.cur == 0}
	for i, c := range l.list {
		if kind := kinds(c); i == 0 || l.list[i-1].Folder != c.Folder || kinds(l.list[i-1]) != kind {
			lines = append(lines, rowsEnd)
			if kind != "" && (i == 0 || kinds(l.list[i-1]) != kind) {
				lines = append(lines, styleCyan.Render(kind))
			}
			if c.Folder != "" { // the release, often
				lines = append(lines, wrapped(styleMuted, c.Folder, innerW, 0)...)
			}
		}
		mark, st := "○", styleRowNormal
		switch {
		case c.On:
			mark = "●"
		case c.With != "":
			st = styleDim
		}
		name := withEpisode(c.Episode, path.Base(c.Name))
		if i != l.cur {
			lines = append(lines, tapRow(i, "enter")+"  "+st.Render(mark+" "+truncW(name, max(8, innerW-4))))
			continue
		}
		keep.first = len(lines)
		rowW := max(10, innerW-2)
		block := func(st lipgloss.Style, text string) {
			for _, line := range wrapName(text, rowW) {
				lines = append(lines, tapRow(i, "enter")+styleAccent.Render("┃ ")+st.Background(colorHighlight).Width(rowW).Render(line))
			}
		}
		block(styleRowFocused, mark+" "+name)
		switch {
		case c.On:
			block(styleRowFocusedMuted, i18n.T("they go together now"))
		case c.With != "":
			block(styleRowFocusedMuted, i18n.F("goes with %s now", c.With))
		}
		if n := len(l.alike); n > 0 {
			block(styleRowFocusedMuted, i18n.F("a: this one and %d more like it", n))
		}
		keep.last = len(lines) - 1
	}
	hint := i18n.T("↵ Match · Esc Back")
	if n := len(l.alike); n > 0 {
		hint = i18n.F("↵ Match · a And %d more · Esc", n)
	}
	title := i18n.T("Match by hand")
	if l.ep != "" { // small screens scroll the name away
		title = i18n.F("Match %s by hand", l.ep)
	}
	return m.renderListModal(w, h, boxW, title, lines, hint, keep)
}

// keys says what can be done in the list.
func (l *muxMatch) keys() [][2]string {
	out := [][2]string{{"Enter", i18n.T("matches with this one")}}
	if len(l.alike) > 0 {
		out = append(out, [2]string{"a", i18n.T("matches this one and those like it")})
	}
	if l.byHand {
		out = append(out, [2]string{"x", i18n.T("takes back what was matched by hand")})
	}
	return out
}
