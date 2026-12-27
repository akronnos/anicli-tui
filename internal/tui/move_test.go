package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

// roomy answers for the space of the remotes: GiB free of 15, or -1 for one
// over its limit. The others don't tell.
func roomy(m *Model, free map[string]int64) {
	m.remoteSpaceFn = func(_ context.Context, r string) (archive.Space, error) {
		switch gib, ok := free[r]; {
		case !ok:
			return archive.Space{Free: -1, Total: -1, Used: -1, Trashed: -1}, errors.New("I don't know")
		case gib < 0:
			return archive.Space{Total: 15 << 30, Used: 1772 << 30, Trashed: 620 << 30}, nil
		default:
			return archive.Space{Free: gib << 30, Total: 15 << 30, Used: (15 - gib) << 30}, nil
		}
	}
}

func TestMoveInTheRemoteTab(t *testing.T) {
	d := newDeleteTest(t, "", map[string][]string{
		"one:Letra S/SG":     steins("[Blue]"),
		"one:Letra S/Eight":  eightySix(),
		"one:Letra S/Others": nil,
		"two:Letra S/SG2":    steins("[Green]"),
	})
	roomy(d.Model, map[string]int64{"one:Animes": 4, "two:Animes": 9})
	d.openDir("one:Animes/Letra S")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.press("m")
	d.shows("Move to another remote", "SG.tar.enc · 1.0 KiB", "one:Animes/Letra S", "Where to? › two:Animes ✓ It fits: 1.0 KiB go and 9.0 GiB are free",
		"the originals go to Google Drive's trash, and still take up space until it is emptied", "Google copies it directly", "Enter · Move")
	d.press("esc")
	if d.modal != ModalNone || len(d.jobs) != 0 {
		t.Fatalf("modal %v, %d jobs", d.modal, len(d.jobs))
	}

	// The marked ones, each its own transfer.
	d.press(" ")
	d.remoteCur = d.remoteVisIndex("Eight.tar.enc")
	d.press(" ", "m")
	d.shows("2 items · 2.0 KiB", "Eight.tar.enc", "SG.tar.enc")
	d.selected["Animes/Letra A/Ano"] = true
	uploads := d.uploadsDone.Load()
	d.press("enter")
	if d.modal != ModalNone || d.tab != TabTransfers || len(d.jobs) != 2 {
		t.Fatalf("modal %v, tab %v, %d jobs", d.modal, d.tab, len(d.jobs))
	}
	if got := d.selectedList(); !slices.Equal(got, []string{"Animes/Letra A/Ano"}) {
		t.Errorf("marked: %q", got)
	}
	d.wait()
	d.wantLeft("one:Letra S/Others", "two:Letra S/Eight", "two:Letra S/SG", "two:Letra S/SG2")
	d.shows("[OK] Move SG → two", "1 file(s) moved to two:Animes; the originals are in the trash of one:Animes")
	if d.uploadsDone.Load() != uploads+2 {
		t.Error("the backup isn't read again")
	}
	if left, err := d.queue.Jobs(); err != nil || len(left) != 0 {
		t.Errorf("kept %+v, %v", left, err)
	}

	// Back in the tab, they are where they went.
	follow(d.Model, d.activateTab(TabRemote))
	if i := d.remoteVisIndex("SG.tar.enc"); i < 0 || d.remoteVis[i].RemotePath != "two:Animes/Letra S/SG.tar.enc" {
		t.Errorf("listed %+v", d.remoteVis)
	}
}

// wait waits for the transfers to end.
func (d *deleteTest) wait() {
	d.t.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		d.jobsMu.Lock()
		busy := d.queueRunning
		d.jobsMu.Unlock()
		if !busy {
			return
		}
		if time.Now().After(end) {
			d.t.Fatalf("still going:\n%s", screen(d.Model))
		}
	}
}

