package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/term"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/notify"
	"anicli-tui/internal/tally"
	"anicli-tui/internal/transfer"
)

// ProgressRenderer renders narrow-aware (down to 36 cols for 9:20 terminals)
// progress bars to stderr. Uses in-place ANSI redraw on TTY and concise log
// lines when piped.
type ProgressRenderer struct {
	mu       sync.Mutex
	out      io.Writer
	isTTY    bool
	lastRows int
	warned   bool // of snap.Caution
	finished bool
	last     transfer.Snapshot

	meter tally.Meter
	noted time.Time // when the statistics were told last
}

// noteEvery is how often the statistics are told what goes on.
const noteEvery = 5 * time.Minute

// shown is the transfer whose progress was shown last (nil: none, or its
// end was told already).
var shown atomic.Pointer[ProgressRenderer]

// sound is made on the terminal, if there is one.
var sound = func(title, text string) {
	s := notify.Sound{Out: io.Discard}
	if term.IsTerminal(int(os.Stderr.Fd())) {
		s.Out = os.Stderr
	}
	s.Play(title, text)
}

// ring makes a sound, as the transfer that was shown ended: with err, or well.
func ring(ctx context.Context, err error) {
	p := shown.Swap(nil)
	if p == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return
	}
	p.mu.Lock()
	snap := p.last
	p.mu.Unlock()
	if snap.Stage == "" { // it ended before it began
		return
	}
	sound(snap.Ended(err))
	if err != nil {
		_ = tally.Open().Add(tally.Day{Failed: 1})
	}
}

func NewProgressRenderer(out io.Writer) *ProgressRenderer {
	if out == nil {
		out = os.Stderr
	}
	isTTY := false
	if f, ok := out.(*os.File); ok {
		isTTY = term.IsTerminal(int(f.Fd()))
	}
	p := &ProgressRenderer{
		out:   out,
		isTTY: isTTY,
		noted: time.Now(),
	}
	shown.Store(p)
	return p
}

func (p *ProgressRenderer) terminalWidth() int {
	if f, ok := p.out.(*os.File); ok && p.isTTY {
		if w, _, err := term.GetSize(int(f.Fd())); err == nil && w > 0 {
			return w
		}
	}
	return 80
}

// Say prints a line at once, above the progress.
func (p *ProgressRenderer) Say(line string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.above(line)
}

func (p *ProgressRenderer) above(line string) {
	if p.lastRows > 0 {
		fmt.Fprintf(p.out, "\r\x1b[%dA\x1b[J", p.lastRows)
		p.lastRows = 0
	}
	fmt.Fprintln(p.out, line)
}

func (p *ProgressRenderer) Update(snap transfer.Snapshot) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finished {
		return
	}
	p.last = snap
	if time.Since(p.noted) >= noteEvery {
		p.noted = time.Now()
		_ = p.meter.Note(tally.Open(), snap.Work, false)
	}

	if snap.Caution != "" && !p.warned { // once: its numbers change all the time
		p.warned = true
		p.above(i18n.F("Warning: %s", snap.Caution))
	}

	w := p.terminalWidth()
	if w < 30 {
		w = 30
	}
	lines := FormatProgressLines(snap, w)

	if !p.isTTY {
		if snap.Stage == transfer.StageDone || snap.Stage == transfer.StageError || snap.Stage == transfer.StageCancelled {
			fmt.Fprintln(p.out, strings.Join(lines, " | "))
		}
		return
	}

	if p.lastRows > 0 {
		// Move up and clear previously rendered lines.
		fmt.Fprintf(p.out, "\r\x1b[%dA", p.lastRows)
	}
	for _, line := range lines {
		fmt.Fprintf(p.out, "\r\x1b[2K%s\n", line)
	}
	// Clear any extra leftover lines if height shrank.
	for i := len(lines); i < p.lastRows; i++ {
		fmt.Fprintf(p.out, "\r\x1b[2K\n")
	}
	if len(lines) < p.lastRows {
		fmt.Fprintf(p.out, "\x1b[%dA", p.lastRows-len(lines))
	}
	p.lastRows = len(lines)
}

