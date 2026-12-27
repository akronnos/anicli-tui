package releases

import (
	"os"
	"path/filepath"
	"testing"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/tosho"
)

// TestMain keeps tests away from the user's folders and from the internet:
// those that ask a site serve a stand-in for it.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "anicli-test-releases-")
	if err != nil {
		panic(err)
	}
	for _, v := range []string{"HOME", "ANICLI_CACHE_DIR", "ANICLI_DATA_DIR", "ANICLI_CONFIG_DIR"} {
		_ = os.Setenv(v, dir)
	}
	_ = os.Setenv("RCLONE_CONFIG", filepath.Join(dir, "rclone.conf"))
	const nowhere = "http://127.0.0.1:1"
	seasons.APIURL, tosho.FeedURL, ArmURL, AniZipURL = nowhere, nowhere, nowhere, nowhere
	albums.APIURL, seadex.URL = nowhere, nowhere
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
