package watch

import (
	"bytes"
	"encoding/binary"
	"slices"
	"strings"
	"time"

	"anicli-tui/internal/inspect"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
)

// How playing is told from what a player reads. Players read ahead of what
// they show (mpv up to 150 MiB), quickly at first and then only as fast as
// the video plays; paused, they stop once that buffer is full.
const (
	// pauseGap is the longest wait between reads that still counts as
	// playing: longer, the player is paused.
	pauseGap = 20 * time.Second
	// minWatch is how long an episode is played before it counts as watched
	// at all: less is a look (thumbnails, probes, a file opened by mistake).
	minWatch = 45 * time.Second
	// A read this far ahead of the last one, or behind it, is a seek.
	seekAhead = 8 << 20
	seekBack  = 1 << 20
	// mainRun is how much a run of reads must cover to move the position: the
	// index at the end of a file is read on the side.
	mainRun = 4 << 20
	// headMax is how much of the start of a file is kept to read its duration.
	headMax = 512 << 10
	// window is the span the reading speed is measured over, when the
	// duration is unknown.
	window = 10 * time.Second
	// nextWithin: the next episode opened this soon after the last one was
	// read means the player moved on to it.
	nextWithin = 3 * time.Minute
	// forgetAfter drops what is known of a file nobody read for this long.
	forgetAfter = 30 * time.Minute
)

// When an episode is watched: the position estimated near its end, after
// enough playing that it wasn't skipped to (half: twice the speed). Moving
// on to the next one takes less of each, since playing faster than normal
// makes both look shorter.
const (
	endAt      = 0.85
	endSeen    = 0.5
	nextAt     = 0.6
	nextSeen   = 0.4
	nextOpened = 16 << 20 // what the next one has to read: more than a thumbnail
)

// viewing is a file being read by one player or more.
type viewing struct {
	ep       Episode // who it is
	size     int64
	head     []byte // the start of the file, while its duration is sought
	headTry  int    // length of head to try the duration at next
	dur      float64
	readers  int
	first    time.Time
	last     time.Time
	active   time.Duration // time with reads less than pauseGap apart
	base     float64       // seconds seen before (earlier sessions)
	runs     []*run        // the latest runs, the last read at the end
	main     *run          // the run the position is told by
	windows  map[int64]int64
	read     int64
	recorded bool
	finished time.Time // when the player got to the end (zero: it didn't)
	nextDone bool      // whether it was checked as the next of another
	// Once the player read to the end, it reads no more: from then on, it
	// is taken to play on in real time, as far as it read, until it stops.
	eofAt   time.Time
	eofPos  float64
	eofSeen float64
	stopped time.Time     // when the player let go of the file (zero: it plays on)
	counted time.Duration // of this time's playing, what the statistics have
	gen     int           // counts the readers opened, so a settle planned before one is dropped
}

// run is a stretch of reads, each where one before ended: a seek starts
// another. Players may read one in many requests, and read the index at the
// end of a file beside it.
type run struct {
	start, cursor, bytes int64
	active               time.Duration
	last                 time.Time
}

// duration is the length of the file in seconds: from its header, or else
// from how fast it was read once the player only read what it played.
func (v *viewing) duration(now time.Time) float64 {
	if v.dur > 0 || v.first.IsZero() {
		return v.dur
	}
	cur := int64(now.Sub(v.first) / window)
	var per []int64
	for i, n := range v.windows {
		if i >= 3 && i < cur { // past the first burst, and whole
			per = append(per, n)
		}
	}
	if len(per) < 6 {
		return 0
	}
	slices.Sort(per)
	rate := float64(per[len(per)/2]) / window.Seconds()
	if rate <= 0 {
		return 0
	}
	return float64(v.size) / rate
}

// position is how far the player went, in seconds: where the run it plays
// began, plus how long it played since, but never past what it read.
func (v *viewing) position(now time.Time) float64 {
	d, r := v.duration(now), v.main
	if d <= 0 || r == nil || v.size <= 0 {
		return 0
	}
	at := float64(r.start)/float64(v.size)*d + r.active.Seconds()
	return min(at, float64(r.cursor)/float64(v.size)*d, d)
}

func (v *viewing) seen() float64 { return v.base + v.active.Seconds() }

// at is where the player is by now and how long it played: past the end of
// the file's reading, as if it went on playing since.
func (v *viewing) at(now time.Time) (pos, seen float64) {
	if v.eofAt.IsZero() {
		return v.position(now), v.seen()
	}
	if !v.stopped.IsZero() && now.After(v.stopped) {
		now = v.stopped
	}
	d := v.duration(now)
	more := min(now.Sub(v.eofAt).Seconds(), max(0, d-v.eofPos))
	return v.eofPos + more, v.eofSeen + more
}

// goOn has v, which the player let go of, go on from there once it is read
// again: in between it didn't play.
func (v *viewing) goOn() {
	if v.eofAt.IsZero() {
		return
	}
	pos, seen := v.at(v.stopped)
	secs := func(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }
	v.active = max(v.active, secs(seen-v.base))
	v.main.active += secs(pos - v.eofPos)
	v.eofAt = time.Time{}
}

