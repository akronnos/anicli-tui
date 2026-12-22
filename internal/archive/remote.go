package archive

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// RemoteEntry represents a directory or file listed on an rclone remote.
type RemoteEntry struct {
	Name       string    `json:"name"`
	RelPath    string    `json:"rel_path"`
	RemotePath string    `json:"remote_path"`
	Size       int64     `json:"size"`
	ModTime    time.Time `json:"mod_time"`
	IsDir      bool      `json:"is_dir"`
	IsArchive  bool      `json:"is_archive"`
	// Parts are the files later added to this container, listed with it
	// instead of on their own (see parts.go). Size is this file's alone.
	Parts []RemoteEntry `json:"parts,omitempty"`
	// Twins are the same folder on the backup's other remotes.
	Twins []string `json:"-"`
}

type ListOptions struct {
	RemoteDir   string
	Recursive   bool
	IncludeAll  bool
	RcloneBin   string
	RcloneFlags []string
	// Alone lists RemoteDir and not the same folder on the backup's other
	// remotes with it (see remotes.go).
	Alone bool
	// Fresh asks a new rclone instead of the listing daemon, which may still
	// go by the folders it knew earlier: for deciding what gets overwritten.
	Fresh bool
}

type rcloneLSJSONItem struct {
	Path    string `json:"Path"`
	Name    string `json:"Name"`
	Size    int64  `json:"Size"`
	ModTime string `json:"ModTime"`
	IsDir   bool   `json:"IsDir"`
}

func resolveRcloneBin(bin string) (string, error) {
	if strings.TrimSpace(bin) == "" {
		bin = "rclone"
	}
	if _, err := exec.LookPath(bin); err != nil {
		return "", fmt.Errorf("executável `%s` não encontrado no PATH: instale o rclone primeiro", bin)
	}
	return bin, nil
}

func filterReadFlags(flags []string) []string {
	return transfer.ReadRcloneFlags(flags)
}

// IsArchiveName reports whether a filename ends with ".tar.enc".
func IsArchiveName(name string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(name)), ".tar.enc")
}

// splitRcloneRemoteSpec splits s into (remotePrefix, remotePath, isRemote).
// Recognizes both "gdrive:Animes/Re:Zero.tar.enc" and on-the-fly ":local:/tmp/x"
// without mistaking local paths containing colons (e.g. "/tmp/Re:Zero.tar.enc").
func splitRcloneRemoteSpec(s string) (remoteSpec, remotePath string, isRemote bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", "", false
	}
	if strings.HasPrefix(s, ":") {
		if idx := strings.Index(s[1:], ":"); idx > 0 {
			return s[:idx+2], s[idx+2:], true
		}
		return "", s, false
	}
	if colon := strings.Index(s, ":"); colon > 0 {
		before := s[:colon]
		if !strings.ContainsAny(before, "/\\") {
			return s[:colon+1], s[colon+1:], true
		}
	}
	return "", s, false
}

// ResolveRemoteTarget resolves an archive name or path against remoteDir.
// Local existing files, absolute paths, and explicit "remote:path" strings are
// returned as-is; bare archive names are joined onto remoteDir.
func ResolveRemoteTarget(remoteDir, nameOrPath string) string {
	nameOrPath = strings.TrimSpace(nameOrPath)
	if nameOrPath == "" {
		return strings.TrimSpace(remoteDir)
	}
	if _, _, isRem := splitRcloneRemoteSpec(nameOrPath); isRem {
		return nameOrPath
	}
	if strings.HasPrefix(nameOrPath, "/") || strings.HasPrefix(nameOrPath, "./") || strings.HasPrefix(nameOrPath, "../") {
		return nameOrPath
	}
	if info, err := os.Stat(nameOrPath); err == nil && !info.IsDir() {
		return nameOrPath
	}
	if strings.TrimSpace(remoteDir) == "" {
		return nameOrPath
	}
	return transfer.JoinRclonePath(remoteDir, nameOrPath)
}

// ResolveRemoteArchiveTarget resolves nameOrPath against remoteDir. When given a
// bare archive filename (without path separators), it checks remoteDir first for
// legacy flat layouts and otherwise resolves to the Anitsu bucket subfolder
// ("0-9" or "Letra A".."Letra Z") when present, on remoteDir or on another of
// the backup's remotes. rcloneFlags are the user's extra flags, which can
// decide which remote a name refers to (--config).
func ResolveRemoteArchiveTarget(ctx context.Context, remoteDir, nameOrPath, rcloneBin string, rcloneFlags []string) string {
	direct := ResolveRemoteTarget(remoteDir, nameOrPath)
	raw := strings.TrimSpace(nameOrPath)
	if raw == "" || strings.TrimSpace(remoteDir) == "" {
		return direct
	}
	if _, _, isRem := splitRcloneRemoteSpec(raw); isRem || direct == raw {
		return direct
	}
	if _, err := os.Stat(raw); err == nil {
		return direct
	}
	places := []string{direct}
	if !strings.ContainsAny(raw, "/\\") {
		bucket := paths.AnitsuBucketForName(raw)
		if bucketed := transfer.JoinRclonePath(transfer.JoinRclonePath(remoteDir, bucket), raw); bucketed != direct {
			places = append(places, bucketed)
		}
	}
	for _, p := range places[:len(places):len(places)] {
		for _, other := range onEachRemote(p) {
			if !slices.Contains(places, other) {
				places = append(places, other)
			}
		}
	}
	if len(places) == 1 {
		return direct
	}
	// The checks run at once: each is an rclone process, and a bare name is
	// usually in its bucket, so asking in turn mostly paid for a miss first.
	checkCtx, cancel := context.WithCancel(ctx)
	defer cancel() // stops the rest once one decides
	exist := make([]chan bool, len(places))
	for i, p := range places {
		exist[i] = make(chan bool, 1)
		go func() {
			exists, _ := transfer.RemoteFileExists(checkCtx, rcloneBin, rcloneFlags, p)
			exist[i] <- exists
		}()
	}
	for i, p := range places {
		if <-exist[i] {
			return p
		}
	}
	return direct
}

// SplitRemoteParent splits a remote or local file target into its parent
// directory and base filename (preserving "remote:" and ":backend:/abs" syntax).
func SplitRemoteParent(target string) (parent, fileName string) {
	target = strings.TrimSpace(target)
	if prefix, rest, isRem := splitRcloneRemoteSpec(target); isRem {
		leadSlash := strings.HasPrefix(rest, "/")
		trimmed := strings.TrimRight(rest, "/")
		if leadSlash {
			trimmed = strings.TrimLeft(trimmed, "/")
		} else {
			trimmed = strings.TrimLeft(trimmed, "/")
		}
		if trimmed == "" {
			if leadSlash {
				return prefix + "/", ""
			}
			return prefix, ""
		}
		if idx := strings.LastIndex(trimmed, "/"); idx >= 0 {
			dir := trimmed[:idx]
			if leadSlash {
				dir = "/" + dir
			}
			return prefix + dir, trimmed[idx+1:]
		}
		if leadSlash {
			return prefix + "/", trimmed
		}
		return prefix, trimmed
	}
	cleaned := filepath.Clean(target)
	return filepath.Dir(cleaned), filepath.Base(cleaned)
}

// ParentRemoteDir returns the parent directory of curDir without escaping above
// rootDir (if rootDir is non-empty and curDir is within rootDir).
func ParentRemoteDir(curDir, rootDir string) (string, bool) {
	cur := strings.TrimRight(strings.TrimSpace(curDir), "/")
	root := strings.TrimRight(strings.TrimSpace(rootDir), "/")
	if cur == "" || (root != "" && cur == root) {
		return curDir, false
	}
	if prefix, rest, isRem := splitRcloneRemoteSpec(cur); isRem {
		leadSlash := strings.HasPrefix(rest, "/")
		trimmed := strings.Trim(rest, "/")
		if trimmed == "" {
			return curDir, false
		}
		var parent string
		if idx := strings.LastIndex(trimmed, "/"); idx >= 0 {
			dir := trimmed[:idx]
			if leadSlash {
				dir = "/" + dir
			}
			parent = prefix + dir
		} else if leadSlash {
			parent = prefix + "/"
		} else {
			parent = prefix
		}
		if root != "" && !strings.HasPrefix(parent, root) && parent != root {
			return root, true
		}
		return parent, true
	}
	parent := filepath.Dir(cur)
	if parent == cur {
		return curDir, false
	}
	return parent, true
}

func isLocalRegularFile(target string) (os.FileInfo, bool) {
	if _, _, isRem := splitRcloneRemoteSpec(target); isRem {
		return nil, false
	}
	info, err := os.Stat(target)
	if err != nil || info.IsDir() {
		return nil, false
	}
	return info, true
}

func parseRcloneTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t
		}
	}
	return time.Time{}
}

// IsOwnFile reports whether a path is of a file, or in a folder, that aniCLI
// makes for itself: the sync, temporary files, those of a benchmark.
func IsOwnFile(rel string) bool {
	parts := strings.Split(strings.Trim(strings.ReplaceAll(rel, "\\", "/"), "/"), "/")
	for _, p := range parts {
		if strings.HasPrefix(strings.ToLower(p), ".anicli") {
			return true
		}
	}
	return false
}

// listViaLsjson lists remoteDir with an `rclone lsjson` process.
func listViaLsjson(ctx context.Context, rcloneBin string, flags []string, remoteDir string, recursive bool) ([]rcloneLSJSONItem, error) {
	args := []string{"lsjson"}
	if recursive {
		args = append(args, "--recursive")
	}
	args = append(args, flags...)
	args = append(args, remoteDir)

	cmd := exec.CommandContext(ctx, rcloneBin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := childproc.Run(cmd); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("rclone lsjson falhou: %w (%s)", err, msg)
		}
		return nil, fmt.Errorf("rclone lsjson falhou: %w", err)
	}

	var rawItems []rcloneLSJSONItem
	if err := json.Unmarshal(stdout.Bytes(), &rawItems); err != nil {
		return nil, fmt.Errorf("decodificar saída do rclone lsjson: %w", err)
	}
	return rawItems, nil
}

// ListRemote lists archives (and subdirectories when non-recursive) in
// opts.RemoteDir, through the listing daemon when enabled
// (EnableRemoteListDaemon), otherwise with `rclone lsjson`. A folder of the
// backup is listed on each of its remotes; what comes with a *PartialError
// lacks some of them.
func ListRemote(ctx context.Context, opts ListOptions) ([]RemoteEntry, error) {
	remoteDir := strings.TrimSpace(opts.RemoteDir)
	if remoteDir == "" {
		return nil, errors.New("caminho remoto rclone não configurado (use --remote ou `anicli config set default_remote gdrive:pasta`)")
	}
	rcloneBin, err := resolveRcloneBin(opts.RcloneBin)
	if err != nil {
		return nil, err
	}

	flags := filterReadFlags(opts.RcloneFlags)
	list := func(ctx context.Context, dir string) ([]rcloneLSJSONItem, error) {
		if !opts.Fresh {
			if items, ok, err := listViaDaemon(ctx, rcloneBin, flags, dir, opts.Recursive); ok {
				return items, err
			}
		}
		return listViaLsjson(ctx, rcloneBin, flags, dir, opts.Recursive)
	}
	dirs := []string{remoteDir}
	if !opts.Alone {
		dirs = onEachRemote(remoteDir)
	}
	if len(dirs) == 1 {
		items, err := list(ctx, dirs[0])
		if err != nil {
			return nil, err
		}
		return remoteEntries(dirs[0], items, opts), nil
	}
	listed, err := listTogether(ctx, dirs, opts.Fresh, list)
	if listed == nil {
		return nil, err
	}
	var entries []RemoteEntry
	for i, items := range listed {
		entries = append(entries, listedEntries(dirs[i], items, opts)...)
	}
	return arrange(mergeFolders(entries)), err
}

// remoteEntries is what a listing of remoteDir shows.
func remoteEntries(remoteDir string, items []rcloneLSJSONItem, opts ListOptions) []RemoteEntry {
	return arrange(listedEntries(remoteDir, items, opts))
}

// mergeFolders leaves one of the folders that are on several remotes, that
// of the first: opening it lists them all.
func mergeFolders(entries []RemoteEntry) []RemoteEntry {
	at := make(map[string]int)
	out := entries[:0]
	for _, e := range entries {
		if i, dup := at[e.RelPath]; e.IsDir && dup {
			if e.ModTime.After(out[i].ModTime) {
				out[i].ModTime = e.ModTime
			}
			out[i].Twins = append(out[i].Twins, e.RemotePath)
			continue
		}
		if e.IsDir {
			at[e.RelPath] = len(out)
		}
		out = append(out, e)
	}
	return out
}

func listedEntries(remoteDir string, items []rcloneLSJSONItem, opts ListOptions) []RemoteEntry {
	entries := make([]RemoteEntry, 0, len(items))
	for _, it := range items {
		rel := strings.TrimLeft(strings.ReplaceAll(it.Path, "\\", "/"), "/")
		name := it.Name
		if name == "" {
			name = path.Base(rel)
		}
		isArch := !it.IsDir && IsArchiveName(name)
		if !opts.IncludeAll {
			if IsOwnFile(rel) {
				continue
			}
			if it.IsDir && opts.Recursive {
				continue
			}
			if !it.IsDir && !isArch {
				continue
			}
		}
		entries = append(entries, RemoteEntry{
			Name:       name,
			RelPath:    rel,
			RemotePath: transfer.JoinRclonePath(remoteDir, rel),
			Size:       it.Size,
			ModTime:    parseRcloneTime(it.ModTime),
			IsDir:      it.IsDir,
			IsArchive:  isArch,
		})
	}

	return entries
}

// arrange puts parts in their containers and sorts what is left, folders
// first.
func arrange(entries []RemoteEntry) []RemoteEntry {
	entries = groupParts(entries)
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].RelPath) < strings.ToLower(entries[j].RelPath)
	})
	return entries
}

func runRcloneSimple(ctx context.Context, rcloneBin string, rcloneFlags []string, args ...string) error {
	bin, err := resolveRcloneBin(rcloneBin)
	if err != nil {
		return err
	}
	fullArgs := append([]string(nil), args...)
	fullArgs = append(fullArgs, filterReadFlags(rcloneFlags)...)
	cmd := exec.CommandContext(ctx, bin, fullArgs...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := childproc.Run(cmd); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if msg := lastReason(stderr.String()); msg != "" {
			return fmt.Errorf("rclone %s falhou: %w (%s)", args[0], err, msg)
		}
		return fmt.Errorf("rclone %s falhou: %w", args[0], err)
	}
	return nil
}

var reLogHead = regexp.MustCompile(`^(?:\d{4}/\d\d/\d\d \d\d:\d\d:\d\d [A-Z]+\s*: )?(?:Failed to \w+(?: with \d+ errors)?: )?(?:last error was: )?`)

// lastReason is why rclone failed: it logs each try, and the last line sums
// it up.
func lastReason(stderr string) string {
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	return strings.TrimSpace(reLogHead.ReplaceAllString(strings.TrimSpace(lines[len(lines)-1]), ""))
}

// MakeRemoteDir creates a directory on an rclone remote (or local path) via `rclone mkdir`.
func MakeRemoteDir(ctx context.Context, targetDir, rcloneBin string, rcloneFlags []string) error {
	target := strings.TrimSpace(targetDir)
	if target == "" {
		return errors.New("nome da pasta remota vazio")
	}
	return runRcloneSimple(ctx, rcloneBin, rcloneFlags, "mkdir", target)
}

// StatRemote inspects the exact byte size and metadata of a single remote (or
// local) archive file.
func StatRemote(ctx context.Context, rcloneBin string, rcloneFlags []string, target string) (RemoteEntry, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return RemoteEntry{}, errors.New("arquivo de destino vazio")
	}
	if info, ok := isLocalRegularFile(target); ok {
		return RemoteEntry{
			Name:       info.Name(),
			RelPath:    info.Name(),
			RemotePath: target,
			Size:       info.Size(),
			ModTime:    info.ModTime(),
			IsDir:      false,
			IsArchive:  IsArchiveName(info.Name()),
		}, nil
	}

	bin, err := resolveRcloneBin(rcloneBin)
	if err != nil {
		return RemoteEntry{}, err
	}
	args := []string{"lsjson", "--stat"}
	args = append(args, filterReadFlags(rcloneFlags)...)
	args = append(args, target)

	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := childproc.Run(cmd); err != nil {
		if ctx.Err() != nil {
			return RemoteEntry{}, ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return RemoteEntry{}, fmt.Errorf("rclone lsjson --stat falhou: %w (%s)", err, msg)
		}
		return RemoteEntry{}, fmt.Errorf("rclone lsjson --stat falhou: %w", err)
	}

	var it rcloneLSJSONItem
	if err := json.Unmarshal(stdout.Bytes(), &it); err != nil {
		return RemoteEntry{}, fmt.Errorf("decodificar stat do rclone: %w", err)
	}
	if it.IsDir {
		return RemoteEntry{}, fmt.Errorf("%q é uma pasta, não um arquivo .tar.enc", target)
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
		IsDir:      false,
		IsArchive:  IsArchiveName(name),
	}, nil
}

