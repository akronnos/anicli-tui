package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/releases"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/tosho"
)

// TestMain keeps the commands away from the user's settings, account and
// cache. A small catalog is there already, so that none is downloaded.
func TestMain(m *testing.M) {
	nyaa.NoSwarms = true // nobody on the network is asked for what tests make up
	albums.APIURL = "http://127.0.0.1:1"
	catalog.WorkerURL = "http://127.0.0.1:1"
	if os.Getenv("ANICLI_TESTS") != "" { // started by a test, whose folder it has
		os.Exit(m.Run())
	}
	os.Setenv("ANICLI_TESTS", "1")
	dir, err := os.MkdirTemp("", "anicli-cli-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("HOME", dir) // nothing goes to the user's folders
	os.Setenv("ANICLI_DATA_DIR", filepath.Join(dir, "data"))
	os.Setenv("ANICLI_CONFIG_DIR", filepath.Join(dir, "config"))
	os.Setenv("ANICLI_CACHE_DIR", filepath.Join(dir, "cache"))
	os.Setenv("RCLONE_CONFIG", filepath.Join(dir, "rclone.conf")) // never the user's remotes
	if err := os.WriteFile(filepath.Join(dir, "rclone.conf"), nil, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// Tests that ask these serve them.
	seasons.APIURL, tosho.FeedURL, releases.ArmURL, releases.AniZipURL = "http://127.0.0.1:1", "http://127.0.0.1:1", "http://127.0.0.1:1", "http://127.0.0.1:1"
	seadex.URL = "http://127.0.0.1:1"
	releasePause = time.Nanosecond
	code := 1
	if err := catalog.SaveCache([]catalog.Entry{{ID: 1, Name: "Frieren", Path: "Animes/Letra F", Title: "Frieren"}}); err != nil {
		fmt.Fprintln(os.Stderr, err)
	} else {
		code = m.Run()
	}
	os.RemoveAll(dir)
	os.Exit(code)
}
