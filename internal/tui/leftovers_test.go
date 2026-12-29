package tui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/transfer"
)

// merged puts the transfer of a merge that has just ended on the list. Its files
// are those that readBackup makes up: old and now are the same episodes, in order.
func (d *deleteTest) merged(old, now string, was, is []string) *TransferJob {
	d.t.Helper()
	size := func(name string, i int) int64 { return int64(len(filepath.Base(d.file(name))) + i) }
	var rs []mux.Replaced
	for i := range was {
		rs = append(rs, mux.Replaced{Old: crypto.TarEntryMeta{Path: was[i], Size: size(old, i)}, New: crypto.TarEntryMeta{Path: is[i], Size: size(now, i)}})
	}
	tr := transfer.NewTracker("", nil)
	tr.SetStage(transfer.StageDone, "Nothing to send: SG.tar.enc already has the 24 episode(s); 24 older version(s) taken out, and joining it frees 17.5 MiB")
	j := &TransferJob{ID: 1, Kind: "mux", Label: "↑ Mux Steins;Gate", Tracker: tr, Done: true}
	d.jobs = append(d.jobs, j)
	d.noteReplaced(j, rs)
	d.tab, d.transfCur = TabTransfers, 0
	return j
}

func TestMergeTellsWhereTheOldVersionIs(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		say := func(en, pt string) string {
			if inEnglish() {
				return en
			}
			return pt
		}
		// The last of the old ones has a name that doesn't tell what it is.
		was, is := steins("[Blue] [BD 720p]"), backupEpisodes("Steins;Gate/Steins.Gate.S01.1080p.x265-Me/Steins.Gate.S01E%02d.1080p.x265-Me.mkv", 24)
		was[23] = "Steins;Gate/Steins;Gate [Blue] [BD 720p]/Steins;Gate - 10.5.mkv"
		d := newDeleteTest(t, "", map[string][]string{"one:Letra S/SG": is, "two:Old": was, "two:Letra S/Eight": eightySix()})
		note := say("The old version is still in two:Animes/Old (1.0 KiB). Enter deletes it, after asking.", "A versão antiga continua em two:Animes/Old (1.0 KiB). Enter apaga, depois de perguntar.")

		// Before the merge is known of, Enter does nothing there.
		d.jobs = []*TransferJob{{ID: 9, Kind: "mux", Label: "↑ Mux 86", Tracker: transfer.NewTracker("", nil), Done: true}}
		d.tab = TabTransfers
		if d.press("enter"); d.modal != ModalNone {
			t.Fatalf("it opened %v", d.modal)
		}
		d.jobs = nil

		j := d.merged("two:Old", "one:Letra S/SG", was, is)
		if strings.Contains(screen(d.Model), "two:Animes") {
			t.Fatal("it says so before the backup was read again")
		}
		d.refreshBackup()
		if want := say("↑ Mux Steins;Gate: the old version is still in another container", "↑ Mux Steins;Gate: a versão antiga continua em outro contêiner"); d.statusMsg != want {
			t.Errorf("toast %q", d.statusMsg)
		}
		d.statusMsg = ""
		d.refreshBackup()
		if d.statusMsg != "" {
			t.Errorf("said twice: %q", d.statusMsg)
		}
		for _, size := range [][2]int{{42, 60}, {42, 37}, {36, 60}, {42, 21}, {100, 40}} {
			d.width, d.height = size[0], size[1]
			assertFits(t, d.View(), size[0], size[1], "the card")
			if cut := cutTexts(t, screen(d.Model)); len(cut) > 0 && size[1] > 21 {
				t.Errorf("cut at %v:\n%s", size, strings.Join(cut, "\n"))
			}
			d.shows(say("Delete the old version", "Apagar a versão antiga"))
			switch {
			case size[0] == 100: // beside the details
				d.shows("two:Animes/Old (1.0 KiB)")
			case size[1] > 21:
				d.tells(note)
			}
		}
		d.width, d.height = 42, 90

		// While it still runs, or once it runs again, it has nothing to offer.
		if j.Done = false; strings.Contains(screen(d.Model), "two:Animes") {
			t.Error("it says so of one that hasn't ended")
		}
		if d.press("enter"); d.modal != ModalNone {
			t.Errorf("Enter opened %v while it runs", d.modal)
			d.press("esc")
		}
		j.Done = true
		rs := j.replaced
		d.noteReplaced(j, nil)
		if d.refreshBackup(); len(j.old) > 0 {
			t.Error("it says so of one that took the place of nothing when run again")
		}
		d.noteReplaced(j, rs)
		d.refreshBackup()

		d.press("enter")
		d.shows("Old.tar.enc · 1.0 KiB", say("another version stays in Letra S/SG: 24 ep", "fica outra versão em Letra S/SG: 24 ep"))
		if view := screen(d.Model); strings.Contains(view, "✗") || strings.Contains(view, "10.5") {
			t.Errorf("something is said to be lost:\n%s", view)
		}
		d.press("esc")
		d.wantLeft("one:Letra S/SG", "two:Letra S/Eight", "two:Old")
		d.press("enter", say("y", "s"))
		d.wantLeft("one:Letra S/SG", "two:Letra S/Eight")
		if view := screen(d.Model); d.modal != ModalNone || strings.Contains(screen(d.Model), "two:Animes") || strings.Contains(view, say("Delete the old", "Apagar a versão")) {
			t.Errorf("once it is gone, it shows:\n%s", view)
		}
	})
}

