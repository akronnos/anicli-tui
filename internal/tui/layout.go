package tui

import (
	"path"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
)

func newSelectionLayoutInput() textinput.Model {
	in := textinput.New()
	in.CharLimit = 512
	return in
}

func (m *Model) openLayoutEditorFrom(returnModal ModalKind, targets []string) {
	m.selAddMode = false
	m.selAddIn.Blur()
	m.selDestMode = false
	m.selDestIsFolder = false
	m.selDestFolder = ""
	m.selDestTarget = ""
	m.selDestSugg = nil
	m.selDestIn.Blur()
	m.selLayoutOp = ""
	m.selLayoutOpCtx = ""
	m.selLayoutIn.Blur()
	m.selLayoutIn.SetValue("")
	m.selLayoutReturnModal = returnModal
	m.selLayoutTargets = paths.DeduplicateTargets(targets)
	m.selLayoutMode = true
	m.selLayoutCur = 0
	m.modalScroll = 0
	m.modal = ModalSelection
}

func (m *Model) activeLayoutTargets() []string {
	if m.selLayoutReturnModal != ModalNone {
		return append([]string(nil), m.selLayoutTargets...)
	}
	return m.selectedList()
}

func (m *Model) applyLayoutTargets(next []string) {
	dedup := paths.LayoutPruneRedundantDirs(next)
	if m.selLayoutReturnModal != ModalNone {
		m.selLayoutTargets = dedup
		if (m.selLayoutReturnModal == ModalDownload && m.dlFromSelection) ||
			(m.selLayoutReturnModal == ModalStream && m.streamFromSelection) {
			m.syncSelectedMapFromSlice(dedup)
		}
		return
	}
	m.syncSelectedMapFromSlice(dedup)
}

func (m *Model) syncSelectedMapFromSlice(next []string) {
	oldTitles := make(map[string]string, len(next))
	for raw, title := range m.nyaaTitleCache {
		src, _, _ := paths.TargetSourceOnly(raw)
		if src != "" && title != "" {
			oldTitles[src] = title
		}
	}
	m.selected = make(map[string]bool, len(next))
	for _, it := range next {
		if it == "" {
			continue
		}
		m.selected[it] = true
		if src, _, _ := paths.TargetSourceOnly(it); src != "" {
			if title, ok := oldTitles[src]; ok {
				m.cacheNyaaTitle(it, title)
			}
		}
	}
}

func (m *Model) finishLayoutReturn() tea.Cmd {
	ret := m.selLayoutReturnModal
	m.selLayoutMode = false
	m.selLayoutOp = ""
	m.selLayoutOpCtx = ""
	m.selLayoutIn.Blur()
	m.selLayoutIn.SetValue("")
	m.selDestMode = false
	m.selDestIsFolder = false
	m.selDestFolder = ""
	m.selDestIn.Blur()

	if ret == ModalNone {
		m.modal = ModalNone
		return nil
	}
	updated := append([]string(nil), m.selLayoutTargets...)
	m.selLayoutTargets = nil
	m.selLayoutReturnModal = ModalNone
	m.modal = ret
	m.modalScroll = 0
	if ret == ModalDownload {
		m.dlTargets = updated
		m.syncDownloadFocus()
		return m.sizeDownload()
	}
	if ret == ModalStream {
		m.streamTargets = updated
		m.sortStream()
		m.streamHasNyaa = len(paths.PartitionAllTargets(updated).Nyaas) > 0
		m.syncStreamFocus()
		m.streamSizeSeq++
		m.streamSizeLoading = true
		m.streamSizeSum = nil
		return m.cmdComputeSize(m.streamSizeSeq, ModalStream, updated)
	}
	return nil
}

func (m *Model) startLayoutMkdirPrompt(parentFolder string) {
	m.selLayoutOp = "mkdir"
	m.selLayoutOpCtx = paths.CleanDestOverride(parentFolder)
	m.selLayoutIn.SetValue("")
	m.selLayoutIn.Placeholder = i18n.T("E.g. Extras or Season 1/Extras")
	m.selLayoutIn.Focus()
}

func (m *Model) startLayoutRenameFolderPrompt(oldFolder string) {
	cleanOld := paths.CleanDestOverride(oldFolder)
	if cleanOld == "" {
		m.startLayoutWrapPrompt()
		return
	}
	m.selLayoutOp = "rename"
	m.selLayoutOpCtx = cleanOld
	m.selLayoutIn.SetValue(path.Base(cleanOld))
	m.selLayoutIn.Placeholder = i18n.T("New name or path (with /)")
	m.selLayoutIn.CursorEnd()
	m.selLayoutIn.Focus()
}

