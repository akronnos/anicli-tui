package transfer

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/traffic"
)

const (
	defaultRangeStragglerTimeout = 12 * time.Second
	maxRangeStragglerAborts      = 2
)

var rangeStragglerTimeoutNanos atomic.Int64

func init() {
	rangeStragglerTimeoutNanos.Store(int64(defaultRangeStragglerTimeout))
}

// GetRangeStragglerTimeout returns how long OrderedRangeReader waits for a
// head-of-line chunk while >=2 later chunks are already buffered before retrying it.
func GetRangeStragglerTimeout() time.Duration {
	d := time.Duration(rangeStragglerTimeoutNanos.Load())
	if d <= 0 {
		return defaultRangeStragglerTimeout
	}
	return d
}

// SetRangeStragglerTimeout overrides the straggler timeout (primarily for tests)
// and returns a restore function.
func SetRangeStragglerTimeout(d time.Duration) func() {
	if d <= 0 {
		d = defaultRangeStragglerTimeout
	}
	prev := rangeStragglerTimeoutNanos.Swap(int64(d))
	return func() {
		rangeStragglerTimeoutNanos.Store(prev)
	}
}

// RangeFetchFunc populates dst with the inclusive byte range [start, end].
// Wrapping a failure in FatalRangeError (or returning anitsu.ErrRangeIgnored)
// stops chunk retries immediately.
type RangeFetchFunc func(ctx context.Context, start, end int64, dst []byte) error

// FatalRangeError wraps non-retryable range fetch errors.
type FatalRangeError struct {
	Err error
}

func (e FatalRangeError) Error() string { return e.Err.Error() }
func (e FatalRangeError) Unwrap() error { return e.Err }

// OrderedRangeReader downloads a byte stream using N parallel Range goroutines
// into a strictly bounded RAM ring buffer and exposes the bytes sequentially via
// io.Reader (ideal for zero-disk tar streaming and fast remote restores).
type OrderedRangeReader struct {
	ctx       context.Context
	cancel    context.CancelFunc
	fetcher   RangeFetchFunc
	totalSize int64
	chunkSize int64
	// chunkStarts, when set, lists each chunk's first byte (ascending, from 0);
	// chunks then end where the next one starts instead of every chunkSize
	// bytes. It lets one reader span several files without a chunk crossing
	// from one file into the next.
	chunkStarts []int64
	threads     int
	maxSlots    int
	numChunks   int64
	tracker     *Tracker

	mu              sync.Mutex
	cond            *sync.Cond
	nextFetch       int64
	nextEmit        int64
	ready           map[int64][]byte
	inFlightCancel  map[int64]context.CancelFunc
	inFlightGen     map[int64]uint64
	nextGen         uint64
	attemptAborted  map[int64]bool
	stragglerAborts map[int64]int
	bufPool         chan []byte
	err             error
	started         bool
	closed          bool

	curBuf []byte
	curOff int
	wg     sync.WaitGroup
}

// NewOrderedRangeReader creates a bounded-RAM parallel HTTP Range reader over
// an Anitsu Cloud remote file.
func NewOrderedRangeReader(
	parent context.Context,
	client *anitsu.Client,
	remotePath string,
	totalSize int64,
	threads int,
	chunkSize int64,
	ramBudgetBytes int64,
	tracker *Tracker,
) *OrderedRangeReader {
	fetcher := func(reqCtx context.Context, start, end int64, dst []byte) error {
		return fetchRemoteRange(reqCtx, client, remotePath, totalSize, start, end, dst)
	}
	return NewFuncOrderedRangeReader(parent, totalSize, threads, chunkSize, ramBudgetBytes, tracker, fetcher)
}

