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

	// "S"im / "N"ão (PT-BR); y also accepted for muscle memory.
	lines = append(lines, buttonRow([]button{{"S · " + c.yesLabel, c.focusYes, c.danger}, {"N · " + c.noLabel, !c.focusYes, false}}, innerW)...)
	return m.renderScrollableModal(w, h, min(boxW, 60), c.title, lines, "←→ Escolher · Enter · Esc", -1)
}

type button struct {
	label           string
	focused, danger bool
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
		out[i] = st.Render(b.label)
	}
	if row := strings.Join(out, "  "); lipgloss.Width(row) <= innerW {
		return []string{row}
	}
	return out
}
