package tui

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
)

// deleteTest is a backup on two folders of the test, that rclone calls Google
// Drive. Nothing outside of the test's folder can be deleted: see TestMain.
type deleteTest struct {
	*Model
	t    *testing.T
	dirs [2]string // of one: and two:
	log  string
}

// newDeleteTest has the backup with the given containers ("one:Letra S/X" ->
// its videos). script answers for rclone before the real one does.
func newDeleteTest(t *testing.T, script string, containers map[string][]string) *deleteTest {
	t.Helper()
	bin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone isn't available")
	}
	root := t.TempDir()
	d := &deleteTest{Model: muxTestModel(t, 42, 90), t: t, dirs: [2]string{filepath.Join(root, "1"), filepath.Join(root, "2")}, log: filepath.Join(root, "log")}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	write := func(p, text string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	conf, fake := filepath.Join(root, "rclone.conf"), filepath.Join(root, "rclone")
	write(conf, "[one]\ntype = alias\nremote = "+d.dirs[0]+"\n[two]\ntype = alias\nremote = "+d.dirs[1]+"\n", 0o600)
	write(fake, "#!/bin/sh\nall=\"$*\"\ncase \"$1\" in deletefile|purge) echo \"$all\" >> '"+d.log+"';; config) printf '[x]\\ntype = drive\\n'; exit;; esac\n"+script+"\nexec "+bin+" \"$@\"\n", 0o755)
	for _, dir := range d.dirs {
		if err := os.MkdirAll(filepath.Join(dir, "Animes"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, videos := range containers {
		write(d.file(name), strings.Repeat("x", 1000+len(videos)), 0o644)
	}
	s := &d.settings
	s.RcloneBin, s.RcloneFlags = fake, []string{"--config", conf}
	s.DefaultRemote, s.ExtraRemotes, s.SyncRemote = "one:Animes", []string{"two:Animes"}, "one:Animes/sync"
	archive.SetBackupRemotes(s.Remotes())
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	d.catAll, d.catLoaded = backupCatalog(), true
	d.readBackup(containers)
	return d
}

// readBackup has the window of the backup know of containers as they are now.
func (d *deleteTest) readBackup(containers map[string][]string) {
	d.t.Helper()
	entries, err := archive.ListRemote(context.Background(), archive.ListOptions{RemoteDir: "one:Animes", Recursive: true, RcloneBin: d.settings.RcloneBin, RcloneFlags: d.settings.RcloneFlags})
	if err != nil {
		d.t.Fatal(err)
	}
	var cs []backup.Container
	for _, e := range entries {
		remote, rel, _ := archive.BackupRemoteOf(e.RemotePath)
		if videos := containers[strings.TrimSuffix(strings.TrimSuffix(remote, "Animes")+rel, ".tar.enc")]; len(videos) > 0 {
			var files []backup.File
			for i, v := range videos {
				files = append(files, backup.File{Path: v, Size: int64(len(e.Name) + i)})
			}
			cs = append(cs, backup.Loose(e, files))
		}
	}
	d.backup.inv = backup.Identify(context.Background(), cs, d.catAll, true)
	d.refreshBackup()
}

func (d *deleteTest) file(name string) string {
	remote, rel, _ := strings.Cut(name, ":")
	return filepath.Join(d.dirs[map[string]int{"one": 0, "two": 1}[remote]], "Animes", filepath.FromSlash(rel)+".tar.enc")
}

// left are the containers still on the remotes.
func (d *deleteTest) left() (out []string) {
	for i, dir := range d.dirs {
		_ = filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
			if err == nil && strings.HasSuffix(p, ".tar.enc") {
				rel, _ := filepath.Rel(filepath.Join(dir, "Animes"), p)
				out = append(out, []string{"one:", "two:"}[i]+strings.TrimSuffix(rel, ".tar.enc"))
			}
			return nil
		})
	}
	slices.Sort(out)
	return out
}

func (d *deleteTest) wantLeft(want ...string) {
	d.t.Helper()
	if got := d.left(); !slices.Equal(got, want) {
		d.t.Fatalf("left %q, want %q", got, want)
	}
}

// calls are the times rclone was told to delete.
func (d *deleteTest) calls() []string {
	raw, _ := os.ReadFile(d.log)
	return strings.FieldsFunc(string(raw), func(r rune) bool { return r == '\n' })
}

func (d *deleteTest) press(ks ...string) {
	d.t.Helper()
	for _, k := range ks {
		follow(d.Model, keys(d.Model, k))
	}
}

func (d *deleteTest) shows(want ...string) { d.t.Helper(); wantOnScreen(d.t, d.Model, want...) }

func (d *deleteTest) openDir(dir string) {
	d.tab = TabRemote
	follow(d.Model, d.loadRemoteDir(dir))
}

func (d *deleteTest) remoteNames() (out []string) {
	for _, e := range d.remoteVis {
		out = append(out, e.Name)
	}
	return out
}

func steins(release string) []string {
	return backupEpisodes("Steins;Gate/Steins;Gate "+release+"/Steins;Gate - %02d.mkv", 24)
}

func eightySix() []string { return backupEpisodes("86/86 - %02d.mkv", 11) }

func TestDeleteInTheRemoteTab(t *testing.T) {
	d := newDeleteTest(t, "", map[string][]string{
		"one:Letra S/SG":     steins("[Blue] [BD 1080p]"),
		"two:Letra S/SG2":    steins("[Green] [WEB 720p]"),
		"one:Letra S/Eight":  eightySix(),
		"one:Letra S/Others": nil, // not read
	})
	all := []string{"one:Letra S/Eight", "one:Letra S/Others", "one:Letra S/SG", "two:Letra S/SG2"}
	d.wantLeft(all...)
	d.openDir("one:Animes/Letra S")
	if got := d.remoteNames(); !slices.Equal(got, []string{"Eight.tar.enc", "Others.tar.enc", "SG.tar.enc", "SG2.tar.enc"}) {
		t.Fatalf("listed %q", got)
	}

	d.selected["Animes/Letra A/Ano"] = true // marked elsewhere: not for here
	d.press("x")                            // the one in focus
	d.shows("Delete from the remote?", "Eight.tar.enc · 1011 B", "✗ You lose: 86 (11 ep)", "It goes to Google Drive's trash: you can get it back for 30 days", "t deletes it for good", "Y · To the trash")
	d.press("enter") // the button in focus is the one that does nothing
	if d.modal != ModalNone || len(d.calls()) != 0 {
		t.Fatalf("modal %v, calls %q", d.modal, d.calls())
	}

	// Two at once, and what is only in one of them.
	d.press(" ")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.press(" ", "x")
	d.shows("2 items · 2.0 KiB", "1 of them has episodes that are nowhere else", "You lose: 86 (11 ep)", "SG.tar.enc", "✓ Steins;Gate (24 ep): another version stays in Letra S/SG2: 24 ep · 540 B · [Green] [WEB 720p]")
	d.press("t")
	d.shows("Deletes for good: frees the space at once and can't be undone. t sends it to the trash.", "Y · Delete for good")
	d.press("t", "esc")
	d.wantLeft(all...)
	d.press("x", "right", "enter")
	if d.modal != ModalNone || d.statusIsErr || d.statusMsg != "2 items went to Google Drive's trash" {
		t.Fatalf("modal %v, toast %q", d.modal, d.statusMsg)
	}
	d.wantLeft("one:Letra S/Others", "two:Letra S/SG2")
	if got := d.remoteNames(); !slices.Equal(got, []string{"Others.tar.enc", "SG2.tar.enc"}) {
		t.Errorf("still lists %q", got)
	}
	if got := d.selectedList(); !slices.Equal(got, []string{"Animes/Letra A/Ano"}) {
		t.Errorf("marked: %q", got)
	}
	if cs := d.backup.inv.Containers; len(cs) != 1 || cs[0].Name != "SG2.tar.enc" || d.malMark(41457) != backup.None {
		t.Errorf("the backup is said to have %+v", cs)
	}
	for _, c := range d.calls() {
		if !strings.Contains(c, "--drive-use-trash=true") {
			t.Errorf("not to the trash: %s", c)
		}
	}

	d.remoteCur = d.remoteVisIndex("SG2.tar.enc")
	d.press("delete") // some keyboards have it
	d.shows("✗ You lose: Steins;Gate (24 ep)")
	d.press("t", "y")
	if want := "SG2.tar.enc deleted · 1.0 KiB freed"; d.statusMsg != want {
		t.Errorf("toast %q, want %q", d.statusMsg, want)
	}
	if c := d.calls(); len(c) != 3 || !strings.Contains(c[2], "--drive-use-trash=false") {
		t.Errorf("not for good: %q", c)
	}
	d.press("x")
	d.shows("Others.tar.enc", "? It wasn't read yet, so I don't know what is in it. D reads the backup.")
	d.press("n")
	d.wantLeft("one:Letra S/Others")
}

func TestDeleteFolderInTheRemoteTab(t *testing.T) {
	d := newDeleteTest(t, "", map[string][]string{
		"one:Letra S/SG":  steins("[Blue]"),
		"two:Letra S/SG2": steins("[Green]"),
		"one:sync/state":  nil,
	})
	if err := os.WriteFile(filepath.Join(d.dirs[1], "Animes", "Letra S", "capa.jpg"), []byte("jpg"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := whereOf(archive.Found{Entry: archive.RemoteEntry{RemotePath: "one:Animes/Letra S/SG.tar.enc", IsArchive: true, Parts: []archive.RemoteEntry{{RemotePath: "one:Animes/Letra S/SG.part2.tar.enc"}, {RemotePath: "two:Animes/Letra S/SG.part3.tar.enc"}}}}); got != "one:Animes/Letra S and two:Animes/Letra S" {
		t.Errorf("a container in parts is in %q", got)
	}
	d.openDir("one:Animes")
	d.press("x")
	// Each has the same as the other, but they go together.
	d.shows("Letra S · 2.0 KiB", "one:Animes and two:Animes · 2 containers and 1 other file", "◈ SG.tar.enc", "◈ SG2.tar.enc", "✗ You lose: Steins;Gate (24 ep)")
	d.press("y")
	d.wantLeft("one:sync/state")
	if got := d.remoteNames(); !slices.Equal(got, []string{"sync"}) {
		t.Errorf("still lists %q", got)
	}
	d.press("x") // what the program keeps there
	d.shows("Can't be deleted: it is the folder of the backup, or something that aniCLI needs is in it", "Enter · Back")
	d.press("s", "y")
	if d.press("enter"); d.modal != ModalNone {
		t.Errorf("modal %v", d.modal)
	}
	d.wantLeft("one:sync/state")
}

func TestDeleteThatFails(t *testing.T) {
	d := newDeleteTest(t, `case "$all" in deletefile*SG.tar*) echo "2026/12/22 10:00:00 NOTICE: Failed to deletefile: no permission" >&2; exit 1;; esac`, map[string][]string{
		"one:Letra S/SG":    steins("[Blue]"),
		"one:Letra S/Eight": eightySix(),
	})
	d.openDir("one:Animes/Letra S")
	d.press(" ", " ", "x", "y")
	if d.modal != ModalDelete || d.uploadsDone.Load() != 1 {
		t.Fatalf("modal %v; the backup is read again: %v", d.modal, d.uploadsDone.Load())
	}
	d.shows("✓ Deleted", "✗ Not deleted: rclone deletefile failed: exit status 1 (no permission)", "Enter · Back")
	d.press("y")
	if len(d.calls()) != 2 {
		t.Errorf("tried again: %q", d.calls())
	}
	d.press("enter")
	d.wantLeft("one:Letra S/SG")

	// With the window closed, it is told anyway.
	d.press("x")
	_, run := d.Update(keyMsgFromString("y"))
	d.shows("Deleting… 0 of 1")
	d.press("esc")
	if d.modal != ModalNone || d.deleting != 1 {
		t.Fatalf("modal %v, %d going on", d.modal, d.deleting)
	}
	if d.quitCmd(); d.modal != ModalConfirm {
		t.Error("quits without a word while deleting")
	}
	d.press("n")
	follow(d.Model, run)
	if !d.statusIsErr || !strings.Contains(d.statusMsg, "Not deleted: SG.tar.enc") || d.deleting != 0 || d.modal != ModalNone {
		t.Errorf("toast %q, %d going on, modal %v", d.statusMsg, d.deleting, d.modal)
	}
}

func TestDeleteWhatIsInUse(t *testing.T) {
	d := newDeleteTest(t, "", map[string][]string{"one:Letra S/SG": steins("[Blue]"), "one:Letra S/Eight": eightySix()})
	d.openDir("one:Animes/Letra S")
	job, _ := d.addJobAt(-1, "download", "↓ Steins;Gate", &queue.Job{Targets: []string{"remote:one:Animes/Letra S/SG.tar.enc|Steins;Gate/01.mkv"}}, "", "")
	d.press(" ", " ", "x")
	d.shows("Can't be deleted: it is in use: ↓ Steins;Gate", "1 item · 1011 B")
	d.press("y")
	d.wantLeft("one:Letra S/SG")
	d.press("enter")

	job.Done = true
	play, _ := d.addJob(jobKindPlay, "▶ SG")
	play.uses = []string{"remote:one:Animes/Letra S/SG.tar.enc|x"}
	d.press("x")
	d.shows("it is in use: ▶ SG")
	d.press("esc")
	play.Done = true

	// The library's names are rclone's, and a folder has what is in it.
	for target, want := range map[string]bool{"one:Animes/Letra S/SG.tar.enc": true, "one:Animes/Letra S/SG2.tar.enc": false, "local:/one:Animes/Letra S/SG.tar.enc": false} {
		for _, e := range []archive.RemoteEntry{{RemotePath: "one:Animes/Letra S/SG.tar.enc", IsArchive: true}, {RemotePath: "one:Animes/Letra S", IsDir: true}} {
			want := want || e.IsDir && strings.HasPrefix(target, "one:")
			if busy, notes := d.useOf([]string{target}, inRemote(archive.Found{Entry: e})); busy != nil || (len(notes) == 1) != want {
				t.Errorf("%s open, deleting %s: %v %q", target, e.RemotePath, busy, notes)
			}
		}
	}
	d.press("x", "y")
	d.wantLeft()
}

func TestDeleteWhatIsThereTwice(t *testing.T) {
	d := newDeleteTest(t, "", map[string][]string{
		"one:Letra O/Eight": eightySix(), "two:Zoi/Eight": eightySix(),
		"one:Letra S/SG": steins("[Blue] [BD 1080p]"), "two:Letra S/SG2": append(steins("[Green] [WEB 720p]"), backupEpisodes("Re-Zero kara Hajimeru Isekai Seikatsu/Re-Zero kara Hajimeru Isekai Seikatsu - %02d.mkv", 25)...),
	})
	d.backupScan = func(context.Context, backup.Options) ([]backup.Container, string, error) {
		return d.backup.inv.Containers, "", nil
	}
	d.settings.DefaultPassword = "x"
	d.press("D")
	d.backup.section, d.backup.picked, d.backup.cur[backupCopies] = backupCopies, true, 0
	d.shows("› Repeated 2", "Equal copies", "In different versions:", "○ one:Animes/Letra O/Eight.tar.enc", "✓ Its episodes are in another one too", "Steins;Gate", "[Blue] [BD 1080p]",
		"✗ Without it, you lose Re:ZERO", "x deletes (asks first)")
	if view := screen(d.Model); strings.Contains(view, "F compares") || strings.Count(view, "✓ Its episodes") != 1 {
		t.Errorf("on a copy:\n%s", view)
	}

	// On a short screen too, down to the last thing said of each.
	d.height = 26
	for i, end := range []string{"are in another one too", "are in another one too", "Re:ZERO (25 ep)", "are in another one too"} {
		d.backup.cur[backupCopies] = i
		view := screen(d.Model)
		if at := strings.Index(view, "› ○"); at < 0 || !strings.Contains(strings.Join(strings.Fields(strings.ReplaceAll(view[at:], "│", " ")), " "), end) {
			t.Errorf("row %d isn't whole:\n%s", i, view)
		}
	}
	d.height, d.backup.cur[backupCopies] = 90, 0

	// With one of them marked, the other is the only one left.
	d.press(" ")
	d.shows("● one:Animes/Letra O/Eight.tar.enc", "✗ Without it, you lose 86 (11 ep)")
	d.press("tab") // a MAL status has nothing to do with it
	d.shows("● one:Animes/Letra O/Eight.tar.enc")
	d.press("x")
	d.shows("Eight.tar.enc", "✓ Identical in Zoi/Eight: 86 (11 ep)")
	d.press("esc")
	if d.modal != ModalBackup {
		t.Fatalf("went back to %v", d.modal)
	}
	d.press("x", "y")
	if d.modal != ModalBackup || d.statusMsg != "Eight.tar.enc went to Google Drive's trash" {
		t.Fatalf("modal %v, toast %q", d.modal, d.statusMsg)
	}
	d.wantLeft("one:Letra S/SG", "two:Letra S/SG2", "two:Zoi/Eight")
	d.shows("› Repeated 1", "In different versions:")

	d.press("home", "F")
	var compared []string
	for _, r := range d.compare.rows {
		compared = append(compared, r.target)
	}
	slices.Sort(compared)
	if want := []string{"remote:one:Animes/Letra S/SG.tar.enc|Steins;Gate/Steins;Gate [Blue] [BD 1080p]", "remote:two:Animes/Letra S/SG2.tar.enc|Steins;Gate/Steins;Gate [Green] [WEB 720p]"}; d.modal != ModalCompare || !slices.Equal(compared, want) {
		t.Errorf("modal %v, compares %q", d.modal, compared)
	}
}

// A reading of the backup that began before still has what was deleted.
func TestDeletedWhileTheBackupIsRead(t *testing.T) {
	d := newDeleteTest(t, "", map[string][]string{"one:Letra S/SG": steins("[Blue]"), "one:Letra S/Eight": eightySix()})
	d.settings.DefaultPassword = "x"
	all, answer := d.backup.inv.Containers, make(chan struct{})
	kept := filepath.Join(os.Getenv("ANICLI_CACHE_DIR"), "backup.json")
	d.backupScan = func(context.Context, backup.Options) ([]backup.Container, string, error) {
		<-answer
		err := os.WriteFile(kept, []byte(`{"one:Animes/Letra S/Eight.tar.enc":{"name":"Eight.tar.enc"},"one:Animes/Letra S/SG.tar.enc":{"name":"SG.tar.enc"}}`), 0o600)
		return all, "", err
	}
	d.openDir("one:Animes/Letra S")
	reading := d.startBackupScan()
	d.press("x", "y")
	d.wantLeft("one:Letra S/SG")
	close(answer)
	follow(d.Model, reading)
	if cs := d.backup.inv.Containers; len(cs) != 1 || cs[0].Name != "SG.tar.enc" {
		t.Errorf("it is back: %+v", cs)
	}
	if cs := backup.Known(); len(cs) != 1 || cs[0].Name != "SG.tar.enc" {
		t.Errorf("the next time it is back: %+v", cs)
	}
}

func TestDeleteInTheLocalTab(t *testing.T) {
	d := newDeleteTest(t, "", map[string][]string{"one:Letra S/SG": steins("[Blue]")})
	root := d.settings.DownloadDir
	at := func(rel string) string { return filepath.Join(root, filepath.FromSlash(rel)) }
	put := func(rel string, size int) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(at(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at(rel), make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	there := func(rel string) bool { _, err := os.Lstat(at(rel)); return err == nil }
	for _, v := range steins("[Green]")[:3] {
		put(v, 500)
	}
	put("Steins;Gate/capa.jpg", 10)
	put("86/86 - 01.mkv", 700)
	put("note.txt", 5)
	outside := filepath.Join(t.TempDir(), "not on Anitsu")
	for _, dir := range []string{outside, at("Vacant")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, at("Shortcut")); err != nil {
		t.Fatal(err)
	}
	d.tab = TabLocal
	d.loadLocalDir(root, "Steins;Gate")

	d.press("x")
	d.shows("Delete from this device?", "Steins;Gate · 1.5 KiB", "folder with 4 files", "Compared with the backup:", "✓ Steins;Gate (3 ep): another version stays in Letra S/SG: 24 ep", "There is no trash here: it can't be undone.")
	d.press("enter")
	if !there("Steins;Gate") {
		t.Fatal("deleted without a yes")
	}

	// What came in after the question isn't what was asked about.
	d.press("x")
	put("Steins;Gate/new.mkv", 1)
	d.press("y")
	d.shows("Not deleted: it changed after you opened this window")
	d.press("esc")
	if !there("Steins;Gate/new.mkv") {
		t.Fatal("deleted something else than what was shown")
	}

	d.press("x", "y")
	if there("Steins;Gate") || d.modal != ModalNone || d.statusMsg != "Steins;Gate deleted · 1.5 KiB freed" || d.localVis[d.localCur].Name != "Vacant" {
		t.Fatalf("modal %v, toast %q, focus %s", d.modal, d.statusMsg, d.localVis[d.localCur].Name)
	}

	// Several, one inside another.
	for _, rel := range []string{"86", "86/86 - 01.mkv", "note.txt"} {
		d.selected[paths.FormatLocalTarget(at(rel))] = true
	}
	d.press("x")
	d.shows("2 items · 705 B", "✗ You lose: 86 (1 ep)", "note.txt · 5 B")
	d.press("y")
	if there("86") || there("note.txt") || len(d.selected) != 0 || d.statusMsg != "2 items deleted · 705 B freed" {
		t.Fatalf("toast %q, marked %q", d.statusMsg, d.selectedList())
	}

	// A link goes, and not what it points to.
	d.loadLocalDir(root, "Shortcut")
	d.press("x")
	d.shows("link: what it points to stays")
	d.press("y")
	if _, err := os.Stat(outside); err != nil || there("Shortcut") {
		t.Errorf("outside: %v; link there: %v", err, there("Shortcut"))
	}
	d.press("x")
	d.shows("empty folder")
	if d.press("y"); there("Vacant") {
		t.Error("the empty folder is still there")
	}

	// A part of a folder may go, and that is said.
	put("Stuck/a/1.mkv", 500)
	put("Stuck/b/2.mkv", 500)
	if err := os.Chmod(at("Stuck/b"), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(at("Stuck/b"), 0o755) })
	if os.Getuid() != 0 {
		d.loadLocalDir(root, "Stuck")
		d.press("x", "y")
		d.shows("✗ Not deleted: no permission to delete 2.mkv; a part was deleted")
		d.press("esc")
	}

	// The folder that the tab shows may go with its parent.
	put("A/B/1.mkv", 5)
	d.loadLocalDir(at("A/B"), "")
	d.selected[paths.FormatLocalTarget(at("A"))] = true
	if d.press("x", "y"); d.localDir != root || d.localErr != "" {
		t.Errorf("shows %s: %s", d.localDir, d.localErr)
	}
}

// Only asks, of real folders: nothing here deletes.
func TestMayDelete(t *testing.T) {
	dir := t.TempDir()
	in := func(rel string) string { return filepath.Join(dir, rel) }
	for _, p := range []string{in("Show/S1"), in("downloads/Show"), in("another")} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(in("another"), in("shortcut")); err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	keep := append(localKeep(in("downloads")), in("Show/S1/state"))
	for p, want := range map[string]bool{
		in("another"): true, in("shortcut"): true, in("downloads/Show"): true,
		in("downloads"): false, dir: false, in("Show/S1"): false, in("Show"): false, // it is needed, or has what is
		in("nothing"): false, "/": false, "/proc": false, "": false, ".": false, "another": false, in("another") + "/..": false,
		home: false, filepath.Dir(home): false, os.Getenv("ANICLI_CONFIG_DIR"): false, os.Getenv("ANICLI_CACHE_DIR"): false,
	} {
		if _, err := mayDelete(p, keep); (err == nil) != want {
			t.Errorf("mayDelete(%q): %v", p, err)
		}
	}
	// By its other name too.
	if _, err := mayDelete(in("another"), localKeep(in("shortcut"))); err == nil {
		t.Error("the download folder can be deleted where the link points to")
	}
}

func TestDeleteLocalProtects(t *testing.T) {
	d := newDeleteTest(t, "", nil)
	root := d.settings.DownloadDir
	ep := filepath.Join(root, "Show", "ep.mkv.part")
	if err := os.MkdirAll(filepath.Dir(ep), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ep, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.tab = TabLocal
	mark := func(p string) { d.selected = map[string]bool{paths.FormatLocalTarget(p): true} }

	mark(root)
	d.press("x")
	d.shows("Can't be deleted: aniCLI needs this folder, or something in it", "Enter · Back")
	d.press("s", "y", "esc")
	// Even if the window had let it through.
	if err := (deleteItem{path: root}).removeLocal(t.Context(), localKeep(root)); err == nil {
		t.Error("the download folder was deleted")
	}

	mark(filepath.Dir(ep))
	d.press("x")
	d.shows("! ep.mkv.part changed less than a minute ago: it may be downloading now.", "Y · Delete")
	d.press("esc")
	job, _ := d.addJobAt(-1, "download", "↓ Show", &queue.Job{DestDir: root}, "", "")
	job.Running = true
	job.Tracker.InitFiles([]string{"Show/ep.mkv"}, []int64{9})
	d.press("x")
	d.shows("Can't be deleted: it is in use: ↓ Show")
	d.press("y", "esc")
	if _, err := os.Stat(ep); err != nil {
		t.Fatal(err)
	}
	mark(filepath.Join(root, "Nothing"))
	d.press("x")
	d.shows("Can't be deleted: it isn't there any more")
	d.press("esc")

	// What waits in the queue doesn't keep it, nor does what the phone read.
	job.Running, job.left, job.saved.Targets = false, true, []string{paths.FormatLocalTarget(ep)}
	mark(filepath.Dir(ep))
	d.press("x")
	d.shows("! The transfer queue still needs this: ↓ Show", "Y · Delete")
	d.press("esc")
	job.Done = true
	video := filepath.Join(root, "Show", "1.mkv")
	if err := os.WriteFile(video, []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	testLibrary(t, d.Model)
	if !d.startLibrary() {
		t.Fatal(d.library.err)
	}
	t.Cleanup(d.stopLibrary)
	if code, body := libraryPage(t, d.Model, "/Downloads/Show/1.mkv", d.settings.LibraryPassword); code != 200 || body != "abc" {
		t.Fatalf("the library answers %d %q", code, body)
	}
	d.press("x")
	d.shows("! The library opened this a moment ago: someone may be watching.")
	d.press("esc")

	outside := filepath.Join(t.TempDir(), "Photos")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	mark(outside)
	d.press("x")
	d.shows("! It is outside the downloads folder.")
	d.press("esc")
}

func TestDeletedText(t *testing.T) {
	a, b := deleteItem{name: "A.tar.enc", size: 1 << 30}, deleteItem{name: "B.tar.enc", size: 2 << 30}
	for _, c := range []struct {
		f       deleteFound
		forever bool
		gone    []deleteItem
		want    string
	}{
		{deleteFound{trash: true}, false, []deleteItem{a}, "A.tar.enc went to Google Drive's trash"},
		{deleteFound{trash: true}, false, []deleteItem{a, b}, "2 items went to Google Drive's trash"},
		{deleteFound{trash: true}, true, []deleteItem{a, b}, "2 items deleted · 3.0 GiB freed"},
		{deleteFound{trash: true, mixed: true}, false, []deleteItem{a, b}, "2 items deleted"},
		{deleteFound{trash: true, mixed: true}, true, []deleteItem{a}, "A.tar.enc deleted · 1.0 GiB freed"},
		{deleteFound{}, false, []deleteItem{b}, "B.tar.enc deleted · 2.0 GiB freed"},
		{deleteFound{trash: true}, false, nil, ""},
	} {
		if got := deletedText(c.gone, &c.f, c.forever); got != c.want {
			t.Errorf("%+v, for good %v: %q, want %q", c.f, c.forever, got, c.want)
		}
	}
}

// The buttons, and what they do, stay on screen however long the list is.
func TestDeleteWindowKeepsItsButtons(t *testing.T) {
	for _, h := range []int{44, 20, 12} {
		m := muxTestModel(t, 42, h)
		f := &deleteFound{trash: true}
		for range 12 {
			f.items = append(f.items, deleteItem{name: "Kage_no_Jitsuryokusha_ni_Naritakute.tar.enc", where: "gdrive:Animes/Letra K", size: 5 << 30, lines: []string{"✗ You lose: Kage no Jitsuryokusha ni Naritakute! (20 ep)"}, loses: true})
		}
		m.modal, m.del = ModalDelete, deleteState{found: f, stop: func() {}}
		for _, k := range []string{"", "pgdown", "down", "up", "pgup"} {
			if k != "" {
				keys(m, k)
			}
			view := m.View()
			assertFits(t, view, 42, h, "delete")
			if text := screen(m); !strings.Contains(text, "N · Back") || !strings.Contains(text, "Y · To the trash") {
				t.Fatalf("%d rows, after %q:\n%s", h, k, text)
			}
		}
		if h > 12 {
			wantOnScreen(t, m, "t deletes it for good")
		}
	}
	// A late answer about something else changes nothing.
	m := muxTestModel(t, 42, 40)
	m.del.seq, m.modal = 5, ModalDelete
	if m.Update(msgDeleteFound{4, &deleteFound{}}); m.del.found != nil {
		t.Error("took the answer of another window")
	}
}

// What is there is told even if the answer comes while a question is open
// over the window.
func TestDeleteFoundUnderAQuestion(t *testing.T) {
	d := newDeleteTest(t, "", map[string][]string{"one:Letra S/Eight": eightySix()})
	d.openDir("one:Animes/Letra S")
	_, look := d.Update(keyMsgFromString("x"))
	d.openConfirm(confirmState{title: "Quit aniCLI?", danger: true})
	follow(d.Model, look)
	if d.modal != ModalConfirm {
		t.Fatalf("modal %v", d.modal)
	}
	d.press("n")
	d.shows("Delete from the remote?", "Eight.tar.enc", "✗ You lose: 86 (11 ep)")
	d.press("enter")
	d.wantLeft("one:Letra S/Eight")
}
