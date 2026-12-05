package archive

import (
	"bufio"
	"bytes"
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
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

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
}

type ListOptions struct {
	RemoteDir   string
	Recursive   bool
	IncludeAll  bool
	RcloneBin   string
	RcloneFlags []string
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
	var out []string
	skipNext := false
	for _, f := range flags {
		if skipNext {
			skipNext = false
			continue
		}
		if f == "--size" {
			skipNext = true
			continue
		}
		if strings.HasPrefix(f, "--size=") {
			continue
		}
		out = append(out, f)
	}
	return out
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
// ("0-9" or "Letra A".."Letra Z") when present.
func ResolveRemoteArchiveTarget(ctx context.Context, remoteDir, nameOrPath, rcloneBin string) string {
	direct := ResolveRemoteTarget(remoteDir, nameOrPath)
	raw := strings.TrimSpace(nameOrPath)
	if raw == "" || strings.TrimSpace(remoteDir) == "" {
		return direct
	}
	if _, _, isRem := splitRcloneRemoteSpec(raw); isRem || strings.ContainsAny(raw, "/\\") {
		return direct
	}
	if _, err := os.Stat(raw); err == nil {
		return direct
	}
	bucket := paths.AnitsuBucketForName(raw)
	bucketed := transfer.JoinRclonePath(transfer.JoinRclonePath(remoteDir, bucket), raw)
	if bucketed == direct {
		return direct
	}
	if exists, _ := transfer.RemoteFileExists(ctx, rcloneBin, direct); exists {
		return direct
	}
	if exists, _ := transfer.RemoteFileExists(ctx, rcloneBin, bucketed); exists {
		return bucketed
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

func isInternalSyncEntry(rel string) bool {
	parts := strings.Split(strings.Trim(strings.ReplaceAll(rel, "\\", "/"), "/"), "/")
	for _, p := range parts {
		if strings.HasPrefix(strings.ToLower(p), ".anicli") {
			return true
		}
	}
	return false
}

// ListRemote lists archives (and subdirectories when non-recursive) in
// opts.RemoteDir via `rclone lsjson`.
func ListRemote(ctx context.Context, opts ListOptions) ([]RemoteEntry, error) {
	remoteDir := strings.TrimSpace(opts.RemoteDir)
	if remoteDir == "" {
		return nil, errors.New("caminho remoto rclone não configurado (use --remote ou `anicli config set default_remote gdrive:pasta`)")
	}
	rcloneBin, err := resolveRcloneBin(opts.RcloneBin)
	if err != nil {
		return nil, err
	}

	args := []string{"lsjson"}
	if opts.Recursive {
		args = append(args, "--recursive")
	}
	args = append(args, filterReadFlags(opts.RcloneFlags)...)
	args = append(args, remoteDir)

	cmd := exec.CommandContext(ctx, rcloneBin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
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

	entries := make([]RemoteEntry, 0, len(rawItems))
	for _, it := range rawItems {
		rel := strings.TrimLeft(strings.ReplaceAll(it.Path, "\\", "/"), "/")
		name := it.Name
		if name == "" {
			name = path.Base(rel)
		}
		isArch := !it.IsDir && IsArchiveName(name)
		if !opts.IncludeAll {
			if isInternalSyncEntry(rel) {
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

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].RelPath) < strings.ToLower(entries[j].RelPath)
	})
	return entries, nil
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
	if err := cmd.Run(); err != nil {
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

	localFile *os.File

	// Loopback rclone serve http session (nil if local or fallback mode)
	serveCmd  *exec.Cmd
	serveURL  string
	httpCli   *http.Client
	closeOnce sync.Once

	// Cached initial header bytes (0..16) from probe to avoid redundant GETs
	headCache []byte
}

type openMode int

const (
	openModeFull openMode = iota
	openModePeek
	openModePartial
)

// OpenRemoteSource opens a local or rclone-backed archive for random-access
// peeking and ranged/full streaming. Caller MUST call Close().
func OpenRemoteSource(ctx context.Context, target, rcloneBin string, rcloneFlags []string, knownSize int64) (*RemoteSource, error) {
	return openRemoteSource(ctx, target, rcloneBin, rcloneFlags, knownSize, openModePeek)
}

func openRemoteSource(ctx context.Context, target, rcloneBin string, rcloneFlags []string, knownSize int64, mode openMode) (*RemoteSource, error) {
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
			localFile: f,
		}, nil
	}

	bin, err := resolveRcloneBin(rcloneBin)
	if err != nil {
		return nil, err
	}
	flags := filterReadFlags(rcloneFlags)

	size := knownSize
	_, name := SplitRemoteParent(target)
	if size <= 0 {
		st, err := StatRemote(ctx, bin, flags, target)
		if err != nil {
			return nil, err
		}
		size = st.Size
		if st.Name != "" {
			name = st.Name
		}
	}

	src := &RemoteSource{
		target:      target,
		name:        name,
		size:        size,
		rcloneBin:   bin,
		rcloneFlags: flags,
	}
	if mode == openModePeek || mode == openModePartial {
		// Best-effort fast loopback serve http; silently falls back to `rclone cat` on failure.
		src.tryStartLoopbackServe(ctx, mode == openModePeek)
	}
	return src, nil
}

func (s *RemoteSource) Size() int64     { return s.size }
func (s *RemoteSource) Name() string    { return s.name }
func (s *RemoteSource) Target() string  { return s.target }
func (s *RemoteSource) FastServe() bool { return s.serveURL != "" }

// ParseServeBaseURL extracts a valid "http://127.0.0.1:<port>" base URL from a
// line emitted by `rclone serve http` (handling both `Serving on http://.../`
// and modern rclone's slice format `Serving on [http://127.0.0.1:43210/]`).
func ParseServeBaseURL(line string) (string, bool) {
	idx := strings.Index(line, "http://127.0.0.1:")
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

func (s *RemoteSource) tryStartLoopbackServe(ctx context.Context, tinyChunks bool) {
	parent, fileName := SplitRemoteParent(s.target)
	if parent == "" || fileName == "" {
		return
	}
	args := []string{"serve", "http", parent, "--addr", "127.0.0.1:0"}
	if tinyChunks {
		// Critical for fast Peek: disable rclone's 16 MiB AsyncReader read-ahead
		// and 128 MiB VFS chunk reads so each tar header seek transfers ~16-64 KiB!
		args = append(args,
			"--buffer-size", "0",
			"--vfs-read-chunk-size", "64K",
			"--vfs-read-chunk-size-limit", "64K",
		)
	}
	args = append(args, s.rcloneFlags...)

	cmd := exec.Command(s.rcloneBin, args...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return
	}
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		return
	}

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

	var baseURL string
	timer := time.NewTimer(15 * time.Second)
	select {
	case u, ok := <-addrCh:
		timer.Stop()
		if !ok || u == "" {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return
		}
		baseURL = u
	case <-ctx.Done():
		timer.Stop()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return
	case <-timer.C:
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return
	}

	fileURL := baseURL + "/" + url.PathEscape(fileName)
	cli := &http.Client{
		Transport: &http.Transport{
			DialContext: (&net.Dialer{
				Timeout:   5 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			MaxIdleConns:          16,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       60 * time.Second,
			ResponseHeaderTimeout: 60 * time.Second,
			DisableCompression:    true,
		},
	}

	// Verify Range serving works and cache the 16-byte OpenSSL header in one shot.
	probeEnd := int64(15)
	if s.size > 0 && s.size-1 < probeEnd {
		probeEnd = s.size - 1
	}
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, fileURL, nil)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", probeEnd))
	resp, err := cli.Do(req)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return
	}
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, probeEnd+2))
	_, _ = io.CopyN(io.Discard, resp.Body, 1)
	_ = resp.Body.Close()
	if rerr != nil || (resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK) || int64(len(body)) < probeEnd+1 {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return
	}

	s.serveCmd = cmd
	s.serveURL = fileURL
	s.httpCli = cli
	s.headCache = body[:probeEnd+1]
}

