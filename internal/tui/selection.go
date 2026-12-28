package tui

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

func newSelectionInput() textinput.Model {
	in := textinput.New()
	in.CharLimit = 512
	return in
}

func newSelectionDestInput() textinput.Model {
	in := textinput.New()
	in.CharLimit = 512
	return in
}

func (m *Model) openSelectionModal() {
	m.selAddMode = false
	m.selAddIn.Blur()
	m.selAddIn.SetValue("")
	m.selDestMode = false
	m.selDestIsFolder = false
	m.selDestFolder = ""
	m.selDestTarget = ""
	m.selDestSugg = nil
	m.selDestIdx = 0
	m.selDestIn.Blur()
	m.selDestIn.SetValue("")
	m.selLayoutMode = false
	m.selLayoutReturnModal = ModalNone
	m.selLayoutTargets = nil
	m.selLayoutOp = ""
	m.selLayoutOpCtx = ""
	m.selLayoutIn.Blur()
	m.selLayoutIn.SetValue("")
	items := m.selectedList()
	if m.selCur >= len(items) {
		m.selCur = max(0, len(items)-1)
	}
	m.modalScroll = 0
	m.modal = ModalSelection
}

func (m *Model) openTargetDestEditor(target string, allItems []string) {
	pt := paths.ParseTarget(target)
	m.selDestMode = true
	m.selDestIsFolder = false
	m.selDestFolder = ""
	m.selDestTarget = target
	m.selDestSugg = buildSelDestSuggestions(target, allItems)
	m.selDestIdx = 0
	initial := pt.DestOverride
	if initial == "" && len(m.selDestSugg) > 0 {
		initial = m.selDestSugg[0]
	} else if initial != "" {
		for i, s := range m.selDestSugg {
			if strings.EqualFold(s, initial) {
				m.selDestIdx = i
				break
			}
		}
	}
	m.selDestIn.SetValue(initial)
	m.selDestIn.CursorEnd()
	m.selDestIn.Focus()
}

func targetSourceLeafAndBase(raw string) (srcWithoutDest string, leaf string) {
	pt := paths.ParseTarget(raw)
	switch pt.Kind {
	case paths.TargetLocal:
		srcWithoutDest = paths.FormatLocalTarget(pt.LocalPath)
		leaf = strings.TrimSpace(filepath.Base(filepath.Clean(pt.LocalPath)))
	case paths.TargetRemotePartial:
		srcWithoutDest = paths.FormatRemotePartialTarget(pt.RemoteArchive, pt.InnerPath)
		if pt.InnerPath != "" {
			leaf = path.Base(pt.InnerPath)
		}
	case paths.TargetNyaa:
		srcWithoutDest = paths.FormatNyaaTarget(pt.NyaaSource, pt.InnerPath)
		if pt.InnerPath != "" {
			leaf = path.Base(pt.InnerPath)
		}
	default:
		srcWithoutDest = pt.AnitsuPath
		trimmed := strings.TrimRight(pt.AnitsuPath, "/")
		if trimmed != "" {
			leaf = path.Base(trimmed)
		}
	}
	if leaf == "." || leaf == "/" {
		leaf = ""
	}
	return srcWithoutDest, leaf
}

func applyTargetDestOverride(rawTarget, rawDest string) string {
	srcOnly, _ := targetSourceLeafAndBase(rawTarget)
	if srcOnly == "" {
		return ""
	}
	if cleanDest := paths.CleanDestOverride(rawDest); cleanDest != "" {
		return srcOnly + " => " + cleanDest
	}
	return srcOnly
}

