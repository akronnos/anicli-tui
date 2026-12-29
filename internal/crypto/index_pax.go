package crypto

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"io"
	"strings"
	"time"
)

const (
	// ArchiveIndexPAXKey uses the POSIX.1-2001 standard "comment" PAX global
	// header keyword, which GNU/BSD tar silently ignores (zero extra files or
	// stderr warnings during `openssl enc -d ... | tar -xf -`).
	ArchiveIndexPAXKey    = "comment"
	ArchiveIndexPAXPrefix = "ANICLI-IDX-V1:"
	MaxArchiveIndexPAXLen = 512 * 1024 // well below archive/tar's 1 MiB special-header cap
)

type compactIndexEntry struct {
	P string `json:"p"`           // normalized relative path inside tar
	S int64  `json:"s"`           // uncompressed file payload size in bytes
	O int64  `json:"o"`           // payload offset relative to end of PAX global header
	T int64  `json:"t,omitempty"` // ModTime unix timestamp (UTC seconds)
	D bool   `json:"d,omitempty"` // IsDir
	W string `json:"w,omitempty"` // Was
}

// EncodeArchiveIndexPAX encodes a slice of tar entries (whose DataOffset fields
// are relative to the byte immediately following the PAX global header) into a
// compressed ASCII PAX record value. Returns ("", nil) if the encoded index
// exceeds MaxArchiveIndexPAXLen.
func EncodeArchiveIndexPAX(entries []TarEntryMeta) (string, error) {
	if len(entries) == 0 {
		return "", nil
	}
	compact := make([]compactIndexEntry, len(entries))
	for i, e := range entries {
		var modUnix int64
		if !e.ModTime.IsZero() {
			modUnix = e.ModTime.UTC().Unix()
		}
		compact[i] = compactIndexEntry{
			P: e.Path,
			S: e.Size,
			O: e.DataOffset,
			T: modUnix,
			D: e.IsDir,
			W: e.Was,
		}
	}
	rawJSON, err := json.Marshal(compact)
	if err != nil {
		return "", err
	}
	var gzBuf bytes.Buffer
	gzw, err := gzip.NewWriterLevel(&gzBuf, gzip.BestCompression)
	if err != nil {
		return "", err
	}
	if _, err := gzw.Write(rawJSON); err != nil {
		_ = gzw.Close()
		return "", err
	}
	if err := gzw.Close(); err != nil {
		return "", err
	}
	encoded := ArchiveIndexPAXPrefix + base64.StdEncoding.EncodeToString(gzBuf.Bytes())
	if len(encoded) > MaxArchiveIndexPAXLen {
		return "", nil
	}
	return encoded, nil
}

type paxByteCounter int64

func (c *paxByteCounter) Write(p []byte) (int, error) {
	*c += paxByteCounter(len(p))
	return len(p), nil
}

// NewArchiveIndexPAXHeader builds a POSIX PAX global extended header carrying
// the compressed table-of-contents and returns both the header and the exact
// number of tar bytes `tar.Writer.WriteHeader` will emit for it.
func NewArchiveIndexPAXHeader(entries []TarEntryMeta) (*tar.Header, int64, error) {
	encoded, err := EncodeArchiveIndexPAX(entries)
	if err != nil || encoded == "" {
		return nil, 0, err
	}
	hdr := &tar.Header{
		Typeflag: tar.TypeXGlobalHeader,
		Format:   tar.FormatPAX,
		PAXRecords: map[string]string{
			ArchiveIndexPAXKey: encoded,
		},
	}
	var cnt paxByteCounter
	tw := tar.NewWriter(&cnt)
	if err := tw.WriteHeader(hdr); err != nil {
		return nil, 0, err
	}
	if err := tw.Flush(); err != nil {
		return nil, 0, err
	}
	return hdr, int64(cnt), nil
}

// DecodeArchiveIndexPAX attempts to decode an embedded AniCLI index from a
// tar.TypeXGlobalHeader returned at the start of an archive, shifting each
// stored relative DataOffset by baseOffset (the byte offset immediately after
// the PAX global header). Returns (nil, false) for non-AniCLI global headers.
func DecodeArchiveIndexPAX(hdr *tar.Header, baseOffset int64) ([]TarEntryMeta, bool) {
	if hdr == nil || hdr.Typeflag != tar.TypeXGlobalHeader || len(hdr.PAXRecords) == 0 || baseOffset < 0 {
		return nil, false
	}
	raw, ok := hdr.PAXRecords[ArchiveIndexPAXKey]
	if !ok || !strings.HasPrefix(raw, ArchiveIndexPAXPrefix) {
		return nil, false
	}
	gzBytes, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(raw, ArchiveIndexPAXPrefix))
	if err != nil {
		return nil, false
	}
	gzr, err := gzip.NewReader(bytes.NewReader(gzBytes))
	if err != nil {
		return nil, false
	}
	defer gzr.Close()

	// Cap decompressed JSON to 32 MiB to defend against crafted archives.
	rawJSON, err := io.ReadAll(io.LimitReader(gzr, 32*1024*1024+1))
	if err != nil || len(rawJSON) > 32*1024*1024 {
		return nil, false
	}
	var compact []compactIndexEntry
	if err := json.Unmarshal(rawJSON, &compact); err != nil || len(compact) == 0 {
		return nil, false
	}
	entries := make([]TarEntryMeta, 0, len(compact))
	for _, c := range compact {
		cleanPath := strings.Trim(strings.ReplaceAll(c.P, "\\", "/"), "/")
		if cleanPath == "" || c.S < 0 || c.O < 0 {
			return nil, false
		}
		var modTime time.Time
		if c.T != 0 {
			modTime = time.Unix(c.T, 0).UTC()
		}
		sz := c.S
		if c.D {
			sz = 0
		}
		entries = append(entries, TarEntryMeta{
			Path:       cleanPath,
			Size:       sz,
			ModTime:    modTime,
			IsDir:      c.D,
			DataOffset: baseOffset + c.O,
			Was:        c.W,
		})
	}
	return entries, true
}
