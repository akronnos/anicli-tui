package tui

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
)

// What a tap does in a window is written into its lines, where they are made:
// tapRow at the start of a row that takes the focus, tapKey around what works as
// a button. These marks take no room, and go along when the lines are wrapped and
// scrolled. renderModalBox takes them out, and notes in frameInfo where they were.
//
// One tap puts the focus on a row, and two do what the row is for: what Enter does
// in a list, and in a form, where Enter starts the job, what Space does. One tap is
// enough for buttons, the names of sections, and the keys that the edge of the
// window tells of.

const (
	markStart = "\x1b[?7;" // of no use to terminals, and measured as nothing
	noRow     = -1
	// rowBack is the line that says which folder is open: one tap goes to the one
	// above, and a second doesn't go further.
	rowBack = -2
)

var reMark = regexp.MustCompile(`\x1b\[\?7;([012])((?:;-?\d+)*)z`)

func mark(kind int, of int, key string) string {
	var b strings.Builder
	b.WriteString(markStart + strconv.Itoa(kind) + ";" + strconv.Itoa(of))
	for _, c := range []byte(key) {
		b.WriteString(";" + strconv.Itoa(int(c)))
	}
	return b.String() + "z"
}

// tapRow begins row i of a window, which ends where the next one begins, or at
// rowsEnd. A second tap on it types key, if there is one.
func tapRow(i int, key string) string { return mark(0, i, key) }

// rowsEnd ends the rows: what follows it, on its line and below, is just text.
var rowsEnd = tapRow(noRow, "")

// tapKey makes text a button that types key.
func tapKey(key, text string) string {
	if key == "" || text == "" {
		return text
	}
	return mark(1, 0, key) + text + mark(2, 0, "")
}

// tapLine is what is on a line of a window.
type tapLine struct {
	row   int // or noRow, rowBack
	key   string
	zones []hitZone
}

// cutRow takes the mark of a row out of a line.
func cutRow(line string) (row, rest string) {
	if !strings.Contains(line, markStart) {
		return "", line
	}
	rest = reMark.ReplaceAllStringFunc(line, func(m string) string {
		if m[len(markStart)] != '0' {
			return m
		}
		row = m
		return ""
	})
	return row, rest
}

// readMarks takes the marks out of a line that begins at column x.
func readMarks(line string, x int) (string, tapLine) {
	is := tapLine{row: noRow}
	if !strings.Contains(line, markStart) {
		return line, is
	}
	var out strings.Builder
	at, open := 0, hitZone{x0: -1}
	for _, m := range reMark.FindAllStringSubmatchIndex(line, -1) {
		text := line[at:m[0]]
		out.WriteString(text)
		x += ansi.StringWidth(text)
		at = m[1]
		args := strings.Split(line[m[4]:m[5]], ";")[1:]
		var key []byte
		for _, a := range args[1:] {
			c, _ := strconv.Atoi(a)
			key = append(key, byte(c))
		}
		switch line[m[2]] {
		case '0':
			is.row, _ = strconv.Atoi(args[0])
			is.key = string(key)
		case '1':
			open = hitZone{x0: x, key: string(key)}
		case '2':
			// Of a button that goes on in the next line, both have a part.
			if open.x0 >= 0 && x > open.x0 {
				open.x1 = x
				is.zones = append(is.zones, open)
			}
			open.x0 = -1
		}
	}
	out.WriteString(line[at:])
	return out.String(), is
}

// tapWindow is what the open window has to tap, line by line from its upper
// border on, and where on the screen it is.
type tapWindow struct {
	x0, y0, w int
	lines     []tapLine
	keys      [][2]string // all that it has, and what each does
	more      bool        // they aren't all on the screen
}

func (t *tapWindow) hasRows() bool {
	for _, l := range t.lines {
		if l.row != noRow {
			return true
		}
	}
	return false
}

// keyOf is what a second tap on row i types.
func (t *tapWindow) keyOf(i int) string {
	for _, l := range t.lines {
		if l.row == i {
			return l.key
		}
	}
	return ""
}

