package nyaa_test

import (
	"bytes"
	"fmt"
	"io"
	"math/rand"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"anicli-tui/internal/nyaa"
)

// readAt reads n bytes at at of a file that begins at off in the torrent.
func readAt(t *testing.T, r io.ReadSeeker, off, at, n int64) {
	t.Helper()
	got, want := make([]byte, n), make([]byte, n)
	if _, err := r.Seek(at, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if k, err := io.ReadFull(r, got); err != nil {
		t.Fatalf("read %d of %d bytes at %d: %v", k, n, at, err)
	}
	if farData(want, off+at); !bytes.Equal(got, want) {
		t.Fatalf("what is read at %d isn't what is there", at)
	}
}

func openFile(t *testing.T, pb *nyaa.Playback, i int) io.ReadSeekCloser {
	t.Helper()
	r, err := pb.Files[i].Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for start := time.Now(); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Since(start) > 20*time.Second {
			t.Fatal("not after 20 s: " + what)
		}
	}
}

// busy waits until each peer has at least n things to send.
func (s *farSwarm) busy(t *testing.T, n int) {
	t.Helper()
	until(t, fmt.Sprintf("every peer has %d things to send", n), func() bool {
		ok := true
		s.each(func(_ int, p *farPeer) { ok = ok && p.waiting >= n })
		return ok
	})
}

// A player that goes elsewhere doesn't wait for what the peers were asked for
// before, nor for what comes before it in its piece. That holds for every peer,
// also when it goes back to a place, and while it keeps the place open that it
// comes from.
func TestAJumpComesFirst(t *testing.T) {
	const pause = 300 * time.Millisecond // until all of the file is asked for again
	t.Cleanup(nyaa.Jumps(pause))
	for _, tt := range []struct {
		name        string
		piece, into int64 // of a piece
		keepOpen    bool
	}{
		{"small pieces", mib / 4, 0, false},
		{"small pieces, the old place stays open", mib / 4, 0, true},
		{"into a large piece", 16 * mib, 12 * mib, false},
		{"into a large piece, the old place stays open", 16 * mib, 5 * mib, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newFarSwarm(t, tt.piece, []int64{320 * mib}, farPeers(6, mib, 20*time.Millisecond, 60*time.Millisecond)...)
			pb := playFar(t, nyaa.PlaybackOptions{}, s)
			r := openFile(t, pb, 0)
			readAt(t, r, 0, 0, 5*mib)
			for _, to := range []int64{208*mib + tt.into, 96*mib + tt.into, 160*mib + tt.into, 48*mib + tt.into} {
				s.busy(t, 40)
				if !tt.keepOpen {
					r.Close()
				}
				before := make([]int, len(s.peers))
				s.each(func(i int, p *farPeer) { before[i], p.cancels = len(p.asked), 0 })
				came, begun := pb.Fetched(), time.Now()
				r = openFile(t, pb, 0)
				readAt(t, r, 0, to, mib)
				// What was on its way, what was read, and as much on its way again.
				if n := pb.Fetched() - came; n > 5*mib {
					t.Errorf("%.1f MiB came until the player had one at %d", float64(n)/mib, to/mib)
				}
				s.each(func(i int, p *farPeer) {
					if p.cancels == 0 {
						t.Errorf("nothing was taken back from peer %d", i)
					}
					for _, a := range p.asked[before[i]:] {
						if soon := !a.back && a.when.Sub(begun) < pause; soon && (a.at < to-to%(16<<10) || a.at >= to+32*mib) {
							t.Errorf("peer %d was asked for what is at %.2f, not at %d", i, float64(a.at)/mib, to/mib)
							break
						}
					}
				})
				readAt(t, r, 0, to+mib, 2*mib)
			}
			r.Close()
		})
	}
}

