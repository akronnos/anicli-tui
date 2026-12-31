package archive_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/archive/drivetest"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/transfer"
)

// secondTest is a backup with a second place, which is a folder: of this
// device, or of a remote.
type secondTest struct {
	spread
	dir string // on disk
	to  string
}

func newSecond(t *testing.T, n int, remote bool) *secondTest {
	t.Helper()
	s := &secondTest{spread: newAccounts(t, n), dir: filepath.Join(t.TempDir(), "Second")}
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	if err := os.Mkdir(s.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if s.to = s.dir; remote {
		s.to = ":local:" + s.dir
	}
	return s
}

// onBoth runs f with a disk and with a service as the second place.
func onBoth(t *testing.T, accounts int, f func(t *testing.T, s *secondTest)) {
	for name, remote := range map[string]bool{"a disk": false, "a service": true} {
		t.Run(name, func(t *testing.T) { f(t, newSecond(t, accounts, remote)) })
	}
}

func (s *secondTest) copy(change func(*archive.SecondOptions), targets ...string) (transfer.Snapshot, error) {
	s.t.Helper()
	return s.copyIn(s.t.Context(), change, targets...)
}

func (s *secondTest) copyIn(ctx context.Context, change func(*archive.SecondOptions), targets ...string) (transfer.Snapshot, error) {
	s.t.Helper()
	opts := archive.SecondOptions{
		DeleteOptions: archive.DeleteOptions{RcloneBin: s.opts.RcloneBin, RcloneFlags: s.opts.RcloneFlags}, To: s.to, Password: partsPass,
		DriveChunkSize: "8M", Tracker: transfer.NewTracker("", nil),
	}
	if change != nil {
		change(&opts)
	}
	if len(targets) == 0 {
		targets = s.remotes[:1] // all of the backup
	}
	err := archive.CopyToSecond(ctx, targets, opts)
	return opts.Tracker.Snapshot(), err
}

func (s *secondTest) mustCopy(targets ...string) transfer.Snapshot {
	s.t.Helper()
	snap, err := s.copy(nil, targets...)
	if err != nil {
		s.t.Fatal(err)
	}
	return snap
}

// notes are what is said of the second place itself: here it is no other disk.
func (s *secondTest) notes() []string {
	if s.to != s.dir {
		return nil
	}
	return []string{s.dir + " is on the same disk as the system: if it was meant to be an external disk, that isn't mounted there"}
}

func filesIn(dir string) (out []string) {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

// has checks which files are at the second place, and that they are as in the
// backup: those that are of remote i start with "i:".
func (s *secondTest) has(files ...string) {
	s.t.Helper()
	var names []string
	for _, f := range files {
		i, rel, of := strings.Cut(f, ":")
		if !of {
			names = append(names, f)
			continue
		}
		names = append(names, rel)
		from, there := s.onDisk(int(i[0]-'1'), rel), filepath.Join(s.dir, rel)
		want, err := os.ReadFile(from)
		got, err2 := os.ReadFile(there)
		if err := errors.Join(err, err2); err != nil {
			s.t.Error(err)
			continue
		}
		a, _ := os.Stat(from)
		b, _ := os.Stat(there)
		if !bytes.Equal(want, got) || a.ModTime().Unix() != b.ModTime().Unix() {
			s.t.Errorf("%s: %d bytes of %s, want %d of %s, equal: %v", rel, len(got), b.ModTime(), len(want), a.ModTime(), bytes.Equal(want, got))
		}
	}
	slices.Sort(names)
	got := filesIn(s.dir)
	slices.Sort(got)
	if !slices.Equal(got, names) {
		s.t.Errorf("the second place has %q, want %q", got, names)
	}
}

// ran makes s use an rclone that notes how it is called, after script had a
// chance to answer.
func (s *secondTest) ran(script string) func(commands ...string) []string {
	log := filepath.Join(s.t.TempDir(), "ran")
	s.opts.RcloneBin = fakeRclone(s.t, `echo "$all" >> '`+log+"'\n"+script)
	return func(commands ...string) (out []string) {
		raw, _ := os.ReadFile(log)
		_ = os.Remove(log)
		for _, c := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			if first, _, _ := strings.Cut(c, " "); slices.Contains(commands, first) {
				out = append(out, c)
			}
		}
		return out
	}
}

func (s *secondTest) trouble(err error) *archive.Trouble {
	s.t.Helper()
	var t *archive.Trouble
	if !errors.As(err, &t) {
		s.t.Fatalf("ended with %v, want trouble with some of them", err)
	}
	return t
}

func (s *secondTest) containers() []archive.RemoteEntry {
	s.t.Helper()
	all, err := archive.ListRemote(s.t.Context(), archive.ListOptions{RemoteDir: s.remotes[0], Recursive: true, Fresh: true, RcloneFlags: s.opts.RcloneFlags})
	if err != nil {
		s.t.Fatal(err)
	}
	return all
}

func dated(t *testing.T, file string, days int) {
	t.Helper()
	at := time.Now().AddDate(0, 0, -days)
	if err := os.Chtimes(file, at, at); err != nil {
		t.Fatal(err)
	}
}

const partRel, otherRel = "Letra S/Show.part2.tar.enc", "Letra T/T.tar.enc"

// The second place gets the same folders and files as the backup, from all of
// its remotes, with their dates. Only what is new goes there the next time, and
// what is gone from the backup stays.
func TestSecondCopy(t *testing.T) {
	onBoth(t, 2, func(t *testing.T, s *secondTest) {
		s.upload(map[string]string{"ep1.mkv": episode(1)}, archive.IfExistsAdd)
		s.on(1).upload(map[string]string{"ep2.mkv": "two"}, archive.IfExistsAdd)
		writeContainer(t, s.onDisk(1, otherRel), "ep1.mkv", "t")
		dated(t, s.onDisk(1, otherRel), 40)
		s.put(0, "Letra T/note.txt", "n")
		s.put(1, ".anicli/anicli-sync.tar.enc", "x")

		if p := archive.KnownSecond(s.to); p != nil {
			t.Errorf("knows of %+v before it looked", p)
		}
		snap := s.mustCopy()
		s.has("2:"+partRel, "1:"+showRel, "2:"+otherRel)
		size := s.sizeOf(0, showRel) + s.sizeOf(1, partRel) + s.sizeOf(1, otherRel)
		if snap.Stage != transfer.StageDone || snap.DoneFiles != 3 || snap.TotalFiles != 3 || snap.DoneBytes != size || snap.TotalBytes != size || !strings.HasPrefix(snap.Message, "2 container(s) copied to "+s.to+" (") || !slices.Equal(snap.Warnings, s.notes()) {
			t.Errorf("told %+v", snap)
		}
		if w := snap.Work; w.Moved.Bytes != size || w.Sent.Bytes+w.Received.Bytes+w.Checked.Bytes != 0 {
			t.Errorf("counted as %+v, not as %d bytes moved", w, size)
		}
		if got := s.restored(s.to + "/" + showRel); !sameTree(got, map[string]string{"ep1.mkv": episode(1), "ep2.mkv": "two"}) {
			t.Errorf("restored %q", names(got))
		}
		p := archive.KnownSecond(s.to + "/")
		if n, bytes := p.Files(); n != 2 || bytes != size || time.Since(p.At) > time.Minute {
			t.Errorf("knows of %d with %d bytes, of %s", n, bytes, p.At)
		}
		for _, e := range s.containers() {
			if lacks := p.Lacks(e); len(lacks) > 0 {
				t.Errorf("lacks %+v", lacks)
			}
		}
		checked := archive.CheckedFiles()
		for _, e := range s.containers() {
			if c, ok := checked(e); !ok || c.Defect != "" || time.Since(c.At) > time.Minute {
				t.Errorf("%s was looked into: %+v, %v", e.Name, c, ok)
			}
		}

		ran := s.ran("")
		if snap := s.mustCopy(); snap.Message != "2 already there" || snap.TotalBytes != 0 {
			t.Errorf("again: %+v", snap)
		}
		if c := ran("cat", "rcat", "copyto", "moveto", "deletefile", "touch"); len(c) > 0 {
			t.Errorf("did %q", c)
		}

		s.on(0).upload(map[string]string{"ep3.mkv": "three"}, archive.IfExistsAdd)
		if err := os.Remove(s.onDisk(1, otherRel)); err != nil {
			t.Fatal(err)
		}
		third := "Letra S/Show.part3.tar.enc"
		for _, e := range s.containers() {
			if lacks := p.Lacks(e); len(lacks) != 1 || lacks[0].RemotePath != s.at(0, third) {
				t.Errorf("lacks %+v", lacks)
			}
		}
		if snap := s.mustCopy(); snap.TotalFiles != 1 || snap.DoneBytes != s.sizeOf(0, third) {
			t.Errorf("the third part: %+v", snap)
		}
		s.has("2:"+partRel, "1:"+third, "1:"+showRel, otherRel)
	})
}

// A file only takes the place of others once it is whole, and if they have
// nothing that it, with the others of its container, lacks.
func TestSecondCopyReplaces(t *testing.T) {
	onBoth(t, 1, func(t *testing.T, s *secondTest) {
		s.upload(map[string]string{"cover.jpg": "cover", "S1/cover.jpg": "another", "ep1.mkv": "one", "ep2.mkv": "two"}, archive.IfExistsAdd)
		s.upload(map[string]string{"ep3.mkv": "three"}, archive.IfExistsAdd)
		s.mustCopy()
		s.has("1:"+partRel, "1:"+showRel)

		// A part is gone from the backup, and the rest is as it was.
		away := filepath.Join(t.TempDir(), "x")
		if err := os.Rename(s.onDisk(0, partRel), away); err != nil {
			t.Fatal(err)
		}
		_, err := s.copy(nil)
		if tr := s.trouble(err); len(tr.Stayed) != 1 || tr.Stayed[0] != "Show.tar.enc (only it has ep3.mkv)" || !tr.More {
			t.Errorf("trouble: %+v", tr)
		}
		s.has(partRel, "1:"+showRel)
		if err := os.Rename(away, s.onDisk(0, partRel)); err != nil {
			t.Fatal(err)
		}

		s.mustJoin(s.at(0, showRel), nil)
		ran := s.ran("")
		snap := s.mustCopy()
		s.has("1:" + showRel)
		if snap.DoneFiles != 1 || snap.Message == "" || snap.Stage != transfer.StageDone {
			t.Errorf("told %+v", snap)
		}
		if s.to != s.dir {
			var did []string
			for _, c := range ran("rcat", "moveto", "deletefile", "touch") {
				f := strings.Fields(strings.ReplaceAll(c, s.to+"/Letra S/", ""))
				did = append(did, f[0]+" "+strings.Join(slices.DeleteFunc(f[1:], func(a string) bool { return !strings.HasPrefix(a, "Show") }), " "))
			}
			if want := []string{"rcat Show.tar.enc.copiando", "deletefile Show.tar.enc", "moveto Show.tar.enc.copiando Show.tar.enc", "touch Show.tar.enc", "deletefile Show.part2.tar.enc"}; !slices.Equal(did, want) {
				t.Errorf("did %q, want %q", did, want)
			}
		}

		// Now there is less in the backup, and another version of something. Covers
		// come and go.
		writeContainer(t, s.onDisk(0, showRel), "cover.jpg", "new cover", "ep1.mkv", "one, better", "ep3.mkv", "three")
		was, _ := os.ReadFile(filepath.Join(s.dir, showRel))
		_, err = s.copy(nil)
		if tr := s.trouble(err); len(tr.Stayed) != 1 || tr.Stayed[0] != "Show.tar.enc (only it has ep2.mkv, and it has another version of ep1.mkv)" || len(tr.Failed)+len(tr.Damaged)+len(tr.NoRoom) > 0 {
			t.Errorf("trouble: %+v", tr)
		}
		if now, _ := os.ReadFile(filepath.Join(s.dir, showRel)); !bytes.Equal(was, now) {
			t.Error("it was replaced")
		}
		s.has(showRel)
		if _, err := s.copy(func(o *archive.SecondOptions) { o.Password = "" }); !strings.Contains(fmt.Sprint(err), "without the password there is no telling whether it has more") {
			t.Errorf("without the password: %v", err)
		}
		if _, err := s.copy(func(o *archive.SecondOptions) { o.Replace = true }); err != nil {
			t.Error(err)
		}
		s.has("1:" + showRel)
	})
}

// What is damaged in the backup is copied too, as it is all there is of it, but
// not over what is whole. It is said each time.
func TestSecondCopyOfWhatIsDamaged(t *testing.T) {
	onBoth(t, 1, func(t *testing.T, s *secondTest) {
		writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "one", "ep2.mkv", episode(2), "ep3.mkv", "three")
		s.mustCopy()
		s.has("1:" + showRel)
		cutShort(t, s.onDisk(0, showRel))
		dated(t, s.onDisk(0, showRel), 1)
		writeContainer(t, s.onDisk(0, otherRel), "ep1.mkv", episode(1))
		cutShort(t, s.onDisk(0, otherRel))

		for i := range 3 {
			ran := s.ran("")
			_, err := s.copy(func(o *archive.SecondOptions) { o.Replace = i == 2 }) // which is about other things
			tr := s.trouble(err)
			if want := []string{"Show.tar.enc (the backup's is damaged)"}; !slices.Equal(tr.Stayed, want) || len(tr.Failed) > 0 {
				t.Errorf("%d stayed: %q, failed: %v", i, tr.Stayed, tr.Failed)
			}
			slices.Sort(tr.Damaged)
			if want := []string{"Show.tar.enc (ep2.mkv is cut, and what came after it is missing)", "T.tar.enc (ep1.mkv is cut, and what came after it is missing)"}; !slices.Equal(tr.Damaged, want) {
				t.Errorf("%d damaged: %q", i, tr.Damaged)
			}
			if c := ran("cat", "rcat"); i > 0 && slices.ContainsFunc(c, func(c string) bool {
				return strings.HasPrefix(c, "rcat") || !strings.Contains(c, "--count") && !strings.Contains(c, "--tail") && !strings.Contains(c, "--head")
			}) {
				t.Errorf("%d: read again: %q", i, c)
			}
			s.has(showRel, "1:"+otherRel)
			if got := s.restored(s.to + "/" + showRel); len(got) != 3 {
				t.Errorf("%d: the second copy has %q", i, names(got))
			}
		}

		// Once it is whole again, it goes, if it is clear that nothing gets lost.
		writeContainer(t, s.onDisk(0, otherRel), "ep1.mkv", episode(1), "ep2.mkv", "two")
		writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "one", "ep2.mkv", episode(2), "ep3.mkv", "three", "ep4.mkv", "four")
		_, err := s.copy(nil)
		if tr := s.trouble(err); !tr.More || !slices.Equal(tr.Stayed, []string{"T.tar.enc (the one there is incomplete or has another password)"}) || len(tr.Failed)+len(tr.Damaged) > 0 {
			t.Errorf("ended with %v", err)
		}
		s.has("1:"+showRel, otherRel)
		if _, err := s.copy(func(o *archive.SecondOptions) { o.Replace = true }); err != nil {
			t.Error(err)
		}
		s.has("1:"+showRel, "1:"+otherRel)
	})
}

