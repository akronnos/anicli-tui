package archive_test

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"testing"

	"anicli-tui/internal/archive"
)

func TestOpenPlaybackSeeksInsideEntriesAndHealsStaleIndex(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	arch := filepath.Join(t.TempDir(), "Show.tar.enc")
	ep1 := makePattern(300_000, 3)
	ep2 := makePattern(123_457, 9)
	order := []string{"Show/ep01.mkv", "Show/ep02.mkv"}
	buildTestArchiveFile(t, arch, "pw", map[string][]byte{order[0]: ep1, order[1]: ep2}, order)

	ctx := context.Background()
	if _, err := archive.OpenPlayback(ctx, arch, archive.PlaybackOptions{}); err == nil {
		t.Fatalf("expected an error without password")
	}
	pb, err := archive.OpenPlayback(ctx, arch, archive.PlaybackOptions{Password: "pw"})
	if err != nil {
		t.Fatalf("OpenPlayback: %v", err)
	}
	defer pb.Close()
	if n := len(pb.Entries()); n != 2 {
		t.Fatalf("expected 2 entries, got %d", n)
	}
	entries := pb.Entries("Show/ep02.mkv")
	if len(entries) != 1 {
		t.Fatalf("expected exactly ep02, got %+v", entries)
	}
	// Offsets straddling AES block (16 B) and read-buffer boundaries.
	for _, off := range []int64{0, 1, 15, 16, 17, 4095, 70_001, int64(len(ep2)) - 7, int64(len(ep2))} {
		rc, err := pb.OpenEntryAt(ctx, entries[0], off)
		if err != nil {
			t.Fatalf("OpenEntryAt(%d): %v", off, err)
		}
		got, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil || !bytes.Equal(got, ep2[off:]) {
			t.Fatalf("OpenEntryAt(%d) mismatch (err=%v, len=%d want %d)", off, err, len(got), len(ep2)-int(off))
		}
	}
	if _, err := pb.OpenEntryAt(ctx, entries[0], int64(len(ep2))+1); err == nil {
		t.Fatalf("expected an error for an offset past the entry end")
	}

	// Re-upload under the same name (fresh salt, new layout): a stale cached
	// index must be detected and re-peeked instead of decrypting garbage.
	stale := pb.Index
	buildTestArchiveFile(t, arch, "pw", map[string][]byte{order[0]: ep2, order[1]: ep1}, order)
	pb2, err := archive.OpenPlayback(ctx, arch, archive.PlaybackOptions{Password: "pw", Index: stale})
	if err != nil {
		t.Fatalf("OpenPlayback with stale index: %v", err)
	}
	defer pb2.Close()
	if pb2.Index == stale {
		t.Fatalf("expected the stale index to be replaced")
	}
	e2 := pb2.Entries("Show/ep02.mkv")
	if len(e2) != 1 {
		t.Fatalf("expected ep02 after re-upload, got %+v", e2)
	}
	rc, err := pb2.OpenEntryAt(ctx, e2[0], 0)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, ep1) {
		t.Fatalf("re-uploaded entry mismatch: len=%d want %d", len(got), len(ep1))
	}
}

func TestIsRcloneRemotePath(t *testing.T) {
	for s, want := range map[string]bool{
		"gdrive:Animes/x.mkv":           true,
		":local:/tmp/x":                 true,
		"Animes/Letra R/Re:Zero/ep.mkv": false,
		"https://example.com/a.mkv":     false,
		"worldsub:/0:/Animes":           false,
		"remote:gdrive:x.tar.enc|ep":    false,
		"/sdcard/Re:Zero.mkv":           false,
	} {
		if got := archive.IsRcloneRemotePath(s); got != want {
			t.Errorf("IsRcloneRemotePath(%q) = %v, want %v", s, got, want)
		}
	}
}
