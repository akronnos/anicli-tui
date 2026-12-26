package player

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/albums/albumstest"
	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/transfer"
)

func jpegOf(t *testing.T, shade uint8) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 200, 200))
	for i := range img.Pix {
		img.Pix[i] = shade
	}
	img.SetGray(0, 0, color.Gray{Y: shade + 100})
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, nil); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// song is one without a cover, unless tags have one.
func song(n int, tags ...string) []byte {
	return append(albumstest.MP3(append([]string{"TIT2", "Title", "TALB", "Album"}, tags...)...), pattern(n, 9)...)
}

// serving serves what target is to a player.
func serving(t *testing.T, target string, opts ResolveOptions, covers bool) *Session {
	t.Helper()
	lib, err := Resolve(t.Context(), []string{target}, opts)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := Serve(t.Context(), lib, ServeOptions{CoverSongs: covers})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sess.Close)
	return sess
}

// wantSong fails unless item i is that song, with that cover inside (nil: none).
func wantSong(t *testing.T, sess *Session, i int, was, cover []byte) {
	t.Helper()
	size := len(was) + albums.Room
	head, _ := get(t, http.MethodHead, sess.ItemURL(i), "")
	resp, body := get(t, http.MethodGet, sess.ItemURL(i), "")
	if resp.StatusCode != http.StatusOK || head.ContentLength != int64(size) || len(body) != size {
		t.Fatalf("status %d; the length was said to be %d, and it has %d bytes, not %d", resp.StatusCode, head.ContentLength, len(body), size)
	}
	if cover == nil && bytes.Contains(body, []byte("APIC")) || cover != nil && bytes.Count(body, cover) != 1 {
		t.Errorf("it doesn't have the cover, or it has one that isn't to be there")
	}
	at := bytes.Index(was, []byte("\xff\xfbsound"))
	if !bytes.Equal(body[at+albums.Room:], was[at:]) || !bytes.Contains(body[:at+albums.Room], []byte("Title")) {
		t.Error("its sound isn't the same, or its title is gone")
	}
	for _, r := range [][2]int{{0, 9}, {at + 100, at + 200_000}, {albums.Room - 5, albums.Room + 3000}, {size - 128, size - 1}} {
		resp, part := get(t, http.MethodGet, sess.ItemURL(i), fmt.Sprintf("bytes=%d-%d", r[0], r[1]))
		if want := body[r[0]:min(size, r[1]+1)]; resp.StatusCode != http.StatusPartialContent || !bytes.Equal(part, want) {
			t.Errorf("bytes %d to %d aren't those of the whole (%d of %d, status %d)", r[0], r[1], len(part), len(want), resp.StatusCode)
		}
	}
}

