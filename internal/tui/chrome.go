package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// ---------------------------------------------------------------------------
// Frame layout & hit zones
//
// Every render records where interactive elements were drawn. Mouse/touch
// handling reads these zones instead of re-deriving geometry, so taps always
// land on what the user actually sees (hint rows, filter bars, MAL pills and
// 2-line narrow rows used to shift hard-coded row math by one or more lines).
// ---------------------------------------------------------------------------

type hitZone struct {
	x0, x1 int
	key    string
}

type frameInfo struct {
	bodyY      int
	bodyH      int
	tabsY      int
	tabSlots   []tabSlot
	selBadge   [2]int // header "● N" chip x-range (x1 == 0: none)
	muxBadge   [2]int // header "mux" chip x-range (x1 == 0: none)
	relBadge   [2]int // header "out" chip x-range (x1 == 0: none)
	upsBadge   [2]int // header "better" chip x-range (x1 == 0: none)
	miniY      int
	footerY    int
	footerHits []hitZone

	// List pane (body-relative rows, X range [0, listW)).
	listTab Tab
	listTop int
	listW   int
	listIdx []int // item index per drawn list line (-1 = decoration)

	win tapWindow // what the open window has to tap

	inputRow int // body-relative row of the Search input (-1 none)
	pillsRow int // body-relative row of the MAL status pills (-1 none)
	pills    []malStatusPillSlot

	inspX    int    // screen column where the details panel starts
	coverHit [4]int // drawn cover x0, y0, x1, y1 (screen; x1 == 0: none): tap opens V
}

func newFrameInfo() frameInfo {
	return frameInfo{tabsY: 1, miniY: -1, footerY: -1, listTop: -1, inputRow: -1, pillsRow: -1}
}

// listBuf accumulates rendered list lines together with the item index each
// line belongs to, for click mapping.
type listBuf struct {
	lines []string
	idx   []int
}

func (b *listBuf) add(i int, lines ...string) {
	for _, l := range lines {
		b.lines = append(b.lines, l)
		b.idx = append(b.idx, i)
	}
}

func (b *listBuf) text(lines ...string) { b.add(-1, lines...) }

// recordList stores the click map of the list pane currently being drawn.
func (m *Model) recordList(topCount, w, availH int, b *listBuf) {
	idx := b.idx
	if len(idx) > availH {
		idx = idx[:max(0, availH)]
	}
	m.frame.listTab = m.tab
	m.frame.listTop = topCount
	m.frame.listW = w
	m.frame.listIdx = append(m.frame.listIdx[:0], idx...)
}

// chromeLayout computes the vertical budget. Short screens (soft keyboard
// open on a phone) drop the status rule so the list keeps every row.
func (m *Model) chromeLayout(w, h int) (statusRow bool, hasMini bool, bodyH int) {
	statusRow = h >= 16
	hasMini = m.hasActiveJob()
	used := 2 + 1 // header + tabs + key row
	if statusRow {
		used++
	}
	if hasMini {
		used++
	}
	used += max(0, len(m.toastLines(w, h))-1)
	bodyH = max(3, h-used)
	return statusRow, hasMini, bodyH
}

func (m *Model) View() string {
	w := max(30, m.width)
	h := max(12, m.height)

	m.frame = newFrameInfo()
	if m.more.open && m.more.in != m.tapPlace() {
		m.more.open = false // its window was closed, or shows something else
	}
	if !m.loggedIn {
		login := m.viewLogin(w, h)
		if m.modal == ModalAppSync {
			window := m.viewModal(w, h)
			m.placeWindow(window, w, h)
			return overlayCenter(login, window, w, h)
		}
		return login
	}

	statusRow, hasMini, bodyH := m.chromeLayout(w, h)
	m.frame.bodyY = 2
	m.frame.bodyH = bodyH

	header := m.viewHeader(w)
	tabs := m.viewTabs(w)
	m.cover.backdrop = m.modal != ModalNone // covers under a modal: blank space
	body := m.viewTabBody(w, bodyH)
	m.cover.backdrop = false
	if m.modal != ModalNone {
		window := m.viewModal(w, bodyH)
		body = overlayCenter(body, window, w, bodyH)
		m.placeWindow(window, w, bodyH)
	}

	parts := []string{header, tabs, body}
	y := 2 + bodyH
	if hasMini {
		m.frame.miniY = y
		parts = append(parts, m.viewMiniTransferBar(w))
		y++
	}
	parts = append(parts, m.viewFooter(w, h, statusRow)...)
	m.frame.footerY = h - 1
	return strings.Join(parts, "\n")
}

// placeWindow notes where on the screen a window is, in the middle of w by h.
func (m *Model) placeWindow(window string, w, h int) {
	winW, winH := lipgloss.Size(window)
	m.frame.win.x0, m.frame.win.y0 = max(0, (w-winW)/2), m.frame.bodyY+max(0, (h-winH)/2)
}

