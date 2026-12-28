package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"anicli-tui/internal/i18n"
)

// confirmState backs ModalConfirm: a small yes/no dialog guarding destructive
// actions (quitting with live transfers, logout, deleting a list, cancelling a
// running upload). The safe button is focused by default for danger prompts.
type confirmState struct {
	title     string
	lines     []string
	yesLabel  string
	noLabel   string
	danger    bool
	focusYes  bool
	onYes     func() tea.Cmd
	returnTo  ModalKind
	scroll    int  // where that one was
	forceQuit bool // a second Ctrl+C while this prompt is open quits immediately
}

func (m *Model) openConfirm(c confirmState) {
	if c.yesLabel == "" {
		c.yesLabel = i18n.T("Confirm")
	}
	if c.noLabel == "" {
		c.noLabel = i18n.T("Back")
	}
	c.focusYes = !c.danger
	c.returnTo, c.scroll = m.modal, m.modalScroll
	if c.returnTo == ModalConfirm {
		c.returnTo = ModalNone
	}
	m.confirm = c
	m.modalScroll = 0
	m.modal = ModalConfirm
}

func (m *Model) handleConfirmKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	c := m.confirm
	accept := func() (tea.Model, tea.Cmd) {
		m.modal, m.modalScroll = c.returnTo, c.scroll
		m.confirm = confirmState{}
		if c.onYes != nil {
			return m, c.onYes()
		}
		return m, nil
	}
	decline := func() (tea.Model, tea.Cmd) {
		m.modal, m.modalScroll = c.returnTo, c.scroll
		m.confirm = confirmState{}
		return m, nil
	}
	if m.scrollModal(msg.String()) {
		return m, nil
	}
	switch key := msg.String(); key {
	case "y", "Y", "s", "S":
		if i18n.Yes(key) {
			return accept()
		}
	case "n", "N", "esc", "q":
		return decline()
	case "left", "right", "tab", "shift+tab", "h", "l":
		m.confirm.focusYes = !m.confirm.focusYes
	case "enter", " ":
		if m.confirm.focusYes {
			return accept()
		}
		return decline()
	}
	return m, nil
}

func (m *Model) viewConfirmModal(w, h, boxW, innerW int) string {
	c := m.confirm
	lines := make([]string, len(c.lines))
	for i, l := range c.lines {
		lines[i] = styleRowNormal.Render(l)
	}
	// "S" for "sim" in Portuguese; see i18n.Yes.
	end := buttonRow([]button{{i18n.T("Y · ") + c.yesLabel, c.focusYes, c.danger, "y"}, {"N · " + c.noLabel, !c.focusYes, false, "n"}}, innerW)
	return m.renderPinnedModal(w, h, min(boxW, 60), c.title, lines, end, i18n.T("←→ Choose · Enter · Esc"))
}

type button struct {
	label           string
	focused, danger bool
	key             string // what a tap on it types
}

// buttonRow draws buttons side by side, or below each other if they don't
// fit.
func buttonRow(bs []button, innerW int) []string {
	out := make([]string, len(bs))
	for i, b := range bs {
		st := lipgloss.NewStyle().Padding(0, 1).Foreground(colorMuted).Background(colorSurface2)
		if b.focused {
			bg := colorAccent
			if b.danger {
				bg = colorRed
			}
			st = st.Bold(true).Foreground(lipgloss.Color("#FFFFFF")).Background(bg)
		}
		out[i] = tapKey(b.key, st.Render(b.label))
	}
	if row := strings.Join(out, "  "); lipgloss.Width(row) <= innerW {
		return []string{row}
	}
	return out
}
