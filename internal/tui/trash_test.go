package tui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/transfer"
)

// trashTest is a backup whose first remote has a trash: a folder of the
// test, which is all that the rclone here can empty.
type trashTest struct {
	*deleteTest
	bin  string // the folder
	hold string // while it is there, emptying takes its time
}

func newTrashTest(t *testing.T, containers map[string][]string) *trashTest {
	t.Helper()
	bin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone isn't available")
	}
	dir := t.TempDir()
	x := &trashTest{bin: filepath.Join(dir, "trash"), hold: filepath.Join(dir, "waits")}
	conf, log := filepath.Join(dir, "trash.conf"), filepath.Join(dir, "log")
	if err := errors.Join(os.Mkdir(x.bin, 0o755), os.WriteFile(conf, []byte("[one]\ntype = alias\nremote = "+x.bin+"\n[two]\ntype = alias\nremote = "+x.bin+"/nothing\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	x.deleteTest = newDeleteTest(t, `case "$all" in
cleanup*) echo "$all" >> '`+log+`'
  while [ -e '`+x.hold+`' ]; do sleep 0.02; done
  case "$all" in *failing*) echo "2026/12/22 10:00:00 NOTICE: Failed to cleanup: no permission" >&2; exit 1;; esac
  rm -r '`+x.bin+`'/*; exit;;
*--drive-trashed-only*) exec `+bin+` "$@" --config '`+conf+`';;
esac`, containers)
	x.log = log
	x.settings.DefaultPassword = "password"
	cs := x.backup.inv.Containers
	x.backupScan = func(context.Context, backup.Options) ([]backup.Container, string, error) { return cs, "", nil }
	x.remoteSpaceFn = func(_ context.Context, r string) (archive.Space, error) {
		if r != "one:Animes" {
			return archive.Space{Free: 9 << 30, Total: 15 << 30}, nil
		}
		return archive.Space{Total: 15 << 30, Used: 90 << 30, Trashed: 2 << 30}, nil
	}
	x.tab = TabRemote
	return x
}

// put has files in the trash; those of a container are inside it.
func (x *trashTest) put(name string, files ...string) {
	x.t.Helper()
	to := filepath.Join(x.bin, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		x.t.Fatal(err)
	}
	if len(files) == 0 {
		if err := os.WriteFile(to, []byte("some"), 0o600); err != nil {
			x.t.Fatal(err)
		}
		return
	}
	src, made := filepath.Join(x.t.TempDir(), "X"), x.t.TempDir()
	for _, f := range files {
		p := filepath.Join(src, filepath.FromSlash(f))
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(f), 0o600)); err != nil {
			x.t.Fatal(err)
		}
	}
	plan, err := transfer.BuildLocalPlan([]string{src})
	if err != nil {
		x.t.Fatal(err)
	}
	if _, err := archive.Upload(context.Background(), nil, plan, transfer.StreamOptions{RemoteDir: ":local:" + made, RemoteChosen: true, Password: "password", DriveChunkSize: "8M"}, archive.IfExistsAdd); err != nil {
		x.t.Fatal(err)
	}
	var found []string
	_ = filepath.WalkDir(made, func(p string, _ os.DirEntry, _ error) error {
		if strings.HasSuffix(p, ".tar.enc") {
			found = append(found, p)
		}
		return nil
	})
	if len(found) != 1 {
		x.t.Fatalf("made %q", found)
	}
	if err := os.Rename(found[0], to); err != nil {
		x.t.Fatal(err)
	}
}

func (x *trashTest) wantModal(want ModalKind) {
	x.t.Helper()
	if x.modal != want {
		x.t.Fatalf("modal %v, want %v:\n%s", x.modal, want, screen(x.Model))
	}
}

func (x *trashTest) wantEmptied(times int) {
	x.t.Helper()
	calls := x.calls()
	if len(calls) != times {
		x.t.Fatalf("emptied with %q, want %d times", calls, times)
	}
	for _, c := range calls {
		if !strings.HasPrefix(c, "cleanup one: ") {
			x.t.Fatalf("emptied the wrong one: %q", c)
		}
	}
}

func TestTrashWindow(t *testing.T) {
	x := newTrashTest(t, map[string][]string{"one:Letra S/SG": steins("[Blue] [BD 1080p]")})
	x.put("Animes/Letra S/SG.tar.enc", steins("[Green] [WEB 720p]")...) // at the place of another
	x.put("Animes/0-9/86.tar.enc", eightySix()...)
	x.put("Uploads/a.7z.001")
	x.put("Uploads/a.7z.002")
	x.put("notes.txt")
	x.put("Animes/.anicli/sync.tar.enc")

	x.press("o")
	x.shows("2.0 GiB in the trash", "e Opening the trash")
	x.press("down")
	if v := screen(x.Model); strings.Contains(v, "Opening the trash") {
		t.Errorf("offers to empty what has nothing:\n%s", v)
	}
	x.press("up", "e")
	x.wantModal(ModalTrash)
	x.shows("one · 6 files · ", "It is the trash of the whole account: it also has what was deleted outside aniCLI.",
		"✗ 1 container has episodes that aren't in the backup", "✓ 1 container is another version of what is in the backup",
		"! 3 files from outside aniCLI · 12 B", "✓ 1 file of aniCLI itself", "! The account says there are 2.0 GiB more, which don't show here",
		"Missing from the backup To keep one, choose it with ↑↓ and restore it with R. ○ 86.tar.enc · ", "Animes/0-9 · from ", "✗ You lose: 86 (11 ep)",
		"In another version ○ SG.tar.enc · ", "✓ Steins;Gate (24 ep): another version stays in Letra S/SG: 24 ep · 516 B · [Blue] [BD 1080p]",
		"From outside aniCLI Uploads/ · 2 files · 8 B notes.txt · 4 B", "Emptying deletes for good, with no way back.", "Y · Empty N · Back")

	// Looking is all that Enter does, and one key alone empties nothing.
	x.press("enter")
	x.wantModal(ModalRemotes)
	x.press("e", "y")
	x.wantModal(ModalConfirm)
	x.shows("Really empty it?", "All that is in the trash of one goes for good: 6 files, ", "It can't be undone.", "✗ 1 container has episodes that aren't in the backup", "! 3 files from outside aniCLI")
	if v := screen(x.Model); strings.Contains(v, "another version") || strings.Contains(v, "Not seen yet") {
		t.Errorf("tells of what isn't lost:\n%s", v)
	}
	x.press("enter")
	x.wantModal(ModalTrash)
	x.press("right", "enter", "n")
	x.wantModal(ModalTrash)
	x.press("y", "esc", "q")
	x.wantModal(ModalRemotes)
	x.wantEmptied(0)

	x.press("e", "right", "enter", "y")
	x.wantModal(ModalRemotes)
	x.wantEmptied(1)
	if x.statusIsErr || !strings.HasPrefix(x.statusMsg, "Trash of one emptied: ") || x.deleting != 0 {
		t.Errorf("toast %q, %d still going", x.statusMsg, x.deleting)
	}
	x.shows("trash emptied at "+time.Now().Format("15:"), "Google frees the space little by little")
	x.wantLeft("one:Letra S/SG")
	x.press("e")
	x.shows("There is nothing in the trash of one.", "Enter · Back")
	x.press("s", "y", "right", "enter")
	x.wantModal(ModalRemotes)
	x.wantEmptied(1)
}

// What got to the trash after the window was opened isn't deleted unseen.
func TestTrashThatChanges(t *testing.T) {
	x := newTrashTest(t, nil)
	x.put("Uploads/a")
	x.press("o", "e")
	x.put("Uploads/b")
	x.press("y", "y")
	x.wantModal(ModalTrash)
	x.shows("✗ Couldn't empty it: it changed after you opened this window, so nothing was deleted: look at it again", "Enter · Back")
	x.press("y")
	x.wantEmptied(0)
	x.press("enter", "e")
	x.shows("one · 2 files", "Uploads/ · 2 files")

	x.settings.RcloneFlags = append(x.settings.RcloneFlags, "--user-agent=failing")
	x.press("y", "y")
	x.shows("✗ Couldn't empty it: rclone cleanup failed: exit status 1 (no permission)")
	if len(x.remotes.emptied) != 0 {
		t.Error("it is said to be empty")
	}
}

// Emptying goes on when the window is left, and quitting asks about it.
func TestTrashEmptiedMeanwhile(t *testing.T) {
	x := newTrashTest(t, nil)
	x.put("Uploads/a")
	start := func() (finish func()) {
		t.Helper()
		if err := os.WriteFile(x.hold, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		x.press("y")
		_, run := x.Update(keyMsgFromString("y"))
		done := make(chan tea.Msg, 1)
		go func() { done <- run() }()
		return func() {
			t.Helper()
			if err := os.Remove(x.hold); err != nil {
				t.Fatal(err)
			}
			_, next := x.Update(<-done)
			follow(x.Model, next)
		}
	}
	x.press("o", "e")
	finish := start()
	x.shows("Emptying…", "Esc Leave it emptying")
	x.press("s", "y", "enter") // do nothing now
	x.wantModal(ModalTrash)
	x.press("esc")
	x.wantModal(ModalRemotes)
	if x.statusMsg != "Still emptying; aniCLI tells you when it is done" {
		t.Errorf("toast %q", x.statusMsg)
	}
	x.press("e")
	x.shows("Emptying…")
	if x.quitCmd(); x.modal != ModalConfirm {
		t.Fatal("quits in the middle of it")
	}
	x.shows("It is still deleting, moving or restoring what you asked for")
	finish() // under the question
	x.press("n")
	x.wantModal(ModalRemotes) // there is nothing left to show in the window
	x.wantEmptied(1)

	// With the windows closed, a failure is told anyway.
	x.put("Uploads/b")
	x.settings.RcloneFlags = append(x.settings.RcloneFlags, "--user-agent=failing")
	x.press("e")
	finish = start()
	x.press("esc", "esc")
	x.wantModal(ModalNone)
	finish()
	x.wantModal(ModalNone)
	if want := "Trash of one: rclone cleanup failed: exit status 1 (no permission)"; !x.statusIsErr || x.statusMsg != want || x.deleting != 0 {
		t.Errorf("toast %q, want %q; %d still going", x.statusMsg, want, x.deleting)
	}
	x.press("o", "e")
	x.shows("one · 1 file · 4 B") // the failure was told already
}

// The backup is read again before it is compared, as what was sent since
// counts. Until then, and when it can't be, the window says so.
func TestTrashWaitsForTheBackup(t *testing.T) {
	x := newTrashTest(t, map[string][]string{"one:0-9/86": eightySix()})
	x.put("Animes/86.tar.enc", eightySix()...)
	known := x.backup.inv.Containers
	x.backup.inv = nil // never read
	read := make(chan []backup.Container)
	x.backupScan = func(_ context.Context, opts backup.Options) ([]backup.Container, string, error) {
		opts.OnRead(3, 34, []backup.Container{{Target: "one:Animes/Old.tar.enc", Name: "Old.tar.enc", Found: 120}})
		return <-read, "", nil
	}
	x.press("o")
	var step func(tea.Cmd) // follow, but for what waits for the reading to go on
	step = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		switch msg := cmd().(type) {
		case nil, msgTick:
		case tea.BatchMsg:
			for _, c := range msg {
				step(c)
			}
		case msgBackup:
			x.Update(msg)
		default:
			_, next := x.Update(msg)
			step(next)
		}
	}
	open := func() {
		t.Helper()
		if step(keys(x.Model, "e")); x.backup.feed == nil {
			t.Fatal("the backup isn't being read")
		}
	}
	open()
	x.shows("First reading what changed in the backup… 3 of 34", "Old.tar.enc is old and has no index: 120 files found so far", "Y · Empty")
	x.press("y")
	x.shows("? I haven't seen all that is in it yet")
	x.press("n")
	feed := x.backup.feed
	known = append(known, backup.Container{Target: "one:Animes/Bad.tar.enc", Name: "Bad.tar.enc", Err: "another password"})
	read <- known
	follow(x.Model, x.waitBackup(feed))
	x.shows("! Couldn't read Bad, of the backup: what is in it counts here as if it were missing.", "✓ 1 container is another version of what is in the backup")
	x.press("esc")

	// It can't be read, and there is nothing from before.
	x.backup.inv = nil
	x.backupScan = func(context.Context, backup.Options) ([]backup.Container, string, error) {
		return nil, "", errors.New("no network")
	}
	x.press("e")
	x.shows("? I don't know whether the backup has what is in these containers. Couldn't read the backup: no network", "? I don't know what is in 1 container", "Couldn't be seen ○ 86.tar.enc")

	// Nor without the password.
	x.press("esc")
	x.settings.DefaultPassword = ""
	x.press("e")
	x.shows("? The containers' password is missing, so I don't know what is in them.", "Y · Empty")
}

func TestTrashThatIsLeft(t *testing.T) {
	x := newTrashTest(t, nil)
	x.put("Animes/86.tar.enc", eightySix()...)
	x.press("o")
	_, cmd := x.Update(keyMsgFromString("e"))
	x.shows("Looking at what is in the trash…")
	x.press("y", "enter") // there is nothing to answer yet
	x.wantModal(ModalTrash)
	x.press("esc")
	x.wantModal(ModalRemotes)
	first := x.trash.ctx
	if first.Err() == nil {
		t.Error("goes on looking")
	}
	x.press("down")
	follow(x.Model, func() tea.Msg { _, c := x.Update(keyMsgFromString("e")); return c() }) // of the other remote
	if x.trash.remote != "two:Animes" || x.trash.found == nil {
		t.Fatalf("%+v", x.trash)
	}
	was := x.trash.found
	follow(x.Model, cmd) // the first answers late
	if x.trash.found != was {
		t.Error("shows the trash of another remote")
	}

	x.trash.found = &trashFound{err: archive.ErrNoTrash}
	x.shows("✗ only Google Drive's trash can be emptied from here", "Enter · Back")
	x.press("y", "enter")
	x.wantModal(ModalRemotes)
	x.wantEmptied(0)
}

func TestTrashSays(t *testing.T) {
	x := newTrashTest(t, nil)
	f := &trashFound{stage: trashTold, trash: archive.Trash{Root: "one:Animes", Files: make([]archive.RemoteEntry, 2)}, rest: []trashPlace{{name: "x", files: 2, size: 9}}}
	x.modal, x.trash = ModalTrash, trashState{remote: "one:Animes", found: f, stop: func() {}}
	x.shows("It is what was deleted from this folder of a shared drive: one:Animes", "! 2 files from outside aniCLI")
	f.trash.Crypt = true
	x.shows("? 2 files with names encrypted by rclone (crypt): they may be the backup's", "With their names encrypted")
	for want, fate := range map[trashKind]backup.Fate{
		trashOnly:    {Container: backup.Container{Read: true}, Seasons: []backup.SeasonFate{{Lost: []string{"1"}}}, Extras: 1},
		trashExtras:  {Container: backup.Container{Read: true}, Seasons: []backup.SeasonFate{{}}, Extras: 1},
		trashVersion: {Container: backup.Container{Read: true}, Seasons: []backup.SeasonFate{{}, {Other: new(backup.Share)}}},
		trashSame:    {Container: backup.Container{Read: true}, Kept: 2},
		trashUnknown: {Container: backup.Container{Read: true}},
	} {
		if got := trashKindOf(fate); got != want {
			t.Errorf("%+v is of kind %d, want %d", fate, got, want)
		}
	}
	if got := trashKindOf(backup.Fate{Container: backup.Container{Read: true}, Other: 60 << 20}); got != trashExtras {
		t.Errorf("music is of kind %d", got)
	}
	if got := trashKindOf(backup.Fate{Container: backup.Container{Err: "x"}}); got != trashUnknown {
		t.Errorf("an unread one is of kind %d", got)
	}
}
