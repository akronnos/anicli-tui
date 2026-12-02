package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

func newSelectionInput() textinput.Model {
	in := textinput.New()
	in.Placeholder = "Ex.: Animes/Letra N/Naruto"
	in.CharLimit = 512
	return in
}

func (m *Model) openSelectionModal() {
	m.selAddMode = false
	m.selAddIn.Blur()
	m.selAddIn.SetValue("")
	items := m.selectedList()
	if m.selCur >= len(items) {
		m.selCur = max(0, len(items)-1)
	}
	m.modalScroll = 0
	m.modal = ModalSelection
}

func (m *Model) handleSelectionModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	// Inline "add remote path" mode
	if m.selAddMode {
		switch key {
		case "esc":
			m.selAddMode = false
			m.selAddIn.Blur()
			m.selAddIn.SetValue("")
			return m, nil
		case "enter":
			raw := strings.TrimLeft(strings.TrimRight(m.selAddIn.Value(), "\r\n"), " \t/")
			m.selAddMode = false
			m.selAddIn.Blur()
			m.selAddIn.SetValue("")
			if raw != "" {
				m.selected[raw] = true
				items := m.selectedList()
				for i, it := range items {
					if it == raw {
						m.selCur = i
						break
					}
				}
				m.setToast("Adicionado à seleção: "+lastSeg(raw), false)
			}
			return m, nil
		default:
			var cmd tea.Cmd
			m.selAddIn, cmd = m.selAddIn.Update(msg)
			return m, cmd
		}
	}

	items := m.selectedList()
	if m.selCur >= len(items) {
		m.selCur = max(0, len(items)-1)
	}

	switch key {
	case "e", "q":
		m.modal = ModalNone
		return m, nil
	case "up", "k":
		if m.selCur > 0 {
			m.selCur--
		}
		return m, nil
	case "down", "j":
		if m.selCur+1 < len(items) {
			m.selCur++
		}
		return m, nil
	case "pgup":
		m.selCur = max(0, m.selCur-6)
		return m, nil
	case "pgdown":
		m.selCur = min(max(0, len(items)-1), m.selCur+6)
		return m, nil
	case "g":
		m.selCur = 0
		return m, nil
	case "G":
		m.selCur = max(0, len(items)-1)
		return m, nil
	case "a", "+":
		m.selAddMode = true
		m.selAddIn.SetValue("")
		m.selAddIn.Focus()
		return m, nil
	case "x", "delete", "backspace", " ":
		if len(items) > 0 && m.selCur < len(items) {
			rm := items[m.selCur]
			delete(m.selected, rm)
			if m.selCur >= len(items)-1 && m.selCur > 0 {
				m.selCur--
			}
			m.setToast("Removido da seleção: "+lastSeg(rm), false)
		}
		return m, nil
	case "c":
		if len(items) > 0 {
			m.selected = make(map[string]bool)
			m.selCur = 0
			m.selOriginList = ""
			m.setToast("Seleção limpa", false)
		}
		return m, nil
	case "enter":
		if len(items) > 0 && m.selCur < len(items) {
			target := items[m.selCur]
			// If it looks like a file (has extension), open its parent directory in Acervo.
			openPath := target
			if idx := strings.LastIndexByte(target, '/'); idx >= 0 {
				leaf := target[idx+1:]
				if strings.ContainsRune(leaf, '.') {
					openPath = target[:idx]
				}
			}
			m.modal = ModalNone
			m.tab = TabBrowser
			m.browserFilter = ""
			m.dirLoading = true
			return m, m.cmdLoadDir(openPath)
		}
		return m, nil
	case "d":
		if len(items) > 0 {
			m.modal = ModalNone
			m.startDownloadJob(items)
			m.tab = TabTransfers
		}
		return m, nil
	case "s":
		if len(items) > 0 {
			return m, m.openStreamModal(items, false)
		}
		return m, nil
	case "v":
		if len(items) > 0 {
			m.modal = ModalNone
			m.startCoversJob(items)
			m.tab = TabTransfers
		}
		return m, nil
	case "z":
		if len(items) > 0 {
			return m, m.openSizeModal(items)
		}
		return m, nil
	case "i":
		if len(items) > 0 && m.selCur < len(items) {
			return m, m.openInspectModal(items[m.selCur])
		}
		return m, nil
	case "w":
		if len(items) > 0 {
			m.openSaveListModal(items)
			if m.selOriginList != "" {
				m.saveListIn.SetValue(m.selOriginList)
			}
		}
		return m, nil
	}
	return m, nil
}

