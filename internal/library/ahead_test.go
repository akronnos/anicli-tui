package library

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/albums/albumstest"
	"anicli-tui/internal/transfer"
)

func drawn(t *testing.T) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := jpeg.Encode(&out, image.NewGray(image.Rect(0, 0, 200, 200)), nil); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func mp3(n int, tags ...string) []byte {
	return append(albumstest.MP3(append([]string{"TIT2", "Title"}, tags...)...), blob("song", n)...)
}

// after has covers looked for once a folder was open for d.
func after(t *testing.T, d time.Duration) {
	t.Helper()
	old := aheadAfter
	aheadAfter = d
	t.Cleanup(func() { aheadAfter = old })
}

func withCovers(o *Options) { o.CoverSongs = true }

// ofAlbums is a cloud with songs that have a cover beside them.
func ofAlbums(t *testing.T, names ...string) *cloud {
	t.Helper()
	c := &cloud{files: make(map[string][]byte)}
	for _, a := range names {
		c.files["OSTs/Show/"+a+"/2.mp3"] = mp3(300_000)
		c.files["OSTs/Show/"+a+"/10.mp3"] = mp3(300_000)
		c.files["OSTs/Show/"+a+"/cover.jpg"] = drawn(t)
	}
	return c
}

// holding has the cloud ask hold before each download.
func (c *cloud) holding(hold func(ctx context.Context, p string) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hold = hold
}

// reads are the files of the albums that were read, each once.
func (c *cloud) reads() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	seen := make(map[string]bool)
	for _, p := range c.read {
		seen[strings.TrimPrefix(p, "OSTs/Show/")] = true
	}
	return slices.Sorted(maps.Keys(seen))
}

// wantRead waits until those are the files that were read, and a bit longer.
func (c *cloud) wantRead(t *testing.T, want ...string) {
	t.Helper()
	slices.Sort(want)
	for start := time.Now(); !slices.Equal(c.reads(), want) && time.Since(start) < 5*time.Second; {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(60 * time.Millisecond)
	if got := c.reads(); !slices.Equal(got, want) {
		t.Fatalf("read %q, want %q", got, want)
	}
}

// The cover of an album is looked for as its folder is opened, whatever the app
// speaks, so that it is there for the first song that is played.
func TestCoversAreLookedForAsAFolderIsOpened(t *testing.T) {
	after(t, 10*time.Millisecond)
	c := ofAlbums(t, "A", "B", "C", "D")
	c.files["OSTs/Show/D/2.mp3"] = mp3(300_000, "APIC", strings.Repeat("x", 600))
	c.files["OSTs/Show/ep01.mkv"] = blob("um", 3000)
	l := start(t, Sources{Client: c.client(t)}, withCovers)
	const show = "/Anitsu/OSTs/Show"
	l.ls(show)
	c.wantRead(t)

	l.ls(show + "/A")
	c.wantRead(t, "A/2.mp3", "A/cover.jpg")
	l.do(http.MethodGet, show+"/B/")
	c.wantRead(t, "A/2.mp3", "A/cover.jpg", "B/2.mp3", "B/cover.jpg")
	if _, err := (files{l.Server}).List(t.Context(), "OSTs"); err == nil {
		t.Error("there is a folder that isn't there")
	}
	if _, err := (files{l.Server}).List(t.Context(), show+"/C"); err != nil {
		t.Error(err)
	}
	c.wantRead(t, "A/2.mp3", "A/cover.jpg", "B/2.mp3", "B/cover.jpg", "C/2.mp3", "C/cover.jpg")
	if st := l.Stats(); st.Active != 0 || st.Served != 0 || st.Last != "" {
		t.Errorf("it counts as played: %+v", st)
	}

	// From here on no cover can be had any more: those are known.
	c.holding(func(_ context.Context, p string) bool { return path.Ext(p) == ".jpg" })
	for _, song := range []string{"/A/10.mp3", "/B/2.mp3", "/C/2.mp3"} {
		if resp, body := l.do(http.MethodGet, show+song); resp.StatusCode != http.StatusOK || !bytes.Contains(body, drawn(t)) {
			t.Errorf("%s has no cover: %s, %d bytes", song, resp.Status, len(body))
		}
	}

	// These have a picture inside already.
	l.ls(show + "/D")
	c.wantRead(t, "A/10.mp3", "A/2.mp3", "A/cover.jpg", "B/2.mp3", "B/cover.jpg", "C/2.mp3", "C/cover.jpg", "D/2.mp3")

	// Apps list a folder again and again.
	c.mu.Lock()
	n := len(c.read)
	c.mu.Unlock()
	for range 5 {
		l.ls(show + "/D")
	}
	time.Sleep(60 * time.Millisecond)
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.read) != n {
		t.Errorf("read %q again", c.read[n:])
	}
}

