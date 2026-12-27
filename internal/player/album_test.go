package player

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/archive"
)

// The cover that came with an album is read from where the album is.
func TestCoverOfAnAlbum(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	pic := jpegOf(t, 10)
	files := map[string][]byte{
		"Show/1.mkv": pattern(3000, 1), "Show/OST/A/1.mp3": song(100), "Show/OST/A/cover.jpg": pic,
		"Show/OST/B/1.mp3": song(100), "Show/OST/[C]/CD1/1.mp3": song(100), "Show/OST/[C]/folder.jpg": pic,
		"Show/OST/D/CD2/1.mp3": song(100), "Show/OST/D/CD1/1.mp3": song(100), "Show/OST/D/CD1/folder.jpg": pic,
		"Show/OST/E/CD1/1.mp3": song(100), "Show/OST/E/Bonus/cover.jpg": pic,
	}
	names := []string{"Show/1.mkv", "Show/OST/A/1.mp3", "Show/OST/A/cover.jpg", "Show/OST/B/1.mp3", "Show/OST/[C]/CD1/1.mp3", "Show/OST/[C]/folder.jpg",
		"Show/OST/D/CD2/1.mp3", "Show/OST/D/CD1/1.mp3", "Show/OST/D/CD1/folder.jpg", "Show/OST/E/CD1/1.mp3", "Show/OST/E/Bonus/cover.jpg"}
	p := filepath.Join(t.TempDir(), "Show.tar.enc")
	buildArchive(t, p, "pw", names, files)
	idx, err := archive.Peek(t.Context(), p, archive.PeekOptions{Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	cloud := anitsutest.Serve(t, files)
	box := NewContainer(t.Context(), idx, ResolveOptions{Password: "pw"})
	for dir, has := range map[string]bool{"Show/OST/A": true, "Show/OST/B": false, "Show/OST/[C]/CD1": true, "Show/OST/[C]": true, "Show/OST/D": true, "Show/OST/E": false, "Show/OST": false, "Show": false} {
		inside, err := box.Cover(t.Context(), dir)
		if err != nil || bytes.Equal(inside, pic) != has || inside != nil && !has {
			t.Errorf("%s in a container: %d bytes, %v", dir, len(inside), err)
		}
		over, err := CloudCover(t.Context(), cloud.Client, dir+"/")
		if err != nil || bytes.Equal(over, pic) != has || over != nil && !has {
			t.Errorf("%s in the cloud: %d bytes, %v", dir, len(over), err)
		}
	}
	if _, err := CloudCover(t.Context(), cloud.Client, "Nowhere"); err == nil {
		t.Error("a folder that isn't there has no error")
	}

	// It stays open for the next one, until it is closed.
	first := box.pb
	if _, err := box.Cover(t.Context(), "Show/OST/A"); err != nil || first == nil || box.pb != first {
		t.Errorf("it was opened again: %v", err)
	}
	box.Close()
	if _, err := box.Cover(t.Context(), "Show/OST/A"); err == nil || box.pb != nil {
		t.Errorf("after it was closed: %v", err)
	}

	// It is opened only for a picture.
	if err := os.Rename(p, p+".away"); err != nil {
		t.Fatal(err)
	}
	box = NewContainer(t.Context(), idx, ResolveOptions{Password: "pw"})
	defer func() { box.Close() }()
	if pic, err := box.Cover(t.Context(), "Show/OST/B"); pic != nil || err != nil || box.opening != nil {
		t.Errorf("without a picture: %v", err)
	}
	if _, err := box.Cover(t.Context(), "Show/OST/A"); err == nil {
		t.Error("one that isn't there has no error")
	}
	if err := os.Rename(p+".away", p); err != nil {
		t.Fatal(err)
	}
	if got, err := box.Cover(t.Context(), "Show/OST/A"); err != nil || !bytes.Equal(got, pic) {
		t.Errorf("once it is there: %d bytes, %v", len(got), err)
	}
	box.Close()
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	// One that was replaced meanwhile isn't read where the picture was.
	files["Show/OST/A/cover.jpg"] = append(bytes.Clone(pic), make([]byte, 5000)...)
	buildArchive(t, p, "pw", names[1:], files)
	box = NewContainer(t.Context(), idx, ResolveOptions{Password: "pw"})
	if got, err := box.Cover(t.Context(), "Show/OST/A"); err == nil || !strings.Contains(err.Error(), "pictures") {
		t.Errorf("a changed container: %d bytes, %v", len(got), err)
	}
}

// Who doesn't wait for a container to open leaves it to the next one, and closing
// it meanwhile leaves nothing open.
func TestContainerOpensForAll(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	pic := jpegOf(t, 10)
	p := filepath.Join(t.TempDir(), "Show.tar.enc")
	files := map[string][]byte{"Show/OST/A/1.mp3": song(100), "Show/OST/A/cover.jpg": pic}
	buildArchive(t, p, "pw", []string{"Show/OST/A/1.mp3", "Show/OST/A/cover.jpg"}, files)
	idx, err := archive.Peek(t.Context(), p, archive.PeekOptions{Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	box := NewContainer(t.Context(), idx, ResolveOptions{Password: "pw"})
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := box.open(gone); err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("given up: %v", err)
	}
	if got, err := box.Cover(t.Context(), "Show/OST/A"); err != nil || !bytes.Equal(got, pic) {
		t.Errorf("the next one: %d bytes, %v", len(got), err)
	}
	box.Close()

	box = NewContainer(t.Context(), idx, ResolveOptions{Password: "pw"})
	_, _ = box.open(gone)
	box.Close()
	<-box.opening
	if pb, err := box.open(t.Context()); err == nil || pb != nil {
		t.Errorf("it is open after it was closed: %v", err)
	}
}