// fetchRemoteRange reads bytes [start, end] of an Anitsu Cloud file of
// fileSize bytes into dst. A 200 reply (the server sent the whole file) is
// accepted only when the request covered the whole file anyway, as servers may
// answer that way; otherwise it reports anitsu.ErrRangeIgnored.
func fetchRemoteRange(ctx context.Context, client *anitsu.Client, remotePath string, fileSize, start, end int64, dst []byte) error {
	fetchCtx, fetchCancel := context.WithCancel(ctx)
	defer fetchCancel()

	resp, err := client.OpenDownload(fetchCtx, remotePath, start, end)
	if err != nil {
		return err
	}
	switch resp.StatusCode {
	case http.StatusPartialContent:
		if crStart, ok := anitsu.ParseContentRangeStart(resp.Header.Get("Content-Range")); !ok || crStart != start {
			_ = resp.Body.Close()
			return i18n.Errorf("unexpected Content-Range (%s)", resp.Header.Get("Content-Range"))
		}
	case http.StatusOK:
		wholeFile := start == 0 && end == fileSize-1 && (resp.ContentLength < 0 || resp.ContentLength == fileSize)
		if !wholeFile {
			_ = resp.Body.Close()
			return anitsu.ErrRangeIgnored
		}
	default:
		_ = resp.Body.Close()
		return i18n.Errorf("HTTP %d for range %d-%d", resp.StatusCode, start, end)
	}

	_, rerr := ReadFullWithIdleTimeout(fetchCtx, resp.Body, fetchCancel, dst, GetReadIdleTimeout())
	_ = resp.Body.Close()
	if errors.Is(rerr, ErrReadIdleTimeout) {
		client.CloseIdleDownloads()
	}
	return rerr
}

// newChunkTableRangeReader is NewFuncOrderedRangeReader with explicit chunk
// boundaries: chunkStarts lists each chunk's first byte (ascending, from 0)
// and every chunk ends where the next starts, the last at totalSize-1.
// chunkSize is the largest chunk; it sizes the slots and pooled buffers.
func newChunkTableRangeReader(
	parent context.Context,
	totalSize int64,
	chunkStarts []int64,
	threads int,
	chunkSize int64,
	ramBudgetBytes int64,
	tracker *Tracker,
	fetcher RangeFetchFunc,
) *OrderedRangeReader {
	return newOrderedRangeReader(parent, totalSize, chunkSize, chunkStarts, int64(len(chunkStarts)), threads, ramBudgetBytes, tracker, fetcher)
}

// chunkRange returns the inclusive byte range of chunk idx.
func (r *OrderedRangeReader) chunkRange(idx int64) (start, end int64) {
	if r.chunkStarts != nil {
		start = r.chunkStarts[idx]
		if idx+1 < int64(len(r.chunkStarts)) {
			return start, r.chunkStarts[idx+1] - 1
		}
		return start, r.totalSize - 1
	}
	start = idx * r.chunkSize
	end = start + r.chunkSize - 1
	if end >= r.totalSize {
		end = r.totalSize - 1
	}
	return start, end
}

// NewFuncOrderedRangeReader creates a bounded-RAM parallel Range reader backed
// by any RangeFetchFunc implementation (Anitsu HTTP, rclone serve http, etc.).
func NewFuncOrderedRangeReader(
	parent context.Context,
	totalSize int64,
	threads int,
	chunkSize int64,
	ramBudgetBytes int64,
	tracker *Tracker,
	fetcher RangeFetchFunc,
) *OrderedRangeReader {
	if chunkSize < 256*1024 {
		chunkSize = 256 * 1024
	}
	if totalSize > 0 && chunkSize > totalSize {
		chunkSize = totalSize
	}
	numChunks := int64(0)
	if totalSize > 0 {
		numChunks = (totalSize + chunkSize - 1) / chunkSize
	}
	return newOrderedRangeReader(parent, totalSize, chunkSize, nil, numChunks, threads, ramBudgetBytes, tracker, fetcher)
}