// Folders that someone only passes by cost nothing, and those that they leave no
// more than they did by then.
func TestOnlyTheFolderOpenedLastIsLookedInto(t *testing.T) {
	after(t, 250*time.Millisecond)
	c := ofAlbums(t, "A", "B")
	l := start(t, Sources{Client: c.client(t)}, withCovers)
	const show = "/Anitsu/OSTs/Show"
	l.ls(show + "/A")
	l.ls(show + "/B")
	c.wantRead(t, "B/2.mp3", "B/cover.jpg")
	time.Sleep(300 * time.Millisecond) // nor is the other one later
	c.wantRead(t, "B/2.mp3", "B/cover.jpg")

	after(t, 10*time.Millisecond)
	c = ofAlbums(t, "A", "B")
	left := make(chan struct{}, 9)
	c.holding(func(ctx context.Context, p string) bool {
		if !strings.HasSuffix(p, "/A/cover.jpg") {
			return false
		}
		<-ctx.Done()
		left <- struct{}{}
		return true
	})
	l = start(t, Sources{Client: c.client(t)}, withCovers)
	l.ls(show + "/A")
	c.wantRead(t, "A/2.mp3", "A/cover.jpg")
	l.ls(show) // no other album: they may still play this one
	l.ls(show + "/A")
	select {
	case <-left:
		t.Error("the search ended though no other album was opened")
	case <-time.After(100 * time.Millisecond):
	}
	l.ls(show + "/B")
	select {
	case <-left:
	case <-time.After(5 * time.Second):
		t.Error("the search went on after its folder was left")
	}
	c.wantRead(t, "A/2.mp3", "A/cover.jpg", "B/2.mp3", "B/cover.jpg")
	c.holding(nil)
	if _, body := l.do(http.MethodGet, show+"/A/2.mp3"); !bytes.Contains(body, drawn(t)) {
		t.Error("the cover isn't looked for again")
	}
}

// A folder whose song couldn't be read is looked into the next time.
func TestCoversThatFailedAheadAreTriedAgain(t *testing.T) {
	after(t, 10*time.Millisecond)
	c := ofAlbums(t, "A")
	c.holding(func(context.Context, string) bool { return true })
	l := start(t, Sources{Client: c.client(t)}, withCovers)
	l.ls("/Anitsu/OSTs/Show/A")
	c.wantRead(t, "A/2.mp3")
	c.holding(nil)
	for start := time.Now(); len(c.reads()) == 1; time.Sleep(20 * time.Millisecond) {
		if l.ls("/Anitsu/OSTs/Show/A"); time.Since(start) > 10*time.Second {
			t.Fatal("it isn't looked into any more")
		}
	}
	c.wantRead(t, "A/2.mp3", "A/cover.jpg")
	if st := l.Stats(); st.Err != "" {
		t.Errorf("the window tells of what nobody asked for: %s", st.Err)
	}
}

func TestNoCoversAheadWhenTheyAreOff(t *testing.T) {
	after(t, 0)
	c := ofAlbums(t, "A")
	l := start(t, Sources{Client: c.client(t)})
	l.ls("/Anitsu/OSTs/Show/A")
	c.wantRead(t)
	l.wantOpen()
}

// Songs of the backup and of this device are looked into as well.
func TestCoversAheadOfTheBackupAndOfDownloads(t *testing.T) {
	needRclone(t)
	isolate(t)
	files := map[string][]byte{"OST/Album/01.mp3": mp3(300_000), "OST/Album/cover.jpg": drawn(t)}
	dir, there := t.TempDir(), t.TempDir()
	for p, data := range files {
		for _, p := range []string{filepath.Join(dir, "Show", p), filepath.Join(there, "Plain", p)} {
			if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, data, 0o644)); err != nil {
				t.Fatal(err)
			}
		}
	}
	remote := ":local:" + there
	upload(t, remote, "Show", files)
	l := start(t, Sources{LocalDir: dir, RemoteDir: remote, Password: key}, withCovers)
	for _, p := range []string{"/Baixados/Show", "/Backup/Letra S/Show", "/Backup/Plain"} {
		song, err := l.at(t.Context(), p+"/OST/Album/01.mp3")
		if err != nil {
			t.Fatal(p, err)
		}
		if err := l.coverAhead(t.Context(), song); err != nil {
			t.Errorf("%s isn't looked into: %v", p, err)
		}
		song.src.mu.Lock()
		if song.src.refs != 0 || song.src.idle == nil {
			t.Errorf("%s stays open", p)
		}
		song.src.mu.Unlock()
		if _, body := l.do(http.MethodGet, p+"/OST/Album/01.mp3"); !bytes.Contains(body, drawn(t)) {
			t.Errorf("the song of %s has no cover", p)
		}
	}
}

// Opening a folder of a torrent doesn't join it. Once something of it was
// played, what comes next is looked into like all the rest.
func TestCoversAheadDontJoinTorrents(t *testing.T) {
	after(t, 10*time.Millisecond)
	sw := newSwarms(t)
	sw.add("1001", "Show", map[string][]byte{"A/1.mp3": mp3(900_000), "B/1.mp3": mp3(900_000), "B/cover.jpg": drawn(t)})
	temp := t.TempDir()
	l := start(t, Sources{TempDir: temp}, withCovers)
	saveList(t, "fila", "nyaa:1001")
	came := func() (n int64) {
		_ = filepath.WalkDir(temp, func(p string, _ os.DirEntry, err error) error {
			if err == nil && strings.HasPrefix(filepath.Base(p), "cover.jpg") {
				n += transfer.OnDisk(p)
			}
			return nil
		})
		return n
	}
	l.ls("/Listas/fila/Show/B")
	time.Sleep(150 * time.Millisecond)
	sw.wantJoined()
	_, closeIt, err := l.play("/Listas/fila/Show/A/1.mp3", 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer closeIt()
	sw.wantJoined("1001")
	if came() != 0 {
		t.Fatal("the other album came by itself")
	}
	played := func() string { return l.Stats().Swarm[strings.LastIndex(l.Stats().Swarm, "/"):] }
	size := played() // of what is fetched for a player
	l.ls("/Listas/fila/Show/B")
	for start := time.Now(); came() == 0; time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 20*time.Second {
			t.Fatal("the cover of the album isn't looked for")
		}
	}
	sw.wantJoined("1001")
	if got := played(); got != size {
		t.Errorf("songs of %s are played, not of %s", got, size)
	}
}