// RemoteSource provides high-speed random access (io.ReaderAt) and ranged/full
// streaming over either a local .tar.enc file or an rclone remote file.
//
// For rclone remotes it launches a single loopback `rclone serve http` process
// so Google Drive file IDs and TLS/HTTP2 connections are reused across all
// Range requests (~50-120ms per tar header jump), falling back seamlessly to
// `rclone cat --offset --count` if loopback serving is unavailable.
type RemoteSource struct {
	target      string
	name        string
	size        int64
	rcloneBin   string
	rcloneFlags []string
	mode        openMode

	localFile *os.File

	// Loopback rclone serve http session (nil if local or fallback mode)
	warmEntry *warmServeEntry
	serveCmd  *exec.Cmd
	serveWait chan struct{}
	serveURL  string
	httpCli   *http.Client
	closeOnce sync.Once

	// Cached head (0..N) and tail (tailOff..size) bytes to eliminate redundant
	// sequential round-trips during Peek/RandomAccessDecryptor startup.
	cacheMu   sync.RWMutex
	headCache []byte
	tailOff   int64
	tailCache []byte

	// Where the file is read from once it isn't at target any more (moved.go).
	next   atomic.Pointer[RemoteSource]
	failed atomic.Int32 // reads that failed in a row
	moving sync.Mutex   // for what follows
	looked time.Time    // when it was last looked for in vain
	closed bool
}

type openMode int

const (
	openModeStream openMode = iota
	openModePeek
	// openModePeekOnce is openModePeek for a file whose folder won't be
	// opened again soon: a daemon started for it goes away with it.
	openModePeekOnce
	openModeInspect
)

const (
	defaultRemoteStreamChunkBytes int64 = 8 * 1024 * 1024
	defaultRemoteStreamRAMBytes   int64 = 64 * 1024 * 1024
	maxRemoteStreamThreads              = 4
	peekPrefetchHeadBytes         int64 = 64 * 1024
	peekPrefetchTailBytes         int64 = 32
	warmServeIdleTTL                    = 90 * time.Second
)

// RemoteStreamOptions configures parallel bounded-RAM streaming over RemoteSource.
type RemoteStreamOptions struct {
	Threads        int
	ChunkSizeBytes int64
	RAMBufferBytes int64
	Tracker        *transfer.Tracker
	OnStderr       func(string)
}

var (
	warmPoolEnabled atomic.Bool
	warmPool        = &servePool{entries: make(map[string]*warmServeEntry)}
)

// EnableWarmServePool controls whether persistent per-folder `rclone serve http`
// sessions are reused across Peek, Inspect, and Restore calls (enabled by TUI/CLI
// and disabled by default in isolated unit tests).
func EnableWarmServePool(enabled bool) {
	warmPoolEnabled.Store(enabled)
	if !enabled {
		CloseWarmServes()
	}
}

// CloseWarmServes shuts down all idle/active pooled `rclone serve http` daemons,
// and the folder-listing daemon (EnableRemoteListDaemon).
func CloseWarmServes() {
	warmPool.closeAll()
	rcList.close()
}

// PrewarmServeDir starts, in the background, the pooled `rclone serve http`
// daemon that Peek uses for files in remoteDir, and has it list the
// directory: the first Peek then skips both the daemon's startup and the
// listing its first request would wait for.
func PrewarmServeDir(ctx context.Context, remoteDir, rcloneBin string, rcloneFlags []string) {
	prewarmServe(ctx, remoteDir, rcloneBin, rcloneFlags, openModePeek)
}

// PrewarmInspectServeDir does the same for the daemon that media inspection
// uses. Call it when an inspect is likely, such as when an archive in
// remoteDir is opened for peeking: each daemon is a process of its own.
func PrewarmInspectServeDir(ctx context.Context, remoteDir, rcloneBin string, rcloneFlags []string) {
	prewarmServe(ctx, remoteDir, rcloneBin, rcloneFlags, openModeInspect)
}

func prewarmServe(ctx context.Context, remoteDir, rcloneBin string, rcloneFlags []string, mode openMode) {
	if !warmPoolEnabled.Load() {
		return
	}
	dir := strings.TrimSpace(remoteDir)
	if dir == "" {
		return
	}
	if _, _, isRem := splitRcloneRemoteSpec(dir); !isRem {
		return
	}
	bin, err := resolveRcloneBin(rcloneBin)
	if err != nil {
		return
	}
	flags := filterReadFlags(rcloneFlags)
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		wctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		entry, ok := warmPool.acquire(wctx, dir, bin, flags, mode, true)
		if !ok || entry == nil {
			return
		}
		defer warmPool.release(entry)
		entry.warmDirCache(wctx)
	}()
}

// warmDirCache has the daemon list its directory once, filling the VFS
// directory cache that its first file request would otherwise wait for.
func (e *warmServeEntry) warmDirCache(ctx context.Context) {
	if e.httpCli == nil || !e.dirWarmed.CompareAndSwap(false, true) {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.baseURL+"/", nil)
	if err != nil {
		return
	}
	resp, err := e.httpCli.Do(req)
	if err != nil {
		e.dirWarmed.Store(false)
		return
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
}

// serveProbeBytes is how much of a file a new source reads through its
// `rclone serve` daemon by default, to check the daemon serves the file: the
// OpenSSL header (magic and salt), which an archive reader needs first.
const serveProbeBytes int64 = 16

// OpenRemoteSource opens a local or rclone-backed archive for random-access
// peeking and metadata inspection. Caller MUST call Close().
func OpenRemoteSource(ctx context.Context, target, rcloneBin string, rcloneFlags []string, knownSize int64) (*RemoteSource, error) {
	return openRemoteSourceWithProbe(ctx, target, rcloneBin, rcloneFlags, knownSize, openModePeek, serveProbeBytes)
}

// OpenRemoteStreamSource opens a local or rclone-backed archive tuned for high-throughput
// parallel HTTP Range streaming without chunk-size doubling stalls. Caller MUST call Close().
func OpenRemoteStreamSource(ctx context.Context, target, rcloneBin string, rcloneFlags []string, knownSize int64) (*RemoteSource, error) {
	return openRemoteSourceWithProbe(ctx, target, rcloneBin, rcloneFlags, knownSize, openModeStream, serveProbeBytes)
}

func openRemoteSource(ctx context.Context, target, rcloneBin string, rcloneFlags []string, knownSize int64, mode openMode) (*RemoteSource, error) {
	return openRemoteSourceWithProbe(ctx, target, rcloneBin, rcloneFlags, knownSize, mode, serveProbeBytes)
}

func openRemoteSourceForMode(ctx context.Context, target, rcloneBin string, rcloneFlags []string, knownSize int64, mode openMode, probeBytes int64) (*RemoteSource, error) {
	return openRemoteSourceWithProbe(ctx, target, rcloneBin, rcloneFlags, knownSize, mode, probeBytes)
}

// openRemoteSourceWithProbe opens target for random access, reading a remote
// file through a loopback `rclone serve http` daemon when one starts.
//
// With probeBytes > 0 the source reads the file's first probeBytes bytes
// through the daemon before returning (they stay in the head cache), so a
// daemon that does not serve the file, such as a pooled one whose directory
// cache predates it, is replaced before callers depend on it.
//
// When knownSize is not positive, the size comes from a suffix read of the
// file's last bytes (the Content-Range of the answer carries the total; the
// bytes stay in the tail cache, where Peek wants them). Only when that fails
// does a `rclone lsjson --stat` process run, which on Drive also resolves the
// path from scratch.
func openRemoteSourceWithProbe(ctx context.Context, target, rcloneBin string, rcloneFlags []string, knownSize int64, mode openMode, probeBytes int64) (*RemoteSource, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return nil, errors.New("arquivo alvo vazio")
	}

	if info, ok := isLocalRegularFile(target); ok {
		f, err := os.Open(target)
		if err != nil {
			return nil, err
		}
		return &RemoteSource{
			target:    target,
			name:      info.Name(),
			size:      info.Size(),
			mode:      mode,
			localFile: f,
		}, nil
	}

	bin, err := resolveRcloneBin(rcloneBin)
	if err != nil {
		return nil, err
	}
	flags := filterReadFlags(rcloneFlags)

	_, name := SplitRemoteParent(target)
	src := &RemoteSource{
		target:      target,
		name:        name,
		size:        max(knownSize, 0),
		rcloneBin:   bin,
		rcloneFlags: flags,
		mode:        mode,
	}
	// Best-effort fast loopback serve http; silently falls back to resumable `rclone cat` on failure.
	src.tryStartLoopbackServe(ctx, mode, probeBytes)
	if src.serveURL == "" && ctx.Err() == nil {
		if at, ok := movedTo(ctx, target, src.size, bin, flags); ok {
			_ = src.Close()
			return openRemoteSourceWithProbe(ctx, at.RemotePath, rcloneBin, rcloneFlags, at.Size, mode, probeBytes)
		}
	}
	if src.size <= 0 {
		if err := ctx.Err(); err != nil {
			_ = src.Close()
			return nil, err
		}
		st, err := StatRemote(ctx, bin, flags, target)
		if err != nil {
			_ = src.Close()
			return nil, err
		}
		src.size = st.Size
		if st.Name != "" {
			src.name = st.Name
		}
	}
	return src, nil
}