func (m *Model) viewTabBody(w, h int) string {
	switch m.tab {
	case TabBrowser:
		return m.withInspector(w, h, m.viewBrowserList)
	case TabSearch:
		return m.withInspector(w, h, m.viewSearchList)
	case TabCatalog:
		return m.withInspector(w, h, m.viewCatalogList)
	case TabMAL:
		return m.withInspector(w, h, m.viewMALList)
	case TabLists:
		return m.withInspector(w, h, m.viewListsPane)
	case TabRemote:
		return m.withInspector(w, h, m.viewRemoteList)
	case TabLocal:
		return m.withInspector(w, h, m.viewLocalList)
	case TabTransfers:
		return m.withInspector(w, h, m.viewTransfersPane)
	case TabSettings:
		return m.withInspector(w, h, m.viewSettingsPane)
	}
	return ""
}

// inspectorWidth returns the right panel width for wide layouts (0 = none).
func (m *Model) inspectorWidth(w int) int {
	if m.isNarrow() {
		return 0
	}
	return max(28, min(52, w*36/100))
}

// withInspector splits wide terminals into list + details panel; narrow
// (9:20 phone) terminals get the list only with a bottom preview.
func (m *Model) withInspector(w, h int, list func(w, h int) string) string {
	sideW := m.inspectorWidth(w)
	if sideW == 0 {
		return list(w, h)
	}
	leftW := w - sideW - 1
	m.frame.inspX = leftW + 1
	return lipgloss.JoinHorizontal(lipgloss.Top, fitBlock(list(leftW, h), leftW, h), " ", fitBlock(m.viewInspector(sideW, h), sideW, h))
}

// fitBlock forces a rendered block to exactly w columns by h rows, so panes
// never drift when one side is sparse (JoinHorizontal pads only to the
// widest line) and never push rows off-screen when one side overflows.
func fitBlock(block string, w, h int) string {
	lines := strings.Split(block, "\n")
	if len(lines) > h {
		lines = lines[:h]
	}
	for len(lines) < h {
		lines = append(lines, "")
	}
	for i, l := range lines {
		lines[i] = padRightW(l, w)
	}
	return strings.Join(lines, "\n")
}

// ---------------------------------------------------------------------------
// Header & tabs
// ---------------------------------------------------------------------------

func (m *Model) activeTransferSummary() (active int, speed float64) {
	var running []*TransferJob
	m.jobsMu.Lock()
	for _, j := range m.jobs {
		if j.Done || j.idle() {
			continue
		}
		active++
		if j.Running {
			running = append(running, j)
		}
	}
	m.jobsMu.Unlock()
	for _, j := range running {
		speed += j.Tracker.Snapshot().SpeedBPS
	}
	return active, speed
}

func (m *Model) viewHeader(w int) string {
	bar := lipgloss.NewStyle().Background(colorSurface)
	left := styleBrand.Render(" ✦ aniCLI ")
	if w >= 64 {
		mode := "Anitsu"
		modeSt := bar.Foreground(colorMuted)
		if m.isPublicOnlyMode() {
			mode = "World Cloud"
			modeSt = bar.Foreground(colorCyan)
		}
		left += modeSt.Render(" " + mode)
	}
	if n := len(m.selected); n > 0 {
		x0 := ansi.StringWidth(left) + 1
		label := fmt.Sprintf(" %s %d sel ", glyphChecked, n)
		if w < 46 {
			label = fmt.Sprintf(" %s%d ", glyphChecked, n)
		}
		chip := styleBadgeSel.Render(label)
		left += bar.Render(" ") + chip
		m.frame.selBadge = [2]int{x0, x0 + ansi.StringWidth(chip)}
	}
	if chip := m.muxChip(w); chip != "" {
		x0 := ansi.StringWidth(left) + 1
		left += bar.Render(" ") + chip
		m.frame.muxBadge = [2]int{x0, x0 + ansi.StringWidth(chip)}
	}
	if n := m.releases.news; n > 0 && m.modal != ModalReleases { // releases that were waited for came out
		x0 := ansi.StringWidth(left) + 1
		label := i18n.T(" out ##release")
		if n > 1 {
			label = i18n.F(" %d out ##releases", n)
		}
		chip := styleBadgeSel.Render(label)
		left += bar.Render(" ") + chip
		m.frame.relBadge = [2]int{x0, x0 + ansi.StringWidth(chip)}
	}
	if n := m.backup.ups.news; n > 0 { // better releases than what is in the backup came out
		x0 := ansi.StringWidth(left) + 1
		label := i18n.T(" better ##release")
		if n > 1 {
			label = i18n.F(" %d better ##releases", n)
		}
		chip := styleBadgeSel.Render(label)
		left += bar.Render(" ") + chip
		m.frame.upsBadge = [2]int{x0, x0 + ansi.StringWidth(chip)}
	}

	user := strings.TrimSpace(m.userName)
	userTxt := ""
	if user != "" {
		userTxt = "@" + user + " "
	}
	leftW := ansi.StringWidth(left)
	userTxt = truncW(userTxt, max(4, w-leftW-2))
	right := bar.Foreground(colorCyan).Render(userTxt)

	if active, speed := m.activeTransferSummary(); active > 0 {
		chipTxt := fmt.Sprintf(" ⇅ %d · %s ", active, transfer.FormatSpeed(speed))
		if w < 64 {
			chipTxt = fmt.Sprintf(" ⇅%d ", active)
		}
		chip := lipgloss.NewStyle().Bold(true).Foreground(colorBg).Background(colorAmber).Render(chipTxt)
		if leftW+ansi.StringWidth(chip)+ansi.StringWidth(right)+2 <= w {
			right = chip + bar.Render(" ") + right
		}
	}
	gap := max(1, w-leftW-ansi.StringWidth(right))
	return truncW(left+bar.Render(strings.Repeat(" ", gap))+right, w)
}

