package player

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// Item is one media file exposed to external players.
type Item struct {
	Name   string // file name with extension (URL tail, so players detect the container)
	Title  string // display label (path relative to the selection)
	Size   int64
	Badge  string // source badge: [Anitsu] [World] [Local] [Rem] [Nyaa] [rclone]
	Origin string // full origin (remote path, archive › entry, torrent › file)

	Source  SourceKind
	Path    string // slash path within the source: remote path, archive entry, file inside the torrent (release folder included), absolute local path
	Rel     string // Path relative to the folder that was asked for (file name for a single file); torrents: relative to the release folder
	Release string // torrent title

	// OpenAt opens a sequential reader positioned at byte off (HTTP, rclone
	// and archive sources). Seeks reopen lazily at the new offset.
	OpenAt func(ctx context.Context, off int64) (io.ReadCloser, error)
	// OpenSeeker opens a natively seekable reader (local files, torrent
	// readers). Preferred over OpenAt when set.
	OpenSeeker func(ctx context.Context) (io.ReadSeekCloser, error)
	// Discard deletes what reading the item left on disk (torrents only; nil
	// otherwise), once its open readers close. The item must not be read
	// again.
	Discard func()
}

// SourceKind says what kind of source an Item comes from.
type SourceKind int

const (
	SourceAnitsu SourceKind = iota // Anitsu Cloud / World Cloud
	SourceLocal
	SourceRclone  // plain file on an rclone remote
	SourceArchive // entry of a .tar.enc container
	SourceTorrent
)

// Library is the set of resolved items plus the resources (torrent session,
// rclone/archive sources) that must stay open while they are served.
type Library struct {
	Items    []Item
	Warnings []string // targets that failed while others resolved

	mu      sync.Mutex
	closers []func()
	status  []func() string
	closed  bool
}

// AddCloser registers fn to run when the library closes (reverse order).
func (l *Library) AddCloser(fn func()) {
	if fn == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		go fn()
		return
	}
	l.closers = append(l.closers, fn)
}

// AddStatus registers a live status line provider (e.g. torrent swarm).
func (l *Library) AddStatus(fn func() string) {
	if fn == nil {
		return
	}
	l.mu.Lock()
	l.status = append(l.status, fn)
	l.mu.Unlock()
}

// Status joins the live status lines of every source.
func (l *Library) Status() string {
	l.mu.Lock()
	fns := append([]func() string(nil), l.status...)
	l.mu.Unlock()
	var parts []string
	for _, fn := range fns {
		if s := strings.TrimSpace(fn()); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " · ")
}

// Close releases every source. Safe to call more than once.
func (l *Library) Close() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	fns := l.closers
	l.closers = nil
	l.status = nil
	l.mu.Unlock()
	for i := len(fns) - 1; i >= 0; i-- {
		fns[i]()
	}
}

// ServeOptions configures the playback server.
type ServeOptions struct {
	// Bind selects who can reach the server: "" or "127.0.0.1" (this device
	// only, default), "lan"/"0.0.0.0" (local network: TVs, phones, tablets)
	// or an explicit address.
	Bind string
	// Port to listen on; 0 picks a free one.
	Port int
	// ShareIP is the address put in the URLs for other devices when Bind
	// listens on every interface ("" = the default-route address, see
	// LANAddrs). Ignored for other binds.
	ShareIP string
	// OnBytes receives served byte counts (live speed in progress UIs).
	OnBytes func(n int64)
	// CacheBytes bounds the RAM kept of recently served remote media, so a
	// player reading again what it just had (mpv on every track switch, see
	// DefaultCacheBytes) gets it at once: 0 = DefaultCacheBytes, < 0 = off.
	CacheBytes int64
	// CacheHeadBytes, when set, keeps only that much from where each upstream
	// stream starts: the headers and indexes of many files instead of the
	// last stretch of one.
	CacheHeadBytes int64
}

// Stats is a snapshot of the server activity.
type Stats struct {
	Requests    int64
	Active      int64 // in-flight media responses (open player connections)
	BytesServed int64
	LastItem    int // index of the last requested item; -1 before any request
	LastAccess  time.Time
	Uptime      time.Duration
	Source      string // live source status (e.g. torrent swarm)
}

