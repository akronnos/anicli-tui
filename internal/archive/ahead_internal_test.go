package archive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"anicli-tui/internal/crypto"
	"anicli-tui/internal/paths"
)

// sea is a server with a file that is too large to be there, of zeros.
type sea struct {
	mu   sync.Mutex
	sent map[int64]int64 // by the start of the request, how much of it went
	now  int             // requests that go on
}

const seaSize = 1 << 40

func (s *sea) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var start, end int64
	if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end); err != nil {
		http.Error(w, "no range", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.now++
	s.sent[start] += 0
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.now--
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, int64(seaSize)))
	w.Header().Set("Content-Length", fmt.Sprint(end-start+1))
	w.WriteHeader(http.StatusPartialContent)
	zeros := make([]byte, 64<<10)
	for left := end - start + 1; left > 0; {
		n, err := w.Write(zeros[:min(left, int64(len(zeros)))])
		if err != nil {
			return
		}
		left -= int64(n)
		s.mu.Lock()
		s.sent[start] += int64(n)
		s.mu.Unlock()
	}
}

// asked returns the MiB where requests began.
func (s *sea) asked() (at []int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for start := range s.sent {
		at = append(at, start>>20)
	}
	slices.Sort(at)
	return at
}

func (s *sea) running() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now
}

func soon(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("waited too long: %s", what)
		}
	}
}

func atSea(t *testing.T) (*sea, *container) {
	t.Helper()
	s := &sea{sent: map[int64]int64{}}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	idx := &ArchiveIndex{CipherSize: seaSize, KeyMat: crypto.KeyMaterial{Key: make([]byte, 32), IV: make([]byte, 16), Salt: make([]byte, 8)}}
	c := newContainer("none:Show.tar.enc", idx, 1, PeekOptions{})
	c.files[0].src = &RemoteSource{target: "none:Show.tar.enc", size: seaSize, serveURL: srv.URL + "/Show.tar.enc", httpCli: srv.Client()}
	t.Cleanup(func() { _ = c.Close() })
	return s, c
}

// mib is a span of size MiB from the MiB at on.
func mib(at, size int64) span { return span{0, at << 20, (at + size) << 20} }

func (c *container) begin(t *testing.T, sp span, next ...span) *stretch {
	t.Helper()
	if c.early == nil {
		c.early = map[span]*early{}
	}
	r, err := c.request(t.Context(), sp, next, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Only so much is asked for ahead, and only so much of it kept.
func TestReadingAheadHasItsLimits(t *testing.T) {
	var many []span
	for i := range int64(12) {
		many = append(many, mib(100*(i+1), 40))
	}
	for name, tc := range map[string]struct {
		of   span
		next []span
		want []int64 // asked for
	}{
		"the next eight":                 {mib(1, 1), many, []int64{1, 100, 200, 300, 400, 500, 600, 700, 800}},
		"up to what takes long anyway":   {mib(1, 1), []span{mib(100, 1), mib(200, 1), mib(1000, 65), mib(2000, 1)}, []int64{1, 100, 200}},
		"nothing while that comes":       {mib(1, 65), []span{mib(100, 1)}, []int64{1}},
		"the last one has nothing after": {mib(1, 1), nil, []int64{1}},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := atSea(t)
			r := c.begin(t, tc.of, tc.next...)
			defer r.Close()
			if _, err := io.CopyN(io.Discard, r, 1<<20); err != nil {
				t.Fatal(err)
			}
			soon(t, "for the requests", func() bool { return len(s.asked()) >= len(tc.want) })
			time.Sleep(200 * time.Millisecond) // for what shouldn't come
			if got := s.asked(); !slices.Equal(got, tc.want) {
				t.Errorf("asked for %d, want %d", got, tc.want)
			}
			for sp, r := range c.early {
				held := int64(len(r.pieces)) * aheadPiece
				if want := min(sp.size(), aheadHeld-aheadPiece); held != want {
					t.Errorf("%d MiB long, %d KiB of it wait, want %d", sp.size()>>20, held>>10, want>>10)
				}
				s.mu.Lock()
				if n := s.sent[sp.at]; n > 32<<20 { // what the system keeps comes on top
					t.Errorf("%d MiB were sent of what nobody reads yet", n>>20)
				}
				s.mu.Unlock()
			}
		})
	}
}