func TestMoveChoices(t *testing.T) {
	d := newDeleteTest(t, "", map[string][]string{"one:Letra S/SG": steins("[Blue]"), "two:Letra S/Eight": eightySix()})
	conf, err := os.OpenFile(d.settings.RcloneFlags[1], os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conf.WriteString("[three]\ntype = alias\nremote = " + t.TempDir() + "\n"); err != nil || conf.Close() != nil {
		t.Fatal(err)
	}
	const other = "three:Animes"
	d.settings.ExtraRemotes = append(d.settings.ExtraRemotes, other)
	archive.SetBackupRemotes(d.settings.Remotes())
	var ran []queue.Job
	d.runSaved = func(_ context.Context, j queue.Job, _ queue.Env, tr *transfer.Tracker) error {
		ran = append(ran, j)
		tr.SetStage(transfer.StageDone, "")
		return nil
	}
	d.openDir("one:Animes/Letra S")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")

	// The first that has room; ←→ and, with nothing to scroll, ↑↓ choose.
	roomy(d.Model, map[string]int64{"one:Animes": 4, "two:Animes": -1, other: 9})
	d.press("m")
	d.shows("two · over its limit › three:Animes ✓ It fits")
	d.press("left")
	d.shows("› two:Animes ✗ It takes no uploads: it is over its limit (1.7 TiB in use of 15.0 GiB). The trash there has 620.0 GiB: o, then e, empties it", "9.0 GiB free")
	if strings.Contains(screen(d.Model), "Enter · Move") {
		t.Errorf("offers to move there:\n%s", screen(d.Model))
	}
	if d.press("enter"); d.modal != ModalMove || !d.statusIsErr {
		t.Fatalf("modal %v, toast %q", d.modal, d.statusMsg)
	}
	d.press("down")
	d.shows("✓ It fits")
	d.press("t")
	d.shows("the originals are deleted for good", "t Trash")
	d.press("y")
	d.wait()
	want := queue.Job{Kind: queue.Move, Label: "Move SG → three", Targets: []string{"one:Animes/Letra S/SG.tar.enc"}, RemoteDir: other, Forever: true}
	if len(ran) != 1 || ran[0].Kind != want.Kind || ran[0].Label != want.Label || !slices.Equal(ran[0].Targets, want.Targets) || ran[0].RemoteDir != want.RemoteDir || !ran[0].Forever {
		t.Fatalf("ran %+v", ran)
	}

	// What it doesn't know doesn't stop it.
	roomy(d.Model, nil)
	d.tab = TabRemote
	d.press("m")
	d.shows("? Unknown free space: 1.0 KiB go", "Enter · Move")
	d.press("m") // closes it
	if d.modal != ModalNone {
		t.Fatalf("modal %v", d.modal)
	}

	// The same name in two places, and what is there already.
	if err := os.WriteFile(filepath.Join(d.dirs[1], "Animes", "Letra S", "SG.tar.enc"), []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	follow(d.Model, d.openRemoteDir("one:Animes/Letra S", "Eight.tar.enc", true))
	d.selected = map[string]bool{}
	for _, p := range []string{"one:Animes/Letra S/SG.tar.enc", "two:Animes/Letra S/Eight.tar.enc", "one:Animes/Letra S/Gone.tar.enc"} {
		d.selected[paths.FormatRemotePartialTarget(p, "")] = true
	}
	d.press("m")
	d.shows("3 items", "✗ Doesn't go: there are two files SG.tar.enc", "✗ Can't move: Gone.tar.enc isn't there any more")
	d.press("left", "left") // to two:, by the end of the list
	d.shows("› two:Animes", "✓ It is already on two:Animes", "✗ Nothing can go there")
	d.press("esc")

	// One remote only has nowhere to move to.
	d.settings.ExtraRemotes = nil
	if d.press("m"); d.modal != ModalNone || !strings.Contains(d.statusMsg, "add another") {
		t.Errorf("modal %v, toast %q", d.modal, d.statusMsg)
	}
}

// moveScreen has three things to move, each with something to say.
func moveScreen(m *Model, spaces ...archive.Space) {
	const long = "[Shadow_Garden]_Kage_no_Jitsuryokusha_ni_Naritakute!_2nd_Season_[BDRip_1080p_HEVC_FLAC].tar.enc"
	in := func(remote string, size int64) archive.RemoteEntry {
		return archive.RemoteEntry{Name: long, RemotePath: remote + "/Letra K/" + long, Size: size, IsArchive: true}
	}
	parted := in("gdrive:Animes", 30<<30)
	parted.Parts = []archive.RemoteEntry{in("gdrive2:Animes", 15<<30)}
	f := &moveFound{items: []archive.Found{
		{Entry: parted},
		{Entry: archive.RemoteEntry{Name: "Letra C", RemotePath: "gdrive:Animes/Letra C", IsDir: true}, Inside: []archive.RemoteEntry{{Name: "Charlotte.tar.enc", RemotePath: "gdrive:Animes/Letra C/Charlotte.tar.enc", Size: 14 << 30, IsArchive: true}, {Name: "capa.jpg", RemotePath: "gdrive:Animes/Letra C/capa.jpg", Size: 1 << 20}}},
		{Entry: archive.RemoteEntry{Name: "SG.tar.enc", RemotePath: "gdrive:Animes/Letra S/SG.tar.enc"}, Err: errors.New("can't move without seeing all the remotes of the backup: gdrive2:Animes didn't answer (it took too long)")},
	}}
	remotes := []string{"gdrive2:Animes", "dropbox:Animes", "onedrive:Backup/Animes", "gdrive3:Animes", "gdrive4:Animes"}
	for i, s := range spaces {
		t := moveTo{remote: remotes[i], space: s, trash: true, byDrive: true, mixed: i == 1}
		t.going = []archive.Going{{Files: 1, Bytes: 30 << 30, Room: 30 << 30, From: []string{"gdrive:Animes"}}, {Files: 2, Bytes: 14<<30 + 1<<20, Room: 14<<30 + 1<<20}, {}}
		t.errs = []error{nil, nil, errors.New("x")}
		t.all = archive.Going{Files: 3, Bytes: 44<<30 + 1<<20, Room: 44<<30 + 1<<20, From: []string{"gdrive:Animes"}}
		if i == 2 {
			t.errs[1] = errors.New("there are two files Charlotte.tar.enc in the backup, and on " + t.remote + " only one can have that name: rename or delete one of them first, on the service's website or with rclone")
		}
		f.to = append(f.to, t)
	}
	m.modal, m.move = ModalMove, moveState{found: f, stop: func() {}}
}

var (
	bigSpace  = archive.Space{Free: 900 << 30, Total: 1000 << 30, Used: 100 << 30}
	someSpace = archive.Space{Free: 14 << 30, Total: 45 << 30, Used: 31 << 30, Trashed: 30 << 30}
	noSpace   = archive.Space{Total: 15 << 30, Used: 1772 << 30, Trashed: 620 << 30}
	oddSpace  = archive.Space{Free: -1, Total: -1, Used: -1, Trashed: -1}
)

// What was chosen, and what it does, stay on screen however little of it there
// is.
func TestMoveWindowKeepsItsEnd(t *testing.T) {
	for _, h := range []int{44, 37, 21, 16} {
		m := muxTestModel(t, 42, h)
		moveScreen(m, bigSpace, someSpace, noSpace, oddSpace, bigSpace)
		for _, k := range []string{"", "right", "right", "right", "right", "right", "pgdown", "down", "down", "pgup", "left", "t"} {
			if k != "" {
				keys(m, k)
			}
			view := m.View()
			assertFits(t, view, 42, h, "move")
			to := m.move.found.to[m.move.cur]
			if text := screen(m); !strings.Contains(text, "Esc · Back") || to.can() > 0 != strings.Contains(text, "Enter · Move") || h > 16 && !strings.Contains(text, to.remote) {
				t.Fatalf("%d rows, after %q:\n%s", h, k, text)
			}
		}
	}
	m := muxTestModel(t, 42, 90)
	moveScreen(m, bigSpace, oddSpace, someSpace)
	m.move.found.items = m.move.found.items[:1]
	row := func() int {
		return slices.IndexFunc(strings.Split(screen(m), "\n"), func(l string) bool { return strings.Contains(l, "Esc · Back") })
	}
	was := row()
	for range 3 {
		if keys(m, "right"); row() != was {
			t.Errorf("the buttons went from row %d to %d:\n%s", was, row(), screen(m))
		}
	}

	m = muxTestModel(t, 42, 40)
	m.move.seq, m.modal = 5, ModalMove
	if m.Update(msgMoveFound{4, &moveFound{}}); m.move.found != nil {
		t.Error("took the answer of another window")
	}
}
