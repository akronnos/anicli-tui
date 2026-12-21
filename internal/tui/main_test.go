package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Models keep what they do in the data folder (the queue, what was
// watched): tests keep theirs away from the real one.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "anicli-tui-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("ANICLI_DATA_DIR", filepath.Join(dir, "data"))
	os.Setenv("ANICLI_CONFIG_DIR", filepath.Join(dir, "config"))
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
