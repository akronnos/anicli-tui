package tui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/i18n"
)

// Command palette (Ctrl+P or ':') — fuzzy search over every action available
// in the current tab plus global actions and tab jumps. Executing an entry
// replays its key through the normal handlers, so behaviour is identical to
// pressing the key directly.

type paletteEntry struct {
	bind    keyBind
	section string
	folded  string // folded desc+section+key for matching
}

func newPaletteInput() textinput.Model {
	in := textinput.New()
	in.Prompt = "› "
	in.PromptStyle = styleAccent
	in.CharLimit = 80
	return in
}

func (m *Model) paletteEntries() []paletteEntry {
	var out []paletteEntry
	add := func(section string, binds []keyBind) {
		for _, b := range binds {
			if b.key == "" {
				continue
			}
			out = append(out, paletteEntry{
				bind:    b,
				section: section,
				folded:  foldText(b.desc + " " + section + " " + b.disp),
			})
		}
	}
	add(i18n.T(tabNames[m.tab]), m.contextBinds())
	global := globalBinds()
	filtered := global[:0:0]
	for _, b := range global {
		if b.key != "ctrl+p" {
			filtered = append(filtered, b)
		}
	}
	add(i18n.T("Global"), filtered)
	add(i18n.T("Tabs"), tabJumpBinds())
	return out
}

func (m *Model) openPalette() {
	m.paletteIn.SetValue("")
	m.paletteIn.Focus()
	m.paletteCur = 0
	m.paletteOff = 0
	m.paletteItems = m.paletteEntries()
	m.paletteVis = m.paletteItems
	m.modalScroll = 0
	m.modal = ModalPalette
}

// paletteScore returns <0 when q does not match; lower is better.
func paletteScore(e paletteEntry, tokens []string) int {
	score := 0
	desc := foldText(e.bind.desc)
	for _, t := range tokens {
		idx := strings.Index(e.folded, t)
		if idx < 0 {
			if !subsequence(e.folded, t) {
				return -1
			}
			score += 50
			continue
		}
		if strings.HasPrefix(desc, t) {
			continue
		}
		if strings.Contains(" "+desc, " "+t) {
			score += 5
			continue
		}
		score += 10 + idx/8
	}
	return score
}

func subsequence(s, q string) bool {
	if q == "" {
		return true
	}
	qr := []rune(q)
	i := 0
	for _, r := range s {
		if r == qr[i] {
			i++
			if i == len(qr) {
				return true
			}
		}
	}
	return false
}

func (m *Model) filterPalette() {
	q := strings.TrimSpace(foldText(m.paletteIn.Value()))
	if q == "" {
		m.paletteVis = m.paletteItems
	} else {
		tokens := strings.Fields(q)
		type scored struct {
			e paletteEntry
			s int
			i int
		}
		var hits []scored
		for i, e := range m.paletteItems {
			if s := paletteScore(e, tokens); s >= 0 {
				hits = append(hits, scored{e, s, i})
			}
		}
		sort.SliceStable(hits, func(a, b int) bool {
			if hits[a].s != hits[b].s {
				return hits[a].s < hits[b].s
			}
			return hits[a].i < hits[b].i
		})
		m.paletteVis = make([]paletteEntry, len(hits))
		for i, h := range hits {
			m.paletteVis[i] = h.e
		}
	}
	m.paletteCur = 0
	m.paletteOff = 0
}

func (m *Model) handlePaletteKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "ctrl+p":
		m.paletteIn.Blur()
		m.modal = ModalNone
		return m, nil
	case "up", "ctrl+k":
		if m.paletteCur > 0 {
			m.paletteCur--
		}
		return m, nil
	case "down", "ctrl+j", "tab":
		if m.paletteCur+1 < len(m.paletteVis) {
			m.paletteCur++
		}
		return m, nil
	case "pgup":
		m.paletteCur = max(0, m.paletteCur-8)
		return m, nil
	case "pgdown":
		m.paletteCur = min(max(0, len(m.paletteVis)-1), m.paletteCur+8)
		return m, nil
	case "enter":
		if m.paletteCur >= len(m.paletteVis) {
			return m, nil
		}
		e := m.paletteVis[m.paletteCur]
		m.paletteIn.Blur()
		m.modal = ModalNone
		return m.handleKey(keyMsgFromString(e.bind.key))
	}
	var cmd tea.Cmd
	prev := m.paletteIn.Value()
	m.paletteIn, cmd = m.paletteIn.Update(msg)
	if m.paletteIn.Value() != prev {
		m.filterPalette()
	}
	return m, cmd
}

func (m *Model) viewPaletteModal(w, h, boxW, innerW int) string {
	m.paletteIn.Width = max(8, innerW-3)
	lines := []string{inputView(m.paletteIn), dividerLine(innerW)}

	// Height budget: renderScrollableModal chrome (2 borders + optional padding).
	padV := 1
	if h < 16 {
		padV = 0
	}
	avail := max(1, h-2-padV*2-len(lines))

	if len(m.paletteVis) == 0 {
		lines = append(lines, styleMuted.Render(i18n.T("No command found.")))
	}
	keyW := 0
	for _, e := range m.paletteVis {
		keyW = max(keyW, ansi.StringWidth(e.bind.disp))
	}
	keyW = min(keyW, 9)
	showSec := innerW >= 44
	rows := make([][]string, len(m.paletteVis))
	heights := make([]int, len(rows))
	for i, e := range m.paletteVis {
		sec, secW := "", 0
		if showSec {
			sec = e.section + " "
			secW = ansi.StringWidth(sec)
		}
		descW := max(6, innerW-keyW-3-secW)
		for li, desc := range wrapStyled(e.bind.desc, descW) {
			desc, sec, key := padRightW(desc, descW), sec, padRightW(e.bind.disp, keyW)
			if li > 0 {
				sec, key = strings.Repeat(" ", secW), strings.Repeat(" ", keyW)
			}
			if i == m.paletteCur {
				rows[i] = append(rows[i], styleAccent.Render(glyphFocusBar)+styleRowFocused.Render(" "+desc+" ")+
					styleRowFocusedMuted.Render(sec)+styleKey.Background(colorHighlight).Render(key))
			} else {
				rows[i] = append(rows[i], "  "+styleRowNormal.Render(desc)+" "+styleDim.Render(sec)+styleKey.Render(key))
			}
		}
		for li := range rows[i] {
			rows[i][li] = tapRow(i, "enter") + rows[i][li]
		}
		heights[i] = len(rows[i])
	}
	off, end := scrollWindow(m.paletteOff, m.paletteCur, avail, heights)
	m.paletteOff = off
	for _, row := range rows[off:end] {
		lines = append(lines, row...)
	}
	badge := fmt.Sprintf("%d/%d", min(len(m.paletteVis), m.paletteCur+1), len(m.paletteVis))
	return m.renderModalBox(w, h, boxW, i18n.T("Commands"), badge, lines, i18n.T("↑↓ Navigate · Enter Run · Esc"))
}