func (m *Model) startLayoutWrapPrompt() {
	m.selLayoutOp = "wrap"
	m.selLayoutOpCtx = ""
	tree := paths.BuildLayoutTree(m.activeLayoutTargets())
	m.selLayoutIn.SetValue(tree.CommonRoot)
	m.selLayoutIn.Placeholder = i18n.T("E.g. No Game No Life")
	m.selLayoutIn.CursorEnd()
	m.selLayoutIn.Focus()
}

func buildLayoutFolderSuggestions(folderPath string, tree paths.LayoutTree) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(s string) {
		clean := paths.CleanDestOverride(s)
		if clean == "" {
			return
		}
		k := strings.ToLower(clean)
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		out = append(out, clean)
	}
	leaf := path.Base(folderPath)
	parent := path.Dir(folderPath)
	if parent != "." && parent != "/" && leaf != "" {
		add(leaf) // lift to container root directly
	}
	for _, f := range tree.Folders {
		if strings.EqualFold(f, folderPath) || strings.HasPrefix(strings.ToLower(f), strings.ToLower(folderPath)+"/") {
			continue
		}
		if leaf != "" && !strings.EqualFold(path.Base(f), leaf) {
			add(path.Join(f, leaf))
		}
		add(f)
	}
	return out
}

func (m *Model) startLayoutMoveForNode(node paths.LayoutNode, targets []string, tree paths.LayoutTree) {
	if node.IsFolder && !node.IsRoot {
		m.selDestMode = true
		m.selDestIsFolder = true
		m.selDestFolder = node.FolderPath
		m.selDestTarget = ""
		m.selDestSugg = buildLayoutFolderSuggestions(node.FolderPath, tree)
		m.selDestIdx = -1
		m.selDestIn.SetValue(node.FolderPath)
		m.selDestIn.CursorEnd()
		m.selDestIn.Focus()
		return
	}
	if node.RawTarget == "" {
		return
	}
	m.openTargetDestEditor(node.RawTarget, targets)
}

func (m *Model) focusLayoutFolderNode(folderPath string) {
	tree := paths.BuildLayoutTree(m.activeLayoutTargets())
	for i, n := range tree.Nodes {
		if n.IsFolder && strings.EqualFold(n.FolderPath, folderPath) {
			m.selLayoutCur = i
			return
		}
	}
}

