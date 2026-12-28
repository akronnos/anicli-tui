package anitsu

import (
	"testing"
	"time"
)

// Some go at once, and the rest as often as the cloud answers.
func TestPace(t *testing.T) {
	var p pace
	now := time.Now()
	for i := range 30 {
		turn, until := p.next(now)
		wait := max(turn.Sub(now), 0)
		if want := time.Duration(max(i+1-paceBurst, 0)) * paceEvery; wait != want || !until.IsZero() {
			t.Fatalf("number %d waits %v, want %v", i, wait, want)
		}
	}
	if turn, _ := p.next(now.Add(time.Minute)); turn.After(now.Add(time.Minute)) {
		t.Errorf("after a while, it waits until %v", turn)
	}
	p.pause(time.Hour)
	p.pause(time.Second) // another that was told less
	if _, until := p.next(time.Now()); time.Until(until) < 59*time.Minute {
		t.Errorf("paused until %v", until)
	}
}
