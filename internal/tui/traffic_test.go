package tui

import (
	"context"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/config"
	"anicli-tui/internal/traffic"
	"anicli-tui/internal/transfer"
)

// Transfers stand back for players, which playing itself doesn't, and say why
// they are slow.
func TestTransfersStandBackForPlayers(t *testing.T) {
	const slow = "Slowly: the player waits for data"
	m := muxTestModel(t, 42, 37)
	isTransfer, end := make(chan bool), make(chan struct{})
	job := m.enqueueJob("download", "↓ Show", func(ctx context.Context, j *TransferJob) {
		j.Tracker.SetStage(transfer.StageRunning, "")
		isTransfer <- traffic.IsTransfer(ctx)
		<-end
	})
	if !<-isTransfer {
		t.Error("a download doesn't stand back")
	}
	_, ctx := m.addJob(jobKindPlay, "▶ Other")
	if traffic.IsTransfer(ctx) {
		t.Error("what is played stands back")
	}
	m.tab = TabTransfers
	if v := screen(m); strings.Contains(v, slow) {
		t.Errorf("says it is slow:\n%s", v)
	}
	goOn := traffic.Force(true)
	for _, h := range []int{37, 21} { // with the keyboard closed and open
		m.height = h
		if v := screen(m); strings.Count(v, slow) != 1 {
			t.Errorf("doesn't say once why it is slow, in %d rows:\n%s", h, v)
		}
	}
	job.Tracker.Pause()
	if v := screen(m); strings.Contains(v, slow) {
		t.Errorf("a paused one says it is slow:\n%s", v)
	}
	close(end)
	waitUntil(t, "the end of the download", func() bool {
		m.jobsMu.Lock()
		defer m.jobsMu.Unlock()
		return job.Done
	})

	goOn()

	player := traffic.Play("ep", nil)
	defer player.Close()
	defer player.Wait(0)(0) // it gets nothing
	m.tab = TabSettings
	m.cfgCur = slices.IndexFunc(m.configRows(), func(r cfgRow) bool { return r.key == "player_first" })
	for _, want := range []bool{false, true} {
		m.handleSettingsKey("enter")
		if s, err := config.Load(); err != nil || s.PlayerFirst != want || m.settings.PlayerFirst != want {
			t.Errorf("saved %v, now %v, not %v (%v)", s.PlayerFirst, m.settings.PlayerFirst, want, err)
		}
		waitUntil(t, "the change to count", func() bool { return traffic.StandingBack() == want })
	}
}
