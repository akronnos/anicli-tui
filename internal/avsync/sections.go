package avsync

import (
	"context"
	"math"
	"slices"
)

const (
	// Of a sync that changes, no stretch longer than this is taken for steady
	// without looking into it.
	steady = 120.0
	// A change is found by comparing all of a stretch this long, or this long
	// where nothing within it matches.
	narrow, unclear = 180.0, 600.0
	// With more of either, the two aren't one episode with some cuts.
	mostChanges = 12
	mostLooks   = 80
	// Delays this close (seconds) are taken for one, as with the one in the
	// middle none is out of step. Releases may differ by a single frame (42 ms)
	// somewhere, and following that isn't worth encoding the audio again.
	slight = 2 * agree
)

// changes tells how the sync goes on when found, the points measured so far,
// don't agree.
func (m measurer) changes(ctx context.Context, found []Point) (Result, error) {
	s := &search{measurer: m, points: found}
	first := found[0].Delay
	if err := s.run(ctx); err != nil {
		return Result{}, err
	}
	if d, ok := s.oneDelay(); ok {
		return Result{Delay: d, Points: s.points}, nil
	}
	res := Result{Delay: first, Points: s.points}
	if !s.lost && !s.gradual {
		if sections := together(s.sections()); len(sections) > 1 {
			res.Sections, res.Delay = sections, sections[0].Delay
		} else { // it adds up from steps too small for a change
			s.gradual = true
		}
	}
	res.Change = s.change()
	return res, nil
}

// oneDelay returns the delay that does for all the points, when there is one.
func (s *search) oneDelay() (float64, bool) {
	least, most := s.points[0].Delay, s.points[0].Delay
	for _, p := range s.points {
		least, most = min(least, p.Delay), max(most, p.Delay)
	}
	return (least + most) / 2, !s.foreign && most-least <= slight
}

// together joins the sections in a row for which one delay does.
func together(sections []Section) []Section {
	var out []Section
	var least, most float64 // of the delays in the last one of out
	for _, sec := range sections {
		lo, hi := min(least, sec.Delay), max(most, sec.Delay)
		if len(out) == 0 || hi-lo > slight {
			out = append(out, sec)
			least, most = sec.Delay, sec.Delay
			continue
		}
		least, most = lo, hi
		last := &out[len(out)-1]
		last.End, last.Delay = sec.End, (least+most)/2
	}
	for i := range out[1:] { // between two of them lies just what the other lacks
		out[i+1].Start = out[i].End + max(0, out[i+1].Delay-out[i].Delay)
	}
	return out
}

// search finds where a sync changes.
type search struct {
	measurer
	points  []Point // that matched, in time order
	cuts    []cut   // in time order
	looks   int
	between int  // points whose delay lies between those of its neighbours as time does
	gradual bool // the delay drifts
	lost    bool // a change couldn't be found
	foreign bool // what plays at a change is another episode
}

// cut is a change of sync: the delay of a holds up to end, and that of b from
// start on. What lies between them is only in the reference.
type cut struct {
	a, b       Point // the last point before it and the first one after it
	end, start float64
	// doubt is where neither delay explains what plays, for a while: another
	// change may hide there. 0 when there is no such place.
	doubt   float64
	foreign float64 // how long all such places are, in seconds
}

func (s *search) run(ctx context.Context) error {
	doubted := make(map[float64]bool)
	for i := 0; i+1 < len(s.points); {
		a, b := s.points[i], s.points[i+1]
		same, gap := near(a.Delay, b.Delay), b.At-a.At
		if same && gap <= steady {
			i++
			continue
		}
		if same || gap > narrow {
			if s.looks++; s.looks > mostLooks {
				s.lost = true
				return nil
			}
			p, ok, err := s.inside(ctx, a, b)
			if err != nil {
				return err
			}
			if ok {
				s.points = slices.Insert(s.points, i+1, p)
				if s.gradual = s.drifts(a, p, b); s.gradual {
					return nil
				}
				continue
			}
			if same { // silent, or another scene as long as the one it replaces
				i++
				continue
			}
		}
		c, ok, err := s.cut(ctx, a, b)
		if err != nil {
			return err
		}
		if s.looks++; !ok || len(s.cuts) == mostChanges || s.looks > mostLooks {
			s.lost = true
			return nil
		}
		if c.doubt > 0 && !doubted[c.doubt] {
			doubted[c.doubt] = true
			p, ok, err := s.further(ctx, c.doubt, a.Delay)
			if err != nil {
				return err
			}
			if ok && p.At > a.At && p.At < b.At {
				s.points = slices.Insert(s.points, i+1, p)
				continue
			}
		}
		if c.foreign > narrow { // two episodes that share the opening and the ending
			s.lost, s.foreign = true, true
			return nil
		}
		s.cuts = append(s.cuts, c)
		i++
	}
	return nil
}