// Players are given one song at a time, and nothing of what is beside it. So its
// cover goes inside, wherever it is played from.
func TestSongsCarryTheirCover(t *testing.T) {
	old := coverWait
	t.Cleanup(func() { coverWait = old })
	coverWait = 30 * time.Second // a busy computer takes long to start rclone
	pic, one, two := jpegOf(t, 10), song(300_000), song(70_000, "TPE1", "Artist")
	files := map[string][]byte{"Show/OST/Album/01.mp3": one, "Show/OST/Album/02.mp3": two, "Show/OST/Album/cover.jpg": pic}
	names := []string{"Show/OST/Album/01.mp3", "Show/OST/Album/02.mp3", "Show/OST/Album/cover.jpg"}
	type at = transfer.SongAt
	for name, from := range map[string]func(t *testing.T) (string, ResolveOptions, at){
		"this device": func(t *testing.T) (string, ResolveOptions, at) {
			dir := t.TempDir()
			for p, data := range files {
				writeFile(t, filepath.Join(dir, p), data)
			}
			album := filepath.Join(dir, "Show", "OST", "Album")
			writeFile(t, filepath.Join(dir, "elsewhere"), pic) // where a link leads
			if err := errors.Join(os.Remove(filepath.Join(album, "cover.jpg")), os.Symlink(filepath.Join(dir, "elsewhere"), filepath.Join(album, "cover.jpg"))); err != nil {
				t.Fatal(err)
			}
			return "local:" + filepath.Join(dir, "Show"), ResolveOptions{}, at{Dir: filepath.ToSlash(album), Mixed: true}
		},
		"the cloud": func(t *testing.T) (string, ResolveOptions, at) {
			return "Show", ResolveOptions{Client: anitsutest.Serve(t, files).Client}, at{Dir: "Show/OST/Album", Cloud: true}
		},
		"a container": func(t *testing.T) (string, ResolveOptions, at) {
			dir := t.TempDir()
			buildArchive(t, filepath.Join(dir, "Box.tar.enc"), "pw", names, files)
			return filepath.Join(dir, "Box.tar.enc"), ResolveOptions{Password: "pw"}, at{Dir: "Show/OST/Album", Over: filepath.ToSlash(dir) + "/Box"}
		},
		"a remote": func(t *testing.T) (string, ResolveOptions, at) {
			if _, err := exec.LookPath("rclone"); err != nil {
				t.Skip("no rclone")
			}
			t.Setenv("RCLONE_CONFIG_LOC_TYPE", "local")
			dir := t.TempDir()
			for p, data := range files {
				writeFile(t, filepath.Join(dir, p), data)
			}
			return "loc:" + filepath.Join(dir, "Show"), ResolveOptions{}, at{Dir: filepath.ToSlash(dir) + "/Show/OST/Album", Mixed: true}
		},
		"a torrent": func(t *testing.T) (string, ResolveOptions, at) {
			target, opts := seedRelease(t, map[string][]byte{"01.mp3": one, "02.mp3": two, "cover.jpg": pic})
			return target, opts, at{Dir: "[Grp] Show (1080p)"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
			target, opts, want := from(t)
			sess := serving(t, target, opts, true)
			if got := *sess.items[0].song; got.Dir != want.Dir || got.Over != want.Over || got.Cloud != want.Cloud || got.Mixed != want.Mixed {
				t.Errorf("its cover is looked for at %+v, not at %+v", got, want)
			}
			_, _ = get(t, http.MethodGet, sess.ItemURL(0), "bytes=0-9")
			if s := sess.Stats().Source; name == "a torrent" && !strings.Contains(s, "/"+transfer.FormatBytes(int64(len(one)))) {
				t.Errorf("more than the song is taken for what plays: %s", s)
			}
			wantSong(t, sess, 0, one, pic)
			wantSong(t, sess, 1, two, pic)
			if _, page := get(t, http.MethodGet, sess.IndexURL(), ""); !strings.Contains(string(page), transfer.FormatBytes(int64(len(one)+albums.Room))) {
				t.Errorf("the page says otherwise how long it is: %s", page)
			}
		})
	}
}

// Without the setting, and to those who merge or compare, songs are what they
// are.
func TestSongsAsTheyAre(t *testing.T) {
	dir := t.TempDir()
	one := song(5000)
	writeFile(t, filepath.Join(dir, "01.mp3"), one)
	writeFile(t, filepath.Join(dir, "cover.jpg"), jpegOf(t, 10))
	sess := serving(t, "local:"+dir, ResolveOptions{}, false)
	head, _ := get(t, http.MethodHead, sess.ItemURL(0), "")
	if _, body := get(t, http.MethodGet, sess.ItemURL(0), ""); head.ContentLength != int64(len(one)) || !bytes.Equal(body, one) {
		t.Errorf("it said %d bytes and gave %d, of %d", head.ContentLength, len(body), len(one))
	}
}

