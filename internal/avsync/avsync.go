// Package avsync measures how much later one release of an episode plays
// than another, by comparing their audio at a few points, and whether that
// stays the same all through. Of releases cut differently (TV and BD) it tells
// from where to where each delay holds.
package avsync

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"

	"anicli-tui/internal/i18n"
)

// Rate is the sample rate the audio is compared at: enough for the onsets of
// voices and effects, and cheap to correlate.
const Rate = 8000

const (
	span  = 10.0 // seconds of the reference compared at each point
	reach = 10.0 // how far from the expected offset one is looked for first, either way, in seconds
	// Where nothing matches there, it is looked for this much further, and
	// further still by as much as the two differ in length: a release may lack
	// an opening of 90 s, or begin with 15 s of sponsors.
	wide    = 30.0
	longest = 120.0
	// Two points this close (seconds) agree: encodes of one cut differ by a
	// millisecond or two, and lip sync is lost past about 45 ms.
	agree = 0.04
	// With a delay or a difference in length above this, what the points miss
	// is looked at too.
	suspect = 3.0
	// retryStep is how far a point that matched nothing moves for a second try.
	retryStep = 30.0
	// offGrid is the fraction of a second every point sits at. Packet times
	// are whole milliseconds, and in some files a seek that lands right on a
	// cluster's first packet decodes one Opus frame (20 ms) early; a point
	// between milliseconds never does. Nor does any window start at 0, where
	// ffmpeg decodes Opus 20 ms and AC-3 26 ms early.
	offGrid = 0.4373
)

// What makes a match trustworthy, measured on a BD episode: another encode
// of its audio scored 0.95 to 1, with no other fit above 0.25 of the best;
// the audio 12 dB under other speech and music (a stand-in for a dub, which
// shares only music and effects) scored 0.04 to 0.94; unrelated audio scored
// at most 0.033, always with another fit at least 0.75 as good.
const (
	minScore = 0.05
	maxRival = 0.5     // a second fit this close to the best makes it a guess
	quiet    = 0.00316 // -50 dBFS: silence, nothing to compare
)

// points are where, in fractions of the reference, the sync is measured: the
// opening and the ending are left aside, where releases differ most without
// being out of sync.
var points = []float64{0.1, 0.5, 0.9}

// Track is an audio track to compare.
type Track struct {
	Src      string  // what ffmpeg opens: a path or URL
	Index    int     // among the file's audio tracks
	Duration float64 // seconds

	// Within, if any, limits how long reading a stretch of it may take. The
	// context.Cause of what it returns says why that ended.
	Within func(context.Context) (context.Context, context.CancelFunc)
}

// Options says what to compare.
type Options struct {
	FFmpeg string
	Ref    Track // the release the other is put in step with
	Other  Track
}

// Point is a measurement that matched.
type Point struct {
	At    float64 // seconds into the reference, measured from its start time
	Delay float64 // seconds the other must play later to match there
	Score float64 // how alike they are there, 0 to 1
}

// Result is what the measurement found.
type Result struct {
	// Delay is how many seconds later (earlier when negative) the other must
	// play to be in step with the reference. With a Change, it is that of the
	// part before it.
	Delay  float64
	Points []Point // the points that matched, in time order
	Change *Change // where the sync changes, when it does
	// Sections are the delays of a sync that changes, in time order. It is nil
	// when it doesn't, or where the changes couldn't all be found. Changes so
	// small that one delay does for both sides aren't told.
	Sections []Section
}

// Section is a stretch of the reference with one delay. Between two of them
// there may be something that the other lacks.
type Section struct {
	Start, End float64 // seconds of the reference
	Delay      float64
}

// Measured reports whether any point matched: with none, Delay means nothing.
func (r Result) Measured() bool { return len(r.Points) > 0 }

// Change is where the sync changes partway through.
type Change struct {
	After, Before float64 // it lies between these seconds of the reference
	From, To      float64 // the delays on each side
	Gradual       bool    // the delay drifts instead of jumping: another speed
	Again         bool    // and it changes again later
}

