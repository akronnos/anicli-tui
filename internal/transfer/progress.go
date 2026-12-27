package transfer

import (
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/tally"
)

// Stage is what a transfer is at. It is compared as it is, and shown in the
// language in use.
type Stage = i18n.Text

const (
	StageIdle        Stage = "Waiting##stage"
	StageScanning    Stage = "Mapping"
	StageCovers      Stage = "Covers"
	StageTranscoding Stage = "Re-encod."
	StageRunning     Stage = "Transferring"
	StageStreaming   Stage = "Streaming"
	StageMoving      Stage = "Moving"
	StagePaused      Stage = "Paused##stage"
	StageDone        Stage = "Done##stage"
	StageCancelled   Stage = "Cancelled##stage"
	StageError       Stage = "Error##stage"
)

type FileProgress struct {
	Name   string
	Done   int64
	Total  int64
	Status string // "waiting", "running", "copying", "ok", "skipped", "error", "cancelled"
	Error  string
}

type Snapshot struct {
	Label         string
	Stage         Stage
	TotalBytes    int64
	DoneBytes     int64
	TotalFiles    int
	DoneFiles     int
	CurrentFile   string
	CurrentDone   int64
	CurrentTotal  int64
	SpeedBPS      float64
	AvgSpeedBPS   float64
	EncodePercent float64
	EncodeSpeed   string
	ETA           time.Duration
	Elapsed       time.Duration
	ActiveElapsed time.Duration
	ActiveWorkers int
	Files         []FileProgress
	Message       string
	Activity      string
	Warnings      []string
	Caution       string // a warning that holds for now
	Err           error
	Work          tally.Day // all that was done since the tracker was made
}

type speedSample struct {
	at   time.Time
	done int64
}

const (
	speedWindowDuration = 30 * time.Second
	speedStallCutoff    = 45 * time.Second
)

// Tracker aggregates thread-safe progress, sliding-window throughput, live
// activity notices, and pause/resume.
type Tracker struct {
	mu            sync.Mutex
	label         string
	stage         Stage
	prePause      Stage
	message       string
	activity      string
	notice        string // shown over activity until more than noticeAt is done
	noticeAt      int64
	warnings      []string
	caution       string
	err           error
	startedAt     time.Time
	transferAt    time.Time
	transcodeAt   time.Time
	finishedAt    time.Time
	pausedAt      time.Time
	pausedTotal   time.Duration
	lastProgAt    time.Time
	totalBytes    atomic.Int64
	doneBytes     atomic.Int64
	present       int64 // of doneBytes, what was there already
	totalFiles    atomic.Int64
	doneFiles     atomic.Int64
	activeWrk     atomic.Int64
	currentFile   string
	currentStatus string
	currentDone   int64
	currentTotal  int64
	transcodeFrac float64
	encodeSpeed   string
	encSpeedMult  float64
	encRemainSec  float64
	encEpTotalSec float64
	files         []FileProgress
	fileIdx       map[string]int

	// Sliding-window speed estimator (resilient to bursty Google Drive chunk PUTs)
	samples []speedSample
	nowFn   func() time.Time

	// For the statistics (work.go)
	way     Way
	passed  [ways]passed
	encoded tally.Day

	// Pause control
	paused atomic.Bool
	cond   *sync.Cond

	onUpdate func(Snapshot)
	lastEmit time.Time
}

func NewTracker(label string, onUpdate func(Snapshot)) *Tracker {
	now := time.Now()
	t := &Tracker{
		label:     label,
		stage:     StageIdle,
		startedAt: now,
		fileIdx:   make(map[string]int),
		samples:   []speedSample{{at: now, done: 0}},
		nowFn:     time.Now,
		onUpdate:  onUpdate,
	}
	t.cond = sync.NewCond(&t.mu)
	return t
}

// SetClock overrides the clock used by Tracker (for deterministic unit tests).
func (t *Tracker) SetClock(fn func() time.Time) {
	t.mu.Lock()
	if fn == nil {
		fn = time.Now
	}
	t.nowFn = fn
	now := fn()
	t.startedAt = now
	t.transferAt = time.Time{}
	t.finishedAt = time.Time{}
	t.pausedAt = time.Time{}
	t.pausedTotal = 0
	t.lastProgAt = time.Time{}
	t.samples = []speedSample{{at: now, done: t.doneBytes.Load()}}
	t.mu.Unlock()
}