// Session is a running playback server. Every URL carries a random token, so
// other apps or devices cannot enumerate it.
type Session struct {
	lib       *Library
	items     []Item
	token     string
	ln        net.Listener
	srv       *http.Server
	localHost string                 // host:port for players on this device
	shareHost atomic.Pointer[string] // host:port reachable from other devices (== localHost when local-only)
	shared    bool
	wildcard  bool   // listens on every interface: SetShareIP can switch shareHost
	port      string // the port actually listened on
	onBytes   func(int64)
	started   time.Time
	cache     *playCache // recently served bytes of remote items (nil = off)

	ctx       context.Context
	cancel    context.CancelFunc
	closeOnce sync.Once
	closed    chan struct{}

	requests atomic.Int64
	plReqs   atomic.Int64 // playlist GETs
	active   atomic.Int64
	served   atomic.Int64
	lastItem atomic.Int64 // 1-based; 0 = none
	lastAt   atomic.Int64 // unix nanos
}

// Serve starts the playback server for lib and takes ownership of it: the
// library is closed together with the session (or right away on failure).
// Cancelling ctx stops the session.
func Serve(ctx context.Context, lib *Library, opts ServeOptions) (*Session, error) {
	if lib == nil || len(lib.Items) == 0 {
		if lib != nil {
			lib.Close()
		}
		return nil, errors.New("nenhum arquivo de vídeo ou áudio para reproduzir")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	listenHost, wildcard, explicit := parseBind(opts.Bind)
	port := opts.Port
	if port < 0 || port > 65535 {
		port = 0
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(listenHost, strconv.Itoa(port)))
	if err != nil {
		lib.Close()
		return nil, fmt.Errorf("iniciar servidor do player em %s: %w", net.JoinHostPort(listenHost, strconv.Itoa(port)), err)
	}
	actualPort := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)

	localIP, shareIP := listenHost, listenHost
	shared := explicit
	if wildcard {
		localIP, shareIP = "127.0.0.1", "127.0.0.1"
		shared = true
		if ip := shareIPLiteral(opts.ShareIP); ip != "" {
			shareIP = ip
		} else if ip := lanIPv4(); ip != "" {
			shareIP = ip
		}
	}

	var tok [16]byte
	if _, err := rand.Read(tok[:]); err != nil {
		_ = ln.Close()
		lib.Close()
		return nil, err
	}

	items := make([]Item, len(lib.Items))
	for i, it := range lib.Items {
		it.Name = safeItemName(it.Name, i)
		if strings.TrimSpace(it.Title) == "" {
			it.Title = it.Name
		}
		items[i] = it
	}

	sctx, cancel := context.WithCancel(context.Background())
	s := &Session{
		lib:       lib,
		items:     items,
		token:     hex.EncodeToString(tok[:]),
		ln:        ln,
		localHost: net.JoinHostPort(localIP, actualPort),
		shared:    shared,
		wildcard:  wildcard,
		port:      actualPort,
		onBytes:   opts.OnBytes,
		started:   time.Now(),
		cache:     newPlayCache(cacheBudget(opts.CacheBytes)),
		ctx:       sctx,
		cancel:    cancel,
		closed:    make(chan struct{}),
	}
	if s.cache != nil {
		s.cache.head = opts.CacheHeadBytes
	}
	shareHost := net.JoinHostPort(shareIP, actualPort)
	s.shareHost.Store(&shareHost)
	s.srv = &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       2 * time.Minute,
		BaseContext:       func(net.Listener) context.Context { return sctx },
	}
	go func() { _ = s.srv.Serve(ln) }()
	go func() {
		select {
		case <-ctx.Done():
			s.Close()
		case <-sctx.Done():
		}
	}()
	return s, nil
}

func cacheBudget(n int64) int64 {
	if n == 0 {
		return DefaultCacheBytes
	}
	return n
}

// parseBind maps the bind setting to a listen host. wildcard means "all
// interfaces" (URLs then use loopback locally and the LAN IP for sharing);
// explicit means a concrete non-loopback address was requested.
func parseBind(bind string) (host string, wildcard, explicit bool) {
	b := strings.ToLower(strings.TrimSpace(bind))
	switch b {
	case "", "local", "localhost", "loopback", "127.0.0.1":
		return "127.0.0.1", false, false
	case "lan", "rede", "all", "*", "0.0.0.0":
		return "0.0.0.0", true, false
	case "::", "[::]":
		return "::", true, false
	}
	b = strings.Trim(b, "[]")
	if ip := net.ParseIP(b); ip != nil {
		return ip.String(), false, !ip.IsLoopback()
	}
	return b, false, true
}