func newOrderedRangeReader(
	parent context.Context,
	totalSize int64,
	chunkSize int64,
	chunkStarts []int64,
	numChunks int64,
	threads int,
	ramBudgetBytes int64,
	tracker *Tracker,
	fetcher RangeFetchFunc,
) *OrderedRangeReader {
	if threads < 1 {
		threads = 1
	}
	if chunkSize < 1 {
		chunkSize = 1
	}
	maxSlots := max(int(ramBudgetBytes/chunkSize), threads, 2)
	if int64(maxSlots) > numChunks && numChunks > 0 {
		maxSlots = int(numChunks)
	}
	if int64(threads) > numChunks && numChunks > 0 {
		threads = int(numChunks)
	}

	ctx, cancel := context.WithCancel(parent)
	r := &OrderedRangeReader{
		ctx:             ctx,
		cancel:          cancel,
		fetcher:         fetcher,
		totalSize:       totalSize,
		chunkSize:       chunkSize,
		chunkStarts:     chunkStarts,
		threads:         threads,
		maxSlots:        maxSlots,
		numChunks:       numChunks,
		tracker:         tracker,
		ready:           make(map[int64][]byte, maxSlots),
		inFlightCancel:  make(map[int64]context.CancelFunc, threads),
		inFlightGen:     make(map[int64]uint64, threads),
		attemptAborted:  make(map[int64]bool, threads),
		stragglerAborts: make(map[int64]int, threads),
		bufPool:         make(chan []byte, maxSlots),
	}
	r.cond = sync.NewCond(&r.mu)
	return r
}

// Start launches the fetch workers now instead of on the first Read, so the
// ring fills while the caller is still busy with something else.
func (r *OrderedRangeReader) Start() {
	r.mu.Lock()
	if !r.started {
		r.start()
	}
	r.mu.Unlock()
}

func (r *OrderedRangeReader) start() {
	if r.started || r.numChunks == 0 {
		r.started = true
		return
	}
	r.started = true
	for i := 0; i < r.threads; i++ {
		r.wg.Add(1)
		go r.worker()
	}
}

var globalChunkPools sync.Map // map[int]*sync.Pool

func getChunkPool(size int) *sync.Pool {
	if p, ok := globalChunkPools.Load(size); ok {
		return p.(*sync.Pool)
	}
	pool := &sync.Pool{
		New: func() any {
			b := make([]byte, size)
			return &b
		},
	}
	actual, _ := globalChunkPools.LoadOrStore(size, pool)
	return actual.(*sync.Pool)
}

func (r *OrderedRangeReader) acquireBuf(size int) []byte {
	select {
	case b := <-r.bufPool:
		if cap(b) >= size {
			return b[:size]
		}
	default:
	}
	capSize := int(r.chunkSize)
	if size > capSize {
		capSize = size
	}
	bp := getChunkPool(capSize).Get().(*[]byte)
	return (*bp)[:size]
}

func (r *OrderedRangeReader) releaseBuf(b []byte) {
	if b == nil {
		return
	}
	full := b[:cap(b)]
	select {
	case r.bufPool <- full:
	default:
		if len(full) == int(r.chunkSize) {
			getChunkPool(len(full)).Put(&full)
		}
	}
}

func (r *OrderedRangeReader) worker() {
	defer r.wg.Done()
	if r.tracker != nil {
		r.tracker.AddActiveWorkers(1)
		defer r.tracker.AddActiveWorkers(-1)
	}

	for {
		r.mu.Lock()
		for !r.closed && r.err == nil && r.nextFetch < r.numChunks && (r.nextFetch-r.nextEmit) >= int64(r.maxSlots) {
			r.cond.Wait()
		}
		if r.closed || r.err != nil || r.nextFetch >= r.numChunks {
			r.mu.Unlock()
			return
		}
		chunkIdx := r.nextFetch
		r.nextFetch++
		r.mu.Unlock()

		start, end := r.chunkRange(chunkIdx)
		expected := int(end - start + 1)

		buf, err := r.fetchChunkWithRetry(chunkIdx, start, end, expected)
		r.mu.Lock()
		if err != nil {
			if r.err == nil {
				r.err = err
				r.cancel()
			}
			r.cond.Broadcast()
			r.mu.Unlock()
			return
		}
		if r.closed {
			r.releaseBuf(buf)
			r.mu.Unlock()
			return
		}
		r.ready[chunkIdx] = buf
		r.cond.Broadcast()
		r.mu.Unlock()
	}
}

