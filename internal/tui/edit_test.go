package tui

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// send makes the container Show on one:, with files as big as their names.
func (d *deleteTest) send(names ...string) {
	d.t.Helper()
	src := filepath.Join(d.t.TempDir(), "Show")
	for _, name := range names {
		p := filepath.Join(src, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(name), 0o644)); err != nil {
			d.t.Fatal(err)
		}
	}
	plan, err := transfer.BuildLocalPlan([]string{src})
	if err != nil {
		d.t.Fatal(err)
	}
	if _, err := archive.Upload(d.t.Context(), nil, plan, transfer.StreamOptions{RemoteDir: "one:Animes", Password: "secret", RcloneBin: d.settings.RcloneBin, RcloneFlags: d.settings.RcloneFlags}, archive.IfExistsAdd); err != nil {
		d.t.Fatal(err)
	}
}

// newEditTest is in what the container Show has.
func newEditTest(t *testing.T) *deleteTest {
	t.Setenv(config.EnvPasswordVar, "")
	d := newDeleteTest(t, "", map[string][]string{"one:Letra S/SG": steins("[Blue]")})
	d.settings.DefaultPassword = "secret"
	d.send("S1/ep1.mkv", "S1/ep2.mkv", "S2/ep3.mkv", "Extras/a.txt", "Extras/b.txt", "readme.txt")
	d.openDir("one:Animes/Letra S")
	d.remoteCur = d.remoteVisIndex("Show.tar.enc")
	d.press("enter", "enter")
	return d
}

