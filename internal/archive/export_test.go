package archive

import (
	"testing"
	"time"
)

var (
	TryLockContainer = tryLockContainer
	AdoptOldIndexes  = adoptOldIndexes
)

// JoinsRetryAtOnce has the steps of a join that fail tried again without a wait.
func JoinsRetryAtOnce(t *testing.T) {
	was := joinRetry
	joinRetry = 10 * time.Millisecond
	t.Cleanup(func() { joinRetry = was })
}

// OnRenewPause has f run before what takes the place of a container is looked
// for again, instead of a wait.
func OnRenewPause(t *testing.T, f func()) {
	was := renewPause
	renewPause = func() <-chan time.Time {
		f()
		return time.After(10 * time.Millisecond)
	}
	t.Cleanup(func() { renewPause = was })
}

// RemotesFill has the room of the remotes asked for again each time.
func RemotesFill(t *testing.T) {
	was := roomLasts
	roomLasts = 0
	t.Cleanup(func() { roomLasts = was })
}
