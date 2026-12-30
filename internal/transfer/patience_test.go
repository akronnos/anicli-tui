package transfer

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// What goes on coming is waited for past the time in which nothing may come.
func TestWhileItComes(t *testing.T) {
	const idle = 200 * time.Millisecond
	var came atomic.Int64
	ctx, stop := WhileItComes(t.Context(), came.Load, idle, time.Minute)
	defer stop()
	for start := time.Now(); time.Since(start) < 4*idle; time.Sleep(idle / 10) {
		came.Add(1)
		if ctx.Err() != nil {
			t.Fatalf("ended after %s, while it came: %v", time.Since(start), context.Cause(ctx))
		}
	}
	last := time.Now()
	<-ctx.Done()
	if took := time.Since(last); took < idle/2 {
		t.Errorf("ended %s after the last of it", took)
	}
	err := context.Cause(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || err.Error() != "it took too long: nothing came for 0 s" {
		t.Errorf("%v", err)
	}

	// Not for ever, though.
	ctx, stop = WhileItComes(t.Context(), func() int64 { return came.Add(1) }, idle, 3*idle)
	defer stop()
	<-ctx.Done()
	if err := context.Cause(ctx); !errors.Is(err, context.DeadlineExceeded) || err.Error() != "it took too long: more than 0 s" {
		t.Errorf("%v", err)
	}

	// Who stops it isn't told that it took too long.
	parent, cancel := context.WithCancel(t.Context())
	ctx, stop = WhileItComes(parent, came.Load, time.Minute, time.Minute)
	defer stop()
	cancel()
	<-ctx.Done()
	if err := context.Cause(ctx); !errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("%v", err)
	}
	if got := (&tooLongError{after: 3 * time.Minute, nothing: true}).Error(); got != "it took too long: nothing came for 3 min" {
		t.Error(got)
	}
}
