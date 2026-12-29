package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/transfer"
)

// "mux stream" takes the place of the old episodes of a container, tells of
// which with --dry-run, and leaves them there with --if-exists add.
func TestMuxStreamInPlaceOfOldEpisodes(t *testing.T) {
	for _, bin := range []string{"ffmpeg", "rclone"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " isn't available")
		}
	}
	for _, v := range []string{"ANICLI_CACHE_DIR", "ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR"} {
		t.Setenv(v, t.TempDir())
	}
	t.Setenv(config.EnvPasswordVar, "")
	dir, remote := t.TempDir(), t.TempDir()
	show, old := filepath.Join(dir, "Show"), filepath.Join(dir, "backup", "Show")
	if err := errors.Join(os.MkdirAll(show, 0o755), os.MkdirAll(old, 0o755)); err != nil {
		t.Fatal(err)
	}
	video, subs := filepath.Join(show, "[New] Show - 01.mkv"), filepath.Join(dir, "Show - 01.por.srt")
	if out, err := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=64x36:r=5:d=1", "-f", "lavfi", "-i", "sine=d=1",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "flac", video).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	entries := []catalog.Entry{{Name: "Show", Path: "Animes/Letra S", Title: "Show"}}
	if err := errors.Join(os.WriteFile(subs, []byte("1\n00:00:00,100 --> 00:00:00,900\none\n\n"), 0o600),
		os.WriteFile(filepath.Join(old, "[Old] Show - 01.mkv"), make([]byte, 2048), 0o600), os.WriteFile(filepath.Join(old, "[Old] Show - 02.mkv"), make([]byte, 1024), 0o600),
		catalog.SaveCache(entries), catalog.SaveWorldsubCache(entries), config.Save(config.Settings{BaseURL: "http://127.0.0.1:1"})); err != nil {
		t.Fatal(err)
	}
	plan, err := transfer.BuildLocalPlan([]string{old})
	if err != nil {
		t.Fatal(err)
	}
	made, err := archive.Upload(t.Context(), nil, plan, transfer.StreamOptions{RemoteDir: remote + "/Letra S", Password: "pw"}, archive.IfExistsAdd)
	if err != nil {
		t.Fatal(err)
	}
	mux := func(args ...string) string {
		t.Helper()
		return printed(t, func() {
			root := NewRootCmd(nil)
			root.SetArgs(append([]string{"mux", "stream", "--video", "local:" + show, "--subs", "local:" + subs, "-r", remote, "--no-covers"}, args...))
			if err := root.ExecuteContext(t.Context()); err != nil {
				t.Errorf("%q: %v", args, err)
			}
		})
	}
	has := func(want ...string) {
		t.Helper()
		idx, err := archive.Peek(t.Context(), made.RemoteTarget, archive.PeekOptions{Password: "pw"})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range idx.Entries {
			if !e.IsDir {
				got = append(got, e.Path)
			}
		}
		if slices.Sort(got); !slices.Equal(got, want) {
			t.Errorf("it has %q", got)
		}
	}

	const gone = "taken out of it: Show/[Old] Show - 01.mkv (2.0 KiB)"
	if said := mux("--dry-run"); strings.Contains(said, "taken out") { // it can't be opened, which stops nothing
		t.Errorf("without a password: %s", said)
	}
	t.Setenv(config.EnvPasswordVar, "pw")
	if said := mux("--dry-run"); !strings.Contains(said, gone) || strings.Contains(said, "- 02") {
		t.Errorf("--dry-run: %s", said)
	}
	if said := mux("--dry-run", "--if-exists", "add"); strings.Contains(said, "taken out") {
		t.Errorf("--dry-run to add: %s", said)
	}
	has("Show/[Old] Show - 01.mkv", "Show/[Old] Show - 02.mkv")
	said := mux()
	for _, want := range []string{"1 older version(s) taken out of the container. To have them back: anicli remote edit ", "Joining it frees 2.0 KiB: anicli remote join "} {
		if !strings.Contains(said, want) {
			t.Errorf("it doesn't say %q: %s", want, said)
		}
	}
	has("Show/[New] Show - 01.mkv", "Show/[Old] Show - 02.mkv")

	// The command that it gives brings the old one back.
	root := NewRootCmd(nil)
	root.SetArgs([]string{"remote", "edit", made.RemoteTarget, "--undo"})
	printed(t, func() {
		if err := root.ExecuteContext(t.Context()); err != nil {
			t.Error(err)
		}
	})
	has("Show/[New] Show - 01.mkv", "Show/[Old] Show - 01.mkv", "Show/[Old] Show - 02.mkv")
}

// Only a merge knows what it is better than.
func TestIfExistsUpgradeIsForMerges(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	root := NewRootCmd(nil)
	for path, want := range map[string]string{"mux stream": "upgrade", "stream": "add", "upload": "add"} {
		cmd, _, err := root.Find(strings.Fields(path))
		if err != nil {
			t.Fatal(err)
		}
		if f := cmd.Flags().Lookup("if-exists"); f == nil || f.DefValue != want {
			t.Errorf("%s: %+v, not %q", path, f, want)
		}
	}
	f := ifExistsFlags{value: "upgrade"}
	if _, err := f.resolve(root); err == nil || err.Error() != "--if-exists: upgrade is only for merges (mux stream)" {
		t.Errorf("elsewhere: %v", err)
	}
}