type tabSlot struct {
	tab   Tab
	label string
	start int
	end   int
	pad   int
}

var (
	tabLabelsFull  = []i18n.Text{"1 Browse", "2 Search", "3 Catalog", "4 MAL", "5 Lists", "6 Remote", "7 Local", "8 Transf.", "9 Settings"}
	tabLabelsShort = []i18n.Text{"1Brw", "2Src", "3Cat", "4MAL", "5Lst", "6Rem", "7Loc", "8Trf", "9Set"}
	tabLabelsTiny  = []i18n.Text{"1Br", "2Se", "3Ct", "4ML", "5Ls", "6Rm", "7Lc", "8Tr", "9St"}
)

// computeTabSlots picks the richest label set that fits w. The active tab
// keeps its full name whenever possible so the user always knows where they
// are, even on narrow screens.
func (m *Model) computeTabSlots(w int) []tabSlot {
	type variant struct {
		labels     []i18n.Text
		activeFull bool
		pad, gap   int
		margin     int
	}
	variants := []variant{
		{tabLabelsFull, false, 1, 1, 1},
		{tabLabelsFull, false, 0, 1, 1},
		{tabLabelsShort, true, 1, 1, 1},
		{tabLabelsShort, true, 0, 1, 1},
		{tabLabelsShort, false, 0, 1, 1},
		{tabLabelsTiny, false, 0, 1, 0},
	}
	build := func(v variant) ([]tabSlot, int) {
		slots := make([]tabSlot, tabCount)
		x := v.margin
		for i := 0; i < tabCount; i++ {
			lbl := i18n.T(v.labels[i])
			if v.activeFull && Tab(i) == m.tab {
				lbl = i18n.T(tabLabelsFull[i])
			}
			cw := ansi.StringWidth(lbl) + v.pad*2
			slots[i] = tabSlot{tab: Tab(i), label: lbl, start: x, end: x + cw, pad: v.pad}
			x += cw + v.gap
		}
		return slots, x - v.gap
	}
	for _, v := range variants {
		if slots, used := build(v); used <= w {
			return slots
		}
	}
	slots, _ := build(variants[len(variants)-1])
	return slots
}

func (m *Model) viewTabs(w int) string {
	slots := m.computeTabSlots(w)
	m.frame.tabSlots = slots
	bg := lipgloss.NewStyle().Background(colorSurface)
	var b strings.Builder
	x := 0
	for _, sl := range slots {
		if sl.start > x {
			b.WriteString(bg.Render(strings.Repeat(" ", sl.start-x)))
		}
		st := styleTabInactive.Padding(0, sl.pad)
		if sl.tab == m.tab {
			st = styleTabActive.Padding(0, sl.pad)
		}
		b.WriteString(st.Render(sl.label))
		x = sl.end
	}
	if x < w {
		b.WriteString(bg.Render(strings.Repeat(" ", w-x)))
	}
	return truncW(b.String(), w)
}

// ---------------------------------------------------------------------------
// Footer: status/toast row + context-aware key hints
// ---------------------------------------------------------------------------

func (m *Model) textInputFocused() bool {
	switch {
	case m.tab == TabSearch && m.gSearchFocused,
		m.filterActive,
		m.tab == TabRemote && (m.remotePathEdit || m.remoteActionMode != ""),
		m.tab == TabLocal && (m.localAddMode || m.localActionMode != ""):
		return true
	}
	return false
}

func (m *Model) footerBinds() []keyBind {
	if m.modal != ModalNone {
		return []keyBind{kb("esc", "Esc", i18n.T("Close"), "")}
	}
	if m.textInputFocused() {
		out := []keyBind{kb("enter", "Enter", i18n.T("Confirm"), ""), kb("esc", "Esc", i18n.T("Cancel"), "")}
		if m.tab == TabSearch && m.gSearchFocused {
			out = append(out, kb("down", "↓", i18n.T("Results"), ""), kb("ctrl+s", "Ctrl+S", i18n.T("Source"), ""))
		}
		return out
	}
	var out []keyBind
	for _, b := range m.contextBinds() {
		if b.short != "" {
			out = append(out, b)
		}
	}
	return out
}

// toastLines is the current message, on as many lines as the screen can
// spare for it.
func (m *Model) toastLines(w, h int) []string {
	if m.statusMsg == "" {
		return nil
	}
	n := 1
	if h >= 14 {
		n = max(2, min(5, h/8))
	}
	textW := max(4, w-4)
	return capLines(wrapStyled(strings.ReplaceAll(m.statusMsg, "\n", " "), textW), n, textW)
}

