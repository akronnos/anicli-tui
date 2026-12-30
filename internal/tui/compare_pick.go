package tui

import (
	"fmt"
	"slices"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/compare"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// releasePick is the list where the releases of a source are chosen, over the
// comparison: a folder may have several seasons, and each of them more than one.
type releasePick struct {
	target string
	label  string
	rels   []compare.Release
	marked []bool
	rows   []pickRow
	cur    int
}

// pickRow is a release, or the season of those that follow.
type pickRow struct{ season, rel int } // rel is negative for a season

// splitAlone is how many releases of a single season are compared without
// asking which.
const splitAlone = 6

func newReleasePick(target, label string, rels []compare.Release) *releasePick {
	p := &releasePick{target: target, label: label, rels: rels, marked: make([]bool, len(rels))}
	for i, r := range rels {
		if p.seasons() > 1 && (i == 0 || rels[i-1].SeasonNo != r.SeasonNo) {
			p.rows = append(p.rows, pickRow{r.SeasonNo, -1})
		}
		p.rows = append(p.rows, pickRow{r.SeasonNo, i})
	}
	return p
}

// seasons is how many there are.
func (p *releasePick) seasons() int { return p.rels[len(p.rels)-1].SeasonNo + 1 }

// of are the releases that a row stands for.
func (p *releasePick) of(row pickRow) []int {
	if row.rel >= 0 {
		return []int{row.rel}
	}
	var out []int
	for i, r := range p.rels {
		if r.SeasonNo == row.season {
			out = append(out, i)
		}
	}
	return out
}

// begin goes to the first season that has several releases, leaving out what is
// short next to the others: a prologue, an OVA. What to compare is for the user
// to mark; Enter on the season is all of its releases.
func (p *releasePick) begin() {
	most := 0
	for _, r := range p.rels {
		most = max(most, r.Episodes)
	}
	best := -1
	for s := range p.seasons() {
		in := p.of(pickRow{s, -1})
		long := slices.ContainsFunc(in, func(i int) bool { return p.rels[i].Episodes*2 >= most })
		if long && (best < 0 || len(p.of(pickRow{best, -1})) < 2 && len(in) > 1) {
			best = s
		}
	}
	p.cur = slices.IndexFunc(p.rows, func(r pickRow) bool { return r.season == best })
}

// toggle marks what the rows stand for, or takes the marks off when all have one.
func (p *releasePick) toggle(rows ...pickRow) {
	var on []int
	for _, r := range rows {
		on = append(on, p.of(r)...)
	}
	mark := slices.ContainsFunc(on, func(i int) bool { return !p.marked[i] })
	for _, i := range on {
		p.marked[i] = mark
	}
}

// chosen are the marked releases, or those in focus when none is.
func (p *releasePick) chosen() []compare.Release {
	var out []compare.Release
	for i, r := range p.rels {
		if p.marked[i] {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		for _, i := range p.of(p.rows[p.cur]) {
			out = append(out, p.rels[i])
		}
	}
	return out
}

// name is what the row in focus is called.
func (p *releasePick) name() string {
	r := p.rels[p.of(p.rows[p.cur])[0]]
	if p.rows[p.cur].rel < 0 {
		return r.Season
	}
	return r.Name
}

// targets are those of the row in focus.
func (p *releasePick) targets() (out []string) {
	for _, i := range p.of(p.rows[p.cur]) {
		out = append(out, p.rels[i].Targets...)
	}
	return out
}

// keys says what can be done with the row in focus.
func (p *releasePick) keys() [][2]string {
	out := [][2]string{{"Enter", i18n.T("compares what is marked, or in focus")}, {i18n.T("Space"), i18n.T("marks")}, {"o", i18n.T("lists its files")}}
	if p.rows[p.cur].rel >= 0 {
		out = append(out, [2]string{"i", i18n.T("inspects the video")})
	}
	return append(out, [][2]string{{"A", i18n.T("marks all, or none")}, {"F", i18n.T("closes the comparison")}}...)
}

func (p *releasePick) move(delta int) { p.cur = min(max(0, p.cur+delta), len(p.rows)-1) }

// compareAll reports whether the releases are of a single season, and few: they
// are what one wants to compare.
func compareAll(rels []compare.Release) bool {
	return rels[len(rels)-1].SeasonNo == 0 && len(rels) <= splitAlone
}

// pickReleases opens the list for the source of a row, with what is compared of
// it already marked.
func (m *Model) pickReleases(row compareRow) {
	c := &m.compare
	rels := c.rels[row.target]
	if len(rels) < 2 {
		return
	}
	p := newReleasePick(row.target, m.compareLabel(row, true), rels)
	for _, r := range c.rows {
		if r.target != row.target || r.asks {
			continue
		}
		for i, rel := range rels {
			p.marked[i] = p.marked[i] || r.choice == nil || slices.Contains(r.choice.Targets, rel.Targets[0])
		}
	}
	if !slices.Contains(p.marked, true) {
		p.begin()
	} else {
		at := slices.Index(p.marked, true)
		p.cur = slices.IndexFunc(p.rows, func(r pickRow) bool { return r.rel == at })
	}
	c.pick, m.modalScroll = p, 0
}

// compareOnly puts only these releases of target in the comparison, in the
// place of what it had there.
func (m *Model) compareOnly(target string, rels []compare.Release) tea.Cmd {
	c := &m.compare
	all := c.rels[target]
	choices := compare.Join(rels)
	var rows []compareRow
	for _, ch := range choices {
		row := compareRow{target: target, choice: &ch}
		if len(choices) == 1 && len(rels) == len(all) {
			row.choice = nil // all that it has
		}
		row.src, row.reading = c.cache[row.id()], false
		if !row.src.OK() {
			row.src, row.reading = compare.Source{}, true
		}
		c.seaDex.Mark(&row.src)
		rows = append(rows, row)
	}
	of := func(r compareRow) bool { return r.target == target }
	at, before := max(0, slices.IndexFunc(c.rows, of)), len(c.rows)
	mine := c.cur < before && of(c.rows[c.cur])
	c.rows = slices.DeleteFunc(c.rows, of)
	c.rows = slices.Insert(c.rows, min(at, len(c.rows)), rows...)
	switch {
	case mine:
		c.cur, m.modalScroll = at, 0
	case c.cur > at: // stays on what it was on
		c.cur += len(c.rows) - before
	}
	c.forget()
	c.picked = c.picked && c.marked()
	c.suggest()

	var cmds []tea.Cmd
	for _, r := range rows {
		if r.reading {
			cmds = append(cmds, m.cmdCompareRead(r))
		}
	}
	if all[len(all)-1].SeasonNo > 0 { // how many episodes there should be is of one season
		c.want = 0
		c.wantSeq++
		if !slices.ContainsFunc(rels, func(r compare.Release) bool { return r.SeasonNo != rels[0].SeasonNo }) {
			cmds = append(cmds, m.cmdEpisodesOf(rels[0].Targets[:1]))
		}
	}
	return tea.Batch(append(cmds, m.cmdAskSeaDex())...)
}

func (m *Model) handleReleasePickKey(key string) (tea.Model, tea.Cmd) {
	c := &m.compare
	p := c.pick
	switch key {
	case "esc", "q", "e":
		c.pick, m.modalScroll = nil, 0
	case "F":
		c.pick = nil
		m.closeCompare()
	case "up", "k":
		p.move(-1)
	case "down", "j":
		p.move(1)
	case "pgup":
		p.move(-5)
	case "pgdown":
		p.move(5)
	case "g", "home":
		p.cur = 0
	case "G", "end":
		p.cur = len(p.rows) - 1
	case " ":
		p.toggle(p.rows[p.cur])
	case "a", "A":
		p.toggle(p.rows...)
	case "o", "right":
		return m, m.openRelease(p.name(), p.targets())
	case "i":
		if at := p.rows[p.cur].rel; at >= 0 {
			return m, m.inspectRelease(p.target, p.rels[at])
		}
		m.setToast(i18n.T("Choose one of the releases"), true)
	case "enter":
		c.pick = nil
		return m, m.compareOnly(p.target, p.chosen())
	}
	return m, nil
}

func (m *Model) viewReleasePick(w, h, boxW, innerW int) string {
	p := m.compare.pick
	lines := []string{styleMuted.Render(p.label), styleDim.Render(i18n.T("Mark the releases to compare. The same one in more than one season counts as one.")), ""}
	if p.seasons() == 1 {
		lines[1] = styleDim.Render(i18n.T("Mark the releases to compare."))
	}
	keep := inView{first: -1, top: p.cur == 0}
	for i, row := range p.rows {
		st, mark := styleRowNormal, "  "
		if i == p.cur {
			st, mark = styleAccent, "› "
			keep.first, keep.last = len(lines), len(lines)
		}
		if row.rel < 0 {
			if i > 0 {
				lines = append(lines, "")
				if i == p.cur {
					keep.first, keep.last = len(lines), len(lines)
				}
			}
			if i != p.cur {
				st = styleCyan
			}
			lines = append(lines, tapRow(i, " ")+st.Render(mark+p.rels[p.of(row)[0]].Season))
			continue
		}
		r, box := p.rels[row.rel], "○ "
		if p.marked[row.rel] {
			box = "● "
		}
		has := fmt.Sprintf("%d ep", r.Episodes)
		if r.Episodes == 0 { // films
			has = i18n.N(r.Videos, "video", "videos")
		}
		name := r.Name
		if short := truncW(name, innerW-4); i != p.cur && !slices.ContainsFunc(p.of(pickRow{row.season, -1}), func(o int) bool {
			return o != row.rel && truncW(p.rels[o].Name, innerW-4) == short
		}) {
			name = short // where it still can be told from the others
		}
		lines = append(lines, tapRow(i, " ")+st.Render(mark+box+name),
			styleDim.Render("    "+has+" · "+transfer.FormatBytes(r.Size)))
		if i == p.cur {
			keep.last = len(lines) - 1
		}
	}
	return m.renderListModal(w, h, boxW, i18n.T("Choose releases"), lines, i18n.T("↵ Compare · o Open · i Look · ␣ Mark · A All · Esc Back"), keep)
}

// severalLine says what a source has, when one of its releases has to be chosen.
func severalLine(rels []compare.Release) string {
	n := rels[len(rels)-1].SeasonNo + 1
	if n == 1 {
		return i18n.F("%d releases", len(rels))
	}
	return i18n.F("%d releases in %d seasons", len(rels), n)
}

// compareLabel is what a row is called. whole is that of all that its target has.
func (m *Model) compareLabel(r compareRow, whole bool) string {
	if s := m.compare.names[r.target]; whole && s != "" {
		return s
	}
	switch {
	case r.src.Label != "":
		return r.src.Badge + " " + r.src.Label
	case r.choice != nil && !whole:
		badge, _, _ := paths.FormatTargetDisplay(r.target)
		return badge + " " + r.choice.Name
	}
	return m.muxLabel(r.target)
}