func containerFolderFromTarget(raw string) string {
	pt := paths.ParseTarget(raw)
	if pt.DestOverride != "" {
		return pt.DestOverride
	}
	switch pt.Kind {
	case paths.TargetAnitsu:
		trimmed := strings.Trim(strings.ReplaceAll(pt.AnitsuPath, "\\", "/"), "/")
		if trimmed == "" {
			return ""
		}
		// Compute relative container path matching paths.BuildPlan (stripping "Animes/Letra X/").
		plan := paths.BuildPlan([]paths.PlannedItem{{RemotePath: trimmed + "/__item"}})
		if len(plan.Items) == 0 {
			return ""
		}
		dir := path.Dir(plan.Items[0].RelPath)
		if dir == "." || dir == "/" {
			return ""
		}
		if looksLikeMediaFile(trimmed) {
			return path.Dir(dir)
		}
		return dir
	case paths.TargetRemotePartial:
		return pt.InnerPath
	case paths.TargetLocal:
		clean := filepath.Clean(pt.LocalPath)
		if paths.SafeName(filepath.Base(clean)) != "" {
			return paths.SafeName(filepath.Base(clean))
		}
	}
	return ""
}

func looksLikeMediaFile(p string) bool {
	ext := strings.ToLower(path.Ext(p))
	switch ext {
	case ".mkv", ".mp4", ".m4v", ".avi", ".webm", ".mov", ".ts", ".m2ts", ".mpg", ".mpeg", ".flv", ".wmv", ".ogm", ".flac", ".mp3", ".opus", ".aac", ".ass", ".srt", ".pdf":
		return true
	}
	return false
}

func buildSelDestSuggestions(targetRaw string, allItems []string) []string {
	_, leaf := targetSourceLeafAndBase(targetRaw)
	var out []string
	seen := make(map[string]struct{})
	addSugg := func(s string) {
		clean := paths.CleanDestOverride(s)
		if clean == "" {
			return
		}
		key := strings.ToLower(clean)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, clean)
	}

	var commonRoot string
	for _, item := range allItems {
		if item == targetRaw {
			continue
		}
		relDir := containerFolderFromTarget(item)
		if relDir == "" || relDir == "." {
			continue
		}
		if commonRoot == "" {
			if idx := strings.IndexByte(relDir, '/'); idx >= 0 {
				commonRoot = relDir[:idx]
			} else {
				commonRoot = relDir
			}
		}
		if leaf != "" && !strings.EqualFold(path.Base(relDir), leaf) {
			addSugg(path.Join(relDir, leaf))
		} else {
			addSugg(relDir)
		}
	}
	if commonRoot != "" && leaf != "" {
		addSugg(path.Join(commonRoot, leaf))
	}
	for _, item := range allItems {
		if item == targetRaw {
			continue
		}
		pt := paths.ParseTarget(item)
		if pt.Kind == paths.TargetAnitsu && looksLikeMediaFile(strings.TrimRight(pt.AnitsuPath, "/")) {
			continue
		}
		if relDir := containerFolderFromTarget(item); relDir != "" && relDir != "." {
			addSugg(relDir)
		}
	}
	return out
}