func (t *Tracker) nowLocked() time.Time {
	if t.nowFn != nil {
		return t.nowFn()
	}
	return time.Now()
}

func (t *Tracker) SetStage(st Stage, msg string) {
	t.mu.Lock()
	now := t.nowLocked()
	t.stage = st
	t.notice = ""
	if msg != "" {
		t.message = msg
	}
	if (st == StageRunning || st == StageStreaming || st == StageMoving) && t.transferAt.IsZero() {
		t.transferAt = now
		t.samples = []speedSample{{at: now, done: t.doneBytes.Load()}}
	}
	if st == StageTranscoding && t.transcodeAt.IsZero() {
		t.transcodeAt = now
	}
	if st == StageDone || st == StageCancelled || st == StageError {
		if t.finishedAt.IsZero() {
			t.finishedAt = now
		}
		t.activity, t.caution = "", ""
		t.transcodeFrac = 0
		t.encodeSpeed = ""
		t.encSpeedMult = 0
		t.encRemainSec = 0
		t.encEpTotalSec = 0
	} else {
		// Transitioning into a new live phase (e.g. after pre-staging) must unfreeze
		// the finish clock so Elapsed, SpeedBPS, and AvgSpeedBPS reflect this phase.
		t.finishedAt = time.Time{}
	}
	t.mu.Unlock()
	t.EmitForce()
}

// SetNotice shows what rclone says, over the activity. It explains a wait, so
// it is over when the transfer goes on.
func (t *Tracker) SetNotice(text string) {
	t.mu.Lock()
	t.notice, t.noticeAt = text, t.doneBytes.Load()
	t.mu.Unlock()
	t.EmitThrottled()
}

// SetActivity sets a live status notice shown alongside transfer progress
// (e.g. Google Drive chunk uploads or retry notices).
func (t *Tracker) SetActivity(act string) {
	t.mu.Lock()
	if t.activity == act {
		t.mu.Unlock()
		return
	}
	t.activity = act
	t.mu.Unlock()
	t.EmitThrottled()
}

// Warn keeps a notice for the user that outlives the transfer, once each.
func (t *Tracker) Warn(warnings ...string) {
	t.mu.Lock()
	for _, w := range warnings {
		if !slices.Contains(t.warnings, w) {
			t.warnings = append(t.warnings, w)
		}
	}
	t.mu.Unlock()
}

// Caution shows a warning for as long as it holds: until another, or "".
func (t *Tracker) Caution(text string) {
	t.mu.Lock()
	same := t.caution == text
	t.caution = text
	t.mu.Unlock()
	if !same {
		t.EmitForce()
	}
}

// ClearActivity clears the live activity or notice only if it still matches
// expected.
func (t *Tracker) ClearActivity(expected string) {
	t.mu.Lock()
	if expected == "" || t.activity == expected {
		t.activity = ""
	}
	if expected == "" || t.notice == expected {
		t.notice = ""
	}
	t.mu.Unlock()
	t.EmitThrottled()
}

func (t *Tracker) SetError(err error) {
	t.mu.Lock()
	now := t.nowLocked()
	t.err = err
	if err != nil {
		t.stage = StageError
		t.message = err.Error()
		t.activity, t.notice, t.caution = "", "", ""
		if t.finishedAt.IsZero() {
			t.finishedAt = now
		}
	}
	t.mu.Unlock()
	t.EmitForce()
}

func (t *Tracker) InitFiles(names []string, sizes []int64) {
	t.mu.Lock()
	t.files = make([]FileProgress, len(names))
	t.fileIdx = make(map[string]int, len(names))
	var sum int64
	for i, n := range names {
		var sz int64
		if i < len(sizes) {
			sz = sizes[i]
		}
		sum += sz
		t.files[i] = FileProgress{Name: n, Total: sz, Status: "waiting"}
		t.fileIdx[n] = i
	}
	t.totalBytes.Store(sum)
	t.totalFiles.Store(int64(len(names)))
	t.mu.Unlock()
	t.EmitForce()
}