func (l tapLine) zone(x int) (string, bool) {
	for _, z := range l.zones {
		if x >= z.x0 && x < z.x1 {
			return z.key, true
		}
	}
	return "", false
}

// --- The keys that a text tells of ---

type keyText struct{ text, key string }

// keyNamed is the key that the texts of the interface call name, or "".
func keyNamed(name string) string {
	switch name {
	case "Enter", "Ent", "↵":
		return "enter"
	case "Esc":
		return "esc"
	case "Tab":
		return "tab"
	case "Bksp":
		return "backspace"
	case "Spc", "␣":
		return " "
	case "↑":
		return "up"
	case "↓":
		return "down"
	case "←":
		return "left"
	case "→":
		return "right"
	}
	ctrl, ok := strings.CutPrefix(name, "Ctrl+")
	if !ok {
		ctrl, ok = strings.CutPrefix(name, "^")
	}
	switch {
	case ok && len(ctrl) == 1:
		return "ctrl+" + strings.ToLower(ctrl)
	case len(name) >= 3 && strings.HasPrefix(i18n.T("Space"), name): // or the start of it
		return " "
	case len(name) == 1 && name[0] > ' ' && name[0] < 0x7f:
		return name
	}
	return ""
}

// keysIn splits "y/Y:URL", "[Enter] Save" or "←→ Choose" into the keys and what
// goes with each. What they do, after them, goes with the first one; with the
// last one if they are arrows, and with none if there are more than two. It
// returns nil if the text doesn't begin with a key.
func keysIn(part string) []keyText {
	end := strings.IndexAny(part, " :")
	if end <= 0 {
		end = len(part)
	}
	head, does := part[:end], part[end:]
	before := ""
	if strings.HasPrefix(head, "[") && strings.HasSuffix(head, "]") {
		before, does, head = "[", "]"+does, head[1:len(head)-1]
	}

	names, sep := strings.Split(head, "/"), "/"
	arrows := head != "" && strings.Trim(head, "↑↓←→") == ""
	switch {
	case arrows:
		names, sep = strings.Split(head, ""), ""
	case head == "/":
		names = []string{head}
	}
	var out []keyText
	for i, name := range names {
		key := keyNamed(name)
		if head == "/" {
			key = head
		}
		if key == "" {
			return nil
		}
		if i > 0 && sep != "" {
			out = append(out, keyText{sep, ""})
		}
		out = append(out, keyText{name, key})
	}
	last := len(out) - 1
	out[0].text = before + out[0].text
	switch {
	case arrows || len(names) == 1:
		out[last].text += does
	case len(names) == 2:
		out = append(out, keyText{does, out[0].key})
	default:
		out = append(out, keyText{does, ""})
	}
	return out
}

// hintParts splits the hint at the edge of a window into what each key does.
func hintParts(hint string) (parts []string, sep string) {
	if strings.Contains(hint, " · ") {
		return strings.Split(hint, " · "), " · "
	}
	words := strings.Split(hint, " ")
	for _, w := range words {
		if strings.Contains(w, ":") {
			return words, " " // "Ent:Open P:▶ b:Seen Esc"
		}
	}
	for _, w := range words {
		if keysIn(w) == nil {
			return []string{hint}, "" // "Esc Back to the sources"
		}
	}
	return words, " "
}

// hintZones tells where the keys of a hint are, which begins at column x. Where
// they are far enough from each other, some of what is between them counts too:
// fingers are wide.
func hintZones(hint string, x int) (zones []hitZone) {
	parts, sep := hintParts(hint)
	near := 0
	if len(sep) > 1 {
		near = 1
	}
	for _, part := range parts {
		first := len(zones)
		for _, k := range keysIn(part) {
			w := ansi.StringWidth(k.text)
			if k.key != "" && w > 0 {
				zones = append(zones, hitZone{x0: x, x1: x + w, key: k.key})
			}
			x += w
		}
		if len(zones) > first {
			zones[first].x0 -= near
			zones[len(zones)-1].x1 += near
		} else {
			x += ansi.StringWidth(part)
		}
		x += ansi.StringWidth(sep)
	}
	return zones
}

