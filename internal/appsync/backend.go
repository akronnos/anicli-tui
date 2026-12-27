package appsync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
)

const SyncArchiveFilename = "anicli-sync.tar.enc"

var ErrRemoteNotFound = i18n.Error("there is no sync package on the remote yet")

type RemoteStat struct {
	Size    int64
	ModTime time.Time
	MD5     string // "" if the remote doesn't tell it
}

func (s RemoteStat) same(o RemoteStat) bool {
	if s.MD5 != "" && o.MD5 != "" {
		return s.MD5 == o.MD5
	}
	return s.Size == o.Size && s.ModTime.Equal(o.ModTime)
}

// RemoteBackend abstracts remote object inspection, download, and upload.
// By default RcloneBackend executes rclone lsjson / cat / rcat; tests can swap
// in an in-memory implementation or use :local: via RcloneBackend.
type RemoteBackend interface {
	Stat(ctx context.Context, target string) (RemoteStat, error)
	Download(ctx context.Context, target string) ([]byte, error)
	Upload(ctx context.Context, target string, ciphertext []byte) error
}

// ResolveSyncTarget resolves the remote `.tar.enc` path and display base dir:
//   - If override is set, resolves against override (avoiding visible root clutter
//     when override equals DefaultRemote by nesting under ".anicli/").
//   - Otherwise if Settings.SyncRemote is set, uses it similarly.
//   - Otherwise derives "<DefaultRemote>/.anicli/anicli-sync.tar.enc".
func ResolveSyncTarget(s config.Settings, override string) (remoteTarget, displayDir string, err error) {
	defaultRem := strings.TrimSpace(s.DefaultRemote)
	candidate := strings.TrimSpace(override)
	if candidate == "" {
		candidate = strings.TrimSpace(s.SyncRemote)
	}
	if candidate != "" {
		if strings.HasSuffix(strings.ToLower(candidate), ".tar.enc") {
			return candidate, remoteParent(candidate), nil
		}
		if defaultRem != "" && equalRemoteDir(candidate, defaultRem) {
			dir := transfer.JoinRclonePath(candidate, ".anicli")
			return transfer.JoinRclonePath(dir, SyncArchiveFilename), dir, nil
		}
		return transfer.JoinRclonePath(candidate, SyncArchiveFilename), candidate, nil
	}
	if defaultRem != "" {
		dir := transfer.JoinRclonePath(defaultRem, ".anicli")
		return transfer.JoinRclonePath(dir, SyncArchiveFilename), dir, nil
	}
	return "", "", i18n.Error("no sync remote is set (set `sync_remote` or `default_remote`, or pass `--remote`)")
}

// ProbeSyncTarget resolves the primary target and checks whether it exists on
// the backend. If missing and a non-explicit dir was supplied (e.g. a user on a
// new machine passing `--remote gdrive:Animes` when the archive lives under
// `.anicli/`), it also checks `<dir>/.anicli/anicli-sync.tar.enc`.
func ProbeSyncTarget(
	ctx context.Context,
	backend RemoteBackend,
	s config.Settings,
	override string,
) (remoteTarget string, stat RemoteStat, exists bool, err error) {
	primary, _, err := ResolveSyncTarget(s, override)
	if err != nil {
		return "", RemoteStat{}, false, err
	}
	st, statErr := backend.Stat(ctx, primary)
	if statErr == nil {
		return primary, st, true, nil
	}
	if !errors.Is(statErr, ErrRemoteNotFound) {
		return primary, RemoteStat{}, false, statErr
	}

	if alt := hiddenSubdirFallback(primary); alt != "" {
		if stAlt, altErr := backend.Stat(ctx, alt); altErr == nil {
			return alt, stAlt, true, nil
		} else if !errors.Is(altErr, ErrRemoteNotFound) {
			return primary, RemoteStat{}, false, altErr
		}
	}
	return primary, RemoteStat{}, false, nil
}

func hiddenSubdirFallback(primary string) string {
	norm := strings.TrimRight(strings.TrimSpace(primary), "/")
	if !strings.HasSuffix(norm, "/"+SyncArchiveFilename) {
		return ""
	}
	parent := strings.TrimSuffix(norm, "/"+SyncArchiveFilename)
	if strings.HasSuffix(strings.ToLower(parent), "/.anicli") || strings.EqualFold(parent, ".anicli") {
		return ""
	}
	return transfer.JoinRclonePath(transfer.JoinRclonePath(parent, ".anicli"), SyncArchiveFilename)
}

func remoteParent(target string) string {
	norm := strings.TrimRight(strings.TrimSpace(target), "/")
	if idx := strings.LastIndexByte(norm, '/'); idx > 0 {
		return norm[:idx]
	}
	return norm
}

func equalRemoteDir(a, b string) bool {
	na := strings.TrimRight(strings.TrimSpace(a), "/")
	nb := strings.TrimRight(strings.TrimSpace(b), "/")
	return strings.EqualFold(na, nb)
}

type RcloneBackend struct {
	RcloneBin      string
	RcloneFlags    []string
	DriveChunkSize string
}

func NewRcloneBackend(s config.Settings, binOverride string, extraFlags []string, driveChunk string) *RcloneBackend {
	bin := strings.TrimSpace(binOverride)
	if bin == "" {
		bin = strings.TrimSpace(s.RcloneBin)
	}
	if bin == "" {
		bin = "rclone"
	}
	flags := append([]string(nil), s.RcloneFlags...)
	flags = append(flags, extraFlags...)
	dc := strings.TrimSpace(driveChunk)
	if dc == "" {
		dc = strings.TrimSpace(s.DriveChunkSize)
	}
	return &RcloneBackend{
		RcloneBin:      bin,
		RcloneFlags:    flags,
		DriveChunkSize: dc,
	}
}

