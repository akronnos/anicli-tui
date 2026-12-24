package nyaa

import (
	"reflect"
	"slices"
	"sync"
	"time"
	"unsafe"

	"github.com/anacrolix/torrent"
	typedRoaring "github.com/anacrolix/torrent/typed-roaring"
)

// anacrolix asks for a piece from its beginning, though a player may go on in
// the middle of it. Most do: an episode of a season begins there, so does the
// index at the end of a file, and nearly every jump leads there. Where pieces
// have 16 MiB, that is 8 MiB on average for which the player waits in vain.
//
// It can't be told to begin elsewhere. So what comes before the place where a
// player went is skipped: it is put down as received in the client's own note
// of that, which makes the client ask for what follows. It is missing again
//   - before anybody reads it,
//   - once nobody has read that piece for a while, and something else is read or
//     comes: some players ask for a file bit by bit, each time with a new request,
//   - before the rest of the piece is there, as a piece that seems whole is
//     checked, and who sent the rest would be blamed.
//
// If a new version of anacrolix has no such note any more, nothing is skipped.

const chunkSize = 16 << 10 // what peers are asked for at once

// Tests change these.
var (
	skipLeast  int64 = 32              // chunks: for less it isn't worth it
	skipLinger       = 2 * time.Second // after its reader closed, what was skipped for it comes
	noteOf           = findNote
)

// skipping tells whether what comes before a reader in its piece is skipped.
type skipping int32

const (
	skipNone  skipping = iota // it goes on, and what comes before it is there or on its way
	skipAlone                 // if nobody else reads there, or did a moment ago
	skipAll
)

// skips are what is skipped in the torrents of a session.
type skips struct {
	mu sync.Mutex
	of map[*torrent.Torrent]*skipped
}

// skipped is what is skipped in a torrent. It changes only while the client
// calls readahead, or says what came: its lock guards its note.
type skipped struct {
	came   *typedRoaring.Bitmap[torrent.RequestIndex] // the client's note; nil if it can't be found
	size   int64                                      // of the torrent
	piece  int64                                      // of a piece
	at     map[*playReader]int64                      // where each reads, in the torrent
	pieces map[int][]torrent.RequestIndex             // the chunks, in order, by piece
}

func newSkips(cfg *torrent.ClientConfig) *skips {
	s := &skips{of: make(map[*torrent.Torrent]*skipped)}
	cfg.Callbacks.ReceivedUsefulData = append(cfg.Callbacks.ReceivedUsefulData, func(e torrent.ReceivedUsefulDataEvent) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if k := s.of[e.Source.Torrent()]; k != nil {
			k.comes(int(e.Message.Index))
		}
	})
	return s
}

// in is how much of f is skipped, which the client counts as there.
func (s *skips) in(f *torrent.File) (n int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.of[f.Torrent()]
	if k == nil {
		return 0
	}
	for p, chunks := range k.pieces {
		for _, c := range chunks {
			from := int64(p)*k.piece + int64(c-k.first(p))*chunkSize
			n += max(0, min(from+chunkSize, f.Offset()+f.Length())-max(from, f.Offset()))
		}
	}
	return n
}

// findNote finds the client's note of the chunks that came of t.
func findNote(t *torrent.Torrent) *typedRoaring.Bitmap[torrent.RequestIndex] {
	f := reflect.ValueOf(t).Elem().FieldByName("dirtyChunks")
	if !f.IsValid() || f.Type() != reflect.TypeFor[typedRoaring.Bitmap[torrent.RequestIndex]]() {
		return nil
	}
	return (*typedRoaring.Bitmap[torrent.RequestIndex])(unsafe.Pointer(f.UnsafeAddr()))
}

// reads is told that r reads at at, which counts in its torrent. The client
// calls it.
func (s *skips) reads(r *playReader, at int64, how skipping) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := r.pf.f.Torrent()
	k := s.of[t]
	if k == nil {
		k = &skipped{
			came: noteOf(t), size: t.Info().TotalLength(), piece: t.Info().PieceLength,
			at: make(map[*playReader]int64), pieces: make(map[int][]torrent.RequestIndex),
		}
		s.of[t] = k
	}
	if k.came == nil {
		return
	}
	k.at[r] = at
	p, c := int(at/k.piece), at%k.piece/chunkSize
	k.need(p, c)
	k.tidy()
	if how == skipAlone {
		for o, at := range k.at {
			if o != r && int(at/k.piece) == p {
				how = skipNone
			}
		}
	}
	if how != skipNone && !r.rests.Load() {
		k.skip(p, c)
	}
}

// first is the number of the first chunk of piece p.
func (k *skipped) first(p int) torrent.RequestIndex {
	return torrent.RequestIndex(int64(p) * ((k.piece + chunkSize - 1) / chunkSize))
}

// chunks is how many chunks piece p has.
func (k *skipped) chunks(p int) torrent.RequestIndex {
	return torrent.RequestIndex((min(k.piece, k.size-int64(p)*k.piece) + chunkSize - 1) / chunkSize)
}

// skip skips the first n chunks of piece p, but none that somebody waits for.
func (k *skipped) skip(p int, n int64) {
	for r, at := range k.at {
		if r.waits.Load() && int(at/k.piece) == p {
			n = min(n, at%k.piece/chunkSize)
		}
	}
	if n < skipLeast {
		return
	}
	first := k.first(p)
	// What was skipped before is a beginning of it, unless the piece was deleted
	// since.
	have := slices.DeleteFunc(k.pieces[p], func(c torrent.RequestIndex) bool { return !k.came.Contains(c) })
	for i := first; i < first+torrent.RequestIndex(n); i++ {
		if k.came.CheckedAdd(i) {
			have = append(have, i)
		}
	}
	if len(have) > 0 {
		k.pieces[p] = have
		k.keepOne(p, 0)
	}
}

// keepOne has a chunk of piece p missing again if all of them seem to be there
// once so many more have come.
func (k *skipped) keepOne(p int, more uint64) {
	have, first := k.pieces[p], k.first(p)
	if len(have) > 0 && k.came.RangeCardinality(first, first+k.chunks(p))+more >= uint64(k.chunks(p)) {
		k.need(p, int64(have[len(have)-1]-first))
	}
}

// need has what is skipped of piece p from its chunk n on missing again.
func (k *skipped) need(p int, n int64) {
	have := k.pieces[p]
	for from := k.first(p) + torrent.RequestIndex(n); len(have) > 0 && have[len(have)-1] >= from; {
		k.came.Remove(have[len(have)-1])
		have = have[:len(have)-1]
	}
	if len(have) > 0 {
		k.pieces[p] = have
	} else {
		delete(k.pieces, p)
	}
}

// tidy has what is skipped of pieces that nobody reads missing again.
func (k *skipped) tidy() {
	for r := range k.at {
		if gone := r.gone.Load(); gone != nil && time.Since(*gone) >= skipLinger || r.rests.Load() {
			delete(k.at, r)
		}
	}
pieces:
	for p := range k.pieces {
		for _, at := range k.at {
			if int(at/k.piece) == p {
				continue pieces
			}
		}
		k.need(p, 0)
	}
}

// comes is told that a chunk of piece p came, before the client notes it.
func (k *skipped) comes(p int) {
	if len(k.pieces) == 0 {
		return
	}
	k.tidy()
	k.keepOne(p, 1)
}