// Measure compares the two tracks. The error is for what stopped it, like a
// source that can't be read; audio that matches nowhere is a Result that
// was not Measured.
func Measure(ctx context.Context, o Options) (Result, error) {
	if o.Ref.Duration <= 0 || o.Other.Duration <= 0 {
		return Result{}, i18n.Error("unknown duration")
	}
	m := measurer{o: o}
	lo, hi := reach+1, o.Ref.Duration-span-reach
	if hi < lo {
		return Result{}, i18n.Errorf("shorter than %.0f s, too little to compare", span+2*reach+1)
	}
	clamp := func(t float64) float64 { return math.Floor(min(hi, max(lo, t))) + offGrid }
	var planned []float64
	for _, f := range points {
		if t := clamp(lo + f*(hi-lo)); !slices.Contains(planned, t) { // a short file has room for fewer
			planned = append(planned, t)
		}
	}
	var found []Point
	expected := 0.0
	for i, t := range planned {
		p, ok, err := m.at(ctx, t, expected)
		if err != nil {
			return Result{}, err
		}
		if !ok {
			// A second try nearby, toward the middle, short of the next point:
			// a window that spans a cut matches neither side.
			step := min(retryStep, (hi-lo)/4)
			if i == len(planned)-1 && i > 0 {
				step = -step
			}
			if t2 := clamp(t + step); !slices.Contains(planned, t2) {
				if p, ok, err = m.at(ctx, t2, expected); err != nil {
					return Result{}, err
				}
			}
		}
		if !ok {
			if p, ok, err = m.further(ctx, t, expected); err != nil {
				return Result{}, err
			}
		}
		if ok {
			found = append(found, p)
			expected = p.Delay
		}
	}
	slices.SortFunc(found, byTime)
	res := Result{Points: found}
	if len(found) == 0 {
		return res, nil
	}
	agrees := func(p Point) bool { return near(p.Delay, found[0].Delay) }
	if len(found) < len(planned) || slices.ContainsFunc(found, func(p Point) bool { return !agrees(p) }) || math.Abs(m.longer()) > suspect || math.Abs(found[0].Delay) > suspect {
		// A change may lie before the first point or after the last.
		var err error
		if found, err = m.ends(ctx, found); err != nil {
			return Result{}, err
		}
		res.Points = found
	}
	for _, p := range found {
		if !agrees(p) {
			return m.changes(ctx, found)
		}
	}
	res.Delay = middle(found)
	return res, nil
}

func byTime(a, b Point) int { return cmp.Compare(a.At, b.At) }

// middle is the median delay of ps.
func middle(ps []Point) float64 {
	delays := make([]float64, len(ps))
	for i, p := range ps {
		delays[i] = p.Delay
	}
	slices.Sort(delays)
	return delays[len(delays)/2]
}

func near(a, b float64) bool { return math.Abs(a-b) <= agree }

type measurer struct{ o Options }

// at measures the delay at t seconds into the reference, which is looked for
// around expected. ok is false when the audio there matches nothing well
// enough: silence, or a scene one release lacks.
func (m measurer) at(ctx context.Context, t, expected float64) (Point, bool, error) {
	return m.between(ctx, t, expected-reach, expected+reach)
}

// further is at for a delay that is nowhere near the expected one.
func (m measurer) further(ctx context.Context, t, expected float64) (Point, bool, error) {
	return m.between(ctx, t, expected+min(0, m.longer())-wide, expected+max(0, m.longer())+wide)
}

// longer is how much longer the reference is, up to a limit.
func (m measurer) longer() float64 {
	return max(-longest, min(longest, m.o.Ref.Duration-m.o.Other.Duration))
}