// A peer that is asked for much of what comes next at once takes long to send
// it. After a jump all begin with little, also those that had little to do, as
// some have soon after the start.
func TestAfterAJumpPeersBeginWithLittle(t *testing.T) {
	t.Cleanup(nyaa.Jumps(300 * time.Millisecond))
	const (
		sessions = 4
		delay    = 20 * time.Millisecond
		pause    = 15 * time.Millisecond // in which the client sees to all of them, before it wants anything
	)
	much, jumps := 0, 0 // after which one of them was asked for more than one thing
	for range sessions {
		s := newFarSwarm(t, mib, []int64{320 * mib}, farPeers(40, mib/8, delay, 60*time.Millisecond)...)
		pb := playFar(t, nyaa.PlaybackOptions{}, s)
		r := openFile(t, pb, 0)
		readAt(t, r, 0, 0, mib)
		for _, to := range []int64{20 * mib, 300 * mib} {
			time.Sleep(200 * time.Millisecond)
			before := make([]int, len(s.peers))
			s.each(func(i int, p *farPeer) { before[i] = len(p.asked) })
			begun := time.Now()
			readAt(t, r, 0, to, 100<<10)
			most := 0
			s.each(func(i int, p *farPeer) {
				var first time.Time
				n := 0
				for _, a := range p.asked[before[i]:] {
					if a.at < to || a.at >= to+20*mib {
						continue
					}
					if n == 0 {
						first = a.when
						if d := first.Sub(begun); d < delay+pause {
							t.Errorf("peer %d was asked for something %s after the jump to %d, before the client had seen to all", i, d, to/mib)
						}
					}
					if a.when.Sub(first) < 15*time.Millisecond { // before anything came
						n++
					}
				}
				most = max(most, n)
			})
			if jumps++; most > 1 {
				much++
			}
		}
		r.Close()
		pb.Close()
	}
	if much > 2 { // on a busy computer, the client may see to them late
		t.Errorf("after %d of %d jumps a peer was asked for much at once", much, jumps)
	}
}

// Who only looked something up goes on where the file was played. That is a
// jump too, for what the peers were asked for meanwhile.
func TestComingBackIsAJump(t *testing.T) {
	t.Cleanup(nyaa.Jumps(200 * time.Millisecond))
	s := newFarSwarm(t, mib, []int64{320 * mib}, farPeers(3, mib, 5*time.Millisecond, 20*time.Millisecond)...)
	pb := playFar(t, nyaa.PlaybackOptions{}, s)
	r := openFile(t, pb, 0)
	defer r.Close()
	readAt(t, r, 0, 0, 5*mib)
	s.busy(t, 40)
	n := pb.Taken()
	readAt(t, r, 0, 300*mib, 100<<10)
	if now := pb.Taken(); now != n+1 {
		t.Fatalf("something was taken back %d times to look something up", now-n)
	}
	s.busy(t, 40)
	readAt(t, r, 0, 5*mib, mib)
	if now := pb.Taken(); now != n+2 {
		t.Errorf("something was taken back %d times to go on", now-n-1)
	}
}

// Until a player that opened a file says where it reads, nothing is asked for,
// as that would come first.
func TestOpeningAFileAsksForNothing(t *testing.T) {
	s := newFarSwarm(t, mib, []int64{100 * mib}, farPeers(3, mib, 5*time.Millisecond, 20*time.Millisecond)...)
	pb := playFar(t, nyaa.PlaybackOptions{}, s)
	r := openFile(t, pb, 0)
	defer r.Close()
	time.Sleep(50 * time.Millisecond)
	if slices.Contains(pb.Files[0].Wanted(), true) {
		t.Error("something is asked for before anything is read")
	}
	readAt(t, r, 0, 70*mib, 1000)
	s.each(func(i int, p *farPeer) {
		if len(p.asked) > 0 && p.asked[0].at < 70*mib {
			t.Errorf("peer %d was first asked for what is at %d", i, p.asked[0].at/mib)
		}
	})
}

// Some players open the next episode before they close the last one. By then
// the next one is on its way, and stays so.
func TestClosingTheLastEpisodeLater(t *testing.T) {
	t.Cleanup(nyaa.Jumps(100 * time.Millisecond))
	s := newFarSwarm(t, mib, []int64{60 * mib, 60 * mib}, farPeers(3, mib, 5*time.Millisecond, 20*time.Millisecond)...)
	pb := playFar(t, nyaa.PlaybackOptions{}, s)
	last, next := openFile(t, pb, 0), openFile(t, pb, 1)
	defer next.Close()
	readAt(t, last, 0, 0, mib)
	readAt(t, next, 60*mib, 0, mib)
	s.busy(t, 40)
	time.Sleep(100 * time.Millisecond) // something may be taken back again
	n := pb.Taken()
	last.Close()
	readAt(t, next, 60*mib, mib, mib)
	if now := pb.Taken(); now != n {
		t.Error("what is on its way of the next episode was taken back")
	}
}

