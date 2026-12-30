package archive_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/archive/drivetest"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

const partsPass = "parts"

// partsRemote is a remote folder backed by a local one.
type partsRemote struct {
	dir  string // on disk
	opts transfer.StreamOptions
}

func newPartsRemote(t *testing.T, prefix string) partsRemote {
	t.Helper()
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	dir := t.TempDir()
	return partsRemote{dir: dir, opts: transfer.StreamOptions{RemoteDir: prefix + dir, Password: partsPass, Flat: true, DriveChunkSize: "8M"}}
}

// upload sends files, a map of paths to contents, as the folder "Show".
func (r partsRemote) upload(t *testing.T, files map[string]string, ifExists archive.IfExists) (transfer.StreamResult, error) {
	t.Helper()
	return archive.Upload(context.Background(), nil, planOf(t, files), r.opts, ifExists)
}

func planOf(t *testing.T, files map[string]string) paths.Plan {
	t.Helper()
	src := filepath.Join(t.TempDir(), "Show")
	for rel, data := range files {
		p := filepath.Join(src, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := transfer.BuildLocalPlan([]string{src})
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func (r partsRemote) mustUpload(t *testing.T, files map[string]string, ifExists archive.IfExists) transfer.StreamResult {
	t.Helper()
	res, err := r.upload(t, files, ifExists)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (r partsRemote) target() string { return r.opts.RemoteDir + "/Show.tar.enc" }

func (r partsRemote) files(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func (r partsRemote) peek(t *testing.T) *archive.ArchiveIndex {
	t.Helper()
	idx, err := archive.Peek(context.Background(), r.target(), archive.PeekOptions{Password: partsPass})
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func readTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := make(map[string]string)
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameTree(got, want map[string]string) bool {
	if len(got) != len(want) {
		return false
	}
	for k, v := range want {
		if got["Show/"+k] != v {
			return false
		}
	}
	return true
}

func TestUploadAddsWhatAContainerLacks(t *testing.T) {
	long := strings.Repeat("episode three ", 40_000)
	for _, prefix := range []string{"", ":local:"} {
		t.Run("remote "+prefix, func(t *testing.T) {
			ctx := context.Background()
			r := newPartsRemote(t, prefix)
			first := r.mustUpload(t, map[string]string{"S1/ep01.mkv": "one", "S1/ep02.mkv": "two"}, archive.IfExistsAdd)
			if first.AddedTo != "" || first.RemoteTarget != r.target() {
				t.Fatalf("first upload = %+v", first)
			}
			base, err := os.ReadFile(filepath.Join(r.dir, "Show.tar.enc"))
			if err != nil {
				t.Fatal(err)
			}

			// ep01 is not there any more, ep02 is another version, ep03 is new.
			res := r.mustUpload(t, map[string]string{"S1/ep02.mkv": "two, version 2", "S1/ep03.mkv": long}, archive.IfExistsAdd)
			if res.AddedTo != r.target() || res.ContainerName != "Show.part2.tar.enc" || res.FilesCount != 2 || res.FilesPresent != 0 || res.Skipped {
				t.Fatalf("second upload = %+v", res)
			}
			want := map[string]string{"S1/ep01.mkv": "one", "S1/ep02.mkv": "two, version 2", "S1/ep03.mkv": long}

			// Everything there: nothing is sent.
			if res := r.mustUpload(t, want, archive.IfExistsAdd); !res.Skipped || res.AddedTo != r.target() || res.FilesPresent != 3 {
				t.Fatalf("upload of what is there = %+v", res)
			}
			want["S1/ep04.mkv"] = "four"
			if res := r.mustUpload(t, want, archive.IfExistsAdd); res.ContainerName != "Show.part3.tar.enc" || res.FilesCount != 1 || res.FilesPresent != 3 {
				t.Fatalf("third upload = %+v", res)
			}
			if got := r.files(t); !slices.Equal(got, []string{"Show.part2.tar.enc", "Show.part3.tar.enc", "Show.tar.enc"}) {
				t.Fatalf("remote has %q", got)
			}
			if now, _ := os.ReadFile(filepath.Join(r.dir, "Show.tar.enc")); !bytes.Equal(now, base) {
				t.Error("the first container was changed")
			}

			// It lists as one container.
			listed, err := archive.ListRemote(ctx, archive.ListOptions{RemoteDir: r.opts.RemoteDir})
			if err != nil || len(listed) != 1 || len(listed[0].Parts) != 2 || listed[0].Name != "Show.tar.enc" || listed[0].TotalSize() <= listed[0].Size {
				t.Fatalf("listed %+v, %v", listed, err)
			}
			idx := r.peek(t)
			var names []string
			for _, e := range idx.Entries {
				names = append(names, e.Path)
			}
			if !slices.Equal(names, []string{"Show/S1/ep01.mkv", "Show/S1/ep02.mkv", "Show/S1/ep03.mkv", "Show/S1/ep04.mkv"}) || idx.TotalFiles != 4 || len(idx.Parts) != 2 || len(idx.Warnings) != 0 {
				t.Fatalf("peeked %q, %d files, %d parts, %q", names, idx.TotalFiles, len(idx.Parts), idx.Warnings)
			}
			if !idx.Describes(listed[0]) {
				t.Error("the index does not match the listing it was made from")
			}

			// Restored whole, in part, and with an index from before the parts.
			for name, opts := range map[string]archive.RestoreOptions{
				"whole":            {},
				"whole with index": {Index: idx},
				"re-read index":    {Index: idx.Parts[0]},
			} {
				dest := t.TempDir()
				opts.DestDir, opts.Password = dest, partsPass
				if _, err := archive.Restore(ctx, r.target(), opts); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if got := readTree(t, dest); !sameTree(got, want) {
					t.Errorf("%s: restored %d file(s), want %d with the right contents", name, len(got), len(want))
				}
			}
			dest := t.TempDir()
			if _, err := archive.Restore(ctx, r.target(), archive.RestoreOptions{DestDir: dest, Password: partsPass, SelectPaths: []string{"Show/S1/ep01.mkv", "Show/S1/ep03.mkv", "Show/S1/ep04.mkv"}}); err != nil {
				t.Fatal(err)
			}
			if got := readTree(t, dest); !sameTree(got, map[string]string{"S1/ep01.mkv": "one", "S1/ep03.mkv": long, "S1/ep04.mkv": "four"}) {
				t.Errorf("partial restore gave %d files", len(got))
			}

			// Played from any of the files, at any offset.
			pb, err := archive.OpenPlayback(ctx, r.target(), archive.PlaybackOptions{Password: partsPass})
			if err != nil {
				t.Fatal(err)
			}
			defer pb.Close()
			for _, e := range pb.Entries() {
				full := want[strings.TrimPrefix(e.Path, "Show/")]
				off := int64(len(full) / 3)
				rc, err := pb.OpenEntryAt(ctx, e, off)
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(rc)
				_ = rc.Close()
				if err != nil || string(data) != full[off:] {
					t.Errorf("%s from %d: %d bytes, %v", e.Path, off, len(data), err)
				}
			}
		})
	}
}

// Covers that a container lacks don't make a part of it by themselves.
func TestCoversWaitForSomethingToGoWith(t *testing.T) {
	r := newPartsRemote(t, "")
	files := map[string]string{"Season 1/ep01.mkv": "one", "Season 2/ep01.mkv": "two"}
	r.mustUpload(t, files, archive.IfExistsAdd)
	send := func(ifExists archive.IfExists) (transfer.StreamResult, transfer.Snapshot) {
		t.Helper()
		plan := planOf(t, files)
		for _, p := range []string{"Show/cover.jpg", "Show/Season 2/cover.png"} {
			plan.Items = append(plan.Items, paths.PlannedItem{RelPath: p, IsCover: true, CoverData: []byte(p), Size: int64(len(p))})
		}
		opts := r.opts
		opts.Tracker = transfer.NewTracker("", nil)
		res, err := archive.Upload(t.Context(), nil, plan, opts, ifExists)
		if err != nil {
			t.Fatal(err)
		}
		return res, opts.Tracker.Snapshot()
	}
	res, snap := send(archive.IfExistsAdd)
	if !res.Skipped || res.FilesPresent != 2 || res.CoversLeft != 2 || snap.Message != "Nothing to send: Show.tar.enc already has the 2 file(s), and 2 new cover(s) go once there is something else to send" {
		t.Errorf("sent %+v: %s", res, snap.Message)
	}
	if got := r.files(t); !slices.Equal(got, []string{"Show.tar.enc"}) {
		t.Errorf("remote has %q", got)
	}

	files["Season 2/ep02.mkv"] = "three"
	if res, _ := send(archive.IfExistsAdd); res.FilesCount != 3 || res.FilesPresent != 2 {
		t.Errorf("sent %+v", res)
	}
	want := []string{"Show/cover.jpg", "Show/Season 1/ep01.mkv", "Show/Season 2/cover.png", "Show/Season 2/ep01.mkv", "Show/Season 2/ep02.mkv"}
	var got []string
	for _, e := range r.peek(t).Entries {
		if !e.IsDir {
			got = append(got, e.Path)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("container has %q", got)
	}
	if res, snap := send(archive.IfExistsAdd); !res.Skipped || res.CoversLeft != 0 || snap.Message != "Nothing to send: Show.tar.enc already has the 5 file(s)" {
		t.Errorf("sent %+v: %s", res, snap.Message)
	}
}

func TestUploadReplacesOrSkipsAContainer(t *testing.T) {
	r := newPartsRemote(t, "")
	r.mustUpload(t, map[string]string{"ep01.mkv": "one"}, archive.IfExistsAdd)
	r.mustUpload(t, map[string]string{"ep02.mkv": "two"}, archive.IfExistsAdd)

	if res := r.mustUpload(t, map[string]string{"ep03.mkv": "three"}, archive.IfExistsSkip); !res.Skipped || res.AddedTo != "" || res.RemoteTarget != r.target() {
		t.Fatalf("skip = %+v", res)
	}
	if idx := r.peek(t); idx.TotalFiles != 2 {
		t.Fatalf("skip changed the container: %d files", idx.TotalFiles)
	}

	// The parts go too, or they would come back over the new files.
	if res := r.mustUpload(t, map[string]string{"ep02.mkv": "two again"}, archive.IfExistsReplace); res.Skipped || res.AddedTo != "" {
		t.Fatalf("replace = %+v", res)
	}
	if got := r.files(t); !slices.Equal(got, []string{"Show.tar.enc"}) {
		t.Fatalf("replace left %q", got)
	}
	dest := t.TempDir()
	if _, err := archive.Restore(context.Background(), r.target(), archive.RestoreOptions{DestDir: dest, Password: partsPass}); err != nil {
		t.Fatal(err)
	}
	if got := readTree(t, dest); !sameTree(got, map[string]string{"ep02.mkv": "two again"}) {
		t.Errorf("replaced container holds %q", got)
	}
}

// A part cut short, or sent with another password, must not make the files
// around it unreadable, and what it held counts as missing.
func TestDamagedPartIsLeftOut(t *testing.T) {
	r := newPartsRemote(t, "")
	r.mustUpload(t, map[string]string{"ep01.mkv": "one"}, archive.IfExistsAdd)
	r.mustUpload(t, map[string]string{"ep02.mkv": strings.Repeat("two", 5000)}, archive.IfExistsAdd)
	part := filepath.Join(r.dir, "Show.part2.tar.enc")
	data, err := os.ReadFile(part)
	if err != nil {
		t.Fatal(err)
	}
	for _, cut := range []int{0, 7, 4000, len(data) / 2 / 16 * 16, len(data) - 16} {
		if err := os.WriteFile(part, data[:cut], 0o644); err != nil {
			t.Fatal(err)
		}
		idx := r.peek(t)
		if idx.TotalFiles != 1 || len(idx.Warnings) != 1 || !strings.Contains(idx.Warnings[0], "Show.part2.tar.enc") {
			t.Errorf("cut to %d: %d files, warnings %q", cut, idx.TotalFiles, idx.Warnings)
		}
	}
	res := r.mustUpload(t, map[string]string{"ep01.mkv": "one", "ep02.mkv": strings.Repeat("two", 5000)}, archive.IfExistsAdd)
	if res.ContainerName != "Show.part3.tar.enc" || res.FilesCount != 1 {
		t.Errorf("upload after the damage = %+v", res)
	}
	if idx := r.peek(t); idx.TotalFiles != 2 {
		t.Errorf("%d files after sending it again", idx.TotalFiles)
	}
}

func TestUploadLeavesAContainerItCantReadAlone(t *testing.T) {
	r := newPartsRemote(t, "")
	r.mustUpload(t, map[string]string{"ep01.mkv": "one"}, archive.IfExistsAdd)
	before, _ := os.ReadFile(filepath.Join(r.dir, "Show.tar.enc"))

	r.opts.Password = "another"
	if _, err := r.upload(t, map[string]string{"ep02.mkv": "two"}, archive.IfExistsAdd); err == nil || !strings.Contains(err.Error(), "can't be opened with this password") {
		t.Errorf("with another password: %v", err)
	}
	r.opts.Password = partsPass

	// rclone failing to list must not pass for an empty folder.
	fake := filepath.Join(t.TempDir(), "rclone")
	calls := filepath.Join(t.TempDir(), "calls")
	script := fmt.Sprintf("#!/bin/sh\necho \"$1\" >> %q\n[ \"$1\" = lsjson ] && { echo 'dial tcp: i/o timeout' >&2; exit 1; }\nexec rclone \"$@\"\n", calls)
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r.opts.RcloneBin = fake
	for _, policy := range []archive.IfExists{archive.IfExistsAdd, archive.IfExistsReplace, archive.IfExistsSkip} {
		if _, err := r.upload(t, map[string]string{"ep02.mkv": "two"}, policy); err == nil || !strings.Contains(err.Error(), "couldn't see what is already in") {
			t.Errorf("%s with rclone failing: %v", policy, err)
		}
	}
	if log, _ := os.ReadFile(calls); strings.Contains(string(log), "rcat") {
		t.Errorf("uploaded anyway: %s", log)
	}
	if after, _ := os.ReadFile(filepath.Join(r.dir, "Show.tar.enc")); !bytes.Equal(before, after) || len(r.files(t)) != 1 {
		t.Errorf("the remote changed: %q", r.files(t))
	}
}

// Uploads started together must not become the same part.
func TestSimultaneousUploadsAreAllKept(t *testing.T) {
	r := newPartsRemote(t, "")
	const n = 4
	plans := make([]paths.Plan, n)
	for i := range plans {
		plans[i] = planOf(t, map[string]string{fmt.Sprintf("ep%02d.mkv", i): fmt.Sprint("episode ", i)})
	}
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range plans {
		wg.Go(func() {
			_, errs[i] = archive.Upload(context.Background(), nil, plans[i], r.opts, archive.IfExistsAdd)
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	if idx := r.peek(t); idx.TotalFiles != n || len(idx.Parts) != n-1 {
		t.Errorf("%d files in %q", idx.TotalFiles, r.files(t))
	}
}

func TestUploadFindsContainersFromEarlierVersions(t *testing.T) {
	for _, rel := range []string{"No Game No Life.tar.enc", "Letra N/No Game No Life.tar.enc", "Letra N/No_Game_No_Life.tar.enc"} {
		t.Run(rel, func(t *testing.T) {
			// The remote exists only in a config file named by a flag, which
			// every check has to pass on.
			t.Setenv("RCLONE_CONFIG", filepath.Join(t.TempDir(), "absent.conf"))
			conf := filepath.Join(t.TempDir(), "rclone.conf")
			if err := os.WriteFile(conf, []byte("[aniclitest]\ntype = local\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			r := newPartsRemote(t, "aniclitest:")
			r.opts.Flat = false
			r.opts.RcloneFlags = []string{"--config", conf}
			existing := filepath.Join(r.dir, filepath.FromSlash(rel))
			buildTestArchiveFile(t, existing, partsPass, map[string][]byte{"No Game No Life/ep01.mkv": []byte("one")}, []string{"No Game No Life/ep01.mkv"})

			src := filepath.Join(t.TempDir(), "No Game No Life")
			for name, data := range map[string]string{"ep01.mkv": "one", "ep02.mkv": "two"} {
				if err := os.MkdirAll(src, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(src, name), []byte(data), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			plan, err := transfer.BuildLocalPlan([]string{src})
			if err != nil {
				t.Fatal(err)
			}
			want := r.opts.RemoteDir + "/" + rel
			res, err := archive.Upload(context.Background(), nil, plan, r.opts, archive.IfExistsSkip)
			if err != nil || !res.Skipped || res.RemoteTarget != want {
				t.Fatalf("skip = %+v, %v; want %q", res, err, want)
			}
			res, err = archive.Upload(context.Background(), nil, plan, r.opts, archive.IfExistsAdd)
			if err != nil || res.AddedTo != want || res.FilesCount != 1 || res.FilesPresent != 1 {
				t.Fatalf("add = %+v, %v; want it next to %q", res, err, want)
			}
			if _, err := os.Stat(strings.TrimSuffix(existing, ".tar.enc") + ".part2.tar.enc"); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestRenameRemoteTakesThePartsAlong(t *testing.T) {
	ctx := context.Background()
	r := newPartsRemote(t, "")
	r.mustUpload(t, map[string]string{"ep01.mkv": "one"}, archive.IfExistsAdd)
	r.mustUpload(t, map[string]string{"ep02.mkv": "two"}, archive.IfExistsAdd)

	if err := archive.RenameRemote(ctx, r.target(), r.dir+"/Other", "", nil); err == nil {
		t.Error("renamed to a name its parts can't follow")
	}
	if got := r.files(t); !slices.Equal(got, []string{"Show.part2.tar.enc", "Show.tar.enc"}) {
		t.Fatalf("after the refusal: %q", got)
	}
	if err := archive.RenameRemote(ctx, r.target(), r.dir+"/Other.tar.enc", "", nil); err != nil {
		t.Fatal(err)
	}
	if got := r.files(t); !slices.Equal(got, []string{"Other.part2.tar.enc", "Other.tar.enc"}) {
		t.Fatalf("renamed to %q", got)
	}
}

// Renaming never puts a file or folder in the place of another.
func TestRenameRemoteReplacesNothing(t *testing.T) {
	s := newSpread(t, 2)
	one, two := ":local:"+s.dirs[0]+"/Letra S/", ":local:"+s.dirs[1]+"/Letra S/"
	s.put(0, "Letra S/Show.tar.enc", "the whole show")
	s.put(1, "Letra S/Show.part2.tar.enc", "more of it")
	s.put(0, "Letra S/Special.tar.enc", "a special")
	s.put(0, "Letra S/Pair.tar.enc", "a")
	s.put(0, "Letra S/Pair.part2.tar.enc", "b")
	s.put(0, "Letra S/Left.part2.tar.enc", "of a container that is gone")
	s.put(0, "Letra S/notes.txt", "n")
	s.put(0, "Letra T/Other.tar.enc", "o")
	was := s.everywhere()

	const taken = " exists already: choose another name"
	for _, c := range []struct{ from, to, want string }{
		{one + "Special.tar.enc", one + "Show.tar.enc", "Show.tar.enc" + taken + ", or Show.part3.tar.enc to add this one to it"}, // the second part is on the other remote
		{one + "Special.tar.enc", one + "SHOW.tar.enc", "Show.tar.enc" + taken + ", or Show.part3.tar.enc to add this one to it"},
		{one + "Special.tar.enc", one + "Pair.part2.tar.enc", "Pair.part2.tar.enc" + taken},
		{one + "Special.tar.enc", one + "notes.txt", "notes.txt" + taken},
		{one + "notes.txt", one + "Show.tar.enc", "Show.tar.enc" + taken},
		{one + "Pair.tar.enc", one + "Show.tar.enc", "Show.tar.enc" + taken},
		{one + "Pair.tar.enc", one + "Left.tar.enc", "Left.part2.tar.enc" + taken}, // the first would have fit
		{":local:" + s.dirs[0] + "/Letra T", ":local:" + s.dirs[0] + "/Letra S", "Letra S" + taken},
	} {
		if err := archive.RenameRemote(t.Context(), c.from, c.to, "", nil); err == nil || err.Error() != c.want {
			t.Errorf("%s to %s: %v\nwant %s", c.from, c.to, err, c.want)
		}
	}
	if now := s.everywhere(); !maps.Equal(now, was) {
		t.Fatalf("something changed: %q\nit was %q", now, was)
	}

	// What it says makes one container of the two.
	for _, mv := range [][2]string{
		{one + "Special.tar.enc", one + "Show.part3.tar.enc"},
		{one + "Pair.tar.enc", one + "pair.tar.enc"}, // only the capitals
		{two + "Show.part2.tar.enc", two + "Notes.tar.enc"},
	} {
		if err := archive.RenameRemote(t.Context(), mv[0], mv[1], "", nil); err != nil {
			t.Errorf("%s to %s: %v", mv[0], mv[1], err)
		}
	}
	s.want("1:Letra S/Left.part2.tar.enc", "1:Letra S/Show.part3.tar.enc", "1:Letra S/Show.tar.enc", "1:Letra S/notes.txt", "1:Letra S/pair.part2.tar.enc", "1:Letra S/pair.tar.enc", "1:Letra T/Other.tar.enc", "2:Letra S/Notes.tar.enc")
}

// Not being able to look, or something that comes after looking, isn't a yes.
func TestRenameRemoteWhenItCantTell(t *testing.T) {
	s := newSpread(t, 1)
	s.put(0, "Letra S/Special.tar.enc", "a special")
	from, to := ":local:"+s.dirs[0]+"/Letra S/Special.tar.enc", ":local:"+s.dirs[0]+"/Letra S/Show.tar.enc"

	count := filepath.Join(t.TempDir(), "n")
	fails := fakeRclone(t, fmt.Sprintf(`[ "$1" = lsjson ] && { echo x >> '%s'; [ $(wc -l < '%[1]s') -gt 1 ] && { echo 'the network dropped' >&2; exit 1; }; }`, count))
	if err := archive.RenameRemote(t.Context(), from, to, fails, nil); err == nil || !strings.Contains(err.Error(), "couldn't see what is already in") {
		t.Errorf("without a listing: %v", err)
	}
	s.want("1:Letra S/Special.tar.enc")

	late := fakeRclone(t, fmt.Sprintf(`[ "$1" = moveto ] && printf 'sent meanwhile' > '%s/Letra S/Show.tar.enc'`, s.dirs[0]))
	if err := archive.RenameRemote(t.Context(), from, to, late, nil); err == nil {
		t.Error("renamed over what came meanwhile")
	}
	s.want("1:Letra S/Show.tar.enc", "1:Letra S/Special.tar.enc")
	if got, _ := os.ReadFile(filepath.Join(s.dirs[0], "Letra S/Show.tar.enc")); string(got) != "sent meanwhile" {
		t.Errorf("there is %q now", got)
	}
}

// On Google Drive the one that was there went to the trash, without a word.
func TestRenameRemoteOnDrive(t *testing.T) {
	d := newDriveTest(t)
	d.Put("Animes/Show.tar.enc", []byte("the whole show"), dayOf(1))
	d.Put("Animes/Special.tar.enc", []byte("a special"), dayOf(2))
	err := archive.RenameRemote(t.Context(), drivetest.Remote+"Animes/Special.tar.enc", drivetest.Remote+"Animes/Show.tar.enc", "", d.opts.RcloneFlags)
	if err == nil || !strings.Contains(err.Error(), "Show.tar.enc exists already") {
		t.Errorf("renamed: %v", err)
	}
	d.want(true)
	d.want(false, "Animes/Show.tar.enc the whole show", "Animes/Special.tar.enc a special")
	if did := d.Did(); len(did) != 0 {
		t.Errorf("asked for %q", did)
	}
}

// A container in parts as a source for another upload, with an index cached
// before its second part was there.
func TestStreamMixedReadsAContainerInParts(t *testing.T) {
	ctx := context.Background()
	r := newPartsRemote(t, ":local:")
	r.mustUpload(t, map[string]string{"ep01.mkv": "one"}, archive.IfExistsAdd)
	stale := r.peek(t)
	r.mustUpload(t, map[string]string{"ep02.mkv": "two"}, archive.IfExistsAdd)

	opts := r.opts
	opts.ContainerName = "Copy"
	res, err := archive.StreamMixed(ctx, nil, []string{paths.FormatRemotePartialTarget(r.target(), "")}, archive.MixedStreamOptions{
		StreamOptions: opts,
		IndexCache:    map[string]*archive.ArchiveIndex{r.target(): stale},
	})
	if err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if _, err := archive.Restore(ctx, res.RemoteTarget, archive.RestoreOptions{DestDir: dest, Password: partsPass}); err != nil {
		t.Fatal(err)
	}
	if got := readTree(t, dest); !sameTree(got, map[string]string{"ep01.mkv": "one", "ep02.mkv": "two"}) {
		t.Errorf("the copy holds %q", got)
	}
}

// Uploads that are started together may go to one container: what one of them sent
// isn't replaced or skipped by the next, while what was there before is.
func TestUploadsOfOneBatchAddToEachOther(t *testing.T) {
	for _, tc := range []struct {
		answer archive.IfExists
		before bool
		want   []string // of the files that are there at the end
	}{
		{archive.IfExistsReplace, true, []string{"ep01.mkv", "ep02.mkv"}},
		{archive.IfExistsReplace, false, []string{"ep01.mkv", "ep02.mkv"}},
		{archive.IfExistsSkip, true, []string{"old.mkv"}},
		{archive.IfExistsSkip, false, []string{"ep01.mkv", "ep02.mkv"}},
	} {
		r := newPartsRemote(t, "")
		has := func() (out []string) {
			for _, e := range r.peek(t).Entries {
				if !e.IsDir {
					out = append(out, strings.TrimPrefix(e.Path, "Show/"))
				}
			}
			slices.Sort(out)
			return out
		}
		if tc.before {
			r.mustUpload(t, map[string]string{"old.mkv": "old"}, archive.IfExistsAdd)
		}
		r.opts.Batch = t.Name() + r.dir
		r.mustUpload(t, map[string]string{"ep01.mkv": "one"}, tc.answer)
		r.mustUpload(t, map[string]string{"ep02.mkv": "two"}, tc.answer)
		if got := has(); !slices.Equal(got, tc.want) {
			t.Errorf("%s, with one before: %v, leaves %q, want %q", tc.answer, tc.before, got, tc.want)
		}
		// Another batch, or an upload by itself, goes by the answer.
		for _, batch := range []string{r.opts.Batch + "x", ""} {
			r.opts.Batch = batch
			was := has()
			r.mustUpload(t, map[string]string{"ep03.mkv": "three"}, tc.answer)
			want := []string{"ep03.mkv"}
			if tc.answer == archive.IfExistsSkip {
				want = was
			}
			if got := has(); !slices.Equal(got, want) {
				t.Errorf("%s, batch %q: leaves %q, want %q", tc.answer, batch, got, want)
			}
		}
	}
}