func (m *Model) viewToast(w, h int) []string {
	st := lipgloss.NewStyle().Background(colorSurface)
	icon, ic := glyphInfo, styleAccent
	if m.statusIsErr {
		icon, ic = glyphErr, styleRed
	}
	lines := m.toastLines(w, h)
	for i, l := range lines {
		head := "   "
		if i == 0 {
			head = " " + icon + " "
		}
		lines[i] = ic.Background(colorSurface).Render(head) + st.Foreground(colorText).Render(padRightW(l, max(0, w-3)))
	}
	return lines
}

func (m *Model) viewFooter(w, h int, statusRow bool) []string {
	var lines []string
	if statusRow {
		if m.statusMsg != "" {
			lines = append(lines, m.viewToast(w, h)...)
		} else {
			lines = append(lines, dividerLine(w))
		}
	} else if m.statusMsg != "" {
		// No room for a dedicated row: the toast temporarily replaces hints.
		m.frame.footerHits = nil
		return append(lines, m.viewToast(w, h)...)
	}

	binds := m.footerBinds()
	trailing := []keyBind{}
	if m.modal == ModalNone && !m.textInputFocused() {
		trailing = append(trailing, kb("?", "?", i18n.T("Help"), ""))
		if w >= 60 {
			trailing = append([]keyBind{kb("ctrl+p", "^P", "Cmds", "")}, trailing...)
		}
	}
	sep := "  "
	if w < 60 {
		sep = " "
	}
	itemText := func(b keyBind) (string, string) {
		k := b.disp
		if w < 60 && b.key == " " {
			k = "␣"
		}
		if w < 60 && k == "Enter" {
			k = "↵"
		}
		if w < 60 && k == "Bksp" {
			k = "⌫"
		}
		return k, b.short
	}
	widthOf := func(b keyBind) int {
		k, l := itemText(b)
		return ansi.StringWidth(k) + 1 + ansi.StringWidth(l)
	}
	trailW := 0
	for _, b := range trailing {
		trailW += widthOf(b) + len(sep)
	}

	keySt := styleFooterKey
	lblSt := styleFooter
	bg := lipgloss.NewStyle().Background(colorSurface)
	var b strings.Builder
	x := 1
	b.WriteString(bg.Render(" "))
	var hits []hitZone
	emit := func(kb keyBind) {
		k, l := itemText(kb)
		if x > 1 {
			b.WriteString(bg.Render(sep))
			x += len(sep)
		}
		start := x
		b.WriteString(keySt.Render(k))
		b.WriteString(lblSt.Render(" " + l))
		x += ansi.StringWidth(k) + 1 + ansi.StringWidth(l)
		hits = append(hits, hitZone{x0: start, x1: x, key: kb.key})
	}
	for _, kb := range binds {
		if x+len(sep)+widthOf(kb)+trailW > w-1 {
			break
		}
		emit(kb)
	}
	if len(trailing) > 0 {
		// Right-align the trailing global hints.
		pos := w - trailW + len(sep) - 1
		if pos > x {
			b.WriteString(bg.Render(strings.Repeat(" ", pos-x)))
			x = pos
		}
		for i, kb := range trailing {
			k, l := itemText(kb)
			if i > 0 {
				b.WriteString(bg.Render(sep))
				x += len(sep)
			}
			start := x
			b.WriteString(keySt.Render(k) + lblSt.Render(" "+l))
			x += ansi.StringWidth(k) + 1 + ansi.StringWidth(l)
			hits = append(hits, hitZone{x0: start, x1: x, key: kb.key})
		}
	}
	if x < w {
		b.WriteString(bg.Render(strings.Repeat(" ", w-x)))
	}
	m.frame.footerHits = hits
	return append(lines, truncW(b.String(), w))
}

// viewMiniTransferBar shows the most relevant active job on every tab; tapping
// it opens Transfers.
func (m *Model) viewMiniTransferBar(w int) string {
	m.jobsMu.Lock()
	var active *TransferJob
	var pending []*TransferJob
	for _, j := range m.jobs {
		if j.Done {
			continue
		}
		pending = append(pending, j)
		if j.Running && active == nil {
			active = j
		}
	}
	m.jobsMu.Unlock()
	if len(pending) == 0 {
		return ""
	}
	if active == nil {
		for _, j := range pending {
			if j.Tracker.Snapshot().Stage != transfer.StageIdle {
				active = j
				break
			}
		}
		if active == nil {
			active = pending[0]
		}
	}
	queued := max(0, len(pending)-1)
	if active.Kind == jobKindPlay {
		return m.miniPlayBar(w, active, queued)
	}
	snap := active.Tracker.Snapshot()
	pct, speedLabel := snapshotDisplayProgress(snap)
	barW := 10
	if !m.isNarrow() {
		barW = min(28, max(12, w/5))
	}
	queueSuffix := ""
	if queued > 0 {
		queueSuffix = fmt.Sprintf(" +%d", queued)
	}
	bg := lipgloss.NewStyle().Background(colorSurface)
	spin := m.spin()
	if snap.Stage == transfer.StagePaused {
		spin = "⏸"
	}
	head := lipgloss.NewStyle().Foreground(colorAmber).Background(colorSurface).Render(" ⇅" + spin + " ")
	bar := renderProgressBarColor(pct, barW, stageColor(false, snap.Stage == transfer.StageError, snap.Stage == transfer.StagePaused, snap.Stage == transfer.StageIdle))
	stats := fmt.Sprintf(" %3.0f%% %s%s ", pct, speedLabel, queueSuffix)
	used := ansi.StringWidth(head) + barW + ansi.StringWidth(stats)
	label := truncW(active.Label, max(4, w-used-1))
	txt := head + bar + bg.Foreground(colorText).Render(stats) + bg.Foreground(colorMuted).Render(label)
	if pad := w - ansi.StringWidth(txt); pad > 0 {
		txt += bg.Render(strings.Repeat(" ", pad))
	}
	return truncW(txt, w)
}

