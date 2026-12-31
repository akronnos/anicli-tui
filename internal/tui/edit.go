package tui

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

// editState is what is being changed inside the container whose files are on
// screen: m moves and renames, x deletes, Z undoes.
type editState struct {
	typing bool // where to move from, in place of the list of files
	in     textinput.Model
	from   []string // files and folders
	files  int      // that they are
	sugg   []string
	at     int // the suggestion in the field, -1 for none
	err    string

	busy string // the container that is being changed, one at a time

	counted        *archive.ArchiveIndex // whose files these are, and the tag they were looked for by
	countedTag     string
	merged, dotted int                   // the files merged with the user's tag, and those of them named with dots
	naming         *archive.ArchiveIndex // whose merged files are being read for their names
	stopNaming     context.CancelFunc
	names          *msgRightNames // what came of it while another window was open
}

type msgEdited struct {
	target, name string
	done         *archive.Edited
	focus        string // the name that something got
	says         string // in place of what was moved and deleted
	undo         bool
	err          error
}

// msgRightNames is what the merged files of idx should be called.
type msgRightNames struct {
	idx   *archive.ArchiveIndex
	names *mux.RightNames
	err   error
}

func newEditInput() textinput.Model {
	in := textinput.New()
	in.Prompt = ""
	return in
}

// canEdit tells whether what is inside the container on screen can be changed.
func (m *Model) canEdit() bool {
	return m.peekOf == peekContainer && m.peekIndex != nil && !m.peekNeedPass && !m.peekLoading && m.peekErr == ""
}

// editing is canEdit, and says why not while something is being changed.
func (m *Model) editing() bool {
	if m.canEdit() && m.edit.busy != "" {
		m.setToast(i18n.T("The last change is still being saved: try again in a moment"), true)
		return false
	}
	return m.canEdit()
}

// peekChosen is what is marked in the container, or else what is in focus. A
// folder that is marked whole goes as one, unless it is the one on screen.
func (m *Model) peekChosen() (out []string) {
	marked, _ := m.peekSelectedPathsAndBytes()
	if len(marked) == 0 {
		if row, ok := m.focusedPeekRow(); ok {
			return []string{row.Path}
		}
		return nil
	}
	whole := make(map[string]bool)
	is := func(dir string) bool {
		all, known := whole[dir]
		if !known {
			sel, total := m.peekDirState(dir)
			all = sel == total
			whole[dir] = all
		}
		return all
	}
	here := strings.Trim(m.peekCurDir, "/") + "/"
	for _, p := range marked {
		unit := p
		for d := path.Dir(p); d != "." && !strings.HasPrefix(here, d+"/") && is(d); d = path.Dir(d) {
			unit = d
		}
		if !slices.Contains(out, unit) {
			out = append(out, unit)
		}
	}
	return out
}

// --- Moving ---

// openPeekMove asks where to move what is marked, or in focus. A single one can
// get another name too.
func (m *Model) openPeekMove() {
	if !m.editing() {
		return
	}
	from := m.peekChosen()
	if len(from) == 0 {
		return
	}
	s := &m.edit
	s.typing, s.from, s.files, s.at, s.err = true, from, 0, -1, ""
	for _, p := range from {
		s.files += max(1, m.peekFilesIn(p))
	}
	first := from[0]
	value := first
	if len(from) > 1 {
		value = strings.TrimPrefix(path.Dir(first)+"/", "./")
	}
	s.sugg = m.peekFolders(from)
	s.in.SetValue(value)
	s.in.CursorEnd()
	s.in.Focus()
	m.modalScroll = 0
}

// peekFilesIn is how many files are in a folder of the container.
func (m *Model) peekFilesIn(dir string) int {
	_, n := m.peekDirState(dir)
	return n
}

// peekFolders are the places where from can go: the folders of the container, but
// for the one that all of them are in. A single one gets its path in each.
func (m *Model) peekFolders(from []string) (out []string) {
	seen := map[string]bool{}
	add := func(dir string) {
		for ; dir != "." && dir != "" && !seen[dir]; dir = path.Dir(dir) {
			seen[dir] = true
			out = append(out, dir)
		}
	}
	for _, e := range m.peekIndex.Entries {
		p := strings.Trim(e.Path, "/")
		if !e.IsDir {
			p = path.Dir(p)
		}
		add(p)
	}
	out = slices.DeleteFunc(out, func(dir string) bool {
		elsewhere := slices.ContainsFunc(from, func(p string) bool { return path.Dir(p) != dir })
		return !elsewhere || slices.ContainsFunc(from, func(p string) bool { return dir == p || strings.HasPrefix(dir, p+"/") })
	})
	slices.SortFunc(out, paths.NaturalCompare)
	for i := range out {
		if out[i] += "/"; len(from) == 1 {
			out[i] += path.Base(from[0])
		}
	}
	return out
}