// After a jump the peers are asked for little besides what comes next, and then
// for more and more: first what follows, then the same where the player comes
// from, which may only look something up.
func TestTheRestIsAskedForBitByBit(t *testing.T) {
	const (
		was, next, to, end = 30, 35, 60, 80 // pieces of 1 MiB
		all                = 5 * time.Second
	)
	t.Cleanup(nyaa.Jumps(all))
	s := newFarSwarm(t, mib, []int64{end * mib}, farPeers(2, 2*mib, 5*time.Millisecond, 20*time.Millisecond)...)
	pb := playFar(t, nyaa.PlaybackOptions{}, s)
	f := pb.Files[0]
	r := openFile(t, pb, 0)
	defer r.Close()
	readAt(t, r, 0, was*mib, (next-was)*mib) // it plays there
	until(t, "all of it is asked for", func() bool { return !slices.Contains(f.Wanted(), false) })

	begun := time.Now()
	readAt(t, r, 0, to*mib, 1000)
	there := 0
	for i := range int64(end) {
		if f.Has(i*mib, (i+1)*mib) {
			there++
		}
	}
	var wanted [end]bool // since then
	lacks := func(from, to int) bool { return slices.Contains(wanted[from:to], false) }
	for looks := 0; lacks(0, end); looks++ {
		had := wanted
		n := 0
		for i, w := range f.Wanted() {
			wanted[i] = wanted[i] || w
			if wanted[i] {
				n++
			}
		}
		took := time.Since(begun)
		if most := there + 17 + 2*(2+int(took/(50*time.Millisecond))); n > most { // 16 MiB ahead, and 2 more each time
			t.Fatalf("%d pieces were asked for within %s, not %d", n, took, most)
		}
		if looks == 0 && lacks(to, to+16) {
			t.Fatal("the 16 MiB that come next weren't asked for at once")
		}
		for i := range to {
			if looks == 0 || had[i] || !wanted[i] {
				continue
			}
			if lacks(to, end) {
				t.Fatalf("piece %d was asked for before all that follows", i)
			}
			if i < was && lacks(next, to) {
				t.Fatalf("piece %d was asked for before those where the player was", i)
			}
		}
		if took >= all {
			t.Fatal("nothing more was asked for until all was")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// An episode of a season begins in the middle of a piece, and so does what is
// looked up at its end. Nobody waits for the rest of those pieces, also when
// the file is only looked into.
func TestAnEpisodeStartsInTheMiddleOfAPiece(t *testing.T) {
	for name, opts := range map[string]nyaa.PlaybackOptions{
		"played": {}, "browsed": {Browsed: true}, "only its headers": {HeadersOnly: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newFarSwarm(t, 16*mib, []int64{44 * mib, 46 * mib}, farPeers(2, 2*mib, 5*time.Millisecond, 20*time.Millisecond)...)
			pb := playFar(t, opts, s)
			for _, at := range []int64{0, 45 * mib} { // 12 MiB into one piece, and 9 into another
				came := pb.Fetched()
				r := openFile(t, pb, 1)
				readAt(t, r, 44*mib, at, 100<<10)
				if n := pb.Fetched() - came; n > 3*mib {
					t.Errorf("%.1f MiB came until the player had what is at %d", float64(n)/mib, at/mib)
				}
				if there, n := pb.Files[1].BytesCompleted(), pb.Fetched(); there > n {
					t.Errorf("%.1f MiB count as there, and %.1f came", float64(there)/mib, float64(n)/mib)
				}
				r.Close()
			}
			if n := pb.Taken(); opts.HeadersOnly && n > 0 { // others are read at the same time
				t.Errorf("something was taken back %d times for headers", n)
			}
		})
	}
}

// What peers were asked for of an episode that the player left doesn't take the
// line from the next one, which others have.
func TestWhatWasLeftIsTakenBack(t *testing.T) {
	first := newFarSwarm(t, mib, []int64{100 * mib}, farPeers(3, mib, 5*time.Millisecond, 20*time.Millisecond)...)
	other := newFarSwarm(t, mib, []int64{90 * mib}, farPeers(1, mib, 5*time.Millisecond, 20*time.Millisecond)...)
	pb := playFar(t, nyaa.PlaybackOptions{}, first, other)
	r := openFile(t, pb, 0)
	readAt(t, r, 0, 0, 100<<10)
	first.busy(t, 60) // each for a second
	r.Close()
	r = openFile(t, pb, 1)
	defer r.Close()
	begun := time.Now()
	until(t, "nobody sends anything of the first one", func() bool {
		n := 0
		first.each(func(_ int, p *farPeer) { n += p.waiting })
		return n == 0
	})
	if d := time.Since(begun); d > 500*time.Millisecond {
		t.Errorf("the first one went on coming for %s", d)
	}
	readAt(t, r, 0, 0, 100<<10)
}

// Peers with a lot on its way confirm late that something was taken back. They
// are asked for other things all the same, though nothing else tells the client
// that they have nothing to do.
func TestPeersThatConfirmLateAreAskedAgain(t *testing.T) {
	t.Cleanup(nyaa.Jumps(100 * time.Millisecond))
	t.Cleanup(nyaa.KeepAskingEvery(50 * time.Millisecond))
	late := &farPeer{rate: mib, delay: 5 * time.Millisecond, ahead: 800 * time.Millisecond}
	s := newFarSwarm(t, mib, []int64{300 * mib}, append(farPeers(1, 2*mib, 5*time.Millisecond, 20*time.Millisecond), late)...)
	pb := playFar(t, nyaa.PlaybackOptions{}, s)
	r := openFile(t, pb, 0)
	defer r.Close()
	readAt(t, r, 0, 0, mib)
	s.busy(t, 100)
	readAt(t, r, 0, 200*mib, mib)
	is := func(what func() bool) func() bool {
		return func() bool {
			late.mu.Lock()
			defer late.mu.Unlock()
			return what()
		}
	}
	until(t, "something was taken back", is(func() bool { return late.cancels > 0 }))
	n := 0
	is(func() bool { n = len(late.asked); return true })()
	until(t, "the one who confirmed late is asked again", is(func() bool { return len(late.asked) > n+20 }))
}

// Some players ask for a file bit by bit, each time with a new request, or read
// its blocks out of order. What comes before them in a piece stays skipped
// while they go on, and nothing is asked for in vain.
func TestReadingBitByBit(t *testing.T) {
	t.Cleanup(nyaa.Jumps(500 * time.Millisecond))
	const block = mib / 4
	for name, blocks := range map[string][]int64{ // in the order in which they are read
		"new requests": {0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}, "out of order": {1, 0, 3, 2, 5, 4, 8, 7, 6, 11, 10, 9},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newFarSwarm(t, 16*mib, []int64{320 * mib}, farPeers(4, 2*mib, 20*time.Millisecond, 40*time.Millisecond)...)
			pb := playFar(t, nyaa.PlaybackOptions{}, s)
			r := openFile(t, pb, 0)
			readAt(t, r, 0, 0, mib)
			for _, to := range []int64{172 * mib, 108 * mib} {
				s.busy(t, 40)
				came, wasted, begun := pb.Fetched(), pb.Wasted(), time.Now()
				for _, i := range blocks {
					if name == "new requests" {
						r.Close()
						time.Sleep(20 * time.Millisecond) // the player's network
						r = openFile(t, pb, 0)
					}
					readAt(t, r, 0, to+i*block, block)
				}
				t.Logf("%.1f MiB came in %s, %d chunks in vain", float64(pb.Fetched()-came)/mib, time.Since(begun), pb.Wasted()-wasted)
				if n := pb.Fetched() - came; n > 10*mib {
					t.Errorf("%.1f MiB came until the player had 3 at %d", float64(n)/mib, to/mib)
				}
				if n := pb.Wasted() - wasted; n > 20 {
					t.Errorf("%d chunks came in vain", n)
				}
			}
			r.Close()
		})
	}
}