// has looks at the container itself, and not at what is on screen.
func (d *deleteTest) has(want ...string) {
	d.t.Helper()
	idx, err := archive.Peek(d.t.Context(), "one:Animes/Letra S/Show.tar.enc", archive.PeekOptions{Password: "secret", RcloneBin: d.settings.RcloneBin, RcloneFlags: d.settings.RcloneFlags})
	if err != nil {
		d.t.Fatal(err)
	}
	var got []string
	for _, e := range idx.Entries {
		if !e.IsDir {
			got = append(got, strings.TrimPrefix(e.Path, "Show/"))
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		d.t.Errorf("the container has %q, want %q", got, want)
	}
}

func (d *deleteTest) focusPeek(p string) {
	d.t.Helper()
	d.peekCur = slices.IndexFunc(d.peekRows, func(r peekRow) bool { return r.Path == p })
	if d.peekCur < 0 {
		d.t.Fatalf("no %q in\n%s", p, screen(d.Model))
	}
}

func (d *deleteTest) typeOver(text string) {
	d.t.Helper()
	d.edit.in.SetValue(text[:len(text)-1])
	d.edit.in.CursorEnd()
	keys(d.Model, text[len(text)-1:])
}

func TestEditInTheContentsOfAContainer(t *testing.T) {
	d := newEditTest(t)
	const target = "one:Animes/Letra S/Show.tar.enc"
	d.shows("Show", "S1", "S2", "Extras", "readme.txt")

	// A folder goes with all that is in it, after it was asked.
	d.focusPeek("Show/Extras")
	d.press("x")
	d.shows("Delete 2 files?", "• Extras/ (2 files)", "Z undoes it until you join the container (J), which is what frees the 24 B.")
	d.press("n")
	if d.modal != ModalRemotePeek || d.peekIndex.Changes() != 0 {
		t.Fatalf("modal %d, %d changes", d.modal, d.peekIndex.Changes())
	}
	d.selected = map[string]bool{
		paths.FormatRemotePartialTarget(target, "Show/Extras/a.txt"):          true,
		paths.FormatRemotePartialTarget(target, "Show/S1/ep1.mkv") + " => To": true,
		paths.FormatRemotePartialTarget(target, "Show/S2/ep3.mkv"):            true,
	}
	d.press("x", "y")
	if d.modal != ModalRemotePeek || d.statusMsg != "2 file(s) deleted in Show.tar.enc · Z undoes it" {
		t.Fatalf("modal %d, %q", d.modal, d.statusMsg)
	}
	d.shows("1 change: Z undoes the last · J frees 24 B")
	d.has("S1/ep1.mkv", "S1/ep2.mkv", "S2/ep3.mkv", "readme.txt")

	// A folder gets another name, and what was chosen in it is still chosen.
	d.focusPeek("Show/S1")
	d.press("m")
	d.shows("Move inside the container", "Move Show/S1", "New path:", "Folders there (Tab/↑↓ · 1): Show/S2/")
	d.typeOver("Show/Season 1")
	d.press("enter")
	d.shows("Season 1", "2 changes: Z undoes the last")
	if row, _ := d.focusedPeekRow(); row.Path != "Show/Season 1" {
		t.Errorf("%q is in focus", row.Path)
	}
	want := []string{paths.FormatRemotePartialTarget(target, "Show/S2/ep3.mkv"), paths.FormatRemotePartialTarget(target, "Show/Season 1/ep1.mkv") + " => To"}
	if got := d.selectedList(); !slices.Equal(got, want) {
		t.Errorf("chosen: %q, want %q", got, want)
	}

	// What can't be is said, and the text stays to be corrected.
	d.focusPeek("Show/readme.txt")
	d.press("m")
	d.typeOver("Show/S2/ep3.mkv")
	d.press("enter")
	d.shows("there already is Show/S2/ep3.mkv")
	if !d.edit.typing || d.peekIndex.Changes() != 2 {
		t.Fatalf("typing %v, %d changes", d.edit.typing, d.peekIndex.Changes())
	}
	d.press("esc")

	// Several go to a folder, which is chosen with Tab, from inside another one.
	d.focusPeek("Show/Season 1")
	d.press("enter", " ", "down", " ", "m")
	d.shows("Move 2 items (2 files)", "To the folder:")
	if want := []string{"Show/", "Show/S2/"}; !slices.Equal(d.edit.sugg, want) { // they are in the other one
		t.Errorf("the folders are %q, want %q", d.edit.sugg, want)
	}
	d.press("tab")
	d.press("tab", "enter")
	d.has("S2/ep1.mkv", "S2/ep2.mkv", "S2/ep3.mkv", "readme.txt")
	if d.peekCurDir != "Show/S2" || len(d.peekSelected) != 0 {
		t.Errorf("in %q, %v marked", d.peekCurDir, d.peekSelected) // Season 1 has nothing left
	}

	// Undoing goes back one by one.
	d.press("Z")
	d.shows("Undo the last change?", "• ep1.mkv goes back to Show/Season 1/ • ep2.mkv goes back to Show/Season 1/")
	d.press("y")
	d.has("S2/ep3.mkv", "Season 1/ep1.mkv", "Season 1/ep2.mkv", "readme.txt")
	d.press("Z")
	d.shows("• Show/Season 1/ (2 files) goes back to Show/S1/")
	d.press("y", "Z")
	d.shows("• Show/Extras/a.txt comes back")
	d.press("y")
	d.has("Extras/a.txt", "Extras/b.txt", "S1/ep1.mkv", "S1/ep2.mkv", "S2/ep3.mkv", "readme.txt")
	d.press("Z")
	if d.modal != ModalRemotePeek || !strings.Contains(d.statusMsg, "there is nothing to undo") {
		t.Errorf("modal %d, %q", d.modal, d.statusMsg)
	}
	d.wantLeft("one:Letra S/SG", "one:Letra S/Show")
	if len(d.selected) != 2 || d.edit.busy != "" || d.deleting != 0 {
		t.Errorf("%v chosen, busy %q, %d deleting", d.selected, d.edit.busy, d.deleting)
	}
}

// The folder on screen may be the one that moves, by way of what is in it.
func TestEditFollowsTheFolderOnScreen(t *testing.T) {
	d := newEditTest(t)
	d.focusPeek("Show/S1")
	d.press("enter", "a")
	if got := d.peekChosen(); !slices.Equal(got, []string{"Show/S1/ep1.mkv", "Show/S1/ep2.mkv"}) {
		t.Errorf("in the folder: %q", got) // the folder on screen isn't moved itself
	}
	d.press("x", "y")
	if d.peekCurDir != "Show" {
		t.Errorf("in %q", d.peekCurDir)
	}
	d.press("a")
	if got := d.peekChosen(); !slices.Equal(got, []string{"Show/Extras", "Show/readme.txt", "Show/S2"}) {
		t.Errorf("all: %q", got)
	}
	d.press("x")
	if d.modal != ModalRemotePeek || !strings.Contains(d.statusMsg, "nothing would be left in Show.tar.enc") {
		t.Errorf("modal %d, %q", d.modal, d.statusMsg)
	}
}

func TestJoinFromTheContentsOfAContainer(t *testing.T) {
	d := newEditTest(t)
	roomy(d.Model, map[string]int64{"one:Animes": 4, "two:Animes": 9})
	d.focusPeek("Show/Extras")
	d.press("x", "y", "J")
	if d.modal != ModalMove {
		t.Fatalf("modal %d, %q", d.modal, d.statusMsg)
	}
	d.shows("Join into a single file", "Show.tar.enc")
	d.press("esc")
	if d.modal != ModalRemotePeek {
		t.Fatalf("Esc goes to %d", d.modal)
	}
}

// While something is being saved nothing else is begun, and what comes back
// then is of its own container, whatever is on screen.
func TestEditOneAtATime(t *testing.T) {
	d := newEditTest(t)
	d.focusPeek("Show/Extras")
	keys(d.Model, "x")
	saving := keys(d.Model, "y")
	d.shows("Saving the change…")
	for _, k := range []string{"x", "m", "Z", "J"} {
		keys(d.Model, k)
		if d.modal != ModalRemotePeek || d.edit.typing || !strings.Contains(d.statusMsg, "still being saved") {
			t.Fatalf("%s: modal %d, typing %v, %q", k, d.modal, d.edit.typing, d.statusMsg)
		}
	}
	d.quitCmd()
	d.shows("It is still deleting, moving or restoring what you asked for")
	d.press("n", "esc")
	other := &archive.ArchiveIndex{Target: "one:X.tar.enc", Entries: []crypto.TarEntryMeta{{Path: "X/a", Size: 1}}}
	d.modal, d.peekTarget, d.peekIndex = ModalRemotePeek, other.Target, other
	follow(d.Model, saving)
	if d.peekIndex != other {
		t.Error("the other container's list was replaced")
	}
	d.has("S1/ep1.mkv", "S1/ep2.mkv", "S2/ep3.mkv", "readme.txt")
}

func TestEditNotWhileInUse(t *testing.T) {
	d := newEditTest(t)
	const target = "one:Animes/Letra S/Show.tar.enc"
	play, _ := d.addJob(jobKindPlay, "▶ Show")
	play.uses = []string{paths.FormatRemotePartialTarget(target, "Show/S1/ep1.mkv")}
	d.focusPeek("Show/S1")
	d.press("x")
	if d.modal != ModalRemotePeek || !strings.Contains(d.statusMsg, "Can't delete that") {
		t.Errorf("modal %d, %q", d.modal, d.statusMsg)
	}
	d.focusPeek("Show/S2") // nothing plays from it
	d.press("x")
	d.shows("Delete 1 file?")
}

// A torrent's files can't be changed.
func TestEditNotInATorrent(t *testing.T) {
	m := muxTestModel(t, 42, 37)
	idx := &archive.ArchiveIndex{Target: "nyaa:12", Entries: []crypto.TarEntryMeta{{Path: "A/1.mkv", Size: 1}, {Path: "A/2.mkv", Size: 1}}}
	m.modal, m.peekOf, m.nyaaPeekSource, m.peekTarget, m.peekIndex, m.peekSelected = ModalRemotePeek, peekTorrent, "nyaa:12", "nyaa:12", idx, map[string]bool{}
	m.rebuildPeekRows()
	for _, k := range []string{"x", "m", "Z", "J"} {
		keys(m, k)
		if m.modal != ModalRemotePeek || m.edit.typing {
			t.Fatalf("%s: modal %d, typing %v", k, m.modal, m.edit.typing)
		}
	}
}

// peekMoveScreen is the window that asks where to, for a container with folders.
func peekMoveScreen(m *Model, marked ...string) {
	idx := &archive.ArchiveIndex{Target: "g:A/Ano.tar.enc"}
	for _, p := range []string{"[Group] A rather long name of a release (BD 1080p HEVC Opus) [Dual Audio]/Season 01/01.mkv", "S1/01.mkv", "S1/02.mkv", "S2/01.mkv", "Extras/NC/op.mkv", "extra.mkv"} {
		idx.Entries = append(idx.Entries, crypto.TarEntryMeta{Path: "Ano/" + p, Size: 1 << 30})
	}
	m.modal, m.peekName, m.peekTarget, m.peekIndex, m.peekCurDir = ModalRemotePeek, "Ano.tar.enc", idx.Target, idx, "Ano"
	m.peekSelected = map[string]bool{}
	for _, p := range marked {
		m.peekSelected[p] = true
	}
	m.rebuildPeekRows()
	keys(m, "m")
}

func TestTapsWhereToMove(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		for _, dim := range [][2]int{{42, 37}, {42, 21}} {
			m := muxTestModel(t, dim[0], dim[1])
			peekMoveScreen(m, "Ano/extra.mkv", "Ano/S1/01.mkv")
			if !m.edit.typing {
				t.Fatalf("not asked:\n%s", screen(m))
			}
			keys(m, "tab")
			if got := m.edit.in.Value(); got != "Ano/" {
				t.Fatalf("Tab picks %q", got)
			}
			tap(m, 10, rowOf(t, m, "Ano/Extras/")) // the row below it
			if got := m.edit.in.Value(); got != "Ano/Extras/" {
				t.Errorf("%v: a tap picks %q", dim, got)
			}
			// Another text is another destination, and not the folder's.
			m.Update(keyMsgFromString("X"))
			if m.edit.at != -1 || m.edit.in.Value() != "Ano/Extras/X" {
				t.Errorf("%v: at %d with %q", dim, m.edit.at, m.edit.in.Value())
			}
		}
	})
}

