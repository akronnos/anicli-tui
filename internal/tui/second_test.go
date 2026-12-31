package tui

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
	"anicli-tui/internal/transfer/mkvtest"
)

// newSecondTest is a backup of real containers, and a folder where a second
// copy can go. The user rated Steins;Gate best, and 86 less.
func newSecondTest(t *testing.T) (d *deleteTest, to string) {
	t.Helper()
	t.Setenv(config.EnvPasswordVar, "")
	all := map[string][]string{"one:Letra O/Eight": eightySix(), "one:Letra S/SG": steins("[Blue]"), "two:Letra T/Trigun": {"Trigun/Trigun - 01.mkv"}}
	d = newDeleteTest(t, "", all)
	d.settings.DefaultPassword = "secret"
	for name, videos := range all {
		var files []string
		for _, v := range videos {
			files = append(files, v, "contents of "+v)
		}
		d.box(name, files...)
	}
	for i := range backupList() {
		it := backupList()[i]
		if it.ListStatus.Score = 0; strings.HasPrefix(it.Node.Title, "Steins;Gate") {
			it.ListStatus.Score = 10
		} else if strings.HasPrefix(it.Node.Title, "86") {
			it.ListStatus.Score = 7
		}
		d.malRaw = append(d.malRaw, it)
	}
	d.malConnected = true
	d.rematchMAL()
	d.readBackup(all)
	return d, filepath.Join(t.TempDir(), "Second")
}

// box writes a container with the given files.
func (d *deleteTest) box(name string, files ...string) {
	d.t.Helper()
	var plain, enc bytes.Buffer
	tw := tar.NewWriter(&plain)
	for i := 0; i < len(files); i += 2 {
		err := tw.WriteHeader(&tar.Header{Name: files[i], Mode: 0o644, Size: int64(len(files[i+1]))})
		if _, werr := io.WriteString(tw, files[i+1]); errors.Join(err, werr) != nil {
			d.t.Fatal(err, werr)
		}
	}
	ew, err := crypto.NewEncryptWriter(&enc, "secret")
	if err != nil {
		d.t.Fatal(err)
	}
	err = tw.Close()
	_, werr := ew.Write(plain.Bytes())
	if err := errors.Join(err, werr, ew.Close(), os.WriteFile(d.file(name), enc.Bytes(), 0o644)); err != nil {
		d.t.Fatal(err)
	}
}

// tells is shows for long paths, which break anywhere on a narrow screen.
func (d *deleteTest) tells(want ...string) {
	d.t.Helper()
	flat := func(s string) string { return strings.Join(strings.Fields(s), "") }
	view := ""
	for line := range strings.Lines(screen(d.Model)) {
		if from, to := strings.Index(line, "│"), strings.LastIndex(line, "│"); from >= 0 && to > from {
			line = line[from+len("│") : to] // without what is behind the window
		}
		view += flat(strings.ReplaceAll(line, "▌", ""))
	}
	for _, w := range want {
		if !strings.Contains(view, flat(w)) {
			d.t.Fatalf("no %q in:\n%s", w, screen(d.Model))
		}
	}
}

// job is the transfer that was queued last.
func (d *deleteTest) job() *TransferJob {
	d.t.Helper()
	if len(d.jobs) == 0 {
		d.t.Fatal("no transfer")
	}
	return slices.MaxFunc(d.jobs, func(a, b *TransferJob) int { return a.ID - b.ID })
}

func (d *deleteTest) openSecondSection() {
	d.t.Helper()
	follow(d.Model, d.openBackup())
	d.backup.section, d.backup.picked = backupSecond, true
}

// copied checks which containers the second place has, as they are in the
// backup.
func (d *deleteTest) copied(to string, names ...string) {
	d.t.Helper()
	var got []string
	_ = filepath.WalkDir(to, func(p string, e os.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			rel, _ := filepath.Rel(to, p)
			got = append(got, strings.TrimSuffix(filepath.ToSlash(rel), ".tar.enc"))
		}
		return nil
	})
	var want []string
	for _, n := range names {
		_, rel, _ := strings.Cut(n, ":")
		want = append(want, rel)
		a, _ := os.ReadFile(d.file(n))
		b, err := os.ReadFile(filepath.Join(to, rel+".tar.enc"))
		if err != nil || !bytes.Equal(a, b) {
			d.t.Errorf("%s isn't as in the backup: %d and %d bytes, %v", n, len(a), len(b), err)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		d.t.Errorf("the second place has %q, want %q", got, want)
	}
}

