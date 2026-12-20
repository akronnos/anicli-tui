package appsync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/config"
	"anicli-tui/internal/transfer"
)

const SyncArchiveFilename = "anicli-sync.tar.enc"

var ErrRemoteNotFound = errors.New("pacote de sync ainda não existe no remoto")

type RemoteStat struct {
	Size    int64
	ModTime time.Time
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
	return "", "", errors.New("remoto de sync não configurado (defina `sync_remote`, `default_remote` ou passe `--remote`)")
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
		return "", fmt.Errorf("executável `%s` não encontrado no PATH: instale o rclone primeiro", bin)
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
			return RemoteStat{}, fmt.Errorf("%q é um diretório, esperado arquivo", target)
		}
		return RemoteStat{Size: info.Size(), ModTime: info.ModTime().UTC()}, nil
	}

	bin, err := b.bin()
	if err != nil {
		return RemoteStat{}, err
	}
	args := []string{"lsjson", "--stat"}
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
			return RemoteStat{}, fmt.Errorf("rclone lsjson --stat falhou: %w (%s)", err, msg)
		}
		return RemoteStat{}, fmt.Errorf("rclone lsjson --stat falhou: %w", err)
	}

	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return RemoteStat{}, ErrRemoteNotFound
	}
	var item struct {
		Size    int64  `json:"Size"`
		ModTime string `json:"ModTime"`
		IsDir   bool   `json:"IsDir"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		return RemoteStat{}, fmt.Errorf("decodificar resposta rclone lsjson --stat: %w", err)
	}
	if item.IsDir {
		return RemoteStat{}, fmt.Errorf("%q é uma pasta no remoto", target)
	}
	return RemoteStat{
		Size:    item.Size,
		ModTime: parseRcloneTime(item.ModTime),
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
			return nil, fmt.Errorf("rclone cat falhou: %w (%s)", err, msg)
		}
		return nil, fmt.Errorf("rclone cat falhou: %w", err)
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
	args := []string{"rcat", "--size", fmt.Sprintf("%d", len(ciphertext))}
	hasDriveChunk := false
	for _, f := range b.RcloneFlags {
		if strings.HasPrefix(f, "--drive-chunk-size") {
			hasDriveChunk = true
		}
	}
	if !hasDriveChunk && b.DriveChunkSize != "" {
		args = append(args, "--drive-chunk-size", b.DriveChunkSize)
	}
	args = append(args, b.RcloneFlags...)
	args = append(args, target)

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin = bytes.NewReader(ciphertext)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := childproc.Run(cmd); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return fmt.Errorf("rclone rcat falhou: %w (%s)", err, msg)
		}
		return fmt.Errorf("rclone rcat falhou: %w", err)
	}
	return nil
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
		return fmt.Errorf("criar diretório %s: %w", dir, err)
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
