package player

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/traffic"
	"anicli-tui/internal/transfer"
)

// Streams answers players' requests for media files, wherever these come
// from: Range and size probes, reads that resume after upstream drops, and
// the bytes served last kept in RAM (see ServeOptions.CacheBytes).
type Streams struct {
	cache   *playCache // recently served bytes of remote items (nil = off)
	onBytes func(int64)
	active  atomic.Int64
	served  atomic.Int64
	watch   atomic.Pointer[Watcher]
	covers  *covers // nil: songs are served as they are

	noPlayer bool // what reads is no player (see ServeOptions.NoPlayer)
}

// ReadHook hears what one player's reader of an item reads: where it reads,
// what and when tell how far the player went.
type ReadHook interface {
	// Read is told of the bytes p just read at off. p must not be kept.
	Read(off int64, p []byte)
	Close()
}

// Watcher is asked for a ReadHook for every reader of an item that opens;
// nil leaves that one unheard. held says the reader lasts as long as the app
// has the file open (SMB), so its Close means the app let go of the file. An
// HTTP reader ends with its request, and a player that read to the end plays
// on from what it read.
type Watcher func(it Item, held bool) ReadHook

// SetWatch has w hear the readers that open from now on (nil = none).
func (s *Streams) SetWatch(w Watcher) {
	if w == nil {
		s.watch.Store(nil)
		return
	}
	s.watch.Store(&w)
}

func NewStreams(cacheBytes int64, onBytes func(int64)) *Streams {
	return &Streams{cache: newPlayCache(cacheBudget(cacheBytes)), onBytes: onBytes}
}

// Active counts the requests being answered, Served the bytes sent so far.
func (s *Streams) Active() int64 { return s.active.Load() }
func (s *Streams) Served() int64 { return s.served.Load() }

// Clear frees the RAM of the served bytes.
func (s *Streams) Clear() {
	if s.cache != nil {
		s.cache.clear()
	}
}

func (s *Streams) addBytes(n int64) {
	if n <= 0 {
		return
	}
	s.served.Add(n)
	if s.onBytes != nil {
		s.onBytes(n)
	}
}

// Serve answers one GET or HEAD for the file called name, size bytes long
// where it is. key tells the items of these Streams apart, for as long as they
// live. open is asked for the item only when its bytes are needed.
func (s *Streams) Serve(w http.ResponseWriter, r *http.Request, key int, name string, size int64, mod time.Time, open func(context.Context) (Item, error)) {
	h := w.Header()
	h.Set("Accept-Ranges", "bytes")
	h.Set("Content-Type", MIMEType(name))
	h.Set("Content-Disposition", "inline; filename*=UTF-8''"+strings.ReplaceAll(url.QueryEscape(name), "+", "%20"))

	if r.Method == http.MethodHead {
		// Answer size/range probes without touching the source (no
		// upstream request, no torrent piece interest).
		http.ServeContent(w, r, name, mod, io.NewSectionReader(zeroReaderAt{}, 0, s.Size(name, size)))
		return
	}

	s.active.Add(1)
	defer s.active.Add(-1)
	it, err := open(r.Context())
	var rs io.ReadSeekCloser
	if err == nil {
		rs, err = s.open(r.Context(), key, name, it, request{s, key, clientHost(r)})
	}
	if err != nil {
		if r.Context().Err() == nil {
			code := http.StatusBadGateway
			var full *transfer.NoRoomError
			if errors.As(err, &full) {
				code = http.StatusInsufficientStorage
			}
			http.Error(w, err.Error(), code)
		}
		return
	}
	defer rs.Close()
	http.ServeContent(&countingWriter{ResponseWriter: w, add: s.addBytes}, r, name, mod, rs)
}

// Open reads it, called name there, for who asks for bytes in another way than
// HTTP. It counts as one that is Active until closed.
// Whoever opens it keeps it open while the app has the file open.
func (s *Streams) Open(ctx context.Context, key int, name string, it Item) (io.ReadSeekCloser, error) {
	rs, err := s.open(ctx, key, name, it, nil)
	if err != nil {
		return nil, err
	}
	s.active.Add(1)
	return &countedReader{ReadSeekCloser: rs, s: s}, nil
}

type countedReader struct {
	io.ReadSeekCloser
	s    *Streams
	once sync.Once
}

func (r *countedReader) Read(p []byte) (int, error) {
	n, err := r.ReadSeekCloser.Read(p)
	r.s.addBytes(int64(n))
	return n, err
}

func (r *countedReader) Close() error {
	r.once.Do(func() { r.s.active.Add(-1) })
	return r.ReadSeekCloser.Close()
}

// request tells which requests are those of one player for one item.
type request struct {
	s    *Streams
	item int
	host string
}

func clientHost(r *http.Request) string {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return host
}

