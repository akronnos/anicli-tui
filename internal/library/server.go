// Package library serves what anicli can play as a read-only network folder
// at an address that stays the same, so an app on a phone or TV browses it
// like a folder of its own: the clouds, the backup with its encrypted
// containers, the saved lists and the downloads.
//
// It speaks SMB and WebDAV on one port. Most apps do well with either, but
// mpvRex goes on to the next episode only in SMB folders.
//
// Folders are listed when they are opened and files are read when they are
// played, by the same code that serves `anicli play`.
package library

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/net/webdav"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/config"
	"anicli-tui/internal/library/smb"
	"anicli-tui/internal/player"
	"anicli-tui/internal/traffic"
	"anicli-tui/internal/transfer"
	"anicli-tui/internal/watch"
)

const (
	// DefaultPort is the port used when none is set.
	DefaultPort = 8730
	// User is the user name apps sign in with.
	User = "anicli"
	// Share is the folder's name: SMB has to have one, and WebDAV takes it
	// too, so that both are set up alike.
	Share = "anicli"
)

// Sources is what the library shows. Those missing are left out.
type Sources struct {
	Client      *anitsu.Client // Anitsu Cloud and/or World Cloud
	RemoteDir   string         // the backup, on an rclone remote
	LocalDir    string         // the downloads
	Password    string         // opens the .tar.enc containers
	RcloneBin   string
	RcloneFlags []string

	// Torrents, of the lists and of what is being watched.
	NyaaBaseURL              string
	TempDir, FallbackTempDir string // where what is played of them goes
}

type Options struct {
	Bind     string // see player.ServeOptions; "" = every interface
	Port     int    // 0 = DefaultPort
	ShareIP  string // the address to show ("" = the default route's)
	Password string // apps sign in with it, as User
	// Sources is asked whenever something is listed or opened: what it says
	// may change while the library is on.
	Sources func() Sources
	OnBytes func(n int64)
	// Watch follows what apps play, and has the folder "Continuar
	// assistindo" list what is being watched (nil = neither).
	Watch *watch.Store
	// CoverSongs puts the cover of their album inside the songs that have none
	// (see player.Streams.CoverSongs).
	CoverSongs bool
}

// Server is a library that is on.
type Server struct {
	opts    Options
	ln      *player.Listener
	http    *http.Server
	streams *player.Streams
	started time.Time
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	once    sync.Once
	ids     atomic.Int64
	last    atomic.Pointer[string]
	trouble atomic.Pointer[trouble]
	share   atomic.Pointer[string] // host:port for other devices
	top     *entry

	mu      sync.Mutex
	entries map[string]*entry // by what they are, see intern
	opened  map[*source]bool
	ahead   *entry // the song whose cover was looked for ahead last
	leave   func() // gives that up if nobody plays

	// Held while asking what a torrent has. A swarm that nobody is in any
	// more is asked for long, and the other torrents don't wait for that.
	askSite, askSwarm chan struct{}
}

// Start turns the library on until ctx ends or Close.
func Start(ctx context.Context, opts Options) (*Server, error) {
	if opts.Password == "" {
		return nil, errors.New("a biblioteca precisa de uma senha")
	}
	if opts.Sources == nil {
		return nil, errors.New("a biblioteca não tem o que mostrar")
	}
	if opts.Port == 0 {
		opts.Port = DefaultPort
	}
	if opts.Bind == "" {
		opts.Bind = "lan"
	}
	ln, err := player.Listen(opts.Bind, opts.Port, opts.ShareIP)
	if errors.Is(err, syscall.EADDRINUSE) {
		return nil, fmt.Errorf("a porta %d já está em uso: a biblioteca está ligada em outra janela do anicli, ou outro programa usa essa porta (library_port muda)", opts.Port)
	}
	if err != nil {
		return nil, fmt.Errorf("ligar a biblioteca: %w", err)
	}
	return serve(ctx, ln, opts), nil
}

func serve(ctx context.Context, ln *player.Listener, opts Options) *Server {
	sctx, cancel := context.WithCancel(ctx)
	s := &Server{
		opts:     opts,
		ln:       ln,
		streams:  player.NewStreams(0, opts.OnBytes),
		started:  time.Now(),
		ctx:      sctx,
		cancel:   cancel,
		done:     make(chan struct{}),
		entries:  make(map[string]*entry),
		opened:   make(map[*source]bool),
		askSite:  make(chan struct{}, 4),
		askSwarm: make(chan struct{}, 4),
	}
	s.share.Store(&ln.ShareHost)
	if opts.Watch != nil {
		s.streams.SetWatch(opts.Watch.Hook)
	}
	if opts.CoverSongs {
		s.streams.CoverSongs(sctx)
	}
	s.top = s.folder(0, s.root)
	web := split(sctx, ln, smb.New(Share, User, opts.Password, files{s}))
	s.http = &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       2 * time.Minute,
		BaseContext:       func(net.Listener) context.Context { return sctx },
		ConnContext:       traffic.ConnContext,
	}
	go func() { _ = s.http.Serve(web) }()
	go func() {
		<-sctx.Done()
		s.Close()
	}()
	return s
}