// left is how long the player has to play after its last read.
func (v *viewing) left(now time.Time) time.Duration {
	if v.eofAt.IsZero() {
		return 0
	}
	return time.Duration(max(0, v.duration(now)-v.eofPos) * float64(time.Second))
}

// watching is how long this time it played, as far as is known by now.
func (v *viewing) watching(now time.Time) time.Duration {
	_, seen := v.at(now)
	return time.Duration((seen - v.base) * float64(time.Second))
}

// ended reports whether the player reached the end.
func (v *viewing) ended(now time.Time) bool {
	d := v.duration(now)
	pos, seen := v.at(now)
	return d > 0 && pos >= endAt*d && seen >= endSeen*d
}

// nearEnd reports whether the player went far enough that opening the next
// episode means this one was watched.
func (v *viewing) nearEnd(now time.Time) bool {
	d := v.duration(now)
	pos, seen := v.at(now)
	return d > 0 && seen >= nextSeen*d && pos >= nextAt*d
}

// restart forgets what was played up to now.
func (v *viewing) restart(now time.Time) {
	*v = viewing{
		ep: v.ep, size: v.size, head: v.head, headTry: v.headTry, dur: v.dur,
		readers: v.readers, gen: v.gen + 1,
		last: now, windows: make(map[int64]int64), nextDone: true,
	}
}

// capture keeps the start of the file until its duration is found there.
func (v *viewing) capture(off int64, p []byte) {
	if v.headTry < 0 {
		return
	}
	have := int64(len(v.head))
	if off > have || off+int64(len(p)) <= have {
		return
	}
	take := p[have-off:]
	if room := int64(headMax) - have; int64(len(take)) > room {
		take = take[:room]
	}
	v.head = append(v.head, take...)
	if len(v.head) < v.headTry && int64(len(v.head)) < v.size {
		return
	}
	if d := mediaDuration(v.head, v.size); d > 0 {
		v.dur = d
	} else if len(v.head) < headMax && int64(len(v.head)) < v.size {
		v.headTry *= 2
		return
	}
	v.head, v.headTry = nil, -1
}

// mediaDuration reads the duration of an MKV, or of an MP4 that has its
// index at the start, from the first bytes of the file.
func mediaDuration(head []byte, size int64) float64 {
	if bytes.HasPrefix(head, []byte{0x1A, 0x45, 0xDF, 0xA3}) {
		info, _ := inspect.ParseMKVHeader(head, size) // the tracks may lie further on
		return info.DurationSec
	}
	i := bytes.Index(head, []byte("mvhd"))
	if i < 4 || i+28 > len(head) {
		return 0
	}
	b := head[i+4:]
	var scale, units uint64
	switch b[0] { // version
	case 0:
		scale, units = uint64(binary.BigEndian.Uint32(b[12:])), uint64(binary.BigEndian.Uint32(b[16:]))
	case 1:
		if len(b) < 32 {
			return 0
		}
		scale, units = uint64(binary.BigEndian.Uint32(b[20:])), binary.BigEndian.Uint64(b[24:])
	}
	if scale == 0 {
		return 0
	}
	return float64(units) / float64(scale)
}

// maxRuns is how many runs of a file are followed at once.
const maxRuns = 8

// runAt finds the run that a read at off goes on, or starts one.
func (v *viewing) runAt(off int64, now time.Time) *run {
	for i := len(v.runs) - 1; i >= 0; i-- {
		if r := v.runs[i]; off >= r.cursor-seekBack && off <= r.cursor+seekAhead {
			v.runs = append(slices.Delete(v.runs, i, i+1), r)
			if d := now.Sub(r.last); d <= pauseGap {
				r.active += d
			}
			return r
		}
	}
	r := &run{start: off, cursor: off}
	if len(v.runs) == maxRuns {
		v.runs = slices.Delete(v.runs, 0, 1)
	}
	v.runs = append(v.runs, r)
	return r
}

// hook is one reader of a viewing.
type hook struct {
	s    *Store
	v    *viewing
	held bool
}

// Hook is a player.Watcher: it follows what players read of each video.
func (s *Store) Hook(it player.Item, held bool) player.ReadHook {
	target := strings.TrimSpace(it.Origin)
	if s == nil || target == "" || it.Size <= 0 || !player.IsVideo(it.Name) {
		return nil
	}
	s.reload() // it may go on from another day
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	v := s.views[target]
	if v != nil && v.readers == 0 && !v.stopped.IsZero() {
		if v.goOn(); now.Sub(v.stopped) > forgetAfter {
			v = nil // another time
		}
	}
	if v == nil {
		s.forgetIdle(now)
		v = &viewing{ep: s.identify(it), size: it.Size, headTry: 64 << 10, windows: make(map[int64]int64)}
		if e, ok := s.eps[v.ep.key()]; ok && e.begun() {
			v.base = e.Seen // it goes on
		}
		s.views[target] = v
	}
	v.readers++
	v.gen++
	v.stopped = time.Time{}
	return &hook{s: s, v: v, held: held}
}