// Others ask for a little only when they have played nearly all they had. By
// then what was skipped is asked for, but it still has to wait for them.
func TestReadingBitByBitWithPauses(t *testing.T) {
	t.Cleanup(nyaa.SkipFrom(32, 50*time.Millisecond))
	t.Cleanup(nyaa.KeepAskingEvery(20 * time.Millisecond))
	s := newFarSwarm(t, 16*mib, []int64{160 * mib}, farPeers(2, mib/2, 10*time.Millisecond, 40*time.Millisecond)...)
	pb := playFar(t, nyaa.PlaybackOptions{}, s)
	for i := range int64(4) {
		came := pb.Fetched()
		r := openFile(t, pb, 0)
		readAt(t, r, 0, 60*mib+i*mib/4, mib/4) // 12 MiB into a piece
		r.Close()
		if n := pb.Fetched() - came; n > 5*mib/4 {
			t.Errorf("%.1f MiB came until the player had %d KiB", float64(n)/mib, 256)
		}
		until(t, "nothing is skipped any more", func() bool { return pb.Skipped() == 0 })
		time.Sleep(100 * time.Millisecond)
	}
}

// A new version of the client may not have the note any more in which what comes
// before a player is skipped. Then it comes, and the rest works as before.
func TestJumpsWithoutTheClientsNote(t *testing.T) {
	t.Cleanup(nyaa.NoNote())
	s := newFarSwarm(t, 4*mib, []int64{80 * mib}, farPeers(2, 8*mib, 5*time.Millisecond, 20*time.Millisecond)...)
	pb := playFar(t, nyaa.PlaybackOptions{}, s)
	r := openFile(t, pb, 0)
	defer r.Close()
	for _, at := range []int64{3 * mib, 43 * mib, 27 * mib} { // each 3 MiB into its piece
		came := pb.Fetched()
		readAt(t, r, 0, at, mib/2)
		if n := pb.Fetched() - came; n < 2*mib {
			t.Errorf("only %.1f MiB came until the player had what is at %d", float64(n)/mib, at/mib)
		}
	}
	if n := pb.Skipped(); n > 0 {
		t.Errorf("%d chunks are skipped", n)
	}
}

