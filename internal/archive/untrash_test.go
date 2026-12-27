package archive_test

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/archive/drivetest"
)

// driveTest is a trash of a Google Drive that the real rclone works on.
type driveTest struct {
	*drivetest.Drive
	t    *testing.T
	opts archive.DeleteOptions
}

func newDriveTest(t *testing.T) *driveTest {
	t.Helper()
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone not installed")
	}
	d, flags := drivetest.Serve(t)
	return &driveTest{d, t, archive.DeleteOptions{RcloneFlags: flags}}
}

func dayOf(day int) time.Time { return time.Date(2026, 12, day, 10, 0, 0, 0, time.UTC) }

// list has the trash, and choose picks files of it by "path data".
func (d *driveTest) list() (t archive.Trash, choose func(which ...string) []archive.RemoteEntry) {
	d.t.Helper()
	t, err := archive.ListTrash(d.t.Context(), drivetest.Remote+"Animes", "", d.opts.RcloneFlags)
	if err != nil {
		d.t.Fatal(err)
	}
	return t, func(ids ...string) (out []archive.RemoteEntry) {
		d.t.Helper()
		for _, id := range ids {
			at := slices.IndexFunc(t.Files, func(f archive.RemoteEntry) bool { return f.ID == id })
			if at < 0 {
				d.t.Fatalf("%s isn't in the trash: %+v", id, t.Files)
			}
			out = append(out, t.Files[at])
		}
		return out
	}
}

func (d *driveTest) want(trash bool, files ...string) {
	d.t.Helper()
	if got := d.Files(trash); !slices.Equal(got, files) {
		d.t.Errorf("in the trash %v: %q\nwant %q", trash, got, files)
	}
}

func relPaths(es []archive.RemoteEntry) (out []string) {
	for _, e := range es {
		out = append(out, e.RelPath)
	}
	return out
}