// From the Remote tab: where it goes is asked for first, then it is copied, or
// only checked.
func TestSecondCopyInTheRemoteTab(t *testing.T) {
	d, to := newSecondTest(t)
	d.openDir("one:Animes/Letra S")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.press("C")
	d.tells("Second copy", "SG.tar.enc ·", "one:Animes/Letra S", "There is no place for a second copy yet", "Enter · Choose where v · Only check Esc · Back")
	d.press("enter")
	if d.modal != ModalEditSetting || d.editSettingKey != "second_copy" || d.tab != TabSettings {
		t.Fatalf("modal %v for %q, tab %v", d.modal, d.editSettingKey, d.tab)
	}
	d.editSettingIn.SetValue("one:Animes/Copy")
	if d.press("enter"); d.modal != ModalEditSetting || !strings.Contains(d.statusMsg, "one:Animes is the backup's already") {
		t.Errorf("modal %v, said %q", d.modal, d.statusMsg)
	}
	d.editSettingIn.SetValue(to + "/")
	d.press("enter")
	if s, err := config.Load(); err != nil || s.SecondCopy != to || d.modal != ModalNone {
		t.Fatalf("saved %q, %v, modal %v", s.SecondCopy, err, d.modal)
	}
	d.tells("Second copy of the backup " + to)

	d.openDir("one:Animes/Letra S")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.selected["Animes/Letra A/Ano"] = true
	one := paths.FormatRemotePartialTarget("one:Animes/Letra S/SG.tar.enc", "Steins;Gate/01.mkv") // of its files, to restore
	d.selected[one] = true
	d.press(" ", "C")
	d.tells("To "+to, "✓ It fits: 25.0 KiB go and", "! "+to+" is on the same disk as the system", "What goes to the disk is read back from it", "If one there has more than in the backup, it stays as it is",
		"Enter · Copy v · Only check Esc · Back", "t Replace · Esc")
	d.press("t")
	d.tells("! If one there has more than in the backup, it is replaced all the same", "t Keep · Esc")
	d.press("t")
	w, h := d.width, d.height
	d.Update(tea.WindowSizeMsg{Width: 42, Height: 21}) // with the keyboard open
	d.tells("! It is on the same disk as the system. Is the external disk mounted?", "Enter · Copy")
	d.Update(tea.WindowSizeMsg{Width: w, Height: h})
	d.press("enter")
	if d.modal != ModalNone || d.tab != TabTransfers || len(d.jobs) != 1 {
		t.Fatalf("modal %v, tab %v, %d jobs", d.modal, d.tab, len(d.jobs))
	}
	if got := d.selectedList(); !slices.Equal(got, []string{"Animes/Letra A/Ano", one}) {
		t.Errorf("marked: %q", got)
	}
	if j := d.job().saved; j.Kind != queue.Copy || j.RemoteDir != to || j.Replace || j.Through || j.Anew || !j.Password || j.Typed || !slices.Equal(j.Targets, []string{"one:Animes/Letra S/SG.tar.enc"}) {
		t.Errorf("job %+v", j)
	}
	d.wait()
	d.tells("[OK] Copy SG → /", "1 container(s) copied to "+to)
	d.copied(to, "one:Letra S/SG")

	d.openDir("one:Animes/Letra S")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.press("C")
	d.tells("✓ Checked now: it is whole", "✓ It is all there already", "v · Check again Esc · Back") // on its way to the disk
	if d.press("enter"); d.modal != ModalNone || len(d.jobs) != 1 {
		t.Errorf("modal %v, %d jobs", d.modal, len(d.jobs))
	}
	d.press("C", "v")
	d.wait()
	if j := d.job().saved; j.Kind != queue.Check || j.Label != "Check SG" || !j.Again || !slices.Equal(j.Targets, []string{"one:Animes/Letra S/SG.tar.enc"}) {
		t.Errorf("job %+v", j)
	}
	d.tells("[OK] Check SG", "1 whole file(s)")

	// Of several, only what wasn't checked is read.
	for dir, name := range map[string]string{"one:Animes/Letra S": "SG.tar.enc", "one:Animes/Letra T": "Trigun.tar.enc"} {
		d.openDir(dir)
		d.remoteCur = d.remoteVisIndex(name)
		d.press(" ")
	}
	d.press("C")
	d.tells("2 container(s) · ", "1 checked before: v only reads the rest.", "v · Only check")
	d.press("v")
	d.wait()
	if d.job().saved.Again {
		t.Error("reads again what was checked")
	}
	d.tells("1 whole file(s); 1 checked before")

	// A folder, with a password that has to be typed. The place itself can be
	// read too, but not copied to itself.
	d.settings.DefaultPassword = ""
	d.openDir("one:Animes")
	d.remoteCur = d.remoteVisIndex("Letra T")
	d.press("C")
	d.tells("Letra T · 2.0 KiB", "two:Animes · 1 container", "✓ It fits")
	d.press("enter")
	d.tells("Password of the containers", "On their way, the containers are opened to be checked. Type their password:", "• Copy Letra T → "+to)
	for _, r := range "secret" {
		d.press(string(r))
	}
	d.press("enter")
	d.wait()
	d.copied(to, "one:Letra S/SG", "two:Letra T/Trigun")
	d.openDir(to + "/Letra S")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.press("C")
	d.tells("This isn't of the backup, so it can only be checked", "✓ Checked now: it is whole", "v · Check again Esc · Back")
	if strings.Contains(screen(d.Model), "· Copy") {
		t.Errorf("offers to copy it to itself:\n%s", screen(d.Model))
	}
	n := len(d.jobs)
	if d.press("enter"); d.modal != ModalNone || len(d.jobs) != n {
		t.Errorf("modal %v, %d jobs more", d.modal, len(d.jobs)-n)
	}
}