func (r *OrderedRangeReader) fetchChunkWithRetry(chunkIdx, start, end int64, expected int) ([]byte, error) {
	buf := r.acquireBuf(expected)
	var (
		lastErr       error
		retryMsg      string
		prevStraggler bool
	)
	const maxAttempts = 8
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if r.ctx.Err() != nil {
			r.releaseBuf(buf)
			return nil, r.ctx.Err()
		}
		if r.tracker != nil && !r.tracker.WaitIfPaused(r.ctx.Done()) {
			r.releaseBuf(buf)
			return nil, context.Canceled
		}
		if attempt > 0 && !prevStraggler {
			SleepTransferBackoff(r.ctx, attempt-1)
			if r.ctx.Err() != nil {
				r.releaseBuf(buf)
				return nil, r.ctx.Err()
			}
			if r.tracker != nil && !r.tracker.WaitIfPaused(r.ctx.Done()) {
				r.releaseBuf(buf)
				return nil, context.Canceled
			}
		}
		prevStraggler = false

		attemptCtx, attemptCancel := context.WithCancel(r.ctx)
		r.mu.Lock()
		if r.closed || r.err != nil {
			r.mu.Unlock()
			attemptCancel()
			r.releaseBuf(buf)
			return nil, r.ctx.Err()
		}
		r.nextGen++
		gen := r.nextGen
		r.inFlightCancel[chunkIdx] = attemptCancel
		r.inFlightGen[chunkIdx] = gen
		// Wake Read so it re-arms the straggler guard for this attempt: a retry
		// (or a late first registration) can land once the ring is already
		// full, when no completed chunk will broadcast again.
		r.cond.Broadcast()
		r.mu.Unlock()

		rerr := r.fetcher(attemptCtx, start, end, buf[:expected])

		r.mu.Lock()
		if r.inFlightGen[chunkIdx] == gen {
			delete(r.inFlightCancel, chunkIdx)
			delete(r.inFlightGen, chunkIdx)
		}
		wasStraggler := r.attemptAborted[chunkIdx]
		delete(r.attemptAborted, chunkIdx)
		r.mu.Unlock()
		attemptCancel()

		if rerr == nil {
			if r.tracker != nil && retryMsg != "" {
				r.tracker.ClearActivity(retryMsg)
			}
			return buf[:expected], nil
		}
		if r.ctx.Err() != nil {
			r.releaseBuf(buf)
			return nil, r.ctx.Err()
		}
		var fatal FatalRangeError
		if errors.Is(rerr, anitsu.ErrRangeIgnored) || errors.As(rerr, &fatal) {
			r.releaseBuf(buf)
			if errors.As(rerr, &fatal) && fatal.Err != nil {
				return nil, fatal.Err
			}
			return nil, rerr
		}
		lastErr = rerr
		prevStraggler = wasStraggler
		if r.tracker != nil {
			reason := i18n.T("read error")
			if wasStraggler {
				reason = i18n.T("slow block")
			} else if errors.Is(rerr, ErrReadIdleTimeout) {
				reason = i18n.T("stalled connection")
			}
			retryMsg = i18n.F("↻ Block %d/%d: %s (try %d/%d)…", chunkIdx+1, r.numChunks, reason, attempt+2, maxAttempts)
			r.tracker.SetActivity(retryMsg)
		}
	}
	r.releaseBuf(buf)
	if lastErr == nil {
		lastErr = i18n.Error("couldn't download HTTP Range block")
	}
	return nil, lastErr
}

