package albums

import (
	"os"
	"testing"
)

// No test asks Apple, or changes what the user's aniCLI remembers.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "albums-test-")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", home)
	os.Setenv("ANICLI_CACHE_DIR", home)
	APIURL = "http://127.0.0.1:1"
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}
