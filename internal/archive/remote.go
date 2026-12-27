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
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/i18n"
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
	// ID is what Google Drive knows it by, which several there may have the
	// same path.
	ID string `json:"-"`
	// MD5 is only there if it was asked for, and the service has it.
	MD5 string `json:"-"`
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
	ID      string `json:"ID"`
	Hashes  struct {
		MD5 string `json:"md5"` // only if asked for, and the service has it
	} `json:"Hashes"`
}

func resolveRcloneBin(bin string) (string, error) {
	if strings.TrimSpace(bin) == "" {
		bin = "rclone"
	}
	if _, err := exec.LookPath(bin); err != nil {
		return "", i18n.Errorf("`%s` wasn't found in PATH: install rclone first", bin)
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

// PathOnRemote is a target without the name of its remote; what is on this
// device has none.
func PathOnRemote(target string) string {
	_, p, _ := splitRcloneRemoteSpec(target)
	return p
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
	places, bucketed := []string{direct}, direct
	if !strings.ContainsAny(raw, "/\\") {
		bucketed = transfer.JoinRclonePath(transfer.JoinRclonePath(remoteDir, paths.AnitsuBucketForName(raw)), raw)
		if bucketed != direct {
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
	if bucketed != direct { // there may still be parts of it (Join)
		if d := FindJoins(ctx, []string{bucketed}, DeleteOptions{RcloneBin: rcloneBin, RcloneFlags: rcloneFlags})[0]; d.Err == nil {
			return bucketed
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

// withoutSystems leaves out what systems have at the top of a disk. Most of it
// can't be opened, which would be an error, and some is what was deleted.
var withoutSystems = func() []string {
	args := []string{"--ignore-case"}
	for _, name := range []string{
		"lost+found/**", ".Trash/**", ".Trash-*/**",
		"$RECYCLE.BIN/**", "System Volume Information/**", "Recovery/**", "Config.Msi/**", "WindowsApps/**", "found.*/**", "*.sys", "DumpStack.log.tmp",
		".Trashes/**", ".Spotlight-V100/**", ".DocumentRevisions-V100/**", ".TemporaryItems/**", ".fseventsd/**",
	} {
		args = append(args, "--exclude", "/"+name)
	}
	if runtime.GOOS == "android" {
		args = append(args, "--exclude", "/Android/**")
	}
	return args
}()

// listViaLsjson lists remoteDir with an `rclone lsjson` process.
func listViaLsjson(ctx context.Context, rcloneBin string, flags []string, remoteDir string, recursive bool) ([]rcloneLSJSONItem, error) {
	args := []string{"lsjson"}
	if recursive {
		args = append(args, "--recursive")
	}
	args = append(args, flags...)
	if !IsRcloneRemotePath(remoteDir) {
		args = append(args, withoutSystems...)
	}
	args = append(args, remoteDir)

	cmd := exec.CommandContext(ctx, rcloneBin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := childproc.Run(cmd); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if msg := lastReason(stderr.String()); msg != "" {
			return nil, i18n.Errorf("rclone lsjson failed: %w (%s)", err, msg)
		}
		return nil, i18n.Errorf("rclone lsjson failed: %w", err)
	}

	var rawItems []rcloneLSJSONItem
	if err := json.Unmarshal(stdout.Bytes(), &rawItems); err != nil {
		return nil, i18n.Errorf("decode the output of rclone lsjson: %w", err)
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
		return nil, i18n.Error("no rclone remote path is set (use --remote, or `anicli config set default_remote gdrive:folder`)")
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
			ID:         it.ID,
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
			return i18n.Errorf("rclone %s failed: %w (%s)", args[0], err, msg)
		}
		return i18n.Errorf("rclone %s failed: %w", args[0], err)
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
		return i18n.Error("empty remote folder name")
	}
	return runRcloneSimple(ctx, rcloneBin, rcloneFlags, "mkdir", target)
}

// StatRemote inspects the exact byte size and metadata of a single remote (or
// local) archive file.
func StatRemote(ctx context.Context, rcloneBin string, rcloneFlags []string, target string) (RemoteEntry, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return RemoteEntry{}, i18n.Error("empty destination file")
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
			return RemoteEntry{}, i18n.Errorf("rclone lsjson --stat failed: %w (%s)", err, msg)
		}
		return RemoteEntry{}, i18n.Errorf("rclone lsjson --stat failed: %w", err)
	}

	var it rcloneLSJSONItem
	if err := json.Unmarshal(stdout.Bytes(), &it); err != nil {
		return RemoteEntry{}, i18n.Errorf("decode rclone's stat: %w", err)
	}
	if it.IsDir {
		return RemoteEntry{}, i18n.Errorf("%q is a folder, not a .tar.enc file", target)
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
// A remote file is read over HTTP through an rclone process that keeps what
// it found out about the file, and its connections, between requests: the
// session's `rclone rcd` (remote_rc.go), or a loopback `rclone serve http` of
// the file's folder for inspecting media and for what the other doesn't
// serve. Without one, each read is an `rclone cat --offset --count`.
type RemoteSource struct {
	target      string
	name        string
	size        int64
	rcloneBin   string
	rcloneFlags []string
	mode        openMode

	localFile *os.File
	date      atomic.Pointer[string] // of the file, as its server says it

	// The rclone the file is read through: one of the pool, held by
	// warmEntry, or this source's own. nil if local or fallback mode.
	proc      *serveProc
	warmEntry *warmServeEntry
	serveURL  string
	byFolder  bool // by a `serve http`, which keeps saying the size and date that it first saw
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
	// openModeStream is for reading in long stretches, through the `rclone
	// rcd` that serves any folder (remote_rc.go).
	openModeStream openMode = iota
	// openModeStreamDir does it through a `rclone serve http` of the folder,
	// for what the other doesn't serve.
	openModeStreamDir
	// openModePeek is for a few short reads, through the same `rclone rcd`.
	// What that doesn't serve has a `rclone serve http` that reads little ahead.
	openModePeek
	// openModePeekOnce is openModePeek for a file whose folder won't be
	// opened again soon: one of these started for it goes away with it.
	openModePeekOnce
	openModeInspect
)

const (
	peekPrefetchHeadBytes int64 = 64 * 1024
	peekPrefetchTailBytes int64 = 32
	warmServeIdleTTL            = 90 * time.Second
	serveAnswerWait             = 30 * time.Second // for the first bytes of a request
)

var (
	warmPoolEnabled atomic.Bool
	warmPool        = &servePool{entries: make(map[string]*warmServeEntry)}
)

// EnableWarmServePool controls whether the rclone processes that serve files
// are kept and reused across Peek, Inspect, and Restore calls (enabled by TUI/CLI
// and disabled by default in isolated unit tests).
func EnableWarmServePool(enabled bool) {
	warmPoolEnabled.Store(enabled)
	if !enabled {
		CloseWarmServes()
	}
}

// CloseWarmServes shuts down all idle/active pooled rclone daemons, the one
// that lists folders included.
func CloseWarmServes() {
	warmPool.closeAll()
}

// PrewarmServeDir starts, in the background, the pooled daemon that Peek uses
// for files in remoteDir. If that is one that only serves this directory, it
// lists it, too: the first Peek then skips both the daemon's startup and the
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
		if mode == openModePeek && rcdServes(dir) {
			if e, ok := warmPool.acquire(ctx, "", bin, flags, openModeStream, true); ok {
				warmPool.release(e)
				return
			}
		}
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

// toStream has s, opened for reading an index, be read in long stretches from
// now on, and reports whether it is any good at that. It keeps of the file's
// head only what tells it from another.
func (s *RemoteSource) toStream() bool {
	if s.localFile == nil && (!s.served() || s.byFolder || s.next.Load() != nil) {
		return false
	}
	s.mode = openModeStream
	s.cacheMu.Lock()
	s.headCache = bytes.Clone(s.headCache[:min(len(s.headCache), int(serveProbeBytes))])
	s.cacheMu.Unlock()
	return true
}

// OpenRemoteStreamSource opens a local or rclone-backed file for reading in
// long stretches (OpenRangeStream). Caller MUST call Close().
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
// file through an rclone daemon when one starts.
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
		return nil, i18n.Error("empty target file")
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

// served reports whether s is read over HTTP: the rclone that serves it may
// have crashed, or been killed when memory ran out.
func (s *RemoteSource) served() bool {
	return s.serveURL != "" && s.httpCli != nil && !s.proc.ended()
}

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
		// Each chunk is a request, and a wait for its answer: chunks that
		// double soon make few of them, and ask for at most twice what is read.
		if !hasRcloneFlagPrefix(flags, "--vfs-read-chunk-size") {
			args = append(args, "--vfs-read-chunk-size", "8M")
		}
		if !hasRcloneFlagPrefix(flags, "--vfs-read-chunk-size-limit") {
			args = append(args, "--vfs-read-chunk-size-limit", "off")
		}
		// As in startRcd.
		args = append(args, "--server-write-timeout", "0")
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
			ResponseHeaderTimeout: serveAnswerWait,
			DisableCompression:    true,
		},
	}
}

// serveProc is an rclone process that serves files on this computer.
type serveProc struct {
	cmd     *exec.Cmd
	done    chan struct{} // closed when it ends
	baseURL string
	httpCli *http.Client
	// Of an `rclone rcd`: for its API, and the private folder of its socket.
	rcCli *http.Client
	dir   string
}

func (p *serveProc) ended() bool {
	if p == nil || p.done == nil {
		return false
	}
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func (p *serveProc) stop() {
	if p == nil {
		return
	}
	for _, cli := range []*http.Client{p.httpCli, p.rcCli} {
		if cli != nil {
			cli.CloseIdleConnections()
		}
	}
	if p.cmd != nil && p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
	if p.done != nil {
		<-p.done
	}
	if p.dir != "" {
		_ = os.RemoveAll(p.dir)
	}
}

// startServe starts the rclone that serves parent in mode.
func startServe(ctx context.Context, parent, bin string, flags []string, mode openMode) (*serveProc, error) {
	if mode == openModeStream {
		return startRcd(ctx, bin, flags)
	}
	return startServeHTTP(ctx, parent, bin, flags, mode)
}

func startServeHTTP(ctx context.Context, parent, bin string, flags []string, mode openMode) (*serveProc, error) {
	args := buildServeHTTPArgs(parent, flags, mode)
	cmd := exec.Command(bin, args...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = io.Discard
	if err := childproc.Start(cmd); err != nil {
		return nil, err
	}

	p := &serveProc{cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(p.done)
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

	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	select {
	case u, ok := <-addrCh:
		if !ok || u == "" {
			p.stop()
			return nil, i18n.Error("rclone serve http returned no URL")
		}
		p.baseURL, p.httpCli = u, newLoopbackHTTPClient()
		return p, nil
	case <-ctx.Done():
		p.stop()
		return nil, ctx.Err()
	case <-timer.C:
		p.stop()
		return nil, i18n.Error("timeout waiting for rclone serve http")
	}
}

type servePool struct {
	mu        sync.Mutex
	entries   map[string]*warmServeEntry
	rcdFailed map[string]time.Time // when an `rclone rcd` last didn't start
}

type warmServeEntry struct {
	pool *servePool
	key  string
	mode openMode
	*serveProc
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
// inspect took 11 s instead of under 3 on a simulated 150 ms link). That of
// openModeStream serves any folder: its parent is "".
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
			if failed, ok := p.rcdFailed[key]; !allowStart || ok && time.Since(failed) < rcdRetryAfter {
				p.mu.Unlock()
				return nil, false
			}
			e = &warmServeEntry{
				pool:  p,
				key:   key,
				mode:  mode,
				ready: make(chan struct{}),
			}
			p.entries[key] = e
			p.mu.Unlock()

			// Start outside mutex so concurrent callers coalesce on e.ready.
			proc, err := startServe(ctx, parent, bin, flags, mode)
			p.mu.Lock()
			e.serveProc = proc
			e.err = err
			if err != nil {
				if mode == openModeStream && ctx.Err() == nil {
					if p.rcdFailed == nil {
						p.rcdFailed = make(map[string]time.Time)
					}
					p.rcdFailed[key] = time.Now()
				}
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
				<-ent.done
				ent.dead.Store(true)
				ent.pool.evictIfMatch(ent)
			}(e)
			if e.evicted {
				// Shutdown ran while we were spawning.
				e.dead.Store(true)
				close(e.ready)
				p.mu.Unlock()
				e.stop()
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

// running returns the daemons of mode that run, each to be released.
func (p *servePool) running(mode openMode) (out []*warmServeEntry) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.entries {
		select {
		case <-e.ready:
		default:
			continue
		}
		if e.mode != mode || e.err != nil || e.evicted || e.dead.Load() {
			continue
		}
		if e.idleTimer != nil {
			e.idleTimer.Stop()
			e.idleTimer = nil
		}
		e.refCount++
		out = append(out, e)
	}
	return out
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
			ttl := warmServeIdleTTL
			if e.mode == openModeStream {
				ttl = rcdIdleTTL
			}
			e.idleTimer = time.AfterFunc(ttl, func() {
				p.expire(e)
			})
		}
	}
	p.mu.Unlock()
	if killNow {
		e.stop()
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
	e.stop()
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
		e.stop()
	}
}

func (p *servePool) closeAll() {
	p.mu.Lock()
	p.rcdFailed = nil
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
		e.stop()
	}
}

// tryStartLoopbackServe has s read over HTTP, if an rclone that serves its
// file starts.
func (s *RemoteSource) tryStartLoopbackServe(ctx context.Context, mode openMode, probeBytes int64) {
	switch mode {
	case openModeStream, openModePeek, openModePeekOnce:
		if rcdServes(s.target) && !errors.Is(s.tryServe(ctx, openModeStream, probeBytes), errNoServer) {
			return
		}
		if mode == openModeStream {
			mode = openModeStreamDir
		}
	}
	_ = s.tryServe(ctx, mode, probeBytes)
}

var errNoServer = i18n.Error("rclone didn't start")

// tryServe has s read through the rclone of mode, or says why it can't be:
// errNoServer if there is none.
func (s *RemoteSource) tryServe(ctx context.Context, mode openMode, probeBytes int64) error {
	parent, fileName := SplitRemoteParent(s.target)
	if parent == "" || fileName == "" {
		return errNoServer
	}
	// Verify Range serving works, keeping what the probe read: the file's
	// head, or with the size unknown its tail and size.
	probe := func(p *serveProc) error {
		if s.size > 0 && probeBytes <= 0 {
			return nil
		}
		probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		fileURL := s.urlAt(p, mode)
		if s.size <= 0 {
			// Who doesn't know the size wants the head next: both at once.
			var (
				head []byte
				date string
				wg   sync.WaitGroup
			)
			wg.Go(func() {
				n := probeBytes
				if n <= 0 {
					n = peekPrefetchHeadBytes
				}
				head, date, _ = fileHead(probeCtx, p.httpCli, fileURL, n)
			})
			body, start, total, err := probeRangeSuffix(probeCtx, p.httpCli, fileURL, peekPrefetchTailBytes)
			if err != nil {
				cancel()
			}
			wg.Wait()
			if err == nil {
				s.size, s.tailOff, s.tailCache = total, start, body
				if len(head) > 0 {
					s.headCache = head
					s.date.Store(&date)
				}
			}
			return err
		}
		body, date, err := rangeSlice(probeCtx, p.httpCli, fileURL, 0, min(probeBytes, s.size)-1)
		if err == nil {
			s.headCache = body
			s.date.Store(&date)
		}
		return err
	}

	// A pooled daemon may have died, or not know a file as new as an upload
	// that just ended: it is replaced, once.
	err := errNoServer
	for tries := 0; tries < 2 && warmPoolEnabled.Load() && ctx.Err() == nil; tries++ {
		e, ok := s.acquireServe(ctx, mode)
		if !ok {
			break
		}
		if err = probe(e.serveProc); err == nil {
			s.readThrough(e.serveProc, e, mode)
			return nil
		}
		if ctx.Err() == nil { // to give up says nothing about it
			warmPool.invalidate(e)
		}
		warmPool.release(e)
	}
	if warmPoolEnabled.Load() && mode != openModePeekOnce {
		return err
	}

	p, serr := startServe(ctx, parent, s.rcloneBin, s.rcloneFlags, mode)
	if serr != nil {
		return errNoServer
	}
	if err = probe(p); err != nil {
		p.stop()
		return err
	}
	s.readThrough(p, nil, mode)
	return nil
}

// acquireServe returns the pooled daemon that serves s in mode.
func (s *RemoteSource) acquireServe(ctx context.Context, mode openMode) (*warmServeEntry, bool) {
	parent, _ := SplitRemoteParent(s.target)
	start := true
	switch mode {
	case openModeStream:
		parent = ""
	case openModePeekOnce:
		mode, start = openModePeek, false
	}
	return warmPool.acquire(ctx, parent, s.rcloneBin, s.rcloneFlags, mode, start)
}

// readThrough has s read through p, which is e's if it is of the pool.
func (s *RemoteSource) readThrough(p *serveProc, e *warmServeEntry, mode openMode) {
	s.proc, s.warmEntry, s.serveURL, s.httpCli = p, e, s.urlAt(p, mode), p.httpCli
	s.byFolder = mode != openModeStream
}

// urlAt is where p, started in mode, serves the file of s.
func (s *RemoteSource) urlAt(p *serveProc, mode openMode) string {
	if mode == openModeStream {
		return p.baseURL + rcdPath(s.target)
	}
	_, name := SplitRemoteParent(s.target)
	return p.baseURL + "/" + url.PathEscape(name)
}

// probeRangeSuffix reads the last n bytes of fileURL with a suffix range
// ("bytes=-n") and returns them with their offset and the file's size, which
// the answer's Content-Range carries.
func probeRangeSuffix(ctx context.Context, cli *http.Client, fileURL string, n int64) (body []byte, start, total int64, err error) {
	resp, err := getRange(ctx, cli, fileURL, fmt.Sprintf("bytes=-%d", n))
	if err != nil {
		return nil, 0, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		return nil, 0, 0, answerError(resp)
	}
	body, err = io.ReadAll(io.LimitReader(resp.Body, n+1))
	if err != nil {
		return nil, 0, 0, err
	}
	_, _ = io.CopyN(io.Discard, resp.Body, 1)
	if resp.StatusCode == http.StatusOK { // the whole file, shorter than n
		start, total = 0, int64(len(body))
	} else {
		var last int64
		var ok bool
		start, last, total, ok = parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || last != total-1 || last-start+1 != int64(len(body)) {
			total = 0
		}
	}
	if total == 0 || int64(len(body)) > n {
		return nil, 0, 0, i18n.Error("unexpected answer from rclone")
	}
	return body, start, total, nil
}

// fileHead reads the first n bytes of fileURL, or all of a shorter one, and
// returns the date that the server gives it.
func fileHead(ctx context.Context, cli *http.Client, fileURL string, n int64) (body []byte, date string, err error) {
	resp, err := getRange(ctx, cli, fileURL, fmt.Sprintf("bytes=0-%d", n-1))
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	size := resp.ContentLength // of an answer with all of it
	if resp.StatusCode == http.StatusPartialContent {
		first, _, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || first != 0 {
			return nil, "", i18n.Error("unexpected answer from rclone")
		}
		size = total
	} else if resp.StatusCode != http.StatusOK || size < 0 {
		return nil, "", answerError(resp)
	}
	body = make([]byte, min(n, size))
	if _, err := io.ReadFull(resp.Body, body); err != nil {
		return nil, "", err
	}
	_, _ = io.CopyN(io.Discard, resp.Body, 1)
	return body, resp.Header.Get("Last-Modified"), nil
}

// getRange asks for a range of fileURL, whose body is to be closed.
func getRange(ctx context.Context, cli *http.Client, fileURL, spec string) (*http.Response, error) {
	if cli == nil || fileURL == "" {
		return nil, i18n.Error("no rclone to serve the file")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fileURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", spec)
	return cli.Do(req)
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

func probeRangeSlice(ctx context.Context, cli *http.Client, fileURL string, start, end int64) ([]byte, error) {
	body, _, err := rangeSlice(ctx, cli, fileURL, start, end)
	return body, err
}

// rangeSlice also returns the date that the server gives the file.
func rangeSlice(ctx context.Context, cli *http.Client, fileURL string, start, end int64) (body []byte, date string, err error) {
	resp, err := getRange(ctx, cli, fileURL, fmt.Sprintf("bytes=%d-%d", start, end))
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent && !(start == 0 && resp.StatusCode == http.StatusOK) {
		return nil, "", answerError(resp)
	}
	body = make([]byte, end-start+1)
	if _, err := io.ReadFull(resp.Body, body); err != nil {
		return nil, "", err
	}
	_, _ = io.CopyN(io.Discard, resp.Body, 1)
	return body, resp.Header.Get("Last-Modified"), nil
}

var errReplaced = i18n.Error("the file was replaced by another while it was being read: try again")

// stillThat makes sure that what is there now, with this size and date, is the
// file that s was opened with, and not one that took its name since. That one
// may have the same size, but hardly the same date. first reads the first n
// bytes of what is there.
func (s *RemoteSource) stillThat(size int64, date string, first func(n int64) ([]byte, error)) error {
	if size != s.size {
		return errReplaced
	}
	was := s.date.Load()
	if was != nil && *was == date {
		return nil
	}
	if was != nil { // some services give another date each time
		if err := s.sameStart(first); err != nil {
			return err
		}
	}
	s.date.Store(&date)
	return nil
}

// sameStart makes sure of the same by the first bytes alone.
func (s *RemoteSource) sameStart(first func(n int64) ([]byte, error)) error {
	s.cacheMu.RLock()
	head := s.headCache[:min(len(s.headCache), int(serveProbeBytes))]
	s.cacheMu.RUnlock()
	if len(head) == 0 {
		return nil
	}
	if now, err := first(int64(len(head))); err == nil && !bytes.Equal(now, head) {
		return errReplaced
	}
	return nil
}

// isAbout is stillThat for an answer with a range of the file.
func (s *RemoteSource) isAbout(ctx context.Context, resp *http.Response) error {
	_, _, size, ok := parseContentRange(resp.Header.Get("Content-Range"))
	if !ok {
		return nil
	}
	return s.stillThat(size, resp.Header.Get("Last-Modified"), s.start(ctx))
}

// start reads the first bytes of what is there now.
func (s *RemoteSource) start(ctx context.Context) func(n int64) ([]byte, error) {
	return func(n int64) ([]byte, error) { return probeRangeSlice(ctx, s.httpCli, s.serveURL, 0, n-1) }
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

	var (
		headBuf, tailBuf []byte
		headErr, tailErr error
		date             string
	)
	runParallel := func() {
		var wg sync.WaitGroup
		if needHead {
			wg.Add(1)
			go func() {
				defer wg.Done()
				pCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				headBuf, date, headErr = rangeSlice(pCtx, s.httpCli, s.serveURL, curHeadLen, headWant-1)
			}()
		}
		if needTail {
			wg.Add(1)
			go func() {
				defer wg.Done()
				pCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				tailBuf, tailErr = probeRangeSlice(pCtx, s.httpCli, s.serveURL, tailStart, s.size-1)
			}()
		}
		wg.Wait()
	}

	runParallel()

	// If a pooled warm serve went stale (404/EOF on newly added file), refresh once.
	if (headErr != nil || tailErr != nil) && s.warmEntry != nil && ctx.Err() == nil {
		mode := s.warmEntry.mode
		warmPool.invalidate(s.warmEntry)
		warmPool.release(s.warmEntry)
		s.warmEntry = nil
		if fresh, ok := s.acquireServe(ctx, mode); ok {
			s.readThrough(fresh.serveProc, fresh, mode)
			runParallel()
		}
	}

	s.cacheMu.Lock()
	if needHead && headErr == nil && int64(len(s.headCache)) == curHeadLen {
		s.date.CompareAndSwap(nil, &date)
		merged := make([]byte, len(s.headCache)+len(headBuf))
		copy(merged, s.headCache)
		copy(merged[len(s.headCache):], headBuf)
		s.headCache = merged
	}
	if needTail && tailErr == nil {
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
			if body, err := probeRangeSlice(pctx, from.httpCli, from.serveURL, start, end); err == nil {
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
		return 0, i18n.Error("negative offset")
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
	if s.served() {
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
		if errors.Is(err, errReplaced) {
			return 0, err
		}
		// Fall through to rclone cat if loopback serve had a transient issue.
	}

	n, err := s.readAtRcloneCat(ctx, p[:want], off)
	if err != nil {
		return n, err
	}
	if s.cacheMu.Lock(); off == 0 && len(s.headCache) == 0 { // they tell it from another file (stillThat)
		s.headCache = slices.Clone(p[:min(n, int(serveProbeBytes))])
	}
	s.cacheMu.Unlock()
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
			lastErr = answerError(resp)
			_ = resp.Body.Close()
			cancel()
			continue
		}
		if err := s.isAbout(ctx, resp); err != nil {
			cancel()
			_ = resp.Body.Close()
			return 0, err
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

// catAfter is how many times in a row a stream stops over HTTP without a byte
// before it is tried with `rclone cat`, which also says what is wrong.
const catAfter = 2

// OpenRangeStream opens the bytes [off, off+length) of the file for reading
// in order. They come in one request, which on Drive is as fast as the link
// (several at once gain nothing there), and when it breaks another goes on
// from where it was. tracker, if not nil, pauses it and shows what it waits
// for.
func (s *RemoteSource) OpenRangeStream(ctx context.Context, off, length int64, tracker *transfer.Tracker) (io.ReadCloser, error) {
	if off < 0 || length < 0 || off+length > s.size {
		return nil, i18n.Errorf("the file only has %s now", transfer.FormatBytes(s.size))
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

	var onStderr func(string)
	if tracker != nil {
		onStderr = func(line string) { tracker.SetNotice("rclone: " + line) }
	}
	openFn := func(reqCtx context.Context, curOff, rem int64, failed int) (io.ReadCloser, context.CancelFunc, error) {
		from := s.live()
		fetchCtx, fetchCancel := context.WithCancel(reqCtx)
		if !from.served() || failed >= catAfter {
			// It reads whatever is there under that name.
			if st, err := statRemotePath(fetchCtx, from.rcloneBin, from.rcloneFlags, from.target); err == nil && st.Size >= 0 {
				if err := from.stillThat(st.Size, st.ModTime.UTC().Format(http.TimeFormat), func(n int64) ([]byte, error) {
					rc, err := from.openRcloneCatStream(fetchCtx, 0, n, nil)
					if err != nil {
						return nil, err
					}
					defer rc.Close()
					return io.ReadAll(rc)
				}); err != nil {
					fetchCancel()
					return nil, nil, err
				}
			}
			// Each `rclone cat` has its own context so the idle watchdog can
			// kill a stalled one: closing its pipe alone waits for rclone to
			// write or exit.
			rc, err := from.openRcloneCatStream(fetchCtx, curOff, rem, onStderr)
			if err != nil {
				fetchCancel()
				return nil, nil, err
			}
			return rc, fetchCancel, nil
		}
		resp, err := getRange(fetchCtx, from.httpCli, from.serveURL, fmt.Sprintf("bytes=%d-%d", curOff, curOff+rem-1))
		if err != nil {
			fetchCancel()
			return nil, nil, err
		}
		if resp.StatusCode != http.StatusPartialContent && !(curOff == 0 && resp.StatusCode == http.StatusOK && rem == s.size) {
			err := answerError(resp)
			_ = resp.Body.Close()
			fetchCancel()
			return nil, nil, err
		}
		err = from.isAbout(fetchCtx, resp)
		if err == nil && from.byFolder {
			err = from.sameStart(from.start(fetchCtx))
		}
		if err != nil {
			fetchCancel()
			_ = resp.Body.Close()
			return nil, nil, err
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
		tracker: tracker,
	}, nil
}

type resumableRangeReader struct {
	ctx         context.Context
	baseOff     int64
	total       int64
	readSoFar   int64
	openStream  func(ctx context.Context, off, remaining int64, failed int) (io.ReadCloser, context.CancelFunc, error)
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
	const maxErrs, goneErrs = 8, 4 // in a row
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
			rc, cancelFn, err := r.openStream(r.ctx, r.baseOff+r.readSoFar, rem, r.errCount)
			if err != nil {
				if r.ctx.Err() != nil {
					return 0, r.ctx.Err()
				}
				if errors.Is(err, errReplaced) {
					return 0, err
				}
				if r.follow(err) {
					continue
				}
				r.errCount++
				if r.errCount >= maxErrs || r.errCount >= goneErrs && isGone(err) {
					return 0, err
				}
				if r.tracker != nil {
					r.retryMsg = i18n.F("↻ Reconnecting remote stream (%d/%d)…", r.errCount, maxErrs)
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
		if r.errCount >= maxErrs || r.errCount >= goneErrs && isGone(why) {
			if why == nil || errors.Is(why, io.EOF) {
				return 0, i18n.Errorf("incomplete remote stream: %d/%d bytes", r.readSoFar, r.total)
			}
			return 0, why
		}
		if r.tracker != nil {
			reason := i18n.T("resuming")
			if errors.Is(err, transfer.ErrReadIdleTimeout) {
				reason = i18n.T("stalled connection")
			}
			r.retryMsg = i18n.F("↻ Remote stream (%s %d/%d)…", reason, r.errCount, maxErrs)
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
		return nil, i18n.Errorf("start rclone cat: %w", err)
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
		s.proc.stop()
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
			summary := lastReason(strings.Join(c.stderrLines, "\n"))
			c.stderrMu.Unlock()
			if summary != "" {
				c.waitErr = i18n.Errorf("rclone cat failed: %w (%s)", err, summary)
			} else {
				c.waitErr = i18n.Errorf("rclone cat failed: %w", err)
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