func (m *Model) viewSelectionModal(w, h, boxW, innerW int) string {
	items := m.selectedList()
	if m.selCur >= len(items) {
		m.selCur = max(0, len(items)-1)
	}

	var lines []string
	focusLine := -1

	// Preview computed common top-level directory (LCA) & cached size if available.
	if len(items) > 0 {
		planItems := make([]paths.PlannedItem, len(items))
		var knownBytes int64
		knownCount := 0
		for i, p := range items {
			planItems[i] = paths.PlannedItem{RemotePath: p}
			if cs, ok := m.folderSizes[strings.Trim(p, "/")]; ok && cs.Bytes > 0 {
				knownBytes += cs.Bytes
				knownCount++
			}
		}
		plan := paths.BuildPlan(planItems)
		rootLabel := nonEmptyStr(plan.CommonDirName, "(raiz)")
		summary := fmt.Sprintf("Pasta comum: %s", rootLabel)
		if knownCount == len(items) && knownBytes > 0 {
			summary += " · " + transfer.FormatBytes(knownBytes)
		} else if knownBytes > 0 {
			summary += fmt.Sprintf(" · ≥%s", transfer.FormatBytes(knownBytes))
		}
		lines = append(lines, styleCyan.Render(truncW(summary, innerW)))
	}

	if m.selAddMode {
		m.selAddIn.Width = max(12, innerW-2)
		lines = append(lines, styleAccent.Render("› Adicionar caminho remoto:"))
		lines = append(lines, m.selAddIn.View())
		focusLine = len(lines) - 1
	}

	if len(items) == 0 {
		lines = append(lines, "")
		lines = append(lines, styleMuted.Render("Nenhum item selecionado."))
		lines = append(lines, styleDim.Render(truncW("Use Espaço nas abas ou aperte '+' aqui.", innerW)))
	} else {
		for i, p := range items {
			focused := !m.selAddMode && i == m.selCur
			name := lastSeg(p)
			sizeTag := ""
			if cs, ok := m.folderSizes[strings.Trim(p, "/")]; ok && cs.Bytes > 0 {
				sizeTag = " · " + transfer.FormatBytes(cs.Bytes)
			}
			numPrefix := fmt.Sprintf("%d. ", i+1)
			if focused {
				focusLine = len(lines)
				lines = append(lines, styleAccent.Render("┃ ")+styleRowFocused.Width(max(10, innerW-2)).Render(truncW(numPrefix+name+sizeTag, innerW-2)))
				if p != name {
					lines = append(lines, styleAccent.Render("┃ ")+styleRowFocusedMuted.Width(max(10, innerW-2)).Render("  "+truncLeft(p, max(8, innerW-4))))
				}
			} else {
				lines = append(lines, "  "+styleRowNormal.Render(truncW(numPrefix+name+sizeTag, innerW-2)))
				if p != name {
					lines = append(lines, "  "+styleDim.Render("  "+truncLeft(p, max(8, innerW-4))))
				}
			}
		}
	}

	title := fmt.Sprintf("Seleção (%d)", len(items))
	if m.selOriginList != "" {
		title = fmt.Sprintf("Seleção (%d · %s)", len(items), m.selOriginList)
	}
	footer := "x:Rem c:Limp +:Add d:Bax s:Str z:Tam w:Lst Esc"
	if innerW < 42 {
		footer = "x:Rem c:Limp +:Add d/s/w/z Esc"
	}
	if m.selAddMode {
		footer = "[Enter] Adicionar · [Esc] Cancelar"
	}
	return m.renderScrollableModal(w, h, boxW, title, lines, footer, focusLine)
}