// Close turns the library off, cutting what is being played.
func (s *Server) Close() {
	s.once.Do(func() {
		s.cancel()
		_ = s.http.Close()
		s.mu.Lock()
		opened := s.opened
		s.opened = nil
		s.mu.Unlock()
		for src := range opened {
			src.close()
		}
		s.streams.Clear()
		close(s.done)
	})
	<-s.done
}

// Done is closed once the library is off.
func (s *Server) Done() <-chan struct{} { return s.done }

// Host and Port are what an app asks for.
func (s *Server) Host() string { h, _, _ := net.SplitHostPort(*s.share.Load()); return h }
func (s *Server) Port() string { return s.ln.Port }

// URL opens the library in a browser.
func (s *Server) URL() string { return "http://" + *s.share.Load() + "/" }

// SetShareIP changes the address to show, when every one of this device's
// works.
func (s *Server) SetShareIP(ip string) bool {
	if !s.ln.Wildcard || net.ParseIP(ip) == nil {
		return false
	}
	host := net.JoinHostPort(ip, s.ln.Port)
	s.share.Store(&host)
	return true
}

// Stats is what the library is doing.
type Stats struct {
	Active int64 // files being read
	Served int64 // bytes sent
	Last   string
	Swarm  string // of the torrents being read
	Err    string // what went wrong in the last few minutes, if anything
	Uptime time.Duration
}

func (s *Server) Stats() Stats {
	st := Stats{Active: s.streams.Active(), Served: s.streams.Served(), Uptime: time.Since(s.started)}
	if p := s.last.Load(); p != nil {
		st.Last = *p
	}
	if t := s.trouble.Load(); t != nil && time.Since(t.at) < 5*time.Minute {
		st.Err = t.err
	}
	for _, src := range s.sources() {
		src.mu.Lock()
		if src.torrent && src.lib != nil && src.refs > 0 {
			if st.Swarm != "" {
				st.Swarm += " · "
			}
			st.Swarm += src.lib.Status()
			st.Err = cmp.Or(src.lib.Trouble(), st.Err)
		}
		src.mu.Unlock()
	}
	return st
}

// SourcesOf is what the library shows with the given settings. client is the
// user's session; without one, only what is public is left of the clouds.
func SourcesOf(s config.Settings, client *anitsu.Client, password string) Sources {
	if client == nil {
		client = publicClient()
	}
	work := transfer.ReencodeOptionsFromSettings(s)
	return Sources{
		Client:          client,
		RemoteDir:       s.DefaultRemote,
		LocalDir:        s.DownloadDir,
		Password:        password,
		RcloneBin:       s.RcloneBin,
		RcloneFlags:     s.RcloneFlags,
		NyaaBaseURL:     s.NyaaBaseURL,
		TempDir:         work.TempDir,
		FallbackTempDir: work.FallbackTempDir,
	}
}

var publicClient = sync.OnceValue(func() *anitsu.Client { return anitsu.NewPublicClient("") })

// CheckPassword refuses the passwords that some apps would get wrong.
func CheckPassword(p string) error {
	if len(p) < 6 {
		return errors.New("use pelo menos 6 caracteres")
	}
	for _, r := range p {
		if !strings.ContainsRune("-_.", r) && (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			return fmt.Errorf("use só letras sem acento, números, - _ e . (alguns apps erram com %q)", r)
		}
	}
	return nil
}

// NewPassword makes a password that is easy to type on a phone. Apps put it
// in URLs without escaping it, so it has only letters, digits and dashes.
func NewPassword() string {
	const letters = "abcdefghjkmnpqrstuvwxyz23456789" // none that look alike
	b := make([]byte, 0, 14)
	for len(b) < 14 {
		if len(b)%5 == 4 {
			b = append(b, '-')
			continue
		}
		var r [1]byte
		if _, err := rand.Read(r[:]); err != nil {
			panic(err)
		}
		if n := int(r[0]); n < 256/len(letters)*len(letters) {
			b = append(b, letters[n%len(letters)])
		}
	}
	return string(b)
}

// --- entries ---

// intern returns the entry of key, made the first time.
func (s *Server) intern(key string, make func() *entry) *entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[key]
	if !ok {
		e = make()
		s.entries[key] = e
	}
	return e
}

func (s *Server) folder(ttl time.Duration, list func(context.Context) ([]child, error)) *entry {
	return &entry{srv: s, dir: true, ttl: ttl, list: list}
}