// ends adds the beginning and the end to found, where the two may begin or end
// together whatever the delay of the rest is.
func (m measurer) ends(ctx context.Context, found []Point) ([]Point, error) {
	first, last := found[0], found[len(found)-1]
	for _, e := range []struct {
		t        float64
		next     Point
		together float64 // the delay with which they begin or end at once
	}{{2 + offGrid, first, 0}, {math.Floor(m.o.Ref.Duration-span-2) + offGrid, last, m.o.Ref.Duration - m.o.Other.Duration}} {
		if math.Abs(e.t-e.next.At) < span {
			continue
		}
		p, ok, err := m.at(ctx, e.t, e.next.Delay)
		if err == nil && !ok && math.Abs(e.together-e.next.Delay) > 1 {
			p, ok, err = m.at(ctx, e.t, e.together)
		}
		if err != nil {
			return nil, err
		}
		if ok {
			found = append(found, p)
		}
	}
	slices.SortFunc(found, byTime)
	return found, nil
}

// inside measures somewhere between a and b, near the middle if it can.
func (s *search) inside(ctx context.Context, a, b Point) (Point, bool, error) {
	try := func(t float64, look func(context.Context, float64, float64) (Point, bool, error), expected float64) (Point, bool, error) {
		if t = math.Floor(t) + offGrid; t < a.At+1 || t > b.At-1 {
			return Point{}, false, nil
		}
		return look(ctx, t, expected)
	}
	mid := (a.At + b.At) / 2
	type look struct {
		t, expected float64
		how         func(context.Context, float64, float64) (Point, bool, error)
	}
	looks := []look{{mid, a.Delay, s.at}, {mid + retryStep, a.Delay, s.at}}
	if !near(a.Delay, b.Delay) {
		// In the middle of a scene that only the reference has, nothing
		// matches: what does is at either side of it.
		aside := max(0, b.Delay-a.Delay) + 2
		looks = []look{{mid, a.Delay, s.at}, {mid, b.Delay, s.at}, {mid - aside - span, a.Delay, s.at}, {mid + aside, b.Delay, s.at}, {mid, a.Delay, s.further}}
	}
	for _, l := range looks {
		if p, ok, err := try(l.t, l.how, l.expected); ok || err != nil {
			return p, ok, err
		}
	}
	return Point{}, false, nil
}

// drifts reports whether the delay goes from that of a to that of b little by
// little, which a cut doesn't: p, between them, is the second point to say so.
func (s *search) drifts(a, p, b Point) bool {
	if near(p.Delay, a.Delay) || near(p.Delay, b.Delay) {
		return false
	}
	along := a.Delay + (b.Delay-a.Delay)*(p.At-a.At)/(b.At-a.At)
	if math.Abs(p.Delay-along) <= max(agree, math.Abs(b.Delay-a.Delay)/20) {
		s.between++
	}
	return s.between > 1
}

// change describes the first change, or the last steps of a drift that has none.
func (s *search) change() *Change {
	i := 1
	for i < len(s.points)-1 && near(s.points[i].Delay, s.points[i-1].Delay) {
		i++
	}
	a, b := s.points[i-1], s.points[i]
	return &Change{After: a.At, Before: b.At, From: a.Delay, To: b.Delay, Gradual: s.gradual,
		Again: slices.ContainsFunc(s.points[i:], func(p Point) bool { return !near(p.Delay, b.Delay) })}
}

func (s *search) sections() []Section {
	var out []Section
	start, left := 0.0, s.points
	for _, c := range s.cuts {
		n := slices.Index(left, c.b)
		out = append(out, Section{start, c.end, middle(left[:n])})
		start, left = c.start, left[n:]
	}
	return append(out, Section{start, s.o.Ref.Duration, middle(left)})
}

const (
	tick      = Rate / 50 // samples of the smallest stretch compared: 20 ms
	ticksASec = Rate / tick
)