// It is the name that is shown that tells which files are longer, as that is
// what the sizes told before go by.
func TestTheNameTellsWhichSongsAreLonger(t *testing.T) {
	s := NewStreams(-1, nil)
	s.CoverSongs(t.Context())
	it := Item{Name: "1.mp3", Path: "1.mp3", Size: 3000, OpenAt: func(context.Context, int64) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(song(3000)[:3000])), nil
	}}
	for _, name := range []string{"1.mp3", "1.FLAC", "1.ogg", "1"} {
		r, err := s.Open(t.Context(), 1, name, it)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := io.Copy(io.Discard, r); err != nil || n != s.Size(name, it.Size) {
			t.Errorf("%s has %d bytes, not the %d that were told (%v)", name, n, s.Size(name, it.Size), err)
		}
		_ = r.Close()
	}
}

// What is in a container is listed folder by folder, each folder once.
func TestNearInside(t *testing.T) {
	list := nearInside([]inside{{path: "A/CD1/1.mp3", size: 1}, {path: "A/CD1/2.mp3", size: 2}, {path: "/A/CD2/1.mp3"}, {path: "A/cover.jpg", size: 3}, {path: "AB/x.mp3"}, {path: "top.mp3", size: 4}})
	for dir, want := range map[string]string{".": "[A/ AB/ top.mp3:4]", "A": "[CD1/ CD2/ cover.jpg:3]", "A/CD1": "[1.mp3:1 2.mp3:2]", "B": "[]"} {
		found, err := list(t.Context(), dir)
		got := []string{}
		for _, f := range found {
			if f.Dir {
				got = append(got, f.Name+"/")
			} else {
				got = append(got, fmt.Sprintf("%s:%d", f.Name, f.Size))
			}
		}
		if fmt.Sprint(got) != want || err != nil {
			t.Errorf("%s has %v, not %s (%v)", dir, got, want, err)
		}
	}
}

// ffmpeg, which mpv uses, takes the picture for the song's, and the rest of it
// for what it was.
func TestPlayersSeeTheCover(t *testing.T) {
	for _, bin := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip("no " + bin)
		}
	}
	dir := t.TempDir()
	for _, name := range []string{"01.mp3", "02.flac"} {
		if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "sine=d=8", "-metadata", "title=T", filepath.Join(dir, name)).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	pic := jpegOf(t, 10)
	writeFile(t, filepath.Join(dir, "cover.jpg"), pic)
	sess := serving(t, "local:"+dir, ResolveOptions{}, true)
	for i, name := range []string{"01.mp3", "02.flac"} {
		probe := func(at string) string {
			out, err := exec.Command("ffprobe", "-v", "error", "-of", "compact", "-show_entries", "stream=codec_name,duration:stream_disposition=attached_pic:format_tags=title", at).CombinedOutput()
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			return string(out)
		}
		was, is := probe(filepath.Join(dir, name)), probe(sess.ItemURL(i))
		if strings.Contains(was, "mjpeg") || strings.Count(is, "mjpeg") != 1 || !strings.Contains(is, "attached_pic=1") || !strings.Contains(is, "title=T") {
			t.Errorf("%s was\n%s and is\n%s", name, was, is)
		}
		got, err := exec.Command("ffmpeg", "-v", "error", "-i", sess.ItemURL(i), "-an", "-c", "copy", "-f", "image2pipe", "-").Output()
		if err != nil || !bytes.Equal(got, pic) {
			t.Errorf("%s: its picture has %d bytes, not %d (%v)", name, len(got), len(pic), err)
		}
	}
}

// slowFinder looks for covers for as long as it is told to.
type slowFinder struct {
	mu     sync.Mutex
	asked  []string // the folders
	ended  int      // searches that nobody waited for any more
	answer chan func(got func([]byte)) (bool, error)
}

func (f *slowFinder) find(ctx context.Context, at transfer.SongAt, got func([]byte)) (bool, error) {
	f.mu.Lock()
	f.asked = append(f.asked, filepath.Base(at.Dir))
	f.mu.Unlock()
	select {
	case a := <-f.answer:
		return a(got)
	case <-ctx.Done():
		f.mu.Lock()
		defer f.mu.Unlock()
		f.ended++
		return false, ctx.Err()
	}
}