// file is the one at p in src ("" = the only one it has).
func (s *Server) file(src *source, p string, size int64) *entry {
	return &entry{srv: s, size: size, id: int(s.ids.Add(1)), src: src, open: func(ctx context.Context) (player.Item, func(), error) {
		return src.item(ctx, p)
	}}
}

func (s *Server) source(target string, size int64) *source {
	return &source{srv: s, target: target, size: size}
}

// sourceFile is a file that is a source by itself.
func (s *Server) sourceFile(target string, size int64) *entry {
	return s.intern("file\x00"+target+"\x00"+strconv.FormatInt(size, 10), func() *entry {
		return s.file(s.source(target, size), "", size)
	})
}

// track has Close close src, unless it is too late for that.
func (s *Server) track(src *source) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.opened == nil {
		return false
	}
	s.opened[src] = true
	return true
}

// sources are those that were opened. Whoever opens one has its lock first,
// so they are looked at without that of s.
func (s *Server) sources() []*source {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.SortedFunc(maps.Keys(s.opened), func(a, b *source) int { return cmp.Compare(a.target, b.target) })
}

// Open are the targets of what apps read now or did a few minutes ago: while
// it is paused a player asks for nothing.
func (s *Server) Open() (targets []string) {
	for _, src := range s.sources() {
		src.mu.Lock()
		if src.lib != nil {
			targets = append(targets, src.target)
		}
		src.mu.Unlock()
	}
	return targets
}

// at finds the entry of a URL path.
func (s *Server) at(ctx context.Context, p string) (child, error) {
	c := child{entry: s.top}
	for i, seg := range strings.Split(strings.Trim(path.Clean("/"+p), "/"), "/") {
		if seg == "" || i == 0 && seg == Share {
			continue
		}
		if !c.dir {
			return child{}, fs.ErrNotExist
		}
		k, err := c.find(ctx, seg)
		if err != nil {
			return child{}, err
		}
		c = k
	}
	return c, nil
}

// --- HTTP ---

const allowed = "OPTIONS, GET, HEAD, PROPFIND"

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.signedIn(r) {
		w.Header().Set("WWW-Authenticate", `Basic realm="aniCLI", charset="UTF-8"`)
		http.Error(w, "usuário ou senha incorretos", http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodOptions:
		w.Header().Set("Allow", allowed)
		w.Header().Set("DAV", "1")
		w.Header().Set("MS-Author-Via", "DAV")
	case "PROPFIND":
		s.propfind(w, r)
	case http.MethodGet, http.MethodHead:
		s.get(w, r)
	default:
		w.Header().Set("Allow", allowed)
		http.Error(w, "a biblioteca é só para leitura", http.StatusMethodNotAllowed)
	}
}

func (s *Server) signedIn(r *http.Request) bool {
	user, pass, ok := r.BasicAuth()
	got, want := sha256.Sum256([]byte(user+"\x00"+pass)), sha256.Sum256([]byte(User+"\x00"+s.opts.Password))
	return ok && subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

// note keeps what went wrong for Stats: apps rarely show it, and SMB has only
// a few codes to say it with.
func (s *Server) note(err error) error {
	if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, context.Canceled) && s.ctx.Err() == nil {
		s.trouble.Store(&trouble{err: err.Error(), at: time.Now()})
	}
	return err
}

type trouble struct {
	err string
	at  time.Time
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	_ = s.note(err)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		http.NotFound(w, r)
	case r.Context().Err() == nil:
		http.Error(w, err.Error(), http.StatusBadGateway)
	}
}

func (s *Server) get(w http.ResponseWriter, r *http.Request) {
	c, err := s.at(r.Context(), r.URL.Path)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if c.dir {
		s.page(w, r, c)
		return
	}
	if r.Method == http.MethodGet {
		s.last.Store(&c.name)
	}
	release := func() {}
	defer func() { release() }()
	s.streams.Serve(w, r, c.id, c.name, c.size, c.mod, func(ctx context.Context) (player.Item, error) {
		it, done, err := c.open(ctx)
		if err == nil {
			release = done
		}
		return it, err
	})
}