func (m *Model) handleSelectionModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	// Inline destination override editor ("m" key on selected item or folder in Layout mode)
	if m.selDestMode {
		switch key {
		case "esc":
			m.selDestMode = false
			m.selDestIsFolder = false
			m.selDestFolder = ""
			m.selDestTarget = ""
			m.selDestSugg = nil
			m.selDestIn.Blur()
			m.selDestIn.SetValue("")
			return m, nil
		case "tab", "down":
			if len(m.selDestSugg) > 0 {
				m.pickDest((m.selDestIdx + 1) % len(m.selDestSugg)) // the first one after none, which is -1
			}
			return m, nil
		case "shift+tab", "up":
			if len(m.selDestSugg) > 0 {
				m.pickDest((max(0, m.selDestIdx) - 1 + len(m.selDestSugg)) % len(m.selDestSugg))
			}
			return m, nil
		case "enter":
			entered := m.selDestIn.Value()
			if m.selDestIsFolder {
				oldFolder := m.selDestFolder
				m.selDestMode = false
				m.selDestIsFolder = false
				m.selDestFolder = ""
				m.selDestSugg = nil
				m.selDestIn.Blur()
				m.selDestIn.SetValue("")
				if cleanNew := paths.CleanDestOverride(entered); cleanNew != "" {
					targets := m.activeLayoutTargets()
					next, changed := paths.LayoutRenameFolder(targets, oldFolder, cleanNew)
					m.applyLayoutTargets(next)
					m.focusLayoutFolderNode(cleanNew)
					if changed > 0 {
						m.setToast(i18n.F("Folder moved -> %s (%d item(s))", cleanNew, changed), false)
					}
				}
				return m, nil
			}
			oldRaw := m.selDestTarget
			newRaw := applyTargetDestOverride(oldRaw, entered)
			m.selDestMode = false
			m.selDestIsFolder = false
			m.selDestFolder = ""
			m.selDestTarget = ""
			m.selDestSugg = nil
			m.selDestIn.Blur()
			m.selDestIn.SetValue("")
			if newRaw != "" {
				if m.selLayoutReturnModal != ModalNone || m.selLayoutMode {
					targets := m.activeLayoutTargets()
					next := replaceTargetSliceEntry(targets, oldRaw, newRaw)
					m.applyLayoutTargets(next)
				} else {
					if m.selected == nil {
						m.selected = make(map[string]bool)
					}
					if oldRaw != newRaw {
						delete(m.selected, oldRaw)
						if title, ok := m.nyaaTitleCache[oldRaw]; ok {
							m.cacheNyaaTitle(newRaw, title)
						}
					}
					m.selected[newRaw] = true
				}
				for i, it := range m.activeLayoutTargets() {
					if it == newRaw {
						m.selCur = i
						break
					}
				}
				pt := paths.ParseTarget(newRaw)
				if pt.DestOverride != "" {
					m.setToast(i18n.F("Destination: %s", pt.DestOverride), false)
				} else {
					m.setToast(i18n.T("Back to the default destination"), false)
				}
			}
			return m, nil
		default:
			var cmd tea.Cmd
			m.selDestIn, cmd = m.selDestIn.Update(msg)
			cur := strings.TrimSpace(m.selDestIn.Value())
			m.selDestIdx = -1
			for i, s := range m.selDestSugg {
				if strings.EqualFold(cur, s) {
					m.selDestIdx = i
					break
				}
			}
			return m, cmd
		}
	}

	// Layout tree customizer mode (folders, rename, move, wrap, unwrap)
	if m.selLayoutMode {
		return m.handleSelectionLayoutKey(msg)
	}

	// Inline "add remote path" mode
	if m.selAddMode {
		switch key {
		case "esc":
			m.selAddMode = false
			m.selAddIn.Blur()
			m.selAddIn.SetValue("")
			return m, nil
		case "enter":
			raw := paths.NormalizeTargetLine(m.selAddIn.Value())
			m.selAddMode = false
			m.selAddIn.Blur()
			m.selAddIn.SetValue("")
			if raw != "" {
				if m.selected == nil {
					m.selected = make(map[string]bool)
				}
				m.selected[raw] = true
				items := m.selectedList()
				for i, it := range items {
					if it == raw {
						m.selCur = i
						break
					}
				}
				_, lbl, _ := paths.FormatTargetDisplay(raw)
				m.setToast(i18n.F("Added to the selection: %s##target", lbl), false)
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
	case "e", "q", "esc":
		return m, m.finishLayoutReturn()
	case "L", "tab":
		m.selLayoutMode = true
		m.selLayoutCur = 0
		m.modalScroll = 0
		return m, nil
	case "n":
		m.selLayoutMode = true
		m.selLayoutCur = 0
		m.startLayoutMkdirPrompt("")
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
	case "m":
		if len(items) > 0 && m.selCur < len(items) {
			m.openTargetDestEditor(items[m.selCur], items)
		}
		return m, nil
	case "x", "delete", "backspace", " ":
		if len(items) > 0 && m.selCur < len(items) {
			rm := items[m.selCur]
			delete(m.selected, rm)
			if m.selCur >= len(items)-1 && m.selCur > 0 {
				m.selCur--
			}
			m.setToast(i18n.F("Removed from the selection: %s", lastSeg(rm)), false)
		}
		return m, nil
	case "c":
		if len(items) > 0 {
			m.clearSelection()
			m.setToast(i18n.T("Selection cleared"), false)
		}
		return m, nil
	case "enter":
		if len(items) > 0 && m.selCur < len(items) {
			return m, m.openAnyTargetLocation(items[m.selCur], true)
		}
		return m, nil
	case "o", "O":
		if len(items) > 0 && m.selCur < len(items) {
			return m, m.openAnyTargetLocation(items[m.selCur], false)
		}
		return m, nil
	case "d", "D", "s", "v", "w", "P":
		if len(items) > 0 {
			originList := m.selOriginList
			cmd, _ := m.dispatchTargetAction(key, items, false, true)
			if key == "w" && originList != "" {
				m.saveListIn.SetValue(originList)
			}
			return m, cmd
		}
		return m, nil
	case "M":
		m.openMux(ModalNone, muxSources(items), true)
		return m, nil
	case "F":
		return m, m.openCompare(muxSources(items))
	case "z":
		if len(items) > 0 {
			return m, m.openSizeModal(items)
		}
		return m, nil
	case "i":
		if len(items) > 0 && m.selCur < len(items) {
			return m, m.openInspectModalFrom(ModalSelection, items[m.selCur])
		}
		return m, nil
	case "I":
		if len(items) > 0 && m.selCur < len(items) {
			p := items[m.selCur]
			badge, name, detail := paths.FormatTargetDisplay(p)
			if cached := m.nyaaTitleCache[p]; cached != "" && isTorrentBadge(badge) {
				name = cached
			}
			m.openFullDetailsModal(i18n.T("Selected item"), []string{
				i18n.T("Type:"), badge,
				"", i18n.T("Title / Name:"), name,
				"", i18n.T("Path / Source:"), nonEmptyStr(detail, p),
			})
		}
		return m, nil
	}
	return m, nil
}

// selectionKeys says what can be done with the selection.
func (m *Model) selectionKeys() [][2]string {
	add := [2]string{"+", i18n.T("adds a path typed by hand")}
	folder := [2]string{"n", i18n.T("makes a folder")}
	if len(m.selected) == 0 {
		return [][2]string{add, folder}
	}
	return [][2]string{{"d", i18n.T("downloads")}, {"s", i18n.T("sends")}, {"P", i18n.T("watches")}, {"L", i18n.T("arranges the folders")}, folder,
		{"m", i18n.T("changes where this one goes")}, {"x", i18n.T("takes this one off")}, add, {"w", i18n.T("saves in a list")}, {"v", i18n.T("gets only the covers")},
		{"F", i18n.T("compares")}, {"M", i18n.T("takes them to a merge")}, {"z", i18n.T("adds up the size")}, {"i", i18n.T("inspects the video")},
		{"I", i18n.T("shows the whole name")}, {"Enter", i18n.T("opens it")}, {"o", i18n.T("shows where it is")}, {"c", i18n.T("empties the selection")}}
}

// pickDest takes suggestion i as the destination.
func (m *Model) pickDest(i int) {
	m.selDestIdx = i
	m.selDestIn.SetValue(m.selDestSugg[i])
	m.selDestIn.CursorEnd()
}

func (m *Model) viewSelectionModal(w, h, boxW, innerW int) string {
	items := m.selectedList()
	if m.selCur >= len(items) {
		m.selCur = max(0, len(items)-1)
	}

	var lines []string
	focusLine, lastLine := -1, -1 // of the row in focus

	// Dedicated uncluttered Destination Editor screen when "m" is active
	if m.selDestMode {
		var head, orig string
		if m.selDestIsFolder {
			head = i18n.F("Folder: %s", path.Base(m.selDestFolder))
			orig = m.selDestFolder
		} else {
			badge, itemName, itemDetail := paths.FormatTargetDisplay(m.selDestTarget)
			if badge == "[Anitsu]" && strings.HasPrefix(itemName, "[Anitsu] ") {
				badge = ""
			}
			head = strings.TrimSpace(strings.TrimSpace(badge) + " " + itemName)
			if itemDetail != "" && itemDetail != itemName {
				orig = itemDetail
				if idx := strings.Index(orig, " -> "); idx >= 0 {
					orig = orig[:idx]
				}
			}
		}
		for _, ln := range wrapName(i18n.F("Destination of: %s", head), innerW) {
			lines = append(lines, styleAccent.Render(ln))
		}
		if orig != "" {
			for _, dl := range wrapName(i18n.F("Source: %s", orig), innerW) {
				lines = append(lines, styleMuted.Render(dl))
			}
		}
		lines = append(lines, dividerLine(innerW))
		m.selDestIn.Width = max(10, innerW-4)
		lines = append(lines, inputView(m.selDestIn))
		focusLine = len(lines) - 1

		curVal := strings.TrimSpace(m.selDestIn.Value())
		activeSugg := m.selDestIdx >= 0 && m.selDestIdx < len(m.selDestSugg) && strings.EqualFold(curVal, m.selDestSugg[m.selDestIdx])
		if curVal == "" {
			lines = append(lines, styleMuted.Render(i18n.T("  (empty = automatic default destination)")))
		} else if !activeSugg {
			for _, wl := range wrapName(curVal, max(10, innerW-2)) {
				lines = append(lines, styleCyan.Render("  "+wl))
			}
		}
		if len(m.selDestSugg) > 0 {
			lines = append(lines, styleDim.Render(i18n.F("Suggestions (Tab/↑↓ · %d · empty=default):", len(m.selDestSugg))))
			rowW := max(10, innerW-2)
			for si, sugg := range m.selDestSugg {
				numPfx := fmt.Sprintf("%d. ", si+1)
				if si == m.selDestIdx {
					focusLine = len(lines)
					wrappedSugg := wrapName(numPfx+sugg, rowW)
					for wi, wl := range wrappedSugg {
						pfx := "  "
						if wi == 0 {
							pfx = "▸ "
						}
						lines = append(lines, tapRow(si, "enter")+styleAccent.Render(pfx)+styleRowFocused.Width(rowW).Render(wl))
					}
					if len(wrappedSugg) > 1 {
						focusLine = len(lines) - 1
					}
				} else {
					avail := max(6, rowW-len(numPfx)-2)
					lines = append(lines, tapRow(si, "enter")+"  "+styleMuted.Render(numPfx+truncLeft(sugg, avail)))
				}
			}
		}
		footer := i18n.T("[Enter] Apply · [Tab] Suggestion · [Esc] Cancel")
		if innerW < 46 {
			footer = i18n.T("Ent:Ok Tab:Sug Esc:Back")
		}
		return m.renderScrollableModal(w, h, boxW, i18n.T("Selection · Destination"), lines, footer, focusLine)
	}

	if m.selLayoutMode {
		return m.viewSelectionLayoutModal(w, h, boxW, innerW)
	}

	// Preview source mix or common directory (LCA) & cached size if available.
	if len(items) > 0 {
		tg := paths.PartitionAllTargets(items)
		anitsu, locals, remotes, nyaas, emptyDirs := tg.Anitsu, tg.Locals, tg.Remotes, tg.Nyaas, tg.EmptyDirs
		var knownBytes int64
		knownCount := 0
		for _, p := range items {
			if cs, ok := m.folderSizes[strings.Trim(p, "/")]; ok && cs.Bytes > 0 {
				knownBytes += cs.Bytes
				knownCount++
			}
		}
		var summary string
		if len(locals) == 0 && len(remotes) == 0 && len(nyaas) == 0 && len(emptyDirs) == 0 {
			planItems := make([]paths.PlannedItem, len(anitsu))
			for i, p := range anitsu {
				planItems[i] = paths.PlannedItem{RemotePath: p}
			}
			plan := paths.BuildPlan(planItems)
			summary = i18n.F("Common folder: %s", nonEmptyStr(plan.CommonDirName, i18n.T("(root)")))
		} else {
			var parts []string
			if len(anitsu) > 0 {
				parts = append(parts, fmt.Sprintf("%d Anitsu", len(anitsu)))
			}
			if len(remotes) > 0 {
				parts = append(parts, i18n.F("%d Remote", len(remotes)))
			}
			if len(locals) > 0 {
				parts = append(parts, fmt.Sprintf("%d Local", len(locals)))
			}
			if len(nyaas) > 0 {
				toshoN := 0
				for _, pt := range nyaas {
					if paths.IsToshoTorrent(pt.NyaaSource) {
						toshoN++
					}
				}
				if n := len(nyaas) - toshoN; n > 0 {
					parts = append(parts, fmt.Sprintf("%d Nyaa", n))
				}
				if toshoN > 0 {
					parts = append(parts, fmt.Sprintf("%d Tosho", toshoN))
				}
			}
			if len(emptyDirs) > 0 {
				parts = append(parts, i18n.F("%d Folder", len(emptyDirs)))
			}
			summary = i18n.F("Mixed: %s", strings.Join(parts, " + "))
		}
		if knownCount == len(items) && knownBytes > 0 {
			summary += " · " + transfer.FormatBytes(knownBytes)
		} else if knownBytes > 0 {
			summary += fmt.Sprintf(" · ≥%s", transfer.FormatBytes(knownBytes))
		}
		lines = append(lines, styleCyan.Render(summary))
	}

	if m.selAddMode {
		m.selAddIn.Width = max(10, innerW-4)
		lines = append(lines, styleAccent.Render(i18n.T("› Add (Anitsu, local:, remote:, magnet:?):")))
		lines = append(lines, inputView(m.selAddIn))
		focusLine = len(lines) - 1
	}

	if len(items) == 0 {
		lines = append(lines, "")
		lines = append(lines, styleMuted.Render(i18n.T("No item selected.")))
		lines = append(lines, styleDim.Render(i18n.T("Use Space in the tabs or press '+' here.")))
	} else {
		display := func(p string) (badge, name string) {
			badge, name, _ = paths.FormatTargetDisplay(p)
			if cached := m.nyaaTitleCache[p]; cached != "" && isTorrentBadge(badge) {
				name = cached
			}
			// Avoid ugly "[Anitsu] [Anitsu] ..." repetition when release folder starts with "[Anitsu] ".
			if badge == "[Anitsu]" {
				name = strings.TrimPrefix(name, "[Anitsu] ")
			}
			return badge, name
		}
		names, folders, groups := make([]string, len(items)), make([]string, len(items)), make([]string, len(items))
		for i, p := range items {
			_, names[i] = display(p)
			folders[i], _ = folderOfTarget(p)
			if groups[i] = folders[i]; groups[i] == "" && i > 0 && groups[i-1] != "" {
				groups[i] = groupWithoutFolder(p) // or it would seem to be in the folder above
			}
		}
		likes, foldersLike := alikePaths(names), alikePaths(folders)
		heading := 0 // the line of the last one
		for i, p := range items {
			if groups[i] != "" && (i == 0 || groups[i] != groups[i-1]) {
				last := i
				for last+1 < len(items) && groups[last+1] == groups[i] {
					last++
				}
				heading = len(lines)
				if !m.selAddMode && i <= m.selCur && m.selCur <= last { // whole, for the row in focus
					for _, gl := range pathLines("▾ ", groups[i], innerW) {
						lines = append(lines, rowsEnd+styleCyan.Render(gl))
					}
				} else {
					lines = append(lines, rowsEnd+styleMuted.Render("▾ "+shortName(groups[i], foldersLike[i], max(8, innerW-2))))
				}
			}
			focused, row := !m.selAddMode && i == m.selCur, tapRow(i, "enter")
			if m.selAddMode {
				row = ""
			}
			pt := paths.ParseTarget(p)
			badge, name := display(p)
			_, link := folderOfTarget(p)
			sizeTag := ""
			if cs, ok := m.folderSizes[strings.Trim(p, "/")]; ok && cs.Bytes > 0 {
				sizeTag = " · " + transfer.FormatBytes(cs.Bytes)
			}
			numPrefix := fmt.Sprintf("%d. %s ", i+1, badge)
			if focused {
				focusLine = len(lines)
				rowW := max(10, innerW-2)
				for _, wl := range wrapName(numPrefix+name+sizeTag, rowW) {
					lines = append(lines, row+styleAccent.Render("┃ ")+styleRowFocused.Width(rowW).Render(wl))
				}
				var dest []string
				if pt.DestOverride != "" {
					dest = capLines(wrapName("↳ "+pt.DestOverride, max(8, rowW-2)), 3, max(8, rowW-2))
				}
				var under []string
				if link != "" {
					under = capLines(wrapName(link, max(8, rowW-2)), 2, max(8, rowW-2))
				}
				if folders[i] != "" {
					// The heading stays on screen with the row. In a long
					// folder there is no room for both: the row says it then.
					if len(lines)+len(dest)+1-heading <= modalRoom(h) {
						focusLine = heading
					} else {
						under = pathLines("", folders[i], max(8, rowW-2))
					}
				}
				for _, dl := range under {
					lines = append(lines, styleAccent.Render("┃ ")+styleRowFocusedMuted.Width(rowW).Render("  "+dl))
				}
				for _, dl := range dest {
					lines = append(lines, styleAccent.Render("┃ ")+styleGreen.Render("  "+dl))
				}
				lastLine = len(lines) - 1
			} else {
				lines = append(lines, row+"  "+styleRowNormal.Render(truncW(numPrefix+shortName(name, likes[i], innerW-2-ansi.StringWidth(numPrefix))+sizeTag, innerW-2)))
				if link != "" {
					lines = append(lines, "  "+styleDim.Render("  "+shortName(link, alike{}, max(8, innerW-4))))
				}
				if pt.DestOverride != "" {
					lines = append(lines, "  "+styleGreen.Render("  ↳ "+truncLeft(pt.DestOverride, max(8, innerW-6))))
				}
			}
		}
	}

	title := i18n.F("Selection (%d)", len(items))
	if m.selOriginList != "" {
		title = i18n.F("Selection (%d · %s)", len(items), m.selOriginList)
	}
	footer := i18n.T("L:Layout n:Folder m:Dest + x d/s/w/z Esc")
	switch {
	case m.selAddMode:
		footer = i18n.T("[Enter] Add · [Esc] Cancel")
	case len(items) == 0:
		footer = hintOf(i18n.T("+ Add"), i18n.T("n Folder"))
	case innerW < 46:
		footer = hintOf(i18n.T("d Download"), i18n.T("s Send"))
	}
	return m.renderListModal(w, h, boxW, title, lines, footer, inView{first: focusLine, last: max(focusLine, lastLine)})
}

// folderOfTarget is the folder a selected item is in, with its container or
// torrent if it is in one. A whole torrent has a link instead, and a new folder
// its path.
func folderOfTarget(raw string) (folder, link string) {
	pt := paths.ParseTarget(raw)
	_, _, at := paths.FormatTargetDisplay(raw)
	if pt.DestOverride != "" { // it has a line of its own
		at = strings.TrimSuffix(at, " -> "+pt.DestOverride)
	}
	if pt.Kind == paths.TargetDir || pt.Kind == paths.TargetNyaa && pt.InnerPath == "" {
		return "", at
	}
	at = strings.TrimRight(at, "/")
	slash, inside := strings.LastIndex(at, "/"), strings.LastIndex(at, " › ")
	switch {
	case inside > slash:
		return at[:inside], ""
	case slash > 0:
		return at[:slash], ""
	case slash == 0:
		return "/", ""
	}
	return at[:strings.Index(at, ":")+1], "" // the top of a remote, or of the cloud
}

// groupWithoutFolder is the heading of what is in no folder.
func groupWithoutFolder(raw string) string {
	switch paths.ParseTarget(raw).Kind {
	case paths.TargetNyaa:
		return i18n.T("Whole torrents")
	case paths.TargetDir:
		return i18n.T("New folders")
	}
	return i18n.T("Root of the cloud")
}

// isTorrentBadge reports whether a selection badge marks a torrent target.
func isTorrentBadge(badge string) bool { return badge == "[Nyaa]" || badge == "[Tosho]" }
