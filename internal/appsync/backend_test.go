package appsync_test

import (
	"bytes"
	"os/exec"
	"testing"

	"anicli-tui/internal/appsync"
	"anicli-tui/internal/archive/drivetest"
)

// What the devices share must open on the others: a damaged one would stop them
// all from syncing.
func TestSyncThatArrivesDamaged(t *testing.T) {
	bin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed")
	}
	d, flags := drivetest.Serve(t)
	b := &appsync.RcloneBackend{RcloneBin: bin, RcloneFlags: flags}
	const target = "gd:.anicli/anicli-sync.tar.enc"
	for _, data := range [][]byte{bytes.Repeat([]byte("one"), 5000), bytes.Repeat([]byte("two"), 5000)} {
		d.Damage(1)
		if err := b.Upload(t.Context(), target, data); err != nil {
			t.Fatal(err)
		}
		if got, err := b.Download(t.Context(), target); err != nil || !bytes.Equal(got, data) || len(d.Paths(false)) != 1 {
			t.Errorf("got %d bytes, %v, of %q", len(got), err, d.Paths(false))
		}
	}
	d.Damage(2)
	if err := b.Upload(t.Context(), target, []byte("three")); err == nil {
		t.Error("damaged twice, and nobody says so")
	}
}