// What was asked for ahead is what is then read, also when it is longer than
// what is kept of it, and what isn't wanted any more is given up.
func TestReadingAheadGoesOn(t *testing.T) {
	s, c := atSea(t)
	a, b, d, e := mib(1, 1), mib(100, 20), mib(200, 1), mib(300, 20)
	all := func(r *stretch, sp span) {
		t.Helper()
		if n, err := io.Copy(io.Discard, r); err != nil || n != sp.size() {
			t.Errorf("read %d of %d bytes, %v", n, sp.size(), err)
		}
		_ = r.Close()
	}
	all(c.begin(t, a, b, d, e), a)
	all(c.begin(t, b, d, e), b)
	if got := s.asked(); !slices.Equal(got, []int64{1, 100, 200, 300}) {
		t.Errorf("asked for %d", got)
	}
	// It starts again: d is still to come, and e isn't.
	all(c.begin(t, a, b, d), a)
	if len(c.early) != 2 || c.early[b] == nil || c.early[d] == nil {
		t.Errorf("%d are read ahead", len(c.early))
	}
	all(c.begin(t, mib(500, 1)), mib(500, 1))
	if len(c.early) != 0 {
		t.Errorf("%d are read ahead for nobody", len(c.early))
	}
	soon(t, "for the requests to end", func() bool { return s.running() == 0 })
}

// Who gives up waits for nothing, and a container that is closed leaves no
// request behind.
func TestReadingAheadEnds(t *testing.T) {
	s, c := atSea(t)
	a, b := mib(1, 1), mib(100, 20)
	_ = c.begin(t, a, b).Close()
	stuck := &early{stop: func() {}, pieces: make(chan []byte)}
	real := c.early[b]
	c.early[b] = stuck // it gets nothing
	ctx, cancel := context.WithCancel(t.Context())
	r, err := c.request(ctx, b, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, cancel)
	if _, err := r.Read(make([]byte, 10)); !errors.Is(err, context.Canceled) {
		t.Errorf("read on: %v", err)
	}
	_ = real.Close()

	_ = c.begin(t, a, b, mib(200, 20)).Close()
	soon(t, "for both", func() bool { return s.running() >= 2 })
	_ = c.Close()
	soon(t, "for the requests to end", func() bool { return s.running() == 0 })
	if len(c.early) != 0 {
		t.Error("something is left")
	}
	if own := c.ahead(a, []span{b}, nil); own != nil || len(c.early) != 0 {
		t.Error("a closed container reads ahead")
	}
}

// Without a server each request is an rclone of its own, and those of what is on
// this computer have no wait.
func TestReadingAheadNeedsAServer(t *testing.T) {
	_, c := atSea(t)
	src := c.files[0].src
	gone := make(chan struct{})
	close(gone)
	src.proc = &serveProc{done: gone}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond) // it isn't there
	defer cancel()
	if r, err := c.request(ctx, mib(1, 1), []span{mib(100, 1)}, nil); err == nil {
		_ = r.Close()
	}
	if len(c.early) != 0 {
		t.Error("it reads ahead")
	}
}

// The files of two containers may come in turns: each only reads its own ahead.
func TestReadingAheadIsForOneContainer(t *testing.T) {
	_, one := atSea(t)
	_, two := atSea(t)
	piece := func(c *container, at int64) *paths.Piece {
		return &paths.Piece{File: &c.files[0], At: at << 20, End: (at + 1) << 20, Until: (at + 1) << 20}
	}
	next := []*paths.Piece{piece(one, 100), piece(one, 200), piece(two, 1), piece(one, 300)}
	if got := one.spanned(next); !slices.Equal(got, []span{mib(100, 1), mib(200, 1)}) {
		t.Errorf("reads %v", got)
	}
	if got := two.spanned(next); len(got) != 0 {
		t.Errorf("the other reads %v", got)
	}
}

// What is wrong with what comes later is told when its turn comes, after what
// came of it.
func TestReadingAheadTellsWhatIsWrong(t *testing.T) {
	_, c := atSea(t)
	a, b := mib(1, 1), span{0, seaSize - 1<<20, seaSize + 1<<20} // past the end
	r := c.begin(t, a, b)
	defer r.Close()
	if n, err := io.Copy(io.Discard, r); err != nil || n != a.size() {
		t.Errorf("read %d bytes, %v", n, err)
	}
	if _, err := c.begin(t, b).Read(make([]byte, 10)); err == nil || errors.Is(err, io.EOF) {
		t.Errorf("read past the end: %v", err)
	}
	broken := errors.New("broken")
	c.early[b] = &early{stop: func() {}, pieces: make(chan []byte, 1), err: broken}
	c.early[b].pieces <- []byte("some")
	close(c.early[b].pieces)
	if got, err := io.ReadAll(c.begin(t, b)); string(got) != "some" || !errors.Is(err, broken) {
		t.Errorf("read %q, %v", got, err)
	}
}
