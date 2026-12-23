package traffic

import (
	"context"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

const mib = 1 << 20

// road is a network that a player and transfers share, with a clock of its own.
type road struct {
	*control
	t    *testing.T
	time time.Time

	alone, shared float64 // bytes a second for the player: while transfers stand back, or not

	// The player.
	s      *Stream
	off    int64
	plays  float64 // bytes a second
	depth  float64 // of its buffer: seconds
	buffer float64
	dry    time.Duration // how long it had nothing to play
	chunk  int64         // it asks for this much at a time; 0: for all
}

func newRoad(t *testing.T, alone, shared, plays, depth float64) *road {
	r := &road{t: t, time: time.Unix(1e9, 0), alone: alone, shared: shared, plays: plays, depth: depth}
	r.control = newControl(func() time.Time { return r.time })
	r.s = r.play("episode", nil)
	return r
}

// goOn lets d pass, and returns for how much of it transfers stood back.
func (r *road) goOn(d time.Duration) float64 {
	r.t.Helper()
	const step = 50 * time.Millisecond
	back := 0
	for range d / step {
		r.mu.Lock()
		speed := r.shared
		if r.look() {
			speed = r.alone
			back++
		}
		r.mu.Unlock()
		wait := step
		if r.buffer >= r.depth && speed > r.plays { // it reads only as much as it plays
			speed, wait = r.plays, step/20
		}
		n := int(speed * step.Seconds())
		came := r.s.Wait(r.off)
		r.time = r.time.Add(wait)
		came(n)
		r.time = r.time.Add(step - wait)
		if r.off += int64(n); r.chunk > 0 && r.off%r.chunk < int64(n) {
			r.s.Close()
			r.s = r.play("episode", nil)
		}
		if r.plays == 0 {
			continue // paused
		}
		if r.buffer += speed/r.plays*step.Seconds() - step.Seconds(); r.buffer < 0 {
			r.buffer = 0
			r.dry += step
		}
	}
	return float64(back) / float64(d/step)
}

// jump has the player go on somewhere else.
func (r *road) jump(off int64) {
	r.s.Close()
	r.s = r.play("episode", nil)
	r.off, r.buffer = off, 0
}

func (r *road) wants(what string, got, least, most float64) {
	r.t.Helper()
	r.t.Logf("%s: %.1f%%", what, 100*got)
	if got < least || got > most {
		r.t.Errorf("%s: transfers stood back for %.0f%% of the time, not %.0f-%.0f%%", what, 100*got, 100*least, 100*most)
	}
}

// Transfers stand back until the player has filled its buffer, again after
// each jump. While it only plays, they don't.
func TestTransfersStandBackWhileAPlayerFills(t *testing.T) {
	for _, chunk := range []int64{0, mib} { // some ask for a file bit by bit
		r := newRoad(t, 20*mib, 5*mib, mib, 100) // 100 MiB: 5.3 s
		r.chunk = chunk
		r.wants("while it fills", r.goOn(5*time.Second), 0.8, 1)
		r.goOn(5 * time.Second)
		r.wants("while it plays", r.goOn(5*time.Minute), 0, 0.02)
		r.jump(500 * mib)
		r.wants("after a jump", r.goOn(5*time.Second), 0.7, 1)
		r.goOn(5 * time.Second)
		r.wants("while it plays there", r.goOn(5*time.Minute), 0, 0.02)
		if r.dry > 200*time.Millisecond {
			t.Errorf("it had nothing to play for %v", r.dry)
		}
	}
}

// If transfers leave a player less than it plays, it still always has
// something to play. One with a large buffer leaves transfers more: they get
// most of what it doesn't need.
func TestAPlayerThatNeedsMostOfTheNetwork(t *testing.T) {
	for _, c := range []struct{ depth, least, most float64 }{{100, 0.35, 0.55}, {4, 0.9, 1}} {
		r := newRoad(t, 10*mib, 4*mib, 6*mib, c.depth)
		r.goOn(5 * time.Minute)
		r.dry = 0
		r.wants("in the long run", r.goOn(20*time.Minute), c.least, c.most)
		r.plays, r.shared = 0, 10*mib // paused; the buffer stays full
		r.goOn(20 * time.Minute)
		r.plays, r.shared = 6*mib, 4*mib
		r.goOn(time.Minute)
		if r.dry > 0 {
			t.Errorf("with %.0f s in its buffer, it had nothing to play for %v", c.depth, r.dry)
		}
	}
}

// A slow network is the player's as long as it needs it. Now and then it is
// tried whether that helps: a player also waits for slow servers and swarms.
func TestItIsTriedWhetherStandingBackHelps(t *testing.T) {
	r := newRoad(t, mib, 0.6*mib, 2*mib, 100)
	r.wants("on a slow network", r.goOn(10*time.Minute), 0.94, 0.99)

	r = newRoad(t, mib, mib, 2*mib, 100)
	r.wants("with a slow server", r.goOn(10*time.Minute), 0.05, 0.12)
	r.alone, r.shared = 10*mib, 10*mib
	r.goOn(5 * time.Minute)
	r.jump(0)
	r.alone, r.shared = mib, 0.6*mib
	r.wants("on a network that is slow then", r.goOn(time.Minute), 0.9, 1)

	r = newRoad(t, mib, 0.6*mib, 2*mib, 100)
	r.goOn(20 * time.Minute) // the same answer again and again
	r.shared = mib           // now it is the server
	for i := 0; r.phase != rest; i++ {
		if r.goOn(time.Second); i > 900 {
			t.Fatal("it isn't tried any more")
		}
	}
	r.shared = 0.6 * mib
	r.goOn(trustsNo)
	r.wants("after another answer", r.goOn(time.Minute), 0.9, 1)

	r = newRoad(t, 0, 0, mib, 100)
	r.wants("when nothing comes at all", r.goOn(10*time.Minute), 0.05, 0.12)
}

// Who waits for a part of the time isn't in need. If transfers stand back for
// it, that ends.
func TestAPlayerThatWaitsALittle(t *testing.T) {
	r := newRoad(t, 20*mib, 20*mib, mib, 100)
	waits := func(d time.Duration, share float64) float64 {
		back := 0
		for range d / (100 * time.Millisecond) {
			r.mu.Lock()
			if r.look() {
				back++
			}
			r.mu.Unlock()
			came := r.s.Wait(r.off)
			r.time = r.time.Add(time.Duration(share * 1e8))
			came(100 << 10)
			r.off += 100 << 10
			r.time = r.time.Add(time.Duration((1 - share) * 1e8))
		}
		return float64(back) / float64(d/(100*time.Millisecond))
	}
	r.wants("from the start", waits(time.Minute, 0.4), 0, 0)
	r.wants("when it waits all of the time", waits(5*time.Second, 1), 0.7, 1)
	r.wants("when it waits less again", waits(10*time.Minute, 0.4), 0, 0.12)
}

func TestStandingBackCanBeSwitchedOff(t *testing.T) {
	r := newRoad(t, mib, mib, 2*mib, 10)
	r.wants("switched on", r.goOn(5*time.Second), 0.7, 1)
	r.control.off = true
	r.wants("switched off", r.goOn(time.Minute), 0, 0)
}

// What isn't read any more doesn't count.
func TestAPlayerThatWentAway(t *testing.T) {
	r := newRoad(t, mib, mib, 2*mib, 10)
	r.goOn(5 * time.Second)
	r.s.Close()
	for range 300 {
		r.time = r.time.Add(50 * time.Millisecond)
		r.mu.Lock()
		r.look()
		r.mu.Unlock()
	}
	if r.phase != free || len(r.streams) != 0 {
		t.Errorf("phase %v with %d streams", r.phase, len(r.streams))
	}
}

// Transfers that stand back have a small share, and each its turn.
func TestTransfersThatStandBackGoOnALittle(t *testing.T) {
	defer Force(true)()
	ctx, stop := context.WithCancel(Transfer(t.Context()))
	got := make([]int, 5)
	var wg sync.WaitGroup
	for i := range got {
		wg.Go(func() {
			for {
				n, came := Wait(ctx, mib)
				if n == 0 {
					return
				}
				if n > piece {
					t.Errorf("one may read %d bytes", n)
				}
				came(10 << 10) // often less comes
				got[i] += 10 << 10
			}
		})
	}
	if n, _ := Wait(t.Context(), mib); n != mib { // a player
		t.Errorf("what isn't a transfer may read %d bytes", n)
	}
	time.Sleep(1500 * time.Millisecond)
	stop()
	wg.Wait()
	sum := 0
	for i, n := range got {
		if sum += n; n == 0 {
			t.Errorf("transfer %d had no turn: %v", i, got)
		}
	}
	if sum > 200<<10 {
		t.Errorf("%d bytes came in 1.5 s", sum)
	}

	ctx, stop = context.WithTimeout(Transfer(t.Context()), 10*time.Second)
	defer stop()
	_, came := Wait(ctx, mib)
	came(100 * mib) // this has to be made up for
	done := make(chan int)
	go func() {
		n, _ := Wait(ctx, mib)
		done <- n
	}()
	select {
	case <-done:
		t.Error("the next one didn't wait")
	case <-time.After(300 * time.Millisecond):
	}
	defer Force(false)()
	if n := <-done; n != mib {
		t.Errorf("when they don't stand back any more, one may read %d bytes", n)
	}
}

func TestTurns(t *testing.T) {
	var turns Turns
	stops := func() bool { return turns.Stop(Transfer(t.Context())) }
	if stops() {
		t.Error("stopped although nobody stands back")
	}
	defer Force(true)()
	if turns.Stop(t.Context()) {
		t.Error("what isn't a transfer has to stop")
	}
	if !stops() || !stops() {
		t.Error("not stopped")
	}
	turns.stopped = turns.stopped.Add(-turnEvery)
	if stops() || stops() {
		t.Error("it has no turn")
	}
	turns.went = turns.went.Add(-turnLasts)
	if !stops() {
		t.Error("its turn doesn't end")
	}
	if !Stood(time.Second) {
		t.Error("they stood back just now")
	}
	defer Force(false)()
	if stops() || Stood(time.Second) {
		t.Error("stopped although nobody stands back any more")
	}
}

type wrapped struct{ net.Conn }

func (w wrapped) NetConn() net.Conn { return w.Conn }

// What a player has no room for isn't held up by the network.
func TestAConnectionThatIsHeldUp(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	player, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer player.Close()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, _, ok := tcpTimes(c); !ok {
		t.Skip("this system doesn't tell")
	}
	if _, _, ok := tcpTimes(wrapped{c}); !ok {
		t.Error("not known when it is wrapped")
	}
	s := newControl(time.Now).play(nil, wrapped{c})
	go func() { _, _ = c.Write(make([]byte, 50*mib)) }()
	time.Sleep(300 * time.Millisecond) // the player's side fills up
	s.heldUp(time.Second)
	time.Sleep(300 * time.Millisecond)
	if p := s.heldUp(300 * time.Millisecond); p > 0.1 {
		t.Errorf("a player with a full buffer: held up for %.2f of the time", p)
	}
	if busy, full, _ := tcpTimes(c); busy < 300*time.Millisecond || full < 300*time.Millisecond {
		t.Errorf("busy for %v, without room for %v", busy, full)
	}
	go func() { _, _ = io.Copy(io.Discard, player) }()
	s.Close()
	if len(s.c.streams) != 0 || s.heldUp(time.Second) != 0 {
		t.Error("it still counts after the end")
	}
}