func (b *RcloneBackend) bin() (string, error) {
	bin := strings.TrimSpace(b.RcloneBin)
	if bin == "" {
		bin = "rclone"
	}
	if _, err := exec.LookPath(bin); err != nil {
		return "", i18n.Errorf("`%s` wasn't found in PATH: install rclone first", bin)
	}
	return bin, nil
}

func (b *RcloneBackend) Stat(ctx context.Context, target string) (RemoteStat, error) {
	if !isRcloneRemoteSpec(target) {
		info, err := os.Stat(target)
		if err != nil {
			if os.IsNotExist(err) {
				return RemoteStat{}, ErrRemoteNotFound
			}
			return RemoteStat{}, err
		}
		if info.IsDir() {
			return RemoteStat{}, i18n.Errorf("%q is a directory, a file was expected", target)
		}
		data, err := os.ReadFile(target)
		if err != nil {
			return RemoteStat{}, err
		}
		return RemoteStat{Size: info.Size(), ModTime: info.ModTime().UTC(), MD5: md5Hex(data)}, nil
	}

	bin, err := b.bin()
	if err != nil {
		return RemoteStat{}, err
	}
	args := []string{"lsjson", "--stat", "--hash", "--hash-type", "md5"}
	args = append(args, filterReadFlags(b.RcloneFlags)...)
	args = append(args, target)

	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := childproc.Run(cmd); err != nil {
		if ctx.Err() != nil {
			return RemoteStat{}, ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if isRcloneNotFoundError(err, msg) {
			return RemoteStat{}, ErrRemoteNotFound
		}
		if msg != "" {
			return RemoteStat{}, i18n.Errorf("rclone lsjson --stat failed: %w (%s)", err, msg)
		}
		return RemoteStat{}, i18n.Errorf("rclone lsjson --stat failed: %w", err)
	}

	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return RemoteStat{}, ErrRemoteNotFound
	}
	var item struct {
		Size    int64             `json:"Size"`
		ModTime string            `json:"ModTime"`
		IsDir   bool              `json:"IsDir"`
		Hashes  map[string]string `json:"Hashes"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		return RemoteStat{}, i18n.Errorf("decode the answer of rclone lsjson --stat: %w", err)
	}
	if item.IsDir {
		return RemoteStat{}, i18n.Errorf("%q is a folder on the remote", target)
	}
	return RemoteStat{
		Size:    item.Size,
		ModTime: parseRcloneTime(item.ModTime),
		MD5:     item.Hashes["md5"],
	}, nil
}

func (b *RcloneBackend) Download(ctx context.Context, target string) ([]byte, error) {
	if !isRcloneRemoteSpec(target) {
		data, err := os.ReadFile(target)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, ErrRemoteNotFound
			}
			return nil, err
		}
		return data, nil
	}

	bin, err := b.bin()
	if err != nil {
		return nil, err
	}
	args := []string{"cat"}
	args = append(args, filterReadFlags(b.RcloneFlags)...)
	args = append(args, target)

	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := childproc.Run(cmd); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if isRcloneNotFoundError(err, msg) {
			return nil, ErrRemoteNotFound
		}
		if msg != "" {
			return nil, i18n.Errorf("rclone cat failed: %w (%s)", err, msg)
		}
		return nil, i18n.Errorf("rclone cat failed: %w", err)
	}
	return stdout.Bytes(), nil
}

func (b *RcloneBackend) Upload(ctx context.Context, target string, ciphertext []byte) error {
	if !isRcloneRemoteSpec(target) {
		return writeFileAtomic(target, ciphertext, 0o600)
	}

	bin, err := b.bin()
	if err != nil {
		return err
	}
	to := transfer.Rcat{Bin: bin, Flags: b.RcloneFlags, DriveChunkSize: b.DriveChunkSize, Target: target, Size: int64(len(ciphertext))}
	_, err = to.Send(ctx, func(rcat func(io.Reader) error) error { return rcat(bytes.NewReader(ciphertext)) })
	return err
}

func isRcloneRemoteSpec(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, ":") {
		return strings.Index(s[1:], ":") > 0
	}
	if colon := strings.Index(s, ":"); colon > 0 {
		return !strings.ContainsAny(s[:colon], "/\\")
	}
	return false
}

func isRcloneNotFoundError(err error, stderr string) bool {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code := ee.ExitCode()
		// rclone exit codes: 3 = Directory not found, 4 = File not found
		if code == 3 || code == 4 {
			return true
		}
	}
	low := strings.ToLower(stderr)
	return strings.Contains(low, "directory not found") ||
		strings.Contains(low, "object not found") ||
		strings.Contains(low, "file not found")
}

func filterReadFlags(flags []string) []string {
	var out []string
	skipNext := false
	for _, f := range flags {
		if skipNext {
			skipNext = false
			continue
		}
		if f == "--size" || f == "--drive-chunk-size" {
			skipNext = true
			continue
		}
		if strings.HasPrefix(f, "--size=") || strings.HasPrefix(f, "--drive-chunk-size=") {
			continue
		}
		out = append(out, f)
	}
	return out
}

func parseRcloneTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return i18n.Errorf("create directory %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".sync-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
