package archive

import (
	"io"
	"os"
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

// LockContainer has something be sent to target until unlock.
func LockContainer(t *testing.T, target string) (unlock func()) {
	unlock, free := tryLockContainer(target)
	if !free {
		t.Fatalf("%s is locked", target)
	}
	return unlock
}

// SetMaxChanges bounds the lists of changes to n bytes.
func SetMaxChanges(t *testing.T, n int) {
	was := maxChanges
	maxChanges = n
	t.Cleanup(func() { maxChanges = was })
}

// ListFile is a file of a container with text where the changes are.
func ListFile(t *testing.T, text, password string) []byte {
	data, err := wrapChanges(text, password)
	if err != nil {
		t.Fatal(err)
	}
	return data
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

// NothingAhead has each part of a container be asked for when its turn comes.
func NothingAhead(t *testing.T) {
	was := aheadAtOnce
	aheadAtOnce = 0
	t.Cleanup(func() { aheadAtOnce = was })
}

// RemotesFill has the room of the remotes asked for again each time.
func RemotesFill(t *testing.T) {
	was := roomLasts
	roomLasts = 0
	t.Cleanup(func() { roomLasts = was })
}

// LookInto tells what an inspector finds in data, which comes n bytes at a time.
func LookInto(password string, data []byte, n int) Finding {
	in := lookInto(password)
	for len(data) > 0 {
		k, _ := in.Write(data[:min(n, len(data))])
		data = data[k:]
	}
	return in.finish()
}

// DisksSyncEvery has what goes to a disk stay there every n bytes.
func DisksSyncEvery(t *testing.T, n int64) {
	was := syncEvery
	syncEvery = n
	t.Cleanup(func() { syncEvery = was })
}

// DisksTake has the disks take files of up to most bytes.
func DisksTake(t *testing.T, most int64) {
	was := takesFilesOf
	takesFilesOf = func(_ *os.File, n int64) bool { return n <= most }
	t.Cleanup(func() { takesFilesOf = was })
}

// DisksReturn has what is read back from a disk go through f, which knows how
// far into the file it is.
func DisksReturn(t *testing.T, f func(p []byte, at int64)) {
	was := fromDisk
	fromDisk = func(name string) (backFile, error) {
		file, err := os.Open(name)
		return changed{file, f}, err
	}
	t.Cleanup(func() { fromDisk = was })
}

// DisksOpenAfter has disks take so long to open what is read back.
func DisksOpenAfter(t *testing.T, wait time.Duration) {
	was := fromDisk
	fromDisk = func(name string) (backFile, error) {
		time.Sleep(wait)
		return was(name)
	}
	t.Cleanup(func() { fromDisk = was })
}

type changed struct {
	*os.File
	f func([]byte, int64)
}

func (c changed) ReadAt(p []byte, at int64) (int, error) {
	n, err := c.File.ReadAt(p, at)
	c.f(p[:n], at)
	return n, err
}

var _ io.ReaderAt = changed{}
