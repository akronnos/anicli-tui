package tui

import (
	"context"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/watch"
)

// watchState is the window "Continue watching": the anime being watched,
// here and on the phone, with what MAL could be told of them.
type watchState struct {
	cur     int
	rows    []watchRow
	busy    bool   // MAL is being updated
	looking string // the anime whose next episode is being looked up
}

type watchRow struct {
	c       watch.Continue
	props   []watch.Proposal
	pending int // episodes watched that MAL wasn't told of
}

type msgWatchEvent struct{ ev watch.Event }

type msgWatchMAL struct {
	anime    string
	props    []watch.Proposal
	statuses []mal.ListStatus // one for each proposal MAL took
	err      error
}

// waitWatch hears the next episode that begins or ends.
func (m *Model) waitWatch() tea.Cmd {
	if m.watch == nil {
		return nil
	}
	ch, ctx := m.watch.Changes(), m.ctx
	return func() tea.Msg {
		select {
		case ev := <-ch:
			return msgWatchEvent{ev}
		case <-ctx.Done():
			return nil
		}
	}
}

func (m *Model) handleWatchEvent(ev watch.Event) tea.Cmd {
	if m.modal == ModalWatch {
		m.refreshWatch()
	}
	if ev.Finished {
		msg := i18n.F("Watched: %s %s", ev.Episode.Anime, ev.Episode.Label())
		if props := m.proposalsFor(ev.Episode.Anime); len(props) > 0 {
			msg += i18n.T(" · W updates MAL")
		}
		m.setToast(msg, false)
	}
	return m.waitWatch()
}

// proposalsFor works out what MAL could be told of anime's watched episodes.
// Episodes MAL already counts are marked as told.
func (m *Model) proposalsFor(anime string) []watch.Proposal {
	if !m.malConnected || m.watch == nil {
		return nil
	}
	var eps []watch.Episode
	for _, e := range m.watch.Pending() {
		if strings.EqualFold(e.Anime, anime) {
			eps = append(eps, e)
		}
	}
	if len(eps) == 0 {
		return nil
	}
	cands := watch.Candidates(anime, m.malMatched, m.allCatalogEntries(), m.malRelations)
	if len(m.malRaw) > 0 { // the list is known: what it counts needs no asking
		m.watch.SetMAL(anime, watch.Accounted(eps, cands), watch.MALDone)
	}
	return watch.Propose(eps, cands)
}

// refreshWatch reads again what is being watched. The rows that were there
// keep their order, so that none moves away from under the cursor.
func (m *Model) refreshWatch() {
	w := &m.watchUI
	was := make(map[string]int, len(w.rows))
	for i, r := range w.rows {
		was[strings.ToLower(r.c.Anime)] = i + 1
	}
	on := ""
	if w.cur < len(w.rows) {
		on = w.rows[w.cur].c.Anime
	}
	w.rows = nil
	if m.watch == nil {
		return
	}
	toTell := func() map[string]int {
		n := make(map[string]int)
		for _, e := range m.watch.Pending() {
			n[strings.ToLower(e.Anime)]++
		}
		return n
	}
	pending := toTell()
	for _, c := range m.watch.Continuing() {
		row := watchRow{c: c}
		if pending[strings.ToLower(c.Anime)] > 0 {
			row.props = m.proposalsFor(c.Anime)
		}
		w.rows = append(w.rows, row)
	}
	pending = toTell() // without what MAL already counts, now that it was compared
	for i := range w.rows {
		w.rows[i].pending = pending[strings.ToLower(w.rows[i].c.Anime)]
	}
	slices.SortStableFunc(w.rows, func(a, b watchRow) int { // new ones first
		return was[strings.ToLower(a.c.Anime)] - was[strings.ToLower(b.c.Anime)]
	})
	if i := slices.IndexFunc(w.rows, func(r watchRow) bool { return r.c.Anime == on }); i >= 0 {
		w.cur = i
	}
	w.cur = min(w.cur, max(0, len(w.rows)-1))
}

func (m *Model) openWatch() {
	m.modal = ModalWatch
	m.modalScroll = 0
	m.watchUI.cur, m.watchUI.rows = 0, nil
	m.refreshWatch()
}

func (m *Model) handleWatchKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	w := &m.watchUI
	var row *watchRow
	if w.cur < len(w.rows) {
		row = &w.rows[w.cur]
	}
	switch msg.String() {
	case "esc", "q", "W":
		m.modal = ModalNone
	case "up", "k":
		w.cur = max(0, w.cur-1)
	case "down", "j":
		w.cur = min(max(0, len(w.rows)-1), w.cur+1)
	case "enter", "P", "l", "right":
		if row != nil {
			return m, m.continueWatching(row.c)
		}
	case "b":
		if row != nil {
			return m, m.watchedNext(row.c)
		}
	case "u":
		if row != nil {
			m.unwatchLast(row.c)
		}
	case "m":
		switch {
		case row == nil:
		case w.busy:
			m.setToast(i18n.T("MAL is still being updated"), false)
		case !m.malConnected:
			m.setToast(i18n.T("Connect MyAnimeList in tab 4 MAL"), true)
		case len(row.props) == 0:
			m.setToast(i18n.F("Nothing to update on MAL for %s", row.c.Anime), false)
		default:
			w.busy = true
			m.setToast(i18n.T("Updating MyAnimeList…"), false)
			return m, m.cmdWatchMAL(row.c.Anime, row.props)
		}
	case "n":
		if row != nil && row.pending > 0 {
			m.watch.SetMAL(row.c.Anime, func(watch.Episode) bool { return true }, watch.MALSkipped)
			m.setToast(i18n.F("MAL stays as it is for %s", row.c.Anime), false)
			m.refreshWatch()
		}
	case "x", "delete":
		if row != nil {
			m.watch.Hide(row.c.Anime)
			if w.looking == row.c.Anime {
				w.looking = ""
			}
			m.setToast(i18n.F("%s is off the list; it is back if you watch it again", row.c.Anime), false)
			m.refreshWatch()
		}
	}
	return m, nil
}