// ---------------------------------------------------------------------------
// Spinner & adaptive ticking
// ---------------------------------------------------------------------------

type msgTick struct {
	t   time.Time
	gen int
}

func (m *Model) spin() string {
	return spinnerFrames[m.spinFrame%len(spinnerFrames)]
}

// orCloudWait is doing, unless the cloud makes that wait.
func (m *Model) orCloudWait(doing string) string {
	if m.client != nil {
		if left := m.client.Paused(); left > time.Second {
			return anitsu.AboutWait(left)
		}
	}
	return doing
}

// isAnimating reports whether anything on screen needs frequent refreshes
// (progress bars, spinners). Idle sessions tick once per second instead of
// 5×/s, which matters on phones (Termux) and laptops on battery.
func (m *Model) isAnimating() bool {
	return m.hasAnimatedJob() || m.authLoading || m.dirLoading || m.gSearchLoading ||
		m.catLoading || m.wsLoading || m.remoteLoading || m.peekLoading ||
		m.inspectLoading || m.sizeLoading || m.streamSizeLoading || m.preview.busy() || m.dlSizing || m.nyaaLoading || m.tosho.loading ||
		m.malLoading || m.syncLoading || m.mux.phase == muxChecking ||
		(m.modal == ModalCompare && (m.compare.searching || m.compare.asking || m.compare.reading() > 0)) ||
		(m.modal == ModalBackup && (m.backup.feed != nil || m.backup.finding || m.backup.ups.busy || m.backup.ups.look != nil)) ||
		(m.modal == ModalDelete && (m.del.found == nil || m.del.total > 0)) ||
		(m.modal == ModalTrash && (m.trash.found == nil || m.trash.going != "" || m.trash.found.stage != trashTold)) ||
		(m.modal == ModalMove && m.move.found == nil) || (m.modal == ModalSecond && m.second.found == nil) || m.modal == ModalLeaving ||
		(m.modal == ModalReleases && (m.releases.busy || m.releases.add.busy || m.releases.add.adding || m.releases.suggest.busy || m.releases.suggest.adding > 0)) ||
		(m.modal == ModalStats && m.stats.pages == nil) ||
		(m.modal == ModalNewRemote && (!m.newRemote.looked || m.newRemote.login != nil || m.newRemote.making)) ||
		(m.modal == ModalCover && len(m.cover.loading) > 0) // viewer spinner
}

// clock says when some time went by. Tests change it: they don't wait.
var clock = tea.Tick

func (m *Model) scheduleTick() tea.Cmd {
	m.tickGen++
	gen := m.tickGen
	d := time.Second
	if m.isAnimating() {
		d = 150 * time.Millisecond
	}
	m.tickFast = d < time.Second
	return clock(d, func(t time.Time) tea.Msg { return msgTick{t: t, gen: gen} })
}

// hasAnimatedJob is hasActiveJob minus playback sessions that are just
// serving: hours of playback must not keep the 150 ms tick (battery).
func (m *Model) hasAnimatedJob() bool {
	m.jobsMu.Lock()
	defer m.jobsMu.Unlock()
	for _, j := range m.jobs {
		if j.Done || j.idle() {
			continue
		}
		if j.Kind == jobKindPlay && !(j == m.play.job && m.play.loading) {
			continue
		}
		return true
	}
	return false
}

