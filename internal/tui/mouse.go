package tui

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

const doubleTapWindow = 450 * time.Millisecond

// handleMouse maps clicks/taps and wheel events onto the zones recorded by the
// last render (see frameInfo).
func (m *Model) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if !m.loggedIn {
		return m, nil
	}
	isPress := msg.Button == tea.MouseButtonLeft && msg.Action == tea.MouseActionPress
	if isPress {
		// Re-render to refresh hit zones for the exact current state (the
		// render is cheap and Bubble Tea redraws right after anyway).
		_ = m.View()
	}
	f := m.frame

	// Tapping the global mini progress bar from anywhere (even with a modal
	// open) jumps straight to Transfers.
	if isPress && f.miniY >= 0 && msg.Y == f.miniY {
		m.modal = ModalNone
		m.gSearchFocused = false
		m.gSearchInput.Blur()
		m.filterActive = false
		m.filterInput.Blur()
		m.tab = TabTransfers
		return m, nil
	}

	if m.modal != ModalNone {
		if isPress {
			return m.tapWindow(msg)
		}
		return m.handleModalWheel(msg)
	}
	m.backTo = ModalNone

	switch msg.Button {
	case tea.MouseButtonWheelUp:
		return m.handleKey(tea.KeyMsg{Type: tea.KeyUp})
	case tea.MouseButtonWheelDown:
		return m.handleKey(tea.KeyMsg{Type: tea.KeyDown})
	}
	if !isPress {
		return m, nil
	}

	switch {
	case msg.Y == 0:
		if f.selBadge[1] > 0 && msg.X >= f.selBadge[0] && msg.X < f.selBadge[1] {
			m.openSelectionModal()
		} else if f.muxBadge[1] > 0 && msg.X >= f.muxBadge[0] && msg.X < f.muxBadge[1] {
			return m.handleKey(keyMsgFromString("M"))
		} else if f.relBadge[1] > 0 && msg.X >= f.relBadge[0] && msg.X < f.relBadge[1] {
			return m, m.openReleases()
		} else if f.upsBadge[1] > 0 && msg.X >= f.upsBadge[0] && msg.X < f.upsBadge[1] {
			return m, m.openBackup()
		}
		return m, nil
	case msg.Y == f.tabsY:
		for _, sl := range f.tabSlots {
			if msg.X >= sl.start && msg.X < sl.end {
				return m, m.activateTab(sl.tab)
			}
		}
		return m, nil
	case msg.Y == f.footerY:
		for _, z := range f.footerHits {
			if msg.X >= z.x0 && msg.X < z.x1 {
				if z.key == "ctrl+p" {
					m.openPalette()
					return m, nil
				}
				return m.handleKey(keyMsgFromString(z.key))
			}
		}
		return m, nil
	}

	if c := f.coverHit; c[2] > 0 && msg.X >= c[0] && msg.X < c[2] && msg.Y >= c[1] && msg.Y < c[3] {
		m.openCoverModal() // tap the poster to see it full size
		return m, nil
	}

	rel := msg.Y - f.bodyY
	if rel < 0 || rel >= f.bodyH {
		return m, nil
	}
	if m.tab == TabSearch && rel == f.inputRow {
		m.gSearchFocused = true
		m.gSearchInput.Focus()
		return m, nil
	}
	if m.tab == TabMAL && rel == f.pillsRow {
		for _, sl := range f.pills {
			if msg.X >= sl.start && msg.X < sl.end {
				m.setMALStatusFilter(sl.status)
				return m, nil
			}
		}
		return m, nil
	}
	if f.listTop >= 0 && f.listTab == m.tab && msg.X < f.listW {
		li := rel - f.listTop
		if li >= 0 && li < len(f.listIdx) {
			if idx := f.listIdx[li]; idx >= 0 {
				return m.clickListItem(idx, msg.Y)
			}
		}
	}
	return m, nil
}

