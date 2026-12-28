package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/anitsu/anitsutest"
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

// rest is what a finger does between two taps that aren't one double tap.
func rest(m *Model) {
	m.lastClickRow = -1
	m.lastTap.at = m.lastTap.at.Add(-doubleTapWindow)
}

// assertTaps taps each row of the open window, which has to take the focus, and
// looks at the keys on its edge.
func assertTaps(t *testing.T, m *Model, name string) {
	t.Helper()
	view := m.View()
	if strings.Contains(view, markStart) {
		t.Errorf("%s: the terminal gets the marks of taps:\n%q", name, view)
	}
	win := m.frame.win
	if len(win.lines) == 0 {
		if m.modal != ModalNone {
			t.Errorf("%s: no window to tap", name)
		}
		return
	}
	lines := strings.Split(ansi.Strip(view), "\n")
	at := func(line int) string { return cutPlain(lines[win.y0+line], win.x0, win.x0+win.w) }
	if top, end := at(0), at(len(win.lines)-1); !strings.HasPrefix(top, "╭") || !strings.HasSuffix(top, "╮") || !strings.HasPrefix(end, "╰") || !strings.HasSuffix(end, "╯") {
		t.Fatalf("%s: the window isn't there:\n%s\n%s", name, top, end)
	}

	// The hint: each part of it begins with a key, and is there to be tapped.
	hint := strings.TrimRight(strings.TrimPrefix(strings.TrimSuffix(at(len(win.lines)-1), "╯"), "╰─ "), "─ ")
	var keys []string
	for _, z := range win.lines[len(win.lines)-1].zones {
		keys = append(keys, z.key)
		if z.x0 < 0 || z.x1 > win.w || z.x0 >= z.x1 {
			t.Errorf("%s: %q goes from %d to %d of %d", name, z.key, z.x0, z.x1, win.w)
		}
		if k := keyMsgFromString(z.key); k.String() != z.key {
			t.Errorf("%s: %q types %q", name, z.key, k)
		}
	}
	parts, _ := hintParts(hint)
	for _, p := range parts {
		if keysIn(p) == nil && !strings.HasSuffix(p, "…") {
			t.Errorf("%s: %q isn't a key, in %q", name, p, hint)
		}
	}
	if !slices.Contains(keys, "esc") && !slices.Contains(keys, "enter") {
		t.Errorf("%s: no way out in %q: %q", name, hint, keys)
	}

	// What has the focus is a row, but where it is all that there is.
	alone := slices.ContainsFunc([]string{"export", "palette", "mal code", "peek password", "compare, typing", "remotes adding", "new drive, looking", "new drive, asking", "new drive, being made"},
		func(window string) bool { return strings.HasPrefix(name, window) })
	for i, l := range win.lines {
		text := strings.TrimLeft(cutPlain(at(i), 1, win.w-1), " ")
		if (strings.HasPrefix(text, "› ") || strings.HasPrefix(text, "┃ ")) && !alone && l.row == noRow && len(l.zones) == 0 {
			t.Errorf("%s: %q isn't a row", name, text)
		}
	}

	place, seen := m.tapPlace(), map[int]bool{noRow: true, rowBack: true}
	for i := range win.lines {
		row := m.frame.win.lines
		if i >= len(row) || seen[row[i].row] {
			continue
		}
		id := row[i].row
		seen[id] = true
		if _, button := row[i].zone(win.w / 2); button {
			continue
		}
		rest(m)
		tap(m, m.frame.win.x0+win.w/2, m.frame.win.y0+i)
		if m.tapPlace() != place {
			t.Fatalf("%s: one tap on row %d did something:\n%s", name, id, screen(m))
		}
		lines = strings.Split(ansi.Strip(m.View()), "\n")
		first := slices.IndexFunc(m.frame.win.lines, func(l tapLine) bool { return l.row == id })
		if first < 0 {
			t.Errorf("%s: row %d is gone:\n%s", name, id, screen(m))
			continue
		}
		text := strings.TrimLeft(cutPlain(lines[m.frame.win.y0+first], m.frame.win.x0+1, m.frame.win.x0+win.w-1), " ")
		typed := id == 0 && (m.modal == ModalEditSetting || m.modal == ModalRemotes && m.remotes.adding) // the field above the choices
		if !typed && !strings.ContainsAny(cutPlain(text, 0, 1), "›┃▸>"+glyphFocusBar) {
			t.Errorf("%s: row %d, tapped, has no focus: %q", name, id, text)
		}
	}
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
		// So does a key at the edge, instead of being typed.
		keys(m, "/")
		tapText(t, m, "P:▶", 1)
		if m.peekFilterMode || m.peekFilterIn.Value() != "" {
			t.Errorf("typed %q", m.peekFilterIn.Value())
		}
		m.modal = ModalRemotePeek
		m.peekCur = 1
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
	}
}

