package archive_test

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/transfer"
)

// upgrade sends files in place of older, paths that the container shows now.
func (s spread) upgrade(files map[string]string, older ...string) (transfer.StreamResult, transfer.Snapshot) {
	s.t.Helper()
	var old []crypto.TarEntryMeta
	for _, e := range s.peek(s.at(0, showRel)).Entries {
		if slices.Contains(older, e.Path) {
			old = append(old, e)
		}
	}
	s.opts.Tracker = transfer.NewTracker("t", nil)
	res, err := archive.Upgrade(s.t.Context(), nil, planOf(s.t, files), s.opts, old)
	if err != nil {
		s.t.Fatal(err)
	}
	return res, s.opts.Tracker.Snapshot()
}

// What is new takes the place of just its older version, and that can be undone.
func TestUpgrade(t *testing.T) {
	s := newAccounts(t, 1)
	show := s.at(0, showRel)
	s.upload(map[string]string{
		"S1 [Old]/ep1.mkv": "old one", "S1 [Old]/ep2.mkv": "old two", "S1 [Old]/cover.jpg": "S1", "S2/ep1.mkv": "another season",
		"Film/old.mkv": "film", "Film/NCOP.mkv": "opening", "cover.jpg": "cover", "OST/1.mp3": "music",
	}, archive.IfExistsAdd)
	before := s.restored(show)

	res, snap := s.upgrade(map[string]string{"S1 [New]/ep1.mkv": "new one", "S1 [New]/ep2.mkv": "new two", "Film/new.mkv": "the film", "cover.jpg": "cover"},
		"Show/S1 [Old]/ep1.mkv", "Show/S1 [Old]/ep2.mkv", "Show/Film/old.mkv")
	if res.FilesCount != 3 || res.TakenOut != 3 || res.Unused != int64(len("old one"+"old two"+"film"+"S1")) || res.AddedTo != show || res.Skipped {
		t.Errorf("result %+v", res)
	}
	if want := "3 file(s) added to Show.tar.enc; 1 already there; 3 older version(s) taken out, and joining it frees 20 B"; snap.Message != want || len(snap.Warnings) > 0 {
		t.Errorf("said %q, %q", snap.Message, snap.Warnings)
	}
	// The folder that only had a cover left goes too; the opening stays.
	after := map[string]string{
		"S1 [New]/ep1.mkv": "new one", "S1 [New]/ep2.mkv": "new two", "S2/ep1.mkv": "another season",
		"Film/new.mkv": "the film", "Film/NCOP.mkv": "opening", "cover.jpg": "cover", "OST/1.mp3": "music",
	}
	if got := s.restored(show); !sameTree(got, after) {
		t.Errorf("restored %q", got)
	}
	if slices.ContainsFunc(s.peek(show).Entries, func(e crypto.TarEntryMeta) bool { return strings.Contains(e.Path, "[Old]") }) {
		t.Error("an empty folder is left")
	}

	// Undone, both are there.
	s.edit(show, archive.Edit{Undo: true})
	for p, data := range after {
		before["Show/"+p] = data
	}
	if got := s.restored(show); !maps.Equal(got, before) {
		t.Errorf("undone, restored %q", got)
	}

	// Done again it sends nothing, and takes them out.
	files := map[string]string{"S1 [New]/ep1.mkv": "new one", "S1 [New]/ep2.mkv": "new two", "Film/new.mkv": "the film"}
	res, snap = s.upgrade(files, "Show/S1 [Old]/ep1.mkv", "Show/S1 [Old]/ep2.mkv", "Show/Film/old.mkv")
	if !res.Skipped || res.TakenOut != 3 || snap.Message != "Nothing to send: Show.tar.enc already has the 3 file(s); 3 older version(s) taken out, and joining it frees 20 B" {
		t.Errorf("again: %+v, %q", res, snap.Message)
	}
	if got := s.restored(show); !sameTree(got, after) {
		t.Errorf("again, restored %q", got)
	}
	s.mustJoin(show, nil)
	s.want("1:" + showRel)
	if got := s.restored(show); !sameTree(got, after) {
		t.Errorf("joined, restored %q", got)
	}
}

