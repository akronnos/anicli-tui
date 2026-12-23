package nyaa

import (
	"bytes"
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

// storedTorrent is a torrent of one file with n pieces, none of which is
// there. It has no peers: tests write its pieces.
func storedTorrent(t *testing.T, n int) (*Session, *torrent.Torrent, []byte) {
	t.Helper()
	data := make([]byte, n<<14)
	rand.New(rand.NewSource(int64(n))).Read(data)
	src := filepath.Join(t.TempDir(), "ep01.mkv")
	if err := os.WriteFile(src, data, 0o644); err != nil {
		t.Fatal(err)
	}
	info := metainfo.Info{PieceLength: 1 << 14}
	if err := info.BuildFromFilePath(src); err != nil {
		t.Fatal(err)
	}
	mi := metainfo.MetaInfo{InfoBytes: bencode.MustMarshal(info)}
	s, err := NewSession(t.TempDir(), SessionOptions{DisableTrackers: true, DisableDHT: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(true) })
	tor, err := s.Client.AddTorrent(&mi)
	if err != nil {
		t.Fatal(err)
	}
	return s, tor, data
}

func piecesOf(t *testing.T, tor *torrent.Torrent, data []byte) (write, finish func(int), right func(int) bool) {
	at := func(i int) []byte { return data[i<<14 : (i+1)<<14] }
	return func(i int) {
			if _, err := tor.Piece(i).Storage().WriteAt(at(i), 0); err != nil {
				t.Error(err)
			}
		}, func(i int) {
			if err := tor.Piece(i).Storage().MarkComplete(); err != nil {
				t.Error(err)
			}
			tor.Piece(i).UpdateCompletion()
		}, func(i int) bool {
			got := make([]byte, 1<<14)
			_, err := tor.Piece(i).Storage().ReadAt(got, 0)
			return err == nil && bytes.Equal(got, at(i))
		}
}

// A hole reads as zeros. Whoever still reads there gets an error instead, until
// something is written again.
func TestWhatWasDeletedCannotBeRead(t *testing.T) {
	s, tor, data := storedTorrent(t, 8)
	write, finish, right := piecesOf(t, tor, data)
	for i := range 6 {
		write(i)
		finish(i)
	}
	write(6) // still to be checked
	s.dropPieces(tor, tor.Files()[0], []int{1, 2, 6, 7}, func(*torrent.File) bool { return true })
	for i := range 7 {
		gone := i == 1 || i == 2
		if right(i) == gone {
			t.Errorf("piece %d can be read: %v", i, !gone)
		}
		if tor.PieceState(i).Complete != (i < 6 && !gone) {
			t.Errorf("piece %d counts as complete: %v", i, tor.PieceState(i).Complete)
		}
	}
	if _, err := tor.Piece(1).Storage().ReadAt(make([]byte, 100), 5); !errors.Is(err, errDropped) {
		t.Errorf("reading what was deleted: %v", err)
	}
	write(1)
	if !right(1) || right(2) {
		t.Errorf("after it came again: %v, and the next one: %v", right(1), right(2))
	}
}

// A file gets its name once its last piece is there. If others are deleted at
// that moment, it isn't whole, and nothing else in it may be lost.
func TestDeletingWhileAFileIsFinished(t *testing.T) {
	deleted := 0
	for range 200 {
		s, tor, data := storedTorrent(t, 8)
		write, finish, right := piecesOf(t, tor, data)
		for i := range 8 {
			write(i)
			if i < 7 {
				finish(i)
			}
		}
		var both sync.WaitGroup
		both.Go(func() { finish(7) })
		both.Go(func() {
			s.dropPieces(tor, tor.Files()[0], []int{0, 1, 2}, func(*torrent.File) bool { return true })
		})
		both.Wait()
		for i := range 3 {
			if !tor.PieceState(i).Complete { // or there was no telling whether it could be
				write(i)
				finish(i)
				deleted++
			}
		}
		for i := range 8 {
			if !right(i) {
				t.Fatalf("piece %d isn't what it was", i)
			}
		}
		if _, err := os.Stat(s.LocalDiskPath(tor, tor.Files()[0])); err != nil {
			t.Fatalf("all of it is there again: %v", err)
		}
		s.Close(true)
	}
	if deleted < 300 {
		t.Errorf("only %d pieces were deleted", deleted)
	}
}

// Asking again must not make the client forget what is there and what isn't:
// about a piece that was never recorded the storage doesn't know it once the
// file is longer.
func TestAskingAgainChangesNothing(t *testing.T) {
	_, tor, data := storedTorrent(t, 8)
	write, finish, _ := piecesOf(t, tor, data)
	write(7) // now the file has its whole length
	finish(5)
	for i := range 8 {
		before := tor.PieceState(i)
		askAgain(tor.Piece(i))
		if now := tor.PieceState(i); now != before || !now.Ok || now.Complete != (i == 5) {
			t.Errorf("piece %d: %+v, before %+v", i, now, before)
		}
	}
}