// RenameFile changes the name a file is listed under.
func (t *Tracker) RenameFile(from, to string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if i, ok := t.fileIdx[from]; ok && from != to {
		delete(t.fileIdx, from)
		t.fileIdx[to] = i
		t.files[i].Name = to
	}
}

func (t *Tracker) SetTotalBytes(total int64) {
	t.totalBytes.Store(total)
}

// ResetTransferPhase resets byte and file counters for a new transfer phase
// (for example, transitioning from local FFmpeg transcoding into stream upload).
func (t *Tracker) ResetTransferPhase(names []string, sizes []int64, totalBytes int64) {
	t.doneBytes.Store(0)
	t.doneFiles.Store(0)
	t.totalBytes.Store(totalBytes)
	t.mu.Lock()
	now := t.nowLocked()
	t.transferAt = time.Time{}
	t.finishedAt = time.Time{}
	t.pausedAt = time.Time{}
	t.pausedTotal = 0
	t.lastProgAt = time.Time{}
	t.present = 0
	t.err = nil
	t.currentFile = ""
	t.currentStatus = ""
	t.currentDone = 0
	t.currentTotal = 0
	t.transcodeFrac = 0
	t.encodeSpeed = ""
	t.encSpeedMult = 0
	t.encRemainSec = 0
	t.encEpTotalSec = 0
	t.activity, t.notice = "", ""
	t.samples = []speedSample{{at: now, done: 0}}
	if len(names) > 0 {
		t.files = make([]FileProgress, len(names))
		t.fileIdx = make(map[string]int, len(names))
		for i, n := range names {
			var sz int64
			if i < len(sizes) {
				sz = sizes[i]
			}
			t.files[i] = FileProgress{Name: n, Total: sz, Status: "waiting"}
			t.fileIdx[n] = i
		}
		t.totalFiles.Store(int64(len(names)))
	}
	t.mu.Unlock()
	t.EmitForce()
}

// AddBytes counts delta bytes as done, which came or went just now.
func (t *Tracker) AddBytes(delta int64) { t.add(delta, (*Tracker).passTimed) }

// add counts delta bytes as done, and pass, if any, for the statistics.
func (t *Tracker) add(delta int64, pass func(t *Tracker, n int64, now time.Time)) {
	if delta <= 0 {
		return
	}
	done := t.doneBytes.Add(delta)
	t.mu.Lock()
	now := t.nowLocked()
	if t.transferAt.IsZero() {
		t.transferAt = now
		t.samples = []speedSample{{at: now, done: done - delta}}
	}
	if pass != nil {
		pass(t, delta, now)
	}
	t.lastProgAt = now
	if len(t.samples) == 0 || now.Sub(t.samples[len(t.samples)-1].at) >= 1*time.Second {
		t.samples = append(t.samples, speedSample{at: now, done: done})
		t.pruneSamplesLocked(now)
	}
	t.mu.Unlock()
	t.EmitThrottled()
}

// AddPresent counts delta bytes as done that were there already, so they say
// nothing of the speed.
func (t *Tracker) AddPresent(delta int64) {
	if delta <= 0 {
		return
	}
	t.mu.Lock()
	t.present += delta
	t.doneBytes.Add(delta)
	for i := range t.samples {
		t.samples[i].done += delta
	}
	t.mu.Unlock()
	t.EmitThrottled()
}

// SetFileBytes sets how much of a file was transferred: less than before, when
// what failed starts over.
func (t *Tracker) SetFileBytes(name string, done, total int64) {
	t.mu.Lock()
	var before int64
	if i, ok := t.fileIdx[name]; ok {
		before = t.files[i].Done
	}
	if done < before {
		all := t.doneBytes.Add(done - before)
		t.samples = []speedSample{{at: t.nowLocked(), done: all}}
		t.noticeAt = min(t.noticeAt, all)
	}
	t.mu.Unlock()
	t.UpdateFile(name, done, total, "running", "")
	t.AddBytes(done - before)
}

