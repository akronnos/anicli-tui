package nyaa

import (
	"context"
	"errors"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	typedRoaring "github.com/anacrolix/torrent/typed-roaring"
)

// LookAtTheDiskEvery changes how often downloads do it, and what is played.
func LookAtTheDiskEvery(d time.Duration) (restore func()) {
	old, play := roomEvery, playRoomEvery
	roomEvery, playRoomEvery = d, d
	return func() { roomEvery, playRoomEvery = old, play }
}

// SlowChecks has the storages that are made from now on take d longer to note
// that a piece was checked.
func SlowChecks(d time.Duration) (restore func()) {
	old := fileStorage
	fileStorage = func(opts storage.NewFileClientOpts) storage.ClientImplCloser { return slowStorage{old(opts), d} }
	return func() { fileStorage = old }
}

type slowStorage struct {
	storage.ClientImplCloser
	d time.Duration
}

func (s slowStorage) OpenTorrent(ctx context.Context, info *metainfo.Info, ih metainfo.Hash) (storage.TorrentImpl, error) {
	t, err := s.ClientImplCloser.OpenTorrent(ctx, info, ih)
	piece := t.Piece
	t.Piece = func(p metainfo.Piece) storage.PieceImpl { return slowPiece{piece(p).(storedPiece), s.d} }
	return t, err
}

type slowPiece struct {
	storedPiece
	d time.Duration
}

func (p slowPiece) MarkComplete() error {
	time.Sleep(p.d)
	return p.storedPiece.MarkComplete()
}

// NoHoles makes the disk one that can't free a part of a file.
func NoHoles() (restore func()) {
	old := punchHole
	punchHole = func(string, int64, int64) error { return errors.ErrUnsupported }
	return func() { punchHole = old }
}

// LeaveFree changes what playing leaves free.
func LeaveFree(n int64) (restore func()) {
	old := playRoomLeft
	playRoomLeft = n
	return func() { playRoomLeft = old }
}

// Stretch changes how much of an episode that doesn't fit is there: the least
// that lets it be played, how much of that may have been played, what stays
// free besides, and what is kept of its beginning and its end. The disk is
// looked at more often accordingly.
func Stretch(least, behind, margin, ends int64) (restore func()) {
	a, b, c, d, e := playStretch, playBehind, playMargin, playEnds, playStep
	playStretch, playBehind, playMargin, playEnds, playStep = least, behind, margin, ends, margin/4
	return func() { playStretch, playBehind, playMargin, playEnds, playStep = a, b, c, d, e }
}

// Browse changes how much has to be read of a file for it to be played, and
// how long it is after its last reader closed.
func Browse(wanted int64, linger time.Duration) (restore func()) {
	a, b := playWanted, playLinger
	playWanted, playLinger = wanted, linger
	return func() { playWanted, playLinger = a, b }
}

// KeepAskingEvery changes how often it is looked at whether data comes.
func KeepAskingEvery(d time.Duration) (restore func()) {
	old := playAskEvery
	playAskEvery = d
	return func() { playAskEvery = old }
}

// CallPeersAfter changes how long it takes until who hung up is called again.
func CallPeersAfter(d time.Duration) (restore func()) {
	a, b := callEvery, callPause
	callEvery, callPause = d, d
	return func() { callEvery, callPause = a, b }
}

// WallClock changes what the time is on the computer's clock.
func WallClock(now func() time.Time) (restore func()) {
	old := wallClock
	wallClock = now
	return func() { wallClock = old }
}

// Stayed has it that who hung up had been there for long, so that nothing but
// having to ask for something keeps them from being called at once.
func (p *Playback) Stayed() { p.eachKnown(func(k *knownPeer) { k.calls = 0 }) }

// Calls is how often who hung up was called since.
func (p *Playback) Calls() (n int) {
	p.eachKnown(func(k *knownPeer) { n += k.calls })
	return n
}

func (p *Playback) eachKnown(do func(*knownPeer)) {
	p.sess.known.mu.Lock()
	defer p.sess.known.mu.Unlock()
	for _, t := range p.torrents {
		for _, k := range p.sess.known.of[t] {
			do(k)
		}
	}
}

// TakeBack takes back all that was asked of the peers, and wants it at once
// again, before they could confirm that.
func (p *Playback) TakeBack() {
	for _, t := range p.torrents {
		t.DisallowDataDownload()
		t.AllowDataDownload()
	}
}

// Fetched is how much data came so far.
func (p *Playback) Fetched() (n int64) {
	for _, t := range p.torrents {
		st := t.Stats()
		n += st.BytesReadUsefulData.Int64()
	}
	return n
}

// Parts counts the pieces of which only a part is there.
func (pf *PlaybackFile) Parts() (n int) {
	for _, p := range pf.pieces() {
		if p.Partial && !p.Complete {
			n++
		}
	}
	return n
}

// Has reports whether all that is between from and to is there.
func (pf *PlaybackFile) Has(from, to int64) bool {
	for _, p := range pf.pieces() {
		if p.to > from && p.from < to && !p.Complete {
			return false
		}
	}
	return true
}

// Wanted tells of each piece whether it is to be fetched now, or is there.
func (pf *PlaybackFile) Wanted() (all []bool) {
	for _, p := range pf.pieces() {
		all = append(all, p.Complete || p.Priority > torrent.PiecePriorityNone)
	}
	return all
}

// Jumps changes how long it takes after a jump until all of a file is asked
// for. After half of that, more may be taken back.
func Jumps(d time.Duration) (restore func()) {
	a, b := jumpFor, jumpRest
	jumpFor, jumpRest = d, d/2
	return func() { jumpFor, jumpRest = a, b }
}

// SkipFrom changes how many chunks have to come before a player in its piece
// for them to be skipped.
// They come a little after nobody reads there any more.
func SkipFrom(n int64, linger time.Duration) (restore func()) {
	a, b := skipLeast, skipLinger
	skipLeast, skipLinger = n, linger
	return func() { skipLeast, skipLinger = a, b }
}

// NoNote has it that the client's note of what came can't be found.
func NoNote() (restore func()) {
	noteOf = func(*torrent.Torrent) *typedRoaring.Bitmap[torrent.RequestIndex] { return nil }
	return func() { noteOf = findNote }
}

// Failed is how many pieces weren't what they should be.
func (p *Playback) Failed() (n int64) {
	for _, t := range p.torrents {
		st := t.Stats()
		n += st.PiecesDirtiedBad.Int64()
	}
	return n
}

// Skipped is how many chunks are skipped now.
func (p *Playback) Skipped() (n int) {
	p.sess.skips.mu.Lock()
	defer p.sess.skips.mu.Unlock()
	for _, k := range p.sess.skips.of {
		for _, chunks := range k.pieces {
			n += len(chunks)
		}
	}
	return n
}

// Taken is how often something was taken back.
func (p *Playback) Taken() int64 { return p.takes.Load() / 2 }

// Wasted is how many chunks came that weren't needed, or not any more.
func (p *Playback) Wasted() (n int64) {
	for _, t := range p.torrents {
		st := t.Stats()
		n += st.ChunksReadWasted.Int64()
	}
	return n
}

// Current reports whether pf is the file that was opened last.
func (pf *PlaybackFile) Current() bool {
	pf.pb.mu.Lock()
	defer pf.pb.mu.Unlock()
	return pf.pb.current == pf
}