// cut finds the change between a and b, by comparing everything between them
// with both delays: it is where the one stops matching and the other begins.
func (s *search) cut(ctx context.Context, a, b Point) (cut, bool, error) {
	c := cut{a: a, b: b}
	from, length := a.At, b.At+span-a.At
	if length > unclear+span {
		return c, false, nil
	}
	start := offGrid
	if t := from - max(a.Delay, b.Delay) - 1; t > offGrid {
		start = math.Floor(t) + offGrid
	}
	end := min(s.o.Other.Duration, from+length-min(a.Delay, b.Delay)+1)
	ref, other, err := s.both(ctx, from, length, start, end-start)
	if err != nil {
		return c, false, err
	}
	place := func(delay float64) int { return int(math.Round((from - delay - start) * Rate)) }
	before, after := alike(ref, other, place(a.Delay)), alike(ref, other, place(b.Delay))
	extra := int(math.Round(max(0, b.Delay-a.Delay) * ticksASec))
	if len(before) <= extra {
		return c, false, nil
	}
	// How well all of it matches with the change at each tick.
	fits := make([]float64, len(before)-extra+1)
	for i := range before[:len(before)-extra] {
		fits[i+1] = fits[i] + before[i]
	}
	rest := 0.0
	for i := len(before); i >= extra; i-- {
		if i < len(after) {
			rest += after[i]
		}
		fits[i-extra] += rest
	}
	best := 0
	for i, f := range fits {
		if f > fits[best] {
			best = i
		}
	}
	// Any place that fits as well will do: the quietest one is the least heard.
	sound := make([]float64, len(before)+1)
	for i := range before {
		sound[i] = loudness(ref[i*tick : (i+1)*tick])
	}
	at := best
	for i := max(0, best-ticksASec); i <= min(len(fits)-1, best+ticksASec); i++ {
		if fits[i] > fits[best]-0.5 && sound[i]+sound[i+extra] < sound[at]+sound[at+extra] {
			at = i
		}
	}
	c.end = from + float64(at)/ticksASec
	c.start = c.end + max(0, b.Delay-a.Delay)
	where, foreign := unexplained(slices.Concat(before[:at], make([]float64, extra), after[at+extra:]), sound, at, extra)
	if foreign > 0 {
		c.doubt, c.foreign = from+where, foreign
	}
	return c, true, nil
}

// unexplained tells how much of the sound fits as badly as an unrelated one
// would, in stretches at least as long as what is compared at a point, and
// where in the middle of the longest to look; both in seconds. What the
// reference alone has, extra ticks from at on, doesn't count.
func unexplained(fits, sound []float64, at, extra int) (where, total float64) {
	const (
		about = 2 * ticksASec
		bad   = 0.06
	)
	sum := make([]float64, len(fits)+1)
	for i, f := range fits {
		sum[i+1] = sum[i] + f
	}
	longest, middle, begun := int(span*ticksASec), 0, -1
	for i := range len(fits) + 1 {
		odd := false
		if i < len(fits) && (i < at || i >= at+extra) {
			lo, hi := max(0, i-about), min(len(fits), i+about+1)
			if i < at { // a stretch ends where the delay changes
				hi = min(hi, at)
			} else {
				lo = max(lo, at+extra)
			}
			odd = (sum[hi]-sum[lo])/float64(hi-lo) < bad && sound[i] > quiet
		}
		if odd && begun < 0 {
			begun = i
		}
		if !odd && begun >= 0 {
			n := i - begun
			if n > int(span*ticksASec) {
				total += float64(n) / ticksASec
			}
			if n > longest {
				longest, middle = n, begun+(n-int(span*ticksASec))/2
			}
			begun = -1
		}
	}
	return float64(middle) / ticksASec, total
}

// alike tells how alike ref and other are at each tick of ref, from about 1
// for the same sound to about 0, when ref begins at the sample shift of other.
func alike(ref, other []float32, shift int) []float64 {
	const (
		piece = 4 * Rate // whose place is found again: encoders are some ms off
		slack = int(agree * Rate)
		about = ticksASec / 4 // ticks at each side that loudness is judged by
		still = 3e-4          // what emphasize leaves of silence
	)
	out := make([]float64, len(ref)/tick)
	x, y := emphasize(ref), emphasize(other)
	moved := make([]int, len(ref)/piece+1)
	known := -1
	for i := range moved {
		at := i * piece
		size := min(piece, len(ref)-at)
		lo, hi := at+shift-slack, at+shift+size+slack
		if size > Rate && lo >= 0 && hi <= len(other) {
			if m := bestMatch(ref[at:at+size], other[lo:hi]); m.score >= 2*minScore {
				moved[i] = m.lag - slack
				if known < 0 {
					for k := range i {
						moved[k] = moved[i]
					}
				}
				known = i
				continue
			}
		}
		if known >= 0 {
			moved[i] = moved[known]
		}
	}
	xy, xx, yy := make([]float64, len(out)), make([]float64, len(out)+1), make([]float64, len(out)+1)
	for i := range out {
		var a, b, ab float64
		j := i*tick + shift + moved[i*tick/piece]
		if j >= 0 && j+tick <= len(y) {
			for k := range tick {
				p, q := x[i*tick+k], y[j+k]
				a, b, ab = a+p*p, b+q*q, ab+p*q
			}
		}
		xy[i], xx[i+1], yy[i+1] = ab, xx[i]+a, yy[i]+b
	}
	for i := range out {
		lo, hi := max(0, i-about), min(len(out), i+about+1)
		n := float64((hi - lo) * tick)
		a, b := (xx[hi]-xx[lo])/n, (yy[hi]-yy[lo])/n
		if a > still*still && b > still*still {
			out[i] = xy[i] / tick / math.Sqrt(a*b)
		}
	}
	return out
}
