package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
)

type cachedPeekDisk struct {
	Target     string                `json:"target"`
	CipherSize int64                 `json:"cipher_size"`
	PlainSize  int64                 `json:"plain_size"`
	SaltHex    string                `json:"salt_hex"`
	Entries    []crypto.TarEntryMeta `json:"entries"`
	SavedAt    time.Time             `json:"saved_at"`
}

func peekCachePath(target string, cipherSize int64, saltHex string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("v1|%s|%d|%s", target, cipherSize, saltHex)))
	return filepath.Join(config.CacheDir(), "peek", hex.EncodeToString(sum[:16])+".json")
}

// loadPeekDiskCache loads a previously peeked tar table-of-contents from disk.
// Security: the cache NEVER stores passwords or AES keys; callers MUST verify
// the password against the live archive header + final PKCS#7 padding block via
// crypto.NewRandomAccessDecryptor before calling this helper!
func loadPeekDiskCache(target string, cipherSize, plainSize int64, salt []byte) ([]crypto.TarEntryMeta, bool) {
	if target == "" || cipherSize <= 0 || len(salt) != crypto.SaltSize {
		return nil, false
	}
	saltHex := hex.EncodeToString(salt)
	raw, err := os.ReadFile(peekCachePath(target, cipherSize, saltHex))
	if err != nil {
		return nil, false
	}
	var c cachedPeekDisk
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, false
	}
	if c.Target != target || c.CipherSize != cipherSize || c.PlainSize != plainSize || c.SaltHex != saltHex || len(c.Entries) == 0 {
		return nil, false
	}
	return c.Entries, true
}

func savePeekDiskCache(idx *ArchiveIndex) {
	if idx == nil || idx.Target == "" || idx.CipherSize <= 0 || len(idx.KeyMat.Salt) != crypto.SaltSize || len(idx.Entries) == 0 {
		return
	}
	saltHex := hex.EncodeToString(idx.KeyMat.Salt)
	p := peekCachePath(idx.Target, idx.CipherSize, saltHex)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	writePeekCache(p, cachedPeekDisk{
		Target:     idx.Target,
		CipherSize: idx.CipherSize,
		PlainSize:  idx.PlainSize,
		SaltHex:    saltHex,
		Entries:    idx.Entries,
		SavedAt:    time.Now().UTC(),
	})
}

func writePeekCache(p string, payload cachedPeekDisk) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, p)
}

// peekWalk keeps the entries of an archive that is being walked, for the
// next time to go on from there if this one doesn't get to the end.
type peekWalk struct {
	target                string
	cipherSize, plainSize int64
	salt                  []byte
	entries               []crypto.TarEntryMeta
	unsaved               int
	saved                 time.Time
}

// peekWalkStep is how much of a walk may have to be done again.
const peekWalkStep = 5 * time.Second

func (w *peekWalk) path() string {
	return peekCachePath(w.target, w.cipherSize, hex.EncodeToString(w.salt)) + ".part"
}

func (w *peekWalk) load() {
	raw, err := os.ReadFile(w.path())
	if err != nil {
		return
	}
	var c cachedPeekDisk
	if json.Unmarshal(raw, &c) == nil && c.Target == w.target && c.CipherSize == w.cipherSize && c.PlainSize == w.plainSize {
		w.entries = c.Entries
	}
}

func (w *peekWalk) add(m crypto.TarEntryMeta) {
	w.entries = append(w.entries, m)
	if w.unsaved++; w.saved.IsZero() {
		w.saved = time.Now()
	} else if time.Since(w.saved) > peekWalkStep {
		w.save()
	}
}

func (w *peekWalk) save() {
	if w.unsaved == 0 || w.target == "" || os.MkdirAll(filepath.Dir(w.path()), 0o700) != nil {
		return
	}
	w.unsaved, w.saved = 0, time.Now()
	writePeekCache(w.path(), cachedPeekDisk{Target: w.target, CipherSize: w.cipherSize, PlainSize: w.plainSize, SaltHex: hex.EncodeToString(w.salt), Entries: w.entries, SavedAt: time.Now().UTC()})
}

func (w *peekWalk) forget() {
	w.entries, w.unsaved = nil, 0
	_ = os.Remove(w.path())
}
