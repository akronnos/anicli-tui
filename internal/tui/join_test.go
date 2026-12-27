package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

// add puts a file of its own name into the container Show, in a part if it is
// there already.
func (d *deleteTest) add(remote, name string) {
	d.t.Helper()
	src := filepath.Join(d.t.TempDir(), "Show")
	if err := errors.Join(os.Mkdir(src, 0o755), os.WriteFile(filepath.Join(src, name), []byte(name), 0o644)); err != nil {
		d.t.Fatal(err)
	}
	plan, err := transfer.BuildLocalPlan([]string{src})
	if err != nil {
		d.t.Fatal(err)
	}
	if _, err := archive.Upload(d.t.Context(), nil, plan, transfer.StreamOptions{RemoteDir: remote + ":Animes", Password: "secret", RcloneBin: d.settings.RcloneBin, RcloneFlags: d.settings.RcloneFlags}, archive.IfExistsAdd); err != nil {
		d.t.Fatal(err)
	}
}

func (d *deleteTest) opens(target string, files int) {
	d.t.Helper()
	idx, err := archive.Peek(d.t.Context(), target, archive.PeekOptions{Password: "secret", RcloneBin: d.settings.RcloneBin, RcloneFlags: d.settings.RcloneFlags})
	if err != nil || idx.TotalFiles != files || len(idx.Parts) != 0 {
		d.t.Errorf("%s has %+v, %v", target, idx, err)
	}
}

func TestJoinInTheRemoteTab(t *testing.T) {
	t.Setenv(config.EnvPasswordVar, "")
	d := newDeleteTest(t, "", map[string][]string{"one:Letra S/SG": steins("[Blue]"), "two:Letra T/Trigun": nil})
	roomy(d.Model, map[string]int64{"one:Animes": 4, "two:Animes": 9})
	d.settings.DefaultPassword = "secret"
	d.add("one", "ep1.mkv")
	d.add("one", "ep2.mkv")
	d.wantLeft("one:Letra S/SG", "one:Letra S/Show", "one:Letra S/Show.part2", "two:Letra T/Trigun")
	d.openDir("one:Animes/Letra S")
	d.remoteCur = d.remoteVisIndex("Show.tar.enc")
	d.press("J")
	d.shows("Join into a single file", "Show.tar.enc", "one:Animes/Letra S · in 2 parts", "Passes through here: downloads everything and sends it again, without the copies that newer ones replaced",
		"Where? › one:Animes ✓ It fits: up to", "and 4.0 GiB are free two · 9.0 GiB free",
		"Once the new file is checked, the old ones go to Google Drive's trash, and still take up space until it is emptied", "Enter · Join")
	d.press("J")
	if d.modal != ModalNone || len(d.jobs) != 0 {
		t.Fatalf("modal %v, %d jobs", d.modal, len(d.jobs))
	}

	// What is one file already stays as it is.
	d.press(" ")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.press(" ", "J")
	d.shows("2 items", "SG.tar.enc", "✓ It is a single file already")
	uploads := d.uploadsDone.Load()
	d.press("enter")
	if d.modal != ModalNone || d.tab != TabTransfers || len(d.jobs) != 1 {
		t.Fatalf("modal %v, tab %v, %d jobs", d.modal, d.tab, len(d.jobs))
	}
	if j := d.jobs[0].saved; j.Kind != queue.Join || j.RemoteDir != "" || j.Forever || !j.Password || j.Typed || !slices.Equal(j.Targets, []string{"one:Animes/Letra S/Show.tar.enc"}) {
		t.Errorf("job %+v", j)
	}
	d.wait()
	d.shows("[OK] Join Show", "Show.tar.enc is now a single file", "on one:Animes; the old ones are in the trash of one:Animes")
	d.wantLeft("one:Letra S/SG", "one:Letra S/Show", "two:Letra T/Trigun")
	d.opens("one:Animes/Letra S/Show.tar.enc", 2)
	if d.uploadsDone.Load() != uploads+1 {
		t.Error("the backup isn't read again")
	}

	// To another remote, for good, with a password that has to be typed.
	d.settings.DefaultPassword = ""
	d.add("one", "ep3.mkv")
	d.clearSelection()
	follow(d.Model, d.activateTab(TabRemote))
	follow(d.Model, d.openRemoteDir("one:Animes/Letra S", "Show.tar.enc", true))
	d.press("J", "down", "t")
	d.shows("› two:Animes ✓ It fits: up to", "the old ones are deleted for good")
	d.press("enter")
	d.shows("Password of the containers", "Type their password", "• Join Show → two")
	d.press("esc")
	if j := d.jobs[0]; d.modal != ModalNone || !j.left || !j.saved.Typed || j.saved.RemoteDir != "two:Animes" || !j.saved.Forever {
		t.Fatalf("modal %v, job %+v", d.modal, j.saved)
	}
	d.shows("The password is missing")
	d.press("r")
	d.shows("Password to resume")
	for _, r := range "secret" {
		d.press(string(r))
	}
	d.press("enter")
	d.wait()
	d.wantLeft("one:Letra S/SG", "two:Letra S/Show", "two:Letra T/Trigun")
	d.opens("two:Animes/Letra S/Show.tar.enc", 3)
	if calls := d.calls(); !strings.Contains(calls[len(calls)-1], "--drive-use-trash=false") {
		t.Errorf("rclone was told %q", calls)
	}
	if left, err := d.queue.Jobs(); err != nil || len(left) != 0 {
		t.Errorf("kept %+v, %v", left, err)
	}
}

