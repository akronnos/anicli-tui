package nyaa

import (
	"os"
	"testing"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seasons"
)

// TestMain points the cache dir at a temporary folder: the engine keeps
// magnet metadata there (metacache.go), and tests must not write to the
// user's cache.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "anicli-test-cache-")
	if err == nil {
		_ = os.Setenv("HOME", dir) // nothing goes to the user's folders
		_ = os.Setenv("ANICLI_CACHE_DIR", dir)
	}
	seasons.APIURL = "http://127.0.0.1:1" // tests that look seasons up serve them
	albums.APIURL = "http://127.0.0.1:1"
	catalog.WorkerURL = "http://127.0.0.1:1"
	seadex.URL = "http://127.0.0.1:1"
	code := m.Run()
	if err == nil {
		_ = os.RemoveAll(dir)
	}
	os.Exit(code)
}