// page is a folder for browsers.
func (s *Server) page(w http.ResponseWriter, r *http.Request, c child) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		return // apps check that the folder exists
	}
	kids, err := s.browse(r.Context(), c)
	if err != nil {
		h.Del("Content-Type")
		s.fail(w, r, err)
		return
	}
	at := strings.TrimSuffix(path.Clean("/"+r.URL.Path), "/")
	link := func(p string) string { return html.EscapeString((&url.URL{Path: p}).EscapedPath()) }
	title := path.Base(at)
	if at == "" {
		title = "aniCLI"
	}
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><html lang="pt-BR"><head><meta charset="utf-8">` +
		`<meta name="viewport" content="width=device-width, initial-scale=1"><title>` + html.EscapeString(title) +
		`</title><style>body{font-family:system-ui,sans-serif;margin:1rem;line-height:1.45}` +
		`a{overflow-wrap:anywhere}ul{list-style:none;padding:0}li{margin:.6rem 0}small{color:#777}</style></head><body><h1>` +
		html.EscapeString(title) + `</h1><ul>`)
	if at != "" {
		b.WriteString(`<li><a href="` + link(strings.TrimSuffix(path.Dir(at), "/")+"/") + `">↩ Voltar</a></li>`)
	}
	for _, k := range kids {
		if k.dir {
			fmt.Fprintf(&b, `<li>📁 <a href="%s">%s</a></li>`, link(at+"/"+k.name+"/"), html.EscapeString(k.name))
		} else {
			fmt.Fprintf(&b, `<li><a href="%s">%s</a> <small>%s</small></li>`, link(at+"/"+k.name), html.EscapeString(k.name), transfer.FormatBytes(k.served()))
		}
	}
	if len(kids) == 0 {
		b.WriteString(`<li>Pasta vazia.</li>`)
	}
	b.WriteString(`</ul></body></html>`)
	_, _ = io.WriteString(w, b.String())
}

func (s *Server) propfind(w http.ResponseWriter, r *http.Request) {
	switch r.Header.Get("Depth") {
	case "0", "1":
	case "":
		r.Header.Set("Depth", "1")
	default: // listing everything would walk whole clouds
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?><D:error xmlns:D="DAV:"><D:propfind-finite-depth/></D:error>`)
		return
	}
	c, err := s.at(r.Context(), r.URL.Path)
	v := view{base: path.Clean("/" + r.URL.Path), self: c, since: s.started}
	if err == nil && c.dir && r.Header.Get("Depth") == "1" {
		v.kids, err = s.browse(r.Context(), c)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	v.byName = make(map[string]child, len(v.kids))
	for _, k := range v.kids {
		v.byName[k.name] = k
	}
	(&webdav.Handler{FileSystem: v, LockSystem: webdav.NewMemLS()}).ServeHTTP(w, r)
}

// view is what one PROPFIND is answered from: an entry and its children,
// already listed.
type view struct {
	base   string
	self   child
	kids   []child
	byName map[string]child
	since  time.Time // stands for the times that aren't known
}

func (v view) get(name string) (file, error) {
	name = path.Clean("/" + name)
	if name == v.base {
		return file{v, v.self, path.Base(name)}, nil
	}
	if k, ok := v.byName[path.Base(name)]; ok && path.Dir(name) == v.base {
		return file{v, k, k.name}, nil
	}
	return file{}, fs.ErrNotExist
}

func (v view) Stat(_ context.Context, name string) (fs.FileInfo, error) {
	f, err := v.get(name)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func (v view) OpenFile(_ context.Context, name string, flag int, _ fs.FileMode) (webdav.File, error) {
	if flag != os.O_RDONLY {
		return nil, fs.ErrPermission
	}
	f, err := v.get(name)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func (view) Mkdir(context.Context, string, fs.FileMode) error { return fs.ErrPermission }
func (view) RemoveAll(context.Context, string) error          { return fs.ErrPermission }
func (view) Rename(context.Context, string, string) error     { return fs.ErrPermission }

// file is an entry as webdav looks at it: never at its bytes.
type file struct {
	v    view
	c    child
	name string
}

func (f file) Name() string               { return f.name }
func (f file) Size() int64                { return f.c.served() }
func (f file) IsDir() bool                { return f.c.dir }
func (f file) Sys() any                   { return nil }
func (f file) Stat() (fs.FileInfo, error) { return f, nil }
func (f file) Close() error               { return nil }

func (f file) Mode() fs.FileMode {
	if f.c.dir {
		return fs.ModeDir | 0o555
	}
	return 0o444
}

func (f file) ModTime() time.Time {
	if f.c.mod.IsZero() {
		return f.v.since
	}
	return f.c.mod
}

func (f file) Readdir(int) ([]fs.FileInfo, error) {
	out := make([]fs.FileInfo, len(f.v.kids))
	for i, k := range f.v.kids {
		out[i] = file{f.v, k, k.name}
	}
	return out, nil
}

// ContentType saves webdav from reading the start of the file.
func (f file) ContentType(context.Context) (string, error) { return player.MIMEType(f.name), nil }

func (f file) Read([]byte) (int, error)       { return 0, errors.ErrUnsupported }
func (f file) Write([]byte) (int, error)      { return 0, fs.ErrPermission }
func (f file) Seek(int64, int) (int64, error) { return 0, errors.ErrUnsupported }
