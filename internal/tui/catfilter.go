package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
)

// catPick is the window that picks anime of the catalog by genre, studio,
// type, year and score, and sorts them.
type catPick struct {
	cur     int // a catalog.Kind, or after them the end of the window
	listing bool
	in      textinput.Model // looks for something in the list
	all     []catalog.Choice
	at      int // in shown
}

const catKinds = int(catalog.Sorting) + 1

type msgSynopses struct{ byID map[int64]string }

func cmdLoadSynopses() tea.Msg { return msgSynopses{catalog.Synopses()} }

func (m *Model) openCatFilter() {
	p := &m.catPick
	if p.in.Placeholder == "" {
		p.in = textinput.New()
		p.in.Prompt = ""
		p.in.CharLimit = 40
	}
	p.in.Placeholder = i18n.T("Type to search")
	p.listing, p.cur = false, 0
	m.modalScroll = 0
	m.modal = ModalCatFilter
}

// openCatChoices lists what may be asked for of the kind in focus.
func (m *Model) openCatChoices() {
	p := &m.catPick
	k := catalog.Kind(p.cur)
	p.all = m.catPicked.Choices(m.catBase(), k)
	p.listing = true
	p.in.SetValue("")
	p.in.Focus()
	p.at = max(0, slices.IndexFunc(p.all, func(c catalog.Choice) bool { return c.On }))
	m.modalScroll = 0
}

// shown are the choices that match what was typed.
func (p *catPick) shown() []catalog.Choice {
	q := catalog.Normalize(p.in.Value())
	if q == "" {
		return p.all
	}
	var out []catalog.Choice
	for _, c := range p.all {
		if strings.Contains(catalog.Normalize(c.Label), q) || strings.Contains(catalog.Normalize(c.Value), q) {
			out = append(out, c)
		}
	}
	return out
}

func (p *catPick) move(by int) {
	if p.listing {
		p.at = max(0, min(p.at+by, len(p.shown())-1))
	} else {
		p.cur = max(0, min(p.cur+by, catKinds))
	}
}

func (m *Model) toggleCatChoice() {
	p := &m.catPick
	list := p.shown()
	if p.at >= len(list) {
		return
	}
	k, c := catalog.Kind(p.cur), list[p.at]
	m.catPicked.Toggle(k, c.Value)
	m.catCur, m.catOff = 0, 0
	m.filterCatalog()
	if k == catalog.Score || k == catalog.Sorting { // there is only one
		m.closeCatChoices()
		return
	}
	// The list stays in place, with what is left of each.
	now := make(map[string]catalog.Choice)
	for _, c := range m.catPicked.Choices(m.catBase(), k) {
		now[c.Value] = c
	}
	for i := range p.all {
		n := now[p.all[i].Value]
		p.all[i].Count, p.all[i].On = n.Count, n.On
	}
	p.in.SetValue("")
	p.at = max(0, slices.IndexFunc(p.all, func(o catalog.Choice) bool { return o.Value == c.Value }))
}

func (m *Model) closeCatChoices() {
	m.catPick.listing = false
	m.catPick.in.Blur()
	m.modalScroll = 0
}

func (m *Model) clearCatPicked() {
	m.catPicked = catalog.Filter{}
	m.catCur, m.catOff = 0, 0
	m.filterCatalog()
}

func (m *Model) handleCatFilterKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	p, key := &m.catPick, msg.String()
	switch key {
	case "up", "ctrl+k", "shift+tab":
		p.move(-1)
		return m, nil
	case "down", "ctrl+j", "tab":
		p.move(1)
		return m, nil
	case "pgup":
		p.move(-8)
		return m, nil
	case "pgdown":
		p.move(8)
		return m, nil
	}
	if p.listing {
		switch {
		case key == "esc":
			m.closeCatChoices()
			return m, nil
		case key == "enter", key == " " && p.in.Value() == "":
			m.toggleCatChoice()
			return m, nil
		}
		var cmd tea.Cmd
		was := p.in.Value()
		if p.in, cmd = p.in.Update(msg); p.in.Value() != was {
			p.at, m.modalScroll = 0, 0
		}
		return m, cmd
	}
	switch key {
	case "k":
		p.move(-1)
	case "j":
		p.move(1)
	case "enter", " ", "right", "l":
		if p.cur < catKinds {
			m.openCatChoices()
		} else {
			m.modal = ModalNone
		}
	case "c":
		m.clearCatPicked()
		m.setToast(i18n.T("Filter cleared"), false)
	case "esc", "q", "f":
		m.modal = ModalNone
	}
	return m, nil
}

func nAnimes(n int) string {
	switch n {
	case 0:
		return i18n.T("no anime")
	case 1:
		return i18n.T("1 anime")
	}
	return i18n.F("%d anime", n)
}