func (m *Model) handleSelectionLayoutKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	// Inline prompt active: mkdir / rename / wrap
	if m.selLayoutOp != "" {
		switch key {
		case "esc":
			m.selLayoutOp = ""
			m.selLayoutOpCtx = ""
			m.selLayoutIn.Blur()
			m.selLayoutIn.SetValue("")
			return m, nil
		case "enter":
			op := m.selLayoutOp
			opCtx := m.selLayoutOpCtx
			val := strings.TrimSpace(m.selLayoutIn.Value())
			m.selLayoutOp = ""
			m.selLayoutOpCtx = ""
			m.selLayoutIn.Blur()
			m.selLayoutIn.SetValue("")
			if val == "" {
				return m, nil
			}
			targets := m.activeLayoutTargets()
			switch op {
			case "mkdir":
				targetDir := val
				if strings.HasPrefix(val, "/") || strings.HasPrefix(val, "\\") {
					targetDir = strings.TrimLeft(val, "/\\")
				} else if opCtx != "" {
					targetDir = path.Join(opCtx, val)
				}
				next, created := paths.LayoutCreateFolder(targets, targetDir)
				m.applyLayoutTargets(next)
				if created != "" {
					m.selLayoutMode = true
					m.focusLayoutFolderNode(created)
					m.setToast(i18n.F("Folder created: %s", created), false)
				}
			case "rename":
				next, changed := paths.LayoutRenameFolder(targets, opCtx, val)
				resolvedNew := paths.ResolveFolderRename(opCtx, val)
				m.applyLayoutTargets(next)
				if resolvedNew != "" {
					m.focusLayoutFolderNode(resolvedNew)
				}
				if changed > 0 {
					m.setToast(i18n.F("Folder renamed (%d item(s)): %s", changed, resolvedNew), false)
				}
			case "wrap":
				next, changed := paths.LayoutWrapAll(targets, val)
				m.applyLayoutTargets(next)
				m.focusLayoutFolderNode(paths.CleanDestOverride(val))
				m.setToast(i18n.F("All grouped in %s (%d item(s))", paths.CleanDestOverride(val), changed), false)
			}
			return m, nil
		default:
			var cmd tea.Cmd
			m.selLayoutIn, cmd = m.selLayoutIn.Update(msg)
			return m, cmd
		}
	}

	targets := m.activeLayoutTargets()
	tree := paths.BuildLayoutTree(targets)
	if m.selLayoutCur >= len(tree.Nodes) {
		m.selLayoutCur = max(0, len(tree.Nodes)-1)
	}

	var curNode paths.LayoutNode
	if len(tree.Nodes) > 0 && m.selLayoutCur < len(tree.Nodes) {
		curNode = tree.Nodes[m.selLayoutCur]
	}

	switch key {
	case "esc", "q", "e":
		return m, m.finishLayoutReturn()
	case "tab", "L":
		if m.selLayoutReturnModal == ModalNone {
			m.selLayoutMode = false
			return m, nil
		}
		if key == "tab" {
			m.selLayoutCur = (m.selLayoutCur + 1) % max(1, len(tree.Nodes))
		}
		return m, nil
	case "up", "k":
		if m.selLayoutCur > 0 {
			m.selLayoutCur--
		}
		return m, nil
	case "down", "j":
		if m.selLayoutCur+1 < len(tree.Nodes) {
			m.selLayoutCur++
		}
		return m, nil
	case "pgup":
		m.selLayoutCur = max(0, m.selLayoutCur-6)
		return m, nil
	case "pgdown":
		m.selLayoutCur = min(max(0, len(tree.Nodes)-1), m.selLayoutCur+6)
		return m, nil
	case "g":
		m.selLayoutCur = 0
		return m, nil
	case "G":
		m.selLayoutCur = max(0, len(tree.Nodes)-1)
		return m, nil
	case "n":
		parent := ""
		if curNode.IsFolder && !curNode.IsRoot {
			parent = curNode.FolderPath
		} else if curNode.FolderPath != "" {
			parent = curNode.FolderPath
		}
		m.startLayoutMkdirPrompt(parent)
		return m, nil
	case "r":
		if curNode.IsRoot {
			m.startLayoutWrapPrompt()
		} else if curNode.IsFolder {
			m.startLayoutRenameFolderPrompt(curNode.FolderPath)
		} else if curNode.RawTarget != "" {
			m.openTargetDestEditor(curNode.RawTarget, targets)
		}
		return m, nil
	case "m", "enter":
		if curNode.IsRoot {
			if key == "m" {
				m.startLayoutWrapPrompt()
			}
			return m, nil
		}
		m.startLayoutMoveForNode(curNode, targets, tree)
		return m, nil
	case "u":
		if curNode.IsFolder && !curNode.IsRoot {
			next, changed := paths.LayoutUnwrapFolder(targets, curNode.FolderPath)
			m.applyLayoutTargets(next)
			if changed > 0 {
				m.setToast(i18n.F("Subfolder taken out (%d item(s))", changed), false)
			}
		} else if curNode.FolderPath != "" {
			next, changed := paths.LayoutUnwrapFolder(targets, curNode.FolderPath)
			m.applyLayoutTargets(next)
			if changed > 0 {
				m.setToast(i18n.F("Subfolder taken out (%d item(s))", changed), false)
			}
		}
		return m, nil
	case "W":
		m.startLayoutWrapPrompt()
		return m, nil
	case "R":
		folderToReset := curNode.FolderPath
		if curNode.IsRoot {
			folderToReset = ""
		}
		if !curNode.IsFolder && curNode.RawTarget != "" {
			cleaned := applyTargetDestOverride(curNode.RawTarget, "")
			next := replaceTargetSliceEntry(targets, curNode.RawTarget, cleaned)
			m.applyLayoutTargets(next)
			m.setToast(i18n.T("Back to the default destination"), false)
			return m, nil
		}
		next, changed := paths.LayoutResetFolder(targets, folderToReset)
		m.applyLayoutTargets(next)
		if changed > 0 {
			m.setToast(i18n.F("Layout restored (%d change(s))", changed), false)
		}
		return m, nil
	case "x", "delete", "backspace":
		if curNode.IsEmptyDir && curNode.RawTarget != "" {
			next := removeTargetSliceEntry(targets, curNode.RawTarget)
			m.applyLayoutTargets(next)
			m.setToast(i18n.F("Empty folder removed: %s", curNode.Name), false)
			return m, nil
		}
		if !curNode.IsFolder && curNode.RawTarget != "" {
			if m.selLayoutReturnModal != ModalNone && len(targets) <= 1 {
				m.setToast(i18n.T("Keep at least 1 target"), true)
				return m, nil
			}
			next := removeTargetSliceEntry(targets, curNode.RawTarget)
			m.applyLayoutTargets(next)
			m.setToast(i18n.F("Taken out: %s", curNode.Name), false)
		} else if curNode.IsFolder && !curNode.IsRoot {
			next, changed := paths.LayoutResetFolder(targets, curNode.FolderPath)
			if changed > 0 {
				m.applyLayoutTargets(next)
				m.setToast(i18n.T("This folder is back to normal"), false)
			}
		}
		return m, nil
	case "d", "D", "s", "v", "w", "z":
		if m.selLayoutReturnModal != ModalNone {
			return m, nil
		}
		if len(targets) == 0 {
			return m, nil
		}
		if key == "z" {
			return m, m.openSizeModal(targets)
		}
		originList := m.selOriginList
		cmd, _ := m.dispatchTargetAction(key, targets, true, true)
		if key == "w" && originList != "" {
			m.saveListIn.SetValue(originList)
		}
		return m, cmd
	}
	return m, nil
}

