package nyaa_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/transfer"
)

const (
	left = 4 * mib // stays free: more than is on its way when a jump takes back what was asked for
	disk = left + 19*mib
)

// openStretch opens episodes of the given sizes on a disk of that size. Of one
// that doesn't fit, 18 MiB are there: 14 ahead of the player and 4 behind it.
func openStretch(t *testing.T, sizes ...int) (*smallDisk, *playTest) {
	t.Helper()
	return openStretchLooking(t, 5*time.Millisecond, nyaa.PlaybackOptions{MustFit: true}, sizes...)
}

func openStretchLooking(t *testing.T, every time.Duration, opts nyaa.PlaybackOptions, sizes ...int) (*smallDisk, *playTest) {
	t.Helper()
	t.Cleanup(nyaa.LookAtTheDiskEvery(every))
	t.Cleanup(nyaa.LeaveFree(left))
	t.Cleanup(nyaa.Stretch(2*mib, 4*mib, mib, 256<<10))
	t.Cleanup(func(old int64) func() { return func() { swarmPieces = old } }(swarmPieces))
	swarmPieces = 64 << 10 // several chunks each, so that some are there in part
	d := newSmallDisk(t, disk)
	files := make(map[string][]byte)
	for i, size := range sizes {
		name := "ep0" + string(rune('1'+i)) + ".mkv"
		files[name] = episodes(1, size)["ep01.mkv"]
	}
	return d, openPlayback(t, files, d.dir, opts)
}

// from reads n bytes of episode i at off through r.
func (p *playTest) from(r io.ReadSeeker, i, off, n int) {
	p.t.Helper()
	if _, err := r.Seek(int64(off), io.SeekStart); err != nil {
		p.t.Fatal(err)
	}
	p.next(r, i, off, n)
}

// next reads n bytes of episode i through r, which is at off.
func (p *playTest) next(r io.Reader, i, off, n int) {
	p.t.Helper()
	want := p.files[p.Files[i].DisplayPath][off : off+n]
	got := make([]byte, n)
	if m, err := io.ReadFull(r, got); err != nil || !bytes.Equal(got, want) {
		p.t.Fatalf("episode %d at %d: read %d of %d bytes, the right ones: %v (%v, %s)", i+1, off, m, n, bytes.Equal(got[:m], want[:m]), err, p.Status())
	}
}

// has waits until what is between from and to of episode i is there.
func (p *playTest) has(i, from, to int) {
	p.t.Helper()
	p.until("the player has what comes next", func() bool { return p.Files[i].Has(int64(from), int64(to)) })
}

// quiet waits until nothing came for d.
func (p *playTest) quiet(d time.Duration) {
	p.t.Helper()
	n, since := p.Fetched(), time.Now()
	p.until("nothing more comes", func() bool {
		if now := p.Fetched(); now != n {
			n, since = now, time.Now()
		}
		return time.Since(since) > d
	})
}

const passing = " · it doesn't fit whole: what was played is deleted"

// An episode that is larger than the disk is played to its end, and once more
// from anywhere, without ever filling the disk.
func TestPlayingWhatIsLargerThanTheDisk(t *testing.T) {
	d, p := openStretch(t, 60*mib, 8*mib)
	if w, err := p.CheckRoom(p.Files); w != "" || err != nil {
		t.Errorf("before playing: %q, %v", w, err)
	}
	var most atomic.Int64
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
				most.Store(max(most.Load(), d.taken("")))
			}
		}
	}()
	defer func() { <-stopped }()
	defer close(stop)

	r := p.open(0)
	p.next(r, 0, 0, 30*mib)
	if s := p.Status(); !strings.HasSuffix(s, passing) || p.Trouble() != "" {
		t.Errorf("in the middle: %s (trouble: %q)", s, p.Trouble())
	}
	f := p.Files[0]
	p.has(0, 30*mib, 43*mib)
	if !f.Has(27*mib, 30*mib) || f.Has(20*mib, 21*mib) || !f.Has(0, 200<<10) {
		t.Errorf("there of what was played: %v just before, %v long before, %v at the beginning", f.Has(27*mib, 30*mib), f.Has(20*mib, 21*mib), f.Has(0, 200<<10))
	}
	time.Sleep(200 * time.Millisecond) // what all of it takes, and more
	if n := f.BytesCompleted(); n > 19*mib {
		t.Errorf("%d bytes are there, on a disk of %d", n, d.size.Load())
	}
	p.rest(r, 0, 30*mib)
	p.has(0, 57*mib, int(f.Size))
	if f.Has(20*mib, 21*mib) {
		t.Error("what was played long ago is there")
	}
	p.from(r, 0, 10*mib, 25*mib)
	p.from(r, 0, 55*mib, 5*mib)
	p.from(r, 0, 0, 12*mib)
	_ = r.Close()

	p.play(1) // it fits once the first one goes, which isn't needed any more
	p.until("the first one is gone", func() bool { return d.taken("ep01") <= mib })
	if n := most.Load(); n > disk || n < 15*mib {
		t.Errorf("up to %d bytes were on a disk of %d", n, d.size.Load())
	} else {
		t.Logf("up to %d bytes on a disk of %d", n, d.size.Load())
	}
	if s := p.Status(); strings.Contains(s, "fits") || strings.Contains(s, "full") || p.Trouble() != "" {
		t.Errorf("with one that fits: %s (trouble: %q)", s, p.Trouble())
	}
}