// Folders that look alike once their beginning is cut are shown whole.
func TestFoldersToMoveToAreToldApart(t *testing.T) {
	m := muxTestModel(t, 42, 37)
	m.peekIndex = &archive.ArchiveIndex{}
	for _, p := range []string{"[Group] Ano (BD 1080p HEVC Opus) [Dual Audio]/Extras", "[Group] Bo (BD 1080p HEVC Opus) [Dual Audio]/Extras", "Short"} {
		m.peekIndex.Entries = append(m.peekIndex.Entries, crypto.TarEntryMeta{Path: "X/" + p + "/a.mkv", Size: 1})
	}
	m.modal, m.peekSelected, m.peekCurDir = ModalRemotePeek, map[string]bool{}, "X/Short"
	m.rebuildPeekRows()
	keys(m, "m")
	wantOnScreen(t, m, "X/[Group] Ano (BD 1080p HEVC Opus) [Dual Audio]/Extras/", "X/[Group] Bo (BD 1080p HEVC Opus) [Dual Audio]/Extras/")
}

func TestQuestionMarkIsTextWhereToMove(t *testing.T) {
	m := muxTestModel(t, 42, 37)
	peekMoveScreen(m)
	m.View()
	keys(m, "?", "q")
	if !m.edit.typing || !strings.HasSuffix(m.edit.in.Value(), "?q") {
		t.Errorf("typing %v: %q", m.edit.typing, m.edit.in.Value())
	}
	keys(m, "esc")
	if m.modal != ModalRemotePeek || m.edit.typing {
		t.Errorf("modal %d, typing %v", m.modal, m.edit.typing)
	}
	m.View()
	keys(m, "?")
	for _, says := range []string{"moves or renames what is marked, or in focus", "deletes what is marked, or in focus"} {
		if !strings.Contains(strings.Join(strings.Fields(strings.ReplaceAll(screen(m), "│", " ")), " "), i18n.T(i18n.Text(says))) {
			t.Errorf("no %q in\n%s", says, screen(m))
		}
	}
}
