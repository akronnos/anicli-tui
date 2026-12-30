package tui

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

type localDirEntry struct {
	Name  string
	Path  string
	IsDir bool
	Size  int64
}

func newLocalAddInput() textinput.Model {
	in := textinput.New()
	in.CharLimit = 512
	in.Prompt = "" // labelled by the pane
	return in
}

func (m *Model) defaultLocalStartDir() string {
	candidates := []string{strings.TrimSpace(m.settings.DownloadDir)}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, home)
	}
	if cwd, err := os.Getwd(); err == nil && cwd != "" {
		candidates = append(candidates, cwd)
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		expanded := paths.ExpandLocalPath(c)
		if st, err := os.Stat(expanded); err == nil && st.IsDir() {
			return expanded
		}
	}
	return "/"
}

func (m *Model) ensureLocalLoaded() {
	if m.localLoaded && m.localDir != "" {
		return
	}
	m.loadLocalDir(m.defaultLocalStartDir(), "")
}

// reloadLocal reads the folder in view again. The cursor stays on what it is
// on, and that where it is on the screen.
func (m *Model) reloadLocal() {
	name, cur, off := "", m.localCur, m.localOff
	if cur < len(m.localVis) {
		name = m.localVis[cur].Name
	}
	m.loadLocalDir(m.localDir, name)
	if m.localCur >= len(m.localVis) || m.localVis[m.localCur].Name != name { // it is gone
		m.localCur = max(0, min(cur, len(m.localVis)-1))
	}
	m.localOff = max(0, off+m.localCur-cur)
}

// relistLocal does that once a transfer ended, which may have put something
// there.
func (m *Model) relistLocal() {
	if m.tab == TabLocal && m.localLoaded && m.localJobs != m.jobsFinished.Load() {
		m.reloadLocal()
	}
}