// Each row of each window takes the focus, and each key at its edge is there.
func TestTapsInEveryWindow(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		for _, sc := range narrowScreens(t) {
			for i, dim := range [][2]int{{42, 37}, {42, 21}, {100, 34}} {
				if i > 0 && !inEnglish() { // only the hints are other ones, and are the same at any height
					continue
				}
				assertTaps(t, sc.draw(t, dim[0], dim[1]), fmt.Sprintf("%s, %d by %d", sc.name, dim[0], dim[1]))
			}
		}
	})
}

// The keys that a text tells of, and what of it counts as each.
func TestKeysInTexts(t *testing.T) {
	for text, want := range map[string]string{
		"↵ Start":          "↵ Start=enter",
		"[Enter] Save":     "[Enter] Save=enter",
		"[Esc/i] Close":    "[Esc=esc /= i=i ] Close=esc",
		"←→ Choose":        "←=left → Choose=right",
		"↑↓":               "↑=up ↓=down",
		"↑↓ Previous/next": "↑=up ↓ Previous/next=down",
		"v/a/l Tracks":     "v=v /= a=a /= l=l  Tracks=",
		"+/s:Sel":          "+=+ /= s=s :Sel=+",
		"Ent:Ok":           "Ent:Ok=enter",
		"/ Filter":         "/ Filter=/",
		"/:Filter":         "/:Filter=/",
		"[Ctrl+L] Layout":  "[Ctrl+L] Layout=ctrl+l",
		"^L Layout":        "^L Layout=ctrl+l",
		"Spc + c":          "Spc + c= ",
		"[Space] Change":   "[Space] Change= ",
		"P:▶":              "P:▶=P",
		"? More":           "? More=?",
		"⠋ Adding…":        "",
		"Esc":              "Esc=esc",
		"Whatever this is": "",
		"and/or":           "",
		"":                 "",
	} {
		var got []string
		for _, k := range keysIn(text) {
			got = append(got, k.text+"="+k.key)
		}
		if got := strings.Join(got, " "); got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
	for hint, want := range map[string]string{
		"↵ Start · Esc":             "0-9 enter, 10-15 esc", // with the space beside them
		"Ent:Open b:✓ Esc":          "1-9 enter, 10-13 b, 14-17 esc",
		"Esc Back to the sources":   "1-24 esc",
		"Spc + c Ent:Ok Esc":        "1-4  , 5-6 +, 7-8 c, 9-15 enter, 16-19 esc",
		"⠋ Adding… · Esc":           "12-17 esc",
		"n:Dir r:Ren":               "1-6 n, 7-12 r",
		"":                          "",
		"v/a/l Tracks · x Take off": "0-2 v, 3-4 a, 5-7 l, 15-27 x",
	} {
		var got []string
		for _, z := range hintZones(hint, 1) {
			got = append(got, fmt.Sprintf("%d-%d %s", z.x0, z.x1, z.key))
		}
		if got := strings.Join(got, ", "); got != want {
			t.Errorf("%q: %q, want %q", hint, got, want)
		}
	}
}

// Marks are taken out of what is shown, and a button that goes on in the next line
// is one in both.
func TestTapMarks(t *testing.T) {
	line := tapRow(3, "enter") + "ab " + styleKey.Render(tapKey("s", "日本 sends it all")) + " · " + tapHint("x deletes · more")
	if w := ansi.StringWidth(line); w != 39 {
		t.Errorf("the marks take room: %d", w)
	}
	var texts, taps []string
	for _, l := range wrapStyled(line, 14) {
		plain, is := readMarks(l, 2)
		texts = append(texts, strings.TrimRight(ansi.Strip(plain), " "))
		taps = append(taps, fmt.Sprint(is.row, is.key, is.zones))
	}
	if got, want := strings.Join(texts, "|"), "ab 日本 sends|it all · x|deletes · more"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	if got, want := strings.Join(taps, "|"), "3enter[{5 15 s}]|3enter[{2 8 s} {11 12 x}]|3enter[{2 9 x}]"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	lines, _ := wrapLines([]string{line, rowsEnd + "x"}, 14, inView{first: -1})
	for i, want := range []int{3, 3, 3, noRow} {
		if _, is := readMarks(lines[i], 0); is.row != want {
			t.Errorf("line %d is of row %d, want %d", i, is.row, want)
		}
	}
}

// tapText taps the text, once or twice, wherever it is in the window.
func tapText(t *testing.T, m *Model, text string, times int) {
	t.Helper()
	rest(m)
	y := rowOf(t, m, text)
	l := strings.Split(ansi.Strip(m.View()), "\n")[y]
	before, _, _ := strings.Cut(l, text)
	for range times {
		tap(m, ansi.StringWidth(before)+ansi.StringWidth(text)/2, y)
	}
}

// In a form two taps change what a row is for, and never start the job.
func TestTapsInForms(t *testing.T) {
	for _, dim := range [][2]int{{42, 37}, {100, 40}} {
		m := muxTestModel(t, dim[0], dim[1])
		m.settings.ExtraRemotes = []string{"ex:Animes"}
		m.openStreamModal([]string{"Animes/Letra A/Ano"}, false)
		was := m.streamReencode
		tapText(t, m, "Re-enc FFmpeg", 1)
		if m.streamFocus != 5 || m.streamReencode != was {
			t.Errorf("%v: one tap: focus %d, %v\n%s", dim, m.streamFocus, m.streamReencode, screen(m))
		}
		tapText(t, m, "Re-enc FFmpeg", 2)
		if m.streamFocus != 5 || m.streamReencode == was {
			t.Errorf("%v: two taps: focus %d, %v", dim, m.streamFocus, m.streamReencode)
		}
		to := m.streamRemoteIn.Value()
		tapText(t, m, m.destinationLabel(), 2)
		if m.streamFocus != 1 || m.streamRemoteIn.Value() == to {
			t.Errorf("%v: the remote is still %q, focus %d", dim, to, m.streamFocus)
		}
		tapText(t, m, "Layout: ", 1) // the row, not the key at the edge
		if at, _, _, _ := m.streamExtraFocusIndices(); m.modal != ModalStream || m.streamFocus != at && !m.selLayoutMode {
			t.Errorf("%v: modal %d, focus %d", dim, m.modal, m.streamFocus)
		}
		if len(m.jobs) != 0 {
			t.Fatalf("%v: a tap started it", dim)
		}
	}
}

// The keys at the edge of a form do what they say wherever the focus is.
func TestTapsAtTheEdgeOfForms(t *testing.T) {
	m := muxTestModel(t, 100, 40)
	m.openAppSyncModal(false)
	change := func(row int) (string, int, bool) {
		m.focusRow(row)
		tapText(t, m, "[Space] Change", 1)
		return m.syncPassIn.Value(), m.syncModeIdx, m.syncLists
	}
	pass, mode, lists := m.syncPassIn.Value(), m.syncModeIdx, m.syncLists
	if v, _, _ := change(1); v != pass {
		t.Errorf("a space was typed: %q", v)
	}
	if _, i, _ := change(2); i == mode {
		t.Error("the mode is as it was")
	}
	if _, _, on := change(3); on == lists {
		t.Error("the lists are as they were")
	}

	// With the focus on what opens the layout, Enter would open it.
	for _, open := range []func(){
		func() { m.openStreamModal([]string{"Animes/Letra A/Ano"}, false) },
		func() { m.openDownloadModal([]string{"Animes/Letra A/Ano"}) },
	} {
		open()
		tapText(t, m, "Layout: ", 1)
		focus := m.streamFocus
		if m.modal == ModalDownload {
			focus = m.dlFocus
		}
		m.leaveLayoutRow()
		if now := map[ModalKind]int{ModalStream: m.streamFocus, ModalDownload: m.dlFocus}[m.modal]; now != focus-1 {
			t.Errorf("window %d: the focus went from %d to %d", m.modal, focus, now)
		}
		tapText(t, m, "Layout: ", 2)
		if !m.selLayoutMode || m.modal != ModalSelection {
			t.Errorf("two taps don't open the layout: %d", m.modal)
		}
		m.selLayoutMode, m.modal = false, ModalNone
	}
	m.settings.DownloadDir = t.TempDir()
	m.client = anitsutest.Serve(t, map[string][]byte{"Animes/Letra A/Ano/01.mkv": []byte("x")}).Client
	m.openDownloadModal([]string{"Animes/Letra A/Ano"})
	tapText(t, m, "Layout: ", 1)
	if tapText(t, m, "[Enter] Download", 1); len(m.jobs) != 1 {
		t.Fatalf("no download, in window %d", m.modal)
	}
	waitJob(t, m, m.jobs[0])
}

// In a list two taps do what Enter does, and one tap on a key what the key does.
func TestTapsInLists(t *testing.T) {
	m := muxTestModel(t, 42, 37)
	m.settings.DefaultRemote, m.settings.ExtraRemotes = "gdrive:Animes", []string{"ex:Animes"}

	m.openPalette()
	keys(m, "h", "e", "l", "p")
	_ = m.View()
	y := m.frame.win.y0 + slices.IndexFunc(m.frame.win.lines, func(l tapLine) bool { return l.row == 0 })
	tap(m, 20, y)
	if tap(m, 20, y); m.modal != ModalHelp {
		t.Fatalf("the palette opened %d\n%s", m.modal, screen(m))
	}
	tapText(t, m, "Esc ─", 1)
	if m.modal != ModalNone {
		t.Fatalf("Esc at the edge leaves %d", m.modal)
	}

	follow(m, m.openRemotes())
	tapText(t, m, "ex:Animes", 1)
	if m.remotes.cur != 1 || m.settings.DefaultRemote != "gdrive:Animes" {
		t.Errorf("row %d, default %q", m.remotes.cur, m.settings.DefaultRemote)
	}
	tapText(t, m, "ex:Animes", 2)
	if m.settings.DefaultRemote != "ex:Animes" {
		t.Errorf("two taps leave %q as the default:\n%s", m.settings.DefaultRemote, screen(m))
	}
}

// What a tap does at once, and can't be undone, is asked first.
func TestTapsThatAsk(t *testing.T) {
	m := muxTestModel(t, 100, 40)
	m.malConnected = true
	m.openMALEditFor(1, "Ano", 12, nil)
	press := func(key string) {
		t.Helper()
		_ = m.View()
		rest(m)
		for i, l := range m.frame.win.lines {
			for _, z := range l.zones {
				if z.key == key {
					tap(m, m.frame.win.x0+z.x0+1, m.frame.win.y0+i)
					return
				}
			}
		}
		t.Fatalf("no key %q:\n%s", key, screen(m))
	}
	press("ctrl+d")
	wantOnScreen(t, m, "Take it off your MAL list?", "Ano")
	press("n")
	if m.modal != ModalMALEdit {
		t.Fatalf("back in %d", m.modal)
	}
	press("ctrl+d")
	if press("y"); m.modal == ModalConfirm {
		t.Error("it still asks")
	}

	m = muxTestModel(t, 100, 40)
	m.openMux(ModalNone, nil, false)
	m.mux.preset = "Mine"
	m.mux.setFocus(mfPreset)
	press("x")
	wantOnScreen(t, m, "Delete the preset?", "Mine")
	press("n")
	if m.modal != ModalMux || m.mux.preset != "Mine" {
		t.Errorf("modal %d, preset %q", m.modal, m.mux.preset)
	}
}

// Taps come in twos and threes. What wasn't there when the finger went for it
// isn't tapped.
func TestStrayTaps(t *testing.T) {
	m := muxTestModel(t, 42, 37)
	yes := 0
	ask := func() {
		m.openConfirm(confirmState{title: "Sure?", yesLabel: "Yes", onYes: func() tea.Cmd { yes++; return nil }})
	}
	ask()
	y := rowOf(t, m, "Yes")
	m.modal = ModalNone
	rest(m)
	tap(m, 5, 20) // on nothing
	ask()         // and what it did opens a question
	x := strings.Index(ansi.Strip(strings.Split(m.View(), "\n")[y]), "Yes") / 2
	for range 3 {
		if tap(m, x, y); yes != 0 || m.modal != ModalConfirm {
			t.Fatalf("a quick tap answered: %d, modal %d", yes, m.modal)
		}
	}
	rest(m)
	tapText(t, m, "Yes", 1)
	if yes != 1 || m.modal != ModalNone {
		t.Errorf("answered %d times, modal %d", yes, m.modal)
	}

	// A double tap on a button is one, but on an arrow it is two.
	m = backupModel(t, 42, 37)
	follow(m, keys(m, "D"))
	b := &m.backup
	tapText(t, m, "Incomplete", 1)
	if b.section != backupPartial {
		t.Fatalf("section %d", b.section)
	}
	m.Update(tea.WindowSizeMsg{Width: 42, Height: 21})
	b.section = backupMissing
	rest(m)
	y = rowOf(t, m, "‹ Missing")
	at := strings.Index(strings.Split(ansi.Strip(m.View()), "\n")[y], "‹")
	x = len([]rune(strings.Split(ansi.Strip(m.View()), "\n")[y][:at])) + 18 // on the › of the longest name
	for i := range 2 * int(backupSections) {
		if tap(m, x, y); int(b.section) != (i+1)%int(backupSections) {
			t.Fatalf("tap %d leads to section %d:\n%s", i, b.section, screen(m))
		}
	}
	for i := range int(backupSections) {
		if tap(m, x-17, y); int(b.section) != int(backupSections)-1-i {
			t.Fatalf("tap %d back leads to section %d:\n%s", i, b.section, screen(m))
		}
	}
	tapText(t, m, "? More", 2)
	if !m.more.open {
		t.Error("two taps on ? undo each other")
	}
	if tapText(t, m, "? Back", 1); m.more.open {
		t.Error("the keys are still there")
	}
}

// What makes a tap a stray one, each by itself.
func TestStrayTapRules(t *testing.T) {
	win := func(zones ...hitZone) tapWindow {
		return tapWindow{x0: 10, y0: 5, w: 30, lines: []tapLine{{row: 0, key: "enter"}, {row: noRow, zones: zones}}}
	}
	yes, no, more := hitZone{2, 8, "y"}, hitZone{12, 18, "n"}, hitZone{2, 8, "right"}
	type at struct{ x, y int }
	for name, c := range map[string]struct {
		before, after tapWindow
		first, second at
		button        bool
		want          bool
	}{
		"twice on a row":                      {win(yes), win(yes), at{15, 5}, at{15, 5}, false, false},
		"twice on a button":                   {win(yes), win(yes), at{14, 6}, at{15, 6}, true, true},
		"twice on an arrow":                   {win(more), win(more), at{14, 6}, at{14, 6}, false, false},
		"on one button and then on the other": {win(yes, no), win(yes, no), at{14, 6}, at{24, 6}, true, false},
		"on the same button, elsewhere":       {win(yes), win(yes), at{12, 6}, at{17, 6}, true, false},
		"on a button that wasn't there":       {win(), win(yes), at{14, 6}, at{14, 6}, false, true},
		"on one that was another":             {win(no), win(hitZone{12, 18, "y"}), at{24, 6}, at{24, 6}, false, true},
	} {
		m := &Model{}
		m.frame.win = c.before
		if m.strayTap(c.first.x, c.first.y) {
			t.Fatalf("%s: the first tap is a stray one", name)
		}
		m.lastTap.button = c.button
		m.frame.win = c.after
		if got := m.strayTap(c.second.x, c.second.y); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
		if again := m.strayTap(c.second.x, c.second.y); c.want && !again {
			t.Errorf("%s: a third one counts", name)
		}
		m.lastTap.at = m.lastTap.at.Add(-doubleTapWindow)
		if m.strayTap(c.second.x, c.second.y) {
			t.Errorf("%s: nor does one after a rest", name)
		}
	}
	m := &Model{}
	m.strayTap(3, 3)
	if m.modal = ModalConfirm; !m.strayTap(9, 9) {
		t.Error("a tap counts in a window that wasn't there")
	}
}

// Beside a window there is nothing to tap, and the wheel, which is a finger that
// slides on a phone, goes through the rows, or the text where there are none.
func TestTapsAroundWindows(t *testing.T) {
	wheel := func(m *Model, b tea.MouseButton) {
		_ = m.View()
		m.Update(tea.MouseMsg{X: 5, Y: 9, Button: b, Action: tea.MouseActionPress})
	}
	m := muxTestModel(t, 100, 40)
	m.openPalette()
	_ = m.View()
	win := m.frame.win
	for _, p := range [][2]int{{0, 0}, {win.x0 - 1, win.y0 + 4}, {win.x0 + win.w, win.y0 + 4}, {win.x0 + 9, win.y0 - 1}, {win.x0 + 9, win.y0 + len(win.lines)}} {
		rest(m)
		if tap(m, p[0], p[1]); m.modal != ModalPalette || m.paletteCur != 0 {
			t.Fatalf("a tap at %v did something: modal %d, row %d", p, m.modal, m.paletteCur)
		}
	}
	wheel(m, tea.MouseButtonWheelDown)
	wheel(m, tea.MouseButtonWheelDown)
	if wheel(m, tea.MouseButtonWheelUp); m.paletteCur != 1 {
		t.Errorf("the wheel leads to row %d", m.paletteCur)
	}
	m.modal, m.modalScroll = ModalHelp, 0
	wheel(m, tea.MouseButtonWheelDown)
	wheel(m, tea.MouseButtonWheelDown)
	if wheel(m, tea.MouseButtonWheelUp); m.modalScroll != 1 {
		t.Errorf("the help scrolled to %d", m.modalScroll)
	}
	rest(m)
	for _, z := range m.frame.footerHits {
		if z.key == "esc" {
			tap(m, z.x0+1, m.frame.footerY)
		}
	}
	if m.modal != ModalNone {
		t.Errorf("Esc at the bottom leaves %d:\n%s", m.modal, screen(m))
	}
}
