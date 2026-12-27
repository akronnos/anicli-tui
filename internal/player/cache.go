package player

import (
	"context"
	"io"
	"sync"

	"anicli-tui/internal/i18n"
)

// DefaultCacheBytes is how much of the recently served media a session keeps
// in RAM. A player based on mpv (mpv, mpv-android, mpvEx, mpvRex, IINA)
// drops everything it has buffered on every subtitle or audio track switch
// and reads again from a second before the playback position, which can lie
// as far behind as its read-ahead: 150 MiB by default. Keeping a bit more
// than that answers the re-read from memory instead of the network. Memory
// is taken as media is served, and released with the session.
const DefaultCacheBytes = 192 << 20

const cacheChunkBytes = 1 << 20

type chunkKey struct {
	item int
	idx  int64
}

// cacheChunk holds the bytes [lo, hi) of its 1 MiB slice of an item.
type cacheChunk struct {
	data   []byte
	lo, hi int
	used   uint64 // last use, for LRU eviction
}

// playCache keeps recently served bytes of a session's remote items,
// evicting the least recently used 1 MiB chunks beyond its budget.
type playCache struct {
	mu        sync.Mutex
	maxChunks int
	head      int64 // keep only this much from where each upstream stream starts (0 = all)
	chunks    map[chunkKey]*cacheChunk
	clock     uint64
}

func newPlayCache(maxBytes int64) *playCache {
	if maxBytes <= 0 {
		return nil
	}
	n := int(maxBytes / cacheChunkBytes)
	if n < 2 {
		n = 2
	}
	return &playCache{maxChunks: n, chunks: make(map[chunkKey]*cacheChunk)}
}

// readAt copies cached bytes of item from off on into p, crossing chunk
// boundaries while the cached run continues. It returns 0 on a miss.
func (c *playCache) readAt(item int, p []byte, off int64) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	total := 0
	for total < len(p) {
		cur := off + int64(total)
		k := chunkKey{item, cur / cacheChunkBytes}
		ch := c.chunks[k]
		rel := int(cur % cacheChunkBytes)
		if ch == nil || rel < ch.lo || rel >= ch.hi {
			break
		}
		c.clock++
		ch.used = c.clock
		total += copy(p[total:], ch.data[rel:ch.hi])
		if ch.hi < cacheChunkBytes {
			break // the run ends inside this chunk
		}
	}
	return total
}

// write records p as the bytes of item at off. Within a chunk, data that
// touches or overlaps the cached span extends it; data that does not
// replaces it (the newest run wins).
func (c *playCache) write(item int, off int64, p []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(p) > 0 {
		k := chunkKey{item, off / cacheChunkBytes}
		rel := int(off % cacheChunkBytes)
		n := min(len(p), cacheChunkBytes-rel)
		ch := c.chunks[k]
		if ch == nil {
			ch = c.newChunkLocked(k)
		}
		end := rel + n
		if ch.hi > ch.lo && (end < ch.lo || rel > ch.hi) {
			ch.lo, ch.hi = rel, rel // disjoint: start over with the new run
		}
		if ch.hi == ch.lo {
			ch.lo, ch.hi = rel, end
		} else {
			ch.lo, ch.hi = min(ch.lo, rel), max(ch.hi, end)
		}
		copy(ch.data[rel:end], p[:n])
		c.clock++
		ch.used = c.clock
		off += int64(n)
		p = p[n:]
	}
}

func (c *playCache) newChunkLocked(k chunkKey) *cacheChunk {
	var data []byte
	if len(c.chunks) >= c.maxChunks {
		var oldK chunkKey
		var old *cacheChunk
		for key, ch := range c.chunks {
			if old == nil || ch.used < old.used {
				oldK, old = key, ch
			}
		}
		delete(c.chunks, oldK)
		data = old.data // reuse the evicted chunk's memory
	} else {
		data = make([]byte, cacheChunkBytes)
	}
	ch := &cacheChunk{data: data}
	c.chunks[k] = ch
	return ch
}

func (c *playCache) clear() {
	c.mu.Lock()
	c.chunks = make(map[chunkKey]*cacheChunk)
	c.mu.Unlock()
}

// teeOpener records into the cache every byte the streams open returns, at
// its offset in the item.
func (c *playCache) teeOpener(item int, open func(ctx context.Context, off int64) (io.ReadCloser, error)) func(ctx context.Context, off int64) (io.ReadCloser, error) {
	return func(ctx context.Context, off int64) (io.ReadCloser, error) {
		rc, err := open(ctx, off)
		if err != nil {
			return nil, err
		}
		return &teeReadCloser{rc: rc, cache: c, item: item, off: off, start: off}, nil
	}
}

type teeReadCloser struct {
	rc    io.ReadCloser
	cache *playCache
	item  int
	off   int64
	start int64
}

func (t *teeReadCloser) Read(p []byte) (int, error) {
	n, err := t.rc.Read(p)
	if n > 0 {
		if t.cache.head <= 0 || t.off-t.start < t.cache.head {
			t.cache.write(t.item, t.off, p[:n])
		}
		t.off += int64(n)
	}
	return n, err
}

func (t *teeReadCloser) Close() error { return t.rc.Close() }

// cachedReadSeeker serves an item from the cache where it can and from the
// upstream reader (opened on the first miss) elsewhere.
type cachedReadSeeker struct {
	cache *playCache
	item  int
	size  int64
	pos   int64
	newUp func() io.ReadSeekCloser
	up    io.ReadSeekCloser
}

func (r *cachedReadSeeker) Seek(offset int64, whence int) (int64, error) {
	next := offset
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		next += r.pos
	case io.SeekEnd:
		if r.size < 0 {
			return 0, i18n.Error("unknown size for SeekEnd")
		}
		next += r.size
	default:
		return 0, i18n.Error("invalid whence")
	}
	if next < 0 {
		return 0, i18n.Error("negative offset")
	}
	r.pos = next
	return next, nil
}

func (r *cachedReadSeeker) Read(p []byte) (int, error) {
	if r.size >= 0 && r.pos >= r.size {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	if n := r.cache.readAt(r.item, p, r.pos); n > 0 {
		r.pos += int64(n)
		return n, nil
	}
	if r.up == nil {
		r.up = r.newUp()
	}
	if _, err := r.up.Seek(r.pos, io.SeekStart); err != nil {
		return 0, err
	}
	n, err := r.up.Read(p)
	r.pos += int64(n)
	return n, err
}

func (r *cachedReadSeeker) Close() error {
	if r.up == nil {
		return nil
	}
	return r.up.Close()
}
