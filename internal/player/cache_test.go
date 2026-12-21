package player

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPlayCacheSpansAndEviction(t *testing.T) {
	const cs = cacheChunkBytes
	c := newPlayCache(3 * cs)
	data := pattern(5*cs, 9)
	read := func(off int64, n int) []byte {
		p := make([]byte, n)
		return p[:c.readAt(0, p, off)]
	}

	// A run crossing a chunk boundary reads back across it.
	c.write(0, cs-100, data[cs-100:cs+200])
	if got := read(cs-100, 300); !bytes.Equal(got, data[cs-100:cs+200]) {
		t.Fatalf("across the boundary: got %d bytes", len(got))
	}
	if got := read(cs-101, 10); len(got) != 0 {
		t.Fatalf("before the run must miss, got %d bytes", len(got))
	}
	if got := read(cs+150, 100); !bytes.Equal(got, data[cs+150:cs+200]) {
		t.Fatalf("a read stops where the run ends: got %d bytes", len(got))
	}

	// Touching data extends the span both ways.
	c.write(0, cs+200, data[cs+200:cs+300])
	c.write(0, cs-200, data[cs-200:cs-100])
	if got := read(cs-200, 500); !bytes.Equal(got, data[cs-200:cs+300]) {
		t.Fatalf("extended span: got %d bytes", len(got))
	}

	// A disjoint run in the same chunk replaces the old one.
	c.write(0, cs+5000, data[cs+5000:cs+6000])
	if got := read(cs+100, 10); len(got) != 0 {
		t.Fatalf("replaced span must miss, got %d bytes", len(got))
	}
	if got := read(cs+5000, 1000); !bytes.Equal(got, data[cs+5000:cs+6000]) {
		t.Fatalf("new span: got %d bytes", len(got))
	}

	// Items do not share chunks.
	if n := c.readAt(1, make([]byte, 10), cs+5000); n != 0 {
		t.Fatalf("another item read %d cached bytes", n)
	}

	// Beyond the budget, the least recently used chunk goes.
	c = newPlayCache(3 * cs)
	for i := int64(0); i < 3; i++ {
		c.write(0, i*cs, data[i*cs:(i+1)*cs])
	}
	c.readAt(0, make([]byte, 1), 0) // chunk 0 used again: chunk 1 is now the oldest
	c.write(0, 3*cs, data[3*cs:4*cs])
	if len(c.chunks) != 3 {
		t.Fatalf("%d chunks kept, budget is 3", len(c.chunks))
	}
	for i, want := range []bool{true, false, true, true} {
		if got := c.readAt(0, make([]byte, 1), int64(i)*cs) == 1; got != want {
			t.Fatalf("chunk %d cached = %v, want %v", i, got, want)
		}
	}
	if newPlayCache(0) != nil || newPlayCache(-1) != nil {
		t.Fatal("a zero or negative budget must turn the cache off")
	}
}

// openRecorder is a remote source whose opens after the first wait for
// release (so a test can prove bytes came from the cache) and are recorded.
type openRecorder struct {
	data    []byte
	release chan struct{}
	mu      sync.Mutex
	opens   []int64
}

func (o *openRecorder) open(ctx context.Context, off int64) (io.ReadCloser, error) {
	o.mu.Lock()
	o.opens = append(o.opens, off)
	first := len(o.opens) == 1
	o.mu.Unlock()
	if !first && o.release != nil {
		select {
		case <-o.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return io.NopCloser(bytes.NewReader(o.data[off:])), nil
}

func (o *openRecorder) offsets() []int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]int64(nil), o.opens...)
}

// mpv drops its buffer on a subtitle or audio track switch and reads again
// from a second before the playback position, far behind what it had read.
// That re-read must come from the session cache, not the network, and the
// network must resume where the cache ends.
func TestTrackSwitchReReadComesFromTheCache(t *testing.T) {
	src := &openRecorder{data: pattern(24<<20, 5), release: make(chan struct{})}
	lib := &Library{Items: []Item{{Name: "ep01.mkv", Size: int64(len(src.data)), OpenAt: src.open}}}
	sess, err := Serve(context.Background(), lib, ServeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	request := func(off int64) *http.Response {
		req, _ := http.NewRequest(http.MethodGet, sess.ItemURL(0), nil)
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", off))
		resp, err := client.Do(req)
		if err != nil {
			t.Error(err)
			return &http.Response{Body: io.NopCloser(bytes.NewReader(nil))}
		}
		return resp
	}

	// Playing: the player reads 12 MiB ahead, then hangs up (track switch).
	resp := request(0)
	if _, err := io.ReadFull(resp.Body, make([]byte, 12<<20)); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	// It reads again from 4 MiB. The upstream is blocked, so these 8 MiB can
	// only come from the cache.
	got := make([]byte, 8<<20)
	done := make(chan error, 1)
	go func() {
		resp = request(4 << 20) // headers wait for the first bytes too
		_, err := io.ReadFull(resp.Body, got)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("re-read waited for the network (opens %v)", src.offsets())
	}
	defer resp.Body.Close()
	if !bytes.Equal(got, src.data[4<<20:12<<20]) {
		t.Fatal("re-read bytes differ from the source")
	}

	// Past what was served, the network resumes at the cache's end.
	close(src.release)
	rest, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rest, src.data[12<<20:]) {
		t.Fatalf("rest of the episode differs (%d bytes)", len(rest))
	}
	opens := src.offsets()
	if len(opens) != 2 || opens[0] != 0 || opens[1] < 12<<20 {
		t.Fatalf("upstream opens %v: want 0, then one at the end of the cached bytes (>= %d)", opens, 12<<20)
	}
}

