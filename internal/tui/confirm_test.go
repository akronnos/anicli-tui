package tui

import (
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// A question longer than the screen scrolls over its buttons, and the window
// under it stays where it was.
func TestLongQuestion(t *testing.T) {
	m := muxTestModel(t, 42, 21)
	m.modal = ModalHelp
	screen(m)
	keys(m, "down", "down", "down")
	at := m.modalScroll
	if at == 0 {
		t.Fatal("the help doesn't scroll")
	}
	ran := false
	m.openConfirm(confirmState{title: "Sair?", lines: slices.Repeat([]string{"! Uma linha que ocupa mais do que a largura da tela", ""}, 9), yesLabel: "Sair", danger: true, onYes: func() tea.Cmd { ran = true; return nil }})
	first := screen(m)
	for range 40 {
		if v := screen(m); !strings.Contains(v, "S · Sair") || !strings.Contains(v, "N · Voltar") {
			t.Fatalf("no buttons:\n%s", v)
		}
		keys(m, "down")
	}
	if screen(m) == first || !strings.Contains(first, "▼") {
		t.Errorf("doesn't scroll:\n%s", first)
	}
	if keys(m, "enter"); m.modal != ModalHelp || m.modalScroll != at || ran {
		t.Errorf("modal %v at %d, want at %d; ran %v", m.modal, m.modalScroll, at, ran)
	}
}