func (f *slowFinder) searches(t *testing.T, want ...string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if fmt.Sprint(f.asked) != fmt.Sprint(want) {
		t.Errorf("looked for the covers of %v, not of %v", f.asked, want)
	}
}

// slowly serves songs of two albums, whose covers finder looks for.
func slowly(t *testing.T, wait time.Duration) (*Session, *slowFinder) {
	t.Helper()
	old := []time.Duration{coverWait, coverAgain, coverAgainSoon, expectAfter, nextAfter}
	t.Cleanup(func() {
		coverWait, coverAgain, coverAgainSoon, expectAfter, nextAfter = old[0], old[1], old[2], old[3], old[4]
	})
	coverWait, expectAfter, nextAfter = wait, 10*time.Millisecond, time.Hour
	dir := t.TempDir()
	for _, p := range []string{"A/01.mp3", "A/02.mp3", "B/01.mp3"} {
		writeFile(t, filepath.Join(dir, p), song(1000))
	}
	sess := serving(t, "local:"+dir, ResolveOptions{}, true)
	f := &slowFinder{answer: make(chan func(func([]byte)) (bool, error))}
	sess.streams.covers.find = f.find
	t.Cleanup(func() { sess.Close(); over(sess) }) // before the waits are what they were
	return sess, f
}

func has(t *testing.T, sess *Session, item int, cover []byte) bool {
	t.Helper()
	_, body := get(t, http.MethodGet, sess.ItemURL(item), "")
	return bytes.Contains(body, cover)
}

// over waits until no search goes on.
func over(sess *Session) {
	c := sess.streams.covers
	c.mu.Lock()
	known := slices.Collect(maps.Values(c.known))
	c.mu.Unlock()
	for _, v := range known {
		<-v.done
	}
}

// until waits for what comes a moment after a search ended.
func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for start := time.Now(); !ok(); time.Sleep(time.Millisecond) {
		if time.Since(start) > 5*time.Second {
			t.Fatalf("not after 5 s: %s", what)
		}
	}
}

// A song waits for its cover, but not for long, and only the first one of an
// album.
func TestTheFirstSongWaitsForTheCover(t *testing.T) {
	sess, f := slowly(t, time.Hour)
	first, best := jpegOf(t, 10), jpegOf(t, 20)
	go func() { f.answer <- func(got func([]byte)) (bool, error) { got(first); got(best); return true, nil } }()
	if !has(t, sess, 0, best) || !has(t, sess, 1, best) {
		t.Error("the cover that was found isn't there")
	}
	f.searches(t, "A")

	// One that is too large is made to fit, and what is no picture isn't taken.
	sess, f = slowly(t, time.Hour)
	noise := image.NewGray(image.Rect(0, 0, 1200, 1200))
	for i := range noise.Pix {
		noise.Pix[i] = byte(i * i >> 7)
	}
	var large bytes.Buffer
	if err := jpeg.Encode(&large, noise, &jpeg.Options{Quality: 100}); err != nil || large.Len() < albums.CoverMost {
		t.Fatal(large.Len(), err)
	}
	go func() {
		f.answer <- func(got func([]byte)) (bool, error) { got(large.Bytes()); got([]byte("none")); return true, nil }
	}()
	if !has(t, sess, 0, []byte("\xff\xd8\xff")) {
		t.Error("a large cover isn't there")
	}

	sess, f = slowly(t, 150*time.Millisecond)
	start := time.Now()
	if has(t, sess, 0, []byte("APIC")) {
		t.Error("there is a cover that nobody found")
	}
	if d := time.Since(start); d < 150*time.Millisecond || d > 2*time.Second {
		t.Errorf("the first song waited for %v", d)
	}
	coverWait = 50 * time.Millisecond // since the first one asked: that was long ago
	if start = time.Now(); has(t, sess, 1, []byte("APIC")) || time.Since(start) > 40*time.Millisecond {
		t.Errorf("the second song waited for %v", time.Since(start))
	}
	// What was found by then is taken, even if there may be a better one.
	step := make(chan struct{})
	f.answer <- func(got func([]byte)) (bool, error) { got(first); close(step); <-f.answer; got(best); return true, nil }
	<-step
	if !has(t, sess, 0, first) {
		t.Error("the anime's cover isn't there")
	}
	f.answer <- nil
	until(t, "the album's cover", func() bool { return has(t, sess, 0, best) })
	f.searches(t, "A")
	if has(t, sess, 2, []byte("APIC")) {
		t.Error("the other album has the cover of this one")
	}
	f.searches(t, "A", "B")
}

