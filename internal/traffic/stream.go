package traffic

import (
	"context"
	"net"
	"time"
)

const (
	// A player waits for more than hungry of the time when it gets less than
	// it could use, and for less than sated once its buffer is full.
	hungry, sated = 0.5, 0.2

	// It may use up this part of its buffer before it gets more, but never
	// wait for longer than that.
	bufferPart = 3
	mostWait   = 30 * time.Second
	knownAfter = 3 * time.Second // that it had enough

	goesOn  = 8 << 20          // who reads this near to where it was goes on
	lingers = 10 * time.Second // between two requests
)

// Stream is what a player reads of a file, in one request or in several.
type Stream struct {
	c    *control
	key  any
	conn net.Conn  // that it gets its data through, or nil
	open bool      // a request is being answered
	left time.Time // when the last one ended

	pos     int64         // what it reads next
	waiting int           // reads that wait for data
	since   time.Time     // when the first of these began
	waited  time.Duration // how long there was one, until since
	came    int64         // bytes

	// Until the last look.
	was        time.Duration
	had        int64
	busy, full time.Duration // of conn
	share      float64       // how much of the time it waits
	lacks      bool          // it gets less than it could use
	changed    time.Time     // when it began to, or to have enough

	// Its player's buffer, which is empty when it begins somewhere.
	begun time.Time
	first int64         // bytes until it had enough for the first time
	took  time.Duration // how long that was; 0: it hasn't had enough yet
	calm  time.Duration // how long it had enough since
	takes float64       // bytes a second that it read then
	needs float64       // the most of that
}

type connKey struct{}

// ConnContext is for an http.Server that players get their data from.
func ConnContext(ctx context.Context, c net.Conn) context.Context {
	return context.WithValue(ctx, connKey{}, c)
}

// Conn returns the connection of a request to such a server, or nil.
func Conn(ctx context.Context) net.Conn {
	c, _ := ctx.Value(connKey{}).(net.Conn)
	return c
}

// Play is called when a player begins to read something, which it gets through
// conn if that is known. It has to be closed. Requests with the same key are
// those of one player for one file, unless it is nil.
func Play(key any, conn net.Conn) *Stream { return all.play(key, conn) }

func (c *control) play(key any, conn net.Conn) *Stream {
	c.mu.Lock()
	defer c.mu.Unlock()
	var s *Stream
	for o := range c.streams {
		if key != nil && o.key == key && !o.open {
			s = o
		}
	}
	if s == nil {
		s = &Stream{c: c, key: key, pos: -1}
		s.begin()
		c.streams[s] = struct{}{}
	}
	s.open, s.conn = true, conn
	s.busy, s.full, _ = tcpTimes(conn)
	return s
}

func (s *Stream) Close() {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	s.open, s.conn, s.left = false, nil, s.c.now()
	if s.key == nil {
		delete(s.c.streams, s)
	}
}

func (s *Stream) begin() {
	s.begun, s.first, s.took, s.calm, s.needs = s.c.now(), -s.came, 0, 0, 0
	s.lacks, s.changed = true, s.begun
	s.share = max(s.share, hungry) // so it counts at once if it has to wait
}

// Wait is called when the player begins to wait for what is at off. It returns
// what to call with how many bytes came.
func (s *Stream) Wait(off int64) (came func(n int)) {
	c := s.c
	c.mu.Lock()
	defer c.mu.Unlock()
	if s.pos >= 0 && max(off, s.pos)-min(off, s.pos) > goesOn {
		s.begin()
	}
	if s.waiting++; s.waiting == 1 {
		s.since = c.now()
	}
	return func(n int) {
		c.mu.Lock()
		defer c.mu.Unlock()
		s.came += int64(max(0, n))
		s.pos = off + int64(max(0, n))
		if s.waiting--; s.waiting == 0 {
			s.waited += c.now().Sub(s.since)
		}
	}
}

// measure notes how the last dt went, and returns how many bytes came.
func (s *Stream) measure(now time.Time, dt time.Duration) float64 {
	waited := s.waited
	if s.waiting > 0 {
		waited += now.Sub(s.since)
	}
	share := min(1, max(float64(waited-s.was)/float64(dt), s.heldUp(dt)))
	s.share += (share - s.share) * part(dt, time.Second)
	came := float64(s.came - s.had)
	s.was, s.had = waited, s.came

	switch {
	case !s.lacks && s.share > hungry:
		s.lacks, s.changed = true, now
	case s.lacks && s.share < sated && now.Sub(s.begun) > time.Second:
		s.lacks, s.changed, s.takes = false, now, 0
		if s.took == 0 {
			s.first, s.took = s.came+s.first, now.Sub(s.begun)
		}
	case !s.lacks:
		s.calm += dt
		s.takes += (came/dt.Seconds() - s.takes) * max(part(dt, 15*time.Second), float64(dt)/float64(now.Sub(s.changed)))
		if s.calm >= knownAfter { // it needs as much again after a pause
			s.needs = max(s.needs, s.takes)
		}
	}
	return came
}

// heldUp is for how much of the last dt data was on its way to a player that
// had room for more: it is somewhere else, and what transfers send takes the
// way there.
func (s *Stream) heldUp(dt time.Duration) float64 {
	busy, full, ok := tcpTimes(s.conn)
	if !ok {
		return 0
	}
	was := s.busy - s.full
	s.busy, s.full = busy, full
	return float64(busy-full-was) / float64(dt)
}

// starves reports whether the player needs more data now.
func (s *Stream) starves(now time.Time) bool {
	return s.lacks && s.share > hungry && now.Sub(s.changed) >= s.mayWait()
}

// mayWait is how long the player can do with little data, once it had enough.
func (s *Stream) mayWait() time.Duration {
	if s.needs <= 0 {
		return 0
	}
	buffer := float64(s.first)/s.needs - s.took.Seconds()
	return time.Duration(min(max(0, buffer/bufferPart), mostWait.Seconds()) * float64(time.Second))
}
