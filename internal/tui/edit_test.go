package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
	"anicli-tui/internal/transfer/mkvtest"
)

// send makes the container Show on one:, with files as big as their names.
func (d *deleteTest) send(names ...string) {
	d.t.Helper()
	files := make(map[string][]byte)
	for _, name := range names {
		files[name] = []byte(name)
	}
	d.sendFiles(files)
}

func (d *deleteTest) sendFiles(files map[string][]byte) {
	d.t.Helper()
	src := filepath.Join(d.t.TempDir(), "Show")
	for name, has := range files {
		p := filepath.Join(src, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, has, 0o644)); err != nil {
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

const (
	mergedDir  = "Show.S01.1080p.BluRay.Opus2.0.x265-Me"
	mergedDir2 = "[Me] Show S02 (BDRip 1080p x264 FLACx2)"
	rightDir   = "[Me] Show S01 (1080p BluRay Opus2.0 x265)"
	rightDir2  = "[Me] Show S02 (BDRip 1080p x264 FLAC)"
)

// newNamesTest is in a container with seasons that were merged by earlier versions, one
// with dots and one that tells of a track that was left out.
func newNamesTest(t *testing.T) *deleteTest {
	t.Setenv(config.EnvPasswordVar, "")
	d := newDeleteTest(t, "", map[string][]string{"one:Letra S/SG": steins("[Blue]")})
	d.settings.DefaultPassword, d.settings.MuxTag = "secret", "Me"
	files := map[string][]byte{"[G] Show - 01 (1080p FLACx2).mkv": mkvtest.Video(9, "jpn A_FLAC"), "readme.txt": []byte("1")}
	for i := 1; i <= 5; i++ {
		files[fmt.Sprintf("%s/Show.S01E%02d.1080p.BluRay.Opus2.0.x265-Me.mkv", mergedDir, i)] = mkvtest.Video(10+i, "jpn A_OPUS")
		files[fmt.Sprintf("%s/[Me] Show - S02E%02d (BDRip 1080p x264 FLACx2) [0A1B2C%02d].mkv", mergedDir2, i, i)] = mkvtest.Video(20+i, "jpn A_FLAC")
	}
	d.sendFiles(files)
	d.openDir("one:Animes/Letra S")
	d.remoteCur = d.remoteVisIndex("Show.tar.enc")
	d.press("enter", "enter")
	return d
}

func namesOf(right bool) (out []string) {
	for i := 1; i <= 5; i++ {
		if right {
			out = append(out, fmt.Sprintf("%s/[Me] Show - S01E%02d (1080p BluRay Opus2.0 x265).mkv", rightDir, i), fmt.Sprintf("%s/[Me] Show - S02E%02d (BDRip 1080p x264 FLAC) [0A1B2C%02d].mkv", rightDir2, i, i))
		} else {
			out = append(out, fmt.Sprintf("%s/Show.S01E%02d.1080p.BluRay.Opus2.0.x265-Me.mkv", mergedDir, i), fmt.Sprintf("%s/[Me] Show - S02E%02d (BDRip 1080p x264 FLACx2) [0A1B2C%02d].mkv", mergedDir2, i, i))
		}
	}
	out = append(out, "[G] Show - 01 (1080p FLACx2).mkv", "readme.txt")
	slices.Sort(out)
	return out
}

// What earlier versions merged gets the names of today with one question, and Z takes
// all of it back.
func TestRightNamesInTheContents(t *testing.T) {
	d := newNamesTest(t)
	const target = "one:Animes/Letra S/Show.tar.enc"
	d.shows("5 merged file(s) named as earlier versions did: N renames them")
	d.selected = map[string]bool{paths.FormatRemotePartialTarget(target, "Show/"+mergedDir+"/Show.S01E03.1080p.BluRay.Opus2.0.x265-Me.mkv"): true}
	d.focusPeek("Show/" + mergedDir)

	reading := keys(d.Model, "N")
	d.shows("Reading the audio of the merged files (10)…")
	if d.edit.busy != "" || keys(d.Model, "N") != nil {
		t.Error("it is being changed, or read twice")
	}
	follow(d.Model, reading)
	d.shows("Give 10 files new names?",
		"• "+mergedDir2+"/ → "+rightDir2+"/", "• [Me] Show - S02E01 (BDRip 1080p x264 FLACx2) [0A1B2C01].mkv → [Me] Show - S02E01 (BDRip 1080p x264 FLAC) [0A1B2C01].mkv and 4 more",
		"→ "+rightDir+"/", "→ [Me] Show - S01E01 (1080p BluRay Opus2.0 x265).mkv and 4 more",
		"Nothing is sent again, and Z undoes it until you join the container (J).")
	d.press("n")
	d.has(namesOf(false)...)

	d.press("N", "y")
	if d.modal != ModalRemotePeek || d.statusMsg != "the names in Show.tar.enc are right now · Z undoes it" {
		t.Fatalf("modal %d, %q", d.modal, d.statusMsg)
	}
	d.has(namesOf(true)...)
	d.shows("1 change: Z undoes the last")
	if d.edit.dotted != 0 || d.edit.merged != 10 {
		t.Errorf("still offered for %d of %d:\n%s", d.edit.dotted, d.edit.merged, screen(d.Model))
	}
	if row, _ := d.focusedPeekRow(); row.Path != "Show/"+rightDir {
		t.Errorf("%q is in focus", row.Path)
	}
	if want := []string{paths.FormatRemotePartialTarget(target, "Show/"+rightDir+"/[Me] Show - S01E03 (1080p BluRay Opus2.0 x265).mkv")}; !slices.Equal(d.selectedList(), want) {
		t.Errorf("chosen: %q, want %q", d.selectedList(), want)
	}
	d.press("N")
	if d.modal != ModalRemotePeek || d.statusMsg != "The names of the merged files are right already" {
		t.Errorf("modal %d, %q", d.modal, d.statusMsg)
	}
	d.press("Z", "y")
	d.has(namesOf(false)...)
	d.shows("5 merged file(s) named as earlier versions did")
}

// What is read comes back to the container that it is of, and never as a question in the
// middle of something else.
func TestRightNamesThatComeLate(t *testing.T) {
	d := newNamesTest(t)
	for what, c := range map[string]struct{ open, back []string }{
		"where to move":  {[]string{"m"}, []string{"esc"}},
		"the filter":     {[]string{"/"}, []string{"esc"}},
		"another window": {[]string{"I"}, []string{"esc"}},
	} {
		reading := keys(d.Model, "N")
		keys(d.Model, c.open...)
		follow(d.Model, reading)
		if d.modal == ModalConfirm || d.statusMsg != "The new names are ready: N shows them" {
			t.Fatalf("%s: modal %d, %q", what, d.modal, d.statusMsg)
		}
		keys(d.Model, c.back...)
		if cmd := keys(d.Model, "N"); cmd != nil || d.modal != ModalConfirm {
			t.Fatalf("%s: modal %d, read again: %v", what, d.modal, cmd != nil)
		}
		keys(d.Model, "n")
		d.stopRightNames()
	}

	// Something else was changed meanwhile, and the names may be others.
	reading := keys(d.Model, "N")
	d.focusPeek("Show/readme.txt")
	d.press("x", "y")
	d.statusMsg = ""
	if follow(d.Model, reading); d.modal != ModalRemotePeek || d.statusMsg != "" || d.edit.naming != nil {
		t.Errorf("after another change: modal %d, %q", d.modal, d.statusMsg)
	}

	d.leavePeek()
	for _, leave := range []string{"esc", "q", "t"} {
		d.openDir("one:Animes/Letra S")
		d.remoteCur = d.remoteVisIndex("Show.tar.enc")
		d.press("enter")
		if reading = keys(d.Model, "N"); reading == nil {
			t.Fatalf("%s: not read", leave)
		}
		keys(d.Model, leave)
		if d.modal != ModalNone {
			t.Fatalf("%s leaves modal %d:\n%s", leave, d.modal, screen(d.Model))
		}
		d.statusMsg = ""
		if msg := reading().(msgRightNames); !errors.Is(msg.err, context.Canceled) {
			t.Errorf("%s: goes on reading: %v", leave, msg.err)
		} else if d.Update(msg); d.modal != ModalNone || d.statusMsg != "" {
			t.Errorf("%s: modal %d, %q", leave, d.modal, d.statusMsg)
		}
	}
}

func TestRightNamesThatCantBe(t *testing.T) {
	d := newNamesTest(t)
	d.settings.MuxTag = "You"
	d.press("N")
	if d.modal != ModalRemotePeek || d.statusMsg != "nothing in Show.tar.enc has your tag: [You]" {
		t.Errorf("modal %d, %q", d.modal, d.statusMsg)
	}
	d.settings.MuxTag = ""
	d.press("N")
	if d.modal != ModalRemotePeek || d.statusMsg != "merged files are known by your tag, and there is none (mux_tag)" {
		t.Errorf("modal %d, %q", d.modal, d.statusMsg)
	}
}

// The question shows each folder, and of its files those that change in another way.
func TestLinesOfRightNames(t *testing.T) {
	names := &mux.RightNames{List: []mux.Renamed{{Path: "S/A.S01-Me", To: "[Me] A S01", Folder: true}}}
	for i := range 30 {
		names.List = append(names.List, mux.Renamed{Path: fmt.Sprintf("S/A.S01-Me/A.S01E%02d-Me.mkv", i), To: fmt.Sprintf("[Me] A - S01E%02d.mkv", i)})
	}
	for _, x := range []string{"NCOP", "NCED", "PV", "CM"} {
		names.List = append(names.List, mux.Renamed{Path: "S/A.S01-Me/A." + x + "1-Me.mkv", To: "[Me] A - " + x + "1.mkv"})
	}
	names.List = append(names.List, mux.Renamed{Path: "S/B-Me.mkv", To: "[Me] B.mkv"})
	names.Taken = []string{"S/1.mkv", "S/2.mkv", "S/3.mkv", "S/4.mkv", "S/5.mkv"}
	want := `• A.S01-Me/
→ [Me] A S01/

• A.S01E00-Me.mkv
→ [Me] A - S01E00.mkv

• A.NCOP1-Me.mkv
→ [Me] A - NCOP1.mkv

• A.NCED1-Me.mkv
→ [Me] A - NCED1.mkv
  and 31 more

• B-Me.mkv
→ [Me] B.mkv

⚠ 1.mkv stays, as something else there has its new name
⚠ 2.mkv stays, as something else there has its new name
⚠ 3.mkv stays, as something else there has its new name
  and 2 more

Nothing is sent again, and Z undoes it until you join the container (J).`
	if got := strings.Join(nameLines(names), "\n"); got != want {
		t.Errorf("%s\nwant\n%s", got, want)
	}
}

// Nothing is wider than the phone's screen or cut, the offer goes where the list needs
// the room, and the question keeps its buttons.
func TestRightNamesOnNarrowScreens(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		d := newNamesTest(t)
		for _, h := range []int{37, 21} {
			d.Update(tea.WindowSizeMsg{Width: 42, Height: h})
			fits := func(what string) {
				t.Helper()
				lines := strings.Split(screen(d.Model), "\n")
				if len(lines) > h {
					t.Errorf("%d rows: %s has %d", h, what, len(lines))
				}
				for _, l := range lines {
					if ansi.StringWidth(l) > 42 {
						t.Errorf("%d rows: %s has a line of %d: %s", h, what, ansi.StringWidth(l), l)
					}
				}
				if testing.Verbose() {
					t.Logf("%s\n%s", what, screen(d.Model))
				}
			}
			fits("the offer")
			if offered := strings.Contains(strings.Join(strings.Fields(screen(d.Model)), " "), i18n.F("%d merged file(s) named as earlier versions did: N renames them", 5)[:12]); offered != (h > 30) {
				t.Errorf("%d rows: offered %v:\n%s", h, offered, screen(d.Model))
			}
			reading := keys(d.Model, "N")
			fits("the reading")
			follow(d.Model, reading)
			if d.modal != ModalConfirm {
				t.Fatalf("modal %d", d.modal)
			}
			fits("the question")
			if !strings.Contains(screen(d.Model), i18n.T("Rename")) {
				t.Errorf("%d rows: no buttons:\n%s", h, screen(d.Model))
			}
			keys(d.Model, "n")
		}
	})
}

// While something is being saved nothing else is begun, and what comes back
// then is of its own container, whatever is on screen.
func TestEditOneAtATime(t *testing.T) {
	d := newEditTest(t)
	d.focusPeek("Show/Extras")
	keys(d.Model, "x")
	saving := keys(d.Model, "y")
	d.shows("Saving the change…")
	for _, k := range []string{"x", "m", "Z", "J", "N"} {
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
	for _, k := range []string{"x", "m", "Z", "J", "N"} {
		if cmd := keys(m, k); k == "N" && cmd != nil {
			t.Error("it is read for the names of what is in it")
		}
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
