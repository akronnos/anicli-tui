package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/seasons"
)

// TestMain keeps the commands away from the user's settings, account and
// cache. A small catalog is there already, so that none is downloaded.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "anicli-cli-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("ANICLI_DATA_DIR", filepath.Join(dir, "data"))
	os.Setenv("ANICLI_CONFIG_DIR", filepath.Join(dir, "config"))
	os.Setenv("ANICLI_CACHE_DIR", filepath.Join(dir, "cache"))
	seasons.APIURL = "http://127.0.0.1:1" // tests that look seasons up serve them
	code := 1
	if err := catalog.SaveCache([]catalog.Entry{{ID: 1, Name: "Frieren", Path: "Animes/Letra F", Title: "Frieren"}}); err != nil {
		fmt.Fprintln(os.Stderr, err)
	} else {
		code = m.Run()
	}
	os.RemoveAll(dir)
	os.Exit(code)
}
