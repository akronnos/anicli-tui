package anitsu

import (
	"context"
	"math"
	"net/http"
	"sync"
	"time"

	"anicli-tui/internal/i18n"
)

// The cloud lists some ten folders a second, and sixty a minute: to more it
// says 429. The OST of one anime may have more folders than that, so who lists
// them waits for its turn, and for as long as the cloud says, together with
// whoever else is asking.
const (
	paceEvery   = 110 * time.Millisecond // between two questions, when there are many
	paceBurst   = 12                     // how many may go at once before that
	maxPause    = 2 * time.Minute        // longer than this isn't waited for
	maxRefusals = 5                      // of the same question
)

type pace struct {
	mu   sync.Mutex
	turn time.Time // the last one that was given
	shut time.Time // the cloud wants no question before
}

// next gives a turn, which may be over already, unless the cloud wants none
// before until.
func (p *pace) next(now time.Time) (turn, until time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.shut.After(now) {
		return time.Time{}, p.shut
	}
	if first := now.Add(-paceBurst * paceEvery); p.turn.Before(first) {
		p.turn = first
	}
	p.turn = p.turn.Add(paceEvery)
	return p.turn, time.Time{}
}

// pause keeps every question back for d.
func (p *pace) pause(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if until := time.Now().Add(d); until.After(p.shut) {
		p.shut = until
	}
}

func (p *pace) isShut() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.shut.After(time.Now())
}

// wait returns when it is the turn of a question. It doesn't wait for what ctx
// has no time for.
func (p *pace) wait(ctx context.Context) error {
	for {
		turn, until := p.next(time.Now())
		if until.IsZero() {
			if err := sleep(ctx, time.Until(turn)); err != nil || !p.isShut() {
				return err
			}
			continue
		}
		if end, ok := ctx.Deadline(); ok && end.Before(until) {
			return &StatusError{Status: http.StatusTooManyRequests}
		}
		if err := sleepTelling(ctx, until); err != nil {
			return err
		}
	}
}

// Paused is how long the cloud still wants no question.
func (c *Client) Paused() time.Duration {
	c.pace.mu.Lock()
	defer c.pace.mu.Unlock()
	return max(time.Until(c.pace.shut), 0)
}

// AboutWait says that the cloud makes who asks it wait.
func AboutWait(left time.Duration) string {
	return i18n.F("The cloud asks to wait: %d s…", int(math.Ceil(left.Seconds())))
}

type tellsWait struct{}

// OnWait has tell called every second while the cloud makes what is asked with
// the context wait: with what is left of it, and with 0 once it goes on.
// Several may wait at once.
func OnWait(ctx context.Context, tell func(left time.Duration)) context.Context {
	return context.WithValue(ctx, tellsWait{}, tell)
}

func sleepTelling(ctx context.Context, until time.Time) error {
	tell, _ := ctx.Value(tellsWait{}).(func(time.Duration))
	left := time.Until(until)
	if tell == nil || left < time.Second {
		return sleep(ctx, left)
	}
	for ; left > 0; left = time.Until(until) {
		tell(left)
		if err := sleep(ctx, min(left, time.Second)); err != nil {
			return err
		}
	}
	tell(0)
	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