func (m *Model) stopEditTyping() {
	m.edit.typing = false
	m.edit.in.Blur()
}

func (m *Model) pickEditFolder(i int) {
	s := &m.edit
	s.at, s.err = i, ""
	s.in.SetValue(s.sugg[i])
	s.in.CursorEnd()
}

func (m *Model) handleEditKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := &m.edit
	n := len(s.sugg)
	switch msg.String() {
	case "esc":
		m.stopEditTyping()
	case "tab", "down":
		if n > 0 {
			m.pickEditFolder((s.at + 1) % n) // the first one after none
		}
	case "shift+tab", "up":
		if n > 0 {
			m.pickEditFolder((max(0, s.at) - 1 + n) % n)
		}
	case "enter":
		to := strings.TrimSpace(s.in.Value())
		if len(s.from) > 1 && to != "" {
			to = strings.TrimRight(to, "/") + "/"
		}
		var e archive.Edit
		for _, p := range s.from {
			e.Move = append(e.Move, archive.MoveTo{From: p, To: to})
		}
		plan, err := m.peekIndex.Plan(e)
		if err != nil {
			s.err = err.Error()
			return m, nil
		}
		m.stopEditTyping()
		focus := ""
		if len(plan.Moved) > 0 {
			focus = path.Base(plan.Moved[0].To)
		}
		return m, m.changeContainer(e, focus, "")
	default:
		var cmd tea.Cmd
		s.in, cmd = s.in.Update(msg)
		s.err = ""
		if s.at >= 0 && s.in.Value() != s.sugg[s.at] {
			s.at = -1
		}
		return m, cmd
	}
	return m, nil
}

// --- Deleting and undoing ---

// insideLines name up to a few of ms, as they are seen from the folder on screen.
func (m *Model) insideLines(ms []archive.Moved, say func(name, to string) string) (out []string) {
	const most = 6
	here := strings.Trim(m.peekCurDir, "/") + "/"
	short := func(p string) string { return strings.TrimPrefix(p, here) }
	for i, one := range ms {
		if i == most-1 && len(ms) > most {
			return append(out, i18n.F("  and %d more", len(ms)-i))
		}
		name, to := short(one.From), short(one.To)
		if !one.Dir && path.Base(one.From) == path.Base(one.To) { // the name, that may be long, once
			if to = strings.TrimSuffix(to, path.Base(to)); to == "" {
				to = path.Dir(one.To) + "/"
			}
		}
		if one.Dir {
			name, to = name+"/", to+"/"
			if one.Files > 0 {
				name += fmt.Sprintf(" (%s)", nFiles(one.Files))
			}
		}
		out = append(out, "• "+say(name, to))
	}
	return out
}

func nFiles(n int) string { return i18n.N(n, "file", "files") }

func (m *Model) deleteInPeek() {
	if !m.editing() {
		return
	}
	chosen := m.peekChosen()
	if len(chosen) == 0 {
		return
	}
	e := archive.Edit{Delete: chosen}
	plan, err := m.peekIndex.Plan(e)
	if err != nil {
		m.setToast(err.Error(), true)
		return
	}
	target := m.peekTarget
	busy, notes := m.useOf(m.openInLibrary(), func(t paths.ParsedTarget) bool {
		if t.Kind != paths.TargetRemotePartial || t.RemoteArchive != target {
			return false
		}
		return t.InnerPath == "" || len(archive.FilterEntries(plan.Gone, []string{t.InnerPath})) > 0
	})
	if busy != nil {
		m.setToast(i18n.F("Can't delete that: %s", busy), true)
		return
	}
	lines := m.insideLines(plan.Deleted, func(name, _ string) string { return name })
	files, size := archive.Sum(plan.Deleted)
	title := i18n.T("Delete the empty folder?")
	if files > 0 {
		title = i18n.F("Delete %s?", nFiles(files))
		lines = append(lines, "")
		if says, _ := backup.Inside(m.peekIndex, plan.Gone); says != "" {
			lines = append(lines, says)
		}
	}
	lines = append(lines, notes...)
	if files > 0 {
		lines = append(lines, i18n.F("Z undoes it until you join the container (J), which is what frees the %s.", transfer.FormatBytes(size)))
	}
	m.openConfirm(confirmState{
		title: title, lines: lines, yesLabel: i18n.T("Delete"), danger: true,
		onYes: func() tea.Cmd { return m.changeContainer(e, "", "") },
	})
}