func (m *Model) viewCatFilterModal(w, h, boxW, innerW int) string {
	p := &m.catPick
	focus := func(i int, text string) string {
		if i == p.cur {
			return tapRow(i, "enter") + styleAccent.Render("› "+text)
		}
		return tapRow(i, "enter") + styleRowNormal.Render("  "+text)
	}
	if !p.listing {
		var lines []string
		for i := range catKinds {
			k := catalog.Kind(i)
			asked := m.catPicked.Asked(k)
			value := styleDim.Render(nonEmptyStr(asked, i18n.T("any##filter")))
			if asked != "" {
				value = styleGreen.Render(asked)
			}
			lines = append(lines, focus(i, padRightW(k.String(), 8))+value)
		}
		end := i18n.F("See %s", nAnimes(len(m.catVis)))
		if len(m.catVis) == 0 {
			end = i18n.T("No anime is like that")
		}
		lines = append(lines, "", focus(catKinds, end))
		at := p.cur
		if at == catKinds {
			at++
		}
		return m.renderListModal(w, h, boxW, i18n.T("Filter the catalog"), lines, i18n.T("↵ Choose · c Clear · Esc"), inView{first: at, last: at, top: p.cur == 0})
	}

	p.in.Width = max(8, innerW-3)
	keep := inView{first: -1, head: []string{inputView(p.in), dividerLine(innerW)}, top: p.at == 0, fill: true}
	var lines []string
	for i, c := range p.shown() {
		box := "[ ] "
		if c.On {
			box = "[✓] "
		}
		count := ""
		if catalog.Kind(p.cur) != catalog.Sorting {
			count = fmt.Sprint(c.Count)
		}
		text := box + c.Label
		text += strings.Repeat(" ", max(1, innerW-2-ansi.StringWidth(text)-ansi.StringWidth(count))) + count
		if i == p.at {
			keep.first, keep.last = len(lines), len(lines)
		}
		row := tapRow(i, "enter")
		switch {
		case i == p.at:
			lines = append(lines, row+styleAccent.Render("› "+text))
		case c.Count == 0 && count != "" && !c.On:
			lines = append(lines, row+styleDim.Render("  "+text))
		default:
			lines = append(lines, row+styleRowNormal.Render("  "+text))
		}
	}
	if len(lines) == 0 {
		text := i18n.T("Nothing has that name.")
		if len(p.all) == 0 {
			text = i18n.T("The anime of this list came without that.")
		}
		lines = append(lines, styleMuted.Render(text))
	}
	hint := i18n.T("↵ Mark · Esc Back")
	if k := catalog.Kind(p.cur); k == catalog.Score || k == catalog.Sorting {
		hint = i18n.T("↵ Choose · Esc Back")
	}
	return m.renderListModal(w, h, boxW, catalog.Kind(p.cur).String()+" · "+nAnimes(len(m.catVis)), lines, hint, keep)
}

// catPickedLine says above the list what it was filtered by.
func (m *Model) catPickedLine(w int) []string {
	what := m.catPicked.String()
	if what == "" {
		return nil
	}
	var out []string
	for _, l := range capLines(strings.Split(wrapWords(i18n.F("%s  (f changes, Esc clears)", what), max(10, w-2)), "\n"), 3, w-2) {
		out = append(out, " "+styleAmber.Render(l))
	}
	return out
}

// focusedEntry is the anime of the catalog in focus, or whose folder is.
func (m *Model) focusedEntry() (catalog.Entry, bool) {
	var folder string
	var id int64
	switch m.tab {
	case TabCatalog:
		if m.catCur < len(m.catVis) {
			return m.catVis[m.catCur], true
		}
	case TabBrowser:
		if m.browserCur < len(m.visFiles) {
			folder = paths.JoinRemote(m.curPath, m.visFiles[m.browserCur].Name)
		}
	case TabSearch:
		if m.searchSource != searchTosho && m.searchSource != searchNyaa && m.gSearchCur < len(m.gSearchHits) {
			folder, id = m.gSearchHits[m.gSearchCur].Path, m.gSearchHits[m.gSearchCur].MALID
		}
	case TabMAL:
		if m.malConnected && m.malCur < len(m.malVis) {
			it := m.malVis[m.malCur]
			if it.AnitsuEntry != nil {
				return *it.AnitsuEntry, true
			}
			id = it.Item.Node.ID
		}
	}
	m.coverIndex()
	if e, ok := m.cover.byFolder[strings.ToLower(strings.Trim(folder, "/"))]; ok && folder != "" {
		return e, true
	}
	e, ok := m.cover.byMAL[id]
	return e, ok
}

// focusedAnime finds the anime of the catalog that the item in focus is of:
// also that of an episode, a container or a torrent.
func (m *Model) focusedAnime() (catalog.Entry, bool) {
	if e, ok := m.focusedEntry(); ok {
		return e, true
	}
	ref := m.focusedCoverRef()
	if ref.album != nil {
		ref = *ref.up
	}
	if ref.entry.ID != 0 {
		return ref.entry, true
	}
	for _, hint := range ref.hints {
		for _, entries := range [][]catalog.Entry{m.catAll, m.wsAll} {
			if e, ok := catalog.MatchByHints([]string{hint}, entries); ok {
				return e, true
			}
		}
	}
	return catalog.Entry{}, false
}

func (m *Model) synopsis(e catalog.Entry) string {
	if s := m.synopses[e.About]; e.About != 0 && s != "" {
		return s
	}
	return m.synopses[e.ID]
}

// animeLines tells of the anime that an item called title is of, for the
// window with all of the item.
func (m *Model) animeLines(e catalog.Entry, title string) []string {
	var out []string
	add := func(title, text string) {
		if text != "" {
			out = append(out, "", title+":", text)
		}
	}
	if m.tab != TabCatalog {
		add("Anime", e.Title)
		if meta := joinDots(catalog.TypeLabel(e.Type), formatCatalogEntryMeta(e)); meta != "" {
			out = append(out, meta)
		}
	}
	add(i18n.T("Genres"), strings.Join(e.GenreLabels(), ", "))
	about, more, _ := strings.Cut(m.synopsis(e), "\n")
	add(i18n.T("Synopsis"), about)
	for p := range strings.SplitSeq(more, "\n") {
		if p != "" {
			out = append(out, "", p)
		}
	}
	add(i18n.T("Studio"), strings.Join(e.Studios, ", "))
	var names []string
	for _, n := range e.AllTitles() {
		if len(names) < 4 && !strings.EqualFold(n, e.Title) && !strings.EqualFold(n, title) {
			names = append(names, n)
		}
	}
	add(i18n.T("Other names"), strings.Join(names, " · "))
	return out
}

// joinDots joins what isn't empty.
func joinDots(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), " · ")
}
