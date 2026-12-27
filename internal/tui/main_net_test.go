package tui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The tests press keys that delete. They must not be able to reach what is
// the user's: see TestMain.
func TestTestsCantReachTheUsersFiles(t *testing.T) {
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink("/", link); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/no-such-anicli", "no-such-anicli", os.TempDir() + "/no-such-anicli", t.TempDir() + "/../../no-such-anicli", link + "/no-such-anicli"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("a test could delete %s", p)
				}
			}()
			_ = removeAll(p)
		}()
	}
	if err := removeAll(filepath.Join(t.TempDir(), "nothing")); err != nil {
		t.Errorf("a test can't delete its own: %v", err)
	}
	if out, err := exec.Command("rclone", "listremotes").CombinedOutput(); err == nil && strings.TrimSpace(string(out)) != "" {
		t.Errorf("a test could reach the user's remotes: %s", out)
	}
}
