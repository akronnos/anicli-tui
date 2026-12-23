package queue

import (
	"fmt"
	"os"
	"testing"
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
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
