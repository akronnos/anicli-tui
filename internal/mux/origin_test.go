package mux

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
)

const cloudShow = "Animes/Letra S/Show"

// waitsFor changes how long the check waits for a source.
func waitsFor(t *testing.T, idle, most time.Duration) {
	a, b := readIdle, readMost
	readIdle, readMost = idle, most
	t.Cleanup(func() { readIdle, readMost = a, b })
}

// lazyCloud has the files of a folder, and sends nothing of what holds says so of,
// by its name and where it is read.
type lazyCloud struct {
	link *rate.Limiter // how fast it sends the rest

	mu    sync.Mutex
	holds func(name string, at int64) bool
	asked map[string]int
}

func (c *lazyCloud) set(holds func(name string, at int64) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.holds, c.asked = holds, make(map[string]int)
}

func (c *lazyCloud) askedFor(name string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.asked[name]
}

func (c *lazyCloud) serve(t *testing.T, dir string) *anitsu.Client {
	t.Helper()
	c.set(nil)
	files := anitsuFiles(cloudShow, dir)
	ctx, end := context.WithCancel(context.Background())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Base(r.URL.Query().Get("path"))
		from, _, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("Range"), "bytes="), "-")
		at, _ := strconv.ParseInt(from, 10, 64)
		c.mu.Lock()
		held := c.holds != nil && r.URL.Path == "/api/download" && c.holds(name, at)
		c.asked[name]++
		c.mu.Unlock()
		if held {
			select {
			case <-r.Context().Done():
			case <-ctx.Done():
			}
			return
		}
		files.ServeHTTP(&slowWriter{w, r, c.link, new(atomic.Int64)}, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(end)
	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// lazyMerge is that of local episodes, which are all clip, with the audio that the
// cloud has of them.
func lazyMerge(t *testing.T, c *lazyCloud, clip string, episodes ...string) *Plan {
	t.Helper()
	dir := t.TempDir()
	data, err := os.ReadFile(clip)
	if err != nil {
		t.Fatal(err)
	}
	for _, ep := range episodes {
		write(t, filepath.Join(dir, "v", "Show - "+ep+".mkv"), string(data))
		write(t, filepath.Join(dir, "cloud", "Dub - "+ep+".mkv"), string(data))
	}
	p, err := Prepare(t.Context(), Options{
		Video:   []string{paths.FormatLocalTarget(filepath.Join(dir, "v"))},
		Audio:   TrackSource{Targets: []string{cloudShow}},
		Resolve: player.ResolveOptions{Client: c.serve(t, filepath.Join(dir, "cloud")), TempDir: t.TempDir()},
		Threads: 2, ChunkSizeMB: 1, RAMBufferMB: 16,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	if len(p.Jobs) != len(episodes) {
		t.Fatalf("%d jobs", len(p.Jobs))
	}
	return p
}

func shortClip(t *testing.T) string {
	return makeVideo(t, filepath.Join(t.TempDir(), "clip.mkv"), "30", "jpn")
}

func analyzed(t *testing.T, read func(context.Context) error) (took time.Duration) {
	t.Helper()
	start := time.Now()
	if err := read(t.Context()); err != nil {
		t.Fatal(err)
	}
	return time.Since(start)
}

func wantLate(t *testing.T, j *Job, why string) {
	t.Helper()
	if j.Err == nil || !j.Missed() || !strings.Contains(j.Err.Error(), why) || strings.Contains(j.Err.Error(), "killed") {
		t.Errorf("%s: %v, missed %v", j.Rel, j.Err, j.Missed())
	}
}

// A slow source is waited for, for as long as something comes.
func TestASlowSourceIsWaitedFor(t *testing.T) {
	waitsFor(t, time.Second, time.Minute)
	clip := filepath.Join(t.TempDir(), "clip.mkv")
	font := write(t, filepath.Join(t.TempDir(), "font.ttf"), strings.Repeat("a font", 200<<10)) // it comes before the episode
	ffmpeg(t, "-i", shortClip(t), "-attach", font, "-metadata:s:t", "mimetype=font/ttf", "-map", "0:v", "-map", "0:a", "-c", "copy", clip)
	p := lazyMerge(t, &lazyCloud{link: rate.NewLimiter(400<<10, 32<<10)}, clip, "01")
	took := analyzed(t, p.Analyze)
	if took < 2*readIdle {
		t.Fatalf("read in %s: that tells nothing", took)
	}
	if j := p.Jobs[0]; j.Err != nil || j.Missed() {
		t.Errorf("given up after %s: %v", took, j.Err)
	}
}

// What didn't come in time is said so and tried once more by itself, and as often
// as the user wants.
func TestWhatDidNotComeIsReadAgain(t *testing.T) {
	waitsFor(t, 700*time.Millisecond, time.Minute)
	cloud := &lazyCloud{link: rate.NewLimiter(rate.Inf, 1<<20)}
	p := lazyMerge(t, cloud, shortClip(t), "01", "02", "03")
	holds := func(name string, _ int64) bool { return name == "Dub - 02.mkv" }
	cloud.set(holds)
	analyzed(t, p.Analyze)
	for _, i := range []int{0, 2} {
		if j := p.Jobs[i]; j.Err != nil || j.Missed() {
			t.Errorf("%s: %v", j.Rel, j.Err)
		}
	}
	two := p.Jobs[1]
	wantLate(t, two, "read Dub - 02.mkv: it took too long: nothing came for")
	if n := cloud.askedFor("Dub - 02.mkv"); n != 2 {
		t.Errorf("it was asked for %d times", n)
	}

	// Stopped, it stays as it was, and is still to be read again.
	why := two.Err.Error()
	ctx, stop := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer stop()
	if p.ReadAgain(ctx) == nil {
		t.Error("it wasn't stopped")
	}
	if two.Err == nil || two.Err.Error() != why || !two.Missed() || !two.Checked() {
		t.Errorf("stopped: %v, missed %v, checked %v", two.Err, two.Missed(), two.Checked())
	}

	// This time the first try fails, and the second doesn't.
	first := true
	cloud.set(func(name string, at int64) bool { was := first; first = false; return was })
	analyzed(t, p.ReadAgain)
	if two.Err != nil || two.Missed() || len(two.tracks) == 0 {
		t.Errorf("read again: %v, %d tracks", two.Err, len(two.tracks))
	}
	if n := cloud.askedFor("Dub - 01.mkv"); n != 0 {
		t.Errorf("what was read already was asked for %d times", n)
	}
	res, err := p.Download(t.Context(), DownloadOptions{DestDir: t.TempDir()})
	if err != nil || len(res.Files) != 3 {
		t.Errorf("merged %+v, %v", res, err)
	}
}

// A source that gives nothing at all isn't waited for with every episode.
func TestADeadSourceIsGivenUp(t *testing.T) {
	waitsFor(t, 1500*time.Millisecond, time.Minute)
	cloud := &lazyCloud{link: rate.NewLimiter(rate.Inf, 1<<20)}
	p := lazyMerge(t, cloud, shortClip(t), "01", "02", "03", "04", "05", "06", "07")
	cloud.set(func(string, int64) bool { return true })
	if took := analyzed(t, p.Analyze); took > 2*readIdle {
		t.Errorf("given up after %s", took)
	}
	for _, j := range p.Jobs {
		wantLate(t, j, "it took too long: nothing came for")
	}
	cloud.set(nil)
	analyzed(t, p.ReadAgain)
	for _, j := range p.Jobs {
		if j.Err != nil || j.Missed() {
			t.Errorf("once it is back: %s: %v", j.Rel, j.Err)
		}
	}
}

// An episode whose audio didn't come in time to be compared would go in without a
// delay: that is something to read again too.
func TestTheSyncIsMeasuredAgain(t *testing.T) {
	waitsFor(t, 2*time.Second, time.Minute)
	dir := t.TempDir()
	local, dubs := filepath.Join(dir, "v", "Show - 01.mkv"), filepath.Join(dir, "cloud")
	makeRelease(t, local, "anull")
	if err := os.MkdirAll(dubs, 0o755); err != nil {
		t.Fatal(err)
	}
	// Large enough that the audio isn't in what tells of the tracks.
	ffmpeg(t, "-i", local, "-map", "0:v", "-map", "0:a:0", "-c:v", "copy", "-c:a", "pcm_s32le", "-ac", "6", filepath.Join(dubs, "Dub - 01.mkv"))
	st, err := os.Stat(filepath.Join(dubs, "Dub - 01.mkv"))
	if err != nil || st.Size() < 60<<20 {
		t.Fatalf("%v, %v", st, err)
	}
	cloud := &lazyCloud{link: rate.NewLimiter(rate.Inf, 1<<20)}
	client := cloud.serve(t, dubs)
	cloud.set(func(_ string, at int64) bool { return at > 8<<20 && at < st.Size()-2<<20 })
	p := prepared(t, t.Context(), Options{
		Video:   []string{paths.FormatLocalTarget(local)},
		Audio:   TrackSource{Targets: []string{cloudShow}},
		Resolve: player.ResolveOptions{Client: client, TempDir: t.TempDir()},
		Threads: 2, ChunkSizeMB: 1, RAMBufferMB: 16,
		Sync: true,
	})
	j := p.Jobs[0]
	if n := strings.Join(j.Notes(), "\n"); j.Err != nil || !j.Missed() || j.Sync() != "" || !strings.Contains(n, "it took too long: nothing came for") || !strings.Contains(n, "without a delay") {
		t.Fatalf("%v, missed %v, sync %q, notes %q", j.Err, j.Missed(), j.Sync(), n)
	}
	cloud.set(nil)
	analyzed(t, p.ReadAgain)
	if j.Err != nil || j.Missed() || j.Sync() != "same as the video" || len(j.Notes()) != 0 {
		t.Errorf("read again: %v, missed %v, sync %q, notes %q", j.Err, j.Missed(), j.Sync(), j.Notes())
	}
}

// Until something is merged, what is read of a torrent is all that is fetched of it.
func TestTheCheckFetchesOnlyWhatItReads(t *testing.T) {
	dir := t.TempDir()
	release := filepath.Join(dir, "[Dub] Show")
	if err := os.MkdirAll(release, 0o755); err != nil {
		t.Fatal(err)
	}
	local := makeVideo(t, filepath.Join(dir, "v", "Show - 01.mkv"), "30", "jpn")
	ffmpeg(t, "-i", local, "-f", "lavfi", "-i", "anoisesrc=d=40:r=48000", "-map", "0:v", "-map", "1:a", "-c:v", "copy", "-c:a", "pcm_s32le", "-ac", "6", filepath.Join(release, "Show - 01.mkv"))
	torrentFile, seeder := seedTorrent(t, release)
	p := prepared(t, t.Context(), Options{
		Video:   []string{paths.FormatLocalTarget(filepath.Dir(local))},
		Audio:   TrackSource{Targets: []string{"nyaa:" + torrentFile}},
		Resolve: player.ResolveOptions{TempDir: t.TempDir(), TorrentPeers: seeder.PeerInfo(), DisableTorrentNet: true},
	})
	j := p.Jobs[0]
	if j.Err != nil || j.pair.audio[0].item.Size < 40<<20 {
		t.Fatalf("%v, %d bytes", j.Err, j.pair.audio[0].item.Size)
	}
	time.Sleep(3 * time.Second) // by then all of a file is asked for that is played
	if there := j.onDisk(); there <= 0 || there > 12<<20 {
		t.Errorf("%d bytes came of an episode that was only looked at", there)
	}
	if p.resolveOptions().Whole() {
		t.Error("nothing is merged yet")
	}
	res, err := p.Download(t.Context(), DownloadOptions{DestDir: t.TempDir()})
	if err != nil || len(res.Files) != 1 || !p.resolveOptions().Whole() {
		t.Errorf("merged %+v, %v, whole files %v", res, err, p.resolveOptions().Whole())
	}
}

// A seed may have a damaged copy and not know it. What it sends is noticed once a
// piece is whole, and until then nothing is told by it, nor merged.
func TestADamagedSeed(t *testing.T) {
	dir := t.TempDir()
	release, local := filepath.Join(dir, "[BD] Show"), filepath.Join(dir, "dub", "Show - 01.mkv")
	makeRelease(t, filepath.Join(release, "Show - 01.mkv"), "anull")
	makeRelease(t, local, "anull")
	torrentFile, good, _ := seedPieces(t, release, 512<<10)
	_, bad, _ := seedPieces(t, release, 512<<10)
	holes := 0
	err := filepath.WalkDir(bad.StageDir, func(p string, e os.DirEntry, err error) error {
		if err != nil || filepath.Ext(p) != ".mkv" {
			return err
		}
		st, err := os.Stat(p)
		if err != nil {
			return err
		}
		holes++
		return os.WriteFile(p, make([]byte, st.Size()), 0o644)
	})
	if err != nil || holes != 1 {
		t.Fatalf("%d files damaged, %v", holes, err)
	}
	peers := append(bad.PeerInfo(), good.PeerInfo()...)
	peers[0].Addr.(*net.TCPAddr).IP = net.IPv4(127, 0, 0, 2) // who is found out is banned by its address
	p := prepared(t, t.Context(), Options{
		Video:   []string{"nyaa:" + torrentFile},
		Audio:   TrackSource{Targets: []string{paths.FormatLocalTarget(filepath.Dir(local))}, Langs: []string{"por"}, Keep: true},
		Resolve: player.ResolveOptions{TempDir: t.TempDir(), TorrentPeers: peers, DisableTorrentNet: true},
		Sync:    true,
	})
	j := p.Jobs[0]
	if j.Err != nil || j.Sync() != "same as the video" || len(j.Notes()) > 0 || len(j.info[j.pair.video].Audio) != 2 {
		t.Fatalf("%v, sync %q, notes %q, of the video: %+v", j.Err, j.Sync(), j.Notes(), j.info[j.pair.video])
	}
	res, err := p.Download(t.Context(), DownloadOptions{DestDir: t.TempDir()})
	if err != nil || len(res.Files) != 1 {
		t.Fatalf("merged %+v, %v", res, err)
	}
	for _, stream := range []string{"v:0", "a:1"} { // the Portuguese comes first
		was := strings.Replace(stream, "a:1", "a:0", 1)
		if streamMD5(t, res.Files[0], stream) != streamMD5(t, filepath.Join(release, "Show - 01.mkv"), was) {
			t.Errorf("%s isn't what the release has", stream)
		}
	}
}

// A slow torrent takes a while for a single piece, and nothing can be read before
// that. It is waited for all the same.
func TestASlowPieceIsWaitedFor(t *testing.T) {
	waitsFor(t, time.Second, time.Minute)
	dir := t.TempDir()
	release := filepath.Join(dir, "[Dub] Show")
	font := write(t, filepath.Join(dir, "font.ttf"), strings.Repeat("a font", 1<<20))
	clip := shortClip(t)
	if err := os.MkdirAll(release, 0o755); err != nil {
		t.Fatal(err)
	}
	ffmpeg(t, "-i", clip, "-attach", font, "-metadata:s:t", "mimetype=font/ttf", "-map", "0:v", "-map", "0:a", "-c", "copy", filepath.Join(release, "Show - 01.mkv"))
	torrentFile, seeder, st := seedPieces(t, release, 4<<20)
	st.SetRateLimiters(nil, rate.NewLimiter(2<<20, 16<<10))
	start := time.Now()
	p := prepared(t, t.Context(), Options{
		Video:   []string{paths.FormatLocalTarget(clip)},
		Audio:   TrackSource{Targets: []string{"nyaa:" + torrentFile}},
		Resolve: player.ResolveOptions{TempDir: t.TempDir(), TorrentPeers: seeder.PeerInfo(), DisableTorrentNet: true},
	})
	if took := time.Since(start); took < 2*readIdle {
		t.Fatalf("read in %s: that tells nothing", took)
	}
	if j := p.Jobs[0]; j.Err != nil || j.Missed() {
		t.Errorf("given up: %v", j.Err)
	}
}

// Who has a part of a piece gives something.
func TestAPartOfAPieceIsSomething(t *testing.T) {
	there := int64(0)
	o := &origin{there: []func() int64{func() int64 { return 0 }, func() int64 { return there }}}
	why := context.DeadlineExceeded
	o.silent.Store(&why)
	if o.gaveUp() == nil {
		t.Error("nothing came, and it is waited for")
	}
	there = 16 << 10
	if err := o.gaveUp(); err != nil {
		t.Errorf("something came, and it was given up: %v", err)
	}
}