func wantErrs(t *testing.T, got []error, want ...string) {
	t.Helper()
	for i, err := range got {
		if say := ""; i >= len(want) || (err == nil) != (want[i] == "") || err != nil && !strings.Contains(err.Error(), want[i]) {
			if i < len(want) {
				say = want[i]
			}
			t.Errorf("%d: %v, want %q", i, err, say)
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d errors, want %d", len(got), len(want))
	}
}

func (d *driveTest) untrash(t archive.Trash, files []archive.RemoteEntry) *archive.Untrash {
	d.t.Helper()
	u, err := t.FindUntrash(d.t.Context(), files, d.opts)
	if err != nil {
		d.t.Fatal(err)
	}
	return u
}

// What is chosen comes back, and nothing else that is with it in the trash.
func TestUntrash(t *testing.T) {
	d := newDriveTest(t)
	a := d.Put("Animes/Letra F/A.tar.enc", []byte("one"), dayOf(1))
	d.Trash("Animes/Letra F/A.tar.enc")
	older := d.Put("Animes/Letra F/A.tar.enc", []byte("two"), dayOf(2)) // at the same place
	d.Trash("Animes/Letra F/A.tar.enc")
	part := d.Put("Animes/Letra F/A.part2.tar.enc", []byte("three"), dayOf(3))
	d.Trash("Animes/Letra F/A.part2.tar.enc")
	d.Put("Animes/Letra F/inside/B.tar.enc", []byte("four"), dayOf(3))
	d.Trash("Animes/Letra F/inside/B.tar.enc")
	d.Put("Animes/Letra F/C.tar.enc", []byte("five"), dayOf(3))
	loose := d.Put("loose.txt", []byte("six"), dayOf(3))
	d.Trash("loose.txt")

	tr, choose := d.list()
	both := d.untrash(tr, choose(a, older))
	wantErrs(t, both.Errs, "", "there is more than one A.tar.enc in the trash, and only one can come back")
	u := d.untrash(tr, choose(older, part, loose))
	if u.Can() != 3 || len(u.Dirs) > 0 || len(u.Along) > 0 {
		t.Errorf("found %+v", u)
	}
	wantErrs(t, u.Run(t.Context(), d.opts), "", "", "")
	d.want(false, "Animes/Letra F/A.part2.tar.enc three", "Animes/Letra F/A.tar.enc two", "Animes/Letra F/C.tar.enc five", "loose.txt six")
	d.want(true, "Animes/Letra F/A.tar.enc one", "Animes/Letra F/inside/B.tar.enc four")
	did := d.Did()
	if slices.Sort(did); !slices.Equal(did, []string{"untrash Animes/Letra F/A.part2.tar.enc", "untrash Animes/Letra F/A.tar.enc", "untrash loose.txt"}) {
		t.Errorf("Google was told %q", did)
	}

	// Its place is taken now. And what came back isn't there any more.
	u = d.untrash(tr, choose(a, older))
	wantErrs(t, u.Errs, "there already is another A.tar.enc in its place", "it isn't in the trash any more")
	wantErrs(t, u.Run(t.Context(), d.opts), "there already is another A.tar.enc in its place", "it isn't in the trash any more")
	if did := d.Did(); len(did) > 0 {
		t.Errorf("Google was told %q", did)
	}
}

// A folder that was deleted with what is in it has to come back, and brings
// that along. What had been deleted by itself stays.
func TestUntrashWithItsFolder(t *testing.T) {
	d := newDriveTest(t)
	before := d.Put("Animes/Letra F/Before.tar.enc", []byte("one"), dayOf(1))
	d.Trash("Animes/Letra F/Before.tar.enc")
	a := d.Put("Animes/Letra F/A.tar.enc", []byte("two"), dayOf(2))
	d.Put("Animes/Letra F/inside/B.tar.enc", []byte("three"), dayOf(2))
	d.Put("Animes/Letra F/inside/loose.txt", []byte("four"), dayOf(2))
	d.Trash("Animes/Letra F/inside")
	c := d.Put("Animes/Letra F/extras/C.tar.enc", []byte("five"), dayOf(2))
	d.Trash("Animes/Letra F")
	d.Put("Animes/Letra G/D.tar.enc", []byte("six"), dayOf(2))
	d.Trash("Animes/Letra G/D.tar.enc")

	tr, choose := d.list()
	u := d.untrash(tr, choose(a))
	if !slices.Equal(u.Dirs, []string{"Animes/Letra F"}) || !slices.Equal(relPaths(u.Along), []string{"Animes/Letra F/extras/C.tar.enc"}) {
		t.Errorf("comes back with it: %q and %q", u.Dirs, relPaths(u.Along))
	}
	if both := d.untrash(tr, choose(a, c)); both.Can() != 2 || len(both.Along) > 0 || !slices.Equal(both.Dirs, u.Dirs) {
		t.Errorf("two of one folder: %v, %q and %q", both.Errs, both.Dirs, relPaths(both.Along))
	}
	wantErrs(t, u.Run(t.Context(), d.opts), "")
	d.want(false, "Animes/Letra F/A.tar.enc two", "Animes/Letra F/extras/C.tar.enc five")
	d.want(true, "Animes/Letra F/Before.tar.enc one", "Animes/Letra F/inside/B.tar.enc three", "Animes/Letra F/inside/loose.txt four", "Animes/Letra G/D.tar.enc six")
	if did := d.Did(); !slices.Equal(did, []string{"untrash Animes/Letra F"}) {
		t.Errorf("Google was told %q", did)
	}

	// Both it and its folder, which was left empty, were deleted by themselves.
	d.Trash("Animes/Letra F")
	tr, choose = d.list()
	u = d.untrash(tr, choose(before))
	if !slices.Equal(relPaths(u.Along), []string{"Animes/Letra F/A.tar.enc", "Animes/Letra F/extras/C.tar.enc"}) {
		t.Errorf("comes back with it: %q", relPaths(u.Along))
	}
	wantErrs(t, u.Run(t.Context(), d.opts), "")
	if did := d.Did(); !slices.Equal(did, []string{"untrash Animes/Letra F", "untrash Animes/Letra F/Before.tar.enc"}) {
		t.Errorf("Google was told %q", did)
	}

	// With another folder in its place there would be two.
	d.Trash("Animes/Letra F")
	d.Put("Animes/Letra F/New.tar.enc", []byte("seven"), dayOf(3))
	tr, choose = d.list()
	u = d.untrash(tr, choose(a))
	wantErrs(t, u.Errs, "the folder it was in, Animes/Letra F, is in the trash too, and there already is another in its place")
	if u.Can() != 0 || len(u.Dirs) > 0 || len(u.Along) > 0 {
		t.Errorf("found %+v", u)
	}
}

// However the user has rclone log.
func TestUntrashWithLogFlags(t *testing.T) {
	d := newDriveTest(t)
	log := filepath.Join(t.TempDir(), "log")
	for i, c := range []struct{ env, flags []string }{
		{flags: []string{"-v"}},
		{flags: []string{"-vv", "--log-file=" + log}},
		{flags: []string{"--quiet", "--log-format", "UTC,shortfile"}},
		{flags: []string{"--log-level", "ERROR", "--log-file", log, "--use-json-log"}},
		{env: []string{"RCLONE_VERBOSE=2", "RCLONE_USE_JSON_LOG=true", "RCLONE_LOG_FILE=" + log}},
	} {
		for _, e := range c.env {
			k, v, _ := strings.Cut(e, "=")
			t.Setenv(k, v)
		}
		name := fmt.Sprintf("Animes/%d.tar.enc", i)
		id := d.Put(name, []byte("one"), dayOf(1))
		d.Trash(name)
		opts := d.opts
		opts.RcloneFlags = slices.Concat(c.flags, d.opts.RcloneFlags)
		tr, choose := d.list()
		u, err := tr.FindUntrash(t.Context(), choose(id), opts)
		if err != nil {
			t.Fatalf("%q %q: %v", c.env, c.flags, err)
		}
		if err := u.Run(t.Context(), opts)[0]; err != nil {
			t.Errorf("%q %q: %v", c.env, c.flags, err)
		}
		d.want(true)
	}
}

func TestUntrashThatFails(t *testing.T) {
	d := newDriveTest(t)
	a := d.Put("Animes/A.tar.enc", []byte("one"), dayOf(1))
	d.Trash("Animes/A.tar.enc")
	b := d.Put("Animes/B.tar.enc", []byte("two"), dayOf(1))
	d.Trash("Animes/B.tar.enc")
	tr, choose := d.list()
	d.Deny(a)
	wantErrs(t, d.untrash(tr, choose(a, b)).Run(t.Context(), d.opts), "Google answered: The user does not have sufficient permissions", "")
	d.want(false, "Animes/B.tar.enc two")
	wantErrs(t, tr.Delete(t.Context(), choose(a), d.opts), "Google answered: The user does not have sufficient permissions")
	d.want(true, "Animes/A.tar.enc one")

	// rclone may say that all went well when it didn't.
	dry := d.opts
	dry.RcloneFlags = append(slices.Clone(dry.RcloneFlags), "--dry-run")
	wantErrs(t, tr.Delete(t.Context(), choose(a), dry), "Google didn't allow the deletion")
	u, err := tr.FindUntrash(t.Context(), choose(a), dry)
	if err != nil {
		t.Fatal(err)
	}
	wantErrs(t, u.Run(t.Context(), dry), "rclone didn't find in the trash all that had to come back")

	// Without an answer nothing is known, so nothing is done.
	d.Did()
	off := d.opts
	off.RcloneFlags = append(slices.Clone(off.RcloneFlags), "--config=/dev/null") // which has no such remote
	if _, err := tr.FindUntrash(t.Context(), choose(a), off); err == nil || !strings.HasPrefix(err.Error(), "rclone: ") {
		t.Errorf("without looking: %v", err)
	}
	wantErrs(t, tr.Delete(t.Context(), choose(a), off), "didn't find section in config file")

	// Nor by a rclone from before there was a way to ask.
	old := archive.DeleteOptions{RcloneBin: fakeRclone(t, `echo '2026/12/23 10:00:00 NOTICE: Failed to backend: command "query" failed: command not found' >&2; exit 1`)}
	if _, err := tr.FindUntrash(t.Context(), choose(a), old); err == nil || !strings.Contains(err.Error(), "too old") {
		t.Errorf("an old rclone: %v", err)
	}
	if did := d.Did(); len(did) > 0 {
		t.Errorf("Google was told %q", did)
	}
}

// Of the trash, only what is chosen goes for good, whatever is like it there
// or out of it.
func TestDeleteOfTheTrash(t *testing.T) {
	d := newDriveTest(t)
	const odd = `Animes/[x] {y} *z? \.tar.enc`
	at := func(p, data string, day int) string {
		id := d.Put(p, []byte(data), dayOf(day))
		d.Trash(p)
		return id
	}
	a := at("Animes/A.tar.enc", "one", 1)
	at("Animes/A.tar.enc", "seven", 1)                 // of another size
	at("Animes/A.tar.enc", "own", 2)                   // of another date
	at("Animes/inside/A.tar.enc", "one", 1)            // of another folder
	d.Put("Animes/A.tar.enc", []byte("one"), dayOf(1)) // out of the trash
	o := at(odd, "three", 1)
	at("Animes/xx y zz .tar.enc", "three", 1)
	in := d.Put("Animes/Letra F/B.tar.enc", []byte("four"), dayOf(1))
	d.Put("Animes/Letra F/C.tar.enc", []byte("five"), dayOf(1))
	d.Trash("Animes/Letra F")
	d.Did()

	tr, choose := d.list()
	wantErrs(t, tr.Delete(t.Context(), choose(a, o, in), d.opts), "", "", "")
	d.want(false, "Animes/A.tar.enc one")
	d.want(true, "Animes/A.tar.enc own", "Animes/A.tar.enc seven", "Animes/Letra F/C.tar.enc five", "Animes/inside/A.tar.enc one", "Animes/xx y zz .tar.enc three")
	did := d.Did()
	if slices.Sort(did); !slices.Equal(did, []string{"delete Animes/A.tar.enc", "delete Animes/Letra F/B.tar.enc", "delete " + odd}) {
		t.Errorf("Google was told %q", did)
	}
	wantErrs(t, tr.Delete(t.Context(), choose(a), d.opts), "it isn't in the trash any more")

	// rclone couldn't tell these from each other.
	same := at("Animes/S.tar.enc", "six", 3)
	twin := at("Animes/S.tar.enc", "ten", 3)
	tr, choose = d.list()
	wantErrs(t, tr.Delete(t.Context(), choose(same), d.opts), "there is another S.tar.enc just like it in the trash")
	if did := d.Did(); len(did) > 0 {
		t.Errorf("Google was told %q", did)
	}
	wantErrs(t, tr.Delete(t.Context(), choose(same, twin), d.opts), "", "")
}

// One that was brought back meanwhile, from another device, isn't deleted.
func TestDeleteOfWhatLeftTheTrash(t *testing.T) {
	d := newDriveTest(t)
	a := d.Put("Animes/A.tar.enc", []byte("one"), dayOf(1))
	d.Trash("Animes/A.tar.enc")
	tr, choose := d.list()
	files := choose(a)
	wantErrs(t, d.untrash(tr, files).Run(t.Context(), d.opts), "")
	wantErrs(t, tr.Delete(t.Context(), files, d.opts), "it isn't in the trash any more")
	d.want(false, "Animes/A.tar.enc one")

	// Something else is being done to it.
	d.Trash("Animes/A.tar.enc")
	unlock, _ := archive.TryLockContainer(drivetest.Remote + "Animes/A.tar.enc")
	defer unlock()
	wantErrs(t, d.untrash(tr, files).Run(t.Context(), d.opts), "A.tar.enc is being sent or moved now")
	d.want(true, "Animes/A.tar.enc one")
}
