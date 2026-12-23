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
