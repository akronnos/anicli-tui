package cli

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
)

// The commands that upload say so when they make a new container of an anime that
// the backup has under another name, and how to send it there, which then works.
func TestUploadSaysWhereTheAnimeIs(t *testing.T) {
	for _, bin := range []string{"ffmpeg", "rclone"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " isn't available")
		}
	}
	for _, v := range []string{"ANICLI_CACHE_DIR", "ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR"} {
		t.Setenv(v, t.TempDir())
	}
	t.Setenv(config.EnvPasswordVar, "pw")
	dir, remote := t.TempDir(), t.TempDir()
	entries := []catalog.Entry{{ID: 1, Name: "Show", Path: "Animes/Letra S", Title: "Show"}, {ID: 2, Name: "Other", Path: "Animes/Letra O", Title: "Other"}}
	if err := errors.Join(catalog.SaveCache(entries), catalog.SaveWorldsubCache(entries), config.Save(config.Settings{BaseURL: "http://127.0.0.1:1", DefaultRemote: remote})); err != nil {
		t.Fatal(err)
	}
	archive.SetBackupRemotes([]string{remote}) // as Execute does
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	put := func(p string) string {
		p = filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=64x36:r=5:d=1", "-c:v", "libx264", "-preset", "ultrafast", p).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return filepath.Dir(p)
	}
	show, other := put("Show/Show - 01.mkv"), put("Other/Other - 01.mkv")
	// run returns what is told beside the results.
	run := func(args ...string) string {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		was := os.Stderr
		os.Stderr = w
		said := make(chan string)
		go func() { b, _ := io.ReadAll(r); said <- string(b) }()
		printed(t, func() {
			root := NewRootCmd(nil)
			root.SetArgs(args)
			err = root.ExecuteContext(t.Context())
		})
		os.Stderr = was
		w.Close()
		text := <-said
		if err != nil {
			t.Errorf("%q: %v\n%s", args, err, text)
		}
		return text
	}
	has := func(want string) {
		t.Helper()
		files, _ := filepath.Glob(filepath.Join(remote, "*", "*"))
		for i, f := range files {
			files[i], _ = filepath.Rel(remote, f)
		}
		if got := strings.Join(files, " "); got != want {
			t.Errorf("the remote has %s, not %s", got, want)
		}
	}
	const told = "The backup has this anime already, in "

	if said := run("upload", show, "-n", "Abbr[x]"); strings.Contains(said, told) {
		t.Errorf("before the backup was read: %s", said)
	}
	subs := filepath.Join(dir, "Show - 01.por.srt")
	if err := os.WriteFile(subs, []byte("1\n00:00:00,100 --> 00:00:00,900\none\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Its own episodes say where they come from, whatever was read of the backup.
	again := []string{"mux", "stream", "--video", "remote:" + remote + "/Letra A/Abbr[x].tar.enc|", "--subs", "local:" + subs, "--no-covers", "--dry-run"}
	if said := run(again...); strings.Count(said, told) != 1 || !strings.Contains(said, `--container "Abbr[x]"`) {
		t.Errorf("a merge of what is in it: %s", said)
	}
	run("backup")
	for _, cmd := range [][]string{{"upload", show}, {"stream", "local:" + show}} {
		said := run(cmd...)
		if want := "Warning: " + told + remote + "/Letra A/Abbr[x].tar.enc, and this makes a new container. To send it there: --container \"Abbr[x]\"\n"; strings.Count(said, want) != 1 {
			t.Errorf("%q doesn't say %q once: %s", cmd, want, said)
		}
		has("Letra A/Abbr[x].tar.enc Letra S/Show.tar.enc")
		if said := run(cmd...); strings.Contains(said, told) { // it exists now
			t.Errorf("%q, again: %s", cmd, said)
		}
		if err := os.Remove(filepath.Join(remote, "Letra S", "Show.tar.enc")); err != nil {
			t.Fatal(err)
		}
	}
	if said := run("upload", other, show, "--per-entry"); strings.Count(said, told) != 1 || !strings.Contains(said, `To send it there, send it by itself with --container "Abbr[x]"`) {
		t.Errorf("of several: %s", said)
	}
	has("Letra A/Abbr[x].tar.enc Letra O/Other.tar.enc Letra S/Show.tar.enc")
	if err := os.Remove(filepath.Join(remote, "Letra S", "Show.tar.enc")); err != nil {
		t.Fatal(err)
	}

	merge := []string{"mux", "stream", "--video", "local:" + show, "--subs", "local:" + subs, "--no-covers"}
	if said := run(append(merge, "--dry-run")...); strings.Count(said, told) != 1 {
		t.Errorf("a merge with --dry-run: %s", said)
	}
	if said := run(append(merge, "--dry-run", "-n", "Abbr[x]")...); strings.Contains(said, told) {
		t.Errorf("a merge that goes there: %s", said)
	}
	has("Letra A/Abbr[x].tar.enc Letra O/Other.tar.enc")
	if said := run(merge...); strings.Count(said, told) != 1 {
		t.Errorf("a merge: %s", said)
	}
	has("Letra A/Abbr[x].tar.enc Letra O/Other.tar.enc Letra S/Show.tar.enc")
}