func (s *RemoteSource) Size() int64     { return s.size }
func (s *RemoteSource) Name() string    { return s.name }
func (s *RemoteSource) Target() string  { return s.live().target }
func (s *RemoteSource) FastServe() bool { return s.serveURL != "" }

// ParseServeBaseURL extracts a valid "http://127.0.0.1:<port>" base URL from a
// line emitted by `rclone serve http` (handling both `Serving on http://.../`
// and modern rclone's slice format `Serving on [http://127.0.0.1:43210/]`).
// The server's own address ends the line: the line starts with the served
// remote's description, which holds another loopback URL when that remote
// is itself reached through one (a local WebDAV or HTTP remote).
func ParseServeBaseURL(line string) (string, bool) {
	idx := strings.LastIndex(line, "http://127.0.0.1:")
	if idx < 0 {
		return "", false
	}
	rest := line[idx:]
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return "", false
	}
	cand := strings.TrimRight(fields[0], "/.,;)]\"'")
	u, err := url.Parse(cand)
	if err != nil || u.Scheme != "http" || u.Host == "" {
		return "", false
	}
	return u.Scheme + "://" + u.Host, true
}

func hasRcloneFlagPrefix(flags []string, prefix string) bool {
	for _, f := range flags {
		if f == prefix || strings.HasPrefix(f, prefix+"=") {
			return true
		}
	}
	return false
}

func buildServeHTTPArgs(parent string, flags []string, mode openMode) []string {
	args := []string{"serve", "http", parent, "--addr", "127.0.0.1:0"}
	if !hasRcloneFlagPrefix(flags, "--buffer-size") {
		args = append(args, "--buffer-size", "0")
	}
	switch mode {
	case openModePeek, openModePeekOnce:
		// Critical for fast Peek: prevent 128 MiB VFS chunk reads so each
		// tar header seek transfers ~16-64 KiB.
		if !hasRcloneFlagPrefix(flags, "--vfs-read-chunk-size") {
			args = append(args, "--vfs-read-chunk-size", "64K")
		}
		if !hasRcloneFlagPrefix(flags, "--vfs-read-chunk-size-limit") {
			args = append(args, "--vfs-read-chunk-size-limit", "64K")
		}
	case openModeInspect:
		// Balanced 1-4 MiB chunks for ffprobe media header + SeekHead probes.
		if !hasRcloneFlagPrefix(flags, "--vfs-read-chunk-size") {
			args = append(args, "--vfs-read-chunk-size", "1M")
		}
		if !hasRcloneFlagPrefix(flags, "--vfs-read-chunk-size-limit") {
			args = append(args, "--vfs-read-chunk-size-limit", "4M")
		}
	default:
		// Match fixed 8 MiB Go Range chunks so rclone avoids exponential chunk
		// doubling (128M -> ... -> 4G) stalls around ~3.9 GiB and wastes zero bytes.
		if !hasRcloneFlagPrefix(flags, "--vfs-read-chunk-size") {
			args = append(args, "--vfs-read-chunk-size", "8M")
		}
		if !hasRcloneFlagPrefix(flags, "--vfs-read-chunk-size-limit") {
			args = append(args, "--vfs-read-chunk-size-limit", "8M")
		}
	}
	if !hasRcloneFlagPrefix(flags, "--no-modtime") {
		args = append(args, "--no-modtime")
	}
	if !hasRcloneFlagPrefix(flags, "--no-checksum") {
		args = append(args, "--no-checksum")
	}
	if !hasRcloneFlagPrefix(flags, "--poll-interval") {
		args = append(args, "--poll-interval", "0")
	}
	args = append(args, flags...)
	return args
}

func newLoopbackHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: (&net.Dialer{
				Timeout:   5 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			MaxIdleConns:          16,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       60 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			DisableCompression:    true,
		},
	}
}

func spawnRcloneServe(ctx context.Context, parent, bin string, flags []string, mode openMode) (*exec.Cmd, chan struct{}, string, *http.Client, error) {
	args := buildServeHTTPArgs(parent, flags, mode)
	cmd := exec.Command(bin, args...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, nil, "", nil, err
	}
	cmd.Stdout = io.Discard
	if err := childproc.Start(cmd); err != nil {
		return nil, nil, "", nil, err
	}

	waitDone := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(waitDone)
	}()

	addrCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stderr)
		found := false
		for sc.Scan() {
			line := sc.Text()
			if !found {
				if base, ok := ParseServeBaseURL(line); ok {
					found = true
					addrCh <- base
				}
			}
		}
		if !found {
			close(addrCh)
		}
	}()

	killAndWait := func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-waitDone
	}

	timer := time.NewTimer(15 * time.Second)
	select {
	case u, ok := <-addrCh:
		timer.Stop()
		if !ok || u == "" {
			killAndWait()
			return nil, nil, "", nil, errors.New("rclone serve http não retornou URL")
		}
		return cmd, waitDone, u, newLoopbackHTTPClient(), nil
	case <-ctx.Done():
		timer.Stop()
		killAndWait()
		return nil, nil, "", nil, ctx.Err()
	case <-timer.C:
		killAndWait()
		return nil, nil, "", nil, errors.New("timeout aguardando rclone serve http")
	}
}

type servePool struct {
	mu      sync.Mutex
	entries map[string]*warmServeEntry
}

type warmServeEntry struct {
	pool      *servePool
	key       string
	cmd       *exec.Cmd
	waitDone  chan struct{}
	baseURL   string
	httpCli   *http.Client
	ready     chan struct{}
	err       error
	dead      atomic.Bool
	dirWarmed atomic.Bool
	evicted   bool
	refCount  int
	idleTimer *time.Timer
}

func servePoolKey(parent, bin string, flags []string, mode openMode) string {
	return fmt.Sprintf("%s\x00%s\x00%d\x00%s", parent, bin, int(mode), strings.Join(flags, "\x01"))
}

// acquire returns the pooled daemon serving parent in mode, starting one when
// none runs and allowStart is set. Each mode has its own daemon, tuned by
// buildServeHTTPArgs: Inspect must not borrow a Peek daemon, whose 64 KiB
// chunks turn every 1 MiB probe block into 17 sequential requests (an
// inspect took 11 s instead of under 3 on a simulated 150 ms link).
func (p *servePool) acquire(ctx context.Context, parent, bin string, flags []string, mode openMode, allowStart bool) (*warmServeEntry, bool) {
	key := servePoolKey(parent, bin, flags, mode)
	for {
		p.mu.Lock()
		e, exists := p.entries[key]
		if exists && (e.evicted || e.dead.Load()) {
			delete(p.entries, key)
			exists = false
		}
		if !exists {
			if !allowStart {
				p.mu.Unlock()
				return nil, false
			}
			e = &warmServeEntry{
				pool:  p,
				key:   key,
				ready: make(chan struct{}),
			}
			p.entries[key] = e
			p.mu.Unlock()

			// Start outside mutex so concurrent callers coalesce on e.ready.
			cmd, waitDone, baseURL, cli, err := spawnRcloneServe(ctx, parent, bin, flags, mode)
			p.mu.Lock()
			e.cmd = cmd
			e.waitDone = waitDone
			e.baseURL = baseURL
			e.httpCli = cli
			e.err = err
			if err != nil {
				e.dead.Store(true)
				e.evicted = true
				if p.entries[key] == e {
					delete(p.entries, key)
				}
				close(e.ready)
				p.mu.Unlock()
				return nil, false
			}
			// Mark dead automatically if subprocess exits unexpectedly.
			go func(ent *warmServeEntry) {
				<-ent.waitDone
				ent.dead.Store(true)
				ent.pool.evictIfMatch(ent)
			}(e)
			if e.evicted {
				// Shutdown ran while we were spawning.
				e.dead.Store(true)
				close(e.ready)
				p.mu.Unlock()
				e.killSync()
				return nil, false
			}
			e.refCount++
			close(e.ready)
			p.mu.Unlock()
			return e, true
		}
		p.mu.Unlock()

		// Wait for existing starter to finish.
		if ctx == nil {
			<-e.ready
		} else {
			select {
			case <-e.ready:
			case <-ctx.Done():
				return nil, false
			}
		}

		p.mu.Lock()
		if e.err == nil && !e.evicted && !e.dead.Load() {
			if e.idleTimer != nil {
				e.idleTimer.Stop()
				e.idleTimer = nil
			}
			e.refCount++
			p.mu.Unlock()
			return e, true
		}
		if p.entries[key] == e {
			delete(p.entries, key)
		}
		p.mu.Unlock()
		if !allowStart {
			return nil, false
		}
	}
}

