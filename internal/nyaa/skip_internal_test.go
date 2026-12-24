package nyaa

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	"github.com/anacrolix/torrent"
	typedRoaring "github.com/anacrolix/torrent/typed-roaring"
)

// If the client has no such note any more, after an update, what comes before a
// player in its piece is no longer skipped (skip.go).
func TestTheClientHasTheNote(t *testing.T) {
	src := writeMultiTorrent(t, map[string]int{"ep01.mkv": 40000})
	pb, err := OpenPlayback(t.Context(), []GroupedTarget{{Source: src}}, PlaybackOptions{DisableNet: true, TempDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer pb.Close()
	if note := findNote(pb.torrents[0]); note == nil || !note.IsEmpty() {
		t.Fatalf("the note of what came is %v", note)
	}
}

func TestWhatIsSkipped(t *testing.T) {
	const chunks, last = 64, 54 // of a piece, and of the last one
	k := &skipped{
		came: &typedRoaring.Bitmap[torrent.RequestIndex]{}, size: (chunks+last)*chunkSize - 1, piece: chunks * chunkSize,
		at: make(map[*playReader]int64), pieces: make(map[int][]torrent.RequestIndex),
	}
	is := func(what string, piece, n int, came ...torrent.RequestIndex) {
		t.Helper()
		var want []torrent.RequestIndex
		for i := range n {
			if c := torrent.RequestIndex(piece*chunks + i); !slices.Contains(came, c) {
				want = append(want, c)
			}
		}
		if !slices.Equal(k.pieces[piece], want) {
			t.Errorf("%s: %v of piece %d are skipped, not %v", what, k.pieces[piece], piece, want)
		}
		for i := range torrent.RequestIndex(2 * chunks) {
			if k.came.Contains(i) != (slices.Contains(want, i) || slices.Contains(came, i)) {
				t.Errorf("%s: the client notes chunk %d as there: %v", what, i, k.came.Contains(i))
			}
		}
	}
	k.skip(1, skipLeast-1)
	is("too little", 1, 0)
	k.came.Add(chunks + 3) // it came
	k.skip(1, 40)
	is("some", 1, 40, chunks+3)
	k.skip(1, 50)
	is("more", 1, 50, chunks+3)
	k.need(1, 45)
	is("a reader before that", 1, 45, chunks+3)
	k.came.Clear() // the piece was deleted
	k.skip(1, 35)
	is("deleted since", 1, 35)
	for i := 35; i < last-1; i++ {
		k.came.Add(torrent.RequestIndex(chunks + i))
	}
	k.comes(1) // the last that isn't skipped, but nobody reads there
	if len(k.pieces) > 0 || k.came.GetCardinality() != last-1-35 {
		t.Errorf("nobody reads there: %v are skipped", k.pieces)
	}
	r := &playReader{}
	k.at[r] = k.piece + 35*chunkSize
	k.skip(1, 35)
	k.comes(1)
	if n := len(k.pieces[1]); n != 34 {
		t.Errorf("with the rest there, %d are skipped, and the piece looks whole", n)
	}
	r.rests.Store(true) // its player went elsewhere
	k.comes(1)
	if len(k.pieces) > 0 {
		t.Errorf("nobody reads there any more: %v are skipped", k.pieces)
	}
}

// A piece that is deleted while it is checked isn't there, whatever the check
// says.
func TestAPieceDeletedWhileItIsChecked(t *testing.T) {
	src := writeMultiTorrent(t, map[string]int{"ep01.mkv": 40000})
	pb, err := OpenPlayback(t.Context(), []GroupedTarget{{Source: src}}, PlaybackOptions{DisableNet: true, TempDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer pb.Close()
	p := pb.torrents[0].Piece(1).Storage().PieceImpl.(dropPiece)
	data := bytes.Repeat([]byte("x"), 16<<10)
	write := func() {
		if _, err := p.WriteAt(data, 0); err != nil {
			t.Fatal(err)
		}
	}
	write()
	p.d.mu.Lock() // as dropPieces does
	_ = p.MarkNotComplete()
	p.d.pieces[p.i] = true
	p.d.mu.Unlock()
	if err := p.MarkComplete(); !errors.Is(err, errDropped) || p.Completion().Complete {
		t.Fatalf("it counts as there: %v", err)
	}
	if n, err := p.ReadAt(make([]byte, 10), 0); n > 0 || !errors.Is(err, errDropped) {
		t.Fatalf("read %d bytes of it: %v", n, err)
	}
	write() // it comes again
	if err := p.MarkComplete(); err != nil || !p.Completion().Complete {
		t.Fatalf("it came again, and isn't there: %v", err)
	}
}