// shareIPLiteral normalizes ip for share URLs ("" when it is not a usable
// address).
func shareIPLiteral(ip string) string {
	parsed := net.ParseIP(strings.Trim(strings.TrimSpace(ip), "[]"))
	if parsed == nil || parsed.IsUnspecified() {
		return ""
	}
	return parsed.String()
}

func safeItemName(name string, i int) string {
	base := paths.SafeName(path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/")))
	if base == "" || base == "." || base == "/" {
		base = fmt.Sprintf("item-%d%s", i+1, extOf(name))
	}
	return base
}

// Items returns the served items in playlist order.
func (s *Session) Items() []Item { return s.items }

// Shared reports whether other devices can reach the server.
func (s *Session) Shared() bool { return s.shared }

// Done is closed once the session has fully shut down.
func (s *Session) Done() <-chan struct{} { return s.closed }

func (s *Session) share() string { return *s.shareHost.Load() }

// ShareIP is the address in the URLs for other devices.
func (s *Session) ShareIP() string {
	host, _, err := net.SplitHostPort(s.share())
	if err != nil {
		return ""
	}
	return host
}

// ShareIPSelectable reports whether SetShareIP can switch the address: the
// server listens on every interface ("lan" bind).
func (s *Session) ShareIPSelectable() bool { return s.wildcard }

// SetShareIP points the URLs for other devices (ShareItemURL,
// SharePlaylistURL, IndexURL) at ip, normally one of LANAddrs: the network
// the TV or phone is on (Wi-Fi, Tailscale) when the default route leads
// elsewhere (VPN, WSL or Docker bridge). It reports whether ip was applied.
func (s *Session) SetShareIP(ip string) bool {
	ip = shareIPLiteral(ip)
	if !s.wildcard || ip == "" {
		return false
	}
	host := net.JoinHostPort(ip, s.port)
	s.shareHost.Store(&host)
	return true
}

func (s *Session) base(host string) string { return "http://" + host + "/" + s.token }

func (s *Session) itemPath(i int) string {
	return "/" + strconv.Itoa(i+1) + "/" + url.PathEscape(s.items[i].Name)
}

func (s *Session) validIndex(i int) bool { return i >= 0 && i < len(s.items) }

// ItemURL is the URL of item i for players on this device.
func (s *Session) ItemURL(i int) string {
	if !s.validIndex(i) {
		return ""
	}
	return s.base(s.localHost) + s.itemPath(i)
}

// ShareItemURL is the URL of item i for other devices (== ItemURL when local-only).
func (s *Session) ShareItemURL(i int) string {
	if !s.validIndex(i) {
		return ""
	}
	return s.base(s.share()) + s.itemPath(i)
}

func playlistQuery(start int) string {
	if start > 0 {
		return "?start=" + strconv.Itoa(start+1)
	}
	return ""
}

// PlaylistURL is the M3U playlist from item start onward, for this device.
func (s *Session) PlaylistURL(start int) string {
	return s.base(s.localHost) + "/playlist.m3u" + playlistQuery(start)
}

// SharePlaylistURL is the M3U playlist from item start onward, for other devices.
func (s *Session) SharePlaylistURL(start int) string {
	return s.base(s.share()) + "/playlist.m3u" + playlistQuery(start)
}

// IndexURL is a small HTML page listing every item (handy on TV/phone browsers).
func (s *Session) IndexURL() string { return s.base(s.share()) + "/" }

// playlistMIME is the type of the served M3U playlists.
const playlistMIME = "audio/x-mpegurl"

// PlaylistGrace is how long a player gets, after fetching the playlist, to
// request an item before WatchPlaylist decides it cannot read M3U.
const PlaylistGrace = 10 * time.Second

// LaunchURL is what a player on this device should open to start at item
// start: for players with playlist support and more items after it, an M3U
// playlist from it onward (next episodes follow automatically); otherwise
// the item itself.
func (s *Session) LaunchURL(start int, playlist bool) (u, mime string) {
	if !s.validIndex(start) {
		start = 0
	}
	if playlist && len(s.items)-start > 1 {
		return s.PlaylistURL(start), playlistMIME
	}
	return s.ItemURL(start), MIMEType(s.items[start].Name)
}

// LaunchFor is what launcher l should open to start at item start: the
// playlist from there when asked for, supported by l and more items follow
// (isPlaylist), otherwise the item. Launchers that route by type (Android
// intents) get the playlist announced with the start item's type.
func (s *Session) LaunchFor(l Launcher, start int, playlist bool) (u, mime string, isPlaylist bool) {
	if !s.validIndex(start) {
		start = 0
	}
	u, mime = s.LaunchURL(start, playlist && l.Playlists)
	isPlaylist = mime == playlistMIME
	if isPlaylist && l.ItemType {
		mime = MIMEType(s.items[start].Name)
	}
	return u, mime, isPlaylist
}

// LaunchMark snapshots the request counters right before a launch.
type LaunchMark struct{ playlists, items int64 }

// Mark returns the counters WatchPlaylist compares against.
func (s *Session) Mark() LaunchMark {
	return LaunchMark{playlists: s.plReqs.Load(), items: s.requests.Load()}
}

// WatchPlaylist follows a playlist launch made after mark and reports
// whether the player could not use it: it fetched the playlist but asked for
// no item within grace (players without M3U support show an error instead).
// It returns false as soon as an item is requested, when no playlist fetch
// arrives within maxWait (the app chooser was dismissed), or when ctx or the
// session ends.
func (s *Session) WatchPlaylist(ctx context.Context, mark LaunchMark, grace, maxWait time.Duration) bool {
	tick := time.NewTicker(min(100*time.Millisecond, max(grace/4, time.Millisecond)))
	defer tick.Stop()
	deadline := time.Now().Add(maxWait)
	var fetched time.Time
	for {
		select {
		case <-ctx.Done():
			return false
		case <-s.closed:
			return false
		case now := <-tick.C:
			switch {
			case s.requests.Load() > mark.items:
				return false
			case !fetched.IsZero():
				if now.Sub(fetched) >= grace {
					return true
				}
			case s.plReqs.Load() > mark.playlists:
				fetched = now
			case now.After(deadline):
				return false
			}
		}
	}
}

// Stats returns a snapshot of the server activity.
func (s *Session) Stats() Stats {
	st := Stats{
		Requests:    s.requests.Load(),
		Active:      s.active.Load(),
		BytesServed: s.served.Load(),
		LastItem:    int(s.lastItem.Load()) - 1,
		Uptime:      time.Since(s.started),
		Source:      s.lib.Status(),
	}
	if ns := s.lastAt.Load(); ns > 0 {
		st.LastAccess = time.Unix(0, ns)
	}
	return st
}

// Close stops serving, aborts open player connections and releases every
// source (torrent session and stage dir, rclone/archive sources).
func (s *Session) Close() {
	s.closeOnce.Do(func() {
		s.cancel()
		_ = s.srv.Close()
		s.lib.Close()
		if s.cache != nil {
			s.cache.clear()
		}
		close(s.closed)
	})
}

func (s *Session) addBytes(n int64) {
	if n <= 0 {
		return
	}
	s.served.Add(n)
	if s.onBytes != nil {
		s.onBytes(n)
	}
}

func (s *Session) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	seg, rest, hasSlash := strings.Cut(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
	if subtle.ConstantTimeCompare([]byte(seg), []byte(s.token)) != 1 {
		http.NotFound(w, r)
		return
	}
	if !hasSlash {
		http.Redirect(w, r, "/"+s.token+"/", http.StatusFound)
		return
	}
	switch rest {
	case "":
		s.serveIndex(w, r)
		return
	case "playlist.m3u", "playlist.m3u8":
		s.servePlaylist(w, r)
		return
	}
	idxStr, _, _ := strings.Cut(rest, "/")
	n, err := strconv.Atoi(idxStr)
	if err != nil || !s.validIndex(n-1) {
		http.NotFound(w, r)
		return
	}
	s.serveItem(w, r, n-1)
}

func (s *Session) serveItem(w http.ResponseWriter, r *http.Request, i int) {
	it := s.items[i]
	s.requests.Add(1)
	s.lastItem.Store(int64(i + 1))
	s.lastAt.Store(time.Now().UnixNano())

	h := w.Header()
	h.Set("Accept-Ranges", "bytes")
	h.Set("Content-Type", MIMEType(it.Name))
	h.Set("Content-Disposition", "inline; filename*=UTF-8''"+strings.ReplaceAll(url.QueryEscape(it.Name), "+", "%20"))

	if r.Method == http.MethodHead {
		// Answer size/range probes without touching the source (no
		// upstream request, no torrent piece interest).
		http.ServeContent(w, r, it.Name, time.Time{}, io.NewSectionReader(zeroReaderAt{}, 0, it.Size))
		return
	}

	s.active.Add(1)
	defer s.active.Add(-1)
	rs, err := s.openItem(r.Context(), i)
	if err != nil {
		if r.Context().Err() == nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
		}
		return
	}
	defer rs.Close()
	http.ServeContent(&countingWriter{ResponseWriter: w, add: s.addBytes}, r, it.Name, time.Time{}, rs)
}