func (p *servePool) evictIfMatch(e *warmServeEntry) {
	p.mu.Lock()
	if p.entries[e.key] == e {
		delete(p.entries, e.key)
	}
	e.evicted = true
	if e.idleTimer != nil {
		e.idleTimer.Stop()
		e.idleTimer = nil
	}
	p.mu.Unlock()
}

func (p *servePool) release(e *warmServeEntry) {
	if e == nil {
		return
	}
	var killNow bool
	p.mu.Lock()
	if e.refCount > 0 {
		e.refCount--
	}
	if e.refCount == 0 {
		if e.evicted || e.dead.Load() {
			if p.entries[e.key] == e {
				delete(p.entries, e.key)
			}
			e.evicted = true
			killNow = true
		} else {
			if e.idleTimer != nil {
				e.idleTimer.Stop()
			}
			e.idleTimer = time.AfterFunc(warmServeIdleTTL, func() {
				p.expire(e)
			})
		}
	}
	p.mu.Unlock()
	if killNow {
		e.killSync()
	}
}

func (p *servePool) expire(e *warmServeEntry) {
	p.mu.Lock()
	if e.refCount > 0 {
		p.mu.Unlock()
		return
	}
	if p.entries[e.key] == e {
		delete(p.entries, e.key)
	}
	e.evicted = true
	e.idleTimer = nil
	p.mu.Unlock()
	e.killSync()
}

func (p *servePool) invalidate(e *warmServeEntry) {
	if e == nil {
		return
	}
	var killNow bool
	p.mu.Lock()
	if p.entries[e.key] == e {
		delete(p.entries, e.key)
	}
	e.evicted = true
	if e.idleTimer != nil {
		e.idleTimer.Stop()
		e.idleTimer = nil
	}
	if e.refCount == 0 {
		killNow = true
	}
	p.mu.Unlock()
	if killNow {
		e.killSync()
	}
}

func (p *servePool) closeAll() {
	p.mu.Lock()
	all := make([]*warmServeEntry, 0, len(p.entries))
	for k, e := range p.entries {
		delete(p.entries, k)
		e.evicted = true
		if e.idleTimer != nil {
			e.idleTimer.Stop()
			e.idleTimer = nil
		}
		all = append(all, e)
	}
	p.mu.Unlock()

	for _, e := range all {
		<-e.ready
		e.killSync()
	}
}

func (e *warmServeEntry) killSync() {
	if e.httpCli != nil {
		e.httpCli.CloseIdleConnections()
	}
	if e.cmd != nil && e.cmd.Process != nil {
		_ = e.cmd.Process.Kill()
	}
	if e.waitDone != nil {
		<-e.waitDone
	}
}

func (s *RemoteSource) tryStartLoopbackServe(ctx context.Context, mode openMode, probeBytes int64) {
	parent, fileName := SplitRemoteParent(s.target)
	if parent == "" || fileName == "" {
		return
	}

	var (
		baseURL string
		cli     *http.Client
		warmEnt *warmServeEntry
	)
	if warmPoolEnabled.Load() {
		var ok bool
		poolMode, start := mode, true
		if mode == openModePeekOnce {
			poolMode, start = openModePeek, false
		}
		warmEnt, ok = warmPool.acquire(ctx, parent, s.rcloneBin, s.rcloneFlags, poolMode, start)
		if ok && warmEnt != nil {
			baseURL = warmEnt.baseURL
			cli = warmEnt.httpCli
		}
	}

	if warmEnt == nil {
		cmd, waitDone, u, c, err := spawnRcloneServe(ctx, parent, s.rcloneBin, s.rcloneFlags, mode)
		if err != nil {
			return
		}
		s.serveCmd = cmd
		s.serveWait = waitDone
		baseURL = u
		cli = c
	}

	fileURL := baseURL + "/" + url.PathEscape(fileName)
	if s.size > 0 && probeBytes <= 0 {
		s.warmEntry = warmEnt
		s.serveURL = fileURL
		s.httpCli = cli
		return
	}

	// Verify Range serving works, keeping what the probe read: the file's
	// head, or with the size unknown its tail and size.
	probe := func(cli *http.Client, fileURL string) bool {
		probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if s.size <= 0 {
			body, start, total, ok := probeRangeSuffix(probeCtx, cli, fileURL, peekPrefetchTailBytes)
			if ok {
				s.size, s.tailOff, s.tailCache = total, start, body
			}
			return ok
		}
		body, ok := probeRangeSlice(probeCtx, cli, fileURL, 0, min(probeBytes, s.size)-1)
		if ok {
			s.headCache = body
		}
		return ok
	}
	statusOK := probe(cli, fileURL)

	// If a warm pooled daemon returned 404 (e.g. newly uploaded file not yet in
	// dir-cache) or died, evict it and retry once with a fresh serve daemon.
	if !statusOK && warmEnt != nil && ctx.Err() == nil {
		warmPool.invalidate(warmEnt)
		warmPool.release(warmEnt)
		// Our reference is gone: the failure path below must not release it
		// again, or it drops another job's reference and kills its daemon.
		warmEnt = nil
		if retryEnt, ok := warmPool.acquire(ctx, parent, s.rcloneBin, s.rcloneFlags, mode, true); ok && retryEnt != nil {
			fileURL = retryEnt.baseURL + "/" + url.PathEscape(fileName)
			cli = retryEnt.httpCli
			if !probe(cli, fileURL) {
				warmPool.invalidate(retryEnt)
				warmPool.release(retryEnt)
				return
			}
			s.warmEntry = retryEnt
			s.serveURL = fileURL
			s.httpCli = cli
			return
		}
	}

	if !statusOK {
		if warmEnt != nil {
			warmPool.invalidate(warmEnt)
			warmPool.release(warmEnt)
		} else {
			if s.serveCmd != nil && s.serveCmd.Process != nil {
				_ = s.serveCmd.Process.Kill()
			}
			if s.serveWait != nil {
				<-s.serveWait
			}
			s.serveCmd = nil
			s.serveWait = nil
		}
		return
	}

	s.warmEntry = warmEnt
	s.serveURL = fileURL
	s.httpCli = cli
}

// probeRangeSuffix reads the last n bytes of fileURL with a suffix range
// ("bytes=-n") and returns them with their offset and the file's size, which
// the answer's Content-Range carries.
func probeRangeSuffix(ctx context.Context, cli *http.Client, fileURL string, n int64) (body []byte, start, total int64, ok bool) {
	if cli == nil || fileURL == "" || n <= 0 {
		return nil, 0, 0, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fileURL, nil)
	if err != nil {
		return nil, 0, 0, false
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=-%d", n))
	resp, err := cli.Do(req)
	if err != nil {
		return nil, 0, 0, false
	}
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, n+1))
	_, _ = io.CopyN(io.Discard, resp.Body, 1)
	_ = resp.Body.Close()
	if rerr != nil || len(body) == 0 || int64(len(body)) > n {
		return nil, 0, 0, false
	}
	switch resp.StatusCode {
	case http.StatusPartialContent:
		first, last, size, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || last != size-1 || last-first+1 != int64(len(body)) {
			return nil, 0, 0, false
		}
		return body, first, size, true
	case http.StatusOK:
		// The whole file, shorter than n.
		return body, 0, int64(len(body)), true
	}
	return nil, 0, 0, false
}

// parseContentRange parses "bytes first-last/size" with a known size.
func parseContentRange(v string) (first, last, size int64, ok bool) {
	spec, found := strings.CutPrefix(strings.TrimSpace(v), "bytes ")
	if !found {
		return 0, 0, 0, false
	}
	span, total, found := strings.Cut(spec, "/")
	if !found {
		return 0, 0, 0, false
	}
	a, b, found := strings.Cut(span, "-")
	if !found {
		return 0, 0, 0, false
	}
	var err error
	if first, err = strconv.ParseInt(a, 10, 64); err != nil {
		return 0, 0, 0, false
	}
	if last, err = strconv.ParseInt(b, 10, 64); err != nil {
		return 0, 0, 0, false
	}
	if size, err = strconv.ParseInt(total, 10, 64); err != nil {
		return 0, 0, 0, false
	}
	if first < 0 || last < first || size <= last {
		return 0, 0, 0, false
	}
	return first, last, size, true
}