func (t *Tracker) pruneSamplesLocked(now time.Time) {
	cutoff := now.Add(-speedWindowDuration)
	// Keep one sample just before cutoff so the sliding window stays ~30s wide.
	drop := 0
	for drop+1 < len(t.samples) && t.samples[drop+1].at.Before(cutoff) {
		drop++
	}
	if drop > 0 {
		t.samples = append(t.samples[:0], t.samples[drop:]...)
	}
}

func (t *Tracker) SetCurrentFile(name string, done, total int64) {
	t.mu.Lock()
	t.currentFile = name
	t.currentDone = done
	t.currentTotal = total
	if idx, ok := t.fileIdx[name]; ok {
		t.files[idx].Done = done
		if total > 0 {
			t.files[idx].Total = total
		}
		if t.files[idx].Status == "waiting" {
			t.files[idx].Status = "running"
		}
	}
	t.mu.Unlock()
	t.EmitThrottled()
}

func (t *Tracker) UpdateFile(name string, done, total int64, status string, errMsg string) {
	t.mu.Lock()
	if idx, ok := t.fileIdx[name]; ok {
		if done >= 0 {
			t.files[idx].Done = done
		}
		if total > 0 {
			t.files[idx].Total = total
		}
		if status != "" {
			t.files[idx].Status = status
		}
		t.files[idx].Error = errMsg
	}
	if status == "re-enc" {
		t.currentFile = name
		t.currentStatus = status
		t.currentDone = done
		t.currentTotal = total
		t.transcodeFrac = 0
		t.encodeSpeed = ""
		t.encSpeedMult = 0
		t.encRemainSec = 0
		t.encEpTotalSec = 0
	} else if status == "running" && (t.stage != StageTranscoding || t.currentStatus != "re-enc") {
		t.currentFile = name
		t.currentStatus = status
		t.currentDone = done
		t.currentTotal = total
	}
	t.mu.Unlock()
	t.EmitThrottled()
}

// SetTranscodeProgress updates live FFmpeg fraction [0..1), encode speed/ETA stats,
// and status activity line during StageTranscoding.
func (t *Tracker) SetTranscodeProgress(fileFrac, speedMult, remainSec, epTotalSec float64, encodeSpeed, activity string) {
	if fileFrac < 0 {
		fileFrac = 0
	} else if fileFrac > 0.995 {
		fileFrac = 0.995
	}
	t.mu.Lock()
	t.transcodeFrac = fileFrac
	if encodeSpeed != "" {
		t.encodeSpeed = encodeSpeed
	}
	if speedMult > 0 {
		t.encSpeedMult = speedMult
	}
	if remainSec >= 0 {
		t.encRemainSec = remainSec
	}
	if epTotalSec > 0 {
		t.encEpTotalSec = epTotalSec
	}
	if activity != "" {
		t.activity = activity
	}
	t.mu.Unlock()
	t.EmitThrottled()
}

func (t *Tracker) IncDoneFiles() {
	t.mu.Lock()
	t.transcodeFrac = 0
	t.encodeSpeed = ""
	t.encSpeedMult = 0
	t.encRemainSec = 0
	t.encEpTotalSec = 0
	t.currentStatus = ""
	t.mu.Unlock()
	t.doneFiles.Add(1)
	t.EmitForce()
}

func (t *Tracker) AddActiveWorkers(delta int64) {
	t.activeWrk.Add(delta)
}

func (t *Tracker) Pause() {
	t.paused.Store(true)
	t.mu.Lock()
	now := t.nowLocked()
	if t.stage == StageRunning || t.stage == StageStreaming || t.stage == StageMoving || t.stage == StageTranscoding {
		t.prePause = t.stage
		t.stage = StagePaused
		if t.pausedAt.IsZero() {
			t.pausedAt = now
		}
	}
	t.mu.Unlock()
	t.EmitForce()
}

func (t *Tracker) Resume() {
	t.paused.Store(false)
	t.mu.Lock()
	now := t.nowLocked()
	if !t.pausedAt.IsZero() {
		if now.After(t.pausedAt) {
			t.pausedTotal += now.Sub(t.pausedAt)
		}
		t.pausedAt = time.Time{}
	}
	if t.stage == StagePaused {
		if t.prePause != "" {
			t.stage = t.prePause
		} else {
			t.stage = StageRunning
		}
	}
	t.lastProgAt = now
	t.samples = []speedSample{{at: now, done: t.doneBytes.Load()}}
	t.cond.Broadcast()
	t.mu.Unlock()
	t.EmitForce()
}

