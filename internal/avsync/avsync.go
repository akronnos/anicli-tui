// Package avsync measures how much later one release of an episode plays
// than another, by comparing their audio at a few points, and whether that
// stays the same all through: releases cut differently (TV and BD) do not.
package avsync

import (
	"bytes"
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
	"time"

	"anicli-tui/internal/i18n"
)

// Rate is the sample rate the audio is compared at: enough for the onsets of
// voices and effects, and cheap to correlate.
const Rate = 8000

const (
	span  = 10.0 // seconds of the reference compared at each point
	reach = 10.0 // the largest offset looked for, either way, in seconds
	// Two points this close (seconds) agree: encodes of one cut differ by a
	// millisecond or two, and lip sync is lost past about 45 ms.
	agree = 0.04
	// A change of sync is narrowed down to this many seconds.
	narrow = 90.0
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

// decodeTimeout is long enough for a torrent to fetch a window's pieces.
const decodeTimeout = 3 * time.Minute

// points are where, in fractions of the reference, the sync is measured: the
// opening and the ending are left aside, where releases differ most without
// being out of sync.
var points = []float64{0.1, 0.5, 0.9}

// Track is an audio track to compare.
type Track struct {
	Src      string  // what ffmpeg opens: a path or URL
	Index    int     // among the file's audio tracks
	Duration float64 // seconds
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
	for i, t := range planned {
		p, ok, err := m.at(ctx, t)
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
				if p, ok, err = m.at(ctx, t2); err != nil {
					return Result{}, err
				}
			}
		}
		if ok {
			found = append(found, p)
		}
	}
	slices.SortFunc(found, func(a, b Point) int { return cmpFloat(a.At, b.At) })
	res := Result{Points: found}
	if len(found) == 0 {
		return res, nil
	}
	split := -1
	for i := 1; i < len(found); i++ {
		if !near(found[i].Delay, found[i-1].Delay) {
			split = i
			break
		}
	}
	if split < 0 {
		delays := make([]float64, len(found))
		for i, p := range found {
			delays[i] = p.Delay
		}
		slices.Sort(delays)
		res.Delay = delays[len(delays)/2]
		return res, nil
	}

	a, b := found[split-1], found[split]
	ch := &Change{From: a.Delay, To: b.Delay}
	for b.At-a.At > narrow {
		p, ok, err := m.at(ctx, clamp((a.At+b.At)/2))
		if err != nil {
			return Result{}, err
		}
		if !ok {
			break
		}
		res.Points = append(res.Points, p)
		if near(p.Delay, a.Delay) {
			a = p
		} else if near(p.Delay, b.Delay) {
			b = p
		} else {
			ch.Gradual = true
			break
		}
	}
	slices.SortFunc(res.Points, func(a, b Point) int { return cmpFloat(a.At, b.At) })
	ch.After, ch.Before = a.At, b.At
	for _, p := range found[split+1:] {
		if !near(p.Delay, ch.To) {
			ch.Again = true
		}
	}
	res.Change, res.Delay = ch, ch.From
	return res, nil
}

func near(a, b float64) bool { return math.Abs(a-b) <= agree }

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

type measurer struct{ o Options }

// at measures the delay at t seconds into the reference. ok is false when
// the audio there matches nothing well enough: silence, or a scene one
// release lacks.
func (m measurer) at(ctx context.Context, t float64) (p Point, ok bool, err error) {
	from := max(offGrid, t-reach)
	to := min(m.o.Other.Duration, t+span+reach)
	if to-from < span+1 {
		return p, false, nil
	}
	var (
		wg           sync.WaitGroup
		ref, other   []float32
		rerr, oerr   error
		refN, otherN = span, to - from
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		ref, rerr = decode(ctx, m.o.FFmpeg, m.o.Ref, t, refN)
	}()
	other, oerr = decode(ctx, m.o.FFmpeg, m.o.Other, from, otherN)
	wg.Wait()
	if err := errors.Join(rerr, oerr); err != nil {
		return p, false, err
	}
	if float64(len(ref)) < refN*Rate*0.9 || len(other) <= len(ref) || loudness(ref) < quiet || loudness(other) < quiet {
		return p, false, nil
	}
	mt := bestMatch(ref, other)
	// At the edge of the search the true offset may lie beyond it.
	edge := mt.lag <= 1 || mt.lag >= len(other)-len(ref)-1
	p = Point{At: t, Delay: t - (from + float64(mt.lag)/Rate), Score: mt.score}
	return p, mt.score >= minScore && mt.rival <= maxRival && !edge, nil
}

// decode returns length seconds of one audio track of t from start on (from
// the file's start time), mixed down to mono at Rate.
func decode(ctx context.Context, ffmpeg string, t Track, start, length float64) ([]float32, error) {
	ctx, cancel := context.WithTimeout(ctx, decodeTimeout)
	defer cancel()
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
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, i18n.Errorf("read the audio at %s: it took too long", Clock(start))
		}
		return nil, ctx.Err()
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