// A container that has something else isn't offered to be deleted: Enter goes to it.
func TestTheOldVersionAmongOtherThings(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		was, is := steins("[Blue] [BD 720p]"), steins("[Me] [BD 1080p]")
		d := newDeleteTest(t, "", map[string][]string{"one:Letra S/SG": is, "two:Mixed": append(slices.Clone(was), eightySix()...)})
		d.merged("two:Mixed", "one:Letra S/SG", was, is)
		d.refreshBackup()
		if inEnglish() {
			d.tells("The old version is still in two:Animes/Mixed, which has other things too. Enter goes there.")
		}
		for _, w := range []int{42, 36} {
			d.width, d.height = w, 60
			assertFits(t, d.View(), w, 60, "the card")
			if cut := cutTexts(t, screen(d.Model)); len(cut) > 0 {
				t.Errorf("cut at %d columns:\n%s", w, strings.Join(cut, "\n"))
			}
		}
		d.press("enter")
		if d.modal != ModalNone || d.tab != TabRemote || !slices.Equal(d.remoteNames(), []string{"Letra S", "Mixed.tar.enc"}) || d.remoteVis[d.remoteCur].Name != "Mixed.tar.enc" {
			t.Errorf("modal %v, tab %v, %q at %d", d.modal, d.tab, d.remoteNames(), d.remoteCur)
		}
		if len(d.calls()) > 0 {
			t.Errorf("deleted %q", d.calls())
		}
	})
}

// makeMuxVideo makes a video of a second with an audio track in each language.
func makeMuxVideo(t *testing.T, p string, langs ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	args := []string{"-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=64x36:r=5:d=1", "-f", "lavfi", "-i", "sine=d=1", "-map", "0:v"}
	for i, l := range langs {
		args = append(args, "-map", "1:a", fmt.Sprintf("-metadata:s:a:%d", i), "language="+l)
	}
	if out, err := exec.Command("ffmpeg", append(args, "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "flac", "-metadata", "title="+filepath.Base(p), p)...).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

// From the merge in the window to the note on its card, with real containers.
func TestMergeRemembersWhatItTookThePlaceOf(t *testing.T) {
	for _, bin := range []string{"ffmpeg", "rclone"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " isn't available")
		}
	}
	m := muxTestModel(t, 60, 60)
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	dir := t.TempDir()
	video, old := filepath.Join(dir, "new", "Show", "Show.S00E01.1080p.x265-New.mkv"), filepath.Join(dir, "old", "Show", "[Old] Show - 10.5.mkv")
	makeMuxVideo(t, video, "jpn")
	makeMuxVideo(t, old, "jpn", "por")
	plan, err := transfer.BuildLocalPlan([]string{filepath.Dir(old)})
	if err != nil {
		t.Fatal(err)
	}
	mine, other := filepath.Join(dir, "mine"), filepath.Join(dir, "other")
	res, err := archive.Upload(t.Context(), nil, plan, transfer.StreamOptions{RemoteDir: other, Password: "pw", ContainerName: "Before"}, archive.IfExistsAdd)
	if err != nil {
		t.Fatal(err)
	}
	m.settings.DefaultRemote, m.settings.ExtraRemotes, m.settings.DefaultPassword = mine, []string{other}, "pw"
	archive.SetBackupRemotes(m.settings.Remotes())
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	m.catAll, m.catLoaded = []catalog.Entry{{Name: "Show", Path: "Animes/Letra S", Title: "Show"}}, true
	if _, _, err := backup.Scan(t.Context(), backup.Options{Remote: mine, Password: "pw"}); err != nil { // as in another session
		t.Fatal(err)
	}
	if m.backup.inv != nil || m.backupTick() != nil {
		t.Fatal("the backup is read without a reason")
	}
	m.mux.stream = true
	m.mux.src[muxVideo], m.mux.src[muxAudio] = []string{"local:" + filepath.Dir(video)}, []string{"remote:" + res.RemoteTarget + "|Show"}
	m.mux.sourcesChanged()
	m.modal = ModalMux
	checked(t, m, m.checkMux())
	keys(m, "enter")
	if snap := waitJob(t, m, m.jobs[0]); snap.Stage != transfer.StageDone {
		t.Fatalf("job = %+v", snap)
	}
	waitUntil(t, "the end of it", func() bool { return m.uploadsDone.Load() > 0 })
	follow(m, m.backupTick()) // what is known of it
	follow(m, m.backupTick()) // and what is new
	m.tab = TabTransfers
	wantOnScreen(t, m, "Enter deletes it, after asking.")
	if left := m.jobs[0].old; len(left) != 1 || left[0].Target != res.RemoteTarget || !left[0].Only {
		t.Errorf("left: %+v", left)
	}
	// Another aniCLI knows it too.
	inv := backup.Identify(context.Background(), backup.Known(), m.catAll, true)
	if f := inv.After([]string{res.RemoteTarget}, nil)[0]; f.Loses() || f.Extras > 0 {
		t.Errorf("without it: %q", f.Lines())
	}
}