func (m *Model) undoInPeek() {
	if !m.editing() {
		return
	}
	e := archive.Edit{Undo: true}
	plan, err := m.peekIndex.Plan(e)
	if err != nil {
		m.setToast(err.Error(), true)
		return
	}
	lines := m.insideLines(plan.Moved, func(name, to string) string { return i18n.F("%s goes back to %s", name, to) })
	var back []archive.Moved
	for _, f := range plan.Back {
		back = append(back, archive.Moved{From: f.Path})
	}
	lines = append(lines, m.insideLines(back, func(name, _ string) string { return i18n.F("%s comes back", name) })...)
	if len(lines) == 0 {
		lines = []string{i18n.T("Only folders change.")}
	}
	m.openConfirm(confirmState{
		title: i18n.T("Undo the last change?"), lines: lines, yesLabel: i18n.T("Undo"),
		onYes: func() tea.Cmd { return m.changeContainer(e, "", "") },
	})
}

// --- Right names ---

// countMerged looks, by their names, for merged files in the container that is open. It
// is asked for at each folder, and only looks once.
func (m *Model) countMerged() {
	s, tag := &m.edit, m.settings.MuxTag
	switch {
	case m.peekIndex == nil || m.peekOf != peekContainer:
		s.counted, s.merged, s.dotted = nil, 0, 0
	case s.counted != m.peekIndex || s.countedTag != tag:
		s.counted, s.countedTag = m.peekIndex, tag
		s.merged, s.dotted, _ = mux.Merged(m.peekIndex, tag)
	}
}

// findRightNames reads what audio the merged files of the container have, for the names
// that they would get today.
func (m *Model) findRightNames() tea.Cmd {
	if !m.editing() || m.edit.naming == m.peekIndex {
		return nil
	}
	if m.edit.names != nil && m.edit.names.idx == m.peekIndex {
		m.askRightNames(m.edit.names.names)
		return nil
	}
	idx, tag := m.peekIndex, m.settings.MuxTag
	if _, _, err := mux.Merged(idx, tag); err != nil {
		m.setToast(err.Error(), true)
		return nil
	}
	m.stopRightNames()
	var ctx context.Context
	ctx, m.edit.stopNaming = context.WithCancel(m.ctx)
	m.edit.naming = idx
	opts := archive.RemoteInspectOptions{
		Password: m.effectiveRemotePassword(""), FFprobeBin: m.settings.FFmpegBin, RcloneBin: m.settings.RcloneBin, RcloneFlags: slices.Clone(m.settings.RcloneFlags),
	}
	return func() tea.Msg {
		names, err := mux.FindRightNames(ctx, idx, tag, opts)
		return msgRightNames{idx, names, err}
	}
}

func (m *Model) stopRightNames() {
	if m.edit.stopNaming != nil {
		m.edit.stopNaming()
	}
	m.edit.naming, m.edit.names, m.edit.stopNaming = nil, nil, nil
}

func (m *Model) handleRightNames(msg msgRightNames) {
	if msg.idx != m.edit.naming {
		return // stopped
	}
	m.stopRightNames()
	switch {
	case m.modal == ModalNone || m.peekIndex != msg.idx: // the user went on to something else
	case msg.err != nil:
		m.setToast(msg.err.Error(), true)
	case m.modal != ModalRemotePeek || m.more.open || m.edit.typing || m.peekFilterMode: // no question comes between
		m.edit.names = &msg
		m.setToast(i18n.T("The new names are ready: N shows them"), false)
	default:
		m.askRightNames(msg.names)
	}
}

// askRightNames shows what would be renamed in the container on screen, and asks.
func (m *Model) askRightNames(names *mux.RightNames) {
	switch {
	case len(names.List) == 0 && len(names.Taken) == 0:
		m.setToast(i18n.T("The names of the merged files are right already"), false)
		return
	case len(names.List) == 0:
		m.setToast(i18n.F("%s stays, as something else there has its new name", path.Base(names.Taken[0])), true)
		return
	}
	e, focus := names.Edit(), ""
	if row, ok := m.focusedPeekRow(); ok {
		for _, it := range names.List {
			if it.Path == row.Path {
				focus = it.To
			}
		}
	}
	title := i18n.F("Give %s new names?", nFiles(names.Files))
	if names.Files == 0 {
		title = i18n.T("Give the folder of a merge a new name?")
	}
	m.openConfirm(confirmState{
		title: title, lines: nameLines(names), yesLabel: i18n.T("Rename"),
		onYes: func() tea.Cmd {
			return m.changeContainer(e, focus, i18n.F("the names in %s are right now", m.peekName))
		},
	})
}

