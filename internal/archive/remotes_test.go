package archive_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/transfer"
)

// spread is a backup on several remotes, each a local folder.
type spread struct {
	t       *testing.T
	dirs    []string // on disk
	remotes []string
	opts    transfer.StreamOptions
}

func newSpread(t *testing.T, n int) spread {
	t.Helper()
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	s := spread{t: t}
	for i := range n {
		dir := filepath.Join(t.TempDir(), fmt.Sprintf("account%d", i+1))
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		s.dirs, s.remotes = append(s.dirs, dir), append(s.remotes, ":local:"+dir)
	}
	archive.SetBackupRemotes(s.remotes)
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	s.opts = transfer.StreamOptions{RemoteDir: s.remotes[0], Password: partsPass, DriveChunkSize: "8M"}
	return s
}

// newAccounts is newSpread with a remote of rclone for each folder, as
// different accounts have: account1:, account2: and so on.
func newAccounts(t *testing.T, n int) spread {
	t.Helper()
	s := newSpread(t, n)
	conf := ""
	for i, dir := range s.dirs {
		conf += fmt.Sprintf("[account%d]\ntype = alias\nremote = %s\n", i+1, filepath.Dir(dir))
		s.remotes[i] = fmt.Sprintf("account%d:%s", i+1, filepath.Base(dir))
	}
	useConfig(t, conf)
	archive.SetBackupRemotes(nil)
	archive.SetBackupRemotes(s.remotes)
	s.opts.RemoteDir = s.remotes[0]
	return s
}

// rename gives the remotes of s, which are whole folders then, other names,
// with conf after them in the configuration.
func (s spread) rename(conf string, names ...string) {
	s.t.Helper()
	for i, name := range names {
		conf = fmt.Sprintf("[%s]\ntype = alias\nremote = %s\n", name, s.dirs[i]) + conf
		s.remotes[i] = name + ":"
	}
	useConfig(s.t, conf)
	archive.SetBackupRemotes(nil)
	archive.SetBackupRemotes(s.remotes)
}

// useConfig has rclone use conf as its configuration.
func useConfig(t *testing.T, conf string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "rclone.conf")
	if err := os.WriteFile(p, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RCLONE_CONFIG", p)
}

// put writes a file on remote i.
func (s spread) put(i int, rel, data string) {
	s.t.Helper()
	p := filepath.Join(s.dirs[i], filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

// on is s with uploads that are sent to remote i.
func (s spread) on(i int) spread {
	s.opts.RemoteDir, s.opts.RemoteChosen = s.remotes[i], true
	return s
}

func (s spread) try(files map[string]string, ifExists archive.IfExists) (transfer.StreamResult, error) {
	s.t.Helper()
	return archive.Upload(context.Background(), nil, planOf(s.t, files), s.opts, ifExists)
}

func (s spread) upload(files map[string]string, ifExists archive.IfExists) transfer.StreamResult {
	s.t.Helper()
	res, err := s.try(files, ifExists)
	if err != nil {
		s.t.Fatal(err)
	}
	return res
}

// want checks which files each remote has.
func (s spread) want(files ...string) {
	s.t.Helper()
	var got []string
	for i, dir := range s.dirs {
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
			if !d.IsDir() {
				rel, _ := filepath.Rel(dir, p)
				got = append(got, fmt.Sprintf("%d:%s", i+1, filepath.ToSlash(rel)))
			}
			return nil
		})
	}
	if !slices.Equal(got, files) {
		s.t.Errorf("remotes have %q, want %q", got, files)
	}
}

// restored is what comes out of the container at target.
func (s spread) restored(target string) map[string]string {
	s.t.Helper()
	dest := s.t.TempDir()
	if _, err := archive.Restore(context.Background(), target, archive.RestoreOptions{DestDir: dest, Password: partsPass, RcloneBin: s.opts.RcloneBin}); err != nil {
		s.t.Fatal(err)
	}
	return readTree(s.t, dest)
}

func (s spread) list(rel string) []archive.RemoteEntry {
	s.t.Helper()
	entries, err := archive.ListRemote(context.Background(), archive.ListOptions{RemoteDir: s.opts.RemoteDir + rel, RcloneBin: s.opts.RcloneBin})
	if err != nil {
		s.t.Fatal(err)
	}
	return entries
}