// One that is broken in the middle looks whole by its index. That shows on the
// way, before it takes the place of a good one. Old ones have no index.
func TestSecondCopyOfWhatIsBroken(t *testing.T) {
	for _, indexed := range []bool{true, false} {
		onBoth(t, 1, func(t *testing.T, s *secondTest) { secondCopyOfWhatIsBroken(t, s, indexed) })
	}
}

func secondCopyOfWhatIsBroken(t *testing.T, s *secondTest, indexed bool) {
	t.Helper()
	writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "one", "ep2.mkv", episode(2), "ep3.mkv", "three")
	dated(t, s.onDisk(0, showRel), 3)
	s.mustCopy()
	if indexed {
		if err := os.Remove(s.onDisk(0, showRel)); err != nil {
			t.Fatal(err)
		}
		s.upload(map[string]string{"ep1.mkv": "one", "ep2.mkv": episode(2), "ep3.mkv": "three", "ep4.mkv": "four"}, archive.IfExistsAdd)
	} else {
		writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "one", "ep2.mkv", episode(2), "ep3.mkv", "three", "ep4.mkv", "four")
	}
	breakEntry(t, s.onDisk(0, showRel), "ep3.mkv")
	for i := range 2 {
		_, err := s.copy(func(o *archive.SecondOptions) { o.Replace = i == 1 })
		tr := s.trouble(err)
		if want := []string{"Show.tar.enc (the backup's is damaged)"}; !slices.Equal(tr.Stayed, want) {
			t.Errorf("%d stayed: %q", i, tr.Stayed)
		}
		if want := []string{"Show.tar.enc (it is broken after ep2.mkv)"}; !slices.Equal(tr.Damaged, want) {
			t.Errorf("%d damaged: %q", i, tr.Damaged)
		}
		s.has(showRel)
		if got := s.restored(s.to + "/" + showRel); len(got) != 3 {
			t.Errorf("%d: the second copy has %q", i, names(got))
		}
	}

	// With nothing there it is better than nothing.
	if err := os.Remove(filepath.Join(s.dir, showRel)); err != nil {
		t.Fatal(err)
	}
	_, err := s.copy(func(o *archive.SecondOptions) { o.Anew = true })
	if tr := s.trouble(err); len(tr.Stayed) > 0 || len(tr.Damaged) != 1 {
		t.Errorf("ended with %v", err)
	}
	s.has("1:" + showRel)
}