func (p *ProgressRenderer) Finish(snap transfer.Snapshot) {
	p.Update(snap)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finished {
		return
	}
	p.finished = true
	if snap.Stage == transfer.StageDone {
		snap.Work.Done = 1
	}
	_ = p.meter.Note(tally.Open(), snap.Work, true)
	for _, w := range snap.Warnings {
		fmt.Fprintln(p.out, i18n.F("Warning: %s", w))
	}
}

// FormatProgressLines formats transfer progress cleanly for both 9:20 narrow
// terminals (36-59 cols) and desktop wide terminals (60+ cols).
func FormatProgressLines(snap transfer.Snapshot, width int) []string {
	pct := 0.0
	if snap.TotalBytes > 0 {
		pct = float64(snap.DoneBytes) / float64(snap.TotalBytes) * 100
		if pct > 100 {
			pct = 100
		}
	}

	speedStr := transfer.FormatSpeed(snap.SpeedBPS)
	avgStr := transfer.FormatSpeed(snap.AvgSpeedBPS)
	etaStr := transfer.FormatDuration(snap.ETA)
	elapsedStr := transfer.FormatElapsed(snap.Elapsed)
	bytesStr := fmt.Sprintf("%s/%s", transfer.FormatBytes(snap.DoneBytes), transfer.FormatBytes(snap.TotalBytes))
	filesStr := fmt.Sprintf("%d/%d", snap.DoneFiles, snap.TotalFiles)

	if width < 64 {
		// Compact 9:20 portrait layout (safe down to 36 cols)
		barW := width - 22
		if barW < 8 {
			barW = 8
		}
		bar := renderBar(pct, barW)
		l1 := truncateStr(fmt.Sprintf("[%s] %3.0f%% %s", bar, pct, speedStr), width)
		var l2 string
		if snap.Stage == transfer.StageDone {
			l2 = truncateStr(i18n.F("%s • %s • %s • Avg %s", filesStr, transfer.FormatBytes(snap.DoneBytes), elapsedStr, avgStr), width)
		} else {
			l2 = truncateStr(fmt.Sprintf("%s • %s • %s ETA %s", filesStr, bytesStr, elapsedStr, etaStr), width)
		}
		lines := []string{l1, l2}
		if snap.Activity != "" && snap.Stage != transfer.StageDone {
			lines = append(lines, truncateStr(snap.Activity, width))
		} else if snap.CurrentFile != "" && snap.Stage != transfer.StageDone {
			lines = append(lines, truncateStr("› "+snap.CurrentFile, width))
		} else if snap.Message != "" {
			lines = append(lines, truncateStr(i18n.T(snap.Stage)+": "+snap.Message, width))
		}
		return lines
	}

	// Wide layout
	barW := 24
	if width > 110 {
		barW = 32
	}
	bar := renderBar(pct, barW)
	var l1 string
	if snap.Stage == transfer.StageDone {
		l1 = truncateStr(i18n.F("[%s] %5.1f%% | %s | Avg %s | Time %s | %s files", bar, pct, transfer.FormatBytes(snap.DoneBytes), avgStr, elapsedStr, filesStr), width)
	} else {
		l1 = truncateStr(i18n.F("[%s] %5.1f%% | %s | %s (avg %s) | %s | ETA %s | %s files", bar, pct, bytesStr, speedStr, avgStr, elapsedStr, etaStr, filesStr), width)
	}
	info := i18n.T(snap.Stage)
	if snap.Activity != "" && snap.Stage != transfer.StageDone {
		info += ": " + snap.Activity
	} else if snap.CurrentFile != "" && snap.Stage != transfer.StageDone {
		info += ": " + snap.CurrentFile
	} else if snap.Message != "" {
		info += ": " + snap.Message
	}
	if snap.ActiveWorkers > 0 && snap.Stage != transfer.StageDone {
		info += i18n.F(" (%d connections)", snap.ActiveWorkers)
	}
	return []string{l1, truncateStr(info, width)}
}

func renderBar(pct float64, width int) string {
	if width < 4 {
		width = 4
	}
	filled := int((pct / 100.0) * float64(width))
	if filled < 0 {
		filled = 0
	}
	if filled > width {
		filled = width
	}
	return strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
}

func truncateStr(s string, maxCols int) string {
	if maxCols <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxCols {
		return s
	}
	if maxCols <= 1 {
		return "…"
	}
	return string(runes[:maxCols-1]) + "…"
}