// Who jumps to what is there doesn't need the peers, and they go on with what
// they were asked for. Nor are they told to stop time and again.
func TestJumpsThatTakeNothingBack(t *testing.T) {
	s := newFarSwarm(t, mib, []int64{100 * mib}, farPeers(2, 20*mib, 2*time.Millisecond, 20*time.Millisecond)...)
	pb := playFar(t, nyaa.PlaybackOptions{}, s)
	r := openFile(t, pb, 0)
	defer r.Close()
	readAt(t, r, 0, 0, 40*mib)
	n := pb.Taken()
	if n > 0 {
		t.Error("something was taken back before anything came")
	}
	for _, at := range []int64{20*mib + 700<<10, 2*mib + 600<<10, 11 * mib} {
		readAt(t, r, 0, at, 100<<10)
		if n := pb.Skipped(); n > 0 {
			t.Errorf("%d chunks of what is there are skipped", n)
		}
	}
	if now := pb.Taken(); now != n {
		t.Errorf("jumping to what is there took something back %d times", now-n)
	}
	for _, at := range []int64{80 * mib, 65 * mib, 95 * mib} { // each within a moment
		readAt(t, r, 0, at, 1000)
	}
	if now := pb.Taken(); now != n+1 {
		t.Errorf("three jumps within a second took something back %d times", now-n)
	}
}

// What came of a piece is deleted with the rest, also while more of it comes,
// and it can come again.
func TestDeletingWhatCameInPart(t *testing.T) {
	t.Cleanup(nyaa.LookAtTheDiskEvery(20 * time.Millisecond))
	d := newSmallDisk(t, 1<<40)
	s := newFarSwarm(t, 2*mib, []int64{20*mib + 5}, farPeers(3, 4*mib, 2*time.Millisecond, 20*time.Millisecond)...)
	pb := playFar(t, nyaa.PlaybackOptions{TempDir: d.dir}, s)
	f := pb.Files[0]
	parts := 0
	for at := int64(0); at < 20*mib; at += 1300 << 10 {
		r := openFile(t, pb, 0)
		readAt(t, r, 0, at, 300<<10)
		r.Close()
		parts += f.Parts()
		f.Discard()
		until(t, "nothing is there any more", func() bool { return f.BytesCompleted() == 0 && f.Parts() == 0 && d.taken("ep01") < 64<<10 })
	}
	if parts < 10 {
		t.Errorf("only %d pieces were there in part", parts)
	}
	r := openFile(t, pb, 0)
	defer r.Close()
	readAt(t, r, 0, 0, 20*mib+5)
	if n := pb.Failed(); n > 0 {
		t.Errorf("%d pieces failed their check", n)
	}
}