// On a disk that has no room for all of what plays, nobody who only looks into
// other files takes any of it.
func TestLookingBesideAStretch(t *testing.T) {
	_, p := openStretch(t, 60*mib, 8*mib)
	r := p.open(0)
	defer r.Close()
	p.next(r, 0, 0, mib)
	if l, err := p.Files[1].Look(t.Context()); err == nil {
		_ = l.Close()
		t.Error("it takes room from what plays")
	}
}

// Nothing is fetched of what may not be played: a player that goes on where it
// stopped the other day first reads the file's beginning and its end.
func TestTheStretchFollowsThePlayer(t *testing.T) {
	_, p := openStretch(t, 60*mib)
	f := p.Files[0]
	r := p.open(0)
	p.next(r, 0, 0, 100<<10)
	p.from(r, 0, int(f.Size)-100<<10, 100<<10)
	time.Sleep(200 * time.Millisecond)
	if n := f.BytesCompleted(); n > 6*mib {
		t.Errorf("%d bytes came before it began to play", n)
	}
	p.from(r, 0, 30*mib, 5*mib)
	p.has(0, 35*mib, 48*mib)

	fetched := p.Fetched()
	p.from(r, 0, int(f.Size)-100<<10, 100<<10) // it looks something up, and comes back
	p.from(r, 0, 200<<10, 100<<10)
	time.Sleep(100 * time.Millisecond)
	if !f.Has(35*mib, 48*mib) {
		t.Error("what comes next was deleted for something that was looked up")
	}
	p.from(r, 0, 35*mib-100<<10, 100<<10)
	if n := p.Fetched() - fetched; n > 5*mib { // looking it up brings some
		t.Errorf("%d bytes came for what was there already", n)
	}

	index := p.open(0) // another reader does so
	p.from(index, 0, 5*mib, 2*mib)
	time.Sleep(100 * time.Millisecond)
	if !f.Has(35*mib, 48*mib) || f.Has(12*mib, 13*mib) {
		t.Error("what comes next made room for what was only looked up")
	}
	p.next(index, 0, 7*mib, 4*mib) // it plays there, so this is another device: both have 9 MiB
	p.has(0, 11*mib, 17*mib)
	time.Sleep(100 * time.Millisecond)
	if !f.Has(35*mib, 41*mib) {
		t.Error("what the other one is about to read was deleted")
	}
	_ = index.Close() // the first one goes on
	p.next(r, 0, 35*mib, 5*mib)
	p.has(0, 40*mib, 53*mib)
	_ = r.Close()
	time.Sleep(50 * time.Millisecond)
	if !f.Has(40*mib, 53*mib) {
		t.Error("what comes next was deleted when the player let go of the file")
	}
	index = p.open(0) // something is looked up meanwhile
	defer index.Close()
	p.from(index, 0, 5*mib, 3*mib)
	if !f.Has(40*mib, 53*mib) {
		t.Error("what comes next was deleted for something that was looked up")
	}
}