// Another one takes the place of what a check found damaged, unless that of the
// backup turns out to be damaged too: it may be the worse one.
func TestSecondCopyDamagedOnBothSides(t *testing.T) {
	onBoth(t, 1, func(t *testing.T, s *secondTest) {
		writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "one", "ep2.mkv", episode(2), "ep3.mkv", "three")
		s.mustCopy()
		there := filepath.Join(s.dir, showRel)
		breakEntry(t, there, "ep3.mkv")
		if _, err := s.check(func(o *archive.CheckOptions) { o.Again = true }, s.to); len(s.trouble(err).Damaged) != 1 {
			t.Fatalf("the check ended with %v", err)
		}
		breakEntry(t, s.onDisk(0, showRel), "ep2.mkv")
		was, err := os.ReadFile(there)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.copy(nil)
		tr := s.trouble(err)
		if want := []string{"Show.tar.enc (the backup's is damaged)"}; !slices.Equal(tr.Stayed, want) {
			t.Errorf("stayed: %q", tr.Stayed)
		}
		if want := []string{"Show.tar.enc (it is broken after ep1.mkv)"}; !slices.Equal(tr.Damaged, want) || tr.Did != "" {
			t.Errorf("damaged: %q, did %q", tr.Damaged, tr.Did)
		}
		s.has(showRel)
		if now, err := os.ReadFile(there); err != nil || !bytes.Equal(now, was) {
			t.Errorf("the second copy is another one, %v", err)
		}
	})
}

// That a part of it is damaged in the backup keeps nobody from repairing the
// others.
func TestSecondCopyRepairsEachPart(t *testing.T) {
	onBoth(t, 1, func(t *testing.T, s *secondTest) {
		writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "one", "ep2.mkv", "two")
		s.mustCopy()
		breakEntry(t, filepath.Join(s.dir, showRel), "ep2.mkv")
		if _, err := s.check(func(o *archive.CheckOptions) { o.Again = true }, s.to); len(s.trouble(err).Damaged) != 1 {
			t.Fatalf("the check ended with %v", err)
		}
		writeContainer(t, s.onDisk(0, partRel), "ep3.mkv", "three", "ep4.mkv", "four")
		breakEntry(t, s.onDisk(0, partRel), "ep4.mkv")
		for i, did := range []string{"1 container(s) copied", "1 already there"} {
			_, err := s.copy(nil)
			tr := s.trouble(err)
			if want := []string{"Show.part2.tar.enc (it is broken after ep3.mkv)"}; !slices.Equal(tr.Damaged, want) || len(tr.Stayed) != 0 || !strings.HasPrefix(tr.Did, did) {
				t.Errorf("copy %d ended with %v", i+1, err)
			}
			s.has("1:"+showRel, "1:"+partRel)
		}
	})
}

