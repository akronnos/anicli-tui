package inspect

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"

	"anicli-tui/internal/i18n"
)

// ContextReaderAt extends io.ReaderAt with request cancellation support.
type ContextReaderAt interface {
	io.ReaderAt
	ReadAtContext(ctx context.Context, p []byte, off int64) (int, error)
}

// SectionContextReaderAt exposes a context-aware [off, off+n) view over base,
// mirroring io.SectionReader while preserving ReadAtContext propagation.
type SectionContextReaderAt struct {
	base ContextReaderAt
	off  int64
	n    int64
}

func NewSectionContextReaderAt(base ContextReaderAt, off, n int64) *SectionContextReaderAt {
	if off < 0 {
		off = 0
	}
	if n < 0 {
		n = 0
	}
	return &SectionContextReaderAt{base: base, off: off, n: n}
}

func (s *SectionContextReaderAt) ReadAt(p []byte, off int64) (int, error) {
	return s.ReadAtContext(context.Background(), p, off)
}

func (s *SectionContextReaderAt) ReadAtContext(ctx context.Context, p []byte, off int64) (int, error) {
	if off < 0 || off >= s.n {
		return 0, io.EOF
	}
	want := len(p)
	if int64(want) > s.n-off {
		want = int(s.n - off)
		n, err := s.base.ReadAtContext(ctx, p[:want], s.off+off)
		if err == nil {
			err = io.EOF
		}
		return n, err
	}
	return s.base.ReadAtContext(ctx, p[:want], s.off+off)
}

type blockFetch struct {
	done chan struct{}
	data []byte
	err  error
}

// BufferedBlockReaderAt wraps a slow remote io.ReaderAt with an in-memory LRU
// fixed-size block cache (e.g. 1 MiB blocks) and per-block in-flight fetch
// deduplication so sequential HTTP probes (such as ffprobe) perform 1–2 large
// Range fetches instead of dozens of 32 KiB round-trips.
type BufferedBlockReaderAt struct {
	fetch     func(ctx context.Context, p []byte, off int64) (int, error)
	size      int64
	blockSize int64
	maxBlocks int

	// life, when set by Bind, is the context every fetch runs on, so a read
	// that gives up (ffprobe closing a connection to seek elsewhere) does not
	// cancel a block other reads will want; readAhead is the most blocks
	// prefetched ahead of a sequential reader.
	life      context.Context
	readAhead int

	mu       sync.Mutex
	blocks   map[int64][]byte
	lru      []int64
	unread   map[int64]bool // prefetched, not read yet: evicted last
	inflight map[int64]*blockFetch
	lastRead int64 // last block a read entered, for sequential detection
	streak   int   // consecutive blocks read in order

	backendCalls atomic.Int64
	backendBytes atomic.Int64
}

func NewBufferedBlockReaderAt(ra io.ReaderAt, totalSize, blockSize int64, maxBlocks int) *BufferedBlockReaderAt {
	if blockSize <= 0 {
		blockSize = 1 << 20
	}
	if maxBlocks <= 0 {
		maxBlocks = 8
	}
	var fn func(ctx context.Context, p []byte, off int64) (int, error)
	if cra, ok := ra.(ContextReaderAt); ok {
		fn = cra.ReadAtContext
	} else {
		fn = func(_ context.Context, p []byte, off int64) (int, error) {
			return ra.ReadAt(p, off)
		}
	}
	return &BufferedBlockReaderAt{
		fetch:     fn,
		size:      totalSize,
		blockSize: blockSize,
		maxBlocks: maxBlocks,
		blocks:    make(map[int64][]byte, maxBlocks),
		unread:    make(map[int64]bool, maxBlocks),
		inflight:  make(map[int64]*blockFetch, 4),
		lastRead:  -2,
	}
}

// NewBufferedBlockFuncReaderAt constructs a BufferedBlockReaderAt from a
// context-aware range fetch callback.
func NewBufferedBlockFuncReaderAt(
	totalSize, blockSize int64,
	maxBlocks int,
	fn func(ctx context.Context, p []byte, off int64) (int, error),
) *BufferedBlockReaderAt {
	if blockSize <= 0 {
		blockSize = 1 << 20
	}
	if maxBlocks <= 0 {
		maxBlocks = 8
	}
	return &BufferedBlockReaderAt{
		fetch:     fn,
		size:      totalSize,
		blockSize: blockSize,
		maxBlocks: maxBlocks,
		blocks:    make(map[int64][]byte, maxBlocks),
		unread:    make(map[int64]bool, maxBlocks),
		inflight:  make(map[int64]*blockFetch, 4),
		lastRead:  -2,
	}
}