// An episode that was damaged before it came into a container isn't a damaged
// container: that one is whole, and can be copied.
func TestCheckNamesDamagedEpisodes(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		d, to := newSecondTest(t)
		d.settings.SecondCopy = to
		var files []string
		for ep := range 5 {
			files = append(files, fmt.Sprintf("Merged/Merged - %02d.mkv", ep+1), string(mkvtest.Episode(20+ep, 3*ep+1)))
		}
		d.box("one:Letra O/Merged", files...)
		d.openDir("one:Animes/Letra O")
		d.remoteCur = d.remoteVisIndex("Merged.tar.enc")
		d.press("C", "v")
		d.wait()
		d.tells("Merged - 01.mkv: "+i18n.F("damaged at %s: %s", "00:01", i18n.T("audio")+" jpn"), "✗")

		d.modal = ModalNone
		d.openDir("one:Animes/Letra O")
		for _, size := range [][2]int{{120, 40}, {42, 37}, {42, 21}} {
			d.width, d.height = size[0], size[1]
			d.remoteCur = d.remoteVisIndex("Merged.tar.enc")
			d.press("C")
			said := ""
			for range 60 { // to its end
				view := screen(d.Model)
				for line := range strings.Lines(view) {
					if w := lipgloss.Width(strings.TrimRight(line, "\n")); w > size[0] {
						t.Fatalf("a line of %d columns in %d:\n%s", w, size[0], view)
					}
				}
				said += strings.Join(strings.Fields(strings.NewReplacer("│", "", "┃", "", "▌", "").Replace(view)), "")
				d.press("down")
			}
			for _, want := range []string{"Merged-05.mkv:", "00:13", strings.Join(strings.Fields(i18n.F("✓ Checked %s: apart from that, all is whole.", i18n.T("now"))), "")} {
				if !strings.Contains(said, want) {
					t.Errorf("%v: no %q in\n%s", size, want, screen(d.Model))
				}
			}
			d.press("esc")
		}
	})
}