// A damaged copy of what changed in the backup since may still have what is
// nowhere else.
func TestSecondCopyDamagedAndOlder(t *testing.T) {
	onBoth(t, 1, func(t *testing.T, s *secondTest) {
		box, there := s.onDisk(0, showRel), filepath.Join(s.dir, showRel)
		writeContainer(t, box, "ep1.mkv", episode(1), "ep2.mkv", "two", "ep3.mkv", "three")
		s.mustCopy()
		st, err := os.Stat(there)
		if err != nil {
			t.Fatal(err)
		}
		bad, _ := os.ReadFile(there)
		bad[500<<10] ^= 1
		if err := errors.Join(os.WriteFile(there, bad, 0o644), os.Chtimes(there, st.ModTime(), st.ModTime())); err != nil {
			t.Fatal(err)
		}
		if _, err := s.check(func(o *archive.CheckOptions) { o.Again = true }, s.to); len(s.trouble(err).Damaged) != 1 {
			t.Fatalf("the check ended with %v", err)
		}
		writeContainer(t, box, "ep1.mkv", episode(1))
		dated(t, box, 1)
		_, err = s.copy(nil)
		if tr := s.trouble(err); !tr.More || !slices.Equal(tr.Stayed, []string{"Show.tar.enc (only it has ep2.mkv, ep3.mkv)"}) {
			t.Errorf("ended with %v", err)
		}
		if now, err := os.ReadFile(there); err != nil || !bytes.Equal(now, bad) {
			t.Errorf("the second copy is another one, %v", err)
		}
		if snap, err := s.copy(func(o *archive.SecondOptions) { o.Replace = true }); err != nil {
			t.Errorf("told to replace it: %v, %+v", err, snap)
		}
		s.has("1:" + showRel)
	})
}