func (m *Model) viewSelectionLayoutModal(w, h, boxW, innerW int) string {
	targets := m.activeLayoutTargets()
	tree := paths.BuildLayoutTree(targets)
	if name := m.oneContainer(targets).Name; name != "" { // it knows the anime
		tree.ContainerName = name + ".tar.enc"
		tree.Bucket = paths.AnitsuBucketForName(name)
	}
	if m.selLayoutCur >= len(tree.Nodes) {
		m.selLayoutCur = max(0, len(tree.Nodes)-1)
	}

	var lines []string
	focusLine, lastLine := -1, -1 // of the row in focus

	if tree.ContainerName != "" {
		contInfo := i18n.F("Container: %s", tree.ContainerName)
		if tree.Bucket != "" {
			contInfo += " · " + tree.Bucket
		}
		lines = append(lines, styleCyan.Render(contInfo))
	} else {
		lines = append(lines, styleCyan.Render(i18n.T("Container: (the stream names the folder)")))
	}
	if tree.CustomCount > 0 {
		lines = append(lines, styleGreen.Render(i18n.F("%d folder(s)/item(s) changed", tree.CustomCount)))
	}

	if m.selLayoutOp != "" {
		m.selLayoutIn.Width = max(10, innerW-4)
		var prompt string
		switch m.selLayoutOp {
		case "mkdir":
			where := i18n.T("root")
			if m.selLayoutOpCtx != "" {
				where = m.selLayoutOpCtx
			}
			prompt = i18n.F("New folder in %s:", where)
		case "rename":
			prompt = i18n.F("Rename \"%s\" to:", path.Base(m.selLayoutOpCtx))
		case "wrap":
			prompt = i18n.T("Root folder for all of it:")
		}
		for _, pl := range wrapName(prompt, innerW) {
			lines = append(lines, styleAccent.Render(pl))
		}
		lines = append(lines, inputView(m.selLayoutIn))
		focusLine = len(lines) - 1
	}
	lines = append(lines, dividerLine(innerW))

	if len(targets) == 0 {
		lines = append(lines, styleMuted.Render(i18n.T("No item or folder here.")))
		lines = append(lines, styleDim.Render(i18n.T("Press 'n' to create a folder or Tab for the List.")))
	} else {
		names := make([]string, len(tree.Nodes))
		for i, node := range tree.Nodes {
			if !node.IsRoot && !node.IsFolder {
				names[i] = node.Name
			}
		}
		likes := alikePaths(names)
		for i, node := range tree.Nodes {
			focused, row := m.selLayoutOp == "" && i == m.selLayoutCur, tapRow(i, "enter")
			if m.selLayoutOp != "" {
				row = "" // a name is being typed
			}
			indent := strings.Repeat("  ", node.Depth)
			var prefix, text string
			if node.IsRoot {
				prefix = "▾ 📦 "
				text = node.Name
			} else if node.IsFolder {
				prefix = indent + "▾ 📁 "
				text = node.Name
				if node.Badge != "" {
					text += " " + node.Badge
				} else if node.IsCustom {
					text += " *"
				}
			} else {
				prefix = indent + "• " + node.Badge + " "
				text = node.Name
				if node.IsCustom {
					text += " ★"
				}
			}
			fullRow := prefix + text
			if focused {
				focusLine = len(lines)
				rowW := max(10, innerW-2)
				for _, wl := range wrapName(fullRow, rowW) {
					lines = append(lines, row+styleAccent.Render("┃ ")+styleRowFocused.Width(rowW).Render(wl))
				}
				lastLine = len(lines) - 1
			} else if node.IsFolder {
				st := styleRowNormal
				if node.IsRoot {
					st = styleCyan
				} else if node.IsEmptyDir || node.IsCustom {
					st = styleGreen
				}
				lines = append(lines, row+"  "+st.Render(truncW(fullRow, innerW-2)))
			} else {
				st := styleMuted
				if node.IsCustom {
					st = styleGreen
				}
				short := shortName(node.Name, likes[i], innerW-2-ansi.StringWidth(prefix))
				lines = append(lines, row+"  "+st.Render(truncW(prefix+short+strings.TrimPrefix(text, node.Name), innerW-2)))
			}
		}
	}

	title := i18n.F("Folder Layout (%d)", len(targets))
	footer := i18n.T("n:NewFolder r:Rename m:Move u:Up W:Group R:Def L:List Esc")
	if m.selLayoutReturnModal != ModalNone {
		footer = i18n.T("n:NewFolder r:Rename m:Move u:Up W:Group R:Def Esc:Apply")
	}
	if innerW < 56 {
		if m.selLayoutReturnModal != ModalNone {
			footer = i18n.T("n:Dir r:Ren m:Mov u:Up W:Grp Esc:Ok")
		} else {
			footer = i18n.T("n:Dir r:Ren m:Mov u:Up L:Lst Esc")
		}
	}
	if m.selLayoutOp != "" {
		footer = i18n.T("[Enter] Confirm · [Esc] Cancel")
	}
	return m.renderListModal(w, h, boxW, title, lines, footer, inView{first: focusLine, last: max(focusLine, lastLine)})
}

