package backup

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "anicli-test-cache-")
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "rclone.conf"), nil, 0o600)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("HOME", dir) // nothing goes to the user's folders
	os.Setenv("ANICLI_CACHE_DIR", dir)
	os.Setenv("RCLONE_CONFIG", filepath.Join(dir, "rclone.conf")) // never the user's remotes
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