func probeRangeSlice(ctx context.Context, cli *http.Client, fileURL string, start, end int64) ([]byte, bool) {
	if cli == nil || fileURL == "" || end < start {
		return nil, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fileURL, nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	resp, err := cli.Do(req)
	if err != nil {
		return nil, false
	}
	wantLen := end - start + 1
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, wantLen+1))
	_, _ = io.CopyN(io.Discard, resp.Body, 1)
	_ = resp.Body.Close()
	if rerr != nil || (resp.StatusCode != http.StatusPartialContent && !(start == 0 && resp.StatusCode == http.StatusOK)) || int64(len(body)) < wantLen {
		return nil, false
	}
	return body[:wantLen], true
}

// PrefetchPeekWindow concurrently preloads up to the first 64 KiB (OpenSSL salt
// + PAX TOC index) AND the final 32 bytes (PKCS#7 padding tail block) in a single
// parallel RTT round-trip so Peek & NewRandomAccessDecryptor run without serial waits.
func (s *RemoteSource) PrefetchPeekWindow(ctx context.Context) {
	if s.localFile != nil || s.size <= 0 || s.serveURL == "" || s.httpCli == nil {
		return
	}

	headWant := peekPrefetchHeadBytes
	if s.size < headWant {
		headWant = s.size
	}
	tailWant := peekPrefetchTailBytes
	if s.size < tailWant {
		tailWant = s.size
	}
	tailStart := s.size - tailWant

	s.cacheMu.RLock()
	curHeadLen := int64(len(s.headCache))
	hasTail := (int64(len(s.headCache)) >= s.size) || (len(s.tailCache) >= int(tailWant) && s.tailOff == tailStart)
	s.cacheMu.RUnlock()

	needHead := curHeadLen < headWant
	needTail := !hasTail && tailStart >= headWant
	if !needHead && !needTail {
		return
	}

	parent, fileName := SplitRemoteParent(s.target)

	var (
		headBuf []byte
		headOK  bool
		tailBuf []byte
		tailOK  bool
	)
	runParallel := func() {
		var wg sync.WaitGroup
		if needHead {
			wg.Add(1)
			go func() {
				defer wg.Done()
				pCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				headBuf, headOK = probeRangeSlice(pCtx, s.httpCli, s.serveURL, curHeadLen, headWant-1)
			}()
		} else {
			headOK = true
		}
		if needTail {
			wg.Add(1)
			go func() {
				defer wg.Done()
				pCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				tailBuf, tailOK = probeRangeSlice(pCtx, s.httpCli, s.serveURL, tailStart, s.size-1)
			}()
		} else {
			tailOK = true
		}
		wg.Wait()
	}

	runParallel()

	// If a pooled warm serve went stale (404/EOF on newly added file), refresh once.
	if (!headOK || !tailOK) && s.warmEntry != nil && ctx.Err() == nil && parent != "" && fileName != "" {
		warmPool.invalidate(s.warmEntry)
		warmPool.release(s.warmEntry)
		s.warmEntry = nil
		freshEnt, ok := warmPool.acquire(ctx, parent, s.rcloneBin, s.rcloneFlags, s.mode, true)
		if ok && freshEnt != nil {
			s.warmEntry = freshEnt
			s.serveURL = freshEnt.baseURL + "/" + url.PathEscape(fileName)
			s.httpCli = freshEnt.httpCli
			runParallel()
		}
	}

	s.cacheMu.Lock()
	if needHead && headOK && int64(len(s.headCache)) == curHeadLen {
		merged := make([]byte, len(s.headCache)+len(headBuf))
		copy(merged, s.headCache)
		copy(merged[len(s.headCache):], headBuf)
		s.headCache = merged
	}
	if needTail && tailOK && len(tailBuf) == int(tailWant) {
		s.tailOff = tailStart
		s.tailCache = tailBuf
	}
	s.cacheMu.Unlock()
}

// Parallel fetch of a long head, for an embedded index larger than the
// prefetched head window: pieces of the Peek daemon's chunk size, a few at a
// time, up to a bound on what the head cache may hold.
const (
	headFetchPieceBytes = peekPrefetchHeadBytes
	headFetchParallel   = 8
	headCacheMaxBytes   = 16 << 20
)

// FetchHead extends the head cache to the file's first n bytes. A Peek
// daemon reads in 64 KiB chunks, one round trip each, so a long sequential
// read through it costs a round trip per 64 KiB; fetched as parallel
// chunk-sized pieces, the same bytes take a round trip or two. Best effort:
// what it cannot fetch is read later the ordinary way.
func (s *RemoteSource) FetchHead(ctx context.Context, n int64) {
	from := s.live()
	if from.localFile != nil || from.serveURL == "" || from.httpCli == nil {
		return
	}
	n = min(n, s.size, headCacheMaxBytes)
	s.cacheMu.RLock()
	have := int64(len(s.headCache))
	s.cacheMu.RUnlock()
	if n <= have {
		return
	}

	pieces := make([][]byte, (n-have+headFetchPieceBytes-1)/headFetchPieceBytes)
	sem := make(chan struct{}, headFetchParallel)
	var wg sync.WaitGroup
	for i := range pieces {
		start := have + int64(i)*headFetchPieceBytes
		end := min(start+headFetchPieceBytes, n) - 1
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			if body, ok := probeRangeSlice(pctx, from.httpCli, from.serveURL, start, end); ok {
				pieces[i] = body
			}
		}()
	}
	wg.Wait()

	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if int64(len(s.headCache)) != have {
		return
	}
	merged := s.headCache
	for _, p := range pieces {
		if p == nil {
			break
		}
		merged = append(merged, p...)
	}
	s.headCache = merged
}

func (s *RemoteSource) ReadAt(p []byte, off int64) (int, error) {
	return s.ReadAtContext(context.Background(), p, off)
}

func (s *RemoteSource) ReadAtContext(ctx context.Context, p []byte, off int64) (int, error) {
	if ctx != nil && ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if off < 0 {
		return 0, errors.New("offset negativo")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if off >= s.size {
		return 0, io.EOF
	}
	want := len(p)
	hitEOF := false
	if off+int64(want) > s.size {
		want = int(s.size - off)
		hitEOF = true
	}

	if s.localFile != nil {
		n, err := s.localFile.ReadAt(p[:want], off)
		if err != nil {
			return n, err
		}
		if hitEOF && want < len(p) {
			return n, io.EOF
		}
		return n, nil
	}

	s.cacheMu.RLock()
	if off+int64(want) <= int64(len(s.headCache)) {
		copy(p[:want], s.headCache[off:off+int64(want)])
		s.cacheMu.RUnlock()
		if hitEOF && want < len(p) {
			return want, io.EOF
		}
		return want, nil
	}
	if len(s.tailCache) > 0 && off >= s.tailOff && off+int64(want) <= s.tailOff+int64(len(s.tailCache)) {
		rel := off - s.tailOff
		copy(p[:want], s.tailCache[rel:rel+int64(want)])
		s.cacheMu.RUnlock()
		if hitEOF && want < len(p) {
			return want, io.EOF
		}
		return want, nil
	}
	s.cacheMu.RUnlock()

	if n := s.next.Load(); n != nil {
		return n.ReadAtContext(ctx, p, off)
	}
	if s.serveURL != "" && s.httpCli != nil {
		n, err := s.readAtHTTP(ctx, p[:want], off)
		if err == nil {
			if hitEOF && n < len(p) {
				return n, io.EOF
			}
			return n, nil
		}
		if ctx != nil && ctx.Err() != nil {
			return 0, ctx.Err()
		}
		// Fall through to rclone cat if loopback serve had a transient issue.
	}

	n, err := s.readAtRcloneCat(ctx, p[:want], off)
	if err != nil {
		return n, err
	}
	if hitEOF && n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (s *RemoteSource) readAtHTTP(parentCtx context.Context, p []byte, off int64) (int, error) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	end := off + int64(len(p)) - 1
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if parentCtx.Err() != nil {
			return 0, parentCtx.Err()
		}
		if attempt > 0 {
			if s.follow(parentCtx, lastErr) {
				return s.live().ReadAtContext(parentCtx, p, off)
			}
			sleepTimer := time.NewTimer(time.Duration(250*(1<<attempt)) * time.Millisecond)
			select {
			case <-parentCtx.Done():
				sleepTimer.Stop()
				return 0, parentCtx.Err()
			case <-sleepTimer.C:
			}
		}
		ctx, cancel := context.WithTimeout(parentCtx, 35*time.Second)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.serveURL, nil)
		if err != nil {
			cancel()
			return 0, err
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, end))
		resp, err := s.httpCli.Do(req)
		if err != nil {
			cancel()
			if parentCtx.Err() != nil {
				return 0, parentCtx.Err()
			}
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusPartialContent && !(off == 0 && resp.StatusCode == http.StatusOK) {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			cancel()
			lastErr = serveStatus(resp.StatusCode)
			continue
		}
		n, rerr := io.ReadFull(resp.Body, p)
		// Drain trailing EOF so Go's http.Transport reuses the keep-alive TCP socket.
		_, _ = io.CopyN(io.Discard, resp.Body, 1)
		_ = resp.Body.Close()
		cancel()
		if rerr == nil {
			s.failed.Store(0)
			return n, nil
		}
		if parentCtx.Err() != nil {
			return 0, parentCtx.Err()
		}
		lastErr = rerr
	}
	return 0, lastErr
}

