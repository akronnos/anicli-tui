// Package traffic has transfers stand back while a player waits for data.
//
// Both share the network. A player first fills its buffer, and from then on
// reads only as fast as it plays, so most of the time transfers may have the
// rest. They are only in its way while it waits.
package traffic

import (
	"context"
	"math"
	"slices"
	"sync"
	"time"
)

const (
	lookEvery = 100 * time.Millisecond

	// Transfers go on once players had enough for this long: longer each time
	// that they had to stand back again soon.
	holdLeast, holdMost = 2 * time.Second, 32 * time.Second
	holdAgain           = 10 * time.Second

	// It may not help: players also wait for slow servers and swarms. So after
	// a while transfers go on, to see whether the players get less then. If
	// they don't, transfers rest from standing back. The same answer again and
	// again is trusted for longer.
	tryAfter  = 10 * time.Second
	tryLasts  = 4 * time.Second
	trustsNo  = 30 * time.Second
	trustsYes = time.Minute
	trustMore = 3 // times that these double

	// Transfers that stand back go on a little, or the other side would close
	// their connections: together, with this part of what the players get.
	littleOf                = 16
	littleLeast, littleMost = 64 << 10, 1 << 20
	piece                   = 256 << 10 // the most that one reads at a time then

	// Those that can only be stopped as a whole take turns.
	turnEvery, turnLasts = 8 * time.Second, time.Second
)

type phase int

const (
	free   phase = iota // no player waits
	back                // transfers stand back
	trying              // they don't, to see whether that made a difference
	rest                // they don't: it made none
)

// control decides when transfers stand back.
type control struct {
	mu     sync.Mutex
	now    func() time.Time
	off    bool
	forced *bool

	streams map[*Stream]struct{}
	at      time.Time // of the last look
	starves bool      // a player needs more
	rate    float64   // bytes a second that players get

	phase  phase
	until  time.Time     // when to try, or how long to try or rest
	wanted time.Time     // when a player lacked data last
	freed  time.Time     // when none did any more
	hold   time.Duration // how long they have to have enough
	before float64       // the rate while transfers stood back
	same   int           // how many times trying gave the same answer
	helps  bool          // which one
	last   time.Time     // when transfers stood back last
	owed   float64       // bytes that they had too many since
	line   []*int        // those that wait for their turn
}

var all = newControl(time.Now)

func newControl(now func() time.Time) *control {
	return &control{now: now, streams: make(map[*Stream]struct{}), hold: holdLeast}
}

// SetOff has transfers never stand back.
func SetOff(off bool) {
	all.mu.Lock()
	defer all.mu.Unlock()
	all.off = off
}

// Force has transfers stand back, or not, whatever players do (for tests).
func Force(back bool) (restore func()) {
	set := func(b *bool) {
		all.mu.Lock()
		defer all.mu.Unlock()
		all.forced, all.at, all.last, all.owed = b, time.Time{}, time.Time{}, 0
	}
	set(&back)
	return func() { set(nil) }
}

// StandingBack reports whether transfers have to stand back now.
func StandingBack() bool {
	all.mu.Lock()
	defer all.mu.Unlock()
	return all.look()
}

// Stood reports whether they did within the last d: what seems slow may be so
// because of that.
func Stood(d time.Duration) bool {
	all.mu.Lock()
	defer all.mu.Unlock()
	all.look()
	return !all.last.IsZero() && all.now().Sub(all.last) < d
}

// Little is how many bytes a second transfers may have together while they
// stand back.
func Little() float64 {
	all.mu.Lock()
	defer all.mu.Unlock()
	return all.little()
}

func (c *control) little() float64 {
	return min(max(c.rate/littleOf, littleLeast), littleMost)
}

// look brings the phase up to date, and reports whether transfers have to
// stand back. Callers hold c.mu.
func (c *control) look() bool {
	now := c.now()
	dt := now.Sub(c.at)
	if dt >= lookEvery {
		c.measure(now, dt)
		if c.next(now); c.forced != nil {
			c.phase = free
			if *c.forced {
				c.phase = back
			}
		}
		if c.phase == back {
			c.last = now
		}
	}
	return c.phase == back
}

func (c *control) measure(now time.Time, dt time.Duration) {
	came, lacks := 0.0, false
	c.starves = false
	for s := range c.streams {
		came += s.measure(now, dt)
		if !s.open && now.Sub(s.left) > lingers {
			delete(c.streams, s)
			continue
		}
		lacks = lacks || s.lacks
		c.starves = c.starves || s.starves(now)
	}
	if lacks {
		c.wanted = now
	}
	c.rate += (came/dt.Seconds() - c.rate) * part(dt, 2*time.Second)
	c.owed = max(0, c.owed-c.little()*dt.Seconds())
	c.at = now
}