func (m *Model) hasActiveJob() bool {
	m.jobsMu.Lock()
	defer m.jobsMu.Unlock()
	for _, j := range m.jobs {
		if !j.Done && !j.idle() {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Inspector (right panel on wide terminals)
// ---------------------------------------------------------------------------

type inspectorData struct {
	title     string
	kind      string
	kindColor lipgloss.TerminalColor
	fields    [][2]string
	path      string
	note      []string
	noteErr   bool
	about     string  // what the anime is about: as much as there is room for
	progress  float64 // < 0: none
	progColor lipgloss.TerminalColor
}

func (m *Model) viewInspector(w, h int) string {
	innerW := max(8, w-4)
	bodyH := max(1, h-2)
	d := m.inspectorInfo()
	coverRef := m.shownCoverRef()
	if m.coversEnabled() {
		// Archives, torrents and local folders get their cover by name: show
		// which anime it matched.
		if it, _ := m.coverLookup(coverRef); it != nil && it.title != "" && !strings.EqualFold(it.title, d.title) {
			d.fields = append(d.fields, [2]string{"Anime", it.title})
		}
	}

	var top []string
	if d.title != "" {
		titleCap := max(2, min(8, bodyH/3))
		tl := strings.Split(wrapWords(d.title, innerW), "\n")
		if len(tl) > titleCap {
			tl = tl[:titleCap]
			tl[titleCap-1] = truncW(tl[titleCap-1], innerW-1) + "…"
		}
		for _, l := range tl {
			top = append(top, lipgloss.NewStyle().Bold(true).Foreground(colorText).Render(l))
		}
		if d.kind != "" {
			kc := d.kindColor
			if kc == nil {
				kc = colorCyan
			}
			top = append(top, lipgloss.NewStyle().Bold(true).Foreground(colorBg).Background(kc).Render(" "+truncW(d.kind, innerW-2)+" "))
		}
		if d.progress >= 0 {
			pc := d.progColor
			if pc == nil {
				pc = colorAccent
			}
			top = append(top, renderProgressBarColor(d.progress, max(6, innerW-6), pc)+styleRowNormal.Render(fmt.Sprintf(" %3.0f%%", d.progress)))
		}
		labelW := 0
		for _, f := range d.fields {
			labelW = max(labelW, ansi.StringWidth(f[0]))
		}
		labelW = min(labelW, max(6, innerW/3))
		for _, f := range d.fields {
			if strings.TrimSpace(f[1]) == "" {
				continue
			}
			valW := max(4, innerW-labelW-1)
			vl := strings.Split(wrapWords(f[1], valW), "\n")
			for i, v := range vl {
				lbl := strings.Repeat(" ", labelW)
				if i == 0 {
					lbl = padRightW(f[0], labelW)
				}
				top = append(top, styleMuted.Render(lbl)+" "+styleRowNormal.Render(v))
				if i >= 2 {
					break
				}
			}
		}
		if d.path != "" && d.path != d.title {
			top = append(top, "")
			// Keep the tail of long paths: the deepest folder is what matters.
			pl := strings.Split(wrapWords(d.path, innerW), "\n")
			if len(pl) > 4 {
				pl = pl[len(pl)-4:]
				pl[0] = "…" + pl[0]
			}
			for _, l := range pl {
				top = append(top, styleDim.Render(l))
			}
		}
		if len(d.note) > 0 {
			top = append(top, "")
			st := styleMuted
			if d.noteErr {
				st = lipgloss.NewStyle().Foreground(colorRed)
			}
			for _, n := range d.note {
				for _, l := range strings.Split(wrapWords(n, innerW), "\n") {
					top = append(top, st.Render(l))
				}
			}
		}
		var about []string
		for p := range strings.SplitSeq(d.about, "\n") {
			if p != "" {
				about = append(about, strings.Split(wrapWords(p, innerW), "\n")...)
			}
		}
		// The poster heads the panel, sized to the room the details leave.
		if cover := m.inspectorCover(coverRef, innerW, bodyH, len(top)+min(len(about)+1, 8)); cover != nil {
			top = append(cover, top...)
		}
		if room := bodyH - len(top) - 1; len(about) > 0 && room > 1 {
			top = append(top, "")
			if len(about) > room {
				about = append(about[:room-1], i18n.T("… (I shows it all)"))
			}
			for _, l := range about {
				top = append(top, styleMuted.Render(l))
			}
		}
	} else {
		top = append(top, styleMuted.Render(i18n.T("Nothing in focus.")))
	}

	// Selection summary.
	var sel []string
	if n := len(m.selected); n > 0 && m.tab != TabSettings && m.tab != TabTransfers {
		sel = append(sel, styleSection.Render(i18n.F("Selection · %d", n))+styleDim.Render(i18n.T("  e manages it")))
		list := m.selectedList()
		for i, s := range list {
			if i >= 3 {
				sel = append(sel, styleDim.Render(i18n.F("  +%d more…", len(list)-i)))
				break
			}
			badge, lbl, _ := paths.FormatTargetDisplay(s)
			if cached := m.nyaaTitleCache[s]; cached != "" && isTorrentBadge(badge) {
				lbl = cached
			}
			sel = append(sel, styleGreen.Render(glyphChecked)+" "+styleMuted.Render(truncW(badge+" "+lbl, innerW-2)))
		}
	}

	// Contextual actions (the ones not already in the footer first).
	var acts []string
	binds := m.contextBinds()
	if len(binds) > 0 {
		acts = append(acts, styleSection.Render(i18n.T("Actions")))
		keyW := 0
		for _, b := range binds {
			keyW = max(keyW, ansi.StringWidth(b.disp))
		}
		keyW = min(keyW, 6)
		for _, b := range binds {
			acts = append(acts, styleKey.Render(padRightW(b.disp, keyW))+" "+styleMuted.Render(truncW(b.desc, innerW-keyW-1)))
		}
	}

	// Fit: details always win, then selection, then as many actions as fit.
	lines := top
	if len(sel) > 0 && len(lines)+1+len(sel) <= bodyH {
		lines = append(lines, "")
		lines = append(lines, sel...)
	}
	if room := bodyH - len(lines) - 1; room >= 3 && len(acts) > 0 {
		lines = append(lines, "")
		if len(acts) > room {
			acts = append(acts[:room-1], styleDim.Render(i18n.T("  Ctrl+P: all the commands")))
		}
		lines = append(lines, acts...)
	}
	if len(lines) > bodyH {
		lines = lines[:bodyH]
	}
	for len(lines) < bodyH {
		lines = append(lines, "")
	}
	title := i18n.T("Details")
	if m.tab == TabSettings {
		title = i18n.T("Option")
	}
	return strings.Join(drawBox(w, title, "", "", lines, colorBorder, 1), "\n")
}

// ---------------------------------------------------------------------------
// Modal frame
// ---------------------------------------------------------------------------

// modalPadV is the vertical padding inside modal boxes (0 on short screens).
func modalPadV(h int) int {
	if h < 16 {
		return 0
	}
	return 1
}

// modalRoom is how many lines a window has inside, at most.
func modalRoom(h int) int { return max(2, h-2-modalPadV(h)*2) }

// renderModalBox draws pre-windowed modal content (no scrolling).
func (m *Model) renderModalBox(w, h, boxW int, title, badge string, lines []string, hint string) string {
	padV := modalPadV(h)
	var body []string
	for i := 0; i < padV; i++ {
		body = append(body, "")
	}
	body = append(body, lines...)
	for i := 0; i < padV; i++ {
		body = append(body, "")
	}
	if len(body) > h-2 {
		body = body[:max(0, h-2)]
	}
	win := tapWindow{w: boxW, lines: make([]tapLine, len(body)+2)}
	win.lines[0].row = noRow
	for i, l := range body {
		body[i], win.lines[i+1] = readMarks(l, 2) // after the border and a space
	}
	win.lines[len(body)+1].row = noRow
	hint = m.drawEdge(&win, hint, boxW-6)
	m.frame.win = win
	return strings.Join(drawBox(boxW, title, badge, hint, body, colorAccent, 1), "\n")
}

// sectionNames lists the sections of a window, on as many lines as they take.
// Wherever the mark is, the names stay where they are.
func sectionNames(names []string, cur, innerW int) (lines []string) {
	const mark, markW = "› ", 2
	line, width := "", 0
	for i, text := range names {
		st, w := styleDim, ansi.StringWidth(text)
		switch {
		case width == 0:
		case markW+width+3+w > innerW:
			lines, line, width = append(lines, line), "", 0
		default:
			line, width = line+styleDim.Render(" · "), width+3
		}
		if i == cur {
			text, st = mark+text, styleAccent
		}
		line, width = line+tapKey(fmt.Sprint("section ", i), st.Render(text)), width+w
	}
	return append(lines, line)
}

// inView is what a window that scrolls keeps on screen.
type inView struct {
	head        []string // above what scrolls
	first, last int      // the lines of the row in focus, with what is said under it; first is negative when there is none
	top         bool     // it is the first row: what the body has above comes with it
	fill        bool     // the window takes all the height, so that it stays put whatever it shows
}

// renderScrollableModal renders any modal inside a height-safe rounded box
// with title/hint embedded in the border and smooth scrolling — works even
// when a phone keyboard leaves only 10–16 rows. pinLine (>=0) keeps a focused
// input/row in view.
func (m *Model) renderScrollableModal(w, h, boxW int, title string, bodyLines []string, footerHint string, pinLine int) string {
	return m.renderListModal(w, h, boxW, title, bodyLines, footerHint, inView{first: pinLine, last: pinLine})
}

// renderListModal is renderScrollableModal for rows of several lines.
func (m *Model) renderListModal(w, h, boxW int, title string, bodyLines []string, footerHint string, keep inView) string {
	avail := modalRoom(h)
	head, _ := wrapLines(keep.head, boxW-4, inView{first: -1})
	availBody := max(2, avail-len(head))
	bodyLines, keep = wrapLines(bodyLines, boxW-4, keep)

	switch {
	case keep.first < 0:
	case keep.top && keep.last < availBody:
		m.modalScroll = 0
	case keep.first < m.modalScroll: // with the line above it, if there is room for that too
		m.modalScroll = max(keep.first-1, min(keep.last+2-availBody, keep.first))
	case keep.last+1 >= m.modalScroll+availBody: // its start, if there is no room for all
		m.modalScroll = min(keep.last+2-availBody, keep.first)
	}
	m.modalScroll = max(0, min(m.modalScroll, len(bodyLines)-availBody))

	visible := append(head, bodyLines[m.modalScroll:min(len(bodyLines), m.modalScroll+availBody)]...)
	for keep.fill && len(visible) < avail {
		visible = append(visible, "")
	}
	badge := scrollBadge(m.modalScroll, availBody, len(bodyLines))
	return m.renderModalBox(w, h, boxW, title, badge, visible, footerHint)
}

// renderPinnedModal is renderScrollableModal with an end that stays on screen
// while the rest scrolls, for what has to be read before it is answered.
func (m *Model) renderPinnedModal(w, h, boxW int, title string, body, end []string, hint string) string {
	out, _ := m.renderPinnedList(w, h, boxW, title, body, end, hint, inView{first: -1})
	return out
}

// renderPinnedList is renderPinnedModal for a list, of which keep stays on
// screen. room is how many lines of the body are.
func (m *Model) renderPinnedList(w, h, boxW int, title string, body, end []string, hint string, keep inView) (out string, room int) {
	avail := max(2, h-2-modalPadV(h)*2)
	body, keep = wrapLines(body, boxW-4, keep)
	end, _ = wrapLines(end, boxW-4, inView{first: -1})
	if most := max(1, avail-3); len(end) > most { // the buttons are at the end of it
		end = end[len(end)-most:]
	}
	room = max(1, avail-len(end)-1)
	switch {
	case keep.first < 0:
	case keep.first < m.modalScroll:
		m.modalScroll = keep.first
	case keep.last >= m.modalScroll+room: // its start, if there is no room for all
		m.modalScroll = min(keep.last+1-room, keep.first)
	}
	m.modalScroll = max(0, min(m.modalScroll, len(body)-room))
	m.modalMore = len(body) > room
	badge := scrollBadge(m.modalScroll, room, len(body))
	lines := append(slices.Clone(body[m.modalScroll:min(len(body), m.modalScroll+room)]), "")
	return m.renderModalBox(w, h, boxW, title, badge, append(lines, end...), hint), room
}

// ---------------------------------------------------------------------------
// Login
// ---------------------------------------------------------------------------

type loginOption struct {
	key   string
	label string
	desc  string
}

func loginOptions() []loginOption {
	return []loginOption{
		{"enter", i18n.T("Sign in with Discord"), i18n.T("The account you use on Anitsu (OAuth2)")},
		{"w", "World Cloud", i18n.T("Public catalog, no login")},
		{"y", i18n.T("Restore Sync"), i18n.T("Get lists/sessions with rclone")},
		{"q", i18n.T("Quit"), ""},
	}
}

func (m *Model) viewLogin(w, h int) string {
	boxW := min(w-2, 62)
	innerW := max(16, boxW-4)
	var lines []string
	lines = append(lines,
		lipgloss.NewStyle().Bold(true).Foreground(colorAccent).Render("✦ aniCLI"),
		styleMuted.Render(i18n.T("Anitsu Cloud in the terminal")),
		"",
	)
	switch {
	case m.authLoading:
		lines = append(lines, styleCyan.Render(i18n.F("%s Checking the saved session…", m.spin())))
	case m.loginURL == "":
		for i, op := range loginOptions() {
			focused := i == m.loginCur
			key := map[string]string{"enter": "Enter", "w": "W", "y": "Y", "q": "Q"}[op.key]
			txt := padRightW(op.label, max(8, innerW-8))
			if focused {
				lines = append(lines, tapRow(i, "enter")+styleAccent.Render(glyphFocusBar)+styleRowFocused.Render(" "+txt)+styleKey.Background(colorHighlight).Render(padRightW(key, 6)))
				if op.desc != "" && h >= 16 {
					lines = append(lines, wrapStyled("  "+styleMuted.Render(op.desc), innerW)...)
				}
			} else {
				lines = append(lines, tapRow(i, "enter")+"  "+styleRowNormal.Render(txt)+styleKey.Render(key))
			}
		}
		if m.loginNote != "" {
			lines = append(lines, "")
			for _, ln := range strings.Split(wrapWords(m.loginNote, innerW), "\n") {
				lines = append(lines, styleAmber.Render(ln))
			}
		}
	default:
		if h >= 16 {
			lines = append(lines, styleCyan.Render(i18n.T("Open the link to authorise it:")))
			for _, ln := range strings.Split(wrapHard(m.loginURL, innerW), "\n") {
				lines = append(lines, styleRowNormal.Render(ln))
			}
			lines = append(lines, "")
		}
		if m.loginNote != "" {
			for _, ln := range strings.Split(wrapWords(m.loginNote, innerW), "\n") {
				lines = append(lines, styleMuted.Render(ln))
			}
		}
		lines = append(lines, wrapStyled(styleRowNormal.Render(i18n.T("Return by hand (URL or code):")), innerW)...)
		m.loginInput.Width = max(12, innerW-3)
		lines = append(lines, inputView(m.loginInput))
	}

	hint := i18n.T("↑↓ Choose · Enter")
	if m.loginURL != "" {
		hint = i18n.T("Enter Confirm · Esc Quit")
	}
	// Keep the bottom (input + hint) visible even on tiny terminals.
	padV := modalPadV(h)
	maxBody := max(3, h-2-padV*2)
	if len(lines) > maxBody {
		lines = lines[len(lines)-maxBody:]
	}
	card := m.renderModalBox(w, h, boxW, "Login", "", lines, hint)
	m.placeWindow(card, w, h)
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, card)
}