// Readers go wherever they like, several at a time, in episodes that share
// pieces. All get what is there, no piece fails its check because a part of it
// was skipped, and in the end nothing is missing.
func TestReadingAnywhere(t *testing.T) {
	for _, tt := range []struct {
		name    string
		opts    nyaa.PlaybackOptions
		readers int
		disk    int64
	}{
		{"all fits", nyaa.PlaybackOptions{}, 4, 0},
		{"browsed", nyaa.PlaybackOptions{Browsed: true}, 4, 0},
		{"only headers", nyaa.PlaybackOptions{HeadersOnly: true}, 4, 0},
		{"on a small disk", nyaa.PlaybackOptions{}, 2, left + 12*mib},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Cleanup(nyaa.Jumps(20 * time.Millisecond))
			t.Cleanup(nyaa.SkipFrom(1, 10*time.Millisecond))
			t.Cleanup(nyaa.KeepAskingEvery(50 * time.Millisecond))
			if tt.disk > 0 {
				t.Cleanup(nyaa.LookAtTheDiskEvery(5 * time.Millisecond))
				t.Cleanup(nyaa.LeaveFree(left))
				t.Cleanup(nyaa.Stretch(2*mib, mib, mib, 256<<10))
				tt.opts.TempDir = newSmallDisk(t, tt.disk).dir
			}
			files := []int64{9*mib + 12345, 5*mib + 1, 7*mib + 77777}
			s := newFarSwarm(t, mib, files, farPeers(3, 8*mib, time.Millisecond, 5*time.Millisecond)...)
			pb := playFar(t, tt.opts, s)
			var all sync.WaitGroup
			for seed := range tt.readers {
				all.Go(func() { readAnywhere(t, pb, files, rand.New(rand.NewSource(int64(seed)))) })
			}
			all.Wait()
			if tt.name == "all fits" {
				if pb.Taken() == 0 {
					t.Error("nothing was ever taken back")
				}
				for i := range files {
					r := openFile(t, pb, i)
					until(t, fmt.Sprintf("episode %d is there", i+1), func() bool { return pb.Files[i].Has(0, files[i]) })
					r.Close()
				}
			}
			if n := pb.Failed(); n > 0 {
				t.Errorf("%d pieces failed their check", n)
			}
			time.Sleep(20 * time.Millisecond) // it is over for all of them
			r := openFile(t, pb, 0)
			defer r.Close()
			readAt(t, r, 0, 0, 1)
			if n := pb.Skipped(); n > 0 {
				t.Errorf("%d chunks are skipped still", n)
			}
		})
	}
}

func readAnywhere(t *testing.T, pb *nyaa.Playback, files []int64, rnd *rand.Rand) {
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end) && !t.Failed(); {
		i, off := rnd.Intn(len(files)), int64(0)
		for _, n := range files[:i] {
			off += n
		}
		r, err := pb.Files[i].Open(t.Context())
		if err != nil {
			t.Error(err)
			return
		}
		for range 1 + rnd.Intn(4) {
			at := rnd.Int63n(files[i])
			b := make([]byte, min(files[i]-at, 1+rnd.Int63n(300<<10)))
			want := make([]byte, len(b))
			farData(want, off+at)
			if _, err := r.Seek(at, io.SeekStart); err != nil {
				t.Error(err)
			}
			if n, err := io.ReadFull(r, b); err != nil || !bytes.Equal(b, want) {
				t.Errorf("episode %d at %d: read %d of %d bytes, right: %v, error: %v", i+1, at, n, len(b), bytes.Equal(b[:n], want[:n]), err)
			}
		}
		r.Close()
	}
}

