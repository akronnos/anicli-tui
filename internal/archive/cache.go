package archive

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
)

type cachedPeekDisk struct {
	CipherSize int64                 `json:"cipher_size"`
	PlainSize  int64                 `json:"plain_size"`
	SaltHex    string                `json:"salt_hex"`
	Entries    []crypto.TarEntryMeta `json:"entries"`
	SavedAt    time.Time             `json:"saved_at"`
}

// peekCachePath goes by what a file is, its size and its salt, and not by
// where it is: without an index of its own, one that was renamed or moved
// would take minutes to read again.
func peekCachePath(cipherSize int64, saltHex string) string {
	return filepath.Join(config.CacheDir(), "indexes", fmt.Sprintf("%s-%d.json", saltHex, cipherSize))
}

var adoptOnce sync.Once

// readPeekCache reads what is kept in p.
func readPeekCache(p string) (c cachedPeekDisk, ok bool) {
	adoptOnce.Do(adoptOldIndexes)
	raw, err := os.ReadFile(p)
	return c, err == nil && json.Unmarshal(raw, &c) == nil
}

// adoptOldIndexes takes in what earlier versions kept by path.
func adoptOldIndexes() {
	dir := filepath.Join(config.CacheDir(), "peek")
	files, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, f := range files {
		p := filepath.Join(dir, f.Name())
		raw, err := os.ReadFile(p)
		var c cachedPeekDisk
		if err != nil || json.Unmarshal(raw, &c) != nil {
			continue
		}
		if salt, err := hex.DecodeString(c.SaltHex); err != nil || len(salt) != crypto.SaltSize {
			continue
		}
		to := peekCachePath(c.CipherSize, c.SaltHex)
		if strings.HasSuffix(f.Name(), ".part") {
			to += ".part"
		}
		if _, err := os.Stat(to); err != nil && os.MkdirAll(filepath.Dir(to), 0o700) == nil {
			_ = os.Rename(p, to)
		}
	}
	_ = os.RemoveAll(dir)
}

// loadPeekDiskCache loads a previously peeked tar table-of-contents from disk.
// Security: the cache NEVER stores passwords or AES keys; callers MUST verify
// the password against the live archive header + final PKCS#7 padding block via
// crypto.NewRandomAccessDecryptor before calling this helper!
func loadPeekDiskCache(cipherSize, plainSize int64, salt []byte) ([]crypto.TarEntryMeta, bool) {
	if cipherSize <= 0 || len(salt) != crypto.SaltSize {
		return nil, false
	}
	saltHex := hex.EncodeToString(salt)
	c, ok := readPeekCache(peekCachePath(cipherSize, saltHex))
	if !ok || c.CipherSize != cipherSize || c.PlainSize != plainSize || c.SaltHex != saltHex || len(c.Entries) == 0 {
		return nil, false
	}
	return c.Entries, true
}

func savePeekDiskCache(idx *ArchiveIndex) {
	if idx == nil || idx.CipherSize <= 0 || len(idx.KeyMat.Salt) != crypto.SaltSize || len(idx.Entries) == 0 {
		return
	}
	saltHex := hex.EncodeToString(idx.KeyMat.Salt)
	p := peekCachePath(idx.CipherSize, saltHex)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	writePeekCache(p, cachedPeekDisk{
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
	cipherSize, plainSize int64
	salt                  []byte
	entries               []crypto.TarEntryMeta
	unsaved               int
	saved                 time.Time
}

// peekWalkStep is how much of a walk may have to be done again.
const peekWalkStep = 5 * time.Second

func (w *peekWalk) path() string {
	return peekCachePath(w.cipherSize, hex.EncodeToString(w.salt)) + ".part"
}

func (w *peekWalk) load() {
	if c, ok := readPeekCache(w.path()); ok && c.CipherSize == w.cipherSize && c.PlainSize == w.plainSize {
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
	if w.unsaved == 0 || os.MkdirAll(filepath.Dir(w.path()), 0o700) != nil {
		return
	}
	w.unsaved, w.saved = 0, time.Now()
	writePeekCache(w.path(), cachedPeekDisk{CipherSize: w.cipherSize, PlainSize: w.plainSize, SaltHex: hex.EncodeToString(w.salt), Entries: w.entries, SavedAt: time.Now().UTC()})
}

func (w *peekWalk) forget() {
	w.entries, w.unsaved = nil, 0
	_ = os.Remove(w.path())
}