func (r *OrderedRangeReader) Read(p []byte) (int, error) {
	if r.totalSize == 0 {
		return 0, io.EOF
	}
	r.mu.Lock()
	if !r.started {
		r.start()
	}
	r.mu.Unlock()

	if r.curOff < len(r.curBuf) {
		n := copy(p, r.curBuf[r.curOff:])
		r.curOff += n
		if r.curOff == len(r.curBuf) {
			r.releaseBuf(r.curBuf)
			r.curBuf = nil
			r.curOff = 0
		}
		return n, nil
	}

	var (
		activeTimer *time.Timer
		activeIdx   int64 = -1
		activeGen   uint64
	)
	stopTimer := func() {
		if activeTimer != nil {
			activeTimer.Stop()
			activeTimer = nil
		}
		activeIdx = -1
		activeGen = 0
	}

	r.mu.Lock()
	for {
		if buf, ok := r.ready[r.nextEmit]; ok {
			delete(r.ready, r.nextEmit)
			r.nextEmit++
			r.cond.Broadcast()
			r.mu.Unlock()
			stopTimer()

			r.curBuf = buf
			r.curOff = 0
			n := copy(p, r.curBuf)
			r.curOff = n
			if r.curOff == len(r.curBuf) {
				r.releaseBuf(r.curBuf)
				r.curBuf = nil
				r.curOff = 0
			}
			return n, nil
		}
		if r.err != nil {
			err := r.err
			r.mu.Unlock()
			stopTimer()
			return 0, err
		}
		if r.nextEmit >= r.numChunks {
			r.mu.Unlock()
			stopTimer()
			return 0, io.EOF
		}
		if r.closed {
			r.mu.Unlock()
			stopTimer()
			return 0, context.Canceled
		}

		// Head-of-line straggler guard: if >=2 future chunks are already buffered
		// while nextEmit is stuck in flight, recycle that stuck socket after stragglerTimeout.
		waitedIdx := r.nextEmit
		curGen := r.inFlightGen[waitedIdx]
		if len(r.ready) >= 2 && curGen > 0 && r.inFlightCancel[waitedIdx] != nil && r.stragglerAborts[waitedIdx] < maxRangeStragglerAborts {
			if activeTimer == nil || activeIdx != waitedIdx || activeGen != curGen {
				stopTimer()
				activeIdx = waitedIdx
				activeGen = curGen
				targetIdx := waitedIdx
				targetGen := curGen
				var recycle func()
				recycle = func() {
					if after := GetRangeStragglerTimeout(); traffic.Stood(after) { // it had to be slow
						time.AfterFunc(after, recycle)
						return
					}
					r.mu.Lock()
					var cancelFn context.CancelFunc
					if !r.closed && r.err == nil && r.nextEmit == targetIdx && r.ready[targetIdx] == nil &&
						len(r.ready) >= 2 && r.inFlightGen[targetIdx] == targetGen && r.stragglerAborts[targetIdx] < maxRangeStragglerAborts {
						if fn := r.inFlightCancel[targetIdx]; fn != nil {
							r.stragglerAborts[targetIdx]++
							r.attemptAborted[targetIdx] = true
							cancelFn = fn
						}
					}
					r.mu.Unlock()
					if cancelFn != nil {
						if r.tracker != nil {
							r.tracker.SetActivity(i18n.F("↻ Block %d/%d is slow — opening a new connection…", targetIdx+1, r.numChunks))
						}
						cancelFn()
					}
				}
				activeTimer = time.AfterFunc(GetRangeStragglerTimeout(), recycle)
			}
		} else if curGen == 0 || len(r.ready) < 2 {
			stopTimer()
		}

		r.cond.Wait()
	}
}

func (r *OrderedRangeReader) Close() error {
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		r.cancel()
		for k, b := range r.ready {
			r.releaseBuf(b)
			delete(r.ready, k)
		}
		r.cond.Broadcast()
	}
	r.mu.Unlock()
	r.wg.Wait()
	if r.curBuf != nil {
		r.releaseBuf(r.curBuf)
		r.curBuf = nil
	}
	// Return pooled buffers back to the shared global pool for the next file.
	for {
		select {
		case b := <-r.bufPool:
			if cap(b) == int(r.chunkSize) {
				full := b[:cap(b)]
				getChunkPool(len(full)).Put(&full)
			}
		default:
			return nil
		}
	}
}
