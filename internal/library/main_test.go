package library

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/player"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seasons"
)

// TestMain keeps tests away from the user's folders, from Nyaa and from its
// swarms.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "anicli-test-cache-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("HOME", dir)
	seasons.APIURL = "http://127.0.0.1:1"
	albums.APIURL = "http://127.0.0.1:1"
	catalog.WorkerURL = "http://127.0.0.1:1"
	seadex.URL = "http://127.0.0.1:1"
	site := httptest.NewServer(http.NotFoundHandler())
	testTorrents = func(_ string, opts *player.ResolveOptions) {
		opts.DisableTorrentNet = true
		if opts.NyaaBaseURL == "" {
			opts.NyaaBaseURL = site.URL
		}
	}
	nyaa.NoSwarms = true // nobody on the network is asked for what tests make up
	code := m.Run()
	site.Close()
	os.RemoveAll(dir)
	os.Exit(code)
}
