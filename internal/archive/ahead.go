package archive

import (
	"cmp"
	"context"
	"io"
	"maps"
	"slices"

	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// Small files that lie far apart in a container, such as the covers between the
// songs, take a request each, and on Drive each of those takes a second or more
// to be answered. What is read next is therefore asked for before its turn
// comes, several at once.
const (
	aheadHeld    = 4 << 20 // the most that is kept of each
	aheadPiece   = 256 << 10
	aheadLongest = 64 << 20 // what is longer takes longer than the wait, and would leave the others open too long
)

var aheadAtOnce = 8 // more gain little on Drive

// span is where something is in the contents of a file of a container.
type span struct {
	part      int
	at, until int64
}

func (s span) size() int64 { return s.until - s.at }

// spanned returns the stretches of c that next, those of what is read later,
// begins with.
func (c *container) spanned(next []*paths.Piece) (out []span) {
	for _, p := range next[:min(len(next), aheadAtOnce)] {
		f, ok := p.File.(*openFile)
		if !ok || f.part >= len(c.files) || f != &c.files[f.part] { // of another container
			break
		}
		out = append(out, span{f.part, p.At, p.Until})
	}
	return out
}

// request reads sp with a single request. next are those that are read after it,
// in their order.
func (c *container) request(ctx context.Context, sp span, next []span, tracker *transfer.Tracker) (*stretch, error) {
	src, err := c.source(ctx, sp.part)
	if err != nil {
		return nil, err
	}
	if src.localFile != nil || !src.live().served() { // or each would be an rclone
		next = nil
	}
	if r := c.ahead(sp, next, tracker); r != nil {
		r.ctx = ctx
		return &stretch{r, sp.at, sp.until}, nil
	}
	rc, err := openArchiveEntryReader(ctx, src, c.Index.file(sp.part).KeyMat, sp.at, sp.size(), tracker)
	if err != nil {
		return nil, err
	}
	return &stretch{rc, sp.at, sp.until}, nil
}

// ahead has what comes next be read, and returns what was read of sp, whose turn
// it is, or nil.
func (c *container) ahead(sp span, next []span, tracker *transfer.Tracker) *early {
	next = next[:min(len(next), aheadAtOnce)]
	if i := slices.IndexFunc(next, func(s span) bool { return s.size() > aheadLongest }); i >= 0 {
		next = next[:i]
	}
	if sp.size() > aheadLongest {
		next = nil
	}
	c.earlyMu.Lock()
	defer c.earlyMu.Unlock()
	own := c.early[sp]
	delete(c.early, sp)
	for s, r := range c.early {
		if !slices.Contains(next, s) { // it starts again, or somewhere else
			_ = r.Close()
			delete(c.early, s)
		}
	}
	for _, s := range next {
		if c.early[s] == nil && c.open.Err() == nil {
			if c.early == nil {
				c.early = make(map[span]*early)
			}
			c.early[s] = c.readEarly(s, tracker)
		}
	}
	return own
}

func (c *container) closeEarly() {
	c.earlyMu.Lock()
	defer c.earlyMu.Unlock()
	for r := range maps.Values(c.early) {
		_ = r.Close()
	}
	c.early = nil
}

// early is a span that is read before its turn comes, until aheadHeld of it wait.
type early struct {
	stop   context.CancelFunc
	pieces chan []byte
	err    error // why there are no more of them, once pieces is closed

	ctx  context.Context // of who reads it
	left []byte
}

func (c *container) readEarly(sp span, tracker *transfer.Tracker) *early {
	ctx, cancel := context.WithCancel(c.open)
	r := &early{stop: cancel, pieces: make(chan []byte, aheadHeld/aheadPiece-1)} // one is on its way
	read := func() error {
		src, err := c.source(ctx, sp.part)
		if err != nil {
			return err
		}
		rc, err := openArchiveEntryReader(ctx, src, c.Index.file(sp.part).KeyMat, sp.at, sp.size(), tracker)
		if err != nil {
			return err
		}
		defer rc.Close()
		for left := sp.size(); left > 0; {
			b := make([]byte, min(left, aheadPiece))
			n, err := io.ReadFull(rc, b)
			left -= int64(n)
			select {
			case r.pieces <- b[:n]:
			case <-ctx.Done():
				return ctx.Err()
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	go func() {
		r.err = read()
		close(r.pieces)
	}()
	return r
}

func (r *early) Read(p []byte) (int, error) {
	for len(r.left) == 0 {
		select {
		case b, more := <-r.pieces:
			if !more {
				return 0, cmp.Or(r.err, io.EOF)
			}
			r.left = b
		case <-r.ctx.Done():
			return 0, r.ctx.Err()
		}
	}
	n := copy(p, r.left)
	r.left = r.left[n:]
	return n, nil
}

// Close waits for the request to end.
func (r *early) Close() error {
	r.stop()
	for range r.pieces {
	}
	return nil
}