// forgetIdle drops what nobody reads any more. Called with s.mu held.
func (s *Store) forgetIdle(now time.Time) {
	for k, v := range s.views {
		if v.readers == 0 && now.Sub(v.last) > forgetAfter {
			delete(s.views, k)
		}
	}
}

func (h *hook) Read(off int64, p []byte) {
	s, v, n := h.s, h.v, int64(len(p))
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	v.capture(off, p)
	if v.first.IsZero() {
		v.first = now
	} else if d := now.Sub(v.last); d <= pauseGap {
		v.active += d
	}
	v.last = now
	v.read += n
	v.windows[int64(now.Sub(v.first)/window)] += n

	r := v.runAt(off, now)
	r.last = now
	r.cursor = max(r.cursor, off+n)
	r.bytes += n
	if r.bytes >= mainRun && v.main != r {
		v.main, v.eofAt = r, time.Time{}
	}
	if v.main == r && r.cursor >= v.size && v.eofAt.IsZero() {
		v.eofPos, v.eofSeen = v.position(now), v.seen()
		v.eofAt = now
	}
	s.progress(v, now)
}

// Close settles how far the player went when the last of its readers of the
// file closes: there it stopped. But an HTTP player that read to the end
// plays on from what it read and says nothing more: that one is settled when
// it would be at the end, or when the next episode opens.
func (h *hook) Close() {
	s, v := h.s, h.v
	s.mu.Lock()
	defer s.mu.Unlock()
	v.readers--
	if v.readers > 0 {
		return
	}
	now := s.now()
	if v.eofAt.IsZero() || h.held || !v.finished.IsZero() || !v.recorded {
		v.stopped = now
		s.progress(v, now)
	} else if wait := v.eofAt.Add(v.left(now)).Sub(now); wait > 0 {
		s.progress(v, now)
		gen := v.gen
		s.after(wait+time.Second, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if v.gen == gen && v.readers == 0 && v.stopped.IsZero() {
				now := s.now()
				v.stopped = now
				s.progress(v, now)
			}
		})
	} else {
		v.stopped = now
		s.progress(v, now)
	}
	if s.dirty {
		s.flushSoon(2 * time.Second)
	}
}

// progress records how far v went. Called with s.mu held.
func (s *Store) progress(v *viewing, now time.Time) {
	if v.ep.Anime == "" {
		return
	}
	if !v.nextDone && (v.read >= nextOpened || v.active >= 10*time.Second) {
		v.nextDone = true
		s.movedOn(v, now)
	}
	e := s.eps[v.ep.key()]
	if e != nil && !v.finished.IsZero() && e.UnwatchedAt.After(v.finished) {
		v.restart(now) // it got to the end, but the user says that it wasn't watched
	}
	if !v.recorded && v.watching(now) < minWatch {
		return
	}
	if e == nil {
		ep := v.ep
		e = &ep
		s.eps[e.key()] = e
	}
	e.Target, e.Dir, e.Size = v.ep.Target, v.ep.Dir, v.size
	e.Duration, e.At = v.duration(now), now
	e.Position, e.Seen = v.at(now)
	s.count(v, now)
	if !v.finished.IsZero() { // it got to the end, whatever it reads after
		e.Position = max(e.Position, e.Duration)
	}
	if !v.recorded {
		v.recorded = true
		s.tell(Event{Episode: *e})
	}
	if v.finished.IsZero() && v.ended(now) {
		s.finish(v, e, now)
	}
	s.dirty = true
	s.flushSoon(15 * time.Second)
}

// count has the statistics told how much more of v was played. Called with
// s.mu held.
func (s *Store) count(v *viewing, now time.Time) {
	if played := v.watching(now); played > v.counted {
		s.played += played - v.counted
		v.counted = played
	}
}

// movedOn marks as watched the episode before v in its folder, when the
// player went on to v from near its end. One that played on from what it
// read stopped there, near its end or not. Called with s.mu held.
func (s *Store) movedOn(v *viewing, now time.Time) {
	for _, o := range s.views {
		if o == v || !o.finished.IsZero() || !o.recorded || o.ep.Dir == "" || o.ep.Dir != v.ep.Dir ||
			now.Sub(o.last) > nextWithin+o.left(now) {
			continue
		}
		if o.readers == 0 && o.stopped.IsZero() {
			o.stopped = now
			if e := s.eps[o.ep.key()]; e != nil {
				e.Position, e.Seen = o.at(now)
				e.At = now
				s.count(o, now)
			}
		}
		if paths.NaturalCompare(v.ep.Rel, o.ep.Rel) <= 0 || !o.nearEnd(now) {
			continue
		}
		if e := s.eps[o.ep.key()]; e != nil {
			s.finish(o, e, now)
		}
	}
}

// finish marks e, which v plays, as watched. Called with s.mu held.
func (s *Store) finish(v *viewing, e *Episode, now time.Time) {
	v.finished = now
	s.ended++
	e.Position = max(e.Position, e.Duration)
	e.WatchedAt = past(now, e.UnwatchedAt)
	s.dirty = true
	if e.Watched {
		return // watched again, or marked by hand
	}
	e.Watched = true
	s.tell(Event{Finished: true, Episode: *e})
	s.flushSoon(0)
}
