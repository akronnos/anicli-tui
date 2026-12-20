package inspect

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// blockRecorder serves data as a fetch callback and counts fetches per block.
type blockRecorder struct {
	data      []byte
	blockSize int64
	mu        sync.Mutex
	fetched   map[int64]int
}

func newBlockRecorder(blocks int, blockSize int64) *blockRecorder {
	data := make([]byte, int64(blocks)*blockSize)
	for i := range data {
		data[i] = byte(i*7 + i>>11)
	}
	return &blockRecorder{data: data, blockSize: blockSize, fetched: map[int64]int{}}
}

func (r *blockRecorder) fetch(ctx context.Context, p []byte, off int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	r.mu.Lock()
	r.fetched[off/r.blockSize]++
	r.mu.Unlock()
	return copy(p, r.data[off:]), nil
}

func (r *blockRecorder) count(blk int64) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fetched[blk]
}

func (r *blockRecorder) waitFor(t *testing.T, blk int64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for r.count(blk) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("block %d was never fetched", blk)
		}
		time.Sleep(time.Millisecond)
	}
}

// ffprobe reads a file's head in order (fonts and all); a bound reader
// fetches ahead of it, doubling how far each block read in a row, and a
// jump elsewhere starts over.
func TestBoundBufferedBlockReaderAtReadsAheadOfSequentialReads(t *testing.T) {
	const bs = 64 << 10
	rec := newBlockRecorder(32, bs)
	ra := NewBufferedBlockFuncReaderAt(int64(len(rec.data)), bs, 16, rec.fetch).Bind(context.Background(), 8)

	buf := make([]byte, 4096)
	for blk := int64(0); blk < 4; blk++ {
		if _, err := ra.ReadAt(buf, blk*bs+100); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(buf, rec.data[blk*bs+100:blk*bs+100+4096]) {
			t.Fatalf("block %d: wrong bytes", blk)
		}
	}
	// Blocks 1, 2 and 3 read in a row asked for 2, 4 and then 8 blocks ahead.
	rec.waitFor(t, 3+8)
	time.Sleep(20 * time.Millisecond)
	if n := rec.count(3 + 9); n != 0 {
		t.Fatalf("read-ahead went past 8 blocks: block 12 fetched %d times", n)
	}

	if _, err := ra.ReadAt(buf, 20*bs); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if n := rec.count(21); n != 0 {
		t.Fatalf("a jump must reset read-ahead, but block 21 was fetched %d times", n)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for blk, n := range rec.fetched {
		if n != 1 {
			t.Errorf("block %d fetched %d times, want once", blk, n)
		}
	}
}

// ffprobe drops a connection whenever it seeks. On a bound reader that
// must not cancel the fetch in flight: the next read of the block gets it
// without fetching it again.
func TestBoundBufferedBlockReaderAtKeepsFetchWhenReaderGivesUp(t *testing.T) {
	const bs = 64 << 10
	rec := newBlockRecorder(4, bs)
	gate := make(chan struct{})
	var calls atomic.Int64
	ra := NewBufferedBlockFuncReaderAt(int64(len(rec.data)), bs, 4, func(ctx context.Context, p []byte, off int64) (int, error) {
		calls.Add(1)
		select {
		case <-gate:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		return rec.fetch(ctx, p, off)
	}).Bind(context.Background(), 0)

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := ra.ReadAtContext(ctx, make([]byte, 512), 0)
		errCh <- err
	}()
	for calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled read returned %v, want context.Canceled", err)
	}
	close(gate)

	buf := make([]byte, 512)
	if _, err := ra.ReadAtContext(context.Background(), buf, 1000); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf, rec.data[1000:1512]) {
		t.Fatal("wrong bytes after the fetch finished")
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("block 0 fetched %d times, want once", n)
	}

	// Reads on a reader whose bound context ended fail with its error.
	life, stop := context.WithCancel(context.Background())
	ended := NewBufferedBlockFuncReaderAt(int64(len(rec.data)), bs, 4, rec.fetch).Bind(life, 2)
	stop()
	if _, err := ended.ReadAt(buf, 2*bs); !errors.Is(err, context.Canceled) {
		t.Fatalf("read after the bound context ended returned %v, want context.Canceled", err)
	}
}

// Blocks fetched ahead (a file's tail, read-ahead) outlive blocks already
// read, so a probe that seeks to them later finds them cached.
func TestBufferedBlockReaderAtEvictsReadBlocksBeforeUnreadOnes(t *testing.T) {
	const bs = 64 << 10
	rec := newBlockRecorder(10, bs)
	ra := NewBufferedBlockFuncReaderAt(int64(len(rec.data)), bs, 3, rec.fetch)

	ctx := context.Background()
	ra.PrefetchRange(ctx, 9*bs, bs)
	rec.waitFor(t, 9)
	time.Sleep(5 * time.Millisecond) // let the fetch store the block

	buf := make([]byte, 64)
	for blk := int64(0); blk < 4; blk++ {
		if _, err := ra.ReadAt(buf, blk*bs); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ra.ReadAt(buf, 9*bs+5); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf, rec.data[9*bs+5:9*bs+5+64]) {
		t.Fatal("wrong tail bytes")
	}
	if n := rec.count(9); n != 1 {
		t.Fatalf("prefetched tail block fetched %d times, want once (evicted before it was read)", n)
	}
	// Block 0, read first, made room.
	if _, err := ra.ReadAt(buf, 0); err != nil {
		t.Fatal(err)
	}
	if n := rec.count(0); n != 2 {
		t.Fatalf("block 0 fetched %d times, want twice (evicted once read)", n)
	}
}
