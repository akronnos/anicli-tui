package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/config"
)

// "remotes" tells which others rclone has, and "remotes add" takes them by
// their names.
func TestRemotesAddByName(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't installed")
	}
	for _, v := range []string{"ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR"} {
		t.Setenv(v, t.TempDir())
	}
	file := filepath.Join(t.TempDir(), "rclone.conf")
	if err := os.WriteFile(file, []byte("[one]\ntype = local\n[my disk]\ntype = local\n[two]\ntype = memory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RCLONE_CONFIG", file)
	run := func(args ...string) string {
		t.Helper()
		var out strings.Builder
		cmd := newRemotesCmd()
		cmd.SetArgs(append([]string{}, args...)) // without any, cobra takes those of the test
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if said := run(); !strings.HasPrefix(said, "No remote is set") || !strings.Contains(said, "rclone also has one (local), my disk (local), two (memory).") {
		t.Errorf("without any:\n%s", said)
	}
	for _, step := range []struct{ typed, added, said string }{
		{"two", "two:Animes", ""},
		{"one:Backup/Anime", "one:Backup/Anime", ""},
		{"my disk", "my disk:Animes", ""},
		{"three:Animes", "three:Animes", "Warning: rclone doesn't know it on this device: `anicli remotes create three` signs in"},
	} {
		said := run("add", step.typed)
		s, err := config.Load()
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(s.Remotes(), step.added) || !strings.Contains(said, step.added+" is now part of the backup") || !strings.Contains(said, step.said) || strings.Contains(said, "Warning") != (step.said != "") {
			t.Errorf("add %s: the backup is on %q:\n%s", step.typed, s.Remotes(), said)
		}
	}
	if said := run(); strings.Contains(said, "rclone also has") {
		t.Errorf("all are in the backup:\n%s", said)
	}
}