func (s *Session) openItem(ctx context.Context, i int) (io.ReadSeekCloser, error) {
	it := s.items[i]
	if it.OpenSeeker != nil {
		rs, err := it.OpenSeeker(ctx)
		if err != nil {
			return nil, err
		}
		if rs == nil {
			return nil, errors.New("leitor vazio")
		}
		return rs, nil
	}
	if it.OpenAt == nil {
		return nil, errors.New("fonte sem leitor")
	}
	open := resumingOpener(it.OpenAt, it.Size)
	if s.cache == nil {
		return transfer.NewSeekableStreamReader(ctx, it.Size, 256<<10, open), nil
	}
	open = s.cache.teeOpener(i, open)
	return &cachedReadSeeker{
		cache: s.cache,
		item:  i,
		size:  it.Size,
		newUp: func() io.ReadSeekCloser { return transfer.NewSeekableStreamReader(ctx, it.Size, 256<<10, open) },
	}, nil
}

// maxResumeFails bounds consecutive reopen attempts that deliver no bytes.
const maxResumeFails = 4

// resumeBackoff is the wait before reopen attempt n (1-based).
var resumeBackoff = func(n int) time.Duration { return time.Duration(n) * 300 * time.Millisecond }

// resumingOpener keeps one player request alive across upstream drops. A
// paused player stops reading, the stalled upstream connection (Anitsu,
// World Cloud, .tar.enc entry) may be timed out meanwhile, and without
// this the player would get a truncated response when it resumes. Errors
// and premature EOFs reopen the source at the current offset instead.
func resumingOpener(open func(context.Context, int64) (io.ReadCloser, error), size int64) func(context.Context, int64) (io.ReadCloser, error) {
	return func(ctx context.Context, off int64) (io.ReadCloser, error) {
		rc, err := open(ctx, off)
		if err != nil {
			return nil, err
		}
		return &resumeReader{ctx: ctx, open: open, off: off, size: size, rc: rc}, nil
	}
}