// between measures the delay at t seconds into the reference, from least to
// most.
func (m measurer) between(ctx context.Context, t, least, most float64) (best Point, ok bool, err error) {
	from := offGrid
	if t-most > offGrid {
		from = math.Floor(t-most) + offGrid
	}
	to := min(m.o.Other.Duration, t+span-least)
	if to-from < span+1 {
		return best, false, nil
	}
	ref, other, err := m.both(ctx, t, span, from, to-from)
	if err != nil {
		return best, false, err
	}
	if float64(len(ref)) < span*Rate*0.9 || loudness(ref) < quiet {
		return best, false, nil
	}
	// Piece by piece, so that a long search takes no more memory. Each piece
	// begins a little before the end of the one before it.
	const piece, overlap = int((2*reach + 1) * Rate), 2 * rivalGap
	for at := 0; at == 0 || at+len(ref)+overlap < len(other); at += piece - overlap {
		part := other[at:min(len(other), at+len(ref)+piece)]
		if len(part) <= len(ref) || loudness(part) < quiet {
			continue
		}
		mt := bestMatch(ref, part)
		// At the edge of the search the true offset may lie beyond it.
		edge := mt.lag <= 1 || mt.lag >= len(part)-len(ref)-1
		if mt.score >= minScore && mt.rival <= maxRival && !edge && mt.score > best.Score {
			best = Point{At: t, Delay: t - (from + float64(at+mt.lag)/Rate), Score: mt.score}
		}
	}
	return best, best.Score > 0, nil
}

// both decodes a stretch of each track.
func (m measurer) both(ctx context.Context, refAt, refFor, otherAt, otherFor float64) (ref, other []float32, err error) {
	var wg sync.WaitGroup
	var rerr error
	wg.Go(func() { ref, rerr = decode(ctx, m.o.FFmpeg, m.o.Ref, refAt, refFor) })
	other, err = decode(ctx, m.o.FFmpeg, m.o.Other, otherAt, otherFor)
	wg.Wait()
	return ref, other, errors.Join(rerr, err)
}

// decode returns length seconds of one audio track of t from start on (from
// the file's start time), mixed down to mono at Rate.
func decode(ctx context.Context, ffmpeg string, t Track, start, length float64) ([]float32, error) {
	if t.Within != nil {
		var cancel context.CancelFunc
		ctx, cancel = t.Within(ctx)
		defer cancel()
	}
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin"}
	if strings.HasPrefix(t.Src, "http://") || strings.HasPrefix(t.Src, "https://") {
		args = append(args, "-reconnect", "1", "-reconnect_delay_max", "7")
	}
	args = append(args,
		"-ss", strconv.FormatFloat(start, 'f', 3, 64),
		"-i", t.Src,
		"-map", fmt.Sprintf("0:a:%d", t.Index),
		"-t", strconv.FormatFloat(length, 'f', 3, 64),
		"-ac", "1", "-ar", strconv.Itoa(Rate), "-f", "f32le", "pipe:1")
	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil && err != nil {
		cause := context.Cause(ctx)
		if errors.Is(cause, context.DeadlineExceeded) {
			return nil, i18n.Errorf("read the audio at %s: %w", Clock(start), cause)
		}
		return nil, cause
	}
	msg := strings.TrimSpace(stderr.String())
	if err == nil && strings.Contains(msg, "Error during demuxing") {
		err = i18n.Error("reading was interrupted")
	}
	if err != nil {
		if line, _, _ := strings.Cut(msg, "\n"); line != "" {
			err = fmt.Errorf("%w (%s)", err, line)
		}
		return nil, i18n.Errorf("read the audio at %s: %w", Clock(start), err)
	}
	samples := make([]float32, len(out)/4)
	for i := range samples {
		samples[i] = math.Float32frombits(binary.LittleEndian.Uint32(out[i*4:]))
	}
	return samples, nil
}

// Clock writes seconds as 12:34, or 1:02:03 past an hour.
func Clock(sec float64) string {
	s := int(math.Round(sec))
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%02d:%02d", s/60, s%60)
}

// Seconds writes a delay as "+1.25 s" or "−0.50 s".
func Seconds(d float64) string {
	s := strconv.FormatFloat(math.Abs(d), 'f', 2, 64)
	sign := "+"
	if d < 0 {
		sign = "−"
	}
	return sign + i18n.Decimal(s) + " s"
}

// Length writes how long something lasts, as "0.08 s", "1.5 s" or "2 min 5 s".
func Length(sec float64) string {
	if sec < 59.5 {
		digits := 1
		if sec < 0.095 { // it would be 0.0 or a rough 0.1
			digits = 2
		}
		return i18n.Decimal(strconv.FormatFloat(sec, 'f', digits, 64)) + " s"
	}
	s := int(math.Round(sec))
	if s%60 == 0 {
		return fmt.Sprintf("%d min", s/60)
	}
	return fmt.Sprintf("%d min %d s", s/60, s%60)
}