// Some players ask for a file bit by bit, each time with a new request.
func TestTheStretchFollowsSmallRequests(t *testing.T) {
	_, p := openStretch(t, 60*mib)
	off := 20 * mib
	for range 8 {
		r := p.open(0)
		p.from(r, 0, off, mib)
		off += mib
		_ = r.Close()
	}
	p.has(0, off, off+12*mib)

	r := p.open(0) // so does one that reads blocks out of order
	defer r.Close()
	off = 40 * mib
	for range 3 {
		p.from(r, 0, off+mib, mib)
		p.from(r, 0, off, mib)
		off += 2 * mib
	}
	p.has(0, off, off+12*mib)
}

// So does a jump, which takes back what was asked for the place before.
func TestAStretchStartsSoonAfterAJump(t *testing.T) {
	_, p := openStretch(t, 60*mib)
	p.slow()
	r := p.open(0)
	defer r.Close()
	for _, at := range []int{0, 40, 12, 50, 25} {
		p.soon(fmt.Sprintf("the jump to %d MiB", at), func() { p.from(r, 0, at*mib, 100<<10) })
		time.Sleep(50 * time.Millisecond)
	}
}

// The disk is looked at when a player goes on, however fast that is, and when
// it jumps.
func TestTheStretchKeepsUp(t *testing.T) {
	d, p := openStretchLooking(t, time.Minute, nyaa.PlaybackOptions{MustFit: true}, 60*mib)
	p.play(0) // with those rare looks alone, this would take minutes
	r := p.open(0)
	defer r.Close()
	for _, at := range []int{20, 45} {
		p.from(r, 0, at*mib, 100<<10)
		p.soon("what comes after a jump", func() { p.has(0, at*mib, at*mib+mib/2) }) // as much may come where it was before
		p.quiet(150 * time.Millisecond)
		if n := d.taken(""); n > disk-left {
			t.Errorf("after the jump to %d MiB, %d bytes are on a disk of %d", at, n, disk)
		}
	}

	// What just came may go at once if other programs take the disk. It
	// doesn't come again.
	at := 15 * mib
	p.from(r, 0, at-5*mib, 5*mib)
	for !p.Files[0].Has(int64(at), int64(at+13*mib)) {
		p.next(r, 0, at, 300<<10)
		at += 300 << 10
		p.quiet(30 * time.Millisecond)
	}
	p.quiet(150 * time.Millisecond)
	fetched := p.Fetched()
	d.size.Store(disk - 8*mib)
	p.next(r, 0, at, 300<<10)
	p.until("it takes less", func() bool { return d.taken("") <= 11*mib })
	p.quiet(150 * time.Millisecond)
	if n := p.Fetched() - fetched; n > 0 {
		t.Errorf("%d bytes came again", n)
	}
}

// Other programs take the disk also while the player is paused. A stretch
// leaves little free, so the disk is looked at more often.
func TestAStretchIsLookedAtMoreOften(t *testing.T) {
	d, p := openStretchLooking(t, 9*time.Second, nyaa.PlaybackOptions{MustFit: true}, 60*mib) // 1.5 for a stretch
	r := p.open(0)
	defer r.Close()
	p.next(r, 0, 0, 10*mib)
	p.quiet(150 * time.Millisecond)
	d.size.Store(disk - 8*mib)
	p.soon("making room", func() { p.until("it takes less", func() bool { return d.taken("") <= 11*mib }) })
}

// Once there is room for the rest, what a player reads still comes first.
func TestAfterAStretchThePlayerComesFirst(t *testing.T) {
	d, p := openStretch(t, 60*mib)
	r := p.open(0)
	defer r.Close()
	p.next(r, 0, 0, mib)
	p.slow()
	d.size.Store(100 * mib)
	p.until("all of it is fetched", func() bool { return !strings.HasSuffix(p.Status(), passing) })
	fetched := p.Fetched()
	p.from(r, 0, 40*mib, 4*mib)
	if n := p.Fetched() - fetched; n > 20*mib {
		t.Errorf("%d bytes came before all that it read", n)
	}
}