func TestJoinChoices(t *testing.T) {
	d := newDeleteTest(t, "", map[string][]string{
		"one:Letra S/SG": steins("[Blue]"), "one:Letra S/SG.part2": nil,
		"two:Letra S/Eight": eightySix(), "two:Letra S/Eight.part2": nil, "two:Letra S/Eight.part3": nil,
		"one:Letra T/Trigun.part4": nil,
	})
	d.settings.DefaultPassword = "secret"
	var ran []queue.Job
	d.runSaved = func(_ context.Context, j queue.Job, env queue.Env, tr *transfer.Tracker) error {
		if env.Password != "secret" {
			t.Errorf("%s runs with the password %q", j.Label, env.Password)
		}
		ran = append(ran, j)
		tr.SetStage(transfer.StageDone, "")
		return nil
	}
	mark := func(targets ...string) {
		d.selected = map[string]bool{}
		for _, p := range targets {
			d.selected[paths.FormatRemotePartialTarget(p, "")] = true
		}
		d.tab = TabRemote
	}
	want := func(jobs ...queue.Job) {
		t.Helper()
		d.press("enter")
		d.wait()
		slices.SortFunc(ran, func(a, b queue.Job) int { return strings.Compare(a.Label, b.Label) })
		if len(ran) != len(jobs) {
			t.Fatalf("ran %+v", ran)
		}
		for i, j := range jobs {
			if got := ran[i]; got.Kind != queue.Join || got.Label != j.Label || !slices.Equal(got.Targets, j.Targets) || got.RemoteDir != j.RemoteDir {
				t.Errorf("ran %+v, want %+v", got, j)
			}
		}
		ran = nil
	}
	d.openDir("one:Animes/Letra S")

	// Where it is comes first, but the one that has room is chosen.
	roomy(d.Model, map[string]int64{"one:Animes": 4, "two:Animes": -1})
	mark("two:Animes/Letra S/Eight.tar.enc")
	d.press("J")
	d.shows("Where? two · over its limit › one:Animes ✓ It fits")
	want(queue.Job{Label: "Join Eight → one", Targets: []string{"two:Animes/Letra S/Eight.tar.enc"}, RemoteDir: "one:Animes"})

	// Each stays, or goes, by itself; one that only lacks its name stays.
	mark("two:Animes/Letra S/Eight.tar.enc", "one:Animes/Letra S/SG.tar.enc", "one:Animes/Letra T/Trigun.part4.tar.enc", "one:Animes/Letra S/Gone.tar.enc")
	d.press("J")
	d.shows("4 items", "Trigun.part4.tar.enc", "only needs the container's name back", "✗ Can't join: Gone.tar.enc isn't there any more")
	if s := &d.move; s.found.to[s.cur].remote != "one:Animes" {
		d.press("right")
	}
	want(
		queue.Job{Label: "Join Eight → one", Targets: []string{"two:Animes/Letra S/Eight.tar.enc"}, RemoteDir: "one:Animes"},
		queue.Job{Label: "Join SG", Targets: []string{"one:Animes/Letra S/SG.tar.enc"}},
		queue.Job{Label: "Join Trigun", Targets: []string{"one:Animes/Letra T/Trigun.part4.tar.enc"}},
	)
	if len(d.selected) != 1 {
		t.Errorf("marked: %q", d.selectedList())
	}
	mark("one:Animes/Letra T/Trigun.part4.tar.enc")
	d.press("J")
	d.shows("✓ It only changes its name, without downloading or sending")
	if text := screen(d.Model); strings.Contains(text, "old") || strings.Contains(text, "Passes through here") || strings.Contains(text, "t For good") {
		t.Errorf("says too much:\n%s", text)
	}
	want(queue.Job{Label: "Join Trigun", Targets: []string{"one:Animes/Letra T/Trigun.part4.tar.enc"}})
	roomy(d.Model, map[string]int64{"one:Animes": 4, "two:Animes": 4})
	mark("two:Animes/Letra S/Eight.tar.enc", "one:Animes/Letra T/Trigun.part4.tar.enc", "one:Animes/Letra S/SG.tar.enc")
	d.press("J")
	if s := &d.move; s.found.to[s.cur].remote != "two:Animes" {
		d.press("right")
	}
	want(
		queue.Job{Label: "Join Eight", Targets: []string{"two:Animes/Letra S/Eight.tar.enc"}},
		queue.Job{Label: "Join SG → two", Targets: []string{"one:Animes/Letra S/SG.tar.enc"}, RemoteDir: "two:Animes"},
		queue.Job{Label: "Join Trigun", Targets: []string{"one:Animes/Letra T/Trigun.part4.tar.enc"}},
	)

	// Nothing to do, or nothing that can be.
	if err := os.Remove(d.file("one:Letra S/SG.part2")); err != nil {
		t.Fatal(err)
	}
	follow(d.Model, d.openRemoteDir("one:Animes/Letra S", "SG.tar.enc", true))
	mark()
	d.press("J")
	d.shows("✓ It is a single file already", "Enter · Back")
	if d.press("enter"); d.modal != ModalNone || len(ran) != 0 {
		t.Fatalf("modal %v, ran %+v", d.modal, ran)
	}
	mark("one:Animes/Letra S/Gone.tar.enc")
	d.press("J")
	d.shows("Gone.tar.enc isn't there any more", "Enter · Back")
	d.press("esc")
	mark()
	follow(d.Model, d.openRemoteDir("one:Animes", "Letra S", true))
	if d.press("J"); d.modal != ModalNone || !strings.Contains(d.statusMsg, "mark containers") {
		t.Errorf("modal %v, toast %q", d.modal, d.statusMsg)
	}

	// With one remote it stays there. What isn't of the backup does too.
	d.settings.ExtraRemotes = nil
	archive.SetBackupRemotes(d.settings.Remotes())
	mark("two:Animes/Letra S/Eight.tar.enc", "one:Animes/Letra T/Trigun.part4.tar.enc")
	d.press("J")
	d.shows("On two:Animes/Letra S", "✗ Can't join: it isn't in the same place as the others: join it on its own")
	want(queue.Job{Label: "Join Eight", Targets: []string{"two:Animes/Letra S/Eight.tar.enc"}})
	mark("one:Animes/Letra T/Trigun.part4.tar.enc")
	d.press("J")
	d.shows("On one:Animes ✓ It only changes its name")
	d.press("esc")
	mark("two:Animes/Letra S/Eight.tar.enc")
	d.press("J")
	d.shows("On two:Animes/Letra S ? Unknown free space: up to")
	d.press("esc")
}