type resumeReader struct {
	ctx   context.Context
	open  func(context.Context, int64) (io.ReadCloser, error)
	off   int64
	size  int64
	rc    io.ReadCloser
	fails int
}

func (r *resumeReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if r.rc == nil {
			rc, err := r.open(r.ctx, r.off)
			if err != nil {
				if r.ctx.Err() != nil {
					return 0, r.ctx.Err()
				}
				if r.fails++; r.fails >= maxResumeFails {
					return 0, err
				}
				if !sleepCtx(r.ctx, resumeBackoff(r.fails)) {
					return 0, r.ctx.Err()
				}
				continue
			}
			r.rc = rc
		}
		n, err := r.rc.Read(p)
		r.off += int64(n)
		if n > 0 {
			r.fails = 0
		}
		if err == nil || (errors.Is(err, io.EOF) && (r.size < 0 || r.off >= r.size)) {
			return n, err
		}
		_ = r.rc.Close()
		r.rc = nil
		if r.ctx.Err() != nil {
			return n, r.ctx.Err()
		}
		if n > 0 {
			return n, nil // hand over what arrived; the next Read reopens
		}
		if r.fails++; r.fails >= maxResumeFails {
			return 0, err
		}
		if !sleepCtx(r.ctx, resumeBackoff(r.fails)) {
			return 0, r.ctx.Err()
		}
	}
}