func (s *RemoteSource) ReadAt(p []byte, off int64) (int, error) {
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
		return s.localFile.ReadAt(p, off)
	}
	if off == 0 && len(s.headCache) >= want {
		copy(p[:want], s.headCache[:want])
		if hitEOF && want < len(p) {
			return want, io.EOF
		}
		return want, nil
	}

	if s.serveURL != "" && s.httpCli != nil {
		n, err := s.readAtHTTP(p[:want], off)
		if err == nil {
			if hitEOF && n < len(p) {
				return n, io.EOF
			}
			return n, nil
		}
		// Fall through to rclone cat if loopback serve had a transient issue.
	}

	n, err := s.readAtRcloneCat(p[:want], off)
	if err != nil {
		return n, err
	}
	if hitEOF && n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (s *RemoteSource) readAtHTTP(p []byte, off int64) (int, error) {
	end := off + int64(len(p)) - 1
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(250*(1<<attempt)) * time.Millisecond)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.serveURL, nil)
		if err != nil {
			cancel()
			return 0, err
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, end))
		resp, err := s.httpCli.Do(req)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusPartialContent && !(off == 0 && resp.StatusCode == http.StatusOK) {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			cancel()
			lastErr = fmt.Errorf("rclone serve HTTP %d", resp.StatusCode)
			continue
		}
		n, rerr := io.ReadFull(resp.Body, p)
		// Drain trailing EOF so Go's http.Transport reuses the keep-alive TCP socket.
		_, _ = io.CopyN(io.Discard, resp.Body, 1)
		_ = resp.Body.Close()
		cancel()
		if rerr == nil {
			return n, nil
		}
		lastErr = rerr
	}
	return 0, lastErr
}

