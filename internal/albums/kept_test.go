package albums

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"anicli-tui/internal/config"
)

func TestKept(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	if Kept("a") != nil {
		t.Error("what nobody kept is there")
	}
	Keep("a", []byte("one"))
	Keep("b", []byte("two"))
	if string(Kept("a")) != "one" || string(Kept("b")) != "two" {
		t.Errorf("%q, %q", Kept("a"), Kept("b"))
	}
	poster := filepath.Join(config.CoversCacheDir(), "anime.jpg")
	old := time.Now().Add(-keptFor - time.Hour)
	if err := errors.Join(os.WriteFile(poster, []byte("x"), 0o600), os.Chtimes(poster, old, old), os.Chtimes(keptPath("a"), old, old)); err != nil {
		t.Fatal(err)
	}
	if Kept("a") != nil {
		t.Error("it is too old")
	}
	Keep("c", []byte("three"))
	if _, err := os.Stat(keptPath("a")); err == nil {
		t.Error("the old one stays")
	}
	if _, err := os.Stat(poster); err != nil || Kept("b") == nil {
		t.Error("others were deleted")
	}
}
