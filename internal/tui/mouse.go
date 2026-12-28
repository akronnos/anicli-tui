package tui

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

const doubleTapWindow = 450 * time.Millisecond

// handleMouse maps clicks/taps and wheel events onto the zones recorded by the
// last render (see frameInfo).
func (m *Model) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	isPress := msg.Button == tea.MouseButtonLeft && msg.Action == tea.MouseActionPress
	if isPress {
		// Re-render to refresh hit zones for the exact current state (the
		// render is cheap and Bubble Tea redraws right after anyway).
		_ = m.View()
		if m.strayTap(msg.X, msg.Y) {
			return m, nil
		}
	}
	if !m.loggedIn {
		switch {
		case isPress:
			return m.tapOpen(msg.X, msg.Y)
		case m.modal != ModalNone:
			return m.handleModalWheel(msg)
		}
		return m, nil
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
		switch {
		case isPress && msg.Y == f.footerY:
			return m.tapFooter(msg.X)
		case isPress:
			return m.tapOpen(msg.X, msg.Y)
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
		return m.tapFooter(msg.X)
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

// tapFooter types the key of the footer that is at column x.
func (m *Model) tapFooter(x int) (tea.Model, tea.Cmd) {
	for _, z := range m.frame.footerHits {
		if x >= z.x0 && x < z.x1 {
			if z.key == "ctrl+p" {
				m.openPalette()
				return m, nil
			}
			return m.handleKey(keyMsgFromString(z.key))
		}
	}
	return m, nil
}

// handleModalWheel goes through the rows of a window as the arrows do, and
// scrolls those that have none.
func (m *Model) handleModalWheel(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	key, step := "up", -1
	switch msg.Button {
	case tea.MouseButtonWheelUp:
	case tea.MouseButtonWheelDown:
		key, step = "down", 1
	default:
		return m, nil
	}
	if m.more.open || m.modal == ModalCover || m.modal == ModalTrash || m.frame.win.hasRows() {
		return m.handleKey(keyMsgFromString(key))
	}
	m.modalScroll = max(0, m.modalScroll+step)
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
