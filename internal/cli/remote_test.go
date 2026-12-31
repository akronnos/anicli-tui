package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/transfer"
	"anicli-tui/internal/transfer/mkvtest"
)

// remoteTest runs `anicli remote` on the remotes account:, account2: and another:,
// which are folders of root.
type remoteTest struct {
	t    *testing.T
	root string
	in   string          // for the next run
	out  strings.Builder // of the last run
}

func newRemoteTest(t *testing.T) *remoteTest {
	t.Helper()
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	for _, env := range []string{"ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR", "ANICLI_CACHE_DIR"} {
		t.Setenv(env, t.TempDir())
	}
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	r, conf := &remoteTest{t: t, root: t.TempDir()}, ""
	for _, name := range []string{"account", "account2", "another"} {
		dir := filepath.Join(r.root, name)
		if err := os.MkdirAll(filepath.Join(dir, "Animes"), 0o755); err != nil {
			t.Fatal(err)
		}
		conf += fmt.Sprintf("[%s]\ntype = alias\nremote = %s\n", name, dir)
	}
	t.Setenv("RCLONE_CONFIG", filepath.Join(r.root, "rclone.conf"))
	if err := os.WriteFile(filepath.Join(r.root, "rclone.conf"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *remoteTest) has(files ...string) {
	r.t.Helper()
	for _, p := range files {
		if _, err := os.Stat(filepath.Join(r.root, filepath.FromSlash(p))); err != nil {
			r.t.Error(err)
		}
	}
}

func (r *remoteTest) save(s config.Settings, remotes ...string) {
	r.t.Helper()
	s.DefaultRemote, s.ExtraRemotes = remotes[0], remotes[1:]
	if err := config.Save(s); err != nil {
		r.t.Fatal(err)
	}
}

func (r *remoteTest) run(wantErr, want string, args ...string) {
	r.t.Helper()
	r.out.Reset()
	cmd := NewRootCmd(nil)
	cmd.SetArgs(append([]string{"remote"}, args...))
	cmd.SetIn(strings.NewReader(r.in))
	cmd.SetOut(&r.out)
	cmd.SetErr(&r.out)
	err := cmd.ExecuteContext(r.t.Context())
	if (err != nil) != (wantErr != "") || err != nil && !strings.Contains(err.Error(), wantErr) || !strings.Contains(r.out.String(), want) {
		r.t.Errorf("%q: %v, %q, want %q and %q", args, err, r.out.String(), wantErr, want)
	}
}

func TestRemoteMove(t *testing.T) {
	r := newRemoteTest(t)
	put := func(p string) {
		t.Helper()
		p = filepath.Join(r.root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("content"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(wantErr, want string, args ...string) {
		t.Helper()
		r.run(wantErr, want, append([]string{"move"}, args...)...)
	}
	has, save := r.has, func(remotes ...string) { r.save(config.Settings{}, remotes...) }
	for _, p := range []string{"account/Animes/Letra S/Show.tar.enc", "account/Animes/Letra S/Show.part2.tar.enc", "account/Animes/Letra T/One.tar.enc", "account/Animes/Letra T/Two.tar.enc"} {
		put(p)
	}

	save("account:Animes")
	run("add another", "", "Show.tar.enc", "--to", "account2")
	save("account:Animes", "account2:Animes", "another:Animes")
	run("isn't one of the backup's remotes", "", "Show.tar.enc", "--to", "gdrive")
	run("isn't one of the backup's remotes", "", "Show.tar.enc", "--to", "")
	run("isn't one of the backup's remotes", "", "Show.tar.enc", "--to", "ac") // more than one starts so
	run("to", "", "Show.tar.enc")
	has("account/Animes/Letra S/Show.tar.enc")

	run("", "✓ Show.tar.enc: 2 file(s) moved to another:Animes", "Show.tar.enc", "--to", "an")
	has("another/Animes/Letra S/Show.tar.enc", "another/Animes/Letra S/Show.part2.tar.enc")
	run("", "is already on another:Animes", "Letra S/Show.tar.enc", "--to", "another:Animes/")
	run("", "moved to account:Animes", "another:Animes/Letra S/Show.tar.enc", "--to", "account") // not account2
	has("account/Animes/Letra S/Show.tar.enc")
	run("1 of 2 weren't moved", "✗ Letra T/Nothing.tar.enc: ", "Letra T/Nothing.tar.enc", "Letra T", "--to", "account2", "--no-trash")
	has("account2/Animes/Letra T/One.tar.enc", "account2/Animes/Letra T/Two.tar.enc")
}

func TestRemoteJoin(t *testing.T) {
	r := newRemoteTest(t)
	t.Setenv(config.EnvPasswordVar, "")
	r.save(config.Settings{}, "account:Animes")
	r.run("set ANICLI_PASSWORD", "", "join", "Show.tar.enc")
	r.save(config.Settings{DefaultPassword: "secret"}, "account:Animes")
	add := func(name string) {
		t.Helper()
		src := filepath.Join(t.TempDir(), "Show")
		if err := errors.Join(os.Mkdir(src, 0o755), os.WriteFile(filepath.Join(src, name), []byte(name), 0o644)); err != nil {
			t.Fatal(err)
		}
		plan, err := transfer.BuildLocalPlan([]string{src})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Upload(t.Context(), nil, plan, transfer.StreamOptions{RemoteDir: "account:Animes", Password: "secret"}, archive.IfExistsAdd); err != nil {
			t.Fatal(err)
		}
	}
	add("ep1.mkv")
	add("ep2.mkv")
	r.has("account/Animes/Letra S/Show.part2.tar.enc")
	r.run("add another", "", "join", "Show.tar.enc", "--to", "account2")
	r.run("1 of 2 weren't joined", "✓ Show.tar.enc: Show.tar.enc is now a single file", "join", "Show.tar.enc", "Nothing.tar.enc")
	r.run("", "is a single file already", "join", "Letra S/Show.tar.enc")

	r.save(config.Settings{DefaultPassword: "another"}, "account:Animes", "account2:Animes")
	add("ep3.mkv")
	t.Setenv(config.EnvPasswordVar, "secret")
	r.run("", "on account2:Animes", "join", "account:Animes/Letra S/Show.tar.enc", "--to", "account2")
	r.has("account2/Animes/Letra S/Show.tar.enc")
	r.run("", "", "peek", "Show.tar.enc")

	// Only its name was left to do.
	dir := filepath.Join(r.root, "account2", "Animes", "Letra S")
	if err := os.Rename(filepath.Join(dir, "Show.tar.enc"), filepath.Join(dir, "Show.part5.tar.enc")); err != nil {
		t.Fatal(err)
	}
	r.run("", "is now a single file", "join", "Show.tar.enc")
	r.has("account2/Animes/Letra S/Show.tar.enc")
}

func TestRemoteEdit(t *testing.T) {
	r := newRemoteTest(t)
	t.Setenv(config.EnvPasswordVar, "")
	r.save(config.Settings{DefaultPassword: "secret"}, "account:Animes")
	src := filepath.Join(t.TempDir(), "Show")
	for _, name := range []string{"S1/ep1.mkv", "S1/ep2.mkv", "S1/ep3.mkv", "OST/song.mp3"} {
		p := filepath.Join(src, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(name), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := transfer.BuildLocalPlan([]string{src})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := archive.Upload(t.Context(), nil, plan, transfer.StreamOptions{RemoteDir: "account:Animes", Password: "secret"}, archive.IfExistsAdd); err != nil {
		t.Fatal(err)
	}
	const list = "account/Animes/Letra S/Show.part2.tar.enc"
	untouched := func() {
		t.Helper()
		if _, err := os.Stat(filepath.Join(r.root, filepath.FromSlash(list))); err == nil {
			t.Errorf("it was changed: %s", r.out.String())
		}
	}
	r.run("say what to do", "", "edit", "Show.tar.enc")
	r.run("--undo goes alone", "", "edit", "Show.tar.enc", "--undo", "--delete", "Show/S1")
	r.run(`isn't "from => to"`, "", "edit", "Show.tar.enc", "--move", "Show/S1=Show/S2")
	r.run(`isn't "from => to"`, "", "edit", "Show.tar.enc", "--move", "Show/S1 =>")
	r.run("Show/S3 isn't in the container", "", "edit", "Show.tar.enc", "--delete", "Show/S3")
	r.run("there is nothing to undo", "", "edit", "Show.tar.enc", "--undo")

	args := []string{"edit", "Show.tar.enc", "--delete", "Show/S1/ep2.mkv", "--move", "Show/S1 => Show/Season 1", "--move", "*song* => Show/Extras/"}
	r.run("", "Nothing was changed (--dry-run)", append(args, "--dry-run")...)
	for _, line := range []string{"Delete  Show/S1/ep2.mkv\n", "Move    Show/S1  →  Show/Season 1/  (2 file(s))\n", "Move    Show/OST/song.mp3  →  Show/Extras/song.mp3\n", "The backup wasn't read yet"} {
		if !strings.Contains(r.out.String(), line) {
			t.Errorf("doesn't say %q: %s", line, r.out.String())
		}
	}
	for _, r.in = range []string{"", "n\n", "\n"} {
		r.run("", "Delete 1 file(s) in Show.tar.enc? [y/N] ", args...)
		if !strings.Contains(r.out.String(), "Nothing was changed.") {
			t.Errorf("%q: %s", r.in, r.out.String())
		}
	}
	untouched()
	r.in = "y\n"
	r.run("", "✓ 3 file(s) moved and 1 deleted in Show.tar.enc\nJoining it frees 10 B: anicli remote join \"Show.tar.enc\"", args...)
	r.has(list)

	r.in = ""
	r.run("", "✓ 2 file(s) moved in Show.tar.enc", "edit", "Show.tar.enc", "-m", "Show/Season 1 => Show/One/")
	r.run("", "Move    Show/One/Season 1  →  Show/Season 1/  (2 file(s))\n", "edit", "Show.tar.enc", "--undo", "--dry-run")
	r.run("", "✓ the last change of Show.tar.enc was undone", "edit", "Show.tar.enc", "--undo")
	r.run("", "Back    Show/S1/ep2.mkv", "edit", "Letra S/Show.tar.enc", "-u")
	untouched()
	r.run("", "✓ 1 file(s) deleted in Show.tar.enc", "edit", "Show.tar.enc", "--delete", "*ep3*", "--yes")
	r.run("", "is now a single file", "join", "Show.tar.enc")
	r.run("nothing to undo", "", "edit", "Show.tar.enc", "--undo")
}

// What earlier versions merged gets the names of today, after they were shown.
func TestRemoteFixNames(t *testing.T) {
	r := newRemoteTest(t)
	t.Setenv(config.EnvPasswordVar, "")
	r.save(config.Settings{DefaultPassword: "secret", MuxTag: "Me"}, "account:Animes")
	const dir = "Show/Show.S01.1080p.FLACx2.x265-Me"
	src, room := t.TempDir(), 0
	for _, name := range []string{dir + "/Show.S01E01.1080p.FLACx2.x265-Me.mkv", dir + "/Show.S01E02.1080p.FLACx2.x265-Me.mkv", "Show/[Old] Show - 03 (FLACx2) [0A1B2C3D].mkv", "Show/[Old] Show - 03 (FLAC) [0A1B2C3D].mkv"} {
		p := filepath.Join(src, filepath.FromSlash(name))
		room++
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, mkvtest.Video(room, "jpn A_FLAC"), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := transfer.BuildLocalPlan([]string{filepath.Join(src, "Show")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := archive.Upload(t.Context(), nil, plan, transfer.StreamOptions{RemoteDir: "account:Animes", Password: "secret"}, archive.IfExistsAdd); err != nil {
		t.Fatal(err)
	}
	edit := func(args ...string) []string { return append([]string{"edit", "Show.tar.enc"}, args...) }
	const list = "account/Animes/Letra S/Show.part2.tar.enc"
	untouched := func() {
		t.Helper()
		r.gone(list)
	}
	r.run("--fix-names goes alone", "", edit("--fix-names", "--delete", "Show/x")...)
	r.run("--undo goes alone", "", edit("--fix-names", "--undo")...)
	r.run("--tag goes with --fix-names", "", edit("--undo", "--tag", "You")...)
	r.run("nothing in Show.tar.enc has your tag: [You]", "", edit("--fix-names", "--tag", "You")...)
	r.run("merged files are known by your tag, and there is none (mux_tag)", "", edit("--fix-names", "--tag", "")...)

	const names = `Show/
    Show.S01.1080p.FLACx2.x265-Me/
  → [Me] Show S01 (1080p FLAC x265)/
Show/Show.S01.1080p.FLACx2.x265-Me/
    Show.S01E01.1080p.FLACx2.x265-Me.mkv
  → [Me] Show - S01E01 (1080p FLAC x265).mkv
    Show.S01E02.1080p.FLACx2.x265-Me.mkv
  → [Me] Show - S01E02 (1080p FLAC x265).mkv
`
	r.run("", names+"Nothing was changed (--dry-run).\n", edit("--fix-names", "--dry-run")...)
	for _, r.in = range []string{"", "n\n"} {
		r.run("", names+"Give 3 file(s) and folder(s) in Show.tar.enc new names? [y/N] ", edit("--fix-names")...)
		untouched()
	}
	r.in = "y\n"
	r.run("", "✓ the names in Show.tar.enc are right now (--undo takes it back)\n", edit("--fix-names")...)
	r.has(list)
	r.in = ""
	r.run("", "The names of the merged files are right already.\n", edit("--fix-names")...)
	idx, err := archive.Peek(t.Context(), "account:Animes/Letra S/Show.tar.enc", archive.PeekOptions{Password: "secret"})
	if err != nil || !slices.ContainsFunc(idx.Entries, func(e crypto.TarEntryMeta) bool {
		return e.Path == "Show/[Me] Show S01 (1080p FLAC x265)/[Me] Show - S01E02 (1080p FLAC x265).mkv"
	}) {
		t.Errorf("err %v, has %+v", err, idx)
	}
	r.run("", "✓ the last change of Show.tar.enc was undone", edit("--undo")...)
	untouched()
	r.run("", "✓ the names in Show.tar.enc are right now", edit("--fix-names", "--yes")...)
	r.has(list)

	// With another tag. What has the new name of something stays, and so does that.
	r.run("", "Show/[Old] Show - 03 (FLACx2) [0A1B2C3D].mkv stays, as something else there has its new name.\nNothing was changed.\n", edit("--fix-names", "--tag", "Old")...)
}

// inShow sends files of the anime Show to a container of a remote.
func (r *remoteTest) inShow(remote, container string, files ...string) {
	r.t.Helper()
	dir := r.t.TempDir()
	for _, name := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(name), 0o644)); err != nil {
			r.t.Fatal(err)
		}
	}
	var tops []string
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		tops = append(tops, filepath.Join(dir, e.Name()))
	}
	plan, err := transfer.BuildLocalPlan(tops)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := archive.Upload(r.t.Context(), nil, plan, transfer.StreamOptions{RemoteDir: remote, ContainerName: container, Password: "secret", Flat: true}, archive.IfExistsAdd); err != nil {
		r.t.Fatal(err)
	}
}

func (r *remoteTest) gone(files ...string) {
	r.t.Helper()
	for _, p := range files {
		if _, err := os.Stat(filepath.Join(r.root, filepath.FromSlash(p))); !os.IsNotExist(err) {
			r.t.Errorf("%s is still there: %v", p, err)
		}
	}
}

func TestRemoteDelete(t *testing.T) {
	r := newRemoteTest(t)
	t.Setenv(config.EnvPasswordVar, "")
	r.save(config.Settings{}, "account:Animes", "account2:Animes")
	r.run("set ANICLI_PASSWORD", "", "delete", "One.tar.enc")
	r.save(config.Settings{DefaultPassword: "secret"}, "account:Animes", "account2:Animes")
	r.inShow("account:Animes", "One", "Show/[A] Show - 01.mkv", "Show/[A] Show - 02.mkv", "Show/[A] Show - 03.mkv")
	r.inShow("account:Animes", "One", "Show/[A] Show - 04.mkv")
	r.inShow("account2:Animes", "Two", "Show/[B] Show - 01.mkv", "Show/[B] Show - 02.mkv")
	r.inShow("account2:Animes", "Same", "Show/[B] Show - 01.mkv", "Show/[B] Show - 02.mkv")
	all := []string{"account/Animes/One.tar.enc", "account/Animes/One.part2.tar.enc", "account2/Animes/Two.tar.enc", "account2/Animes/Same.tar.enc", "account/Animes/mine.txt", "another/Animes/Out.tar.enc"}
	for _, p := range all[4:] {
		if err := os.WriteFile(filepath.Join(r.root, filepath.FromSlash(p)), []byte("mine"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	says := func(lines ...string) {
		t.Helper()
		for _, l := range lines {
			if !strings.Contains(r.out.String(), l) {
				t.Errorf("doesn't say %q: %s", l, r.out.String())
			}
		}
	}

	// What it doesn't delete, not even with --yes.
	r.run("Three.tar.enc isn't there any more", "", "delete", "One.tar.enc", "account:Animes/Three.tar.enc", "--yes")
	r.run("mine.txt isn't a .tar.enc container", "", "delete", "account:Animes/mine.txt", "--yes")
	r.run("isn't a .tar.enc container", "", "delete", "another:Animes", "--yes")
	r.has(all...)

	r.run("", "Nothing was changed (--dry-run)", "delete", "account:Animes/One.tar.enc", "--dry-run", "--yes")
	says("account:Animes/One.tar.enc (", "  + account:Animes/One.part2.tar.enc\n", "  ✗ Show (4 ep): you lose ep 3, 4\n", "  It can't be undone: it doesn't go to a trash.\n")
	for _, r.in = range []string{"", "n\n", "\n"} {
		r.run("", "Delete 1 container(s)? [y/N] ", "delete", "account2:Animes/Two.tar.enc")
		says("  ✓ Identical in Same: Show (2 ep)\n", "Nothing was changed.")
	}
	// Two copies can't count on each other, but there is another version.
	r.run("", "Delete 2 container(s)? [y/N] ", "delete", "account2:Animes/Two.tar.enc", "account2:Animes/Same.tar.enc", "account2:Animes/Two.tar.enc")
	says("  ✓ Show (2 ep): another version stays in One: 4 ep")
	r.run("", "It is outside the backup, so I don't know what is in it.", "delete", "another:Animes/Out.tar.enc")
	r.has(all...)

	r.in = "y\n"
	r.run("", "✓ account2:Animes/Two.tar.enc deleted: ", "delete", "account2:Animes/Two.tar.enc")
	r.gone("account2/Animes/Two.tar.enc")
	if slices.ContainsFunc(backup.Known(), func(c backup.Container) bool { return strings.HasSuffix(c.Target, "/Two.tar.enc") }) {
		t.Error("what was deleted still counts as being in the backup")
	}
	r.in = ""
	r.run("", "✓ account:Animes/One.tar.enc deleted: ", "rm", "account:Animes/One.part2.tar.enc", "--yes") // a part is of its container
	says("  ✗ Show (4 ep): you lose ep 3, 4\n")
	r.gone(all[:2]...)
	r.has(all[3:]...)
}

// After a merge, the command that it gives deletes the old version that is left in
// another container, and nothing that isn't in the new one is said to be lost.
func TestMuxTellsWhereTheOldVersionIs(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg isn't available")
	}
	r := newRemoteTest(t)
	t.Setenv(config.EnvPasswordVar, "")
	r.save(config.Settings{DefaultPassword: "secret", BaseURL: "http://127.0.0.1:1"}, "account:Animes", "account2:Animes")
	archive.SetBackupRemotes([]string{"account:Animes", "account2:Animes"})           // as Execute does
	entries := []catalog.Entry{{Name: "Show", Path: "Animes/Letra S", Title: "Show"}} // or they would be fetched
	if err := errors.Join(catalog.SaveCache(entries), catalog.SaveWorldsubCache(entries)); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	show := filepath.Join(dir, "new", "Show")
	video, source := filepath.Join(show, "Show.S00E01.1080p.BluRay.x265-New.mkv"), filepath.Join(dir, "old", "Show", "[Old] Show - 10.5.mkv")
	if err := errors.Join(os.MkdirAll(show, 0o755), os.MkdirAll(filepath.Dir(source), 0o755)); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{video, source} {
		if out, err := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=64x36:r=5:d=1", "-f", "lavfi", "-i", "sine=d=1",
			"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "flac", "-metadata", "title="+filepath.Base(p), "-metadata:s:a:0", "language=por", p).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	plan, err := transfer.BuildLocalPlan([]string{filepath.Dir(source)})
	if err != nil {
		t.Fatal(err)
	}
	for _, to := range []transfer.StreamOptions{{RemoteDir: "account:Animes"}, {RemoteDir: "account2:Animes", ContainerName: "Old_Show", Flat: true}} {
		to.Password = "secret"
		if _, err := archive.Upload(t.Context(), nil, plan, to, archive.IfExistsAdd); err != nil {
			t.Fatal(err)
		}
	}
	merge := func(audio string) string {
		t.Helper()
		return printed(t, func() {
			root := NewRootCmd(nil)
			root.SetArgs([]string{"mux", "stream", "--video", "local:" + show, "--audio", audio, "--audio-lang", "por", "--audio-delay", "0", "--no-covers"})
			if err := root.ExecuteContext(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	const other = "remote:account2:Animes/Old_Show.tar.enc|Show"
	if said := merge(other); !strings.Contains(said, "1 older version(s) taken out") || strings.Contains(said, "The old version is still") {
		t.Errorf("with a backup that was never read, it says %q", said)
	}
	if _, _, err := backup.Scan(t.Context(), backup.Options{Remote: "account:Animes", Password: "secret"}); err != nil {
		t.Fatal(err)
	}
	const command = "To delete it: anicli remote delete \"account2:Animes/Old_Show.tar.enc\""
	if said := merge(other); !strings.Contains(said, "Nothing to send") || !strings.Contains(said, "The old version is still in account2:Animes/Old_Show (") || !strings.Contains(said, command) {
		t.Errorf("it says %q", said)
	}
	r.in = "y\n"
	r.run("", "✓ Show - 10.5 (1 ep): another version stays in Letra S/Show: 1 extra · ", "delete", "account2:Animes/Old_Show.tar.enc")
	if strings.Contains(r.out.String(), "✗") || strings.Contains(r.out.String(), "lose") {
		t.Errorf("it is said to be lost: %s", r.out.String())
	}
	r.gone("account2/Animes/Old_Show.tar.enc")
	r.has("account/Animes/Letra S/Show.tar.enc")
	if said := merge("local:" + source); strings.Contains(said, "The old version is still") {
		t.Errorf("once it is gone, it says %q", said)
	}
}
