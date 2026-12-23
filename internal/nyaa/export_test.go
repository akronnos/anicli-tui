package nyaa

import "time"

// LookAtTheDiskEvery changes how often downloads do it.
func LookAtTheDiskEvery(d time.Duration) (restore func()) {
	old := roomEvery
	roomEvery = d
	return func() { roomEvery = old }
}