var reNumber = regexp.MustCompile(`\d+`)

// nameLines show what is renamed: the folders, and of the files in each some that aren't
// like each other.
func nameLines(names *mux.RightNames) (lines []string) {
	const most = 3
	add := func(from, to string) {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, "• "+from, "→ "+to)
	}
	more := 0
	seen := make(map[string]bool)
	rest := func() {
		if more > 0 {
			lines = append(lines, i18n.F("  and %d more", more))
		}
		more = 0
		clear(seen)
	}
	in := ""
	for _, it := range names.List {
		if dir := path.Dir(it.Path); dir != in || it.Folder {
			rest()
			in = dir
		}
		name := path.Base(it.Path)
		if it.Folder {
			add(name+"/", it.To+"/")
			continue
		}
		// Episodes that get the same change only differ in their numbers.
		like := reNumber.ReplaceAllString(mux.WithoutCRC(name)+"/"+mux.WithoutCRC(it.To), "0")
		if seen[like] || len(seen) == most {
			more++
			continue
		}
		seen[like] = true
		add(name, it.To)
	}
	rest()
	for i, p := range names.Taken {
		if i == 0 {
			lines = append(lines, "")
		}
		if i == most {
			lines = append(lines, i18n.F("  and %d more", len(names.Taken)-most))
			break
		}
		lines = append(lines, i18n.F("⚠ %s stays, as something else there has its new name", path.Base(p)))
	}
	return append(lines, "", i18n.T("Nothing is sent again, and Z undoes it until you join the container (J)."))
}

// changeContainer does e to the container on screen. It says what was moved and deleted
// if says is "".
func (m *Model) changeContainer(e archive.Edit, focus, says string) tea.Cmd {
	if !m.editing() { // it was asked before something else was begun
		return nil
	}
	ctx, idx, name := m.ctx, m.peekIndex, m.peekName
	opts := archive.EditOptions{DeleteOptions: queue.DeleteOptions(m.settings, false), Password: m.effectiveRemotePassword("")}
	m.edit.busy = m.peekTarget
	m.deleting++
	msg := msgEdited{target: m.peekTarget, name: name, focus: focus, says: says, undo: e.Undo}
	return func() tea.Msg {
		msg.done, msg.err = archive.EditContainer(ctx, idx, e, opts)
		return msg
	}
}

func (m *Model) handleEdited(msg msgEdited) {
	m.deleting--
	m.edit.busy = ""
	if msg.err != nil {
		m.setToast(msg.err.Error(), true)
		return
	}
	idx := msg.done.Index
	says := cmp.Or(msg.says, msg.done.Says(msg.name))
	if !msg.undo {
		says += i18n.T(" · Z undoes it")
	}
	m.setToast(says, false)
	if m.peekCache == nil {
		m.peekCache = make(map[string]*archive.ArchiveIndex)
	}
	m.peekCache[msg.target] = idx
	for t := range m.selected {
		pt := paths.ParseTarget(t)
		if pt.Kind != paths.TargetRemotePartial || pt.RemoteArchive != msg.target || pt.InnerPath == "" {
			continue
		}
		if to := msg.done.Paths[pt.InnerPath]; to != "" {
			delete(m.selected, t)
			m.selected[applyTargetDestOverride(paths.FormatRemotePartialTarget(msg.target, to), pt.DestOverride)] = true
		} else if len(archive.FilterEntries(idx.Entries, []string{pt.InnerPath})) == 0 {
			delete(m.selected, t)
		}
	}
	m.remoteLists.forget()
	m.uploadsDone.Add(1) // has the backup read again, and the folder on screen listed
	if m.peekTarget != msg.target || m.peekOf != peekContainer || m.peekIndex == nil {
		return
	}
	m.peekIndex = idx
	m.peekSelected = make(map[string]bool)
	m.followPeekDir(msg.done.Paths)
	m.peekPendingFocus = msg.focus
	m.rebuildPeekRows()
}