func (r *resumeReader) Close() error {
	if r.rc == nil {
		return nil
	}
	err := r.rc.Close()
	r.rc = nil
	return err
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// requestBase builds URLs with the host the client used to reach us, so a
// playlist fetched from another device lists URLs reachable from it.
func (s *Session) requestBase(r *http.Request) string {
	host := strings.TrimSpace(r.Host)
	if host == "" || strings.ContainsAny(host, "/\\ \t\r\n\"<>") {
		host = s.localHost
	}
	return s.base(host)
}

func m3uTitle(it Item) string {
	t := strings.NewReplacer("\r", " ", "\n", " ").Replace(strings.TrimSpace(it.Title))
	if t == "" {
		return it.Name
	}
	return t
}

func (s *Session) servePlaylist(w http.ResponseWriter, r *http.Request) {
	start := 1
	if v := strings.TrimSpace(r.URL.Query().Get("start")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && s.validIndex(n-1) {
			start = n
		}
	}
	base := s.requestBase(r)
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	for i := start - 1; i < len(s.items); i++ {
		fmt.Fprintf(&b, "#EXTINF:-1,%s\n%s%s\n", m3uTitle(s.items[i]), base, s.itemPath(i))
	}
	w.Header().Set("Content-Type", playlistMIME+"; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(b.Len()))
	if r.Method == http.MethodHead {
		return
	}
	s.plReqs.Add(1)
	_, _ = io.WriteString(w, b.String())
}

func (s *Session) serveIndex(w http.ResponseWriter, r *http.Request) {
	base := html.EscapeString(s.requestBase(r))
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><html lang="pt-BR"><head><meta charset="utf-8">` +
		`<meta name="viewport" content="width=device-width, initial-scale=1">` +
		`<title>aniCLI ▶</title><style>body{font-family:system-ui,sans-serif;margin:1rem;line-height:1.45}` +
		`a{word-break:break-all}li{margin:.35rem 0}small{color:#777}</style></head><body><h1>aniCLI ▶</h1>`)
	fmt.Fprintf(&b, `<p><a href="%s/playlist.m3u">▶ Playlist (%d)</a></p><ol>`, base, len(s.items))
	for i, it := range s.items {
		fmt.Fprintf(&b, `<li><a href="%s%s">%s</a> <small>%s · %s</small></li>`,
			base, html.EscapeString(s.itemPath(i)), html.EscapeString(it.Title),
			html.EscapeString(it.Badge), html.EscapeString(transfer.FormatBytes(it.Size)))
	}
	b.WriteString("</ol></body></html>")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.WriteString(w, b.String())
}

type zeroReaderAt struct{}

func (zeroReaderAt) ReadAt(p []byte, _ int64) (int, error) {
	clear(p)
	return len(p), nil
}

var copyBufPool = sync.Pool{New: func() any {
	b := make([]byte, 256<<10)
	return &b
}}

// sendfileChunk bounds each zero-copy send of a local file so the served
// byte count (live speed) advances during long ranges instead of jumping
// when a whole episode finishes.
const sendfileChunk = 4 << 20

// countingWriter counts served bytes. Local files keep the kernel sendfile
// path (in sendfileChunk steps); other sources are copied with a large
// buffer, counted as they go.
type countingWriter struct {
	http.ResponseWriter
	add func(int64)
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	c.add(int64(n))
	return n, err
}

func (c *countingWriter) ReadFrom(src io.Reader) (int64, error) {
	if lr, ok := src.(*io.LimitedReader); ok {
		if f, ok := lr.R.(*os.File); ok {
			if rf, ok := c.ResponseWriter.(io.ReaderFrom); ok {
				var total int64
				for lr.N > 0 {
					chunk := min(lr.N, sendfileChunk)
					n, err := rf.ReadFrom(&io.LimitedReader{R: f, N: chunk})
					lr.N -= n
					total += n
					c.add(n)
					if err != nil || n < chunk {
						return total, err
					}
				}
				return total, nil
			}
		}
	}
	bufp := copyBufPool.Get().(*[]byte)
	defer copyBufPool.Put(bufp)
	return io.CopyBuffer(writerOnly{c}, src, *bufp)
}

type writerOnly struct{ io.Writer }
