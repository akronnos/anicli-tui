package library

import (
	"context"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/player"
)

// entry is a folder, listed when it is first opened, or a file. The same
// folder reached in two ways (the cloud and a list) is the same entry, so
// what is known about it is shared.
type entry struct {
	srv  *Server
	dir  bool
	size int64

	// Folders.
	ttl  time.Duration // how long a listing is good for (0 = always ask, < 0 = forever)
	wait time.Duration // how long to wait for the first one, from when it began (0 = as long as the request may)
	list func(ctx context.Context) ([]child, error)

	inside *entry // for containers, the folder with their entries as they are

	mu    sync.Mutex
	known bool
	kids  []child
	at    time.Time
	call  *listing

	// Files.
	id   int     // tells its bytes apart in the RAM cache
	src  *source // what it is read from
	open func(ctx context.Context) (player.Item, func(), error)
}

// child is an entry in a folder.
type child struct {
	*entry
	name string    // as shown
	real string    // as the source calls it
	also string    // another name that opens it
	mod  time.Time // zero = unknown
}

// served is how long a file is for those who read it here.
func (c child) served() int64 { return c.srv.streams.Size(c.name, c.size) }

type listing struct {
	began time.Time
	done  chan struct{}
	err   error
}

var errSlow = i18n.Error("this is taking long: open it again in a moment")

const (
	// listTimeout bounds one listing. It outlives the request that asked for
	// it: apps give up after some 10 s (OkHttp's default), and find it done
	// when they try again.
	listTimeout = 2 * time.Minute
	// staleWait is how long a request waits for a newer listing when there
	// is an older one to answer with.
	staleWait = 3 * time.Second
	// retryAfter spaces the attempts to renew a listing that failed.
	retryAfter = 15 * time.Second
)

// children lists a folder. fresh asks for a listing within its ttl; without
// it any earlier one will do, except where the ttl is to always ask.
func (e *entry) children(ctx context.Context, fresh bool) ([]child, error) {
	e.mu.Lock()
	if e.known && e.ttl != 0 && (!fresh || e.ttl < 0 || time.Since(e.at) < e.ttl) {
		defer e.mu.Unlock()
		return e.kids, nil
	}
	c := e.call
	if c == nil {
		c = &listing{began: time.Now(), done: make(chan struct{})}
		e.call = c
		go e.refresh(c)
	}
	wait := staleWait
	if !e.known {
		wait = time.Until(c.began.Add(e.wait))
	}
	var enough <-chan time.Time
	if e.known || e.wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		enough = t.C
	}
	e.mu.Unlock()

	slow := false
	select {
	case <-c.done:
	case <-enough:
		slow = true
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case e.known:
		return e.kids, nil
	case slow:
		return nil, errSlow
	}
	return nil, c.err
}

func (e *entry) refresh(c *listing) {
	ctx, cancel := context.WithTimeout(e.srv.ctx, listTimeout)
	defer cancel()
	kids, err := e.list(ctx)
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case err == nil:
		e.kids, e.known, e.at = nameChildren(kids), true, time.Now()
	case e.known && e.ttl > retryAfter:
		e.at = time.Now().Add(retryAfter - e.ttl)
	}
	c.err = err
	e.call = nil
	close(c.done)
}

// find returns the child shown as name. A listing from before is asked
// first, so playing on doesn't depend on the source being quick.
func (e *entry) find(ctx context.Context, name string) (child, error) {
	return e.search(ctx, func(k child) bool { return k.name == name || k.also == name && name != "" })
}

// findReal returns the child the source calls name.
func (e *entry) findReal(ctx context.Context, name string) (child, error) {
	return e.search(ctx, func(k child) bool { return k.real == name })
}

func (e *entry) search(ctx context.Context, is func(child) bool) (child, error) {
	for _, fresh := range []bool{false, true} {
		kids, err := e.children(ctx, fresh)
		if err != nil {
			return child{}, err
		}
		if i := slices.IndexFunc(kids, is); i >= 0 {
			return kids[i], nil
		}
	}
	return child{}, fs.ErrNotExist
}

// nameChildren gives each child a name no other has, and leaves out what is
// hidden.
func nameChildren(kids []child) []child {
	out := make([]child, 0, len(kids))
	seen := make(map[string]bool, len(kids))
	for _, k := range kids {
		if k.name == "" {
			k.name = k.real
		}
		k.name = shownName(k.name)
		if k.name == "" || strings.HasPrefix(k.name, ".") {
			continue
		}
		base, ext := k.name, ""
		if !k.dir {
			ext = path.Ext(k.name)
			base = strings.TrimSuffix(k.name, ext)
		}
		for n := 2; seen[k.name]; n++ {
			k.name = base + " (" + strconv.Itoa(n) + ")" + ext
		}
		seen[k.name] = true
		out = append(out, k)
	}
	return out
}

// lookalikes stand in for the characters that apps put into URLs without
// escaping them, where they would end the path, or take for escapes in names
// that have none (mpvRex does both).
var lookalikes = strings.NewReplacer("#", "＃", "?", "？", "%", "％", "+", "＋", "\\", "＼", "/", "∕")

func shownName(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(lookalikes.Replace(s))
}
