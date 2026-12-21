package library

import (
	"context"
	"errors"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/player"
)

// idleClose is how long a source stays open with nobody reading it: a
// container keeps an rclone process, and a player opens it again and again.
var idleClose = 5 * time.Minute

// source is something files are read from: a container or a single file. It
// is opened when first needed and shared by its readers.
type source struct {
	srv    *Server
	target string
	size   int64

	mu    sync.Mutex
	lib   *player.Library
	items map[string]player.Item // by path in the source
	refs  int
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
	from := s.opts.Sources()
	// The library lives as long as the context it is resolved with.
	lib, err := player.Resolve(s.ctx, []string{src.target}, player.ResolveOptions{
		Client:      from.Client,
		Password:    from.Password,
		KnownSizes:  map[string]int64{src.target: src.size},
		RcloneBin:   from.RcloneBin,
		RcloneFlags: from.RcloneFlags,
		Pick:        player.EveryFile,
	})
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
				src.items[it.Path] = it
			}
			src.idle = time.AfterFunc(idleClose, src.closeIdle)
		}
	}
	close(c.done)
}

func (src *source) release() {
	src.mu.Lock()
	defer src.mu.Unlock()
	src.refs--
	if src.refs == 0 && src.lib != nil {
		src.idle = time.AfterFunc(idleClose, src.closeIdle)
	}
}

func (src *source) closeIdle() {
	src.mu.Lock()
	defer src.mu.Unlock()
	if src.refs == 0 {
		src.closeLocked()
	}
}

func (src *source) close() {
	src.mu.Lock()
	defer src.mu.Unlock()
	src.closeLocked()
}

func (src *source) closeLocked() {
	if src.idle != nil {
		src.idle.Stop()
		src.idle = nil
	}
	if src.lib != nil {
		src.lib.Close()
		src.lib, src.items = nil, nil
	}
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
	if !ok {
		go release()
		return player.Item{}, nil, errors.New("arquivo não está mais no contêiner: " + p)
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
	type file struct {
		path string
		size int64
	}
	files := make([]file, 0, len(src.items))
	for p, it := range src.items {
		files = append(files, file{p, it.Size})
	}
	src.mu.Unlock()
	sort.Slice(files, func(i, j int) bool { return files[i].path < files[j].path })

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
		p := strings.Trim(f.path, "/")
		d := dirOf(path.Dir(p))
		d.kids = append(d.kids, child{real: path.Base(p), mod: mod, entry: src.srv.file(f.size, func(ctx context.Context) (player.Item, func(), error) {
			return src.item(ctx, f.path)
		})})
	}
	for _, d := range dirs {
		d.kids = nameChildren(d.kids)
	}
	return root, nil
}
