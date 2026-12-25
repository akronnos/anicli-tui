package albums

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"anicli-tui/internal/config"
)

// What was found is kept, so that going on with a download, or restoring
// again, asks nothing. When the time runs out in the middle, what was asked in
// vain is too, and the next search goes on from there.
const (
	foundTTL   = 180 * 24 * time.Hour
	missingTTL = 14 * 24 * time.Hour // the store may get it
	// cacheVersion changes with the rules of pick.
	cacheVersion = 1
)

// remembered is what was found for an album: its cover, or none.
type remembered struct {
	Cover string `json:"cover,omitempty"`
	At    int64  `json:"at"`
}

func (r remembered) expired() bool {
	ttl := foundTTL
	if r.Cover == "" {
		ttl = missingTTL
	}
	return time.Since(time.Unix(r.At, 0)) > ttl
}

// key tells an album of an anime from others, or what a term told of it.
func (a Album) key(names []string, term string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d %q %q %q %d %d-%d %q", cacheVersion, names, a.Names, a.Artist, a.Songs, a.Year, a.Month, term))
	return hex.EncodeToString(sum[:12])
}

var cacheMu sync.Mutex

func cachePath() string { return filepath.Join(config.CacheDir(), "albums.json") }

func loadCache() map[string]remembered {
	out := make(map[string]remembered)
	if raw, err := os.ReadFile(cachePath()); err == nil && json.Unmarshal(raw, &out) != nil {
		return make(map[string]remembered)
	}
	for k, r := range out {
		if r.expired() {
			delete(out, k)
		}
	}
	return out
}

func saveCache(learned map[string]remembered) {
	if len(learned) == 0 {
		return
	}
	cacheMu.Lock()
	defer cacheMu.Unlock()
	all := loadCache()
	for k, r := range learned {
		all[k] = r
	}
	if raw, err := json.Marshal(all); err == nil {
		_ = config.WriteFileSecure(cachePath(), raw)
	}
}
