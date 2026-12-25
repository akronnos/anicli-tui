package transfer

import (
	"time"

	"anicli-tui/internal/tally"
)

// Way is what becomes of the bytes that a transfer counts.
type Way int

const (
	WayByStage  Way = iota // the stage tells
	WayReceived            // they come here to stay
	WaySent                // they go, or come only to be sent on, which doesn't count
	WayMoved               // from one place of the backup to another
	WayChecked             // they are read, to see whether they are whole
	WayNone                // they stay on this device: they don't count
	ways
)

// CountAs has the statistics take the bytes that pass by from now on as w,
// whatever the stage is.
func (t *Tracker) CountAs(w Way) {
	t.mu.Lock()
	t.way = w
	t.mu.Unlock()
}

// passed is how much went one way.
type passed struct {
	bytes, timed int64
	spent        time.Duration
}

// pass counts n bytes that passed by. Called with t.mu held.
func (t *Tracker) pass(n int64, _ time.Time) { t.wayNow().bytes += n }

// passTimed counts n bytes that took the time since the ones before them: of
// a wait, only as much as it takes for the speed to be shown as zero. Called
// with t.mu held.
func (t *Tracker) passTimed(n int64, now time.Time) {
	since := t.lastProgAt
	if since.IsZero() {
		since = t.transferAt
	}
	p := t.wayNow()
	p.bytes += n
	p.timed += n
	p.spent += min(max(0, now.Sub(since)), speedStallCutoff)
}

// wayNow is where to count what passes by now. Called with t.mu held.
func (t *Tracker) wayNow() *passed {
	stage := t.stage
	if stage == StagePaused {
		stage = t.prePause
	}
	way := t.way
	switch {
	case way != WayByStage && way != WaySent:
	case stage == StageStreaming:
		way = WaySent
	case way == WaySent, stage == StageTranscoding: // to be sent on
		way = WayNone
	case stage == StageMoving:
		way = WayMoved
	default:
		way = WayReceived
	}
	return &t.passed[way]
}

// AddUntimed counts delta bytes as done that came as fast as an encoder read
// them, all at once. They say nothing of how fast the link is.
func (t *Tracker) AddUntimed(delta int64) { t.add(delta, (*Tracker).pass) }

// AddLocal counts delta bytes as done that neither came nor went.
func (t *Tracker) AddLocal(delta int64) { t.add(delta, nil) }

// reencoded counts a file that was re-encoded.
func (t *Tracker) reencoded(before, after int64) {
	if t == nil || before <= 0 || after <= 0 {
		return
	}
	t.mu.Lock()
	t.encoded.Encoded++
	t.encoded.Before += before
	t.encoded.After += after
	t.mu.Unlock()
}

// A transfer has to be this large, and to take this long, for its speed to
// count among the greatest: what is small may only have filled a buffer.
const (
	topBytes = 100 << 20
	topTime  = 5 * time.Second
)

// workLocked is all that was done since the tracker was made. What had to be
// sent twice counts twice. Called with t.mu held.
func (t *Tracker) workLocked() tally.Day {
	d := t.encoded
	for w, f := range map[Way]*tally.Flow{WayReceived: &d.Received, WaySent: &d.Sent, WayMoved: &d.Moved, WayChecked: &d.Checked} {
		p := t.passed[w]
		f.Bytes, f.Timed, f.Ms = p.bytes, p.timed, p.spent.Milliseconds()
		if p.timed >= topBytes && p.spent >= topTime {
			f.Top = int64(float64(p.timed) / p.spent.Seconds())
		}
	}
	return d
}