func TestUploadsGoToTheRemoteThatHasTheAnime(t *testing.T) {
	s := newSpread(t, 2)
	s.on(1).upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	s.want("2:Letra S/Show.tar.enc")

	// Without a choice it goes where the anime is, not to the default remote.
	res := s.upload(map[string]string{"ep1.mkv": "one", "ep2.mkv": "two"}, archive.IfExistsAdd)
	if res.FilesCount != 1 || res.FilesPresent != 1 {
		t.Errorf("upload = %+v", res)
	}
	s.want("2:Letra S/Show.part2.tar.enc", "2:Letra S/Show.tar.enc")

	// A choice is kept, and only what no remote has is sent.
	res = s.on(0).upload(map[string]string{"ep2.mkv": "two", "ep3.mkv": "three"}, archive.IfExistsAdd)
	if res.FilesCount != 1 || res.FilesPresent != 1 {
		t.Errorf("upload = %+v", res)
	}
	s.want("1:Letra S/Show.part3.tar.enc", "2:Letra S/Show.part2.tar.enc", "2:Letra S/Show.tar.enc")

	// From then on that is where files were last added.
	s.upload(map[string]string{"ep4.mkv": "four"}, archive.IfExistsAdd)
	s.want("1:Letra S/Show.part3.tar.enc", "1:Letra S/Show.part4.tar.enc", "2:Letra S/Show.part2.tar.enc", "2:Letra S/Show.tar.enc")

	all := map[string]string{"ep1.mkv": "one", "ep2.mkv": "two", "ep3.mkv": "three", "ep4.mkv": "four"}
	if got := s.restored(":local:" + s.dirs[1] + "/Letra S/Show.tar.enc"); !sameTree(got, all) {
		t.Errorf("restored %q", got)
	}
	entries := s.list("/Letra S")
	if len(entries) != 1 || len(entries[0].Parts) != 3 || !slices.Equal(entries[0].Remotes(), []string{":local:" + s.dirs[1], ":local:" + s.dirs[0]}) {
		t.Errorf("listed %+v", entries)
	}
	if got := archive.ResolveRemoteArchiveTarget(context.Background(), s.opts.RemoteDir, "Show.tar.enc", "", nil); got != ":local:"+s.dirs[1]+"/Letra S/Show.tar.enc" {
		t.Errorf("the name is found in %s", got)
	}
	if got := archive.ResolveRemoteArchiveTarget(context.Background(), s.opts.RemoteDir, "Letra S/Show.tar.enc", "", nil); got != ":local:"+s.dirs[1]+"/Letra S/Show.tar.enc" {
		t.Errorf("the path is found in %s", got)
	}

	if res := s.upload(all, archive.IfExistsAdd); !res.Skipped {
		t.Errorf("sent again: %+v", res)
	}
	if res := s.upload(all, archive.IfExistsSkip); !res.Skipped {
		t.Errorf("not skipped: %+v", res)
	}

	// Replacing leaves one container, wherever the parts were.
	s.on(0).upload(map[string]string{"ep9.mkv": "nine"}, archive.IfExistsReplace)
	s.want("1:Letra S/Show.tar.enc")
	if got := s.restored(":local:" + s.dirs[0] + "/Letra S/Show.tar.enc"); !sameTree(got, map[string]string{"ep9.mkv": "nine"}) {
		t.Errorf("restored %q", got)
	}
}

// The same container made twice, before the remotes were joined.
func TestTheSameContainerOnTwoRemotes(t *testing.T) {
	s := newSpread(t, 2)
	both := archive.BackupRemotes()
	archive.SetBackupRemotes(nil)
	s.upload(map[string]string{"ep1.mkv": "one", "ep2.mkv": "two"}, archive.IfExistsAdd)
	s.on(1).upload(map[string]string{"ep2.mkv": "two", "ep3.mkv": "three"}, archive.IfExistsAdd)
	s.want("1:Letra S/Show.tar.enc", "2:Letra S/Show.tar.enc")
	archive.SetBackupRemotes(both)

	for i := range s.dirs { // opened as either
		if got := s.restored(":local:" + s.dirs[i] + "/Letra S/Show.tar.enc"); !sameTree(got, map[string]string{"ep1.mkv": "one", "ep2.mkv": "two", "ep3.mkv": "three"}) {
			t.Errorf("restored %q", got)
		}
	}
	if e := s.list("/Letra S"); len(e) != 1 || len(e[0].Parts) != 1 {
		t.Errorf("listed %+v", e)
	}
	s.upload(map[string]string{"ep4.mkv": "four"}, archive.IfExistsAdd)
	s.want("1:Letra S/Show.tar.enc", "2:Letra S/Show.part2.tar.enc", "2:Letra S/Show.tar.enc")
}