// tapHint makes buttons of the keys that a line of text tells of, as in "m
// updates MAL · n leaves it as it is".
func tapHint(text string) string {
	var b strings.Builder
	rest := strings.TrimLeft(text, " ")
	b.WriteString(text[:len(text)-len(rest)])
	for i, part := range strings.Split(rest, " · ") {
		if i > 0 {
			b.WriteString(" · ")
		}
		keys := keysIn(part)
		if keys == nil {
			b.WriteString(part)
		}
		for _, k := range keys {
			b.WriteString(tapKey(k.key, k.text))
		}
	}
	return b.String()
}

// tapSides makes the ‹ of "‹ name ›", with the start of the name, go back, and all
// the rest go on. It is as wide as w, so that › is still under the finger when the
// next name is a shorter one.
func tapSides(st lipgloss.Style, text string, w int) string {
	before, _, _ := strings.Cut(text, "‹")
	from := len([]rune(before)) + 1
	r := []rune(text)
	half := from + min(5, (len(r)-from)/2)
	return tapKey("left", st.Render(string(r[:half]))) + tapKey("right", st.Render(string(r[half:]))+strings.Repeat(" ", max(0, w-len(r))))
}

// --- Taps ---

// tapPlace is what is open: a tap is meant for what was there when the finger
// went down for it.
type tapPlace struct {
	in       bool
	modal    ModalKind
	muxPhase muxPhase
	picking  bool
	releases relView
	layout   bool
	listing  bool
	choosing bool
	more     bool
}

func (m *Model) tapPlace() tapPlace {
	return tapPlace{m.loggedIn, m.modal, m.mux.phase, m.mux.picking || m.mux.match != nil, m.releases.view, m.selLayoutMode, m.catPick.listing, m.compare.pick != nil, m.more.open}
}

// lastTap is the last tap, for strayTap.
type lastTap struct {
	at     time.Time
	x, y   int
	in     tapPlace
	win    tapWindow
	button bool // it was on one, which does its thing once
}

// strayTap tells whether a tap came so soon after another one that it can't be
// meant for what is there now: when that one opened or closed a window, or put
// another button there. One such is the third of three quick ones, which would be
// on the button of a question. Of a double tap on a button, only the first counts.
func (m *Model) strayTap(x, y int) bool {
	now := lastTap{at: time.Now(), x: x, y: y, in: m.tapPlace(), win: m.frame.win}
	was := m.lastTap
	m.lastTap = now
	if now.at.Sub(was.at) >= doubleTapWindow {
		return false
	}
	key, on := now.win.button(x, y)
	before, _ := was.win.button(x, y)
	same := was.button && y == was.y && x >= was.x-1 && x <= was.x+1
	if now.in == was.in && !same && (!on || key == before) {
		return false
	}
	m.lastTap = was // until the finger rests
	m.lastTap.at = now.at
	return true
}

// button is the key of the button at x, y of the screen.
func (t *tapWindow) button(x, y int) (string, bool) {
	if li := y - t.y0; li >= 0 && li < len(t.lines) {
		return t.lines[li].zone(x - t.x0)
	}
	return "", false
}

// tapOpen does what a tap on the open window, or on the card of the login, is for.
func (m *Model) tapOpen(x, y int) (tea.Model, tea.Cmd) {
	win := &m.frame.win
	li := y - win.y0
	if x < win.x0 || x >= win.x0+win.w || li < 0 || li >= len(win.lines) {
		return m, nil
	}
	line := win.lines[li]
	if key, ok := line.zone(x - win.x0); ok {
		m.lastClickRow = -1
		m.lastTap.button = !slices.Contains([]string{"left", "right", "up", "down", "tab"}, key) // those are for going on and on
		return m.press(key, li == len(win.lines)-1)
	}
	if line.row == noRow {
		return m, nil
	}
	i, double := m.tapped(line.row, y)
	if i == rowBack {
		if double { // the first one did it
			return m, nil
		}
		m.stopTyping()
		return m.handleKey(keyMsgFromString("backspace"))
	}
	key := win.keyOf(i)
	m.focusRow(i)
	if double && key != "" {
		return m.handleKey(keyMsgFromString(key))
	}
	return m, nil
}