// layoutKeys says what can be done with the folder, or the target, in focus.
func (m *Model) layoutKeys() [][2]string {
	out := [][2]string{{"n", i18n.T("makes a folder")}}
	add := func(key, what string) { out = append(out, [2]string{key, what}) }
	targets := m.activeLayoutTargets()
	nodes := paths.BuildLayoutTree(targets).Nodes
	if len(targets) > 0 && len(nodes) > 0 {
		node := nodes[min(m.selLayoutCur, len(nodes)-1)]
		_, inFolder := paths.LayoutUnwrapFolder(targets, node.FolderPath)
		switch _, changed := paths.LayoutResetFolder(targets, node.FolderPath); {
		case node.IsRoot:
			if changed > 0 {
				add("R", i18n.T("puts it all back as it was"))
			}
		case node.IsFolder:
			add("r", i18n.T("renames"))
			add("m", i18n.T("moves"))
			if inFolder > 0 {
				add("u", i18n.T("takes what it has out of it"))
			}
			if changed > 0 {
				add("R", i18n.T("puts it back as it was"))
			}
			if node.IsEmptyDir {
				add("x", i18n.T("takes it off"))
			}
		default:
			add("r", i18n.T("changes where this one goes"))
			add("m", i18n.T("moves"))
			if inFolder > 0 {
				add("u", i18n.T("undoes the folder that it is in"))
			}
			add("R", i18n.T("puts it back as it was"))
			add("x", i18n.T("takes it off"))
		}
		add("W", i18n.T("puts all of it in one folder"))
	}
	if m.selLayoutReturnModal != ModalNone { // it goes back to the window that asked for it
		return out
	}
	add("L", i18n.T("goes back to the list"))
	if len(targets) > 0 {
		add("d", i18n.T("downloads"))
		add("s", i18n.T("sends"))
		add("w", i18n.T("saves in a list"))
		add("v", i18n.T("gets only the covers"))
		add("z", i18n.T("adds up the size"))
	}
	return out
}

func replaceTargetSliceEntry(items []string, oldRaw, newRaw string) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		if it == oldRaw {
			if newRaw != "" {
				out = append(out, newRaw)
			}
			continue
		}
		out = append(out, it)
	}
	return out
}

func removeTargetSliceEntry(items []string, rmRaw string) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		if it != rmRaw {
			out = append(out, it)
		}
	}
	return out
}