// Every jump leaves pieces behind that came in part. They make room too.
func TestAStretchDeletesWhatCameInPart(t *testing.T) {
	t.Cleanup(nyaa.LookAtTheDiskEvery(5 * time.Millisecond))
	t.Cleanup(nyaa.LeaveFree(left))
	t.Cleanup(nyaa.Stretch(2*mib, 4*mib, mib, 256<<10))
	d := newSmallDisk(t, disk)
	s := newFarSwarm(t, 2*mib, []int64{240 * mib}, farPeers(3, 8*mib, 2*time.Millisecond, 20*time.Millisecond)...)
	pb := playFar(t, nyaa.PlaybackOptions{TempDir: d.dir, MustFit: true}, s)
	r := openFile(t, pb, 0)
	defer r.Close()
	most := 0
	for at := int64(0); at < 200*mib; at += 5 * mib {
		readAt(t, r, 0, at, 200<<10)
		most = max(most, pb.Files[0].Parts())
	}
	if most < 5 {
		t.Errorf("only %d pieces were there in part", most)
	}
	readAt(t, r, 0, 200*mib, 40*mib)
	if n := d.taken(""); n > disk {
		t.Errorf("%d bytes are on a disk of %d", n, disk)
	}
}

// Two episodes that are played at the same time share the disk.
func TestTwoStretches(t *testing.T) {
	d, p := openStretch(t, 40*mib, 40*mib)
	a, b := p.open(0), p.open(1)
	defer a.Close()
	for off := 0; off < 40*mib; off += 5 * mib {
		p.next(a, 0, off, 5*mib)
		p.next(b, 1, off, 5*mib)
		if n := d.taken(""); n > disk {
			t.Fatalf("%d bytes on a disk of %d", n, d.size.Load())
		}
	}
	p.from(b, 1, 10*mib, 5*mib)
	p.has(1, 15*mib, 20*mib)
	if f := p.Files[1]; f.Has(24*mib, 25*mib) {
		t.Error("the second one has more than half of the disk")
	}
	_ = b.Close()
	p.from(a, 0, 10*mib, 5*mib) // the player goes back to the first, on the other device
}

// Other programs may take the disk, and give it back. What is there goes on
// playing.
func TestAStretchOnADiskThatFillsUp(t *testing.T) {
	d, p := openStretch(t, 60*mib)
	f := p.Files[0]
	r := p.open(0)
	defer r.Close()
	p.next(r, 0, 0, 25*mib-100<<10)
	p.has(0, 25*mib, 38*mib)
	p.next(r, 0, 25*mib-100<<10, 100<<10) // now it wants all of that

	p.quiet(150 * time.Millisecond)
	fetched := p.Fetched()
	d.size.Store(disk - 8*mib) // 10 are left of 18: 7.5 ahead and 2.5 behind
	p.until("it takes less", func() bool { return d.taken("") <= 11*mib })
	if !f.Has(24*mib, 32*mib) || f.Has(34*mib, 38*mib) || !strings.HasSuffix(p.Status(), passing) {
		t.Errorf("around the player: %v, far ahead: %v (%s)", f.Has(24*mib, 32*mib), f.Has(34*mib, 38*mib), p.Status())
	}
	time.Sleep(300 * time.Millisecond)
	if n := p.Fetched() - fetched; n > 0 {
		t.Errorf("%d bytes came again while the player was paused", n)
	}
	p.next(r, 0, 25*mib, 10*mib)
	p.has(0, 35*mib, 42*mib)

	d.size.Store(left + 2*mib) // that is less than lets one be played
	p.until("it takes next to nothing", func() bool { return d.taken("") <= 2*mib })
	p.until("it says so", func() bool {
		return strings.HasSuffix(p.Status(), " · disk nearly full: only the stretch being played is fetched")
	})
	p.next(r, 0, 35*mib, 5*mib)

	d.size.Store(0)
	const full = "disk nearly full: only what was downloaded plays. "
	p.until("nothing more comes", func() bool { return strings.HasPrefix(p.Trouble(), full) })
	if s := p.Status(); strings.Contains(s, "fits") || strings.Contains(s, "full") {
		t.Errorf("both say it: %s", s)
	}
	got, err := io.ReadAll(r)
	if err == nil || !strings.HasPrefix(err.Error(), full) { // how much, a piece that was on its way may change
		t.Errorf("it ended with %v", err)
	}

	d.size.Store(100 * mib)
	p.until("the rest comes", func() bool { return f.Has(int64(40*mib+len(got)), f.Size) })
	if f.Has(5*mib, 20*mib) {
		t.Error("what was played came again")
	}
	if s := p.Status(); strings.Contains(s, "fits") || strings.Contains(s, "full") || p.Trouble() != "" {
		t.Errorf("with room: %s (trouble: %q)", s, p.Trouble())
	}
	p.from(r, 0, 3*mib, 40*mib) // now all of it fits
	p.has(0, 3*mib, int(f.Size))
	d.size.Store(0) // nothing more has to come
	time.Sleep(100 * time.Millisecond)
	if !f.Has(3*mib, f.Size) || p.Trouble() != "" {
		t.Errorf("with the rest of it there: %s (trouble: %q)", p.Status(), p.Trouble())
	}
}