// open opens it for a request, or for as long as the app has it open: then who
// is nil.
func (s *Streams) open(ctx context.Context, key int, name string, it Item, who any) (io.ReadSeekCloser, error) {
	rs, err := s.openSource(ctx, key, it)
	if err != nil {
		return nil, err
	}
	if s.noPlayer {
		return rs, nil
	}
	r := &heardReader{ReadSeekCloser: rs, stream: traffic.Play(who, traffic.Conn(ctx))}
	if w := s.watch.Load(); w != nil {
		r.hook = (*w)(it, who == nil)
	}
	if c := s.covers; c != nil && albums.TakesCover(name) {
		return albums.WithCover(r, it.Size, func() []byte { return c.of(ctx, it) }), nil
	}
	return r, nil
}

func (s *Streams) openSource(ctx context.Context, key int, it Item) (io.ReadSeekCloser, error) {
	if it.OpenSeeker != nil {
		rs, err := it.OpenSeeker(ctx)
		if err != nil {
			return nil, err
		}
		if rs == nil {
			return nil, i18n.Error("empty reader")
		}
		return rs, nil
	}
	if it.OpenAt == nil {
		return nil, i18n.Error("source without a reader")
	}
	open := resumingOpener(it.OpenAt, it.Size)
	if s.cache == nil {
		return transfer.NewSeekableStreamReader(ctx, it.Size, 256<<10, open), nil
	}
	open = s.cache.teeOpener(key, open)
	return &cachedReadSeeker{
		cache: s.cache,
		item:  key,
		size:  it.Size,
		newUp: func() io.ReadSeekCloser { return transfer.NewSeekableStreamReader(ctx, it.Size, 256<<10, open) },
	}, nil
}

// heardReader tells what the player reads, and when it waits.
type heardReader struct {
	io.ReadSeekCloser
	stream *traffic.Stream
	hook   ReadHook // or nil
	off    int64
	once   sync.Once
}

func (r *heardReader) Read(p []byte) (int, error) {
	came := r.stream.Wait(r.off)
	n, err := r.ReadSeekCloser.Read(p)
	came(n)
	if n > 0 {
		if r.hook != nil {
			r.hook.Read(r.off, p[:n])
		}
		r.off += int64(n)
	}
	return n, err
}

func (r *heardReader) Seek(off int64, whence int) (int64, error) {
	at, err := r.ReadSeekCloser.Seek(off, whence)
	if err == nil {
		r.off = at
	}
	return at, err
}

func (r *heardReader) Close() error {
	r.once.Do(func() {
		r.stream.Close()
		if r.hook != nil {
			r.hook.Close()
		}
	})
	return r.ReadSeekCloser.Close()
}

// Listener is a server's socket and the addresses it is reached at.
type Listener struct {
	net.Listener
	Port      string
	LocalHost string // host:port for this device
	ShareHost string // host:port for other devices (== LocalHost when local-only)
	Shared    bool   // other devices can reach it
	Wildcard  bool   // listens on every interface: other addresses work too
}

// Listen opens the socket ServeOptions describes with Bind, Port and ShareIP.
func Listen(bind string, port int, shareIP string) (*Listener, error) {
	host, wildcard, explicit := parseBind(bind)
	if port < 0 || port > 65535 {
		port = 0
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	l := &Listener{Listener: ln, Port: strconv.Itoa(ln.Addr().(*net.TCPAddr).Port), Shared: explicit, Wildcard: wildcard}
	localIP, share := host, host
	if wildcard {
		localIP, share = "127.0.0.1", "127.0.0.1"
		l.Shared = true
		if ip := shareIPLiteral(shareIP); ip != "" {
			share = ip
		} else if ip := lanIPv4(); ip != "" {
			share = ip
		}
	}
	l.LocalHost = net.JoinHostPort(localIP, l.Port)
	l.ShareHost = net.JoinHostPort(share, l.Port)
	return l, nil
}

// Locate says where a target is, without opening it: the kind of source, its
// path there (a cloud, rclone or absolute local path, or the container's
// target) and the entry asked for inside a container. Targets that name no
// file (comments, folders to create) are not ok.
func Locate(target string) (kind SourceKind, src, inner string, ok bool) {
	c := classify(target)
	switch c.kind {
	case kindNyaa:
		return SourceTorrent, c.src, c.inner, true
	case kindArchive:
		return SourceArchive, c.src, c.inner, true
	case kindLocal:
		return SourceLocal, c.src, "", true
	case kindRclone:
		return SourceRclone, c.src, "", true
	case kindAnitsu:
		return SourceAnitsu, c.src, "", c.src != ""
	}
	return 0, "", "", false
}

// EveryFile is a ResolveOptions.Pick that takes whatever a source has.
func EveryFile(names []string) []int {
	idx := make([]int, len(names))
	for i := range idx {
		idx[i] = i
	}
	return idx
}
