package stats

import (
	"fmt"
	"os"
	"testing"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/seasons"
)

// Tests know nothing of the user's lists or backup, and ask nobody.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "anicli-stats-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for _, v := range []string{"HOME", "ANICLI_DATA_DIR", "ANICLI_CONFIG_DIR", "ANICLI_CACHE_DIR"} {
		os.Setenv(v, dir)
	}
	seasons.APIURL = "http://127.0.0.1:1"
	albums.APIURL = "http://127.0.0.1:1"
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
