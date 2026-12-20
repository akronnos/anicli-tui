package archive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/crypto"
)

// PlaybackOptions configures random-access playback of entries inside a
// .tar.enc container (local file or rclone remote) for external players.
type PlaybackOptions struct {
	Password    string
	Index       *ArchiveIndex // optional cached peek index; validated against the live container
	KnownSize   int64
	RcloneBin   string
	RcloneFlags []string
}

// Playback keeps one stream-mode source open for a .tar.enc container so
// external video players can seek freely inside any entry: each read
// decrypts only the AES-CBC blocks covering the requested plaintext range.
type Playback struct {
	src   *RemoteSource
	Index *ArchiveIndex
}

// OpenPlayback opens archiveTarget for playback. A cached index is reused
// only while it still matches the live container (same salt and size); a
// re-uploaded container is re-peeked so stale offsets never decrypt garbage.
// The returned Index may be cached by the caller. Caller MUST call Close.
func OpenPlayback(ctx context.Context, archiveTarget string, opts PlaybackOptions) (*Playback, error) {
	if opts.Password == "" {
		return nil, crypto.ErrEmptyPassword
	}
	peek := func(knownSize int64) (*ArchiveIndex, error) {
		return Peek(ctx, archiveTarget, PeekOptions{
			Password:    opts.Password,
			RcloneBin:   opts.RcloneBin,
			RcloneFlags: opts.RcloneFlags,
			KnownSize:   knownSize,
		})
	}
	idx := opts.Index
	if idx != nil && (len(idx.KeyMat.Key) != 32 || len(idx.KeyMat.Salt) != crypto.SaltSize || idx.CipherSize <= 0) {
		idx = nil // no usable key material (e.g. decoded from JSON): re-derive via peek
	}
	if idx == nil {
		// Peek runs on a small-chunk serve session (fast tar header jumps)
		// and benefits from the verified on-disk index cache.
		peeked, err := peek(opts.KnownSize)
		if err != nil {
			return nil, err
		}
		idx = peeked
	}
	open := func(size int64) (*RemoteSource, error) {
		return openRemoteSourceForMode(ctx, archiveTarget, opts.RcloneBin, opts.RcloneFlags, size, openModeStream, serveProbeBytes)
	}
	src, err := open(idx.CipherSize)
	if err != nil {
		return nil, err
	}
	if !indexMatchesSource(ctx, src, idx) {
		_ = src.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		peeked, perr := peek(0) // fresh stat: the cached size may be stale too
		if perr != nil {
			return nil, perr
		}
		idx = peeked
		if src, err = open(idx.CipherSize); err != nil {
			return nil, err
		}
		if !indexMatchesSource(ctx, src, idx) {
			_ = src.Close()
			return nil, errors.New("o contêiner mudou durante a abertura; tente novamente")
		}
	}
	return &Playback{src: src, Index: idx}, nil
}

// Entries returns the regular-file entries matching selectors (all when empty).
func (p *Playback) Entries(selectors ...string) []crypto.TarEntryMeta {
	if p == nil || p.Index == nil {
		return nil
	}
	return FilterEntries(p.Index.Entries, selectors)
}

// OpenEntryAt opens a decrypted sequential reader for entry e starting at
// plaintext offset off within the entry. A single resumable range request
// per call keeps time-to-first-byte low when a player seeks.
func (p *Playback) OpenEntryAt(ctx context.Context, e crypto.TarEntryMeta, off int64) (io.ReadCloser, error) {
	if off < 0 || off > e.Size {
		return nil, fmt.Errorf("offset %d fora do arquivo %q (%d bytes)", off, e.Path, e.Size)
	}
	if off == e.Size {
		return io.NopCloser(strings.NewReader("")), nil
	}
	return openArchiveEntryReader(ctx, p.src, p.Index.KeyMat, e.DataOffset+off, e.Size-off, RemoteStreamOptions{Threads: 1})
}

// Close releases the underlying source (local file or rclone serve session).
func (p *Playback) Close() error {
	if p == nil || p.src == nil {
		return nil
	}
	return p.src.Close()
}

// StatRemotePath reports metadata for a remote (or local) file or folder.
// Unlike StatRemote, folders come back with IsDir set instead of an error.
func StatRemotePath(ctx context.Context, rcloneBin string, rcloneFlags []string, target string) (RemoteEntry, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return RemoteEntry{}, errors.New("caminho vazio")
	}
	if !IsRcloneRemotePath(target) {
		info, err := os.Stat(target)
		if err != nil {
			return RemoteEntry{}, err
		}
		return RemoteEntry{
			Name:       info.Name(),
			RelPath:    info.Name(),
			RemotePath: target,
			Size:       info.Size(),
			ModTime:    info.ModTime(),
			IsDir:      info.IsDir(),
			IsArchive:  !info.IsDir() && IsArchiveName(info.Name()),
		}, nil
	}
	bin, err := resolveRcloneBin(rcloneBin)
	if err != nil {
		return RemoteEntry{}, err
	}
	args := append([]string{"lsjson", "--stat"}, filterReadFlags(rcloneFlags)...)
	args = append(args, target)
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := childproc.Run(cmd); err != nil {
		if ctx.Err() != nil {
			return RemoteEntry{}, ctx.Err()
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return RemoteEntry{}, fmt.Errorf("rclone lsjson --stat falhou: %w (%s)", err, msg)
		}
		return RemoteEntry{}, fmt.Errorf("rclone lsjson --stat falhou: %w", err)
	}
	var it rcloneLSJSONItem
	if err := json.Unmarshal(stdout.Bytes(), &it); err != nil {
		return RemoteEntry{}, fmt.Errorf("decodificar stat do rclone: %w", err)
	}
	name := it.Name
	if name == "" {
		_, name = SplitRemoteParent(target)
	}
	return RemoteEntry{
		Name:       name,
		RelPath:    name,
		RemotePath: target,
		Size:       it.Size,
		ModTime:    parseRcloneTime(it.ModTime),
		IsDir:      it.IsDir,
		IsArchive:  !it.IsDir && IsArchiveName(name),
	}, nil
}

// IsRcloneRemotePath reports whether s names an rclone remote path such as
// "gdrive:Animes/x.mkv" or ":local:/tmp/x". The colon must precede any slash,
// so Anitsu paths like "Animes/Letra R/Re:Zero" are never mistaken for
// remotes; URL schemes, aniCLI target prefixes and Windows drive letters are
// excluded too.
func IsRcloneRemotePath(s string) bool {
	spec, _, ok := splitRcloneRemoteSpec(s)
	if !ok {
		return false
	}
	switch strings.ToLower(spec) {
	case "http:", "https:", "ftp:", "file:", "magnet:", "worldsub:", "local:", "remote:", "nyaa:", "mkdir:":
		return false
	}
	if runtime.GOOS == "windows" && len(spec) == 2 {
		return false // "C:" drive letter
	}
	return true
}
