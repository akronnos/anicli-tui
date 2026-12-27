package archive_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/transfer"
)

func (s spread) find(targets ...string) []archive.Found {
	s.t.Helper()
	return archive.FindDeletions(context.Background(), targets, archive.DeleteOptions{RcloneBin: s.opts.RcloneBin})
}

// remove finds targets and deletes them, and returns how it went.
func (s spread) remove(opts archive.DeleteOptions, targets ...string) (errs []error) {
	s.t.Helper()
	opts.RcloneBin = s.opts.RcloneBin
	ds := s.find(targets...)
	errs = make([]error, len(ds))
	archive.DeleteRemote(context.Background(), ds, opts, func(i int, err error) { errs[i] = err })
	return errs
}

// calls makes s use an rclone that notes what it is called with, after script
// had a chance to answer.
func (s *spread) calls(script string) func() []string {
	log := filepath.Join(s.t.TempDir(), "calls")
	s.opts.RcloneBin = fakeRclone(s.t, `case "$1" in deletefile|purge|copyto|moveto|rmdirs) echo "$all" >> '`+log+`';; esac`+"\n"+script)
	return func() []string {
		raw, _ := os.ReadFile(log)
		return strings.Split(strings.TrimSpace(string(raw)), "\n")
	}
}

func (s spread) at(i int, rel string) string { return s.remotes[i] + "/" + rel }

func TestDeleteContainer(t *testing.T) {
	s := newSpread(t, 2)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	s.on(1).upload(map[string]string{"ep2.mkv": "two"}, archive.IfExistsAdd)
	s.upload(map[string]string{"ep3.mkv": "three"}, archive.IfExistsAdd)
	s.want("1:Letra S/Show.tar.enc", "2:Letra S/Show.part2.tar.enc", "2:Letra S/Show.part3.tar.enc")
	other := filepath.Join(s.dirs[0], "Letra S", "Showa.tar.enc")
	if err := os.WriteFile(other, []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}

	show := s.at(0, "Letra S/Show.tar.enc")
	d := s.find(show)[0]
	if d.Err != nil || len(d.Files()) != 3 || d.Size() != d.Entry.TotalSize() {
		t.Fatalf("found %+v", d)
	}
	log := s.calls("")
	if errs := s.remove(archive.DeleteOptions{RcloneFlags: []string{"--drive-use-trash=false"}}, show); errs[0] != nil {
		t.Fatal(errs[0])
	}
	s.want("1:Letra S/Showa.tar.enc")
	// The container is the last to go, and goes to the trash whatever the
	// user's flags say.
	calls := log()
	if len(calls) != 3 || !strings.Contains(calls[2], "/Show.tar.enc ") {
		t.Errorf("calls: %q", calls)
	}
	for _, c := range calls {
		if !strings.HasSuffix(c, "--drive-use-trash=true") {
			t.Errorf("not to the trash: %s", c)
		}
	}
	if errs := s.remove(archive.DeleteOptions{Forever: true}, s.at(0, "Letra S/Showa.tar.enc")); errs[0] != nil {
		t.Fatal(errs[0])
	}
	if c := log(); !strings.HasSuffix(c[len(c)-1], "--drive-use-trash=false") {
		t.Errorf("not for good: %s", c[len(c)-1])
	}
	s.want()
	if err := s.find(show)[0].Err; err == nil || !strings.Contains(err.Error(), "isn't there any more") {
		t.Errorf("what is gone: %v", err)
	}
}

