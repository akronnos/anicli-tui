package transfer

import (
	"context"
	"fmt"
	"time"

	"anicli-tui/internal/i18n"
)

// tooLongError ends what is waited for in vain. It is a
// context.DeadlineExceeded, so it may go better another time.
type tooLongError struct {
	after   time.Duration
	nothing bool // came in all that time
}

func (e *tooLongError) Error() string {
	after := fmt.Sprintf("%d min", int(e.after.Minutes()))
	if e.after < time.Minute {
		after = fmt.Sprintf("%d s", int(e.after.Seconds()))
	}
	if e.nothing {
		return i18n.F("it took too long: nothing came for %s", after)
	}
	return i18n.F("it took too long: more than %s", after)
}

func (e *tooLongError) Unwrap() error { return context.DeadlineExceeded }

// NoLongerThan returns a context that ends after d. Its context.Cause says so.
func NoLongerThan(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, d, &tooLongError{after: d})
}

// WhileItComes returns a context for reading what may be slow, like a torrent:
// it lasts for as long as came, which counts what was read, goes on, but no
// longer than most. Once it stood still for idle, the context ends. Its
// context.Cause says which of them it was.
func WhileItComes(ctx context.Context, came func() int64, idle, most time.Duration) (context.Context, context.CancelFunc) {
	ctx, stop := NoLongerThan(ctx, most)
	ctx, end := context.WithCancelCause(ctx)
	go func() {
		look := time.NewTicker(max(idle/50, time.Millisecond))
		defer look.Stop()
		last, since := came(), time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-look.C:
			}
			if n := came(); n != last {
				last, since = n, time.Now()
			} else if time.Since(since) >= idle {
				end(&tooLongError{after: idle, nothing: true})
				return
			}
		}
	}()
	return ctx, func() {
		end(context.Canceled)
		stop()
	}
}
