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
	for _, p := range []string{"/nao-existe-anicli", "nao-existe-anicli", os.TempDir() + "/nao-existe-anicli", t.TempDir() + "/../../nao-existe-anicli", link + "/nao-existe-anicli"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("a test could delete %s", p)
				}
			}()
			_ = removeAll(p)
		}()
	}
	if err := removeAll(filepath.Join(t.TempDir(), "nada")); err != nil {
		t.Errorf("a test can't delete its own: %v", err)
	}
	if out, err := exec.Command("rclone", "listremotes").CombinedOutput(); err == nil && strings.TrimSpace(string(out)) != "" {
		t.Errorf("a test could reach the user's remotes: %s", out)
	}
}
