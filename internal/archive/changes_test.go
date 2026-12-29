package archive_test

import (
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/archive/drivetest"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

func to(moves ...string) (out []archive.MoveTo) {
	for i := 0; i < len(moves); i += 2 {
		out = append(out, archive.MoveTo{From: moves[i], To: moves[i+1]})
	}
	return out
}

func TestPlanOfAnEdit(t *testing.T) {
	idx := &archive.ArchiveIndex{Name: "Show.tar.enc", KeyMat: crypto.KeyMaterial{Salt: []byte("12345678")}}
	for i, p := range []string{"Show/S1/ep1.mkv", "Show/S1/ep2.mkv", "Show/S1/Extras/op.mkv", "Show/S2/ep1.mkv", "Show/A: B?/x.mkv", "Show/[G] Movie.mkv", "Show/Empty/"} {
		idx.Entries = append(idx.Entries, crypto.TarEntryMeta{Path: strings.TrimSuffix(p, "/"), IsDir: strings.HasSuffix(p, "/"), Size: int64(i + 1)})
	}
	for name, c := range map[string]struct {
		edit  archive.Edit
		gone  string // "a b"
		moved string // "from>to from>to"
		says  string
	}{
		"a file":                          {edit: archive.Edit{Delete: []string{"Show/S1/ep1.mkv"}}, gone: "Show/S1/ep1.mkv"},
		"a folder":                        {edit: archive.Edit{Delete: []string{"/show/s1/"}}, gone: "Show/S1/ep1.mkv|Show/S1/ep2.mkv|Show/S1/Extras/op.mkv"},
		"an empty folder":                 {edit: archive.Edit{Delete: []string{"Show/Empty"}}},
		"some":                            {edit: archive.Edit{Delete: []string{"*ep1*"}}, gone: "Show/S1/ep1.mkv|Show/S2/ep1.mkv"},
		"brackets":                        {edit: archive.Edit{Delete: []string{"Show/[G] Movie.mkv"}}, gone: "Show/[G] Movie.mkv"},
		"everything":                      {edit: archive.Edit{Delete: []string{"Show"}}, says: "nothing would be left in Show.tar.enc"},
		"not there":                       {edit: archive.Edit{Delete: []string{"Show/S3"}}, says: "Show/S3 isn't in the container"},
		"nothing like it":                 {edit: archive.Edit{Move: to("*.avi", "Show/S1")}, says: "*.avi isn't in the container"},
		"part of a name":                  {edit: archive.Edit{Delete: []string{"Show/S"}}, says: "isn't in the container"},
		"twice":                           {edit: archive.Edit{Delete: []string{"Show/S1", "Show/S1/ep1.mkv"}}, says: "Show/S1/ep1.mkv isn't in the container"},
		"renames a file":                  {edit: archive.Edit{Move: to("Show/S1/ep1.mkv", "Show/S1/ep01.mkv")}, moved: "Show/S1/ep1.mkv>Show/S1/ep01.mkv"},
		"renames a folder":                {edit: archive.Edit{Move: to("Show/S1", "Show/Season 1")}, moved: "Show/S1/ep1.mkv>Show/Season 1/ep1.mkv|Show/S1/ep2.mkv>Show/Season 1/ep2.mkv|Show/S1/Extras/op.mkv>Show/Season 1/Extras/op.mkv"},
		"only the case":                   {edit: archive.Edit{Move: to("Show/S2", "Show/s2")}, moved: "Show/S2/ep1.mkv>Show/s2/ep1.mkv"},
		"into a folder":                   {edit: archive.Edit{Move: to("Show/S2", "Show/S1/")}, moved: "Show/S2/ep1.mkv>Show/S1/S2/ep1.mkv"},
		"into a folder that is there":     {edit: archive.Edit{Move: to("Show/S1/ep2.mkv", "show/s2")}, moved: "Show/S1/ep2.mkv>Show/S2/ep2.mkv"},
		"into an empty one":               {edit: archive.Edit{Move: to("Show/S1/ep2.mkv", "Show/empty")}, moved: "Show/S1/ep2.mkv>Show/Empty/ep2.mkv"},
		"several":                         {edit: archive.Edit{Move: to("Show/S1/ep?.mkv", "Show/New")}, moved: "Show/S1/ep1.mkv>Show/New/ep1.mkv|Show/S1/ep2.mkv>Show/New/ep2.mkv"},
		"to the top":                      {edit: archive.Edit{Move: to("Show/S1/ep2.mkv", "/")}, moved: "Show/S1/ep2.mkv>ep2.mkv"},
		"one with another":                {edit: archive.Edit{Move: to("Show/S1/Extras", "Show/S2")}, moved: "Show/S1/Extras/op.mkv>Show/S2/op.mkv"},
		"what doesn't go together":        {edit: archive.Edit{Move: to("Show/S2", "Show/S1")}, says: "there already is Show/S1/ep1.mkv"},
		"over a file":                     {edit: archive.Edit{Move: to("Show/S1/ep1.mkv", "Show/S1/EP2.mkv")}, says: "there already is Show/S1/ep2.mkv"},
		"over a deleted one":              {edit: archive.Edit{Delete: []string{"Show/S1/ep2.mkv"}, Move: to("Show/S1/ep1.mkv", "Show/S1/ep2.mkv")}, gone: "Show/S1/ep2.mkv", moved: "Show/S1/ep1.mkv>Show/S1/ep2.mkv"},
		"into itself":                     {edit: archive.Edit{Move: to("Show/S1", "Show/S1/Old")}, says: "Show/S1 can't go into itself"},
		"into a file":                     {edit: archive.Edit{Move: to("Show/S2", "Show/S1/ep1.mkv/x")}, says: "Show/S1/ep1.mkv is a file, not a folder"},
		"a folder in the place of a file": {edit: archive.Edit{Move: to("Show/S1", "Show/[G] Movie.mkv")}, says: "is a file, not a folder"},
		"nowhere":                         {edit: archive.Edit{Move: to("Show/S1", " ")}, says: "where to move Show/S1?"},
		"where it is":                     {edit: archive.Edit{Move: to("Show/S1", "Show/S1")}, says: "nothing changes"},
		"there and back":                  {edit: archive.Edit{Move: to("Show/S1", "Show/S3", "Show/S3", "Show/S1")}, says: "nothing changes"},
		"one for the other":               {edit: archive.Edit{Move: to("Show/S1/ep1.mkv", "x", "Show/S1/ep2.mkv", "Show/S1/ep1.mkv", "x", "Show/S1/ep2.mkv")}, moved: "Show/S1/ep1.mkv>Show/S1/ep2.mkv|Show/S1/ep2.mkv>Show/S1/ep1.mkv"},
		"names that can't be":             {edit: archive.Edit{Move: to("Show/S1/ep1.mkv", `Show/C: D\.. / ep 1?.mkv`)}, moved: "Show/S1/ep1.mkv>Show/C_ D/ep 1_.mkv"},
		"names that are there":            {edit: archive.Edit{Move: to("Show/A: B?/x.mkv", "Show/A: B?/y.mkv")}, moved: "Show/A: B?/x.mkv>Show/A: B?/y.mkv"},
		"nothing to undo":                 {edit: archive.Edit{Undo: true}, says: "there is nothing to undo in Show.tar.enc"},
	} {
		got, err := idx.Plan(c.edit)
		if c.says != "" || err != nil {
			if err == nil || c.says == "" || !strings.Contains(err.Error(), c.says) {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		var gone, moved []string
		for _, e := range got.Gone {
			gone = append(gone, e.Path)
		}
		for _, from := range slices.SortedFunc(maps.Keys(got.Paths), paths.NaturalCompare) {
			moved = append(moved, from+">"+got.Paths[from])
		}
		if g, m := strings.Join(gone, "|"), strings.Join(moved, "|"); g != c.gone || m != c.moved {
			t.Errorf("%s: deletes %q and moves %q", name, g, m)
		}
	}
	got, err := idx.Plan(archive.Edit{Delete: []string{"Show/S1", "Show/Empty"}, Move: to("Show/S2", "Show/S1")})
	if err != nil {
		t.Fatal(err)
	}
	want := []archive.Moved{{From: "Show/S1", Dir: true, Files: 3, Bytes: 6}, {From: "Show/Empty", Dir: true}, {From: "Show/S2", To: "Show/S1", Dir: true, Files: 1, Bytes: 4}}
	if all := slices.Concat(got.Deleted, got.Moved); !slices.Equal(all, want) {
		t.Errorf("tells of %+v", all)
	}
	if files, bytes := archive.Sum(got.Deleted); files != 3 || bytes != 6 {
		t.Errorf("deletes %d files, %d bytes", files, bytes)
	}
}

func (s spread) editOpts() archive.EditOptions {
	return archive.EditOptions{Password: partsPass, DeleteOptions: archive.DeleteOptions{RcloneBin: s.opts.RcloneBin, RcloneFlags: s.opts.RcloneFlags}}
}

// edit does e to the container at target, and checks that it is then as it was
// told, also for who reads it from there.
func (s spread) edit(target string, e archive.Edit) *archive.Edited {
	s.t.Helper()
	done, err := archive.EditContainer(s.t.Context(), s.peek(target), e, s.editOpts())
	if err != nil {
		s.t.Fatal(err)
	}
	told, there := layoutOf(done.Index), layoutOf(s.peek(target))
	if !slices.Equal(told, there) {
		s.t.Errorf("told of %q, and it has %q", told, there)
	}
	return done
}

// layoutOf are the files of idx, each with where it is read from.
func layoutOf(idx *archive.ArchiveIndex) (out []string) {
	for _, e := range idx.Entries {
		file := idx.Target
		if e.Part > 0 {
			file = idx.Parts[e.Part-1].Target
		}
		out = append(out, fmt.Sprintf("%s was %q %d in %s at %d", e.Path, e.Was, e.Size, path.Base(file), e.DataOffset))
	}
	return append(out, fmt.Sprint(idx.TotalFiles, idx.TotalBytes, idx.Changes(), idx.Unused(), idx.TotalCipherSize()))
}

// What is moved and deleted in a container takes no more than a small file, and
// can be undone until it is joined.
func TestEditContainer(t *testing.T) {
	s := newAccounts(t, 2)
	show := s.at(0, showRel)
	writeContainer(t, s.onDisk(0, showRel), "S1/ep1.mkv", "one", "S1/ep2.mkv", "two, too dark", "S1/ep3.mkv", "three", "Empty/", "")
	s.upload(map[string]string{"S1/ep2.mkv": "two", "OST/1.mp3": "music"}, archive.IfExistsAdd)
	was := []string{"1:Letra S/Show.part2.tar.enc", "1:" + showRel}
	s.want(was...)
	all := map[string]string{"S1/ep1.mkv": "one", "S1/ep2.mkv": "two", "S1/ep3.mkv": "three", "OST/1.mp3": "music"}
	before := readTree(t, s.dirs[0])

	// The copy of ep2 that was replaced must not be seen again.
	done := s.edit(show, archive.Edit{Delete: []string{"Show/S1/ep2.mkv"}, Move: to("Show/S1", "Show/Season 1", "Show/Empty", "Show/Full/")})
	s.want("1:Letra S/Show.part2.tar.enc", "1:Letra S/Show.part3.tar.enc", "1:"+showRel)
	if n := s.sizeOf(0, "Letra S/Show.part3.tar.enc"); n > 4<<10 {
		t.Errorf("the list takes %d bytes", n)
	}
	for name, data := range before {
		if now, _ := os.ReadFile(s.onDisk(0, name)); string(now) != data {
			t.Errorf("%s is another", name)
		}
	}
	if len(done.Gone) != 1 || done.Paths["Show/S1/ep3.mkv"] != "Show/Season 1/ep3.mkv" || done.Index.Changes() != 1 || done.Index.Unused() != int64(len("two"+"two, too dark")) {
		t.Errorf("did %+v, and %d bytes are unused", done, done.Index.Unused())
	}
	if !slices.ContainsFunc(done.Index.Entries, func(e crypto.TarEntryMeta) bool { return e.IsDir && e.Path == "Show/Full/Empty" }) {
		t.Errorf("the empty folder isn't where it was moved: %q", layoutOf(done.Index))
	}
	first := map[string]string{"Season 1/ep1.mkv": "one", "Season 1/ep3.mkv": "three", "OST/1.mp3": "music"}
	if got := s.restored(show); !sameTree(got, first) {
		t.Errorf("restored %q", got)
	}

	// Lists from before still find what they name.
	dest := t.TempDir()
	if _, err := archive.Restore(t.Context(), show, archive.RestoreOptions{DestDir: dest, Password: partsPass, SelectPaths: []string{"Show/S1/ep3.mkv"}}); err != nil {
		t.Error(err)
	} else if got := readTree(t, dest); !sameTree(got, map[string]string{"Season 1/ep3.mkv": "three"}) {
		t.Errorf("restored %q by its old path", got)
	}

	// There is only one list, with everything.
	s.edit(show, archive.Edit{Move: to("Show/Season 1/ep3.mkv", "Show/Season 1/ep03.mkv", "Show/OST", "Show/Songs")})
	s.want("1:Letra S/Show.part2.tar.enc", "1:Letra S/Show.part4.tar.enc", "1:"+showRel)
	if got := s.restored(show); !sameTree(got, map[string]string{"Season 1/ep1.mkv": "one", "Season 1/ep03.mkv": "three", "Songs/1.mp3": "music"}) {
		t.Errorf("restored %q", got)
	}
	if done = s.edit(show, archive.Edit{Undo: true}); len(done.Paths) != 2 || len(done.Gone)+len(done.Back) != 0 {
		t.Errorf("undid %+v", done)
	}
	if got := s.restored(show); !sameTree(got, first) {
		t.Errorf("restored %q once it was undone", got)
	}
	if done = s.edit(show, archive.Edit{Undo: true}); len(done.Paths) != 2 || len(done.Back) != 1 || done.Back[0].Path != "Show/S1/ep2.mkv" || done.Index.Changes() != 0 {
		t.Errorf("undid %+v", done)
	}
	s.want(was...)
	if got := s.restored(show); !sameTree(got, all) {
		t.Errorf("restored %q once all was undone", got)
	}
	if _, err := archive.EditContainer(t.Context(), s.peek(show), archive.Edit{Undo: true}, s.editOpts()); err == nil || !strings.Contains(err.Error(), "nothing to undo") {
		t.Errorf("undid nothing: %v", err)
	}
}

// A list that couldn't be deleted stays beside the one that took its place, and
// must not bring back what was undone since.
func TestOldListThatStays(t *testing.T) {
	s := newAccounts(t, 1)
	show, later := s.at(0, showRel), s.onDisk(0, "Letra S/Show.part3.tar.enc")
	s.upload(map[string]string{"ep1.mkv": "one", "ep2.mkv": "two"}, archive.IfExistsAdd)
	s.edit(show, archive.Edit{Move: to("Show/ep1.mkv", "Show/x.mkv")})
	s.edit(show, archive.Edit{Move: to("Show/ep2.mkv", "Show/y.mkv")})
	old, err := os.ReadFile(later)
	if err != nil {
		t.Fatal(err)
	}
	s.edit(show, archive.Edit{Undo: true})
	s.want("1:Letra S/Show.part4.tar.enc", "1:"+showRel)
	if err := os.WriteFile(later, old, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := s.restored(show); !sameTree(got, map[string]string{"x.mkv": "one", "ep2.mkv": "two"}) {
		t.Errorf("restored %q", got)
	}
	s.edit(show, archive.Edit{Move: to("Show/ep2.mkv", "Show/z.mkv")}) // which takes the old one away too
	s.want("1:Letra S/Show.part5.tar.enc", "1:"+showRel)
	if got := s.restored(show); !sameTree(got, map[string]string{"x.mkv": "one", "z.mkv": "two"}) {
		t.Errorf("restored %q", got)
	}
}

// Uploads know what was moved by what it was, and send again what was deleted.
func TestUploadToAnEditedContainer(t *testing.T) {
	s := newAccounts(t, 1)
	show := s.at(0, showRel)
	files := map[string]string{"S1/ep1.mkv": "one", "S1/ep2.mkv": "two", "S1/ep3.mkv": "three"}
	s.upload(files, archive.IfExistsAdd)
	s.edit(show, archive.Edit{Move: to("Show/S1", "Show/Season 1")})
	again := func(when string) {
		t.Helper()
		if res := s.upload(files, archive.IfExistsAdd); !res.Skipped || res.FilesPresent != 3 {
			t.Errorf("%s: %+v", when, res)
		}
	}
	again("moved")
	c, err := archive.Compare(t.Context(), planOf(t, files), s.list("/Letra S")[0], s.opts)
	if err != nil || len(c.Lost) != 0 || c.Present != 3 {
		t.Errorf("compared as %+v, %v", c, err)
	}
	s.mustJoin(show, nil)
	s.want("1:" + showRel)
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir()) // read from the file itself
	again("joined")
	s.edit(show, archive.Edit{Move: to("Show/Season 1/ep1.mkv", "Show/One.mkv")})
	again("moved twice")

	s.edit(show, archive.Edit{Move: to("Show/Season 1/ep2.mkv", "Show/S1/")}) // back where it came from
	if e := s.peek(show).Entries; !slices.ContainsFunc(e, func(e crypto.TarEntryMeta) bool { return e.Path == "Show/S1/ep2.mkv" && e.Was == "" }) {
		t.Errorf("has %+v", e)
	}

	files["S1/ep1.mkv"] = "another one" // of another size: both stay
	if res := s.upload(files, archive.IfExistsAdd); res.FilesCount != 1 || res.FilesPresent != 2 {
		t.Errorf("sent %+v", res)
	}
	if _, err := archive.EditContainer(t.Context(), s.peek(show), archive.Edit{Undo: true}, s.editOpts()); err != nil {
		t.Errorf("undoing what isn't in the way: %v", err)
	}
	s.edit(show, archive.Edit{Delete: []string{"Show/Season 1/ep3.mkv"}})
	if res := s.upload(files, archive.IfExistsAdd); res.FilesCount != 1 {
		t.Errorf("what was deleted: sent %+v", res)
	}
	if got := s.restored(show); !sameTree(got, map[string]string{"One.mkv": "one", "Season 1/ep2.mkv": "two", "S1/ep1.mkv": "another one", "S1/ep3.mkv": "three"}) {
		t.Errorf("restored %q", got)
	}
}

// Undoing doesn't hide what came since.
func TestUndoThatWouldHide(t *testing.T) {
	s := newAccounts(t, 1)
	show := s.at(0, showRel)
	s.upload(map[string]string{"ep1.mkv": "one", "ep2.mkv": "two"}, archive.IfExistsAdd)
	s.edit(show, archive.Edit{Move: to("Show/ep1.mkv", "Show/old.mkv")})
	s.upload(map[string]string{"ep1.mkv": "one, but better"}, archive.IfExistsAdd)
	_, err := archive.EditContainer(t.Context(), s.peek(show), archive.Edit{Undo: true}, s.editOpts())
	if err == nil || !strings.Contains(err.Error(), "Show/old.mkv would be hidden by a newer file") {
		t.Errorf("undone: %v", err)
	}
	if got := s.restored(show); !sameTree(got, map[string]string{"ep1.mkv": "one, but better", "ep2.mkv": "two", "old.mkv": "one"}) {
		t.Errorf("restored %q", got)
	}
}

// Joining does away with what was deleted, wherever it stops.
func TestJoinOfAnEditedContainer(t *testing.T) {
	archive.JoinsRetryAtOnce(t)
	want := map[string]string{"Season 1/ep1.mkv": "one", "Season 1/ep4.mkv": "four"}
	for name, script := range map[string]string{
		"to the end":              "",
		"the part stays":          `case "$all" in deletefile*part2*) exit 1;; esac`,
		"the container stays":     `case "$all" in deletefile*/Show.tar.enc*) exit 1;; esac`,
		"the list stays":          `case "$all" in deletefile*part3*) exit 1;; esac`,
		"it doesn't get its name": `case "$all" in moveto*/Show.tar.enc*) exit 1;; esac`,
	} {
		t.Run(name, func(t *testing.T) {
			s := newAccounts(t, 1)
			show := s.at(0, showRel)
			gone := strings.Repeat("gone", 10<<10)
			s.upload(map[string]string{"S1/ep1.mkv": "one", "S1/ep2.mkv": gone}, archive.IfExistsAdd)
			s.upload(map[string]string{"S1/ep3.mkv": gone, "S1/ep4.mkv": "four"}, archive.IfExistsAdd)
			s.edit(show, archive.Edit{Delete: []string{"*ep2.mkv", "*ep3.mkv"}, Move: to("Show/S1", "Show/Season 1")})
			if g, err := s.joins(show); err != nil || g.Files != 3 {
				t.Errorf("takes %+v, %v", g, err)
			}
			if script != "" {
				if _, err := s.join(t.Context(), show, func(o *archive.JoinOptions) { o.RcloneBin = fakeRclone(t, script) }); err == nil {
					t.Error("it didn't stop")
				}
				idx := s.peek(s.at(0, path.Join("Letra S", filepath.Base(s.firstFile()))))
				for _, e := range idx.Entries { // whoever opens it meanwhile
					if strings.Contains(e.Path, "ep2") || strings.Contains(e.Path, "ep3") {
						t.Errorf("shows %s", e.Path)
					}
				}
			}
			s.mustJoin(show, nil)
			s.want("1:" + showRel)
			if got := s.restored(show); !sameTree(got, want) {
				t.Errorf("restored %q", got)
			}
			if n := s.sizeOf(0, showRel); n > 40<<10 {
				t.Errorf("takes %d bytes", n)
			}
		})
	}

	// With everything undone, or in one file as it is, nothing is sent.
	s := newAccounts(t, 1)
	show := s.at(0, showRel)
	s.upload(map[string]string{"ep1.mkv": "one", "ep2.mkv": "two"}, archive.IfExistsAdd)
	raw := readTree(t, s.dirs[0])
	s.edit(show, archive.Edit{Move: to("Show/ep1.mkv", "Show/x.mkv")})
	s.edit(show, archive.Edit{Move: to("Show/x.mkv", "Show/ep1.mkv")})
	log := s.calls("")
	s.mustJoin(show, nil)
	if did := log(); len(did) != 1 || !strings.HasPrefix(did[0], "deletefile") || !maps.Equal(readTree(t, s.dirs[0]), raw) {
		t.Errorf("did %q", did)
	}
}

// firstFile is the container, or what is left of it.
func (s spread) firstFile() string {
	s.t.Helper()
	files, err := os.ReadDir(filepath.Join(s.dirs[0], "Letra S"))
	if err != nil || len(files) == 0 {
		s.t.Fatal(files, err)
	}
	for _, f := range files {
		if f.Name() == "Show.tar.enc" {
			return f.Name()
		}
	}
	return files[len(files)-1].Name()
}

func TestEditThatCantBe(t *testing.T) {
	s := newAccounts(t, 2)
	show := s.at(0, showRel)
	s.upload(map[string]string{"ep1.mkv": "one", "ep2.mkv": "two"}, archive.IfExistsAdd)
	idx := s.peek(show)
	rename := archive.Edit{Move: to("Show/ep1.mkv", "Show/x.mkv")}
	refused := func(what string, idx *archive.ArchiveIndex, opts archive.EditOptions, says string) {
		t.Helper()
		before := readTree(t, s.dirs[0])
		if _, err := archive.EditContainer(t.Context(), idx, rename, opts); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%s: %v", what, err)
		}
		if !maps.Equal(readTree(t, s.dirs[0]), before) {
			t.Errorf("%s: something changed", what)
		}
	}
	other := s.editOpts()
	other.Password = "another"
	refused("another password", idx, other, "Show.tar.enc has another password")

	stays := s.editOpts()
	stays.RcloneBin = fakeRclone(t, `[ "$1" = rcat ] && { cat >/dev/null; echo "no way" >&2; exit 1; }`)
	refused("it isn't sent", idx, stays, "no way")

	archive.SetMaxChanges(t, 10)
	refused("too long", idx, s.editOpts(), "so many changes don't fit in its list: join it first")
	unlock := archive.LockContainer(t, show)
	refused("busy", idx, s.editOpts(), "Show.tar.enc is being sent or moved now")
	unlock()

	s.upload(map[string]string{"ep3.mkv": "three"}, archive.IfExistsAdd)
	refused("it changed", idx, s.editOpts(), "Show.tar.enc changed since it was opened")
	refused("one part", s.peek(s.at(0, "Letra S/Show.part2.tar.enc")), s.editOpts(), "only a part of Show.tar.enc")

	s.put(0, "Letra S/Show.part3.tar.enc", "cut short")
	refused("a part that can't be read", s.peek(show), s.editOpts(), "can't be changed without seeing all of it: Show.part3.tar.enc was left out")
}

// A list of a version that isn't known yet isn't taken for nothing.
func TestChangesOfANewerVersion(t *testing.T) {
	s := newAccounts(t, 1)
	show := s.at(0, showRel)
	s.upload(map[string]string{"ep1.mkv": "one", "ep2.mkv": "two"}, archive.IfExistsAdd)
	s.put(0, "Letra S/Show.part2.tar.enc", string(archive.ListFile(t, "ANICLI-CHG-V9:x", partsPass)))
	idx := s.peek(show)
	if len(idx.Warnings) != 1 || !strings.Contains(idx.Warnings[0], "Show.part2.tar.enc: it has changes that this version of aniCLI can't read") || idx.TotalFiles != 2 {
		t.Errorf("warns %q", idx.Warnings)
	}
	if _, err := archive.EditContainer(t.Context(), idx, archive.Edit{Delete: []string{"*ep1*"}}, s.editOpts()); err == nil {
		t.Error("changed what it doesn't understand")
	}
	if _, err := s.join(t.Context(), show, nil); err == nil || !strings.Contains(err.Error(), "can't read") {
		t.Errorf("joined it: %v", err)
	}
}

// The list goes where there is room, and on Google Drive leaves nothing in the
// trash.
func TestWhereAListGoes(t *testing.T) {
	s := newAccounts(t, 2)
	show := s.at(0, showRel)
	s.upload(map[string]string{"ep1.mkv": "one", "ep2.mkv": "two"}, archive.IfExistsAdd)
	s.opts.RcloneBin = fakeRclone(t, `case "$all" in about*account1*) echo '{"free": -10, "total": 1000, "used": 1010}'; exit;; esac`)
	s.edit(show, archive.Edit{Delete: []string{"*ep1*"}})
	s.want("1:"+showRel, "2:Letra S/Show.part2.tar.enc")
	s.opts.RcloneBin = fakeRclone(t, `[ "$1" = about ] && { echo '{"free": 0, "total": 1000}'; exit; }`)
	if _, err := archive.EditContainer(t.Context(), s.peek(show), archive.Edit{Undo: true}, s.editOpts()); err != nil {
		t.Errorf("undoing the only change takes no room: %v", err)
	}
	s.want("1:" + showRel)
	if _, err := archive.EditContainer(t.Context(), s.peek(show), archive.Edit{Delete: []string{"*ep1*"}}, s.editOpts()); err == nil || !strings.Contains(err.Error(), "it doesn't fit on account2:") && !strings.Contains(err.Error(), "it doesn't fit on account1:") {
		t.Errorf("sent where there is no room: %v", err)
	}

	d, flags := drivetest.Serve(t)
	s.remotes, s.opts.RcloneBin, s.opts.RcloneFlags = []string{drivetest.Remote + "Anime"}, "", flags
	archive.SetBackupRemotes(s.remotes)
	raw, _ := os.ReadFile(s.onDisk(0, showRel))
	d.Put("Anime/"+showRel, raw, time.Now())
	on := func() *archive.ArchiveIndex {
		idx, err := archive.Peek(t.Context(), s.remotes[0]+"/"+showRel, archive.PeekOptions{Password: partsPass, RcloneFlags: flags})
		if err != nil {
			t.Fatal(err)
		}
		return idx
	}
	for _, e := range []archive.Edit{{Move: to("Show/ep1.mkv", "Show/x.mkv")}, {Delete: []string{"Show/ep2.mkv"}}} {
		if _, err := archive.EditContainer(t.Context(), on(), e, s.editOpts()); err != nil {
			t.Fatal(err)
		}
	}
	if there, trash := d.Paths(false), d.Paths(true); len(there) != 2 || len(trash) != 0 {
		t.Errorf("Google has %q, and %q in the trash", there, trash)
	}
	if e := on().Entries; len(e) != 1 || e[0].Path != "Show/x.mkv" {
		t.Errorf("has %+v", e)
	}
}

// Changes hold for a container that is renamed or on another remote by then, and
// are read as those of all its copies.
func TestChangesOfARenamedContainer(t *testing.T) {
	s := newAccounts(t, 1)
	s.upload(map[string]string{"ep1.mkv": "one", "ep2.mkv": "two"}, archive.IfExistsAdd)
	s.edit(s.at(0, showRel), archive.Edit{Delete: []string{"*ep1*"}, Move: to("Show/ep2.mkv", "Show/x.mkv")})
	other := s.at(0, "Letra O/Other.tar.enc")
	if err := archive.RenameRemote(t.Context(), s.at(0, showRel), other, "", nil); err != nil {
		t.Fatal(err)
	}
	s.want("1:Letra O/Other.part2.tar.enc", "1:Letra O/Other.tar.enc")
	if got := s.restored(other); !sameTree(got, map[string]string{"x.mkv": "two"}) {
		t.Errorf("restored %q", got)
	}
}

// Who reads a file while it is moved and the container joined goes on with it.
func TestReadingWhatIsMoved(t *testing.T) {
	archive.JoinsRetryAtOnce(t)
	s := newAccounts(t, 1)
	show, long := s.at(0, showRel), string(makePattern(3<<20, 7))
	s.upload(map[string]string{"ep1.mkv": long, "ep2.mkv": "two"}, archive.IfExistsAdd)
	pb, err := archive.OpenPlayback(t.Context(), show, archive.PlaybackOptions{Password: partsPass})
	if err != nil {
		t.Fatal(err)
	}
	defer pb.Close()
	e := pb.Entries("Show/ep1.mkv")[0]
	s.edit(show, archive.Edit{Move: to("Show/ep1.mkv", "Show/S1/")})
	s.mustJoin(show, nil)
	r, err := pb.OpenEntryAt(t.Context(), e, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got := make([]byte, 100)
	if _, err := r.Read(got); err != nil || !strings.HasPrefix(long[1<<20:], string(got[:10])) {
		t.Errorf("read %q, %v", got[:10], err)
	}
}

// What was chosen before it was moved goes to the destination that it was chosen
// with, as if it were still there.
func TestDestinationOfWhatWasMoved(t *testing.T) {
	s := newAccounts(t, 1)
	show := s.at(0, showRel)
	s.upload(map[string]string{"S1/ep1.mkv": "one", "S1/ep2.mkv": "two", "S2/ep3.mkv": "three"}, archive.IfExistsAdd)
	s.edit(show, archive.Edit{Move: to("Show/S1", "Show/Season 1", "Show/S2", "Show/Season 2")})
	targets := []string{
		paths.FormatRemotePartialTarget(show, "Show/S1") + " => A/B",
		paths.FormatRemotePartialTarget(show, "Show/Season 2/ep3.mkv") + " => A/C",
	}
	out := t.TempDir()
	if err := archive.DownloadMixed(t.Context(), nil, targets, archive.MixedDownloadOptions{DestDir: out, RemotePassword: partsPass, Threads: 2, Concurrency: 1}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"A/B/ep1.mkv": "one", "A/B/ep2.mkv": "two", "A/C/ep3.mkv": "three"} {
		if got, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(name))); string(got) != want {
			t.Errorf("%s has %q, %v", name, got, err)
		}
	}
	res, err := archive.StreamMixed(t.Context(), nil, targets, archive.MixedStreamOptions{SourcePassword: partsPass,
		StreamOptions: transfer.StreamOptions{RemoteDir: ":local:" + t.TempDir(), Password: partsPass}})
	if err != nil {
		t.Fatal(err)
	}
	idx, err := archive.Peek(t.Context(), res.RemoteTarget, archive.PeekOptions{Password: partsPass})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range idx.Entries {
		if !e.IsDir {
			got = append(got, e.Path)
		}
	}
	slices.Sort(got)
	if want := []string{"A/B/ep1.mkv", "A/B/ep2.mkv", "A/C/ep3.mkv"}; !slices.Equal(got, want) {
		t.Errorf("sent %q, want %q", got, want)
	}
}

// The second copy takes the changes over, and doesn't take what was moved or
// deleted since for something that only it has.
func TestSecondCopyOfChanges(t *testing.T) {
	onBoth(t, 1, func(t *testing.T, s *secondTest) {
		show := s.at(0, showRel)
		s.upload(map[string]string{"ep1.mkv": "one", "ep2.mkv": "two", "ep3.mkv": "three"}, archive.IfExistsAdd)
		s.edit(show, archive.Edit{Move: to("Show/ep1.mkv", "Show/x.mkv")})
		s.mustCopy()
		s.has(showRel, "Letra S/Show.part2.tar.enc")
		s.edit(show, archive.Edit{Delete: []string{"Show/ep2.mkv"}, Move: to("Show/x.mkv", "Show/y.mkv")})
		s.mustCopy()
		s.has(showRel, "Letra S/Show.part3.tar.enc")

		s.edit(show, archive.Edit{Move: to("Show/y.mkv", "Show/z.mkv")})
		s.mustJoin(show, nil)
		s.mustCopy()
		s.has(showRel)
	})
}