// breakEntry damages the header of a file inside of a container.
func breakEntry(t *testing.T, box, name string) {
	t.Helper()
	raw, err := os.ReadFile(box)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := crypto.NewDecryptReader(bytes.NewReader(raw), partsPass)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(dec)
	if err != nil {
		t.Fatal(err)
	}
	for at := 0; at+512 <= len(plain); at += 512 {
		if b := plain[at : at+512]; string(b[257:262]) == "ustar" && strings.HasSuffix(strings.TrimRight(string(b[:100]), "\x00"), name) {
			st, err := os.Stat(box)
			raw[crypto.HeaderSize+at+150] ^= 1 // in its checksum: elsewhere, one in 700 still adds up
			if err := errors.Join(err, os.WriteFile(box, raw, 0o644), os.Chtimes(box, st.ModTime(), st.ModTime())); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatalf("%s isn't in it", name)
}

// A copy to a disk goes on where it stopped, also days later. What was already
// there is read, and the end of it, which a power cut may have damaged, comes
// again.
func TestSecondCopyGoesOn(t *testing.T) {
	const every = 1 << 20
	archive.DisksSyncEvery(t, every)
	s := newSecond(t, 1, false)
	s.upload(map[string]string{"ep1.mkv": string(makePattern(5<<20, 1))}, archive.IfExistsAdd)
	size := s.sizeOf(0, showRel)
	part := func() string {
		for _, f := range filesIn(s.dir) {
			if strings.HasPrefix(filepath.Base(f), ".anicli-") && strings.HasSuffix(f, ".part") {
				return filepath.Join(s.dir, f)
			}
		}
		t.Fatalf("nothing is there of it: %q", filesIn(s.dir))
		return ""
	}

	looks := 0
	aside := func(o *archive.SecondOptions) { o.Aside = func() bool { looks++; return looks%3 == 0 } }
	if snap, err := s.copy(aside); !errors.Is(err, archive.ErrAside) || snap.Stage == transfer.StageError {
		t.Fatalf("let others go first: %v, %+v", err, snap)
	}
	if st, err := os.Stat(part()); err != nil || st.Size() != 3*every {
		t.Fatalf("it has %v, %v", st, err)
	}

	// The last of it isn't what was written, and some that never was.
	f, err := os.OpenFile(part(), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt(make([]byte, every+100), 2*every)
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	snap, err := s.copyIn(ctx, func(o *archive.SecondOptions) {
		o.Aside = func() bool { cancel(); return false }
	})
	if !errors.Is(err, context.Canceled) || snap.Stage != transfer.StageCancelled || snap.DoneBytes < 2*every {
		t.Fatalf("cancelled: %v, %+v", err, snap)
	}
	now, _ := os.ReadFile(part())
	want, _ := os.ReadFile(s.onDisk(0, showRel))
	if len(now) < 2*every || !bytes.Equal(now, want[:len(now)]) {
		t.Errorf("after the second try %d bytes are there, right ones: %v", len(now), bytes.Equal(now, want[:min(len(now), len(want))]))
	}

	var mu sync.Mutex
	reads := []int64{}
	archive.DisksReturn(t, func(p []byte, at int64) {
		mu.Lock()
		defer mu.Unlock()
		reads = append(reads, at)
	})
	snap = s.mustCopy()
	s.has("1:" + showRel)
	if snap.DoneBytes != size || snap.DoneFiles != 1 {
		t.Errorf("told %+v", snap)
	}
	if len(reads) == 0 || reads[0] != int64(len(now))-every-1<<20 { // what may not have reached the disk
		t.Errorf("read back from %v on, had %d", reads[:min(1, len(reads))], len(now))
	}

	// Another version of it doesn't go on with that of the first.
	if err := os.Remove(s.onDisk(0, showRel)); err != nil {
		t.Fatal(err)
	}
	s.upload(map[string]string{"ep1.mkv": string(makePattern(5<<20, 2))}, archive.IfExistsAdd)
	dated(t, s.onDisk(0, showRel), -1) // they have the same size, and may come in the same second
	looks = 0
	if _, err := s.copy(func(o *archive.SecondOptions) { aside(o); o.Replace = true }); !errors.Is(err, archive.ErrAside) {
		t.Fatal(err)
	}
	old := part()
	if err := os.Remove(s.onDisk(0, showRel)); err != nil {
		t.Fatal(err)
	}
	s.upload(map[string]string{"ep1.mkv": string(makePattern(5<<20, 3))}, archive.IfExistsAdd)
	dated(t, s.onDisk(0, showRel), -2)
	dated(t, old, 15) // it is nobody's any more
	if _, err := s.copy(func(o *archive.SecondOptions) { o.Replace = true }); err != nil {
		t.Fatal(err)
	}
	s.has("1:" + showRel)
}

// What a disk or its cable gets wrong is noticed.
func TestSecondCopyReadsItBack(t *testing.T) {
	archive.DisksSyncEvery(t, 1<<20)
	for _, wrong := range []int64{1 << 19, 9 << 19} {
		s := newSecond(t, 1, false)
		s.upload(map[string]string{"ep1.mkv": string(makePattern(5<<20, 1))}, archive.IfExistsAdd)
		archive.DisksReturn(t, func(p []byte, at int64) {
			if at <= wrong && wrong < at+int64(len(p)) {
				p[wrong-at] ^= 1
			}
		})
		_, err := s.copy(nil)
		if tr := s.trouble(err); len(tr.Failed) != 1 || !strings.Contains(err.Error(), "gave back something else than what was written") {
			t.Errorf("wrong at %d: ended with %v", wrong, err)
		}
		s.has() // nothing to go on with
	}
}

// A small file may have come before a slow disk opens it to read it back.
func TestSecondCopyToASlowDisk(t *testing.T) {
	archive.DisksOpenAfter(t, 200*time.Millisecond)
	s := newSecond(t, 1, false)
	writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "one")
	ended := make(chan error, 1)
	go func() {
		_, err := s.copy(nil)
		ended <- err
	}()
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("ended with %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("it doesn't end")
	}
	s.has("1:" + showRel)
}

func TestSecondCopyThatDoesntFit(t *testing.T) {
	onBoth(t, 1, func(t *testing.T, s *secondTest) {
		big, small := "Letra B/B.tar.enc", "Letra S/S.tar.enc"
		writeContainer(t, s.onDisk(0, big), "ep1.mkv", string(makePattern(3<<20, 1)))
		writeContainer(t, s.onDisk(0, small), "ep1.mkv", episode(1))
		if s.to == s.dir {
			smallDisk(t, s.dir, 2<<20)
		} else {
			s.opts.RcloneBin = fakeRclone(t, `[ "$1" = about ] && { echo '{"free": 2097152, "total": 2097152}'; exit; }`)
		}
		snap, err := s.copy(nil)
		tr := s.trouble(err)
		if len(tr.NoRoom) != 1 || !strings.HasPrefix(tr.NoRoom[0], "B.tar.enc (3.0 MiB") || len(tr.Failed)+len(tr.Damaged)+len(tr.Stayed) > 0 || snap.Stage != transfer.StageError {
			t.Errorf("trouble: %+v, told %+v", tr, snap)
		}
		if !strings.Contains(err.Error(), "no room for: B.tar.enc (3.0 MiB) · 1 container(s) copied to ") {
			t.Errorf("says %q", err)
		}
		s.has("1:" + small)
	})
	// Of one that began earlier, only the rest needs room. If that isn't there,
	// the start of it only takes the room of others.
	for size, want := range map[int64][]string{6 << 20: {"1:" + showRel}, 4 << 20: {"1:" + otherRel}} {
		t.Run(fmt.Sprintf("begun, with %d MiB", size>>20), func(t *testing.T) {
			archive.DisksSyncEvery(t, 1<<20)
			s := newSecond(t, 1, false)
			writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", string(makePattern(5<<20, 1)))
			looks := 0
			if _, err := s.copy(func(o *archive.SecondOptions) { o.Aside = func() bool { looks++; return looks == 3 } }); !errors.Is(err, archive.ErrAside) {
				t.Fatalf("let others go first: %v", err)
			}
			smallDisk(t, s.dir, size)
			if size < 5<<20 {
				writeContainer(t, s.onDisk(0, otherRel), "ep1.mkv", string(makePattern(5<<19, 2)))
				_, err := s.copy(nil)
				if tr := s.trouble(err); len(tr.NoRoom) != 1 || len(tr.Failed) > 0 {
					t.Errorf("ended with %v", err)
				}
			} else {
				s.mustCopy()
			}
			s.has(want...)
		})
	}
	t.Run("FAT32", func(t *testing.T) {
		s := newSecond(t, 1, false)
		archive.DisksTake(t, 1<<20)
		for _, n := range []string{"A", "B", "C", "D"} {
			writeContainer(t, s.onDisk(0, "Letra "+n+"/"+n+".tar.enc"), "ep1.mkv", string(makePattern(1<<20, 1)))
		}
		writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "one")
		_, err := s.copy(nil)
		if tr := s.trouble(err); len(tr.Large) != 4 || len(tr.Failed) != 0 || !strings.HasPrefix(err.Error(), "the disk takes no files over 4 GiB (it must be FAT32; with exFAT or NTFS it would): A.tar.enc (1.0 MiB), ") {
			t.Errorf("ended with %v", err)
		}
		s.has("1:" + showRel)
	})
}

// At the top of a disk there are folders that nobody may open, and what was
// deleted from it.
func TestSecondCopyAtTheTopOfADisk(t *testing.T) {
	s := newSecond(t, 1, false)
	writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "one")
	writeContainer(t, filepath.Join(s.dir, "$Recycle.Bin/S-1/T.tar.enc"), "ep1.mkv", "one")
	for _, name := range []string{"lost+found", "System Volume Information", "WindowsApps", ".Trash-1000", "$Recycle.Bin/S-2"} {
		dir := filepath.Join(s.dir, name)
		if err := errors.Join(os.MkdirAll(dir, 0o755), os.Chmod(dir, 0)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	}
	s.mustCopy()
	if n, _ := archive.KnownSecond(s.to).Files(); n != 1 {
		t.Errorf("it has %d containers", n)
	}
	s.has("1:"+showRel, "$Recycle.Bin/S-1/T.tar.enc")
	if snap, err := s.check(func(o *archive.CheckOptions) { o.Again = true }, s.to); err != nil || snap.Message != "1 whole file(s)" {
		t.Errorf("%v, told %+v", err, snap)
	}
	entries, err := archive.ListRemote(t.Context(), archive.ListOptions{RemoteDir: s.to})
	if err != nil || len(entries) != 1 || entries[0].Name != "Letra S" {
		t.Errorf("%v, lists %+v", err, entries)
	}
}

// A disk that isn't there must not be taken for one that lost all.
func TestSecondPlaceThatIsGone(t *testing.T) {
	s := newSecond(t, 1, false)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	s.mustCopy()
	if err := os.RemoveAll(filepath.Join(s.dir, "Letra S")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		var gone *archive.SecondGoneError
		if _, err := s.copy(nil); !errors.As(err, &gone) || gone.Containers != 1 || !strings.Contains(err.Error(), "is the disk connected?") {
			t.Errorf("an empty folder: %v", err)
		}
		for _, target := range []string{s.to, filepath.Join(s.dir, showRel)} {
			if _, err := s.check(nil, target); !errors.As(err, &gone) {
				t.Errorf("checking %s: %v", target, err)
			}
		}
		s.has()
	}
	if _, err := s.copy(func(o *archive.SecondOptions) { o.Anew = true }); err != nil {
		t.Error(err)
	}
	s.has("1:" + showRel)

	if err := os.RemoveAll(s.dir); err != nil {
		t.Fatal(err)
	}
	if _, err := s.copy(func(o *archive.SecondOptions) { o.Anew = true }); err != nil {
		t.Errorf("a new folder: %v", err)
	}
	s.has("1:" + showRel)
	s.to = filepath.Join(s.dir, "is missing", "Anime")
	if _, err := s.copy(nil); err == nil || !strings.Contains(err.Error(), "doesn't exist: connect the disk") {
		t.Errorf("no such disk: %v", err)
	}
	for to, want := range map[string]string{"": "where the second copy goes is missing", s.remotes[0] + "/Letra S": "is part of the backup itself"} {
		s.to = to
		if _, err := s.copy(nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("to %q: %v", to, err)
		}
	}
}

// What was seen of a place is known until several others were looked at.
func TestSeveralSecondPlaces(t *testing.T) {
	t.Setenv("ANICLI_DATA_DIR", filepath.Join(t.TempDir(), "new"))
	var places []string
	for i := range 7 {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.tar.enc", i)), make([]byte, i), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.LookAtSecond(t.Context(), dir+"/", false, archive.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		if places = append(places, dir); i == 4 { // the first is used again
			if _, err := archive.LookAtSecond(t.Context(), places[0], false, archive.DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i, dir := range places {
		p := archive.KnownSecond(" " + dir + "/ ")
		if known := i != 1 && i != 2; (p != nil) != known {
			t.Errorf("place %d is known: %v", i, !known)
			continue
		}
		if p != nil {
			if n, size := p.Files(); n != 1 || size != int64(i) || p.Root != dir {
				t.Errorf("place %d: %d containers of %d bytes in %s", i, n, size, p.Root)
			}
		}
	}
	if archive.KnownSecond("") != nil {
		t.Error("nowhere is known")
	}
}

// Some services keep the date at which a file came. It is known what each is a
// copy of, and otherwise found out from both ends of it.
func TestSecondCopyWithoutDates(t *testing.T) {
	s := newSecond(t, 1, true)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	s.upload(map[string]string{"ep2.mkv": "two"}, archive.IfExistsAdd)
	for _, rel := range []string{showRel, partRel} {
		dated(t, s.onDisk(0, rel), 30)
	}
	ran := s.ran(noDates)
	s.mustCopy()
	s.has(partRel, showRel)
	ran()
	if snap := s.mustCopy(); snap.Message != "1 already there" {
		t.Errorf("told %+v", snap)
	}
	if c := ran("cat", "rcat", "deletefile"); len(c) > 0 {
		t.Errorf("did %q", c)
	}
	if err := os.Remove(filepath.Join(os.Getenv("ANICLI_DATA_DIR"), "second.json")); err != nil {
		t.Fatal(err)
	}
	if snap := s.mustCopy(); snap.Message != "1 already there" || snap.DoneBytes != 0 {
		t.Errorf("on another device: %+v", snap)
	}
	if c := ran("rcat", "deletefile"); len(c) > 0 {
		t.Errorf("did %q", c)
	}

	// Another one of the same size isn't it.
	raw, _ := os.ReadFile(s.onDisk(0, showRel))
	raw[len(raw)-1] ^= 1
	if err := os.WriteFile(s.onDisk(0, showRel), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	dated(t, s.onDisk(0, showRel), 3)
	_, err := s.copy(nil)
	if tr := s.trouble(err); !slices.Equal(tr.Stayed, []string{"Show.tar.enc (the backup's is damaged)"}) || !slices.Equal(tr.Damaged, []string{"Show.tar.enc (it is cut after ep1.mkv)"}) {
		t.Errorf("trouble: %+v", tr)
	}
}

const noDates = `[ "$1" = touch ] && { echo "can't" >&2; exit 1; }`

// A damaged copy isn't taken for a whole one because it begins and ends like
// the original, once nothing else tells what it is a copy of.
func TestSecondCopyDamagedWithoutDates(t *testing.T) {
	s := newSecond(t, 1, true)
	writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", episode(1), "ep2.mkv", episode(2), "ep3.mkv", episode(3))
	dated(t, s.onDisk(0, showRel), 30)
	s.ran(noDates)
	s.mustCopy()
	there := filepath.Join(s.dir, showRel)
	breakEntry(t, there, "ep2.mkv")
	if _, err := s.check(func(o *archive.CheckOptions) { o.Again = true }, s.to); len(s.trouble(err).Damaged) != 1 {
		t.Fatalf("the check ended with %v", err)
	}
	if err := os.Remove(filepath.Join(os.Getenv("ANICLI_DATA_DIR"), "second.json")); err != nil {
		t.Fatal(err)
	}
	if snap := s.mustCopy(); !strings.HasPrefix(snap.Message, "1 container(s) copied") {
		t.Errorf("told %q", snap.Message)
	}
	want, err := os.ReadFile(s.onDisk(0, showRel))
	if got, err2 := os.ReadFile(there); err != nil || err2 != nil || !bytes.Equal(got, want) {
		t.Errorf("not repaired: %v, %v", err, err2)
	}
}

// Killed at any moment, the next one goes on. What came in part doesn't count
// as something that only the second place has.
func TestSecondCopyThatWasKilled(t *testing.T) {
	s := newSecond(t, 1, true)
	s.upload(map[string]string{"ep1.mkv": episode(1)}, archive.IfExistsAdd)
	whole, _ := os.ReadFile(s.onDisk(0, showRel))
	there := filepath.Join(s.dir, showRel)
	if err := os.MkdirAll(filepath.Dir(there), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{0, 5, len(whole) / 2} { // of the first copy
		if err := os.WriteFile(there, whole[:n], 0o644); err != nil {
			t.Fatal(err)
		}
		s.mustCopy()
		s.has("1:" + showRel)
	}

	// Between the old one and the new one.
	if err := os.Rename(there, there+".copiando"); err != nil {
		t.Fatal(err)
	}
	ran := s.ran("")
	s.mustCopy()
	s.has("1:" + showRel)
	if c := ran("rcat"); len(c) > 0 {
		t.Errorf("sent again: %q", c)
	}

	// Before that, the new one may have come in part.
	for _, days := range []int{0, 15} {
		if err := os.WriteFile(there+".copiando", whole[:100], 0o644); err != nil {
			t.Fatal(err)
		}
		dated(t, there+".copiando", days)
		s.mustCopy()
		if days == 0 {
			s.has("1:"+showRel, showRel+".copiando")
		} else {
			s.has("1:" + showRel)
		}
	}
	if err := os.WriteFile(there+".copiando", whole[:100], 0o644); err != nil {
		t.Fatal(err)
	}
	s.upload(map[string]string{"ep2.mkv": "two"}, archive.IfExistsAdd)
	s.mustJoin(s.at(0, showRel), nil)
	s.mustCopy()
	s.has("1:" + showRel)
}

// Between two containers it lets others go first, and goes on from there later.
func TestSecondCopyInBetween(t *testing.T) {
	onBoth(t, 1, func(t *testing.T, s *secondTest) {
		for _, n := range []string{"A", "B", "C"} {
			writeContainer(t, s.onDisk(0, "Letra "+n+"/"+n+".tar.enc"), "ep1.mkv", n)
		}
		for i, last := range []bool{false, false, true} {
			snap, err := s.copy(func(o *archive.SecondOptions) { o.Aside = func() bool { return true } })
			if errors.Is(err, archive.ErrAside) == last || last && (err != nil || snap.Stage != transfer.StageDone) || snap.Stage == transfer.StageError || len(filesIn(s.dir)) != i+1 {
				t.Errorf("%d: %v, told %+v, has %q", i, err, snap, filesIn(s.dir))
			}
		}
	})

	// What somebody else put on the disk meanwhile isn't overwritten.
	s := newSecond(t, 1, false)
	for _, n := range []string{"A", "B"} {
		writeContainer(t, s.onDisk(0, "Letra "+n+"/"+n+".tar.enc"), "ep1.mkv", n)
	}
	theirs := filepath.Join(s.dir, "Letra B/B.tar.enc")
	_, err := s.copy(func(o *archive.SecondOptions) {
		o.Aside = func() bool {
			if err := errors.Join(os.MkdirAll(filepath.Dir(theirs), 0o755), os.WriteFile(theirs, []byte("x"), 0o644)); err != nil {
				t.Error(err)
			}
			return false
		}
	})
	if tr := s.trouble(err); len(tr.Failed) != 1 || !strings.Contains(err.Error(), "B.tar.enc: there already is another file in ") {
		t.Errorf("ended with %v", err)
	}
	if raw, _ := os.ReadFile(theirs); string(raw) != "x" {
		t.Error("it was overwritten")
	}
}

// While others send to a container, it waits.
func TestSecondCopyWaits(t *testing.T) { // and then copies what is there by then
	s := newSecond(t, 1, false)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	for _, busy := range []string{s.at(0, showRel), s.to} {
		unlock, _ := archive.TryLockContainer(busy)
		tr, done := transfer.NewTracker("", nil), make(chan error, 1)
		go func() {
			_, err := s.copy(func(o *archive.SecondOptions) { o.Tracker = tr })
			done <- err
		}()
		waitFor(t, func() bool {
			snap := tr.Snapshot()
			return strings.Contains(snap.Activity+snap.Message, "Waiting for another")
		})
		s.has()
		writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "one", "ep2.mkv", "de "+busy)
		writeContainer(t, s.onDisk(0, partRel), "ep3.mkv", "three")
		unlock()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		s.has("1:"+partRel, "1:"+showRel)
		if err := os.RemoveAll(filepath.Join(s.dir, "Letra S")); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(filepath.Join(os.Getenv("ANICLI_DATA_DIR"), "second.json"))
	}
}

// One that fails doesn't hold up the others, but three in a row do: the next
// ones would fail too.
func TestSecondCopyThatFails(t *testing.T) {
	fails := func(which string) string { // "not found" is what is given up on soonest
		return fakeRclone(t, `case "$all" in serve*|rcd*) exit 1;; `+which+`) echo "object not found" >&2; exit 4;; esac`)
	}
	s := newSecond(t, 1, false)
	for _, n := range []string{"A", "B", "C", "D", "E", "F", "G"} {
		writeContainer(t, s.onDisk(0, "Letra "+n+"/"+n+".tar.enc"), "ep1.mkv", n)
	}
	s.opts.RcloneBin = fails(`cat*[BDF].tar.enc*`)
	_, err := s.copy(nil)
	if tr := s.trouble(err); len(tr.Failed) != 3 || !strings.Contains(tr.Failed[0].Error(), "B.tar.enc: ") || !strings.HasPrefix(tr.Did, "4 container(s) copied") || strings.Contains(tr.Did, "it stopped") {
		t.Errorf("trouble: %+v", tr)
	}
	s.has("1:Letra A/A.tar.enc", "1:Letra C/C.tar.enc", "1:Letra E/E.tar.enc", "1:Letra G/G.tar.enc")

	s = newSecond(t, 1, false)
	for _, n := range []string{"A", "B", "C", "D", "E"} {
		writeContainer(t, s.onDisk(0, "Letra "+n+"/"+n+".tar.enc"), "ep1.mkv", n)
	}
	s.opts.RcloneBin = fails(`cat*A.tar.enc*) ;; cat*`)
	_, err = s.copy(nil)
	if tr := s.trouble(err); len(tr.Failed) != 3 || !strings.HasSuffix(tr.Did, "it stopped there, with 1 left to copy") {
		t.Errorf("trouble: %+v", tr)
	}
	if _, err := s.copy(nil, s.at(0, "Letra X/X.tar.enc")); err == nil || !strings.Contains(err.Error(), "X.tar.enc isn't there any more") {
		t.Errorf("one that isn't there: %v", err)
	}
}

// Without the right password, it is copied as it is.
func TestSecondCopyUnseen(t *testing.T) {
	onBoth(t, 1, func(t *testing.T, s *secondTest) {
		for i, pass := range []string{"", "another"} {
			rel := fmt.Sprintf("Letra S/S%d.tar.enc", i)
			writeContainer(t, s.onDisk(0, rel), "ep1.mkv", episode(1))
			snap, err := s.copy(func(o *archive.SecondOptions) { o.Password = pass }, s.at(0, rel))
			if err != nil || !strings.Contains(snap.Message, "1 file(s) not looked into") {
				t.Errorf("%v, told %q", err, snap.Message)
			}
		}
		s.has("1:Letra S/S0.tar.enc", "1:Letra S/S1.tar.enc")

		// Whether another version of it has all that this one has, nobody can tell,
		// and all of it isn't read to find that out.
		writeContainer(t, s.onDisk(0, "Letra S/S1.tar.enc"), "ep1.mkv", episode(1), "ep2.mkv", "two")
		snap, err := s.copy(func(o *archive.SecondOptions) { o.Password = "another" }, s.at(0, "Letra S/S1.tar.enc"))
		if tr := s.trouble(err); !slices.Equal(tr.Stayed, []string{"S1.tar.enc (the backup's can't be opened with this password)"}) || snap.DoneBytes != 0 {
			t.Errorf("ended with %v, after %d bytes", err, snap.DoneBytes)
		}
	})
}

// Two files with one name, which two remotes can have, have no place there.
func TestSecondCopyOfTwoWithOneName(t *testing.T) {
	s := newSecond(t, 2, false)
	writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "one")
	writeContainer(t, s.onDisk(1, showRel), "ep2.mkv", "two")
	_, err := s.copy(nil)
	if tr := s.trouble(err); len(tr.Failed) != 1 || !strings.Contains(err.Error(), "join them first") {
		t.Errorf("ended with %v", err)
	}
	s.has()
}

// From one Google Drive to another, Google may copy it by itself. If it can't,
// or it is to be looked into, it passes by here.
func TestSecondCopyByGoogle(t *testing.T) {
	const google = `[ "$1" = config ] && { echo 'type = drive'; exit; }`
	for name, c := range map[string]struct {
		script  string
		through bool
		want    []string
	}{
		"by itself":      {"", false, []string{"copyto"}},
		"it can't":       {"\n" + `[ "$1" = copyto ] && { echo '{"level":"notice","msg":"Failed to copyto: googleapi: Error 404: File not found: abc., notFound"}' >&2; exit 1; }`, false, []string{"copyto", "rcat", "rcat"}},
		"looked into":    {"", true, []string{"rcat", "rcat"}},
		"copied in part": {"\n" + `case "$all" in copyto*Show*) echo x > "$SECOND/Letra S/Show.tar.enc"; exit;; esac`, false, []string{"copyto", "rcat", "rcat"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSecond(t, 1, true)
			t.Setenv("SECOND", s.dir)
			if err := os.Mkdir(filepath.Join(s.dir, "Letra S"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "one")
			writeContainer(t, s.onDisk(0, otherRel), "ep1.mkv", "one")
			s.rename("[other]\ntype = alias\nremote = "+s.dir+"\n", "gd8")
			s.to = "other:"
			ran := s.ran(google + c.script)
			snap, err := s.copy(func(o *archive.SecondOptions) { o.Through = c.through }, s.at(0, showRel), s.at(0, otherRel))
			if err != nil {
				t.Fatal(err)
			}
			s.has("1:"+showRel, "1:"+otherRel)
			var did []string
			for _, r := range ran("rcat", "copyto") {
				did = append(did, strings.Fields(r)[0])
				if strings.HasPrefix(r, "copyto") && !strings.HasSuffix(r, "--server-side-across-configs") {
					t.Errorf("did %q", r)
				}
			}
			if name == "by itself" {
				c.want = []string{"copyto", "copyto"}
			}
			if !slices.Equal(did, c.want) {
				t.Errorf("did %q, want %q", did, c.want)
			}
			if unseen := strings.Contains(snap.Message, "2 file(s) not looked into"); unseen != (name == "by itself") {
				t.Errorf("told %q", snap.Message)
			}
		})
	}
}

// Nobody looks into what Google copies by itself. Once a check says that such a
// copy is damaged, its original has to be read: that is what is, most likely.
func TestSecondCopyByGoogleOfWhatIsBroken(t *testing.T) {
	s := newSecond(t, 1, true)
	if err := os.Mkdir(filepath.Join(s.dir, "Letra S"), 0o755); err != nil {
		t.Fatal(err)
	}
	box, there := s.onDisk(0, showRel), filepath.Join(s.dir, showRel)
	writeContainer(t, box, "ep1.mkv", episode(1), "ep2.mkv", "two")
	breakEntry(t, box, "ep2.mkv")
	s.rename("[other]\ntype = alias\nremote = "+s.dir+"\n", "gd9")
	s.to = "other:"
	ran := s.ran(`[ "$1" = config ] && { echo 'type = drive'; exit; }`)
	did := func(want ...string) {
		t.Helper()
		var got []string
		for _, r := range ran("rcat", "copyto", "deletefile", "moveto") {
			got = append(got, strings.Fields(r)[0])
		}
		if !slices.Equal(got, want) {
			t.Errorf("did %q, want %q", got, want)
		}
	}
	damaged := func(err error, stayed ...string) {
		t.Helper()
		if tr := s.trouble(err); !slices.Equal(tr.Damaged, []string{"Show.tar.enc (it is broken after ep1.mkv)"}) || !slices.Equal(tr.Stayed, stayed) {
			t.Errorf("ended with %v", err)
		}
	}
	s.mustCopy()
	did("copyto")
	_, err := s.check(nil, s.to)
	damaged(err)
	_, err = s.copy(nil)
	damaged(err, "Show.tar.enc (the backup's is damaged)")
	did("rcat", "deletefile")
	_, err = s.copy(nil) // which is known by now
	damaged(err)
	did()

	// Another one is no reason to read it here, and later only the copy is
	// damaged.
	writeContainer(t, box, "ep1.mkv", episode(1), "ep2.mkv", "two")
	dated(t, box, 1)
	if _, err := s.copy(func(o *archive.SecondOptions) { o.Replace = true }); err != nil {
		t.Error(err)
	}
	did("copyto", "deletefile", "moveto")
	for i, password := range []string{partsPass, ""} { // without it, nobody can look into it
		breakEntry(t, there, "ep2.mkv")
		_, err = s.check(func(o *archive.CheckOptions) { o.Again = true }, s.to)
		damaged(err)
		if snap, err := s.copy(func(o *archive.SecondOptions) { o.Password = password }); err != nil {
			t.Errorf("%v, %+v", err, snap)
		}
		did([]string{"rcat", "copyto"}[i], "deletefile", "moveto")
		s.has("1:" + showRel)
		if snap := s.mustCopy(); snap.Message != "1 already there" { // what was said was about the other one
			t.Errorf("told %q", snap.Message)
		}
		did()
	}
}

// Google Drive tells the MD5 of what it has: what comes otherwise comes again,
// also what was on the disk from an earlier try.
func TestSecondCopyFromGoogle(t *testing.T) {
	const every = 1 << 20
	archive.DisksSyncEvery(t, every)
	d, flags := drivetest.Serve(t)
	s := newSecond(t, 1, false)
	s.remotes[0], s.opts.RcloneFlags = drivetest.Remote+"Anime", flags
	archive.SetBackupRemotes(s.remotes)
	made := filepath.Join(t.TempDir(), "x.tar.enc")
	writeContainer(t, made, "ep1.mkv", string(makePattern(4<<20, 1)))
	raw, _ := os.ReadFile(made)
	d.Put("Anime/"+showRel, raw, time.Now().AddDate(0, 0, -3))

	looks := 0
	if _, err := s.copy(func(o *archive.SecondOptions) { o.Aside = func() bool { looks++; return looks == 3 } }); !errors.Is(err, archive.ErrAside) {
		t.Fatal(err)
	}
	part := filepath.Join(s.dir, filesIn(s.dir)[0])
	f, err := os.OpenFile(part, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt([]byte{raw[700<<10] ^ 1}, 700<<10) // in the middle of the episode, which only the MD5 tells
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	snap := s.mustCopy()
	if want := append(s.notes(), "Show.tar.enc came damaged, so it had to come again"); !slices.Equal(snap.Warnings, want) {
		t.Errorf("told %q", snap.Warnings)
	}
	if got, _ := os.ReadFile(filepath.Join(s.dir, showRel)); !bytes.Equal(got, raw) {
		t.Error("the copy is another file")
	}
	s.has(showRel)
}

// tellsOtherSums is an rclone for which the files of remotes called "sums" have
// other MD5s than what comes.
func tellsOtherSums(t *testing.T) string {
	return fakeRclone(t, `case "$all" in
"backend features"*sums*) echo '{"Hashes": ["md5"], "Features": {"SlowHash": false}}'; exit;;
lsjson*md5*sums*|lsjson*sums*md5*) rclone "$@" | sed 's/"md5": "[0-9a-f]*/"md5": "0123/'; exit;;
esac`)
}

// It isn't tried for ever.
func TestSecondCopyThatAlwaysComesDamaged(t *testing.T) {
	onBoth(t, 1, func(t *testing.T, s *secondTest) {
		writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "one")
		s.rename("", map[bool]string{true: "sums1", false: "sums2"}[s.to == s.dir])
		s.opts.RcloneBin = tellsOtherSums(t)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		_, err := s.copyIn(ctx, nil)
		if tr := s.trouble(err); len(tr.Failed) != 1 || !strings.Contains(err.Error(), "isn't what the service says it has (MD5), twice in a row") {
			t.Errorf("ended with %v", err)
		}
		s.has()
	})
}

// On Google Drive, what is replaced goes to the trash.
func TestSecondCopyToGoogle(t *testing.T) {
	d, flags := drivetest.Serve(t)
	s := newSecond(t, 1, true)
	conf, _ := os.ReadFile(os.Getenv("RCLONE_CONFIG"))
	g, _ := os.ReadFile(flags[1])
	useConfig(t, string(conf)+string(g))
	flags = flags[2:]
	s.to, s.opts.RcloneFlags = drivetest.Remote+"Second", flags
	writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "one")
	s.mustCopy()
	writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "one", "ep2.mkv", "two")
	d.Damage(1) // sent once more
	snap, err := s.copy(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Warnings) == 0 {
		t.Error("said nothing of what arrived damaged")
	}
	if got := d.Paths(false); !slices.Equal(got, []string{"Second/" + showRel}) {
		t.Errorf("has %q", got)
	}
	if got := d.Paths(true); !slices.Contains(got, "Second/"+showRel) {
		t.Errorf("in the trash: %q", got)
	}
	if snap := s.mustCopy(); snap.Message != "1 already there" {
		t.Errorf("again: %+v", snap)
	}
}
