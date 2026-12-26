package player

import (
	"context"
	"errors"
	"io"
	"maps"
	"time"

	"anicli-tui/internal/albums"
)

// The first song of an album that is played waits for its cover. Where it can be
// told what will be played, the cover is looked for before.

// Variables, so that tests don't have to wait.
var (
	// expectAfter is how long an item is the one to begin with before the cover of
	// its album is looked for: the cursor may be on its way elsewhere.
	expectAfter = 300 * time.Millisecond
	// nextAfter is how long something plays before the cover of the next album is
	// looked for: what plays comes first, and who skips songs may go on doing so.
	nextAfter = 5 * time.Second
)

// expected is what may be played next. It is guarded by covers.mu.
type expected struct {
	what  any
	turn  int
	leave func() // gives up what was begun last
}

// Expect has look look ahead for the cover of what, which may be played next, once
// that is what was expected last for some time. What was begun for something else
// is given up then, unless it plays: so it doesn't hold up the questions to the
// store about this one. look is told so by its context. If it fails, what can be
// expected again; else it is looked at once, until something else is.
func (s *Streams) Expect(what any, after time.Duration, look func(context.Context) error) {
	c := s.covers
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.next.what == what {
		return
	}
	c.next.what = what
	c.next.turn++
	turn, begin := c.next.turn, time.After(after)
	go func() {
		select {
		case <-begin:
		case <-c.ctx.Done():
			return
		}
		ctx, cancel := context.WithCancel(c.ctx)
		c.mu.Lock()
		if c.next.turn != turn {
			c.mu.Unlock()
			cancel()
			return
		}
		if c.next.leave != nil {
			c.next.leave()
		}
		c.next.leave = cancel
		c.mu.Unlock()
		if look(ctx) == nil {
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.next.turn == turn {
			c.next.what = nil
		}
	}()
}

// Ahead looks for the cover of the album that it is of before any of its songs is
// played, so that the first one doesn't wait for it. That is for albums whose
// songs have none inside, going by this one. The search is given up if ctx ends
// before it does, unless a song of the album is played by then. To the rest of
// aniCLI it isn't as if someone played: nobody waits for this.
func (s *Streams) Ahead(ctx context.Context, key int, it Item) error {
	if s.covers == nil || it.song == nil || s.covers.has(it) {
		return nil
	}
	src, err := s.openToLook(ctx, key, it)
	if err != nil {
		return err
	}
	none := false
	song := albums.WithCover(src, it.Size, func() []byte { none = true; return nil })
	defer song.Close()
	if _, err := song.Read(make([]byte, 1)); err != nil {
		return err
	}
	if none {
		s.covers.ahead(ctx, it)
	}
	return nil
}

// openToLook opens it to read its beginning, while something else may play.
func (s *Streams) openToLook(ctx context.Context, key int, it Item) (io.ReadSeekCloser, error) {
	if it.look == nil {
		return s.openSource(ctx, key, it)
	}
	r, err := it.look(ctx)
	if err != nil {
		return nil, err
	}
	return onlyRead{r}, nil
}

// onlyRead is for what is read from its beginning on.
type onlyRead struct{ io.ReadCloser }

func (onlyRead) Seek(int64, int) (int64, error) { return 0, errors.ErrUnsupported }

// has tells if there is nothing to look for ahead: the cover of a song's album is
// known, or being looked for, or it is too soon to try again.
func (c *covers) has(it Item) bool {
	album := it.album()
	c.mu.Lock()
	defer c.mu.Unlock()
	v := c.known[album]
	return v != nil && (v.pic.Load() != nil || !v.due(time.Now()))
}

// ahead begins the search for the cover of a song that nobody plays yet.
func (c *covers) ahead(ctx context.Context, it Item) {
	v := c.search(it, false)
	context.AfterFunc(ctx, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		select {
		case <-v.done: // it is there for when the song is played
			return
		default:
		}
		if v.asked.IsZero() {
			maps.DeleteFunc(c.known, func(_ string, o *cover) bool { return o == v })
			v.stop()
		}
	})
}

// settled waits until the cover of a song's album isn't looked for any more.
func (c *covers) settled(ctx context.Context, it Item) {
	if it.song == nil {
		return
	}
	album := it.album()
	c.mu.Lock()
	v := c.known[album]
	c.mu.Unlock()
	if v == nil {
		return
	}
	select {
	case <-v.done:
	case <-ctx.Done():
	}
}

// Expect says that a player may begin with item i, before it asks for it.
func (s *Session) Expect(i int) {
	if !s.validIndex(i) || s.items[i].song == nil {
		return
	}
	it := s.items[i]
	s.streams.Expect(it.folder(), expectAfter, func(ctx context.Context) error { return s.streams.Ahead(ctx, i, it) })
}

// expectNext looks ahead to the album that comes after that of item i, which is
// played: else its first song would begin with a pause.
func (s *Session) expectNext(i int) {
	now := s.items[i]
	for j := i + 1; j < len(s.items); j++ {
		if it := s.items[j]; it.song != nil && it.folder() != now.folder() {
			s.streams.Expect(it.folder(), nextAfter, func(ctx context.Context) error {
				s.streams.covers.settled(ctx, now)
				return s.streams.Ahead(ctx, j, it)
			})
			return
		}
	}
}