// If a part can't be deleted, what is left has to open.
func TestDeleteThatFailsHalfWay(t *testing.T) {
	s := newSpread(t, 1)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	s.upload(map[string]string{"ep2.mkv": "two"}, archive.IfExistsAdd)
	other := s.at(0, "Letra S/Other.tar.enc")
	if err := os.WriteFile(filepath.Join(s.dirs[0], "Letra S", "Other.tar.enc"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.calls(`case "$all" in deletefile*part2*) printf '2026/12/22 09:10:11 ERROR : Attempt 1/3 failed\n2026/12/22 09:10:11 NOTICE: Failed to deletefile: no permission\n' >&2; exit 1;; esac`)
	errs := s.remove(archive.DeleteOptions{}, s.at(0, "Letra S/Show.tar.enc"), other)
	if errs[0] == nil || !strings.Contains(errs[0].Error(), "(no permission); a part of it may have been deleted") || strings.Contains(errs[0].Error(), "Attempt") || strings.Contains(errs[0].Error(), "Failed") {
		t.Errorf("err = %v", errs[0])
	}
	if errs[1] != nil {
		t.Errorf("the other one: %v", errs[1])
	}
	s.want("1:Letra S/Show.part2.tar.enc", "1:Letra S/Show.tar.enc")
	if got := s.restored(s.at(0, "Letra S/Show.tar.enc")); len(got) != 2 {
		t.Errorf("restored %q", got)
	}
}

// Only what the user was shown goes.
func TestDeleteWhatChanged(t *testing.T) {
	s := newSpread(t, 2)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	ds := s.find(s.at(0, "Letra S/Show.tar.enc"), s.at(0, "Letra S"))
	s.on(1).upload(map[string]string{"ep2.mkv": "two"}, archive.IfExistsAdd) // meanwhile, from the phone
	heard := 0
	archive.DeleteRemote(context.Background(), ds, archive.DeleteOptions{}, func(i int, err error) {
		heard++
		if !errors.Is(err, archive.ErrChanged) {
			t.Errorf("%s: %v", ds[i].Entry.Name, err)
		}
	})
	if heard != 2 {
		t.Errorf("heard of %d", heard)
	}
	s.want("1:Letra S/Show.tar.enc", "2:Letra S/Show.part2.tar.enc")
}

func TestDeleteWhileUploading(t *testing.T) {
	s := newSpread(t, 2)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	unlock, free := archive.TryLockContainer(s.at(0, "Letra S/Show.tar.enc"))
	if !free {
		t.Fatal("locked already")
	}
	for _, target := range []string{s.at(0, "Letra S/Show.tar.enc"), s.at(0, "Letra S")} {
		if err := s.remove(archive.DeleteOptions{}, target)[0]; err == nil || !strings.Contains(err.Error(), "being sent") {
			t.Errorf("%s: %v", target, err)
		}
	}
	s.want("1:Letra S/Show.tar.enc")
	unlock()
	if err := s.remove(archive.DeleteOptions{}, s.at(0, "Letra S/Show.tar.enc"))[0]; err != nil {
		t.Error(err)
	}
	s.want()

	// An early version put containers outside the folder of their letter.
	if err := os.WriteFile(filepath.Join(s.dirs[1], "Show.tar.enc"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	unlock, _ = archive.TryLockContainer(s.at(0, "Letra S/Show.tar.enc"))
	defer unlock()
	if err := s.remove(archive.DeleteOptions{}, s.at(1, "Show.tar.enc"))[0]; err == nil {
		t.Error("deleted while something was sent to it")
	}
}

func TestDeleteFolder(t *testing.T) {
	s := newSpread(t, 2)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	s.on(1).upload(map[string]string{"ep2.mkv": "two"}, archive.IfExistsAdd)
	for i, rel := range []string{"Letra S/Loose/video.mkv", "Letra S/note.txt"} { // the browser doesn't show these
		p := filepath.Join(s.dirs[i], filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(strings.Repeat("v", 100)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d := s.find(s.at(1, "Letra S"))[0] // whichever remote it is asked of
	if d.Err != nil || len(d.Files()) != 4 || len(d.Containers()) != 1 || !slices.Equal(d.Folders(), []string{s.at(0, "Letra S"), s.at(1, "Letra S")}) {
		t.Fatalf("found %+v", d)
	}
	if err := s.remove(archive.DeleteOptions{}, s.at(1, "Letra S"))[0]; err != nil {
		t.Fatal(err)
	}
	s.want()
	for i := range s.dirs {
		if _, err := os.Stat(filepath.Join(s.dirs[i], "Letra S")); !os.IsNotExist(err) {
			t.Errorf("the folder is still on %d", i+1)
		}
	}
	if err := os.Mkdir(filepath.Join(s.dirs[0], "Letra V"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.remove(archive.DeleteOptions{}, s.at(0, "Letra V"))[0]; err != nil {
		t.Errorf("an empty folder: %v", err)
	}
}

// The folder of the backup, one that has it inside, or what the program
// keeps on a remote must not go by mistake.
func TestDeleteProtects(t *testing.T) {
	s := newSpread(t, 2)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	sync := filepath.Join(s.dirs[0], "Letra Z", "sync")
	if err := os.MkdirAll(sync, 0o755); err != nil {
		t.Fatal(err)
	}
	above := filepath.Dir(s.dirs[0])
	for _, target := range []string{":local:" + s.dirs[0], ":local:" + above, ":local:" + filepath.Dir(above), s.at(0, "Letra Z")} {
		opts := archive.DeleteOptions{Keep: []string{"", ":local:" + sync + "/"}}
		for _, d := range archive.FindDeletions(context.Background(), []string{target}, opts) {
			if d.Err == nil {
				t.Errorf("%s can be deleted", target)
			}
			d.Err = nil // whoever asks
			archive.DeleteRemote(context.Background(), []archive.Found{d}, opts, func(_ int, err error) {
				if err == nil {
					t.Errorf("%s was deleted", target)
				}
			})
		}
	}
	s.want("1:Letra S/Show.tar.enc")
	if _, err := os.Stat(sync); err != nil {
		t.Error(err)
	}
}

// Parts may be on a remote that doesn't answer.
func TestDeleteWithoutAllRemotes(t *testing.T) {
	s := newSpread(t, 2)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	ds := s.find(s.at(0, "Letra S/Show.tar.enc"))
	s.opts.RcloneBin = fakeRclone(t, `case "$all" in *account2*) echo "token expired" >&2; exit 1;; esac`)
	archive.DeleteRemote(context.Background(), ds, archive.DeleteOptions{RcloneBin: s.opts.RcloneBin}, func(_ int, err error) {
		if err == nil || !strings.Contains(err.Error(), "token expired") {
			t.Errorf("err = %v", err)
		}
	})
	if err := s.find(s.at(0, "Letra S/Show.tar.enc"))[0].Err; err == nil {
		t.Error("offered for deletion")
	}
	s.want("1:Letra S/Show.tar.enc")
}

func TestHasTrash(t *testing.T) {
	s := newSpread(t, 1)
	conf := filepath.Join(t.TempDir(), "rclone.conf")
	if err := os.WriteFile(conf, []byte("[gd]\ntype = drive\n[enc]\ntype = crypt\nremote = gd:x\n[ap]\ntype = alias\nremote = enc:y\n[disc]\ntype = local\n[eco]\ntype = alias\nremote = eco:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for target, want := range map[string]bool{
		"gd:Animes/X.tar.enc": true, "enc:a": true, "ap:": true, ":drive,scope=drive:x": true, "gd,chunk_size=8M:x": true,
		"gd,use_trash=false:x": false, "disk:/x": false, "nothing:x": false, "eco:x": false, ":local:/x": false, "/x": false, s.at(0, "x"): false,
	} {
		for range 2 { // the second time it knows
			if got := archive.HasTrash(context.Background(), target, "", []string{"--config", conf}); got != want {
				t.Errorf("HasTrash(%s) = %v", target, got)
			}
		}
	}
}

// A remote over its limit says so with a negative number, which isn't the
// same as not saying.
func TestRemoteOverItsLimit(t *testing.T) {
	s := newSpread(t, 2)
	s.opts.RcloneBin = fakeRclone(t, `case "$all" in
about*account1*) echo '{"total": 1000, "used": 5000, "trashed": 700, "free": -4000}'; exit;;
about*account2*) echo '{"free": 2147483648}'; exit;;
esac`)
	got, err := archive.RemoteSpace(context.Background(), ":local:"+s.dirs[0], s.opts.RcloneBin, nil)
	if want := (archive.Space{Free: 0, Total: 1000, Used: 5000, Trashed: 700}); err != nil || got != want {
		t.Errorf("space = %+v, %v; want %+v", got, err, want)
	}
	if got, _ = archive.RemoteSpace(context.Background(), ":local:"+s.dirs[1], s.opts.RcloneBin, nil); got != (archive.Space{Free: 2 << 30, Total: -1, Used: -1, Trashed: -1}) {
		t.Errorf("space = %+v", got)
	}
	for _, reencode := range []bool{false, true} { // nothing fits, so there is no use in encoding first
		s.opts.Reencode = transfer.ReencodeOptions{Enabled: reencode}
		if _, err := s.try(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("choose another remote for this upload: :local:%s", s.dirs[1])) {
			t.Errorf("reencode %v: %v", reencode, err)
		} else if !strings.Contains(err.Error(), "over its limit") {
			t.Errorf("reencode %v: doesn't say why: %v", reencode, err)
		}
	}
	s.want()
}

func TestSpaceSays(t *testing.T) {
	for want, s := range map[string]archive.Space{
		"14.3 GiB free of 15.0 GiB":                                                             {Free: 14<<30 + 300<<20, Total: 15 << 30, Used: 700 << 20, Trashed: 110 << 20},
		"1.0 GiB free of 15.0 GiB · 3.0 GiB in the trash":                                       {Free: 1 << 30, Total: 15 << 30, Used: 14 << 30, Trashed: 3 << 30},
		"over its limit, takes no uploads: 1.7 TiB in use of 15.0 GiB · 620.0 GiB in the trash": {Total: 15 << 30, Used: 1741 << 30, Trashed: 620 << 30},
		"2.0 GiB free":         {Free: 2 << 30, Total: -1, Used: -1, Trashed: -1},
		"unknown free space":   {Free: -1, Total: 15 << 30, Used: -1, Trashed: -1},
		"0 B free of 15.0 GiB": {Total: 15 << 30, Used: 15 << 30, Trashed: 0},
	} {
		if got := s.String(); got != want {
			t.Errorf("%+v says %q, want %q", s, got, want)
		}
	}
}