func (m *Model) loadLocalDir(dir, focusName string) {
	if n := m.jobsFinished.Load(); n != m.localJobs {
		m.localJobs = n
		m.localCovers++
	}
	expanded := paths.ExpandLocalPath(dir)
	if expanded == "" {
		expanded = m.defaultLocalStartDir()
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		m.localErr = err.Error()
		m.localLoaded = true
		return
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		m.localErr = err.Error()
		m.localLoaded = true
		return
	}

	m.localErr = ""
	m.localDir = abs
	m.localLoaded = true

	out := make([]localDirEntry, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		isDir := e.IsDir()
		var sz int64
		if info, ierr := e.Info(); ierr == nil {
			sz = info.Size()
			if e.Type()&os.ModeSymlink != 0 {
				if targetSt, serr := os.Stat(filepath.Join(abs, name)); serr == nil {
					isDir = targetSt.IsDir()
					sz = targetSt.Size()
				}
			}
		}
		out = append(out, localDirEntry{
			Name:  name,
			Path:  filepath.Join(abs, name),
			IsDir: isDir,
			Size:  sz,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return paths.NaturalCompare(out[i].Name, out[j].Name) < 0
	})
	m.localAll = out
	m.localCur = 0
	m.localOff = 0
	m.filterLocalEntries()
	if focusName != "" {
		for i, it := range m.localVis {
			if it.Name == focusName {
				m.localCur = i
				break
			}
		}
	}
}

func (m *Model) filterLocalEntries() {
	q := strings.TrimSpace(m.localFilter)
	if q == "" {
		m.localVis = m.localAll
	} else {
		var out []localDirEntry
		for _, e := range m.localAll {
			if catalog.Matches(e.Name, q) {
				out = append(out, e)
			}
		}
		m.localVis = out
	}
	if m.localCur >= len(m.localVis) {
		m.localCur = max(0, len(m.localVis)-1)
	}
}

func (m *Model) activeLocalTargets() []string {
	if len(m.selected) > 0 {
		return m.selectedList()
	}
	if len(m.localVis) > 0 && m.localCur < len(m.localVis) {
		return []string{paths.FormatLocalTarget(m.localVis[m.localCur].Path)}
	}
	return nil
}

func (m *Model) openLocalLocation(localPath string, enterIfDir bool) tea.Cmd {
	expanded := paths.ExpandLocalPath(localPath)
	if expanded == "" {
		return nil
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		m.setToast(err.Error(), true)
		return nil
	}
	m.modal = ModalNone
	m.tab = TabLocal
	m.localFilter = ""
	m.filterInput.SetValue("")
	m.filterActive = false
	m.filterInput.Blur()
	if enterIfDir {
		if st, serr := os.Stat(abs); serr == nil && st.IsDir() {
			m.loadLocalDir(abs, "")
			return nil
		}
	}
	parent := filepath.Dir(abs)
	leaf := filepath.Base(abs)
	m.loadLocalDir(parent, leaf)
	m.setToast(i18n.F("Opened: %s", leaf), false)
	return nil
}

func (m *Model) handleLocalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	if m.localActionMode != "" {
		switch key {
		case "esc":
			m.localActionMode = ""
			m.localActionCtx = ""
			m.localAddIn.Blur()
			m.localAddIn.SetValue("")
			m.localAddIn.Placeholder = i18n.T("E.g. ~/Videos/Re-Zero or /path/ep.mkv")
			return m, nil
		case "enter":
			mode := m.localActionMode
			oldPath := m.localActionCtx
			rawVal := strings.TrimSpace(m.localAddIn.Value())
			m.localActionMode = ""
			m.localActionCtx = ""
			m.localAddIn.Blur()
			m.localAddIn.SetValue("")
			m.localAddIn.Placeholder = i18n.T("E.g. ~/Videos/Re-Zero or /path/ep.mkv")
			if rawVal == "" {
				return m, nil
			}
			switch mode {
			case "mkdir":
				cleanRel := paths.CleanDestOverride(rawVal)
				if cleanRel == "" || m.localDir == "" {
					return m, nil
				}
				targetDir := filepath.Join(m.localDir, filepath.FromSlash(cleanRel))
				if err := os.MkdirAll(targetDir, 0o755); err != nil {
					m.setToast(i18n.F("Couldn't create the folder: %s", err), true)
					return m, nil
				}
				topChild := strings.Split(cleanRel, "/")[0]
				m.loadLocalDir(m.localDir, topChild)
				m.setToast(i18n.F("Folder created: %s", cleanRel), false)
			case "rename":
				if oldPath == "" {
					return m, nil
				}
				cleanNew := paths.SafeName(strings.TrimSpace(rawVal))
				if cleanNew == "" {
					return m, nil
				}
				dst := filepath.Join(filepath.Dir(oldPath), cleanNew)
				if dst != oldPath {
					if there, err := os.Lstat(dst); err == nil { // os.Rename would replace it, for good
						if old, err := os.Lstat(oldPath); err != nil || !os.SameFile(old, there) { // or else only the capitals change
							m.setToast(i18n.F("Couldn't rename: %s", i18n.Errorf("%s exists already: choose another name", cleanNew)), true)
							return m, nil
						}
					}
					if err := os.Rename(oldPath, dst); err != nil {
						m.setToast(i18n.F("Couldn't rename: %s", err), true)
						return m, nil
					}
					if oldKey := paths.FormatLocalTarget(oldPath); m.selected[oldKey] {
						delete(m.selected, oldKey)
						m.selected[paths.FormatLocalTarget(dst)] = true
					}
					m.loadLocalDir(m.localDir, cleanNew)
					m.setToast(i18n.F("Renamed to: %s", cleanNew), false)
				}
			}
			return m, nil
		default:
			var cmd tea.Cmd
			m.localAddIn, cmd = m.localAddIn.Update(msg)
			return m, cmd
		}
	}

	if m.localAddMode {
		switch key {
		case "esc":
			m.localAddMode = false
			m.localAddIn.Blur()
			m.localAddIn.SetValue("")
			return m, nil
		case "enter":
			raw := paths.ExpandLocalPath(m.localAddIn.Value())
			m.localAddMode = false
			m.localAddIn.Blur()
			m.localAddIn.SetValue("")
			if raw != "" {
				abs, err := filepath.Abs(raw)
				if err != nil {
					m.setToast(err.Error(), true)
					return m, nil
				}
				if _, err := os.Stat(abs); err != nil {
					m.setToast(i18n.F("Not found: %s", abs), true)
					return m, nil
				}
				if m.selected == nil {
					m.selected = make(map[string]bool)
				}
				m.selected[paths.FormatLocalTarget(abs)] = true
				m.setToast(i18n.F("Added to the selection: %s", filepath.Base(abs)), false)
			}
			return m, nil
		default:
			var cmd tea.Cmd
			m.localAddIn, cmd = m.localAddIn.Update(msg)
			return m, cmd
		}
	}

	switch key {
	case "up", "k":
		if m.localCur > 0 {
			m.localCur--
		}
	case "down", "j":
		if m.localCur+1 < len(m.localVis) {
			m.localCur++
		}
	case "pgup":
		m.localCur = max(0, m.localCur-10)
	case "pgdown":
		m.localCur = min(max(0, len(m.localVis)-1), m.localCur+10)
	case "g":
		m.localCur = 0
	case "G":
		m.localCur = max(0, len(m.localVis)-1)
	case "enter", "l", "right":
		if len(m.localVis) > 0 && m.localCur < len(m.localVis) {
			e := m.localVis[m.localCur]
			if e.IsDir {
				m.localFilter = ""
				m.filterInput.SetValue("")
				m.loadLocalDir(e.Path, "")
			} else {
				m.toggleSelected(paths.FormatLocalTarget(e.Path))
			}
		}
	case "backspace", "h", "left":
		if m.localDir != "" {
			parent := filepath.Dir(m.localDir)
			if parent != "" && parent != m.localDir {
				exited := filepath.Base(m.localDir)
				m.localFilter = ""
				m.filterInput.SetValue("")
				m.loadLocalDir(parent, exited)
			}
		}
	case "~":
		m.localFilter = ""
		m.filterInput.SetValue("")
		m.loadLocalDir(m.defaultLocalStartDir(), "")
	case "u", "r":
		m.localCovers++
		m.reloadLocal()
	case "f":
		m.filterActive = true
		m.filterInput.Placeholder = i18n.T("Filter local files...")
		m.filterInput.SetValue(m.localFilter)
		m.filterInput.Focus()
	case "esc":
		if m.localFilter != "" {
			m.localFilter = ""
			m.filterInput.SetValue("")
			m.filterLocalEntries()
		}
	case " ":
		if len(m.localVis) > 0 && m.localCur < len(m.localVis) {
			m.toggleSelected(paths.FormatLocalTarget(m.localVis[m.localCur].Path))
			if m.localCur+1 < len(m.localVis) {
				m.localCur++
			}
		}
	case "a":
		if m.selected == nil {
			m.selected = make(map[string]bool)
		}
		for _, e := range m.localVis {
			m.selected[paths.FormatLocalTarget(e.Path)] = true
		}
		m.setToast(i18n.F("%d item(s) selected", len(m.selected)), false)
	case "c":
		m.clearSelection()
		m.setToast(i18n.T("Selection cleared"), false)
	case "+":
		m.localAddMode = true
		m.localAddIn.Placeholder = i18n.T("E.g. ~/Videos/Re-Zero or /path/ep.mkv")
		m.localAddIn.SetValue("")
		m.localAddIn.Focus()
	case "n":
		if m.localDir != "" {
			m.localActionMode = "mkdir"
			m.localActionCtx = m.localDir
			m.localAddIn.Placeholder = i18n.T("Name of the new folder (e.g. Extras)")
			m.localAddIn.SetValue("")
			m.localAddIn.Focus()
		}
	case "R":
		if len(m.localVis) > 0 && m.localCur < len(m.localVis) {
			e := m.localVis[m.localCur]
			m.localActionMode = "rename"
			m.localActionCtx = e.Path
			m.localAddIn.Placeholder = i18n.T("New name")
			m.localAddIn.SetValue(e.Name)
			m.localAddIn.CursorEnd()
			m.localAddIn.Focus()
		}
	case "i":
		if len(m.localVis) > 0 && m.localCur < len(m.localVis) {
			return m, m.openInspectModal(paths.FormatLocalTarget(m.localVis[m.localCur].Path))
		}
	case "z":
		targets := m.activeLocalTargets()
		if len(targets) > 0 {
			return m, m.openSizeModal(targets)
		}
	case "U":
		targets := m.activeLocalTargets()
		if len(targets) > 0 {
			cmd, _ := m.dispatchTargetAction("s", targets, true, len(m.selected) > 0)
			return m, cmd
		}
	case "x", "delete":
		return m, m.deleteFromLocal()
	case "P":
		return m, m.playFromLocal()
	case "b":
		m.watchedFromLocal()
	case "d", "s", "v", "w":
		targets := m.activeLocalTargets()
		if len(targets) > 0 {
			cmd, _ := m.dispatchTargetAction(key, targets, true, len(m.selected) > 0)
			return m, cmd
		}
	}
	return m, nil
}