func TestFoldersOfSeveralRemotesAreOne(t *testing.T) {
	s := newSpread(t, 3)
	for rel, dirs := range map[string][]int{"Letra A/one.mkv": {0}, "Letra A/two.mkv": {1}, "Letra B/three.mkv": {2}, "Letra A/sub/x.mkv": {1, 2}} {
		for _, i := range dirs {
			p := filepath.Join(s.dirs[i], filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	ls := func(dir string, opts archive.ListOptions) string {
		t.Helper()
		opts.RemoteDir, opts.IncludeAll = dir, true
		entries, err := archive.ListRemote(context.Background(), opts)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range entries {
			name := strings.TrimPrefix(e.RemotePath, ":local:")
			for i, d := range s.dirs {
				if rest, ok := strings.CutPrefix(name, d+"/"); ok {
					name = fmt.Sprintf("%d:%s", i+1, rest)
				}
			}
			out = append(out, name)
		}
		return strings.Join(out, " | ")
	}
	for _, c := range []struct{ got, want string }{
		{ls(":local:"+s.dirs[0], archive.ListOptions{}), "1:Letra A | 3:Letra B"},
		{ls(":local:"+s.dirs[0]+"/Letra A", archive.ListOptions{}), "2:Letra A/sub | 1:Letra A/one.mkv | 2:Letra A/two.mkv"},
		{ls(":local:"+s.dirs[2]+"/Letra A/", archive.ListOptions{}), "2:Letra A/sub | 1:Letra A/one.mkv | 2:Letra A/two.mkv"},
		{ls(":local:"+s.dirs[0]+"/Letra B", archive.ListOptions{}), "3:Letra B/three.mkv"}, // isn't on the first
		{ls(":local:"+s.dirs[1]+"/Letra A", archive.ListOptions{Alone: true}), "2:Letra A/sub | 2:Letra A/two.mkv"},
		{ls(":local:"+s.dirs[0], archive.ListOptions{Recursive: true}), "1:Letra A | 2:Letra A/sub | 3:Letra B | 1:Letra A/one.mkv | 2:Letra A/sub/x.mkv | 3:Letra A/sub/x.mkv | 2:Letra A/two.mkv | 3:Letra B/three.mkv"},
	} {
		if c.got != c.want {
			t.Errorf("got  %s\nwant %s", c.got, c.want)
		}
	}
	_, err := archive.ListRemote(context.Background(), archive.ListOptions{RemoteDir: ":local:" + s.dirs[0] + "/Letra Z"})
	if !archive.IsRemoteNotFound(err) {
		t.Errorf("a folder that is nowhere: %v", err)
	}
	// Through the listing daemon it is the same.
	archive.EnableRemoteListDaemon(true)
	defer archive.EnableRemoteListDaemon(false)
	if got := ls(":local:"+s.dirs[0]+"/Letra B", archive.ListOptions{}); got != "3:Letra B/three.mkv" {
		t.Errorf("daemon: %s", got)
	}
	if _, err := archive.ListRemote(context.Background(), archive.ListOptions{RemoteDir: ":local:" + s.dirs[0] + "/Letra Z"}); !archive.IsRemoteNotFound(err) {
		t.Errorf("daemon, a folder that is nowhere: %v", err)
	}
}

func TestRenameOnSeveralRemotes(t *testing.T) {
	s := newSpread(t, 2)
	ctx := context.Background()
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	s.on(1).upload(map[string]string{"ep2.mkv": "two"}, archive.IfExistsAdd)
	s.want("1:Letra S/Show.tar.enc", "2:Letra S/Show.part2.tar.enc")
	first := ":local:" + s.dirs[0]

	if err := archive.RenameRemote(ctx, first+"/Letra S/Show.tar.enc", first+"/Letra S/Other.tar.enc", "", nil); err != nil {
		t.Fatal(err)
	}
	s.want("1:Letra S/Other.tar.enc", "2:Letra S/Other.part2.tar.enc") // each stays on its remote

	if err := archive.RenameRemote(ctx, first+"/Letra S", first+"/Letra O", "", nil); err != nil {
		t.Fatal(err)
	}
	s.want("1:Letra O/Other.tar.enc", "2:Letra O/Other.part2.tar.enc")

	// Moving it to the other remote leaves the part that is there already.
	if err := archive.RenameRemote(ctx, first+"/Letra O/Other.tar.enc", ":local:"+s.dirs[1]+"/Letra O/Other.tar.enc", "", nil); err != nil {
		t.Fatal(err)
	}
	s.want("2:Letra O/Other.part2.tar.enc", "2:Letra O/Other.tar.enc")
	if got := s.restored(":local:" + s.dirs[1] + "/Letra O/Other.tar.enc"); len(got) != 2 {
		t.Errorf("restored %q", got)
	}
}

// fakeRclone runs rclone, but first a script that can answer in its place;
// $all has the arguments.
func fakeRclone(t *testing.T, script string) string {
	t.Helper()
	bin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone isn't available")
	}
	p := filepath.Join(t.TempDir(), "rclone")
	if err := os.WriteFile(p, []byte("#!/bin/sh\nall=\"$*\"\n"+script+"\nexec "+bin+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestUploadThatDoesntFit(t *testing.T) {
	s := newSpread(t, 3)
	s.opts.RcloneBin = fakeRclone(t, `case "$all" in
about*account1*) echo '{"free": 100, "total": 1000}'; exit;;
about*account2*) echo '{"free": 50}'; exit;;
about*account3*) echo '{"free": 2147483648}'; exit;;
esac`)
	big := map[string]string{"ep1.mkv": strings.Repeat("x", 5000)}
	_, err := s.try(big, archive.IfExistsAdd)
	if err == nil || !strings.Contains(err.Error(), s.dirs[0]) || !strings.Contains(err.Error(), s.dirs[2]) || strings.Contains(err.Error(), s.dirs[1]) {
		t.Fatalf("err = %v, want one that suggests the third remote", err)
	}
	s.want()
	s.on(2).upload(big, archive.IfExistsAdd)
	s.want("3:Letra S/Show.tar.enc")
	if _, err := s.on(1).try(map[string]string{"ep2.mkv": strings.Repeat("y", 60)}, archive.IfExistsAdd); err == nil {
		t.Error("a part that doesn't fit was sent")
	}
	s.upload(map[string]string{"ep1.mkv": strings.Repeat("x", 5000), "ep2.mkv": "y"}, archive.IfExistsAdd)
	s.want("3:Letra S/Show.part2.tar.enc", "3:Letra S/Show.tar.enc")
}

func TestRemoteThatDoesntAnswer(t *testing.T) {
	s := newSpread(t, 2)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	s.upload(map[string]string{"ep2.mkv": "two"}, archive.IfExistsAdd)
	s.opts.RcloneBin = fakeRclone(t, `case "$all" in *account2*) echo "token expired" >&2; exit 1;; esac`)

	entries, err := archive.ListRemote(context.Background(), archive.ListOptions{RemoteDir: s.opts.RemoteDir + "/Letra S", RcloneBin: s.opts.RcloneBin})
	var partial *archive.PartialError
	if !errors.As(err, &partial) || !slices.Equal(partial.Remotes, []string{":local:" + s.dirs[1]}) || len(entries) != 1 || len(entries[0].Parts) != 1 {
		t.Fatalf("listing = %+v, %v", entries, err)
	}
	if warning, err := archive.Partial(err); err != nil || !strings.Contains(warning, "token expired") {
		t.Errorf("warning %q, %v", warning, err)
	}
	// What the others have still opens, the parts they have included.
	if got := s.restored(s.opts.RemoteDir + "/Letra S/Show.tar.enc"); !sameTree(got, map[string]string{"ep1.mkv": "one", "ep2.mkv": "two"}) {
		t.Errorf("restored %q", got)
	}
	idx, err := archive.Peek(context.Background(), s.opts.RemoteDir+"/Letra S/Show.tar.enc", archive.PeekOptions{Password: partsPass, RcloneBin: s.opts.RcloneBin})
	if err != nil || idx.TotalFiles != 2 || len(idx.Warnings) != 1 {
		t.Errorf("peek = %+v, %v", idx, err)
	}
	// But what to send can't be told.
	if _, err := s.try(map[string]string{"ep3.mkv": "three"}, archive.IfExistsAdd); err == nil || !strings.Contains(err.Error(), "anicli remotes rm") {
		t.Errorf("upload: %v", err)
	}
	s.want("1:Letra S/Show.part2.tar.enc", "1:Letra S/Show.tar.enc")
}
