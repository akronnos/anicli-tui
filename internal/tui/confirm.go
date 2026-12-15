package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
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
	forceQuit bool // a second Ctrl+C while this prompt is open quits immediately
}

func (m *Model) openConfirm(c confirmState) {
	if c.yesLabel == "" {
		c.yesLabel = "Confirmar"
	}
	if c.noLabel == "" {
		c.noLabel = "Voltar"
	}
	c.focusYes = !c.danger
	c.returnTo = m.modal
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
		m.modal = c.returnTo
		m.confirm = confirmState{}
		if c.onYes != nil {
			return m, c.onYes()
		}
		return m, nil
	}
	decline := func() (tea.Model, tea.Cmd) {
		m.modal = c.returnTo
		m.confirm = confirmState{}
		return m, nil
	}
	switch msg.String() {
	case "y", "Y", "s", "S":
		return accept()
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
	var lines []string
	lines = append(lines, "")
	for _, raw := range c.lines {
		for _, ln := range strings.Split(wrapWords(raw, innerW), "\n") {
			lines = append(lines, styleRowNormal.Render(ln))
		}
	}
	lines = append(lines, "")

	btn := func(label string, focused, danger bool) string {
		st := lipgloss.NewStyle().Padding(0, 1).Foreground(colorMuted).Background(colorSurface2)
		if focused {
			bg := colorAccent
			if danger {
				bg = colorRed
			}
			st = st.Bold(true).Foreground(lipgloss.Color("#FFFFFF")).Background(bg)
		}
		return st.Render(label)
	}
	// "S"im / "N"ão (PT-BR); y also accepted for muscle memory.
	yes := btn("S · "+c.yesLabel, c.focusYes, c.danger)
	no := btn("N · "+c.noLabel, !c.focusYes, false)
	row := yes + "  " + no
	if lipgloss.Width(row) > innerW {
		lines = append(lines, yes, no)
	} else {
		lines = append(lines, row)
	}
	return m.renderScrollableModal(w, h, min(boxW, 60), c.title, lines, "←→ Escolher · Enter · Esc", -1)
}
