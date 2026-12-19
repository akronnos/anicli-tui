package transfer

import (
	"archive/tar"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"anicli-tui/internal/paths"
)

// When the prefetcher gives up on a later file while an earlier one is still
// being sent, the error must carry the later file's name: the transfer fails
// either way, but naming the file being sent would blame the wrong one.
func TestPlanRangeReaderTagsFailureWithItsFile(t *testing.T) {
	const mib = 1 << 20
	items := []paths.PlannedItem{
		{RemotePath: "a", RelPath: "Show/ep01.mkv", Size: 3 * mib},
		{RemotePath: "b", RelPath: "Show/ep02.mkv", Size: mib},
	}
	boom := errors.New("HTTP 404")
	// ep02 fails only once 2 MiB of ep01 are out, so the failure surfaces
	// while ep01 is mid-way (deterministically, whatever the scheduling).
	out := &gateWriter{at: 2 * mib, gate: make(chan struct{})}
	fetch := func(ctx context.Context, it paths.PlannedItem, start, end int64, dst []byte) error {
		if it.RemotePath == "b" {
			select {
			case <-out.gate:
			case <-ctx.Done():
				return ctx.Err()
			}
			return FatalRangeError{Err: boom}
		}
		if start >= 2*mib {
			<-ctx.Done() // ep01's last chunk is still in flight
			return ctx.Err()
		}
		for i := range dst {
			dst[i] = byte(start + int64(i))
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rr := newPlanRangeReaderFunc(ctx, items, 4, mib, 8*mib, nil, fetch)
	rr.Start()
	defer rr.Close()

	tw := tar.NewWriter(out)
	if err := tw.WriteHeader(&tar.Header{Name: items[0].RelPath, Size: items[0].Size, Mode: 0o644}); err != nil {
		t.Fatal(err)
	}
	written, err := copySharedToTar(ctx, rr, items[0], tw, make([]byte, 256<<10), nil)
	var se *spanFetchError
	if !errors.As(err, &se) || se.RelPath != "Show/ep02.mkv" || !errors.Is(err, boom) {
		t.Fatalf("err = %v, want ep02's fetch error tagged with its name", err)
	}
	if written != 2*mib {
		t.Fatalf("written = %d, want the %d bytes delivered before the failure", written, 2*mib)
	}
}

// gateWriter discards what it is given and closes gate once at bytes have
// gone through it.
type gateWriter struct {
	at   int64
	gate chan struct{}
	n    int64
	once sync.Once
}

func (g *gateWriter) Write(p []byte) (int, error) {
	g.n += int64(len(p))
	if g.n >= g.at {
		g.once.Do(func() { close(g.gate) })
	}
	return len(p), nil
}
