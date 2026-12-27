package archive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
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

// Playback keeps a .tar.enc container open so external video players can seek
// freely inside any entry: each read decrypts only the AES-CBC blocks
// covering the requested plaintext range.
type Playback struct {
	c     *container
	Index *ArchiveIndex
}

// OpenPlayback opens archiveTarget for playback. A cached index is reused
// only while it still matches the live container (openContainer). The
// returned Index may be cached by the caller. Caller MUST call Close.
func OpenPlayback(ctx context.Context, archiveTarget string, opts PlaybackOptions) (*Playback, error) {
	c, err := openContainer(ctx, archiveTarget, containerOptions{
		PeekOptions: PeekOptions{
			Password:    opts.Password,
			RcloneBin:   opts.RcloneBin,
			RcloneFlags: opts.RcloneFlags,
			KnownSize:   opts.KnownSize,
		},
		Index: opts.Index,
	})
	if err != nil {
		return nil, err
	}
	return &Playback{c: c, Index: c.Index}, nil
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
		return nil, i18n.Errorf("offset %d is outside the file %q (%d bytes)", off, e.Path, e.Size)
	}
	return p.c.openEntry(ctx, e, off, nil, nil)
}

// Close releases the underlying files or rclone serve sessions.
func (p *Playback) Close() error {
	if p == nil || p.c == nil {
		return nil
	}
	return p.c.Close()
}

// StatRemotePath reports metadata for a remote (or local) file or folder.
// Unlike StatRemote, folders come back with IsDir set instead of an error.
// What isn't at target any more may be on another of the backup's remotes:
// the entry has the path of now.
func StatRemotePath(ctx context.Context, rcloneBin string, rcloneFlags []string, target string) (RemoteEntry, error) {
	e, err := statRemotePath(ctx, rcloneBin, rcloneFlags, target)
	if err == nil || !isNotFound(err) && !errors.Is(err, os.ErrNotExist) {
		return e, err
	}
	for _, other := range onEachRemote(strings.TrimSpace(target)) {
		if moved, merr := statRemotePath(ctx, rcloneBin, rcloneFlags, other); merr == nil {
			return moved, nil
		}
	}
	return e, err
}

// lsjsonStat asks rclone about a single file or folder. args say what else to
// tell about it.
func lsjsonStat(ctx context.Context, rcloneBin string, rcloneFlags []string, target string, args ...string) (it rcloneLSJSONItem, err error) {
	bin, err := resolveRcloneBin(rcloneBin)
	if err != nil {
		return it, err
	}
	args = slices.Concat([]string{"lsjson", "--stat"}, args, filterReadFlags(rcloneFlags), []string{target})
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := childproc.Run(cmd); err != nil {
		if ctx.Err() != nil {
			return it, ctx.Err()
		}
		if msg := lastReason(stderr.String()); msg != "" {
			return it, i18n.Errorf("rclone lsjson --stat failed: %w (%s)", err, msg)
		}
		return it, i18n.Errorf("rclone lsjson --stat failed: %w", err)
	}
	if err := json.Unmarshal(stdout.Bytes(), &it); err != nil {
		return it, i18n.Errorf("decode rclone's stat: %w", err)
	}
	return it, nil
}

// withMD5 has lsjsonStat tell the MD5 too, which for a file on this device, or
// on a server, reads all of it.
var withMD5 = []string{"--hash", "--hash-type", "md5"}

func statRemotePath(ctx context.Context, rcloneBin string, rcloneFlags []string, target string, args ...string) (RemoteEntry, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return RemoteEntry{}, i18n.Error("empty path")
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
	it, err := lsjsonStat(ctx, rcloneBin, rcloneFlags, target, args...)
	if err != nil {
		return RemoteEntry{}, err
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
		MD5:        it.Hashes.MD5,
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
