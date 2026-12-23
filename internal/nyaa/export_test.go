package nyaa

import (
	"errors"
	"time"
)

// LookAtTheDiskEvery changes how often downloads do it, and what is played.
func LookAtTheDiskEvery(d time.Duration) (restore func()) {
	old, play := roomEvery, playRoomEvery
	roomEvery, playRoomEvery = d, d
	return func() { roomEvery, playRoomEvery = old, play }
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
