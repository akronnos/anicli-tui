package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/watch"
)

func TestContinueWhatAnotherDeviceWatched(t *testing.T) {
	folder, dl := t.TempDir(), t.TempDir()
	device := func() {
		t.Helper()
		for _, env := range []string{"ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR", "ANICLI_CACHE_DIR"} {
			t.Setenv(env, t.TempDir())
		}
		s := config.DefaultSettings()
		s.SyncRemote, s.DefaultPassword, s.DownloadDir = folder, "password", dl
		if err := config.Save(s); err != nil {
			t.Fatal(err)
		}
		if err := catalog.SaveCache([]catalog.Entry{{ID: 1, Name: "Frieren", Path: "Animes/Letra F", Title: "Frieren"}}); err != nil {
			t.Fatal(err)
		}
	}
	run := func(wantErr string, args ...string) string {
		t.Helper()
		var out strings.Builder
		cmd := NewRootCmd(nil)
		cmd.SetArgs(args)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		if err := cmd.ExecuteContext(t.Context()); (err != nil) != (wantErr != "") || err != nil && !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("%q: %v, want %q", args, err, wantErr)
		}
		return out.String()
	}

	device()
	st := watch.Open()
	for i, anime := range []string{"Frieren", "Akira"} {
		dir := "/home/other/" + anime
		st.Put(watch.Episode{Anime: anime, Rel: "ep1.mkv", Number: "1", Dir: dir, Target: dir + "/ep1.mkv", Watched: true, At: time.Now().Add(-time.Duration(i+1) * time.Hour)})
	}
	if err := st.Flush(); err != nil {
		t.Fatal(err)
	}
	run("", "sync", "--no-watched")

	device()
	run("", "sync")
	if out := run("", "continue"); !strings.HasPrefix(out, "Nothing yet") {
		t.Errorf("it was left out, and there is %q", out)
	}
	st = watch.Open()
	st.Put(watch.Episode{Anime: "Frieren", Rel: "ep1.mkv", Number: "1", Dir: "/home/other/Frieren", Target: "/home/other/Frieren/ep1.mkv", Watched: true, At: time.Now().Add(-time.Hour)})
	st.Put(watch.Episode{Anime: "Akira", Rel: "ep1.mkv", Number: "1", Dir: "/home/other/Akira", Target: "/home/other/Akira/ep1.mkv", Watched: true, At: time.Now().Add(-2 * time.Hour)})
	if err := st.Flush(); err != nil {
		t.Fatal(err)
	}
	run("", "sync", "push")

	device()
	run("", "sync", "pull")
	want := " 1. Frieren\n    Next: ep 2 · 1 h ago\n 2. Akira\n    Next: ep 2 · 2 h ago · neither on this device nor on Anitsu\n"
	if out := run("", "continue"); !strings.HasPrefix(out, want) {
		t.Errorf("the list is\n%s\nwant\n%s", out, want)
	}
	run("Akira is neither on this device nor on Anitsu (it was watched from /home/other/Akira)", "continue", "play", "akira")

	// Downloaded, it is there.
	if err := os.MkdirAll(filepath.Join(dl, "Akira"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out := run("", "continue"); strings.Contains(out, "neither on this device") {
		t.Errorf("it is here now, and the list says\n%s", out)
	}
}
