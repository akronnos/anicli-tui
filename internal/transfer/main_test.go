package transfer

import (
	"os"
	"testing"
)

// TestMain points the cache dir at a temporary folder: the indexes of the
// containers that tests read are kept there, not in the user's.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "anicli-test-cache-")
	if err == nil {
		_ = os.Setenv("ANICLI_CACHE_DIR", dir)
	}
	code := m.Run()
	if err == nil {
		_ = os.RemoveAll(dir)
	}
	os.Exit(code)
}