// The window "Backup" tells what has no second copy, the best rated first, and
// what a check found.
func TestSecondCopyInTheBackupWindow(t *testing.T) {
	d, to := newSecondTest(t)
	d.openSecondSection()
	d.tells("› 2nd copy –", "There is no second copy of the backup yet. Enter chooses where", "↵ Choose")
	if d.press("enter"); d.modal != ModalEditSetting || d.editSettingKey != "second_copy" {
		t.Fatalf("modal %v for %q", d.modal, d.editSettingKey)
	}
	d.editSettingIn.SetValue(to)
	d.press("enter")
	d.openSecondSection()
	d.tells("› 2nd copy 3", to+": nothing yet · seen now", "3 missing · 39.1 KiB", "› ○ ★10 SG", "◈ one:Animes/Letra S/SG.tar.enc ○ ★7 Eight", "○ Trigun")
	if d.press("x"); d.modal != ModalBackup {
		t.Fatalf("modal %v", d.modal)
	}
	d.press("down", " ", "down", " ", "c")
	d.tells("2 container(s) ·", "Eight.tar.enc", "Trigun.tar.enc", "✓ It fits: 14.1 KiB go")
	d.press("enter")
	d.wait()
	d.copied(to, "one:Letra O/Eight", "two:Letra T/Trigun")
	if len(d.backup.marked) > 0 {
		t.Errorf("still marked: %v", d.backup.marked)
	}
	d.openSecondSection()
	d.secondTick()
	d.tells("› 2nd copy 1", to+": 2 container(s) · 14.1 KiB", "1 missing · 25.0 KiB", "› ○ ★10 SG")

	// All of it: what came since the backup was read too.
	d.box("one:Letra O/New", "New/ep1.mkv", "new")
	d.press("C")
	d.tells("All that has no second copy: 1 container(s)", "First those of the anime you rated highest", "Enter · Copy Esc · Back")
	d.press("v") // that is for single ones
	d.press("enter")
	if j := d.job().saved; j.Label != "Copy all that is missing → "+to || !slices.Equal(j.Targets, []string{"one:Animes/Letra S/SG.tar.enc", "one:Animes"}) {
		t.Errorf("job %+v", j)
	}
	d.wait()
	d.copied(to, "one:Letra O/Eight", "two:Letra T/Trigun", "one:Letra S/SG", "one:Letra O/New")
	d.openSecondSection()
	d.secondTick()
	d.tells("› 2nd copy ✓", "✓ All of the backup has a second copy", "r Read again · Esc")

	// Damaged episodes are told by container, all of them for the one in focus.
	seen := d.backup.second
	box := func(name string) backup.Container {
		return backup.Container{Name: name + ".tar.enc", Target: "one:Animes/" + name + ".tar.enc"}
	}
	d.backup.second = &backup.Second{Root: to, At: time.Now(), Have: 2}
	for ep := range 5 {
		for _, name := range []string{"A", "B"} {
			d.backup.second.Videos = append(d.backup.second.Videos, backup.DamagedVideo{Container: box(name), Video: archive.BadVideo{Path: fmt.Sprintf("x/%s%d.mkv", name, ep+1), Wrong: "damaged at 00:08: video"}})
		}
	}
	slices.SortStableFunc(d.backup.second.Videos, func(a, b backup.DamagedVideo) int { return strings.Compare(a.Name, b.Name) })
	d.tells("› 2nd copy 2", "› ○ ! A 5 damaged episode(s): merge or download them again A1.mkv: damaged at 00:08: video A2.mkv", "A5.mkv: damaged at 00:08: video ○ ! B 5 damaged", "B2.mkv: damaged at 00:08: video … and 3 more")
	d.backup.second = seen

	// The disk changed something. Only reading it all again tells.
	there := filepath.Join(to, "Letra S/SG.tar.enc")
	raw, _ := os.ReadFile(there)
	st, _ := os.Stat(there)
	if err := errors.Join(os.WriteFile(there, raw[:len(raw)-1000], 0o644), os.Chtimes(there, st.ModTime(), st.ModTime())); err != nil {
		t.Fatal(err)
	}
	d.press("v")
	d.tells("Check the second copy?", "are read from the disk to their end", "Y · Check N · Back")
	d.press("enter")
	if j := d.job().saved; j.Kind != queue.Check || !j.Again || !slices.Equal(j.Targets, []string{to}) {
		t.Errorf("job %+v", j)
	}
	d.wait()
	d.tells("[Error] Check the second copy", "damaged: SG.tar.enc (it is cut after Steins;Gate - 24.mkv)")
	d.openSecondSection()
	d.secondTick()
	d.tells("› 2nd copy 2", "› ○ ✗ SG", "In the second copy: it is cut after Steins;Gate - 24.mkv", "○ ★10 SG", "another version is there, or only a part")
	d.press("esc")
	d.openDir(to + "/Letra S")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.press("C")
	d.tells("✗ SG.tar.enc: it is cut after Steins;Gate - 24.mkv", "v · Only check")
	d.press("esc")
	d.openSecondSection()
	d.press("c")
	d.tells("SG.tar.enc ·", "✓ Checked now: it is whole", "✓ It fits") // the one in the backup
	d.press("enter")
	d.wait()
	d.copied(to, "one:Letra O/Eight", "two:Letra T/Trigun", "one:Letra S/SG", "one:Letra O/New")

	// Something is gone from there meanwhile: r looks.
	d.openSecondSection()
	d.secondTick()
	d.tells("› 2nd copy ✓")
	if err := os.Remove(filepath.Join(to, "Letra O/New.tar.enc")); err != nil {
		t.Fatal(err)
	}
	d.press("r")
	d.tells("› 2nd copy 1", "› ○ New")

	// A copy ends while the window is open.
	err := archive.CopyToSecond(t.Context(), []string{"one:Animes/Letra O/New.tar.enc"}, archive.SecondOptions{
		DeleteOptions: queue.DeleteOptions(d.settings, false), To: to, Password: "secret", Tracker: transfer.NewTracker("", nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	d.secondTick()
	d.tells("› 2nd copy 1")
	d.secondsDone.Add(1)
	d.secondTick()
	d.tells("› 2nd copy ✓")
	d.press("o")
	if d.modal != ModalNone || d.tab != TabRemote || !slices.Equal(d.remoteNames(), []string{"Letra O", "Letra S", "Letra T"}) {
		t.Errorf("modal %v, tab %v, lists %q", d.modal, d.tab, d.remoteNames())
	}
}

func TestWhatIsKnownOfContainers(t *testing.T) {
	then := time.Now().Add(-3*24*time.Hour - time.Minute)
	for _, c := range []struct {
		containers, whole int
		want              string
	}{
		{2, 0, ""},
		{2, 1, "1 checked before: v only reads the rest."},
		{1, 1, "✓ Checked 3 days ago: it is whole."},
		{2, 2, "✓ Checked already, the first 3 days ago: they are whole."},
	} {
		if got := (&secondFound{containers: c.containers, whole: c.whole, oldest: then}).known(); got != c.want {
			t.Errorf("%d of %d: %q, want %q", c.whole, c.containers, got, c.want)
		}
	}
}

// A disk that isn't there isn't taken for one that lost all, unless the user
// says so.
func TestSecondCopyThatIsGone(t *testing.T) {
	d, to := newSecondTest(t)
	d.settings.SecondCopy = to
	d.openDir("one:Animes/Letra S")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.press("C", "enter")
	d.wait()
	if err := os.RemoveAll(to); err != nil {
		t.Fatal(err)
	}
	d.openDir("one:Animes/Letra O")
	d.remoteCur = d.remoteVisIndex("Eight.tar.enc")
	d.queueLong(queue.Job{Kind: queue.Copy, Label: "Copy Eight", Targets: []string{"one:Animes/Letra O/Eight.tar.enc"}, RemoteDir: to}, "")
	d.wait()
	d.tells("[Error] Copy Eight", "there were 1 container(s) of the second copy, and now there is none: is the disk connected?", "It is kept: with the disk connected, r tries again · x discards")
	if j := d.job(); !j.saved.Gone || !j.retryAt.IsZero() {
		t.Errorf("job %+v, again at %v", j.saved, j.retryAt)
	}

	d.openSecondSection()
	d.tells("! in "+to+" there were 1 container(s)", "› 2nd copy 2")
	d.press("esc")
	d.openDir("one:Animes/Letra O")
	d.remoteCur = d.remoteVisIndex("Eight.tar.enc")
	d.press("C")
	d.tells("! in "+to+" there were 1 container(s)", "If the folder really was emptied, Enter copies everything again", "Enter · Copy everything")
	d.press("enter")
	if j := d.job().saved; !j.Anew {
		t.Errorf("job %+v", j)
	}
	d.wait()
	d.copied(to, "one:Letra O/Eight")
}

// Between two accounts of Google Drive, it can copy by itself.
func TestSecondCopyByGoogle(t *testing.T) {
	d, _ := newSecondTest(t)
	conf, err := os.OpenFile(d.settings.RcloneFlags[1], os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conf.WriteString("[three]\ntype = alias\nremote = " + t.TempDir() + "\n"); err != nil || conf.Close() != nil {
		t.Fatal(err)
	}
	const to = "three:Copy"
	d.settings.SecondCopy = "two:Copy" // in the same account
	d.openDir("one:Animes/Letra S")
	for height, want := range map[int]string{37: "two:Copy is of the same account as two:Animes, of the backup", 21: "! It is of the same account as the backup: if something happens to that, both go."} {
		w, h := d.width, d.height
		d.Update(tea.WindowSizeMsg{Width: 42, Height: height})
		roomy(d.Model, map[string]int64{d.settings.SecondCopy: 9})
		d.press("C")
		d.tells(want)
		d.press("esc")
		d.Update(tea.WindowSizeMsg{Width: w, Height: h})
	}
	d.settings.SecondCopy = to
	var ran []queue.Job
	d.runSaved = func(_ context.Context, j queue.Job, _ queue.Env, tr *transfer.Tracker) error {
		ran = append(ran, j)
		tr.SetStage(transfer.StageDone, "")
		return nil
	}
	d.openDir("one:Animes/Letra S")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	for _, c := range []struct {
		free int64
		want string
	}{{9, "✓ It fits: 25.0 KiB go and 9.0 GiB are free"}, {-1, "✗ It takes no uploads: it is over its limit (1.7 TiB in use of 15.0 GiB)"}, {0, "! Not everything fits: 25.0 KiB go and 0 B are free. What fits goes"}} {
		roomy(d.Model, map[string]int64{to: c.free})
		d.press("C")
		d.tells("To "+to, c.want)
		if offers := strings.Contains(screen(d.Model), "Enter · Copy"); offers != (c.free >= 0) {
			t.Errorf("%s: offers to copy: %v", c.want, offers)
		}
		d.press("esc")
	}
	roomy(d.Model, map[string]int64{to: 9})
	d.press("C")
	d.tells("Google can copy directly from one account to the other", "t Replace · p Through here · Esc")
	d.press("p", "t")
	d.tells("All of it passes through here, to see whether it is whole", "t Keep · p Directly · Esc")
	d.press("enter")
	d.wait()
	if len(ran) != 1 || !ran[0].Through || !ran[0].Replace || ran[0].Label != "Copy SG → three" {
		t.Errorf("ran %+v", ran)
	}
}

// Copies and checks may take days: they let other transfers go first, and go on
// after them. Two of them don't take turns.
func TestLongTransfersLetOthersGoFirst(t *testing.T) {
	d, to := newSecondTest(t)
	var ran []string
	started, others := make(chan string, 10), make(chan struct{})
	d.runSaved = func(_ context.Context, j queue.Job, env queue.Env, tr *transfer.Tracker) error {
		ran = append(ran, j.Label)
		started <- j.Label
		if j.Label == "copy" && len(ran) == 1 {
			<-others
			for end := time.Now().Add(5 * time.Second); !env.Aside(); time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					return errors.New("nobody waits")
				}
			}
			return archive.ErrAside
		}
		if wait := len(ran) == 2; env.Aside() != wait { // the download, while it checks
			t.Errorf("%s: others wait: %v", j.Label, !wait)
		}
		tr.SetStage(transfer.StageDone, "")
		return nil
	}
	seconds := d.secondsDone.Load()
	d.queueLong(queue.Job{Kind: queue.Copy, Label: "copy", RemoteDir: to}, "")
	<-started
	d.queueLong(queue.Job{Kind: queue.Check, Label: "check"}, "")
	d.enqueueSaved(queue.Job{Kind: queue.Download, Label: "download"}, "secret", "", nil)
	close(others)
	d.wait()
	if want := []string{"copy", "check", "download", "copy"}; !slices.Equal(ran, want) {
		t.Errorf("ran %q, want %q", ran, want)
	}
	for _, j := range d.jobs {
		if !j.Done || j.Running || j.err != nil || j.saved.Attempts != 0 || j.Tracker.Snapshot().Stage != transfer.StageDone {
			t.Errorf("%+v, %v", j.saved, j.err)
		}
	}
	if n := d.secondsDone.Load() - seconds; n != 3 {
		t.Errorf("the second copy changed %d times", n)
	}
	if left, err := d.queue.Jobs(); err != nil || len(left) != 0 {
		t.Errorf("kept %+v, %v", left, err)
	}
}
