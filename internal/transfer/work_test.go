package transfer

import (
	"testing"
	"time"

	"anicli-tui/internal/tally"
)

// clocked gives a tracker whose time only passes when told.
func clocked() (t *Tracker, wait func(time.Duration)) {
	now := time.Date(2026, 12, 24, 20, 0, 0, 0, time.UTC)
	t = NewTracker("x", nil)
	t.SetClock(func() time.Time { return now })
	return t, func(d time.Duration) { now = now.Add(d) }
}

func TestWorkTellsWaysApart(t *testing.T) {
	tr, _ := clocked()
	tr.SetStage(StageScanning, "")
	tr.AddBytes(1)
	tr.SetStage(StageRunning, "")
	tr.AddBytes(10)
	tr.SetStage(StageTranscoding, "") // what is encoded here comes to be sent on
	tr.AddBytes(100)
	tr.SetStage(StageStreaming, "")
	tr.AddBytes(1000)
	tr.SetStage(StageMoving, "")
	tr.AddBytes(10000)
	tr.Pause()
	tr.AddBytes(20000) // what was on its way
	w := tr.Snapshot().Work
	if got := [4]int64{w.Received.Bytes, w.Sent.Bytes, w.Moved.Bytes, w.Checked.Bytes}; got != [4]int64{11, 1000, 30000, 0} {
		t.Errorf("by the stage: %v", got)
	}

	for way, want := range map[Way][4]int64{
		WaySent:     {0, 7, 0, 0}, // what comes only to be sent on doesn't count
		WayMoved:    {0, 0, 14, 0},
		WayChecked:  {0, 0, 0, 14},
		WayReceived: {14, 0, 0, 0},
		WayNone:     {},
	} {
		tr, _ := clocked()
		tr.CountAs(way)
		tr.SetStage(StageRunning, "")
		tr.AddBytes(7)
		tr.ResetTransferPhase(nil, nil, 0)
		tr.SetStage(StageStreaming, "")
		tr.AddBytes(7)
		w := tr.Snapshot().Work
		if got := [4]int64{w.Received.Bytes, w.Sent.Bytes, w.Moved.Bytes, w.Checked.Bytes}; got != want {
			t.Errorf("counted as %d: %v, want %v", way, got, want)
		}
	}
}

func TestWorkTimesWhatPasses(t *testing.T) {
	tr, wait := clocked()
	wait(time.Hour) // in the queue
	tr.SetStage(StageRunning, "")
	wait(2 * time.Second)
	tr.AddBytes(100)
	wait(3 * time.Second)
	tr.AddBytes(100)
	if got, want := tr.Snapshot().Work.Received, (tally.Flow{Bytes: 200, Timed: 200, Ms: 5000}); got != want {
		t.Fatalf("%+v, want %+v", got, want)
	}
	wait(10 * time.Minute) // the link was gone
	tr.AddBytes(100)
	if got := tr.Snapshot().Work.Received.Ms; got != 5000+speedStallCutoff.Milliseconds() {
		t.Errorf("a long wait counts %d ms", got)
	}
	tr.Pause()
	wait(time.Hour)
	tr.Resume()
	wait(time.Second)
	tr.AddBytes(100)
	if got := tr.Snapshot().Work.Received.Ms; got != 6000+speedStallCutoff.Milliseconds() {
		t.Errorf("a pause counts: %d ms", got)
	}
	before := tr.Snapshot().Work.Received
	wait(time.Second)
	tr.AddPresent(1000)
	tr.AddLocal(1000)
	if got := tr.Snapshot().Work.Received; got != before {
		t.Errorf("what didn't come counts: %+v, before %+v", got, before)
	}
	wait(time.Minute)
	tr.AddUntimed(5000)
	before.Bytes += 5000
	if got := tr.Snapshot().Work.Received; got != before {
		t.Errorf("what an encoder read: %+v, want %+v", got, before)
	}
	if got := tr.Snapshot().DoneBytes; got != 400+1000+1000+5000 {
		t.Errorf("%d bytes are done", got)
	}
}

func TestWorkCountsWhatIsSentAgain(t *testing.T) {
	tr, _ := clocked()
	tr.InitFiles([]string{"a"}, []int64{100})
	tr.SetStage(StageMoving, "")
	tr.SetFileBytes("a", 60, 100)
	tr.SetFileBytes("a", 0, 100) // it failed
	tr.SetFileBytes("a", 100, 100)
	if got := tr.Snapshot(); got.Work.Moved.Bytes != 160 || got.DoneBytes != 100 {
		t.Errorf("%d bytes moved, %d done", got.Work.Moved.Bytes, got.DoneBytes)
	}
	tr.ResetTransferPhase([]string{"a"}, []int64{100}, 100)
	tr.SetClock(nil) // the queue tries again
	tr.SetStage(StageMoving, "")
	tr.AddBytes(100)
	if got := tr.Snapshot(); got.Work.Moved.Bytes != 260 || got.DoneBytes != 100 {
		t.Errorf("tried again: %d bytes moved, %d done", got.Work.Moved.Bytes, got.DoneBytes)
	}
}

// A file of unknown size would make for a wrong saving.
func TestWorkCountsReencodedFiles(t *testing.T) {
	tr, _ := clocked()
	tr.reencoded(100, 40)
	tr.reencoded(0, 40)
	tr.reencoded(100, 0)
	tr.reencoded(50, 60)
	if got, want := tr.Snapshot().Work, (tally.Day{Encoded: 2, Before: 150, After: 100}); got != want {
		t.Errorf("%+v, want %+v", got, want)
	}
	(*Tracker)(nil).reencoded(1, 1)
}

func TestWorkKeepsTheFastest(t *testing.T) {
	for _, c := range []struct {
		bytes int64
		in    time.Duration
		top   int64
	}{
		{topBytes, 10 * time.Second, topBytes / 10},
		{topBytes - 1, 10 * time.Second, 0},  // too small to tell
		{topBytes, 10 * time.Millisecond, 0}, // it only filled a buffer
		{20 * topBytes, 40 * time.Second, topBytes / 2},
	} {
		tr, wait := clocked()
		tr.SetStage(StageStreaming, "")
		wait(c.in)
		tr.AddBytes(c.bytes)
		if got := tr.Snapshot().Work.Sent.Top; got != c.top {
			t.Errorf("%d bytes in %v: %d per second, want %d", c.bytes, c.in, got, c.top)
		}
	}
}