// What wasn't found, or can be bettered, is looked for again later, and nobody
// waits for that.
func TestCoversAreLookedForAgain(t *testing.T) {
	sess, f := slowly(t, time.Hour)
	coverAgain, coverAgainSoon = time.Hour, 0
	first, best := jpegOf(t, 10), jpegOf(t, 20)
	say := func(pic []byte, sure bool, err error) {
		f.answer <- func(got func([]byte)) (bool, error) {
			if pic != nil {
				got(pic)
			}
			return sure, err
		}
	}
	go say(nil, false, errors.New("no network"))
	if has(t, sess, 0, []byte("APIC")) {
		t.Error("there is a cover that nobody found")
	}
	coverAgain = 0
	go say(first, false, nil)
	if !has(t, sess, 0, first) { // it had none, so this one waits
		t.Error("the anime's cover isn't there")
	}
	f.searches(t, "A", "A")
	coverAgain, coverAgainSoon = time.Hour, time.Hour
	if !has(t, sess, 1, first) { // at once, as it would wait for an hour
		t.Error("the anime's cover is gone while a better one is looked for")
	}
	f.searches(t, "A", "A", "A")
	say(nil, false, nil)
	over(sess)
	if !has(t, sess, 1, first) {
		t.Error("the anime's cover is gone as nothing better was found")
	}
	f.searches(t, "A", "A", "A") // not before an hour

	// Another cover in the folder is seen at once.
	dir := filepath.Dir(sess.items[0].Path)
	if err := os.Chtimes(dir, time.Now(), time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	go say(best, true, nil)
	if !has(t, sess, 0, best) {
		t.Error("the new cover isn't there")
	}
	f.searches(t, "A", "A", "A", "A")
}

// Whoever opens the folder of an album may play it: its cover is there by then, or
// on its way.
func TestCoversAreLookedForAhead(t *testing.T) {
	pic := jpegOf(t, 10)
	found := func(got func([]byte)) (bool, error) { got(pic); return true, nil }
	ahead := func(sess *Session, i int) (leave func()) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		if err := sess.streams.Ahead(ctx, i, sess.items[i]); err != nil {
			t.Fatal(err)
		}
		return cancel
	}
	known := func(sess *Session) int {
		c := sess.streams.covers
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.known)
	}

	// It was found, and stays when the folder is left.
	sess, f := slowly(t, time.Hour)
	heard := 0
	sess.streams.SetWatch(func(Item, bool) ReadHook { heard++; return nil })
	leave := ahead(sess, 0)
	f.answer <- found
	over(sess)
	if st := sess.Stats(); st.Active != 0 || sess.streams.Served() != 0 || heard != 0 {
		t.Errorf("it counts as played: %+v, heard %d times", st, heard)
	}
	leave()
	time.Sleep(20 * time.Millisecond)
	coverWait = 0
	if !has(t, sess, 0, pic) || !has(t, sess, 1, pic) {
		t.Error("the cover that was found ahead isn't there")
	}
	f.searches(t, "A")
	// Then there is nothing to do, so nothing is opened either.
	gone := sess.items[1]
	gone.OpenSeeker = func(context.Context) (io.ReadSeekCloser, error) { return nil, errors.New("opened again") }
	if err := sess.streams.Ahead(t.Context(), 1, gone); err != nil {
		t.Error(err)
	}
	gone.song = &transfer.SongAt{Dir: "elsewhere"}
	gone.Origin = "elsewhere/02.mp3"
	if err := sess.streams.Ahead(t.Context(), 1, gone); err == nil {
		t.Error("nobody was told that the song can't be read")
	}
	f.searches(t, "A")

	// The first song waits from when it is played on, not from before.
	sess, f = slowly(t, 400*time.Millisecond)
	defer ahead(sess, 0)()
	time.Sleep(500 * time.Millisecond)
	go func() { time.Sleep(100 * time.Millisecond); f.answer <- found }()
	if !has(t, sess, 0, pic) {
		t.Error("the first song didn't wait")
	}
	f.searches(t, "A")

	// Who leaves without playing ends the search, and it begins anew later.
	sess, f = slowly(t, time.Hour)
	leave = ahead(sess, 0)
	until(t, "the search", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.asked) == 1 })
	sess.streams.covers.ahead(t.Context(), sess.items[1]) // as if both came at once
	leave()
	until(t, "the end of the search", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.ended == 1 })
	if n := known(sess); n != 0 {
		t.Errorf("%d albums are known", n)
	}
	go func() { f.answer <- found }()
	if !has(t, sess, 0, pic) {
		t.Error("the cover isn't there")
	}
	f.searches(t, "A", "A")

	// Not if a song plays by then.
	sess, f = slowly(t, 0)
	leave = ahead(sess, 0)
	if has(t, sess, 0, pic) {
		t.Error("there is a cover that nobody found")
	}
	leave()
	time.Sleep(20 * time.Millisecond)
	f.answer <- found
	over(sess)
	if !has(t, sess, 1, pic) {
		t.Error("the search ended though a song of the album was played")
	}
	f.searches(t, "A")

	// One that failed is tried again, but not at once.
	sess, f = slowly(t, 0)
	coverAgainSoon = time.Hour
	defer ahead(sess, 0)()
	f.answer <- func(func([]byte)) (bool, error) { return false, errors.New("no network") }
	over(sess)
	defer ahead(sess, 0)()
	f.searches(t, "A")
	c := sess.streams.covers
	c.mu.Lock()
	for _, v := range c.known {
		v.again = time.Now()
	}
	c.mu.Unlock()
	coverAgain = 0
	defer ahead(sess, 0)()
	f.answer <- func(got func([]byte)) (bool, error) { got(pic); return false, nil }
	over(sess)
	f.searches(t, "A", "A")

	// That of the anime will do until someone plays.
	defer ahead(sess, 0)()
	time.Sleep(20 * time.Millisecond)
	f.searches(t, "A", "A")
	if !has(t, sess, 0, pic) {
		t.Error("the anime's cover isn't there")
	}
	until(t, "the search for a better one", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.asked) == 3 })
}

