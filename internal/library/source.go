package library

import (
	"context"
	"errors"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

// idleClose is how long a source stays open with nobody reading it: a
// container keeps an rclone process, and a player opens it again and again.
var idleClose = 5 * time.Minute

// openTorrents is how many torrents may be open at once, besides those that
// are read: each has a session of its own, and what came of it on the disk.
const openTorrents = 3

// source is something files are read from: a container, a torrent or a single
// file. It is opened when first needed and shared by its readers.
type source struct {
	srv     *Server
	target  string
	size    int64
	torrent bool

	mu    sync.Mutex
	lib   *player.Library
	items map[string]player.Item // by path in the source
	refs  int
	left  time.Time // when the last reader closed it
	idle  *time.Timer
	call  *listing
}

// acquire opens the source, or joins whoever is opening it. release must be
// called once.
func (src *source) acquire(ctx context.Context) (release func(), err error) {
	for {
		src.mu.Lock()
		if src.lib != nil {
			src.refs++
			if src.idle != nil {
				src.idle.Stop()
				src.idle = nil
			}
			src.mu.Unlock()
			return sync.OnceFunc(src.release), nil
		}
		c := src.call
		if c == nil {
			c = &listing{done: make(chan struct{})}
			src.call = c
			go src.open(c)
		}
		src.mu.Unlock()
		select {
		case <-c.done:
			if c.err != nil {
				return nil, c.err
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (src *source) open(c *listing) {
	s := src.srv
	if src.torrent {
		s.makeWay(openTorrents - 1)
	}
	// The library lives as long as the context it is resolved with.
	lib, err := src.resolve(s.ctx, false)
	if noRoom(err) && s.makeWay(0) {
		lib, err = src.resolve(s.ctx, false)
	}
	src.mu.Lock()
	defer src.mu.Unlock()
	src.call, c.err = nil, err
	if err == nil {
		if !s.track(src) {
			lib.Close()
			c.err = context.Canceled
		} else {
			src.lib = lib
			src.items = make(map[string]player.Item, len(lib.Items))
			for _, it := range lib.Items {
				if src.torrent {
					it.OpenSeeker = s.withRoom(it.OpenSeeker)
				}
				src.items[it.Path] = it
			}
			src.left = time.Now()
			src.idle = time.AfterFunc(idleClose, func() { src.closeIdle() })
		}
	}
	close(c.done)
}

// testTorrents changes how a torrent is joined (tests).
var testTorrents = func(target string, opts *player.ResolveOptions) {}

// resolve opens the source, or lists what a torrent has without joining it.
func (src *source) resolve(ctx context.Context, list bool) (*player.Library, error) {
	from := src.srv.opts.Sources()
	opts := player.ResolveOptions{
		Client:          from.Client,
		Password:        from.Password,
		KnownSizes:      map[string]int64{src.target: src.size},
		RcloneBin:       from.RcloneBin,
		RcloneFlags:     from.RcloneFlags,
		NyaaBaseURL:     from.NyaaBaseURL,
		TempDir:         from.TempDir,
		FallbackTempDir: from.FallbackTempDir,
		Pick:            player.EveryFile,
		Browsed:         true,
		ListOnly:        list,
	}
	if src.torrent {
		testTorrents(src.target, &opts)
	}
	return player.Resolve(ctx, []string{src.target}, opts)
}

func noRoom(err error) bool {
	var full *transfer.NoRoomError
	return errors.As(err, &full)
}

// withRoom is open, which is tried again without the torrents that nobody
// reads if there is no room for the file.
func (s *Server) withRoom(open func(context.Context) (io.ReadSeekCloser, error)) func(context.Context) (io.ReadSeekCloser, error) {
	return func(ctx context.Context) (io.ReadSeekCloser, error) {
		rs, err := open(ctx)
		if noRoom(err) && s.makeWay(0) {
			rs, err = open(ctx)
		}
		return rs, err
	}
}

// makeWay closes torrents that nobody reads, those left longest ago first,
// until no more than n are open. It reports whether it closed any.
func (s *Server) makeWay(n int) (closed bool) {
	type torrent struct {
		*source
		left time.Time
	}
	var open []torrent
	for _, src := range s.sources() {
		src.mu.Lock()
		if src.torrent && src.lib != nil {
			t := torrent{src, src.left}
			if src.refs > 0 {
				t.left = time.Now()
			}
			open = append(open, t)
		}
		src.mu.Unlock()
	}
	slices.SortFunc(open, func(a, b torrent) int { return a.left.Compare(b.left) })
	for ; len(open) > n; open = open[1:] {
		closed = open[0].closeIdle() || closed
	}
	return closed
}

func (src *source) release() {
	src.mu.Lock()
	defer src.mu.Unlock()
	src.refs--
	if src.refs == 0 && src.lib != nil {
		src.left = time.Now()
		src.idle = time.AfterFunc(idleClose, func() { src.closeIdle() })
	}
}

// closeIdle closes the source unless it is read, and reports whether it did.
func (src *source) closeIdle() bool { return src.shut(false) }

func (src *source) close() { src.shut(true) }

func (src *source) shut(read bool) bool {
	src.mu.Lock()
	lib := src.lib
	if lib == nil || src.refs > 0 && !read {
		src.mu.Unlock()
		return false
	}
	src.lib, src.items = nil, nil
	if src.idle != nil {
		src.idle.Stop()
		src.idle = nil
	}
	src.mu.Unlock() // it may take a while, and others only want to know what is open
	lib.Close()
	return true
}

// asleep tells of a torrent that isn't open: to read of it is to join it.
func (src *source) asleep() bool {
	src.mu.Lock()
	defer src.mu.Unlock()
	return src.torrent && src.lib == nil
}

// item opens the file at p in the source ("" = the only one it has).
func (src *source) item(ctx context.Context, p string) (player.Item, func(), error) {
	release, err := src.acquire(ctx)
	if err != nil {
		return player.Item{}, nil, err
	}
	src.mu.Lock()
	defer src.mu.Unlock()
	it, ok := src.items[p]
	if !ok && p == "" && len(src.items) == 1 {
		for _, it = range src.items {
			ok = true
		}
	}
	if !ok { // it was moved in there since the player listed it
		for _, moved := range src.items {
			if p != "" && moved.Was == p {
				it, ok = moved, true
			}
		}
	}
	if !ok {
		go release()
		return player.Item{}, nil, errors.New(i18n.F("the file isn't in the container any more: %s", p))
	}
	return it, release, nil
}

// tree lists the files of a container as folders.
func (src *source) tree(ctx context.Context, mod time.Time) (*entry, error) {
	release, err := src.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	src.mu.Lock()
	files := slices.Collect(maps.Values(src.items))
	src.mu.Unlock()
	return src.folders(files, mod), nil
}

// folders lays the files of the source out as they are in it.
func (src *source) folders(files []player.Item, mod time.Time) *entry {
	slices.SortFunc(files, func(a, b player.Item) int { return strings.Compare(a.Path, b.Path) })
	folder := func() *entry { return &entry{srv: src.srv, dir: true, ttl: -1, known: true} }
	root := folder()
	dirs := map[string]*entry{"": root}
	var dirOf func(p string) *entry
	dirOf = func(p string) *entry {
		p = strings.Trim(p, "/")
		if p == "." {
			p = ""
		}
		if d, ok := dirs[p]; ok {
			return d
		}
		d := folder()
		dirs[p] = d
		up := dirOf(path.Dir(p))
		up.kids = append(up.kids, child{entry: d, real: path.Base(p), mod: mod})
		return d
	}
	for _, f := range files {
		p := strings.Trim(f.Path, "/")
		d := dirOf(path.Dir(p))
		d.kids = append(d.kids, child{real: path.Base(p), mod: mod, entry: src.srv.file(src, f.Path, f.Size)})
	}
	for _, d := range dirs {
		d.kids = nameChildren(d.kids)
	}
	return root
}
