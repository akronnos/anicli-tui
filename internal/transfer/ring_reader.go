package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"

	"anicli-tui/internal/anitsu"
)

// OrderedRangeReader downloads a remote file using N parallel HTTP Range
// goroutines into a strictly bounded RAM ring buffer and exposes the bytes
// sequentially via io.Reader (ideal for zero-disk tar streaming).
type OrderedRangeReader struct {
	ctx        context.Context
	cancel     context.CancelFunc
	client     *anitsu.Client
	remotePath string
	totalSize  int64
	chunkSize  int64
	threads    int
	maxSlots   int
	numChunks  int64
	tracker    *Tracker

	mu        sync.Mutex
	cond      *sync.Cond
	nextFetch int64
	nextEmit  int64
	ready     map[int64][]byte
	bufPool   chan []byte
	err       error
	started   bool
	closed    bool

	curBuf []byte
	curOff int
	wg     sync.WaitGroup
}

// NewOrderedRangeReader creates a bounded-RAM parallel HTTP Range reader.
// ramBudgetBytes caps the maximum simultaneously buffered chunks in memory.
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
	if threads < 1 {
		threads = 1
	}
	if chunkSize < 256*1024 {
		chunkSize = 256 * 1024
	}
	if totalSize > 0 && chunkSize > totalSize {
		chunkSize = totalSize
	}
	maxSlots := int(ramBudgetBytes / chunkSize)
	if maxSlots < threads {
		maxSlots = threads
	}
	if maxSlots < 2 {
		maxSlots = 2
	}
	numChunks := int64(0)
	if totalSize > 0 {
		numChunks = (totalSize + chunkSize - 1) / chunkSize
	}
	if int64(maxSlots) > numChunks && numChunks > 0 {
		maxSlots = int(numChunks)
	}
	if int64(threads) > numChunks && numChunks > 0 {
		threads = int(numChunks)
	}

	ctx, cancel := context.WithCancel(parent)
	r := &OrderedRangeReader{
		ctx:        ctx,
		cancel:     cancel,
		client:     client,
		remotePath: remotePath,
		totalSize:  totalSize,
		chunkSize:  chunkSize,
		threads:    threads,
		maxSlots:   maxSlots,
		numChunks:  numChunks,
		tracker:    tracker,
		ready:      make(map[int64][]byte, maxSlots),
		bufPool:    make(chan []byte, maxSlots),
	}
	r.cond = sync.NewCond(&r.mu)
	return r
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

		start := chunkIdx * r.chunkSize
		end := start + r.chunkSize - 1
		if end >= r.totalSize {
			end = r.totalSize - 1
		}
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
		lastErr  error
		retryMsg string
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
		if attempt > 0 {
			sleepTransferBackoff(r.ctx, attempt-1)
			if r.ctx.Err() != nil {
				r.releaseBuf(buf)
				return nil, r.ctx.Err()
			}
			if r.tracker != nil && !r.tracker.WaitIfPaused(r.ctx.Done()) {
				r.releaseBuf(buf)
				return nil, context.Canceled
			}
		}

		reqCtx, reqCancel := context.WithCancel(r.ctx)
		resp, err := r.client.OpenDownload(reqCtx, r.remotePath, start, end)
		if err != nil {
			reqCancel()
			if r.ctx.Err() != nil {
				r.releaseBuf(buf)
				return nil, r.ctx.Err()
			}
			lastErr = err
			if r.tracker != nil {
				retryMsg = fmt.Sprintf("↻ Reconectando bloco %d/%d (tentativa %d/%d)…", chunkIdx+1, r.numChunks, attempt+2, maxAttempts)
				r.tracker.SetActivity(retryMsg)
			}
			continue
		}
		if resp.StatusCode == http.StatusOK {
			_ = resp.Body.Close()
			reqCancel()
			r.releaseBuf(buf)
			return nil, anitsu.ErrRangeIgnored
		}
		if resp.StatusCode != http.StatusPartialContent {
			_ = resp.Body.Close()
			reqCancel()
			lastErr = fmt.Errorf("HTTP %d para range %d-%d", resp.StatusCode, start, end)
			if r.tracker != nil {
				retryMsg = fmt.Sprintf("↻ HTTP %d no bloco %d/%d (tentativa %d/%d)…", resp.StatusCode, chunkIdx+1, r.numChunks, attempt+2, maxAttempts)
				r.tracker.SetActivity(retryMsg)
			}
			continue
		}
		if crStart, ok := anitsu.ParseContentRangeStart(resp.Header.Get("Content-Range")); !ok || crStart != start {
			_ = resp.Body.Close()
			reqCancel()
			lastErr = fmt.Errorf("Content-Range inesperado (%s)", resp.Header.Get("Content-Range"))
			continue
		}

		_, rerr := readFullWithIdleTimeout(reqCtx, resp.Body, reqCancel, buf[:expected], GetReadIdleTimeout())
		_ = resp.Body.Close()
		reqCancel()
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
		if errors.Is(rerr, ErrReadIdleTimeout) {
			r.client.CloseIdleDownloads()
		}
		lastErr = rerr
		if r.tracker != nil {
			reason := "erro de leitura"
			if errors.Is(rerr, ErrReadIdleTimeout) {
				reason = "conexão estagnada"
			}
			retryMsg = fmt.Sprintf("↻ Bloco %d/%d: %s (tentativa %d/%d)…", chunkIdx+1, r.numChunks, reason, attempt+2, maxAttempts)
			r.tracker.SetActivity(retryMsg)
		}
	}
	r.releaseBuf(buf)
	if lastErr == nil {
		lastErr = errors.New("falha ao baixar bloco HTTP Range")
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

	r.mu.Lock()
	for {
		if buf, ok := r.ready[r.nextEmit]; ok {
			delete(r.ready, r.nextEmit)
			r.nextEmit++
			r.cond.Broadcast()
			r.mu.Unlock()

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
			return 0, err
		}
		if r.nextEmit >= r.numChunks {
			r.mu.Unlock()
			return 0, io.EOF
		}
		if r.closed {
			r.mu.Unlock()
			return 0, context.Canceled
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