func (t *Tracker) IsPaused() bool {
	return t.paused.Load()
}

// WaitIfPaused blocks while paused, returning false if doneCh is closed.
func (t *Tracker) WaitIfPaused(doneCh <-chan struct{}) bool {
	if !t.paused.Load() {
		return true
	}
	for t.paused.Load() {
		select {
		case <-doneCh:
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
	return true
}

func (t *Tracker) Snapshot() Snapshot {
	t.mu.Lock()
	defer t.mu.Unlock()

	done := t.doneBytes.Load()
	total := t.totalBytes.Load()

	now := t.nowLocked()
	refNow := now
	if !t.finishedAt.IsZero() {
		refNow = t.finishedAt
	}
	if t.finishedAt.IsZero() && (len(t.samples) == 0 || now.Sub(t.samples[len(t.samples)-1].at) >= 1*time.Second) {
		t.samples = append(t.samples, speedSample{at: now, done: done})
		t.pruneSamplesLocked(now)
	}

	elapsed := refNow.Sub(t.startedAt)
	if elapsed < 0 {
		elapsed = 0
	}
	activeElapsed := elapsed
	if !t.transferAt.IsZero() {
		activeElapsed = refNow.Sub(t.transferAt)
	}
	pausedDur := t.pausedTotal
	if !t.pausedAt.IsZero() && refNow.After(t.pausedAt) {
		pausedDur += refNow.Sub(t.pausedAt)
	}
	activeElapsed -= pausedDur
	if activeElapsed < 0 {
		activeElapsed = 0
	}

	var avgSpeed float64
	if moved := done - t.present; moved > 0 && activeElapsed.Seconds() >= 0.05 {
		avgSpeed = float64(moved) / activeElapsed.Seconds()
	}

	var speed float64
	inactive := t.stage == StagePaused || t.stage == StageCancelled || t.stage == StageError
	stalled := !t.lastProgAt.IsZero() && now.Sub(t.lastProgAt) >= speedStallCutoff
	if !inactive && done > 0 {
		if t.stage == StageDone {
			speed = avgSpeed
		} else if !stalled {
			// Primary: 30-second sliding window (does not collapse to 0 during
			// normal 5-25s Google Drive chunk uploads).
			if len(t.samples) > 0 {
				base := t.samples[0]
				dt := now.Sub(base.at).Seconds()
				db := done - base.done
				if dt >= 1.0 && db > 0 {
					speed = float64(db) / dt
				}
			}
			// Fallback during ramp-up or long (>30s, <45s) single-chunk upload.
			if speed == 0 && activeElapsed.Seconds() >= 0.25 {
				speed = avgSpeed
			}
		}
	}

	var eta time.Duration
	if speed > 1 && total > done && !inactive && t.stage != StageDone {
		eta = time.Duration(float64(total-done)/speed) * time.Second
	}

	var encPct float64
	if totalF := t.totalFiles.Load(); t.stage == StageTranscoding && totalF > 0 {
		doneF := t.doneFiles.Load()
		doneFrac := (float64(doneF) + t.transcodeFrac) / float64(totalF)
		if doneFrac > 1 {
			doneFrac = 1
		}
		encPct = doneFrac * 100

		var etaSpeed time.Duration
		if t.encEpTotalSec > 0 && t.encRemainSec >= 0 {
			remFactor := float64(max(0, totalF-doneF-1))
			if t.currentTotal > 0 && len(t.files) > 0 {
				var queuedBytes int64
				for _, f := range t.files {
					if f.Name == t.currentFile || f.Status == "ok" || f.Status == "skipped" || f.Status == "error" {
						continue
					}
					queuedBytes += f.Total
				}
				if queuedBytes >= 0 {
					remFactor = float64(queuedBytes) / float64(t.currentTotal)
				}
			}
			secTotal := t.encRemainSec + t.encEpTotalSec*remFactor
			if secTotal > 0 {
				etaSpeed = time.Duration(secTotal) * time.Second
			}
		}

		var etaObs time.Duration
		if doneFrac > 0.0005 && doneFrac < 1 && !t.transcodeAt.IsZero() {
			encElapsed := refNow.Sub(t.transcodeAt) - pausedDur
			if encElapsed >= 3*time.Second {
				etaObs = time.Duration(encElapsed.Seconds()*(1.0-doneFrac)/doneFrac) * time.Second
			}
		}

		// Use live FFmpeg speed ETA immediately from frame 1; once a whole file or >=5%
		// finishes, prefer the observed wall-clock rate which includes download overhead.
		switch {
		case (doneF > 0 || doneFrac >= 0.05) && etaObs > 0:
			eta = etaObs
		case etaSpeed > 0:
			eta = etaSpeed
		case etaObs > 0:
			eta = etaObs
		}
	}

	filesCopy := make([]FileProgress, len(t.files))
	copy(filesCopy, t.files)
	activity := t.activity
	if t.notice != "" && done <= t.noticeAt {
		activity = t.notice
	}

	return Snapshot{
		Label:         t.label,
		Stage:         t.stage,
		TotalBytes:    total,
		DoneBytes:     done,
		TotalFiles:    int(t.totalFiles.Load()),
		DoneFiles:     int(t.doneFiles.Load()),
		CurrentFile:   t.currentFile,
		CurrentDone:   t.currentDone,
		CurrentTotal:  t.currentTotal,
		SpeedBPS:      speed,
		AvgSpeedBPS:   avgSpeed,
		EncodePercent: encPct,
		EncodeSpeed:   t.encodeSpeed,
		ETA:           eta,
		Elapsed:       elapsed,
		ActiveElapsed: activeElapsed,
		ActiveWorkers: int(t.activeWrk.Load()),
		Files:         filesCopy,
		Message:       t.message,
		Activity:      activity,
		Warnings:      slices.Clone(t.warnings),
		Caution:       t.caution,
		Err:           t.err,
		Work:          t.workLocked(),
	}
}

func (t *Tracker) EmitThrottled() {
	if t.onUpdate == nil {
		return
	}
	t.mu.Lock()
	if time.Since(t.lastEmit) < 100*time.Millisecond {
		t.mu.Unlock()
		return
	}
	t.lastEmit = time.Now()
	t.mu.Unlock()
	t.onUpdate(t.Snapshot())
}

func (t *Tracker) EmitForce() {
	if t.onUpdate == nil {
		return
	}
	t.mu.Lock()
	t.lastEmit = time.Now()
	t.mu.Unlock()
	t.onUpdate(t.Snapshot())
}

// Ended says in a few words how the transfer ended: with err, or well.
func (s Snapshot) Ended(err error) (title, text string) {
	if err != nil {
		return i18n.T("Transfer failed"), s.Label + ": " + err.Error()
	}
	text = s.Label
	if s.DoneFiles > 0 && s.DoneBytes > 0 {
		text += i18n.F(" · %d file(s), %s", s.DoneFiles, FormatBytes(s.DoneBytes))
	}
	return i18n.T("Transfer done"), text
}

func FormatBytes(b int64) string {
	if b < 0 {
		return "0 B"
	}
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit && exp < 4; n /= unit {
		div *= unit
		exp++
	}
	suffixes := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	return fmt.Sprintf("%.1f %s", float64(b)/float64(div), suffixes[exp])
}

func FormatSpeed(bps float64) string {
	if bps <= 0 {
		return "0 B/s"
	}
	return FormatBytes(int64(bps)) + "/s"
}

func FormatDuration(d time.Duration) string {
	if d <= 0 {
		return "--:--"
	}
	s := int(d.Seconds())
	h := s / 3600
	m := (s % 3600) / 60
	sec := s % 60
	if h > 0 {
		return fmt.Sprintf("%dh%02dm%02ds", h, m, sec)
	}
	return fmt.Sprintf("%02d:%02d", m, sec)
}

// FormatElapsed formats elapsed durations cleanly, displaying tenths of a second
// when under 1s instead of "00:00".
func FormatElapsed(d time.Duration) string {
	if d <= 0 {
		return "00:00"
	}
	if d < time.Second {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return FormatDuration(d)
}