func (s *RemoteSource) readAtRcloneCat(parentCtx context.Context, p []byte, off int64) (int, error) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if parentCtx.Err() != nil {
			return 0, parentCtx.Err()
		}
		if attempt > 0 {
			if s.follow(parentCtx, lastErr) {
				return s.live().ReadAtContext(parentCtx, p, off)
			}
			sleepTimer := time.NewTimer(time.Duration(300*(1<<attempt)) * time.Millisecond)
			select {
			case <-parentCtx.Done():
				sleepTimer.Stop()
				return 0, parentCtx.Err()
			case <-sleepTimer.C:
			}
		}
		ctx, cancel := context.WithTimeout(parentCtx, 45*time.Second)
		args := []string{
			"cat",
			"--offset", strconv.FormatInt(off, 10),
			"--count", strconv.Itoa(len(p)),
		}
		args = append(args, s.rcloneFlags...)
		args = append(args, s.target)
		cmd := exec.CommandContext(ctx, s.rcloneBin, args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := childproc.Output(cmd)
		cancel()
		if err != nil {
			if parentCtx.Err() != nil {
				return 0, parentCtx.Err()
			}
			msg := strings.TrimSpace(stderr.String())
			if msg != "" {
				lastErr = fmt.Errorf("rclone cat: %w (%s)", err, msg)
			} else {
				lastErr = fmt.Errorf("rclone cat: %w", err)
			}
			continue
		}
		if len(out) < len(p) {
			lastErr = io.ErrUnexpectedEOF
			continue
		}
		copy(p, out[:len(p)])
		s.failed.Store(0)
		return len(p), nil
	}
	return 0, lastErr
}

// OpenRangeStream opens a resilient streaming reader over exact ciphertext bytes
// [off, off+length). Used for fast partial extraction without loading large
// files into RAM.
func (s *RemoteSource) OpenRangeStream(ctx context.Context, off, length int64) (io.ReadCloser, error) {
	return s.openSingleResumedRangeStream(ctx, off, length, RemoteStreamOptions{})
}

// OpenBufferedRangeStream opens a streaming reader over ciphertext bytes
// [off, off+length). When backed by loopback rclone serve http and length exceeds
// one chunk, it uses parallel bounded-RAM HTTP Range workers with idle/straggler recovery.
func (s *RemoteSource) OpenBufferedRangeStream(ctx context.Context, off, length int64, opts RemoteStreamOptions) (io.ReadCloser, error) {
	if off < 0 || length < 0 || off+length > s.size {
		return nil, fmt.Errorf("intervalo fora dos limites do arquivo (%d+%d > %d)", off, length, s.size)
	}
	if length == 0 {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	if s.localFile != nil {
		f, err := os.Open(s.target)
		if err != nil {
			return nil, err
		}
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			_ = f.Close()
			return nil, err
		}
		return &limitReadCloser{r: io.LimitReader(f, length), c: f}, nil
	}

	chunkSize := opts.ChunkSizeBytes
	if chunkSize <= 0 {
		chunkSize = defaultRemoteStreamChunkBytes
	}
	ramBudget := opts.RAMBufferBytes
	if ramBudget <= 0 {
		ramBudget = defaultRemoteStreamRAMBytes
	}
	threads := opts.Threads
	if threads <= 0 {
		threads = maxRemoteStreamThreads
	} else if threads > maxRemoteStreamThreads {
		threads = maxRemoteStreamThreads
	}

	if s.serveURL != "" && s.httpCli != nil && threads > 1 && length > chunkSize {
		fetcher := func(reqCtx context.Context, relStart, relEnd int64, dst []byte) error {
			from := s.live()
			err := from.fetchRange(reqCtx, off+relStart, off+relEnd, dst)
			var fatal transfer.FatalRangeError
			if err != nil && reqCtx.Err() == nil && !errors.As(err, &fatal) && from.follow(reqCtx, err) {
				err = s.live().fetchRange(reqCtx, off+relStart, off+relEnd, dst)
			}
			return err
		}
		return transfer.NewFuncOrderedRangeReader(ctx, length, threads, chunkSize, ramBudget, opts.Tracker, fetcher), nil
	}

	return s.openSingleResumedRangeStream(ctx, off, length, opts)
}

// fetchRange reads the bytes from start to end into dst, with one request.
func (s *RemoteSource) fetchRange(ctx context.Context, start, end int64, dst []byte) error {
	if s.serveURL == "" || s.httpCli == nil {
		_, err := s.readAtRcloneCat(ctx, dst, start)
		return err
	}
	fetchCtx, fetchCancel := context.WithCancel(ctx)
	defer fetchCancel()

	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, s.serveURL, nil)
	if err != nil {
		return transfer.FatalRangeError{Err: err}
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	resp, err := s.httpCli.Do(req)
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return transfer.FatalRangeError{Err: fmt.Errorf("rclone serve HTTP %d (%d-%d)", resp.StatusCode, start, end)}
	}
	if resp.StatusCode != http.StatusPartialContent && !(start == 0 && resp.StatusCode == http.StatusOK && int64(len(dst)) == s.size) {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return serveStatus(resp.StatusCode)
	}
	_, rerr := transfer.ReadFullWithIdleTimeout(fetchCtx, resp.Body, fetchCancel, dst, transfer.GetReadIdleTimeout())
	if rerr == nil {
		_, _ = io.CopyN(io.Discard, resp.Body, 1)
		s.failed.Store(0)
	}
	_ = resp.Body.Close()
	if errors.Is(rerr, transfer.ErrReadIdleTimeout) {
		s.httpCli.CloseIdleConnections()
	}
	return rerr
}

// OpenBufferedFullStream opens a high-speed buffered stream for the entire archive file.
func (s *RemoteSource) OpenBufferedFullStream(ctx context.Context, opts RemoteStreamOptions) (io.ReadCloser, error) {
	return s.OpenBufferedRangeStream(ctx, 0, s.size, opts)
}

// OpenFullStream opens a single continuous stream for the entire archive file.
// onStderr receives cleaned rclone stderr lines in real time (if non-nil).
func (s *RemoteSource) OpenFullStream(ctx context.Context, onStderr func(string)) (io.ReadCloser, error) {
	if s.localFile != nil {
		return os.Open(s.target)
	}
	return s.openSingleResumedRangeStream(ctx, 0, s.size, RemoteStreamOptions{OnStderr: onStderr})
}

func (s *RemoteSource) openSingleResumedRangeStream(ctx context.Context, off, length int64, opts RemoteStreamOptions) (io.ReadCloser, error) {
	if off < 0 || length < 0 || off+length > s.size {
		return nil, fmt.Errorf("intervalo fora dos limites do arquivo (%d+%d > %d)", off, length, s.size)
	}
	if length == 0 {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	if s.localFile != nil {
		f, err := os.Open(s.target)
		if err != nil {
			return nil, err
		}
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			_ = f.Close()
			return nil, err
		}
		return &limitReadCloser{r: io.LimitReader(f, length), c: f}, nil
	}

	openFn := func(reqCtx context.Context, curOff, rem int64) (io.ReadCloser, context.CancelFunc, error) {
		from := s.live()
		fetchCtx, fetchCancel := context.WithCancel(reqCtx)
		if from.serveURL == "" || from.httpCli == nil {
			// Each `rclone cat` has its own context so the idle watchdog can
			// kill a stalled one: closing its pipe alone waits for rclone to
			// write or exit.
			rc, err := from.openRcloneCatStream(fetchCtx, curOff, rem, opts.OnStderr)
			if err != nil {
				fetchCancel()
				return nil, nil, err
			}
			return rc, fetchCancel, nil
		}
		req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, from.serveURL, nil)
		if err != nil {
			fetchCancel()
			return nil, nil, transfer.FatalRangeError{Err: err}
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", curOff, curOff+rem-1))
		resp, err := from.httpCli.Do(req)
		if err != nil {
			fetchCancel()
			return nil, nil, err
		}
		if resp.StatusCode != http.StatusPartialContent && !(curOff == 0 && resp.StatusCode == http.StatusOK && rem == s.size) {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			fetchCancel()
			return nil, nil, serveStatus(resp.StatusCode)
		}
		return resp.Body, fetchCancel, nil
	}

	return &resumableRangeReader{
		ctx:        ctx,
		baseOff:    off,
		total:      length,
		openStream: openFn,
		onIdleReset: func() {
			if from := s.live(); from.httpCli != nil {
				from.httpCli.CloseIdleConnections()
			}
		},
		onRead:  func() { s.live().failed.Store(0) },
		follow:  func(err error) bool { return s.live().follow(ctx, err) },
		tracker: opts.Tracker,
	}, nil
}

