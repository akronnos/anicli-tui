package archive

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seasons"
)

// TestMain points the cache dir at a temporary folder: the indexes of the
// containers that tests read are kept there, not in the user's.
func TestMain(m *testing.M) {
	nyaa.NoSwarms = true                 // nobody on the network is asked for what tests make up
	if os.Getenv("ANICLI_TESTS") != "" { // started by a test, whose folder it has
		os.Exit(m.Run())
	}
	os.Setenv("ANICLI_TESTS", "1")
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
	seasons.APIURL = "http://127.0.0.1:1"                         // tests that look seasons up serve them
	albums.APIURL = "http://127.0.0.1:1"
	catalog.WorkerURL = "http://127.0.0.1:1"
	seadex.URL = "http://127.0.0.1:1"
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
