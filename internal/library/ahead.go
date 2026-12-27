package library

import (
	"context"
	"time"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
)

// aheadAfter is how long a folder is the last one that was opened before the
// cover of its songs is looked for: some apps go through all there are.
var aheadAfter = 300 * time.Millisecond

// browse lists a folder that an app opened. The first of its songs to be played
// would wait for the cover, so that is looked for at once, by the first one there
// is. Only the folder with songs that was opened last matters.
func (s *Server) browse(ctx context.Context, c child) ([]child, error) {
	kids, err := c.children(ctx, true)
	var song child
	for _, k := range kids {
		if !k.dir && albums.TakesCover(k.name) && (song.entry == nil || paths.NaturalCompare(k.name, song.name) < 0) {
			song = k
		}
	}
	if song.entry != nil {
		s.streams.Expect(song.entry, aheadAfter, func(ctx context.Context) error { return s.coverAhead(ctx, song) })
	}
	return kids, err
}

var errAsleep = i18n.Error("the torrent is closed")

// coverAhead looks for the cover of a song that nobody plays yet. Opening a folder
// of a torrent doesn't join it, so that waits until something of it was played.
func (s *Server) coverAhead(ctx context.Context, song child) error {
	if song.src.asleep() {
		return errAsleep
	}
	it, release, err := song.open(ctx)
	if err != nil {
		return err
	}
	defer release()
	return s.streams.Ahead(ctx, song.id, it)
}
