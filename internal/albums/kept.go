package albums

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"time"

	"anicli-tui/internal/config"
)

// The pictures of albums that were shown are kept for a while, as they come
// from far. key tells whose they are.

const (
	keptFor    = 30 * 24 * time.Hour // another may have taken its place
	keptPrefix = "album-"
)

func keptPath(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(config.CoversCacheDir(), keptPrefix+hex.EncodeToString(sum[:12]))
}

// Kept is a picture that Keep was given, or nil.
func Kept(key string) []byte {
	p := keptPath(key)
	if fi, err := os.Stat(p); err != nil || time.Since(fi.ModTime()) > keptFor {
		return nil
	}
	pic, _ := os.ReadFile(p)
	return pic
}

// Keep keeps a picture, and deletes those that are too old.
func Keep(key string, pic []byte) {
	p := keptPath(key)
	if config.WriteFileSecure(p, pic) != nil {
		return
	}
	dir := filepath.Dir(p)
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		if !strings.HasPrefix(f.Name(), keptPrefix) {
			continue
		}
		if fi, err := f.Info(); err == nil && time.Since(fi.ModTime()) > keptFor {
			_ = os.Remove(filepath.Join(dir, f.Name()))
		}
	}
}
