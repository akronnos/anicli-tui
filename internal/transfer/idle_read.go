package transfer

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"sync/atomic"
	"time"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/traffic"
)

// ErrReadIdleTimeout is returned when an HTTP response body produces zero bytes
// for longer than the configured idle-read watchdog timeout.
var ErrReadIdleTimeout = i18n.Error("read timed out (stalled connection)")

const defaultReadIdleTimeout = 25 * time.Second

var readIdleTimeoutNanos atomic.Int64

func init() {
	readIdleTimeoutNanos.Store(int64(defaultReadIdleTimeout))
}

// GetReadIdleTimeout returns the current per-read idle timeout for HTTP body reads.
func GetReadIdleTimeout() time.Duration {
	d := time.Duration(readIdleTimeoutNanos.Load())
	if d <= 0 {
		return defaultReadIdleTimeout
	}
	return d
}

// SetReadIdleTimeout overrides the per-read idle timeout (primarily for tests
// or custom tuning) and returns a restore function.
func SetReadIdleTimeout(d time.Duration) func() {
	if d <= 0 {
		d = defaultReadIdleTimeout
	}
	prev := readIdleTimeoutNanos.Swap(int64(d))
	return func() {
		readIdleTimeoutNanos.Store(prev)
	}
}

// ReadOnceWithIdleTimeout executes a single Read on body guarded by an idle
// watchdog. If no bytes arrive within timeout, cancelReq is invoked and body is
// closed to unblock Read immediately, returning ErrReadIdleTimeout. Before that,
// a transfer waits for its turn if players need the network. While they do, a
// torrent takes long for a piece, which is no sign of a stall.
func ReadOnceWithIdleTimeout(
	ctx context.Context,
	body io.ReadCloser,
	cancelReq context.CancelFunc,
	p []byte,
	timeout time.Duration,
) (int, error) {
	if timeout <= 0 {
		timeout = GetReadIdleTimeout()
	}
	may, came := traffic.Wait(ctx, len(p))
	if may < len(p) && ctx.Err() != nil {
		return 0, ctx.Err()
	}
	p = p[:may]
	var timedOut atomic.Bool
	read := make(chan struct{})
	timer := time.AfterFunc(timeout, func() {
		for ctx.Err() == nil && traffic.IsTransfer(ctx) && traffic.Stood(timeout) {
			select {
			case <-read:
			case <-ctx.Done():
			case <-time.After(timeout):
			}
			select {
			case <-read:
				return
			default:
			}
		}
		timedOut.Store(true)
		if cancelReq != nil {
			cancelReq()
		}
		_ = body.Close()
	})
	n, err := body.Read(p)
	timer.Stop()
	close(read)
	came(n)
	if n > 0 && err == nil {
		return n, nil
	}
	if err != nil && timedOut.Load() && ctx.Err() == nil {
		return n, ErrReadIdleTimeout
	}
	return n, err
}

// ReadFullWithIdleTimeout reads exactly len(buf) bytes from body, resetting the
// idle watchdog every time at least one byte arrives.
func ReadFullWithIdleTimeout(
	ctx context.Context,
	body io.ReadCloser,
	cancelReq context.CancelFunc,
	buf []byte,
	timeout time.Duration,
) (int, error) {
	total := 0
	for total < len(buf) {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		n, err := ReadOnceWithIdleTimeout(ctx, body, cancelReq, buf[total:], timeout)
		total += n
		if err != nil {
			if errors.Is(err, io.EOF) {
				if total == len(buf) {
					return total, nil
				}
				return total, io.ErrUnexpectedEOF
			}
			return total, err
		}
	}
	return total, nil
}

// SleepTransferBackoff sleeps with bounded exponential backoff + jitter, exiting
// immediately if ctx is canceled.
func SleepTransferBackoff(ctx context.Context, attempt int) {
	shift := attempt
	if shift > 5 {
		shift = 5
	}
	d := time.Duration(250*(1<<shift)) * time.Millisecond
	if d > 8*time.Second {
		d = 8 * time.Second
	}
	d += time.Duration(rand.IntN(200)) * time.Millisecond
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
