package nyaa

import (
	"os"
	"testing"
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
	code := m.Run()
	if err == nil {
		_ = os.RemoveAll(dir)
	}
	os.Exit(code)
}