// Songs that need no cover have none looked for ahead.
func TestNoCoverIsLookedForAhead(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string][]byte{
		"01.mp3": song(1000, "APIC", strings.Repeat("x", 600)),
		"02.m4a": pattern(3000, 1),
		"03.mp3": pattern(3000, 2), // it only says so
		"04.mp3": {},
	} {
		writeFile(t, filepath.Join(dir, name), data)
	}
	for _, covers := range []bool{true, false} {
		sess := serving(t, "local:"+dir, ResolveOptions{}, covers)
		f := &slowFinder{answer: make(chan func(func([]byte)) (bool, error))}
		if covers {
			sess.streams.covers.find = f.find
		} else {
			writeFile(t, filepath.Join(dir, "03.mp3"), song(1000))
		}
		for i, it := range sess.items {
			opened, closed := 0, 0
			open := it.OpenSeeker
			it.OpenSeeker = func(ctx context.Context) (io.ReadSeekCloser, error) {
				opened++
				rs, err := open(ctx)
				return &told{rs, &closed}, err
			}
			if err := sess.streams.Ahead(t.Context(), i, it); err != nil {
				t.Errorf("%s: %v", it.Name, err)
			}
			if opened != closed || opened > 0 && (!covers || it.Name == "02.m4a") {
				t.Errorf("%s was opened %d times and closed %d times", it.Name, opened, closed)
			}
		}
		time.Sleep(20 * time.Millisecond)
		f.searches(t)
	}
}

