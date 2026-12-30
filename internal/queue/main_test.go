package queue

import (
	"fmt"
	"os"
	"testing"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seasons"
)

// TestMain gives the jobs that tests run a home of their own: nothing goes to
// the user's folders.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "anicli-queue-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("HOME", dir)
	seasons.APIURL = "http://127.0.0.1:1" // tests that look seasons up serve them
	albums.APIURL = "http://127.0.0.1:1"
	catalog.WorkerURL = "http://127.0.0.1:1"
	seadex.URL = "http://127.0.0.1:1"
	nyaa.NoSwarms = true // nobody on the network is asked for what tests make up
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
