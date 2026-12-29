package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/transfer"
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
