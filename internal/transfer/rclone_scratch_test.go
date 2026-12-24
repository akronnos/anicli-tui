package transfer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

// What rclone says while it sends a file is over with it, so that it doesn't
// hide what comes next.
func TestScratchTellsWhatRcloneSays(t *testing.T) {
	dir := t.TempDir()
	bin, ep := filepath.Join(dir, "rclone"), filepath.Join(dir, "ep.mkv")
	script := "#!/bin/sh\n[ $1 = version ] && { echo rclone v1.76.1; exit; }\ncat > /dev/null\necho '2026/12/22 10:00:00 NOTICE: Too many requests.' >&2\n" +
		"while [ ! -e '" + dir + "/go' ]; do sleep 0.05; done\n"
	for name, data := range map[string]string{bin: script, ep: "um"} {
		if err := os.WriteFile(name, []byte(data), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tr, done := NewTracker("", nil), make(chan error, 1)
	s, err := NewRcloneScratchSession("gdrive:.anicli-tmp", bin, nil, "", tr)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _, err := s.StageEncodedFile(t.Context(), ep, "enc-0.mkv", "Show/ep.mkv")
		done <- err
	}()
	for end := time.Now().Add(20 * time.Second); tr.Snapshot().Activity != "rclone: NOTICE: Too many requests."; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("told %q", tr.Snapshot().Activity)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := tr.Snapshot().Activity; got != "temp_remote: enviando Show/ep.mkv" {
		t.Errorf("then told %q", got)
	}
}