type resumableRangeReader struct {
	ctx         context.Context
	baseOff     int64
	total       int64
	readSoFar   int64
	openStream  func(ctx context.Context, off, remaining int64) (io.ReadCloser, context.CancelFunc, error)
	onIdleReset func()
	onRead      func()
	follow      func(err error) bool // whether what is read moved, and is there to be read on
	tracker     *transfer.Tracker
	cur         io.ReadCloser
	curCancel   context.CancelFunc
	errCount    int
	retryMsg    string
}

func (r *resumableRangeReader) closeCur() {
	if r.curCancel != nil {
		r.curCancel()
		r.curCancel = nil
	}
	if r.cur != nil {
		_ = r.cur.Close()
		r.cur = nil
	}
}

func (r *resumableRangeReader) Close() error {
	if r.tracker != nil && r.retryMsg != "" {
		r.tracker.ClearActivity(r.retryMsg)
		r.retryMsg = ""
	}
	r.closeCur()
	return nil
}

func (r *resumableRangeReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	const maxErrs = 8
	for r.readSoFar < r.total {
		if r.ctx.Err() != nil {
			r.closeCur()
			return 0, r.ctx.Err()
		}
		if r.tracker != nil && !r.tracker.WaitIfPaused(r.ctx.Done()) {
			r.closeCur()
			return 0, context.Canceled
		}
		if r.cur == nil {
			rem := r.total - r.readSoFar
			rc, cancelFn, err := r.openStream(r.ctx, r.baseOff+r.readSoFar, rem)
			if err != nil {
				if r.ctx.Err() != nil {
					return 0, r.ctx.Err()
				}
				var fatal transfer.FatalRangeError
				if errors.As(err, &fatal) {
					return 0, fatal.Unwrap()
				}
				if r.follow(err) {
					continue
				}
				r.errCount++
				if r.errCount >= maxErrs {
					return 0, err
				}
				if r.tracker != nil {
					r.retryMsg = fmt.Sprintf("↻ Reconectando stream remoto (%d/%d)…", r.errCount, maxErrs)
					r.tracker.SetActivity(r.retryMsg)
				}
				transfer.SleepTransferBackoff(r.ctx, r.errCount-1)
				continue
			}
			r.cur = rc
			r.curCancel = cancelFn
		}

		want := len(p)
		if rem := r.total - r.readSoFar; int64(want) > rem {
			want = int(rem)
		}
		n, err := transfer.ReadOnceWithIdleTimeout(r.ctx, r.cur, r.curCancel, p[:want], transfer.GetReadIdleTimeout())
		if n > 0 {
			r.readSoFar += int64(n)
			r.errCount = 0
			r.onRead()
			if r.tracker != nil && r.retryMsg != "" {
				r.tracker.ClearActivity(r.retryMsg)
				r.retryMsg = ""
			}
			if r.readSoFar >= r.total {
				_, _ = io.CopyN(io.Discard, r.cur, 1)
				r.closeCur()
				return n, nil
			}
			return n, nil
		}

		why := err
		if errors.Is(err, io.EOF) { // an `rclone cat` that ended tells why
			why = cmp.Or(r.cur.Close(), err)
		}
		r.closeCur()
		if r.ctx.Err() != nil {
			return 0, r.ctx.Err()
		}
		if errors.Is(err, transfer.ErrReadIdleTimeout) {
			r.onIdleReset()
		}
		if r.readSoFar >= r.total {
			return 0, io.EOF
		}
		if r.follow(why) {
			continue
		}
		r.errCount++
		if r.errCount >= maxErrs {
			if err != nil && !errors.Is(err, io.EOF) {
				return 0, err
			}
			return 0, fmt.Errorf("stream remoto incompleto: %d/%d bytes", r.readSoFar, r.total)
		}
		if r.tracker != nil {
			reason := "retomando"
			if errors.Is(err, transfer.ErrReadIdleTimeout) {
				reason = "conexão estagnada"
			}
			r.retryMsg = fmt.Sprintf("↻ Stream remoto (%s %d/%d)…", reason, r.errCount, maxErrs)
			r.tracker.SetActivity(r.retryMsg)
		}
		transfer.SleepTransferBackoff(r.ctx, r.errCount-1)
	}
	return 0, io.EOF
}

func (s *RemoteSource) openRcloneCatStream(ctx context.Context, off, length int64, onStderr func(string)) (io.ReadCloser, error) {
	args := []string{"cat"}
	if off > 0 {
		args = append(args, "--offset", strconv.FormatInt(off, 10))
	}
	if length >= 0 {
		args = append(args, "--count", strconv.FormatInt(length, 10))
	}
	args = append(args, s.rcloneFlags...)
	args = append(args, s.target)

	cmd := exec.CommandContext(ctx, s.rcloneBin, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := childproc.Start(cmd); err != nil {
		return nil, fmt.Errorf("iniciar rclone cat: %w", err)
	}

	cs := &cmdReadCloser{
		cmd:    cmd,
		stdout: stdout,
	}
	cs.stderrWG.Add(1)
	go func() {
		defer cs.stderrWG.Done()
		sc := bufio.NewScanner(stderrPipe)
		sc.Buffer(make([]byte, 4096), 64*1024)
		for sc.Scan() {
			line := cleanStderrLine(sc.Text())
			if line == "" {
				continue
			}
			cs.stderrMu.Lock()
			cs.stderrLines = append(cs.stderrLines, line)
			if len(cs.stderrLines) > 24 {
				cs.stderrLines = cs.stderrLines[len(cs.stderrLines)-24:]
			}
			cs.stderrMu.Unlock()
			if onStderr != nil {
				onStderr(line)
			}
		}
		// Keep draining if the scanner gave up (over-long line) so rclone can
		// never block on a full stderr pipe and hang Close.
		_, _ = io.Copy(io.Discard, stderrPipe)
	}()
	return cs, nil
}

func (s *RemoteSource) Close() error {
	var firstErr error
	s.closeOnce.Do(func() {
		s.moving.Lock()
		s.closed = true
		s.moving.Unlock()
		if n := s.next.Load(); n != nil {
			_ = n.Close()
		}
		if s.localFile != nil {
			firstErr = s.localFile.Close()
		}
		if s.warmEntry != nil {
			warmPool.release(s.warmEntry)
			s.warmEntry = nil
			return
		}
		if s.httpCli != nil {
			s.httpCli.CloseIdleConnections()
		}
		if s.serveCmd != nil {
			if s.serveCmd.Process != nil {
				_ = s.serveCmd.Process.Kill()
			}
			if s.serveWait != nil {
				<-s.serveWait
			} else {
				_ = s.serveCmd.Wait()
			}
		}
	})
	return firstErr
}

type limitReadCloser struct {
	r io.Reader
	c io.Closer
}

func (l *limitReadCloser) Read(p []byte) (int, error) { return l.r.Read(p) }
func (l *limitReadCloser) Close() error               { return l.c.Close() }

type cmdReadCloser struct {
	cmd         *exec.Cmd
	stdout      io.ReadCloser
	stderrMu    sync.Mutex
	stderrLines []string
	stderrWG    sync.WaitGroup
	closeOnce   sync.Once
	waitErr     error
	closed      atomic.Bool
}

func (c *cmdReadCloser) Read(p []byte) (int, error) {
	return c.stdout.Read(p)
}

func (c *cmdReadCloser) Close() error {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		_, _ = io.CopyN(io.Discard, c.stdout, 32)
		_ = c.stdout.Close()
		// Drain stderr before Wait, which closes the pipe and can drop the
		// final (error) lines.
		c.stderrWG.Wait()
		err := c.cmd.Wait()
		if err != nil {
			c.stderrMu.Lock()
			summary := strings.Join(c.stderrLines, " | ")
			c.stderrMu.Unlock()
			if summary != "" {
				c.waitErr = fmt.Errorf("rclone cat falhou: %w (%s)", err, summary)
			} else {
				c.waitErr = fmt.Errorf("rclone cat falhou: %w", err)
			}
		}
	})
	return c.waitErr
}

func cleanStderrLine(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s) >= 20 && s[4] == '/' && s[7] == '/' && s[10] == ' ' && s[13] == ':' && s[16] == ':' && s[19] == ' ' {
		s = strings.TrimSpace(s[20:])
	}
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}