// watchKeys says what can be done with the anime in focus.
func (m *Model) watchKeys() [][2]string {
	w := &m.watchUI
	if w.cur >= len(w.rows) {
		return nil
	}
	out := [][2]string{{"Enter", i18n.T("watches the next one")}, {"b", i18n.T("marks the next one as watched")}, {"u", i18n.T("goes back one episode")}}
	row := w.rows[w.cur]
	if len(row.props) > 0 {
		out = append(out, [2]string{"m", i18n.T("updates MAL")})
	}
	if row.pending > 0 {
		out = append(out, [2]string{"n", i18n.T("leaves MAL as it is")})
	}
	return append(out, [2]string{"x", i18n.T("takes off the list")})
}

// continueWatching plays on: the episode after the last one, or the last one
// again.
func (m *Model) continueWatching(c watch.Continue) tea.Cmd {
	if c.Away {
		m.sayAway()
		return nil
	}
	targets := []string{c.Last.Dir}
	if c.Last.Dir == "" {
		targets = []string{c.Last.Target}
	}
	return m.startPlay(playRequest{targets: targets, focus: c.Last.Target, after: c.Next(), label: c.Anime, ret: ModalWatch})
}

func (m *Model) sayAway() {
	m.setToast(i18n.T("It is neither on this device nor on Anitsu. Open it from where it is (Remote, Search) and use P"), true)
}

func (m *Model) cmdWatchMAL(anime string, props []watch.Proposal) tea.Cmd {
	client, ctx := m.malClient, m.ctx
	return func() tea.Msg {
		out := msgWatchMAL{anime: anime, props: props}
		if client == nil {
			out.err = mal.ErrNoSession
			return out
		}
		for _, p := range props {
			to := p.To
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			st, err := client.UpdateAnimeStatus(ctx, p.Node.ID, mal.UpdateInput{Status: p.Status, EpisodesWatched: &to})
			cancel()
			if err != nil {
				out.err = err
				break
			}
			out.statuses = append(out.statuses, st)
		}
		return out
	}
}

func (m *Model) handleWatchMAL(msg msgWatchMAL) {
	m.watchUI.busy = false
	var done []string
	for i, st := range msg.statuses {
		p := msg.props[i]
		found := false
		for j := range m.malRaw {
			if m.malRaw[j].Node.ID == p.Node.ID {
				m.malRaw[j].ListStatus, found = st, true
				break
			}
		}
		if !found {
			m.malRaw = append([]mal.UserAnimeItem{{Node: p.Node, ListStatus: st}}, m.malRaw...)
		}
		m.watch.SetMAL(msg.anime, p.Covers, watch.MALDone)
		done = append(done, p.Describe())
	}
	if len(msg.statuses) > 0 {
		m.rematchMAL()
	}
	if msg.err != nil {
		m.setToast("MAL: "+msg.err.Error(), true)
	} else {
		m.setToast(i18n.F("MAL updated: %s", strings.Join(done, "; ")), false)
	}
	m.refreshWatch()
}

func (m *Model) viewWatchModal(w, h, boxW, _ int) string {
	ws := &m.watchUI
	now := time.Now()
	lines := []string{
		styleMuted.Render(i18n.T("What you are watching, with P here or through the library (B).")),
		styleMuted.Render(i18n.T("Watched somewhere else? b marks the next as watched, u goes back one.")),
		"",
	}
	pendingAny := false
	keep := inView{first: -1, top: ws.cur == 0}
	for i, row := range ws.rows {
		pendingAny = pendingAny || row.pending > 0
		if i == ws.cur { // whole: nothing else shows the name
			keep.first = len(lines)
			lines = append(lines, tapRow(i, "enter")+styleAccent.Render("› "+row.c.Anime))
		} else {
			lines = append(lines, tapRow(i, "enter")+styleRowNormal.Render("  "+row.c.Anime))
		}
		status := row.c.Status()
		if row.c.Anime == ws.looking {
			status = i18n.T("Looking for the next…")
		}
		status += " · " + watch.Ago(row.c.Last.At, now)
		if row.c.Away {
			status += i18n.T(" · not here")
		}
		lines = append(lines, styleDim.Render("  "+status))
		for _, p := range row.props {
			lines = append(lines, styleAmber.Render(i18n.F("  MAL: %s", p.Describe())))
		}
		if len(row.props) > 0 && i == ws.cur {
			lines = append(lines, styleDim.Render(tapHint(i18n.T("  m updates MAL · n leaves it as it is"))))
		}
		if row.pending > 0 && len(row.props) == 0 && m.malConnected {
			lines = append(lines, styleDim.Render(i18n.T("  MAL: I can't tell which entry these episodes are of (n leaves it as it is)")))
		}
		if i == ws.cur {
			keep.last = len(lines) - 1
		}
	}
	if len(ws.rows) == 0 {
		lines = append(lines, styleMuted.Render(i18n.T("Nothing yet. What you watch with P, or through the library (B) on the phone or the TV, shows here.")))
	}
	if pendingAny && !m.malConnected {
		lines = append(lines, rowsEnd, styleMuted.Render(i18n.T("Connect MyAnimeList in tab 4 to update what you watched.")))
	}
	hint := i18n.T("↵ Watch · b Seen · x Remove · u Back one · Esc")
	if len(ws.rows) == 0 {
		hint = "Esc"
	}
	return m.renderListModal(w, h, boxW, i18n.T("Continue watching"), lines, hint, keep)
}