// Once all that comes after the player is there, nothing more goes for such an
// episode: no other that was left, and nothing of itself for one that is only
// looked into.
func TestAStretchThatReachesTheEnd(t *testing.T) {
	t.Cleanup(nyaa.Browse(mib, 100*time.Millisecond))
	d, p := openStretchLooking(t, 5*time.Millisecond, nyaa.PlaybackOptions{MustFit: true, Browsed: true}, 40*mib, mib, 20*mib)
	first, second := p.Files[0], p.Files[1]
	r := p.open(0)
	defer r.Close()
	p.next(r, 0, 0, 10*mib)
	p.until("a part of it is gone", func() bool { return !first.Has(mib, 2*mib) })
	p.from(r, 0, 34*mib, 4*mib) // as much as makes it the place where it plays
	p.has(0, 38*mib, int(first.Size))
	p.play(1)
	p.until("the second one is left", func() bool { return !second.Started() })

	d.size.Store(d.taken("") + 4*mib) // less than what stays free while something comes
	had := first.BytesCompleted()
	time.Sleep(100 * time.Millisecond)
	if n := second.BytesCompleted(); n != second.Size {
		t.Errorf("%d bytes are there of the second one", n)
	}
	p.touch(2)
	time.Sleep(50 * time.Millisecond)
	if n := first.BytesCompleted(); n != had {
		t.Errorf("%d bytes are there of the first one, after %d", n, had)
	}
	if s := p.Status(); strings.Contains(s, "fits") || strings.Contains(s, "full") || p.Trouble() != "" {
		t.Errorf("with all of it there: %s (trouble: %q)", s, p.Trouble())
	}
}

// Less than a small stretch isn't worth it.
func TestPlayingNeedsRoomForAStretch(t *testing.T) {
	d, p := openStretch(t, 60*mib, mib)
	d.size.Store(left + 3*mib - 1)
	const enough = ". With 7.0 MiB free it would play, deleting what was watched"
	if w, err := p.CheckRoom(p.Files); err != nil || w != "ep01.mkv doesn't fit in "+d.dir+": it takes 60.0 MiB, and there are 7.0 MiB free"+enough {
		t.Errorf("before playing: %q, %v", w, err)
	}
	if _, err := p.CheckRoom(p.Files[:1]); err == nil || !strings.HasSuffix(err.Error(), enough) {
		t.Errorf("before playing it alone: %v", err)
	}
	var full *transfer.NoRoomError
	if _, err := p.Files[0].Open(p.ctx); !errors.As(err, &full) || err.Error() != "ep01.mkv doesn't fit in "+d.dir+": it takes 60.0 MiB, and there are 7.0 MiB free"+enough {
		t.Fatalf("opened with %v", err)
	}
	p.play(1) // it is deleted for the first, which then fits
	r, err := p.Files[0].Open(p.ctx)
	if err == nil {
		t.Fatal("there is no room for it, whatever is deleted")
	}
	if !strings.HasSuffix(err.Error(), " free, plus 1.0 MiB of the other files"+enough) {
		t.Errorf("with something to delete: %v", err)
	}
	d.size.Store(left + 3*mib)
	if r, err = p.Files[0].Open(p.ctx); err != nil {
		t.Fatalf("with just enough room: %v", err)
	}
	p.next(r, 0, 0, 20*mib)
	_ = r.Close()
	d.size.Store(left + 6*mib)
	p.play(0) // it has most of what it takes itself

	p.Close()
	t.Cleanup(nyaa.NoHoles())
	d.size.Store(10 * mib)
	q := openPlayback(t, p.files, d.dir, nyaa.PlaybackOptions{MustFit: true})
	if _, err := q.Files[0].Open(q.ctx); err == nil || strings.Contains(err.Error(), "Com ") {
		t.Errorf("where a part of a file can't be deleted: %v", err)
	}
}