// press types the key of a button, or goes to a section. edge is true for the
// keys at the edge of the window.
func (m *Model) press(key string, edge bool) (tea.Model, tea.Cmd) {
	if name, n, ok := strings.Cut(key, " "); ok && n != "" {
		i, _ := strconv.Atoi(n)
		return m, m.tapSection(name, i)
	}
	if m.more.open && key != "?" && key != "esc" { // chosen from the list of keys
		m.more.open, edge = false, true
	}
	if ask := m.tapAsks(key); ask != nil {
		ask.danger = true
		ask.onYes = func() tea.Cmd {
			_, cmd := m.handleKey(keyMsgFromString(key))
			return cmd
		}
		m.openConfirm(*ask)
		return m, nil
	}
	if edge {
		// A key that says what it does does that, whatever is in focus: while the
		// filter is typed, or on the row that Enter opens something else from.
		if key != "enter" && key != "esc" {
			m.stopTyping()
		}
		if key == "enter" {
			m.leaveLayoutRow()
		}
		if key == " " && m.modal == ModalAppSync { // to change what is in focus, unless it is typed
			if key = syncKey(m.syncFocus); key == "" {
				return m, nil
			}
		}
	}
	return m.handleKey(keyMsgFromString(key))
}

// tapAsks is what a tap has to ask first: a finger may miss, and these keys do at
// once what can't be undone, or stops what somebody sees.
func (m *Model) tapAsks(key string) *confirmState {
	switch {
	case m.modal == ModalMALEdit && key == "ctrl+d":
		return &confirmState{title: i18n.T("Take it off your MAL list?"), lines: []string{m.malEditTitle}, yesLabel: i18n.T("Take off")}
	case m.modal == ModalPlay && key == "x" && m.play.sess != nil:
		return &confirmState{title: i18n.T("End the playback?"), lines: []string{i18n.T("Whoever is watching loses the video.")}, yesLabel: i18n.T("End")}
	case m.modal == ModalMux && m.mux.phase == muxForm && m.mux.focus == mfPreset && key == "x" && m.mux.preset != "":
		return &confirmState{title: i18n.T("Delete the preset?"), lines: []string{m.mux.preset}, yesLabel: i18n.T("Delete")}
	case m.modal == ModalSelection && !m.selLayoutMode && key == "c" && len(m.selected) > 1:
		return &confirmState{title: i18n.T("Empty the selection?"), lines: []string{nItens(len(m.selected))}, yesLabel: i18n.T("Empty##selection")}
	case m.modal == ModalSelection && m.selLayoutMode && key == "R" && m.selLayoutCur == 0: // it undoes every folder, from the root
		if targets := m.activeLayoutTargets(); len(targets) > 0 {
			if _, n := paths.LayoutResetFolder(targets, ""); n > 0 {
				return &confirmState{title: i18n.T("Put it all back as it was?"), lines: []string{nItens(n)}, yesLabel: i18n.T("Put back")}
			}
		}
	}
	return nil
}

// tapSection shows section i of the window, or what the backup window calls a
// status.
func (m *Model) tapSection(what string, i int) tea.Cmd {
	switch {
	case m.modal == ModalStats:
		m.stats.cur, m.modalScroll = i, 0
	case m.modal == ModalBackup && what == "status":
		m.showBackupStatus(i)
	case m.modal == ModalBackup:
		return m.showBackupSection(backupSection(i))
	}
	return nil
}

// stopTyping ends the typing of a filter that is over a list.
func (m *Model) stopTyping() {
	if m.modal == ModalRemotePeek {
		m.peekFilterMode = false
		m.peekFilterIn.Blur()
	}
}

// leaveLayoutRow moves the focus off the row that opens the layout, where Enter
// doesn't start the transfer.
func (m *Model) leaveLayoutRow() {
	switch m.modal {
	case ModalDownload:
		if at, _ := m.dlLayoutFocusIdx(); m.dlFocus == at {
			m.focusRow(at - 1)
		}
	case ModalStream:
		if at, _, _, _ := m.streamExtraFocusIndices(); m.streamFocus == at {
			m.focusRow(at - 1)
		}
	}
}