func (s *RemoteSource) readAtRcloneCat(p []byte, off int64) (int, error) {
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(300*(1<<attempt)) * time.Millisecond)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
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
		out, err := cmd.Output()
		cancel()
		if err != nil {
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
		return len(p), nil
	}
	return 0, lastErr
}

// OpenRangeStream opens a streaming reader over exact ciphertext bytes
// [off, off+length). Used for fast partial extraction without loading large
// files into RAM.
func (s *RemoteSource) OpenRangeStream(ctx context.Context, off, length int64) (io.ReadCloser, error) {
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

	if s.serveURL != "" && s.httpCli != nil {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.serveURL, nil)
		if err == nil {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+length-1))
			resp, derr := s.httpCli.Do(req)
			if derr == nil {
				if resp.StatusCode == http.StatusPartialContent || (off == 0 && resp.StatusCode == http.StatusOK) {
					return &limitReadCloser{r: io.LimitReader(resp.Body, length), c: resp.Body}, nil
				}
				_ = resp.Body.Close()
			}
		}
	}

	return s.openRcloneCatStream(ctx, off, length, nil)
}

// OpenFullStream opens a single continuous stream for the entire archive file.
// onStderr receives cleaned rclone stderr lines in real time (if non-nil).
func (s *RemoteSource) OpenFullStream(ctx context.Context, onStderr func(string)) (io.ReadCloser, error) {
	if s.localFile != nil {
		return os.Open(s.target)
	}
	return s.openRcloneCatStream(ctx, 0, -1, onStderr)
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
	if err := cmd.Start(); err != nil {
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
	}()
	return cs, nil
}

func (s *RemoteSource) Close() error {
	var firstErr error
	s.closeOnce.Do(func() {
		if s.localFile != nil {
			firstErr = s.localFile.Close()
		}
		if s.httpCli != nil {
			s.httpCli.CloseIdleConnections()
		}
		if s.serveCmd != nil {
			if s.serveCmd.Process != nil {
				_ = s.serveCmd.Process.Kill()
			}
			_ = s.serveCmd.Wait()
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
		err := c.cmd.Wait()
		c.stderrWG.Wait()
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
