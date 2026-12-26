package player

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"anicli-tui/internal/transfer"
)

func (f *slowFinder) count() (asked, ended int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.asked), f.ended
}

func find(pic []byte) func(func([]byte)) (bool, error) {
	return func(got func([]byte)) (bool, error) { got(pic); return true, nil }
}

// While an album plays, the cover of the next one in the queue is looked for, once
// its own was found.
func TestTheNextAlbumIsLookedForWhileOnePlays(t *testing.T) {
	sess, f := slowly(t, 0)
	nextAfter = 10 * time.Millisecond
	a, b := jpegOf(t, 10), jpegOf(t, 20)
	has(t, sess, 0, a)
	time.Sleep(60 * time.Millisecond)
	f.searches(t, "A")
	f.answer <- find(a)
	until(t, "the search for the next album", func() bool { n, _ := f.count(); return n == 2 })
	f.searches(t, "A", "B")

	// Going on in the album changes nothing, and what was found for it stays.
	if !has(t, sess, 1, a) {
		t.Error("the album has lost its cover")
	}
	time.Sleep(30 * time.Millisecond)
	f.answer <- find(b)
	over(sess)
	if !has(t, sess, 2, b) { // which doesn't wait here
		t.Error("the next album has no cover yet")
	}
	time.Sleep(30 * time.Millisecond) // it is the last one
	f.searches(t, "A", "B")
}

// withVideos puts two videos of other folders between the albums.
func withVideos(t *testing.T, sess *Session) {
	t.Helper()
	for i, name := range []string{"C/1.mkv", "D/1.mkv"} {
		p := filepath.Join(filepath.Dir(filepath.Dir(sess.items[0].Path)), name)
		writeFile(t, p, pattern(3000, 1))
		sess.items = slices.Insert(sess.items, 2+i, localItem(p, name, 3000, name))
	}
}

// The next album may come after videos, and so may what plays be one.
func TestTheNextAlbumAfterVideos(t *testing.T) {
	for _, first := range []int{1, 2} {
		sess, f := slowly(t, 0)
		nextAfter = 10 * time.Millisecond
		withVideos(t, sess)
		want := []string{"B"}
		if first == 1 {
			want = []string{"A", "B"}
			go func() { f.answer <- find(jpegOf(t, 10)) }()
		}
		has(t, sess, first, nil)
		until(t, "the search for the next album", func() bool { n, _ := f.count(); return n == len(want) })
		f.searches(t, want...)
	}
}

// Who skips through the songs has nothing looked for on the way.
func TestTheNextAlbumWaitsForWhatPlays(t *testing.T) {
	sess, f := slowly(t, 0)
	nextAfter = 300 * time.Millisecond
	go func() { f.answer <- find(jpegOf(t, 10)) }()
	has(t, sess, 0, nil)
	over(sess)
	has(t, sess, 2, nil) // B itself, which is looked for as it is played
	until(t, "the search for B", func() bool { n, _ := f.count(); return n == 2 })
	f.answer <- find(jpegOf(t, 20))
	over(sess)
	time.Sleep(400 * time.Millisecond)
	f.searches(t, "A", "B")
}

// The album that a player may begin with is looked for before it asks, and only
// the last one that was said.
func TestWhatAPlayerMayBeginWithIsLookedFor(t *testing.T) {
	sess, f := slowly(t, 0)
	for _, i := range []int{-1, 3, 0, 2, 0, 2} { // the cursor goes up and down
		sess.Expect(i)
	}
	until(t, "the search", func() bool { n, _ := f.count(); return n == 1 })
	f.searches(t, "B")
	sess.Expect(2)
	sess.Expect(0)
	until(t, "the end of the other search", func() bool { n, ended := f.count(); return n == 2 && ended == 1 })
	f.searches(t, "B", "A")
	f.answer <- find(jpegOf(t, 10))
	over(sess)
	if !has(t, sess, 1, jpegOf(t, 10)) {
		t.Error("the cover that was found isn't there")
	}
	f.searches(t, "B", "A")

	// Without covers nobody looks at anything.
	plain := serving(t, "local:"+filepath.Dir(filepath.Dir(sess.items[0].Path)), ResolveOptions{}, false)
	plain.Expect(0)
	get(t, http.MethodGet, plain.ItemURL(0), "")
}

// What failed can be expected again, and a server that is closed looks at nothing.
func TestExpect(t *testing.T) {
	sess, _ := slowly(t, 0)
	s := sess.streams
	asked := make(chan context.Context, 9)
	answer := errors.New("no network")
	look := func(ctx context.Context) error { asked <- ctx; return answer }
	none := func(what string) {
		t.Helper()
		select {
		case <-asked:
			t.Errorf("looked %s", what)
		case <-time.After(50 * time.Millisecond):
		}
	}
	s.Expect("a", 0, look)
	<-asked
	until(t, "to be tried again", func() bool { s.covers.mu.Lock(); defer s.covers.mu.Unlock(); return s.covers.next.what == nil })
	answer = nil
	s.Expect("a", 0, look)
	ctx := <-asked
	s.Expect("a", 0, look)
	none("again")
	s.Expect("b", time.Hour, look)
	if ctx.Err() != nil {
		t.Error("the search ended before another one began")
	}
	s.Expect("c", 0, look)
	<-asked
	if ctx.Err() == nil {
		t.Error("the search went on")
	}
	s.Expect("d", 100*time.Millisecond, look)
	sess.Close()
	time.Sleep(100 * time.Millisecond)
	none("after closing")
}

// To look into a torrent isn't to play what is looked at: that would stop what
// plays from being fetched.
func TestAheadOnlyLooks(t *testing.T) {
	sess, f := slowly(t, 0)
	it := sess.items[0]
	open := it.OpenSeeker
	looked, closed := 0, 0
	it.look = func(ctx context.Context) (io.ReadCloser, error) {
		looked++
		rs, err := open(ctx)
		return struct {
			io.Reader
			io.Closer
		}{rs, &told{rs, &closed}}, err
	}
	it.OpenSeeker = func(context.Context) (io.ReadSeekCloser, error) { return nil, errors.New("it is played") }
	if err := sess.streams.Ahead(t.Context(), 0, it); err != nil || looked != 1 || closed != 1 {
		t.Errorf("looked %d times, closed %d times: %v", looked, closed, err)
	}
	until(t, "the search", func() bool { n, _ := f.count(); return n == 1 })
	it.song = &transfer.SongAt{Dir: "elsewhere"}
	it.Origin = "elsewhere/01.mp3"
	it.look = func(context.Context) (io.ReadCloser, error) { return nil, errors.New("no room") }
	if err := sess.streams.Ahead(t.Context(), 0, it); err == nil {
		t.Error("nobody was told that it can't be looked into")
	}
}
