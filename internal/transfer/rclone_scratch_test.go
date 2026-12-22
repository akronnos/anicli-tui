package transfer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Temporary files in Google Drive's trash still take the user's space, for a
// month.
func TestScratchIsDeletedForGood(t *testing.T) {
	dir := t.TempDir()
	bin, log := filepath.Join(dir, "rclone"), filepath.Join(dir, "calls")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"$*\" >> '"+log+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := NewRcloneScratchSession("gdrive:.anicli-tmp", bin, []string{"--drive-use-trash=true"}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Cleanup()
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	call := strings.Fields(string(raw))
	if len(call) != 4 || call[0] != "purge" || call[2] != "--drive-use-trash=false" || call[3] != s.ScratchDir() {
		t.Errorf("rclone %q", call)
	}
}