func (m *Model) viewLocalList(w, h int) string {
	m.ensureLocalLoaded()

	topLines := []string{""}
	curLabel := nonEmptyStr(m.localDir, "/")
	detail := nItens(len(m.localVis))
	title := truncLeft(curLabel, max(10, w-ansi.StringWidth(detail)-6))

	switch {
	case m.localActionMode == "mkdir":
		m.localAddIn.Width = max(8, w-14)
		topLines = append(topLines, " "+styleAccent.Render(i18n.T("New folder "))+inputView(m.localAddIn))
	case m.localActionMode == "rename":
		m.localAddIn.Width = max(8, w-12)
		topLines = append(topLines, " "+styleAccent.Render(i18n.T("Rename "))+inputView(m.localAddIn))
	case m.localAddMode:
		m.localAddIn.Width = max(8, w-12)
		topLines = append(topLines, " "+styleAccent.Render(i18n.T("Path "))+inputView(m.localAddIn))
	default:
		if fl, ok := m.filterLine(w, m.filterActive && m.tab == TabLocal, m.localFilter); ok {
			topLines = append(topLines, fl)
		}
	}

	previewBlock, previewH := m.focusedPreviewBlock(w, h, len(topLines), func() (string, string, string) {
		if len(m.localVis) == 0 || m.localCur >= len(m.localVis) {
			return "", "", ""
		}
		e := m.localVis[m.localCur]
		tag := i18n.T("LOCAL FOLDER")
		if !e.IsDir {
			tag = m.seenTag(player.LocalFile(e.Path, e.Size), transfer.FormatBytes(e.Size))
		}
		return e.Name, tag, e.Path
	})

	availH := max(2, h-len(topLines)-previewH)
	rowH := 1
	if m.isNarrow() {
		rowH = 2
	}
	visibleRows := max(1, availH/rowH)
	if m.localCur < m.localOff {
		m.localCur = max(0, m.localCur)
		m.localOff = m.localCur
	}
	if m.localCur >= m.localOff+visibleRows {
		m.localOff = m.localCur - visibleRows + 1
	}
	if maxOff := max(0, len(m.localVis)-visibleRows); m.localOff > maxOff {
		m.localOff = maxOff
	}
	topLines[0] = m.paneHeader(w, title, detail, false, scrollBadge(m.localOff, visibleRows, len(m.localVis)))

	var lb listBuf
	switch {
	case m.localErr != "":
		lb.text("")
		lb.note(styleRed, glyphErr+" "+m.localErr, w)
		lb.text("")
		lb.note(styleDim, i18n.T("u list again · ~ home · Bksp up"), w)
	case len(m.localVis) == 0:
		lb.text("", " "+styleMuted.Render(i18n.T("Empty directory.")))
	default:
		end := min(len(m.localVis), m.localOff+visibleRows)
		for i := m.localOff; i < end; i++ {
			e := m.localVis[i]
			checked := m.selected[paths.FormatLocalTarget(e.Path)]
			focused := i == m.localCur
			meta, icon := "", glyphDir
			if !e.IsDir {
				meta, icon = transfer.FormatBytes(e.Size), m.fileIcon(player.LocalFile(e.Path, e.Size))
			}
			lb.add(i, renderListItem(w, m.isNarrow(), focused, checked, icon, e.Name, meta)...)
		}
	}
	m.recordList(len(topLines), w, availH, &lb)
	return composePane(w, h, topLines, lb.lines, previewBlock)
}