func (b *BufferedBlockReaderAt) BackendCalls() int64 { return b.backendCalls.Load() }
func (b *BufferedBlockReaderAt) BackendBytes() int64 { return b.backendBytes.Load() }

// Bind runs every fetch on ctx instead of on the read that needs the block,
// and turns on sequential read-ahead of up to readAhead blocks (at most half
// the cache, so prefetched blocks are not evicted before they are read).
// Call it before the first read; reads after ctx ends fail with its error.
//
// Media probes need both: ffprobe reads a file's head sequentially, fonts and
// all (often tens of MiB in anime releases), one block per round trip
// without read-ahead; and it drops a connection whenever it seeks, which
// used to cancel the fetch in flight and fetch the same block again.
func (b *BufferedBlockReaderAt) Bind(ctx context.Context, readAhead int) *BufferedBlockReaderAt {
	if ctx == nil {
		ctx = context.Background()
	}
	b.mu.Lock()
	b.life = ctx
	b.readAhead = max(0, min(readAhead, b.maxBlocks/2))
	b.mu.Unlock()
	return b
}

// PrefetchRange starts background fetches of every block overlapping
// [off, off+n), e.g. a file's tail, where Matroska keeps Cues and Tags and
// MP4 often keeps its index, so a probe that seeks there finds it ready.
func (b *BufferedBlockReaderAt) PrefetchRange(ctx context.Context, off, n int64) {
	if n <= 0 || b.size <= 0 {
		return
	}
	off = max(0, off)
	end := min(off+n, b.size)
	for blk := off / b.blockSize; blk*b.blockSize < end; blk++ {
		b.PrefetchAsync(ctx, blk)
	}
}

// noteRead records that a read entered block idx and, while reads move
// forward one block at a time, prefetches the blocks after it: 2 on the
// second block in a row, then 4, then up to readAhead. A jump starts over.
func (b *BufferedBlockReaderAt) noteRead(idx int64) {
	b.mu.Lock()
	if b.readAhead <= 0 || b.life == nil || idx == b.lastRead {
		b.mu.Unlock()
		return
	}
	if idx == b.lastRead+1 {
		b.streak++
	} else {
		b.streak = 0
	}
	b.lastRead = idx
	ahead := 0
	if b.streak > 0 {
		ahead = min(1<<min(b.streak, 16), b.readAhead)
	}
	life := b.life
	b.mu.Unlock()
	for i := int64(1); i <= int64(ahead); i++ {
		b.PrefetchAsync(life, idx+i)
	}
}

// PrefetchAsync triggers a background fetch for block index blkIdx if not
// already cached or in flight, bound to ctx.
func (b *BufferedBlockReaderAt) PrefetchAsync(ctx context.Context, blkIdx int64) {
	if blkIdx < 0 || b.size <= 0 {
		return
	}
	start := blkIdx * b.blockSize
	if start >= b.size {
		return
	}
	b.mu.Lock()
	if b.life != nil {
		ctx = b.life
	}
	if _, ok := b.blocks[blkIdx]; ok {
		b.mu.Unlock()
		return
	}
	if _, ok := b.inflight[blkIdx]; ok {
		b.mu.Unlock()
		return
	}
	bf := &blockFetch{done: make(chan struct{})}
	b.inflight[blkIdx] = bf
	b.mu.Unlock()

	go b.runBlockFetch(ctx, blkIdx, bf)
}

func (b *BufferedBlockReaderAt) ReadAt(p []byte, off int64) (int, error) {
	return b.ReadAtContext(context.Background(), p, off)
}

