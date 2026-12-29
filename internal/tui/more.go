package tui

import (
	"cmp"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/i18n"
)

// The edge of a window has no room on a phone for all the keys that there are, and
// a finger only reaches what is on the screen. Where something is left out, the edge
// says "? More", which lists every key of the window, to be read or tapped.

type moreKeys struct {
	open    bool
	drawing bool // the list, which needs none of this at its own edge
	scroll  int
	in      tapPlace // the window that they are of: another one has others
}

// windowKeys says what can be done in the open window as it is now, but for moving
// about. It is nil where the hint at the edge names every key, or where what is
// typed goes into a field.
func (m *Model) windowKeys() [][2]string {
	switch m.modal {
	case ModalSelection:
		switch {
		case m.selDestMode, m.selAddMode, m.selLayoutOp != "":
			return nil
		case m.selLayoutMode:
			return m.layoutKeys()
		}
		return m.selectionKeys()
	case ModalRemotePeek:
		if m.edit.typing {
			return nil
		}
		return m.peekKeys()
	case ModalPlay:
		return m.playKeys()
	case ModalWatch:
		return m.watchKeys()
	case ModalCompare:
		return m.compareKeys()
	case ModalMux:
		return m.muxKeys()
	case ModalStream:
		if _, does, _ := m.homeOffer(); does != "" && m.streamFocus > 2 {
			return m.streamKeys()
		}
	case ModalRemotes:
		return m.remotesKeys()
	case ModalLibrary:
		return m.libraryKeys()
	case ModalBackup:
		if m.backup.rep != nil {
			return m.backup.keys(true)
		}
	case ModalReleases:
		if v := m.releases.view; v != relAdd && v != relEdit {
			return m.releases.keys()
		}
	}
	return nil
}

// hintKeys are the keys that a hint names, for windows that have no others. Those
// for moving about are left out: a finger slides, or taps the field.
func hintKeys(hint string) (out [][2]string) {
	parts, _ := hintParts(hint)
	for _, p := range parts {
		in := keysIn(p)
		if in == nil || slices.Contains([]string{"esc", "tab", "up"}, in[0].key) {
			continue
		}
		at := strings.IndexAny(p, " :")
		if at < 0 {
			continue // it doesn't say what it does
		}
		out = append(out, [2]string{strings.Trim(p[:at], "[]"), strings.TrimSpace(p[at+1:])})
	}
	return out
}

// hintOf is the hint with what acts say, and the way out.
func hintOf(acts ...string) string { return strings.Join(append(acts, "Esc"), " · ") }

// reaches tells whether a finger can do what key does: a button, a key that is
// written somewhere, or two taps on a row.
func (t *tapWindow) reaches(key string) bool {
	return slices.ContainsFunc(t.lines, func(l tapLine) bool {
		return l.row == rowBack && key == "backspace" || l.row >= 0 && l.key == key ||
			slices.ContainsFunc(l.zones, func(z hitZone) bool { return z.key == key })
	})
}

func (t *tapWindow) reachesAll(keys [][2]string) bool {
	return !slices.ContainsFunc(keys, func(k [2]string) bool {
		return slices.ContainsFunc(keysIn(k[0]), func(in keyText) bool { return in.key != "" && !t.reaches(in.key) })
	})
}

// drawEdge fits hint in the lower edge of win, w wide, and tells there how to see
// the keys that aren't on the screen.
func (m *Model) drawEdge(win *tapWindow, hint string, w int) string {
	edge := &win.lines[len(win.lines)-1]
	fits := func(more string) string {
		text := fitHint(hint, more, w)
		edge.zones = hintZones(text, 3)
		return text
	}
	text := fits("")
	if m.modal == ModalNone || m.modal == ModalHelp || m.more.drawing {
		return text
	}
	if win.keys = m.windowKeys(); win.keys == nil {
		win.keys = hintKeys(hint)
	}
	if win.more = !win.reachesAll(win.keys); win.more {
		text = fits(i18n.T("? More"))
	}
	return text
}

// viewMoreKeys lists the keys of the window that was just drawn, in its place.
func (m *Model) viewMoreKeys(w, h int) string {
	of := m.frame.win
	lines := keyLines(of.keys, of.w-4)
	if m.modal == ModalReleases && m.releases.view == relSuggest { // short windows don't say it
		lines = append(lines, "", styleMuted.Render(i18n.T(suggestWhat)))
	}
	m.more.drawing = true
	defer func() { m.more.drawing = false }()
	out := ""
	m.scrollingMore(func() {
		out = m.renderListModal(w, h, of.w, i18n.T("Keys"), lines, i18n.T("? Back · Esc"), inView{first: -1})
	})
	return out
}

// scrollingMore runs f with the list of keys as what scrolls: the window under it
// stays where it was.
func (m *Model) scrollingMore(f func()) {
	under := m.modalScroll
	m.modalScroll = m.more.scroll
	f()
	m.more.scroll, m.modalScroll = m.modalScroll, under
}

func (m *Model) openMoreKeys() {
	m.more = moreKeys{open: true}
	m.more.in = m.tapPlace()
}

// handleMoreKey goes through the list of keys. Those that it tells of do in the
// window what they always do.
func (m *Model) handleMoreKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key, moved := msg.String(), false
	if m.scrollingMore(func() { moved = m.scrollModal(key) }); moved {
		return m, nil
	}
	m.more.open = false
	if key == "?" || key == "esc" || key == "q" {
		return m, nil
	}
	return m.handleModalKey(msg)
}

// keyLines lists keys and what they do, each on a line, w wide, that is a button
// from one side to the other.
func keyLines(keys [][2]string, w int) (out []string) {
	const keyW = 7
	for _, k := range keys {
		in := keysIn(k[0])
		if in == nil {
			in = []keyText{{k[0], ""}}
		}
		last := len(in) - 1
		for i, does := range wrapStyled(k[1], max(8, w-keyW)) {
			line, name := "", ""
			if i == 0 {
				for _, one := range in[:last] {
					one.key = cmp.Or(one.key, in[0].key) // the / of "+/s"
					line += tapKey(one.key, styleKey.Render(one.text))
					name += one.text
				}
				name = padRightW(k[0], keyW)[len(name):]
			} else {
				name = strings.Repeat(" ", keyW)
			}
			out = append(out, line+tapKey(in[last].key, styleKey.Render(name)+styleMuted.Render(padRightW(does, w-keyW))))
		}
	}
	return out
}
