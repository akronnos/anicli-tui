package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
)

func TestRemotesCommands(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	one, two := ":local:"+t.TempDir(), ":local:"+t.TempDir()
	run := func(want string, args ...string) {
		t.Helper()
		var out strings.Builder
		root := NewRootCmd(nil)
		root.SetArgs(args)
		root.SetOut(&out)
		root.SetErr(&out)
		if err := root.Execute(); err != nil || !strings.Contains(out.String(), want) {
			t.Errorf("anicli %q: %v, %q, want %q", args, err, out.String(), want)
		}
	}
	saved := func(want ...string) {
		t.Helper()
		if s, err := config.Load(); err != nil || !slices.Equal(s.Remotes(), want) {
			t.Errorf("saved %q, %v, want %q", s.Remotes(), err, want)
		}
	}
	run("remotes add", "remotes")
	run("Default: "+one, "remotes", "add", one)
	run("is now part", "remotes", "add", two+"/not there yet")
	run("rclone doesn't know it", "remotes", "add", "semconfig-xyz:Animes")
	saved(one, two+"/not there yet", "semconfig-xyz:Animes")
	run("isn't part", "remotes", "rm", "semconfig-xyz:Animes")
	run("The sync stays on "+one+"/.anicli", "remotes", "default", two+"/not there yet")
	saved(two+"/not there yet", one)
	run("* "+two, "remotes")
	run("free", "remotes")
	run("", "config", "set", "default_remote", one) // typed: changes places
	saved(one, two+"/not there yet")
	run("", "config", "set", "extra_remotes", two)
	saved(one, two)

	other := t.TempDir() // such as the second copy
	for _, dir := range []string{strings.TrimPrefix(one, ":local:"), other} {
		if err := os.WriteFile(filepath.Join(dir, "Show.tar.enc"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	archive.SetBackupRemotes([]string{one, two})
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "Backup on " + one + " + " + two + " (1 item(s))"},
		{[]string{other}, "Remote: " + other + " (1 item(s))"},
		{[]string{one}, "Remote: " + one + " (1 item(s))"},
	} {
		if got := printed(t, func() { run("", append([]string{"remote", "ls"}, c.args...)...) }); !strings.HasPrefix(got, c.want+"\n") {
			t.Errorf("remote ls %q: %q, want %q", c.args, got, c.want)
		}
	}

	for _, on := range []string{"", "false", "true"} { // on unless it says otherwise
		if on != "" {
			run("", "config", "set", "player_first", on)
			run("", "config", "set", "sound", on)
			run("", "config", "set", "song_covers", on)
		}
		if s, err := config.Load(); err != nil || s.PlayerFirst != (on != "false") || s.Sound != (on != "false") || s.SongCovers != (on != "false") {
			t.Errorf("%q: player_first %v, sound %v, song_covers %v, %v", on, s.PlayerFirst, s.Sound, s.SongCovers, err)
		}
	}
}