func (b *BufferedBlockReaderAt) ReadAtContext(ctx context.Context, p []byte, off int64) (int, error) {
	if ctx != nil && ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if off < 0 {
		return 0, i18n.Error("negative offset in BufferedBlockReaderAt")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if off >= b.size {
		return 0, io.EOF
	}

	want := len(p)
	hitEOF := false
	if off+int64(want) > b.size {
		want = int(b.size - off)
		hitEOF = true
	}

	done := 0
	for done < want {
		if ctx != nil && ctx.Err() != nil {
			return done, ctx.Err()
		}
		curOff := off + int64(done)
		blkIdx := curOff / b.blockSize
		inBlk := int(curOff % b.blockSize)

		b.noteRead(blkIdx)
		blkData, err := b.getBlock(ctx, blkIdx)
		if err != nil {
			return done, err
		}
		if inBlk >= len(blkData) {
			return done, io.EOF
		}
		n := copy(p[done:want], blkData[inBlk:])
		done += n
	}
	if hitEOF && want < len(p) {
		return want, io.EOF
	}
	return want, nil
}

func (b *BufferedBlockReaderAt) getBlock(ctx context.Context, blkIdx int64) ([]byte, error) {
	for {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		b.mu.Lock()
		if data, ok := b.blocks[blkIdx]; ok {
			b.touchLRU(blkIdx)
			delete(b.unread, blkIdx)
			b.mu.Unlock()
			return data, nil
		}
		life := b.life
		if life != nil && life.Err() != nil {
			b.mu.Unlock()
			return nil, life.Err()
		}
		if bf, ok := b.inflight[blkIdx]; ok {
			b.mu.Unlock()
			if ctx == nil {
				<-bf.done
			} else {
				select {
				case <-bf.done:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if bf.err == nil && len(bf.data) > 0 {
				b.markRead(blkIdx)
				return bf.data, nil
			}
			// If the other waiter's canceled/failed fetch left cache empty, loop and retry with our own ctx.
			if ctx == nil || !errors.Is(bf.err, context.Canceled) {
				return bf.data, bf.err
			}
			continue
		}
		bf := &blockFetch{done: make(chan struct{})}
		b.inflight[blkIdx] = bf
		b.mu.Unlock()

		if life == nil {
			b.runBlockFetch(ctx, blkIdx, bf)
		} else {
			go b.runBlockFetch(life, blkIdx, bf)
			if ctx == nil {
				<-bf.done
			} else {
				select {
				case <-bf.done:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
		}
		if bf.err == nil {
			b.markRead(blkIdx)
		}
		return bf.data, bf.err
	}
}

// markRead clears the unread mark of a block a read has taken.
func (b *BufferedBlockReaderAt) markRead(blkIdx int64) {
	b.mu.Lock()
	delete(b.unread, blkIdx)
	b.mu.Unlock()
}

func (b *BufferedBlockReaderAt) runBlockFetch(ctx context.Context, blkIdx int64, bf *blockFetch) {
	if ctx == nil {
		ctx = context.Background()
	}
	start := blkIdx * b.blockSize
	want := b.blockSize
	if start+want > b.size {
		want = b.size - start
	}

	buf := make([]byte, want)
	var readTotal int
	var readErr error
	for readTotal < int(want) {
		if ctx.Err() != nil {
			readErr = ctx.Err()
			break
		}
		n, err := b.fetch(ctx, buf[readTotal:], start+int64(readTotal))
		if n > 0 {
			readTotal += n
		}
		if err != nil {
			if errors.Is(err, io.EOF) && readTotal > 0 {
				break
			}
			readErr = err
			break
		}
		if n == 0 {
			readErr = io.ErrUnexpectedEOF
			break
		}
	}

	b.backendCalls.Add(1)
	b.backendBytes.Add(int64(readTotal))

	b.mu.Lock()
	delete(b.inflight, blkIdx)
	if readErr == nil || (readTotal == int(want)) {
		buf = buf[:readTotal]
		b.blocks[blkIdx] = buf
		b.touchLRU(blkIdx)
		// Blocks count as unread until a read takes them (getBlock clears
		// the mark), so blocks fetched ahead outlive blocks already read.
		b.unread[blkIdx] = true
		for len(b.lru) > b.maxBlocks {
			b.evictOne()
		}
		bf.data = buf
		bf.err = nil
	} else {
		bf.err = readErr
	}
	b.mu.Unlock()
	close(bf.done)
}

// evictOne drops the least recently used block that has been read,
// keeping blocks fetched ahead (read-ahead, a file's tail) until a read
// takes them; with every block unread it drops the least recently used.
func (b *BufferedBlockReaderAt) evictOne() {
	victim := 0
	for i, id := range b.lru {
		if !b.unread[id] {
			victim = i
			break
		}
	}
	id := b.lru[victim]
	b.lru = append(b.lru[:victim], b.lru[victim+1:]...)
	delete(b.blocks, id)
	delete(b.unread, id)
}

func (b *BufferedBlockReaderAt) touchLRU(blkIdx int64) {
	for i, id := range b.lru {
		if id == blkIdx {
			b.lru = append(b.lru[:i], b.lru[i+1:]...)
			break
		}
	}
	b.lru = append(b.lru, blkIdx)
}