// Random ranges and hangups over a cache far smaller than the file (so it
// keeps evicting) must always serve the source's bytes.
func TestCachedServingMatchesTheSource(t *testing.T) {
	src := &openRecorder{data: pattern(12<<20+12345, 7)}
	size := int64(len(src.data))
	lib := &Library{Items: []Item{
		{Name: "ep01.mkv", Size: size, OpenAt: src.open},
		{Name: "ep02.mkv", Size: size, OpenAt: src.open},
	}}
	sess, err := Serve(context.Background(), lib, ServeOptions{CacheBytes: 3 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	rng := rand.New(rand.NewPCG(1, 2))
	for i := 0; i < 60; i++ {
		item := rng.IntN(2)
		off := rng.Int64N(size)
		if i%3 == 0 && off > 2<<20 {
			off -= rng.Int64N(2 << 20) // back into what was just served
		}
		n := min(rng.Int64N(3<<20)+1, size-off)
		req, _ := http.NewRequest(http.MethodGet, sess.ItemURL(item), nil)
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", off))
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got := make([]byte, n)
		_, err = io.ReadFull(resp.Body, got)
		resp.Body.Close() // hang up mid-body
		if err != nil {
			t.Fatalf("request %d (item %d, %d+%d): %v", i, item, off, n, err)
		}
		if !bytes.Equal(got, src.data[off:off+n]) {
			t.Fatalf("request %d (item %d, %d+%d): bytes differ from the source", i, item, off, n)
		}
	}
	sess.streams.cache.mu.Lock()
	kept := len(sess.streams.cache.chunks)
	sess.streams.cache.mu.Unlock()
	if kept > 3 {
		t.Fatalf("cache holds %d chunks, budget is 3", kept)
	}
}

func TestCacheOffReadsTheSourceAgain(t *testing.T) {
	src := &openRecorder{data: pattern(4<<20, 3)}
	lib := &Library{Items: []Item{{Name: "ep01.mkv", Size: int64(len(src.data)), OpenAt: src.open}}}
	sess, err := Serve(context.Background(), lib, ServeOptions{CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	for range 2 {
		resp, body := get(t, http.MethodGet, sess.ItemURL(0), "bytes=1000-1999")
		if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(body, src.data[1000:2000]) {
			t.Fatalf("GET = %d len=%d", resp.StatusCode, len(body))
		}
	}
	if n := len(src.offsets()); n != 2 {
		t.Fatalf("with the cache off, %d opens for 2 requests", n)
	}
}

// A merge probes every episode before it reads the first one whole; the
// others' headers must survive that.
func TestCacheHeadKeepsEveryHeader(t *testing.T) {
	const size = 6 << 20
	data := pattern(size, 5)
	var opened [2]atomic.Int32
	lib := &Library{}
	for i := range opened {
		lib.Items = append(lib.Items, Item{Name: "ep.mkv", Size: size, OpenAt: func(_ context.Context, off int64) (io.ReadCloser, error) {
			opened[i].Add(1)
			return io.NopCloser(bytes.NewReader(data[off:])), nil
		}})
	}
	sess, err := Serve(context.Background(), lib, ServeOptions{CacheBytes: 4 << 20, CacheHeadBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	const header = "bytes=0-99999"
	for i := range opened {
		get(t, http.MethodGet, sess.ItemURL(i), header)
	}
	if _, body := get(t, http.MethodGet, sess.ItemURL(0), ""); !bytes.Equal(body, data) {
		t.Fatalf("whole file: %d of %d bytes", len(body), size)
	}
	before := opened[1].Load()
	if _, body := get(t, http.MethodGet, sess.ItemURL(1), header); !bytes.Equal(body, data[:100000]) {
		t.Fatalf("header: %d bytes", len(body))
	}
	if n := opened[1].Load() - before; n != 0 {
		t.Errorf("the second file's header was fetched again")
	}
}
