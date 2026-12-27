package nyaa

import (
	"context"
	"io"
	"os"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
)

// What a torrent has fetched can be deleted while players and other peers read
// it. Nobody may get the zeros that a hole reads as, nor may something be lost
// that comes at that moment.

var (
	punchHole  = transfer.PunchHole // tests replace it
	errDropped = i18n.Error("this part was deleted to make room")
)

// dropStorage is a file storage whose pieces can be deleted. anacrolix copes
// with that: it asks again whether a piece is there if it can't be read.
type dropStorage struct{ storage.ClientImplCloser }

func (s dropStorage) OpenTorrent(ctx context.Context, info *metainfo.Info, ih metainfo.Hash) (storage.TorrentImpl, error) {
	t, err := s.ClientImplCloser.OpenTorrent(ctx, info, ih)
	if err != nil {
		return t, err
	}
	piece, d := t.Piece, &dropped{pieces: make(map[int]bool)}
	t.Piece = func(p metainfo.Piece) storage.PieceImpl {
		return dropPiece{piece(p).(storedPiece), p.Index(), d}
	}
	return t, nil
}

// dropped are the pieces of a torrent that were deleted, until something is
// written there again.
type dropped struct {
	mu     sync.RWMutex // reads share it, and wait while something is deleted
	pieces map[int]bool
	told   atomic.Pointer[told] // while askAgain or dropPieces runs
}

// told is what the client hears about some pieces instead of the truth.
type told struct {
	pieces []int
	storage.Completion
}

type storedPiece interface {
	storage.PieceImpl
	io.WriterTo // reads it all to check it
}

type dropPiece struct {
	storedPiece
	i int
	d *dropped
}

func (p dropPiece) ReadAt(b []byte, off int64) (int, error) {
	p.d.mu.RLock()
	defer p.d.mu.RUnlock()
	if p.d.pieces[p.i] {
		return 0, errDropped
	}
	return p.storedPiece.ReadAt(b, off)
}

func (p dropPiece) WriteAt(b []byte, off int64) (int, error) {
	p.d.mu.RLock()
	again := p.d.pieces[p.i]
	p.d.mu.RUnlock()
	if again {
		p.d.mu.Lock()
		delete(p.d.pieces, p.i)
		p.d.mu.Unlock()
	}
	return p.storedPiece.WriteAt(b, off)
}

// MarkComplete also gives a file its final name if this was the last piece. The
// piece may have been deleted while it was checked.
func (p dropPiece) MarkComplete() error {
	p.d.mu.RLock()
	defer p.d.mu.RUnlock()
	if p.d.pieces[p.i] {
		return errDropped
	}
	return p.storedPiece.MarkComplete()
}

func (p dropPiece) Completion() storage.Completion {
	if t := p.d.told.Load(); t != nil && slices.Contains(t.pieces, p.i) {
		return t.Completion
	}
	return p.storedPiece.Completion()
}

// askAgain has the client ask its peers for pc, which is missing, and for all
// else that it wants. It does when it learns that a piece is missing, so it is
// told that this isn't known, and then that it is. By itself it may ask for
// nothing after requests were taken back: a peer confirms each with a reject,
// and after one the client leaves that peer alone until it has news.
func askAgain(pc torrent.Piece) {
	p := pc.Storage().PieceImpl.(dropPiece)
	for _, c := range []storage.Completion{{}, {Ok: true}} {
		p.d.told.Store(&told{[]int{p.i}, c})
		pc.UpdateCompletion()
	}
	p.d.told.Store(nil)
	if p.Completion().Complete { // it has just come
		pc.UpdateCompletion()
	}
}

type extent struct{ from, to int64 }

// dropFileData frees what the stage has of f, which is no longer fetched.
// anacrolix is told that it is missing, so it is fetched again if f is read
// once more. Pieces that a file for which kept is true has a part of stay.
//
// A file that isn't whole is emptied, not deleted: anacrolix goes on writing
// to it through the handle it opened, and counts on what it has of a piece.
func (s *Session) dropFileData(t *torrent.Torrent, f *torrent.File, kept func(*torrent.File) bool) {
	s.dropPieces(t, f, slices.Collect(f.PieceIndices()), kept)
}

// dropPieces does so with some pieces of f, in any order, also with what came of
// those that aren't whole. Where the disk can't free a part of a file, that
// takes all of them.
func (s *Session) dropPieces(t *torrent.Torrent, f *torrent.File, pieces []int, kept func(*torrent.File) bool) {
	p := s.LocalDiskPath(t, f)
	_, err := os.Stat(p)
	whole := err == nil
	if !whole {
		p += ".part"
	}
	holes := punchHole(p, f.Length(), 1) == nil // past its end: only to see if the disk can do it
	if !holes && (!whole || len(pieces) < f.EndPieceIndex()-f.BeginPieceIndex()) {
		return
	}

	files := t.Files()
	within := func(e extent, f *torrent.File) extent { // both in the torrent
		return extent{max(e.from, f.Offset()), min(e.to, f.Offset()+f.Length())}
	}
	var gone []extent
	var found []torrent.Piece
	var parts []int // of those, the ones that aren't whole
	var stored []dropPiece
	slices.Sort(pieces)
	for _, i := range pieces {
		pc := t.Piece(i)
		info := pc.Info()
		e := extent{info.Offset(), info.Offset() + info.Length()}
		shared := e != within(e, f) && slices.ContainsFunc(files, func(o *torrent.File) bool {
			at := within(e, o)
			return o != f && at.from < at.to && kept(o)
		})
		st := pc.State()
		if part := inPart(st); shared || !st.Complete && !part {
			continue
		} else if part {
			parts = append(parts, i)
		}
		found, stored = append(found, pc), append(stored, pc.Storage().PieceImpl.(dropPiece))
		if n := len(gone); n > 0 && gone[n-1].to == e.from {
			gone[n-1].to = e.to
		} else {
			gone = append(gone, e)
		}
	}
	if len(found) == 0 {
		return
	}

	d := stored[0].d
	// What came in part counts as whole for a moment. So the client forgets what
	// it has of it, takes back what it asked for, and ignores what still comes.
	d.told.Store(&told{parts, storage.Completion{Complete: true, Ok: true}})
	for _, i := range parts {
		t.Piece(i).UpdateCompletion()
	}
	d.mu.Lock()
	for _, pc := range stored {
		_ = pc.MarkNotComplete() // whole files get their .part name back
		d.pieces[pc.i] = true
	}
	if !holes {
		_ = os.Remove(p + ".part")
	} else {
		for _, e := range gone {
			for _, o := range files {
				if at := within(e, o); at.from < at.to {
					_ = punchHole(s.LocalDiskPath(t, o)+".part", at.from-o.Offset(), at.to-at.from)
				}
			}
		}
	}
	d.mu.Unlock()
	d.told.Store(nil)
	// Only now does the client take data for them: what came before is ignored,
	// since it had them.
	for _, pc := range found {
		pc.UpdateCompletion()
	}
}

// inPart reports whether something is there of a piece, and will not be whole by
// itself soon.
func inPart(s torrent.PieceState) bool { return s.Partial && !s.Checking && !s.Marking }
