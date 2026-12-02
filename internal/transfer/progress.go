package transfer

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

type Stage string

const (
	StageIdle      Stage = "Aguardando"
	StageScanning  Stage = "Mapeando"
	StageCovers    Stage = "Capas"
	StageRunning   Stage = "Transferindo"
	StageStreaming Stage = "Transmitindo"
	StagePaused    Stage = "Pausado"
	StageDone      Stage = "Concluído"
	StageCancelled Stage = "Cancelado"
	StageError     Stage = "Erro"
)

type FileProgress struct {
	Name   string
	Done   int64
	Total  int64
	Status string // "fila", "baixando", "ok", "pulado", "erro"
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
	ETA           time.Duration
	Elapsed       time.Duration
	ActiveWorkers int
	Files         []FileProgress
	Message       string
	Err           error
}

// Tracker aggregates thread-safe progress, rolling throughput, and pause/resume.
type Tracker struct {
	mu           sync.Mutex
	label        string
	stage        Stage
	message      string
	err          error
	startedAt    time.Time
	totalBytes   atomic.Int64
	doneBytes    atomic.Int64
	totalFiles   atomic.Int64
	doneFiles    atomic.Int64
	activeWrk    atomic.Int64
	currentFile  string
	currentDone  int64
	currentTotal int64
	files        []FileProgress
	fileIdx      map[string]int

	// Rolling speed estimator
	lastSampleAt   time.Time
	lastSampleDone int64
	ewmaBPS        float64

	// Pause control
	paused atomic.Bool
	cond   *sync.Cond

	onUpdate func(Snapshot)
	lastEmit time.Time
}

func NewTracker(label string, onUpdate func(Snapshot)) *Tracker {
	now := time.Now()
	t := &Tracker{
		label:        label,
		stage:        StageIdle,
		startedAt:    now,
		lastSampleAt: now,
		fileIdx:      make(map[string]int),
		onUpdate:     onUpdate,
	}
	t.cond = sync.NewCond(&t.mu)
	return t
}

func (t *Tracker) SetStage(st Stage, msg string) {
	t.mu.Lock()
	t.stage = st
	if msg != "" {
		t.message = msg
	}
	t.mu.Unlock()
	t.EmitForce()
}

func (t *Tracker) SetError(err error) {
	t.mu.Lock()
	t.err = err
	if err != nil {
		t.stage = StageError
		t.message = err.Error()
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
		t.files[i] = FileProgress{Name: n, Total: sz, Status: "fila"}
		t.fileIdx[n] = i
	}
	t.totalBytes.Store(sum)
	t.totalFiles.Store(int64(len(names)))
	t.mu.Unlock()
	t.EmitForce()
}

func (t *Tracker) SetTotalBytes(total int64) {
	t.totalBytes.Store(total)
}

func (t *Tracker) AddBytes(delta int64) {
	if delta <= 0 {
		return
	}
	t.doneBytes.Add(delta)
	t.EmitThrottled()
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
		if t.files[idx].Status == "fila" {
			t.files[idx].Status = "baixando"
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
	if status == "baixando" {
		t.currentFile = name
		t.currentDone = done
		t.currentTotal = total
	}
	t.mu.Unlock()
	t.EmitThrottled()
}

func (t *Tracker) IncDoneFiles() {
	t.doneFiles.Add(1)
	t.EmitForce()
}

func (t *Tracker) AddActiveWorkers(delta int64) {
	t.activeWrk.Add(delta)
}

func (t *Tracker) Pause() {
	t.paused.Store(true)
	t.mu.Lock()
	if t.stage == StageRunning || t.stage == StageStreaming {
		t.stage = StagePaused
	}
	t.mu.Unlock()
	t.EmitForce()
}

func (t *Tracker) Resume() {
	t.paused.Store(false)
	t.mu.Lock()
	if t.stage == StagePaused {
		t.stage = StageRunning
	}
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
	now := time.Now()
	done := t.doneBytes.Load()
	total := t.totalBytes.Load()

	t.mu.Lock()
	defer t.mu.Unlock()

	dt := now.Sub(t.lastSampleAt).Seconds()
	if dt >= 0.2 {
		inst := float64(done-t.lastSampleDone) / dt
		if inst < 0 {
			inst = 0
		}
		if t.ewmaBPS == 0 {
			t.ewmaBPS = inst
		} else {
			t.ewmaBPS = 0.35*inst + 0.65*t.ewmaBPS
		}
		t.lastSampleAt = now
		t.lastSampleDone = done
	}

	speed := t.ewmaBPS
	elapsed := now.Sub(t.startedAt)
	if speed == 0 && elapsed.Seconds() > 0.5 && done > 0 {
		speed = float64(done) / elapsed.Seconds()
	}

	var eta time.Duration
	if speed > 1 && total > done {
		eta = time.Duration(float64(total-done)/speed) * time.Second
	}

	filesCopy := make([]FileProgress, len(t.files))
	copy(filesCopy, t.files)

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
		ETA:           eta,
		Elapsed:       elapsed,
		ActiveWorkers: int(t.activeWrk.Load()),
		Files:         filesCopy,
		Message:       t.message,
		Err:           t.err,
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