// focusRow puts the focus on row i of the open window, as the arrows would.
func (m *Model) focusRow(i int) {
	if !m.loggedIn && m.modal == ModalNone {
		m.loginCur = i
		return
	}
	switch m.modal {
	case ModalSelection:
		switch {
		case m.selDestMode:
			m.pickDest(i)
		case m.selLayoutMode:
			m.selLayoutCur = i
		default:
			m.selCur = i
		}
	case ModalRemotePeek:
		if m.edit.typing {
			m.pickEditFolder(i)
			return
		}
		m.stopTyping()
		m.peekCur = i
	case ModalPalette:
		m.paletteCur = i
	case ModalPlay:
		m.focusPlay(i)
	case ModalCompare:
		if m.compare.pick != nil {
			m.compare.pick.cur = i
			return
		}
		m.compare.typing, m.compare.cur = false, i
		m.compare.in.Blur()
	case ModalBackup:
		m.backup.cur[m.backup.section] = i
	case ModalReleases:
		m.focusRelease(i)
	case ModalCatFilter:
		if m.catPick.listing {
			m.catPick.at = i
		} else {
			m.catPick.cur = i
		}
	case ModalTrash:
		m.trash.cur, m.trash.follow = m.trash.rows[i].id, true
	case ModalMux:
		switch s := &m.mux; {
		case s.phase == muxReview && s.match != nil:
			s.match.cur = i
			m.seeAlike()
		case s.phase == muxReview && s.picking:
			s.pickCur = i
		case s.phase == muxReview:
			s.cur, s.review.told = i, true
		case s.phase == muxForm:
			s.typing, s.naming = false, false
			s.setFocus(muxField(i))
		}
	case ModalRemotes:
		if m.remotes.adding {
			m.pickAt(&m.remotes.in, i)
		} else {
			m.remotes.cur = i
		}
	case ModalEditSetting:
		m.pickAt(&m.editSettingIn, i)
	case ModalNewRemote:
		m.newRemote.move(i - m.newRemote.focus)
	case ModalWatch:
		m.watchUI.cur = i
	case ModalMove:
		m.move.cur = i
	case ModalDownload:
		m.dlFocus = i
		m.syncDownloadFocus()
	case ModalStream:
		m.streamFocus = i
		m.syncStreamFocus()
	case ModalRemoteRestore:
		m.restoreFocus = i
		m.syncRestoreFocus()
	case ModalImportList:
		m.importFocus = i
		m.syncImportListFocus()
	case ModalSkipCodecs:
		m.skipAddMode, m.skipModalCur = false, i
		m.skipAddIn.Blur()
	case ModalAppSync:
		m.syncFocus = i
		m.syncAppSyncFocus()
	case ModalMALLogin:
		m.malLoginFocus = i
		m.syncMALLoginFocus()
	case ModalMALEdit:
		m.malEditFocus = i
		m.syncMALEditFocus()
	}
}

func (m *Model) focusRelease(i int) {
	switch r := &m.releases; r.view {
	case relList:
		r.cur = i
	case relOne:
		r.at = i
	case relSuggest:
		r.suggest.cur = i
	case relEdit:
		r.move(i - r.field)
	case relAdd:
		r.add.cur = i
		r.add.in.SetValue(r.add.asked) // or Enter would look up what was typed
	}
}

// formKey is what a second tap on row i of a form types: Space, for what is chosen
// there. The rows in text are typed in.
func formKey(i int, text ...int) string {
	if slices.Contains(text, i) {
		return ""
	}
	return " "
}

func (m *Model) downloadKey(i int) string {
	if m.dlHasRemote && i == 5 { // its password
		return ""
	}
	return formKey(i, 0)
}

func (m *Model) streamKey(i int) string {
	switch {
	case i == 0 && canEditAuto(m.streamContainerIn, m.autoContainer()):
		return editKey
	case i == 1: // the remote, which goes through those there are
		return "right"
	}
	return formKey(i, 0, 2)
}

func syncKey(i int) string {
	if i == 0 {
		return "right"
	}
	return formKey(i, 1)
}