// What has the path of the older version hides it: nothing has to be deleted,
// and above all not the new one.
func TestUpgradeUnderTheSameName(t *testing.T) {
	s := newAccounts(t, 1)
	show := s.at(0, showRel)
	s.upload(map[string]string{"ep1.mkv": "old one", "ep2.mkv": "two"}, archive.IfExistsAdd)
	res, _ := s.upgrade(map[string]string{"EP1.mkv": "a new one"}, "Show/ep1.mkv")
	if res.FilesCount != 1 || res.TakenOut != 0 {
		t.Errorf("result %+v", res)
	}
	if got := s.restored(show); !sameTree(got, map[string]string{"EP1.mkv": "a new one", "ep2.mkv": "two"}) {
		t.Errorf("restored %q", got)
	}
	// The very same file isn't sent, and stays.
	if res, _ = s.upgrade(map[string]string{"ep2.mkv": "two"}, "Show/ep2.mkv"); !res.Skipped || res.TakenOut != 0 {
		t.Errorf("result %+v", res)
	}
	if got := s.restored(show); len(got) != 2 {
		t.Errorf("restored %q", got)
	}
}

// What isn't as it was when it was chosen isn't touched, and what can't be done
// is told: both versions are there then.
func TestUpgradeThatLeavesTheOld(t *testing.T) {
	s := newAccounts(t, 1)
	show := s.at(0, showRel)
	s.upload(map[string]string{"ep1.mkv": "old one", "ep2.mkv": "two"}, archive.IfExistsAdd)
	older := s.peek(show).Entries
	s.upload(map[string]string{"ep1.mkv": "from another device"}, archive.IfExistsAdd)
	s.opts.Tracker = transfer.NewTracker("t", nil)
	res, err := archive.Upgrade(t.Context(), nil, planOf(t, map[string]string{"new.mkv": "new"}), s.opts, older[:1])
	if err != nil || res.TakenOut != 0 {
		t.Errorf("%q: %+v, %v", older[0].Path, res, err)
	}

	if err := os.WriteFile(s.onDisk(0, "Letra S/Show.part9.tar.enc"), []byte("cut"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, snap := s.upgrade(map[string]string{"newer.mkv": "newer"}, "Show/ep2.mkv")
	if res.FilesCount != 1 || res.TakenOut != 0 || snap.Stage != transfer.StageDone {
		t.Errorf("result %+v, %v", res, snap.Stage)
	}
	if !slices.ContainsFunc(snap.Warnings, func(w string) bool {
		return strings.HasPrefix(w, "The older versions are still in the container, next to the new ones: Show.tar.enc can't be changed without seeing all of it")
	}) {
		t.Errorf("warned %q", snap.Warnings)
	}
	if got := s.restored(show); !sameTree(got, map[string]string{"ep1.mkv": "from another device", "ep2.mkv": "two", "new.mkv": "new", "newer.mkv": "newer"}) {
		t.Errorf("restored %q", got)
	}
}

func TestParseIfExists(t *testing.T) {
	for _, c := range []struct {
		in    string
		merge bool
		want  archive.IfExists
		err   string
	}{
		{"", false, archive.IfExistsAdd, ""},
		{"", true, archive.IfExistsUpgrade, ""},
		{"replace", false, archive.IfExistsReplace, ""},
		{"add", true, archive.IfExistsAdd, ""},
		{"upgrade", true, archive.IfExistsUpgrade, ""},
		{"upgrade", false, "", "upgrade is only for merges (mux stream)"},
		{"x", false, "", `"x" isn't add, replace or skip`},
		{"x", true, "", `"x" isn't upgrade, add, replace or skip`},
	} {
		got, err := archive.ParseIfExists(c.in, c.merge)
		if got != c.want || (err == nil) != (c.err == "") || err != nil && err.Error() != c.err {
			t.Errorf("%q (%v): %q, %v", c.in, c.merge, got, err)
		}
	}
}
