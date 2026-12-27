package backup

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
)

// trashDir has containers made by a real upload, as a trash would.
func trashDir(t *testing.T, password string, containers map[string][]string) (dir string, tr archive.Trash) {
	t.Helper()
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	dir = t.TempDir()
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	t.Setenv("RCLONE_CONFIG_BIN_TYPE", "alias")
	t.Setenv("RCLONE_CONFIG_BIN_REMOTE", dir)
	archive.SetBackupRemotes(nil)
	for name, files := range containers {
		made := t.TempDir()
		t.Setenv("RCLONE_CONFIG_MADE_TYPE", "alias")
		t.Setenv("RCLONE_CONFIG_MADE_REMOTE", made)
		upload(t, "made:", password, "X", files...)
		found, _ := filepath.Glob(filepath.Join(made, "*.tar.enc"))
		if deeper, _ := filepath.Glob(filepath.Join(made, "*", "*.tar.enc")); len(found) == 0 {
			found = deeper
		}
		if len(found) != 1 {
			t.Fatalf("%s: made %q", name, found)
		}
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(found[0], p); err != nil {
			t.Fatal(err)
		}
	}
	tr.Root = "bin:"
	return dir, tr
}

func trashFile(t *testing.T, dir, name string) archive.RemoteEntry {
	t.Helper()
	info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return archive.RemoteEntry{Name: filepath.Base(name), RelPath: name, RemotePath: "bin:" + name, Size: info.Size(), ModTime: info.ModTime(), IsArchive: true}
}

func numbered(format string, from, to int) (out []string) {
	for _, f := range episodes(format, from, to) {
		out = append(out, f.Path)
	}
	return out
}

func TestEmptied(t *testing.T) {
	const higu, kai = "Higurashi no Naku Koro Ni/[Blue] Higurashi no Naku Koro ni/Higurashi no Naku Koro ni - %02d.mkv", "Higurashi no Naku Koro Ni/[Blue] Higurashi no Naku Koro ni Kai/Higurashi no Naku Koro ni Kai - %02d.mkv"
	dir, tr := trashDir(t, "password", map[string][]string{
		"Animes/Letra H/S1.tar.enc": numbered(higu, 1, 3), // the backup has another at the same place
		"Animes/Kai.tar.enc":        numbered(kai, 1, 2),
		"Animes/Kai_2.tar.enc":      numbered(kai, 1, 2),
	})
	if err := os.WriteFile(filepath.Join(dir, "Animes", "Broken.tar.enc"), []byte(strings.Repeat("not a", 50)), 0o600); err != nil {
		t.Fatal(err)
	}
	seasonstest.Serve(t, &seasons.APIURL)
	var es []archive.RemoteEntry
	for _, n := range []string{"Animes/Letra H/S1.tar.enc", "Animes/Kai.tar.enc", "Animes/Kai_2.tar.enc", "Animes/Broken.tar.enc"} {
		es = append(es, trashFile(t, dir, n))
	}
	tr.Files = es
	// Both seasons are in the backup, but one of the containers is gone.
	cs := []Container{
		box("Letra H/S1.tar.enc", episodes("Higurashi no Naku Koro Ni/[Green] Higurashi no Naku Koro ni/Higurashi no Naku Koro ni - %02d.mkv", 1, 26)),
		box("Letra H/Kai.tar.enc", episodes("Higurashi no Naku Koro Ni/[Green] Higurashi no Naku Koro ni Kai/Higurashi no Naku Koro ni Kai - %02d.mkv", 1, 24)),
	}
	there := entryOf(&cs[0])
	entryOf(&cs[1])
	var looked []string
	look := func(targets []string) map[string]archive.RemoteEntry {
		looked = append(looked, targets...)
		return map[string]archive.RemoteEntry{there.RemotePath: there}
	}
	say := func(tf TrashFates) (out []string) {
		for _, f := range tf.Fates {
			if f.Pending() {
				out = append(out, "…")
			} else {
				out = append(out, f.Lines()...)
			}
		}
		return out
	}
	opts := Options{Password: "password"}
	seen, last := 0, 0
	run := func(ctx context.Context) TrashFates {
		return Emptied(ctx, cs, tr, es, anime(), look, opts, func(sofar TrashFates) {
			seen++
			waits := 0
			for _, f := range sofar.Fates {
				if f.Pending() {
					waits++
				}
			}
			if sofar.Read < last || sofar.Read+waits != len(es) {
				t.Errorf("%d read after %d, and %d waiting", sofar.Read, last, waits)
			}
			last = sofar.Read
		})
	}
	got := run(t.Context())
	want := []string{
		"✓ Higurashi: When They Cry (3 ep): another version stays in gdrive:Animes/Letra H/S1: 26 ep · 28.2 KiB · [Green]",
		"✗ You lose: Higurashi no Naku Koro ni Kai (2 ep)", // neither copy counts on the other
		"✗ You lose: Higurashi no Naku Koro ni Kai (2 ep)",
		"? Couldn't read what is in it: another password, or the file is incomplete",
	}
	if lines := say(got); !slices.Equal(lines, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if got.Read != 4 || got.Slow != "" || !slices.Equal(got.Doubt, []string{cs[1].Target}) {
		t.Errorf("%d read, slow %q, doubt %q", got.Read, got.Slow, got.Doubt)
	}
	slices.Sort(looked)
	if once := slices.Compact(slices.Clone(looked)); len(once) != len(looked) {
		t.Errorf("looked more than once at %q", looked)
	}
	if n := children(t); n != 0 {
		t.Errorf("%d rclone left running", n)
	}

	// What was read is known while the program runs. What couldn't be is
	// tried again.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	last = 0
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	es, tr.Files = es[:3], es[:3]
	if lines := say(run(ctx)); !slices.Equal(lines, want[:3]) {
		t.Errorf("the second time:\n%s", strings.Join(lines, "\n"))
	}
}

func TestEmptiedStops(t *testing.T) {
	dir, tr := trashDir(t, "password", map[string][]string{"A.tar.enc": {"Show/01.mkv"}, "B.tar.enc": {"Show/02.mkv"}, "C.tar.enc": {"Show/03.mkv"}, "D.tar.enc": {"Show/04.mkv"}, "E.tar.enc": {"Show/05.mkv"}, "F.tar.enc": {"Show/06.mkv"}})
	var es []archive.RemoteEntry
	for _, n := range []string{"A", "B", "C", "D", "E", "F"} {
		es = append(es, trashFile(t, dir, n+".tar.enc"))
	}
	tr.Files = es
	look := func([]string) map[string]archive.RemoteEntry { return nil }
	ctx, cancel := context.WithCancel(t.Context())
	told := 0
	start := time.Now()
	Emptied(ctx, nil, tr, es, anime(), look, Options{Password: "password"}, func(TrashFates) { told++; cancel() })
	if told != 1 {
		t.Errorf("told %d times after it was left", told-1)
	}
	if took := time.Since(start); took > 15*time.Second {
		t.Errorf("took %v to stop", took)
	}
	if n := children(t); n != 0 {
		t.Errorf("%d rclone left running", n)
	}
	if got := Emptied(ctx, nil, tr, es, anime(), look, Options{Password: "password"}, func(TrashFates) { t.Error("told of a trash nobody waits for") }); got.Read != 0 {
		t.Errorf("read %d", got.Read)
	}
	if got := Emptied(t.Context(), nil, tr, nil, anime(), look, Options{Password: "password"}, nil); len(got.Fates) != 0 {
		t.Errorf("of nothing: %+v", got)
	}
}