// part is how much of an average over d what was measured for dt makes up.
func part(dt, d time.Duration) float64 { return 1 - math.Exp(-float64(dt)/float64(d)) }

func (c *control) next(now time.Time) {
	switch {
	case c.off, c.phase != free && now.Sub(c.wanted) > c.hold:
		c.phase, c.freed, c.same = free, now, 0
	case c.phase == free && c.starves:
		if now.Sub(c.freed) < holdAgain {
			c.hold = min(2*c.hold, holdMost)
		} else {
			c.hold = holdLeast
		}
		c.phase, c.until = back, now.Add(tryAfter)
	case now.Before(c.until), c.phase == free,
		c.phase == back && !c.starves && now.Sub(c.until) < c.hold: // they may have enough now
	case c.phase == back:
		c.phase, c.until, c.before = trying, now.Add(tryLasts), c.rate
	case c.phase == rest:
		c.phase, c.until = back, now.Add(tryAfter)
	case c.rate < 0.85*c.before:
		c.phase, c.until = back, now.Add(c.trust(true, trustsYes))
	default:
		c.phase, c.until = rest, now.Add(c.trust(false, trustsNo))
	}
}

// trust is how long to go by whether it helps that transfers stand back.
func (c *control) trust(helps bool, d time.Duration) time.Duration {
	if helps != c.helps {
		c.helps, c.same = helps, 0
	}
	d <<= min(c.same, trustMore)
	c.same++
	return d
}

type transferKey struct{}

// Transfer marks the context of a transfer: what it reads from the network
// stands back for players.
func Transfer(ctx context.Context) context.Context {
	return TransferWhile(ctx, func() bool { return true })
}

// TransferWhile marks the context of what is a transfer whenever is says so,
// like the sources of a merge, which are looked at before.
func TransferWhile(ctx context.Context, is func() bool) context.Context {
	return context.WithValue(ctx, transferKey{}, is)
}

// Like marks ctx as other is, now or later.
func Like(ctx, other context.Context) context.Context {
	if is, ok := other.Value(transferKey{}).(func() bool); ok {
		return TransferWhile(ctx, is)
	}
	return ctx
}

// IsTransfer reports whether ctx is that of one now.
func IsTransfer(ctx context.Context) bool {
	is, ok := ctx.Value(transferKey{}).(func() bool)
	return ok && is()
}

// MayTransfer reports whether ctx is that of one, now or later.
func MayTransfer(ctx context.Context) bool { return ctx.Value(transferKey{}) != nil }

// Wait returns when who has ctx may read from the network, and how much of n
// bytes; and what to call with how many came. Only transfers have to wait. It
// returns 0 if ctx ends meanwhile.
func Wait(ctx context.Context, n int) (may int, came func(n int)) {
	if !IsTransfer(ctx) {
		return n, func(int) {}
	}
	return all.turn(ctx, n)
}

func (c *control) turn(ctx context.Context, n int) (int, func(int)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.look() {
		return n, func(int) {}
	}
	c.line = append(c.line, &n)
	defer func() { c.line = slices.DeleteFunc(c.line, func(o *int) bool { return o == &n }) }()
	for c.look() {
		if c.owed <= 0 && c.line[0] == &n {
			n = min(n, piece)
			c.owed += float64(n) // one at a time
			return n, func(got int) {
				c.mu.Lock()
				defer c.mu.Unlock()
				c.owed += float64(max(0, got) - n)
			}
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-time.After(lookEvery / 2):
		}
		c.mu.Lock()
		if ctx.Err() != nil {
			return 0, func(int) {}
		}
	}
	return n, func(int) {}
}

// Turns are those of a transfer that can only be stopped as a whole.
type Turns struct{ stopped, went time.Time }

// Stop reports whether the transfer of ctx has to be stopped at the moment. It
// is to be called a few times a second.
func (t *Turns) Stop(ctx context.Context) bool {
	now := time.Now()
	switch {
	case !IsTransfer(ctx) || !StandingBack():
		*t = Turns{}
	case t.stopped.IsZero() && now.Sub(t.went) >= turnLasts:
		t.stopped = now
	case !t.stopped.IsZero() && now.Sub(t.stopped) >= turnEvery:
		t.stopped, t.went = time.Time{}, now
	}
	return !t.stopped.IsZero()
}