func (m *Model) handleModalWheel(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	up := msg.Button == tea.MouseButtonWheelUp
	down := msg.Button == tea.MouseButtonWheelDown
	if !up && !down {
		return m, nil
	}
	switch m.modal {
	case ModalSelection:
		if up && m.selCur > 0 {
			m.selCur--
		} else if down && m.selCur+1 < len(m.selected) {
			m.selCur++
		}
	case ModalRemotePeek:
		if up && m.peekCur > 0 {
			m.peekCur--
		} else if down && m.peekCur+1 < len(m.peekRows) {
			m.peekCur++
		}
	case ModalPalette:
		if up && m.paletteCur > 0 {
			m.paletteCur--
		} else if down && m.paletteCur+1 < len(m.paletteVis) {
			m.paletteCur++
		}
	case ModalPlay:
		if up {
			m.focusPlay(m.play.cur - 1)
		} else if down {
			m.focusPlay(m.play.cur + 1)
		}
	case ModalCompare:
		if up {
			m.compare.move(-1)
		} else {
			m.compare.move(1)
		}
	case ModalBackup:
		if up {
			m.backup.move(-1)
		} else {
			m.backup.move(1)
		}
	case ModalReleases:
		if up {
			m.releases.move(-1)
		} else {
			m.releases.move(1)
		}
	case ModalCatFilter:
		if up {
			m.catPick.move(-1)
		} else {
			m.catPick.move(1)
		}
	case ModalTrash:
		if up {
			m.moveTrash(-1)
		} else {
			m.moveTrash(1)
		}
	case ModalMux:
		if m.mux.phase == muxReview {
			if up {
				m.handleMuxListKey("up")
			} else {
				m.handleMuxListKey("down")
			}
		} else if m.mux.phase == muxForm && !m.mux.typing && !m.mux.naming {
			if up {
				m.mux.moveFocus(-1)
			} else {
				m.mux.moveFocus(1)
			}
		}
	case ModalCover:
		if up {
			m.stepFocus(-1)
		} else {
			m.stepFocus(1)
		}
	default:
		if up && m.modalScroll > 0 {
			m.modalScroll--
		} else if down {
			m.modalScroll++
		}
	}
	return m, nil
}

// tapped notes a tap on item idx, at row y of the screen, and tells whether it is
// the second one. As the row in focus shows more than the others, the first tap
// may move them: the second is meant for the item that the first one was on,
// which is returned.
func (m *Model) tapped(idx, y int) (int, bool) {
	now := time.Now()
	if m.lastClickRow != -1 && (idx == m.lastClickRow || y == m.lastClickY) && now.Sub(m.lastClickAt) < doubleTapWindow {
		idx, m.lastClickRow = m.lastClickRow, -1
		return idx, true
	}
	m.lastClickRow, m.lastClickY, m.lastClickAt = idx, y, now
	return idx, false
}

// rowBack is the line of a window that says which folder it shows: a tap goes
// to the one above.
const rowBack = -2

// tapWindow is clickListItem for the rows of the open window, which so far only
// that with the contents of a container or torrent has.
func (m *Model) tapWindow(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	f := m.frame
	li := msg.Y - f.winTop
	if m.modal != ModalRemotePeek || msg.X < f.winX[0] || msg.X >= f.winX[1] || li < 0 || li >= len(f.winRows) || f.winRows[li] == -1 {
		return m, nil
	}
	idx, double := m.tapped(f.winRows[li], msg.Y)
	m.peekFilterMode = false
	m.peekFilterIn.Blur()
	if idx == rowBack {
		if double { // the first one did it
			return m, nil
		}
		return m.handleKey(tea.KeyMsg{Type: tea.KeyBackspace})
	}
	m.peekCur = idx
	if double {
		return m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	}
	return m, nil
}

// clickListItem focuses item idx of the current tab; a second tap on the same
// item within doubleTapWindow activates it (same as Enter).
func (m *Model) clickListItem(idx, y int) (tea.Model, tea.Cmd) {
	idx, double := m.tapped(idx, y)

	switch m.tab {
	case TabBrowser:
		m.browserCur = idx
	case TabSearch:
		m.gSearchFocused = false
		m.gSearchInput.Blur()
		switch m.searchSource {
		case searchNyaa:
			m.nyaaCur = idx
		case searchTosho:
			m.tosho.cur = idx
		default:
			m.gSearchCur = idx
		}
	case TabCatalog:
		m.catCur = idx
	case TabMAL:
		m.malCur = idx
	case TabLists:
		if idx != m.listCur || !double {
			m.listCur = idx
			if idx < len(m.savedLists) {
				return m, m.cmdLoadListItems(m.savedLists[idx].Path)
			}
			return m, nil
		}
	case TabRemote:
		m.remoteCur = idx
	case TabLocal:
		m.localCur = idx
	case TabTransfers:
		m.transfCur = idx
		return m, nil
	case TabSettings:
		m.cfgCur = idx
	}
	if double {
		return m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	}
	return m, nil
}
