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
	payload := cachedPeekDisk{
		Target:     idx.Target,
		CipherSize: idx.CipherSize,
		PlainSize:  idx.PlainSize,
		SaltHex:    saltHex,
		Entries:    idx.Entries,
		SavedAt:    time.Now().UTC(),
	}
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
