package library

import (
	"context"
	"time"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/paths"
)

// aheadAfter is how long a folder is the last one that was opened before the
// cover of its songs is looked for: some apps go through all there are.
var aheadAfter = 300 * time.Millisecond

// browse lists a folder that an app opened.
func (s *Server) browse(ctx context.Context, c child) ([]child, error) {
	kids, err := c.children(ctx, true)
	if err == nil {
		s.lookAhead(kids)
	}
	return kids, err
}

// lookAhead looks for the cover of the songs in a folder that was just opened, as
// the first one that is played would wait for it. Only the folder opened last
// matters: what was begun for another is given up unless something of it plays,
// so that it doesn't hold up the questions to the store about this one.
func (s *Server) lookAhead(kids []child) {
	if !s.opts.CoverSongs {
		return
	}
	var song child
	for _, k := range kids {
		if !k.dir && albums.TakesCover(k.name) && (song.entry == nil || paths.NaturalCompare(k.name, song.name) < 0) {
			song = k
		}
	}
	if song.entry == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ahead == song.entry {
		return // apps list a folder again and again
	}
	if s.leave != nil {
		s.leave()
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.ahead, s.leave = song.entry, cancel
	still := time.After(aheadAfter)
	go func() {
		select {
		case <-still:
		case <-ctx.Done():
			return
		}
		if s.coverAhead(ctx, song) {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.ahead == song.entry { // the next time the folder is opened
			s.ahead = nil
		}
	}()
}

// coverAhead is false if it is to be tried again. Opening a folder of a torrent
// doesn't join it, so that waits until something of it was played.
func (s *Server) coverAhead(ctx context.Context, song child) bool {
	if song.src.asleep() {
		return false
	}
	it, release, err := song.open(ctx)
	if err != nil {
		return false
	}
	defer release()
	return s.streams.Ahead(ctx, song.id, it) == nil
}