// A seed whose copy is damaged sends what isn't in the file. Only the check of a
// whole piece tells, which a player doesn't wait for. Who asks for what was
// checked never gets it, nor an error, wherever it reads.
func TestADamagedSeed(t *testing.T) {
	files := []int64{3*mib + 12345, 20*mib + 4321, 20 * mib}
	for _, whole := range []bool{false, true} {
		t.Run(fmt.Sprintf("whole files %v", whole), func(t *testing.T) {
			peers := farPeers(3, 20*mib, time.Millisecond, 20*time.Millisecond)
			peers[1].holes = true
			s := newFarSwarm(t, mib, files, peers...)
			pb := playFar(t, nyaa.PlaybackOptions{Checked: true, Whole: func() bool { return whole }}, s)
			var wg sync.WaitGroup
			for i := 1; i < len(files); i++ {
				off := files[0]
				if i == 2 {
					off += files[1]
				}
				wg.Go(func() {
					r := openFile(t, pb, i)
					defer r.Close()
					for _, at := range []int64{0, files[i] - 300<<10, 9*mib + 4567, 14*mib + 900<<10 - off%mib, 1000} { // one late in its piece
						b, want := make([]byte, 300<<10), make([]byte, 300<<10)
						farData(want, off+at)
						if _, err := r.Seek(at, io.SeekStart); err != nil {
							t.Error(err)
						}
						n, err := r.Read(b[:1])
						if k := pb.Skipped(); k > 0 {
							t.Errorf("file %d at %d: %d chunks are skipped, of a piece that can't be checked then", i+1, at, k)
						}
						if err == nil {
							n, err = io.ReadFull(r, b[1:])
							n++
						}
						if err != nil || !bytes.Equal(b, want) {
							t.Errorf("file %d at %d: read %d bytes, right: %v, error: %v", i+1, at, n, bytes.Equal(b[:n], want[:n]), err)
						}
					}
				})
			}
			wg.Wait()
			if pb.Failed() == 0 {
				t.Error("nothing damaged came: that tells nothing")
			}
		})
	}
}

// Files that are looked at before they are read whole, several at once, get what
// is read and a little ahead. Once they are to be read whole, all of it comes, also
// of the one that was looked at last.
func TestOnlyWhatIsLookedAtComes(t *testing.T) {
	const size, read, ahead = 40 * mib, 3 * mib, 5 * mib // with the rest of a piece
	t.Cleanup(nyaa.Jumps(100 * time.Millisecond))
	t.Cleanup(nyaa.Browse(2*mib, time.Minute)) // much is read in one go, like fonts
	s := newFarSwarm(t, mib, []int64{size, size, size}, farPeers(3, 40*mib, time.Millisecond, 20*time.Millisecond)...)
	var whole atomic.Bool
	pb := playFar(t, nyaa.PlaybackOptions{Whole: whole.Load}, s)
	var wg sync.WaitGroup
	for i := range pb.Files {
		wg.Go(func() {
			r := openFile(t, pb, i)
			defer r.Close()
			readAt(t, r, int64(i)*size, size-1000, 1000) // the index
			readAt(t, r, int64(i)*size, 0, read)
		})
	}
	wg.Wait()
	time.Sleep(500 * time.Millisecond)
	if n := pb.Taken(); n != 0 {
		t.Errorf("what others wait for was taken back %d times", n)
	}
	more := make(map[int64]bool)
	s.each(func(_ int, p *farPeer) {
		for _, a := range p.asked {
			if at := a.at % size; at >= read+ahead && at < size-mib {
				more[a.at/mib] = true
			}
		}
	})
	if len(more) > 0 {
		t.Fatalf("%d MiB more were asked for", len(more))
	}

	// It goes on about where the last one ended, which is no jump.
	whole.Store(true)
	last := slices.IndexFunc(pb.Files, func(f *nyaa.PlaybackFile) bool { return f.Current() })
	r := openFile(t, pb, last)
	defer r.Close()
	readAt(t, r, int64(last)*size, 0, 1000)
	until(t, "all of the file is there", func() bool { return pb.Files[last].BytesCompleted() == size })
}
