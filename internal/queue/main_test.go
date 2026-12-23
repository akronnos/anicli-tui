package queue

import (
	"fmt"
	"os"
	"testing"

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
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