// followPeekDir has the folder on screen stay there: it may have another name now,
// or be gone.
func (m *Model) followPeekDir(moved map[string]string) {
	there := func(dir string) bool {
		return dir == "" || slices.ContainsFunc(m.peekIndex.Entries, func(e crypto.TarEntryMeta) bool {
			return strings.HasPrefix(e.Path, dir+"/") || e.IsDir && e.Path == dir
		})
	}
	dir := strings.Trim(m.peekCurDir, "/")
	if there(dir) {
		return
	}
	for from, to := range moved {
		if rest, in := strings.CutPrefix(from, dir+"/"); in && strings.HasSuffix(to, "/"+rest) {
			m.peekCurDir = strings.TrimSuffix(to, "/"+rest)
			return
		}
	}
	for !there(dir) {
		if dir = path.Dir(dir); dir == "." {
			dir = ""
		}
	}
	m.peekCurDir = dir
}

// --- Drawing ---

// editLines tell what was changed in the container, below what it has.
func (m *Model) editLines(innerW int) (out []string) {
	if m.edit.busy != "" && m.edit.busy == m.peekTarget && m.peekOf == peekContainer {
		return wrapped(styleAmber, i18n.T("Saving the change…"), innerW, 2)
	}
	if m.edit.naming != nil && m.edit.naming == m.peekIndex {
		return wrapped(styleAmber, i18n.F("Reading the audio of the merged files (%d)…", m.edit.merged), innerW, 2)
	}
	n := m.peekIndex.Changes()
	if n == 0 {
		return m.namesLines(innerW)
	}
	says := i18n.F("%s: Z undoes the last", i18n.N(n, "change", "changes"))
	if free := m.peekIndex.Unused(); free > 0 {
		says += i18n.F(" · J frees %s", transfer.FormatBytes(free))
	}
	return append(wrapped(styleMuted, says, innerW, 3), m.namesLines(innerW)...)
}

// namesLines offer to rename what was merged by earlier versions, where there is room for
// it above the list.
func (m *Model) namesLines(innerW int) []string {
	if m.edit.dotted == 0 || m.height < 30 || !m.canEdit() {
		return nil
	}
	return wrapped(styleMuted, i18n.F("%d merged file(s) named as earlier versions did: N renames them", m.edit.dotted), innerW, 2)
}

func (m *Model) viewPeekMove(w, h, boxW, innerW int) string {
	s := &m.edit
	what, label := s.from[0], i18n.T("New path:")
	if len(s.from) > 1 {
		what, label = i18n.F("%d items (%s)", len(s.from), nFiles(s.files)), i18n.T("To the folder:")
	}
	var lines []string
	for _, l := range capLines(wrapName(i18n.F("Move %s", what), innerW), 4, innerW) {
		lines = append(lines, styleCyan.Render(l))
	}
	lines = append(lines, dividerLine(innerW), styleAccent.Render(label))
	s.in.Width = max(10, innerW-4)
	lines = append(lines, inputView(s.in))
	focus := len(lines) - 1
	switch value := strings.TrimSpace(s.in.Value()); {
	case s.err != "":
		lines = append(lines, wrapped(styleRed, s.err, innerW, 4)...)
	case s.at < 0 && value != s.from[0]: // more of it than fits in the field
		for _, l := range wrapName(value, max(10, innerW-2)) {
			lines = append(lines, styleCyan.Render("  "+l))
		}
	}
	if n := len(s.sugg); n > 0 {
		lines = append(lines, styleDim.Render(i18n.F("Folders there (Tab/↑↓ · %d):", n)))
		rowW := max(10, innerW-2)
		dirs, looks := make([]string, n), make(map[string]int) // without the name, which is the same in all of them
		for i, to := range s.sugg {
			dirs[i] = to[:strings.LastIndex(to, "/")+1]
			looks[truncLeft(dirs[i], rowW)]++
		}
		for i, dir := range dirs {
			row := truncLeft(dir, rowW)
			if i != s.at && looks[row] == 1 {
				lines = append(lines, tapRow(i, "enter")+"  "+styleMuted.Render(row))
				continue
			}
			for j, l := range wrapName(dir, rowW) { // whole, as it is in focus or looks like another one
				pointer, style := "  ", styleMuted
				if i == s.at {
					style, focus = styleRowFocused.Width(rowW), len(lines)
					if j == 0 {
						pointer = "▸ "
					}
				}
				lines = append(lines, tapRow(i, "enter")+styleAccent.Render(pointer)+style.Render(l))
			}
		}
	}
	hint := i18n.T("[Enter] Move · [Tab] Folder · [Esc] Back")
	if innerW < 46 {
		hint = i18n.T("Ent:Move Tab:Folder Esc:Back")
	}
	return m.renderScrollableModal(w, h, boxW, i18n.T("Move inside the container"), lines, hint, focus)
}