// Of a container that can't be joined there is nothing to choose.
func TestJoinOfWhatCantBe(t *testing.T) {
	d := newDeleteTest(t, `case "$all" in lsjson*one:*) rclone "$@" | sed /part2/p; exit;; esac`, map[string][]string{"one:Letra S/SG": steins("[Blue]"), "one:Letra S/SG.part2": nil})
	roomy(d.Model, map[string]int64{"one:Animes": 4, "two:Animes": 9})
	d.openDir("one:Animes/Letra S")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.press("J")
	d.shows("there are two files called SG.part2.tar.enc in the same folder: rename or delete one of them first", "Enter · Back")
	if d.press("enter"); d.modal != ModalNone || len(d.jobs) != 0 {
		t.Errorf("modal %v, %d jobs", d.modal, len(d.jobs))
	}
}

// A wrong password says so, and isn't tried again by itself.
func TestJoinWithAnotherPassword(t *testing.T) {
	d := newDeleteTest(t, "", nil)
	roomy(d.Model, nil)
	d.add("one", "ep1.mkv")
	d.add("one", "ep2.mkv")
	d.settings.DefaultPassword = "another"
	d.openDir("one:Animes/Letra S")
	d.press("J", "enter")
	d.wait()
	d.wantLeft("one:Letra S/Show", "one:Letra S/Show.part2")
	if j := d.jobs[0]; !errors.Is(j.err, crypto.ErrInvalidPadding) || !j.retryAt.IsZero() {
		t.Errorf("ended with %v", j.err)
	}
	d.shows("wrong password")
}
