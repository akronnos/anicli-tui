package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
)

// rowOf is where text is on the screen.
func rowOf(t *testing.T, m *Model, text string) int {
	t.Helper()
	view := ansi.Strip(m.View())
	for y, l := range strings.Split(view, "\n") {
		if strings.Contains(l, text) {
			return y
		}
	}
	t.Fatalf("no %q on the screen:\n%s", text, view)
	return 0
}

func tap(m *Model, x, y int) {
	m.Update(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
}

// In the window with what a container has, a tap focuses a row and two open it.
func TestTapsInTheContentsOfAContainer(t *testing.T) {
	const long = "2021.07.07 - 86 Eighty Six Original Soundtrack (SVWC-70532) TVA, with a name of three lines"
	for _, dim := range [][2]int{{42, 37}, {42, 21}, {120, 40}} {
		m := muxTestModel(t, dim[0], dim[1])
		m.tab = TabRemote
		idx := &archive.ArchiveIndex{Target: "gdrive:Animes/86.tar.enc", Name: "86.tar.enc", TotalFiles: 7}
		for _, p := range []string{long + "/01.flac", "One/02.flac", "Three/a.flac", "Three/b.flac", "Two/Deep/c.flac", "Two/Deep/d.flac", "e.flac"} {
			idx.Entries = append(idx.Entries, crypto.TarEntryMeta{Path: "86/" + p, Size: 1 << 20})
		}
		for i := range 60 {
			idx.Entries = append(idx.Entries, crypto.TarEntryMeta{Path: fmt.Sprintf("86/Zz/%02d.flac", i), Size: 1 << 20})
		}
		m.modal, m.peekName, m.peekTarget, m.peekIndex, m.peekCurDir = ModalRemotePeek, idx.Name, idx.Target, idx, "86"
		m.peekSelected = map[string]bool{}
		m.rebuildPeekRows()
		m.lastClickRow = -1
		at := func(want string, cur int) {
			t.Helper()
			if m.modal != ModalRemotePeek || m.peekCurDir != want || m.peekCur != cur {
				t.Errorf("%v: modal %d, in %q at %d, want %q, %d\n%s", dim, m.modal, m.peekCurDir, m.peekCur, want, cur, screen(m))
			}
		}
		x := dim[0] / 2

		// The first row has several lines, until another is tapped: the second tap
		// is where the row was.
		y := rowOf(t, m, "▸ Three")
		tap(m, x, y)
		at("86", 2)
		if rowOf(t, m, "▸ Three") == y && dim[0] == 42 {
			t.Errorf("%v: the row didn't move, so this proves nothing", dim)
		}
		tap(m, x, y)
		at("86/Three", 0)
		// A tap on the folder's name goes back, and two do just as much.
		y = rowOf(t, m, "◂ /86/Three")
		tap(m, x, y)
		at("86", 2)
		tap(m, x, y)
		at("86", 2)

		// The finger may also follow the row.
		m.peekCur = 0
		tap(m, x, rowOf(t, m, "▸ Two"))
		tap(m, x, rowOf(t, m, "▸ Two"))
		at("86/Two", 0)
		keys(m, "backspace")
		m.lastClickRow = -1

		// Two that are far apart are two single taps.
		y = rowOf(t, m, "▸ Two")
		tap(m, x, y)
		m.lastClickAt = m.lastClickAt.Add(-doubleTapWindow)
		tap(m, x, rowOf(t, m, "▸ Two"))
		at("86", 3)
		// Neither is there anything beside the window, or on its title.
		tap(m, 0, rowOf(t, m, "▸ One"))
		tap(m, x, rowOf(t, m, "86.tar.enc"))
		at("86", 3)

		// While a filter is typed, a tap ends the typing.
		keys(m, "/")
		tap(m, x, rowOf(t, m, "▸ One"))
		if at("86", 1); m.peekFilterMode {
			t.Error("still typing")
		}
		m.lastClickRow = -1

		// In a folder that doesn't fit, what counts is what is on the screen.
		m.peekCurDir, m.peekCur = "86/Zz", 0
		m.rebuildPeekRows()
		m.peekCur = 40
		tap(m, x, rowOf(t, m, " 38.flac"))
		at("86/Zz", 38)
		keys(m, "backspace")
		m.lastClickRow = -1

		// A file opens the window that restores it.
		y = rowOf(t, m, "e.flac")
		tap(m, x, y)
		tap(m, x, y)
		if m.modal != ModalRemoteRestore || len(m.restoreSelect) != 1 || m.restoreSelect[0] != "86/e.flac" {
			t.Errorf("%v: modal %d, %q", dim, m.modal, m.restoreSelect)
		}
		// Other windows take no taps.
		if _ = m.View(); m.frame.winRows != nil {
			t.Error("the rows of the other window are still there")
		}
	}
}