// told counts how often it is closed.
type told struct {
	io.ReadSeekCloser
	closed *int
}

func (r *told) Close() error { *r.closed++; return r.ReadSeekCloser.Close() }

// Only songs without a cover are looked at, and only from their beginning on.
func TestCoversThatNobodyNeeds(t *testing.T) {
	coverless := song(300_000)
	dir := t.TempDir()
	for name, data := range map[string][]byte{
		"01.mp3": song(1000, "APIC", strings.Repeat("x", 600)),
		"02.m4a": pattern(3000, 1),
		"03.mp3": coverless,
		"04.mp3": pattern(3000, 2), // it only says so
	} {
		writeFile(t, filepath.Join(dir, name), data)
	}
	sess := serving(t, "local:"+dir, ResolveOptions{}, true)
	f := &slowFinder{answer: make(chan func(func([]byte)) (bool, error))}
	sess.streams.covers.find = f.find
	for i, extra := range []int{albums.Room, 0, albums.Room, albums.Room} {
		it := sess.items[i]
		was, err := os.ReadFile(it.Path)
		if err != nil {
			t.Fatal(err)
		}
		if resp, _ := get(t, http.MethodHead, sess.ItemURL(i), ""); resp.ContentLength != int64(len(was)+extra) {
			t.Errorf("%s has %d bytes, not %d more than %d", it.Name, resp.ContentLength, extra, len(was))
		}
		from := 0
		if i == 2 { // a jump into it
			from = len(coverless) + extra - 1000
		}
		_, body := get(t, http.MethodGet, sess.ItemURL(i), fmt.Sprintf("bytes=%d-", from))
		if len(body) != len(was)+extra-from {
			t.Errorf("%s gave %d bytes from %d on", it.Name, len(body), from)
		}
	}
	f.searches(t)
}

// Who leaves doesn't wait any more, closing ends the search, and what is kept of
// covers has its limit.
func TestCoversEnd(t *testing.T) {
	sess, f := slowly(t, time.Hour)
	ctx, leave := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sess.ItemURL(2), nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	until(t, "a player that waits", func() bool { return sess.Stats().Active == 1 })
	leave()
	until(t, "nobody waits", func() bool { return sess.Stats().Active == 0 })

	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := http.Get(sess.ItemURL(0))
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()
	until(t, "the search", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.asked) > 1 })
	sess.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("the song still waits for its cover after closing")
	}
	until(t, "the end of the searches", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.ended == 2 })

	c := &covers{ctx: t.Context(), known: make(map[string]*cover), find: func(context.Context, transfer.SongAt, func([]byte)) (bool, error) { return true, nil }}
	album := func(n int) Item {
		return Item{Source: SourceAnitsu, Name: "1.mp3", Path: "a/1.mp3", Origin: fmt.Sprintf("%d/1.mp3", n), song: &transfer.SongAt{}}
	}
	for i := range 2 * coversKept {
		c.of(t.Context(), album(i))
		c.of(t.Context(), album(0)) // is listened to all the time
	}
	if n := len(c.known); n != coversKept || c.known[album(0).album()] == nil || c.known[album(1).album()] != nil || c.known[album(2*coversKept-1).album()] == nil {
		t.Errorf("%d covers are kept, not the %d that were used last", n, coversKept)
	}
}
