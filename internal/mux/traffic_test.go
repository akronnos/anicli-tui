package mux

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/traffic"
)

// A merge reads its sources through the server that players use, but it is a
// transfer: it stands back for players, and nothing stands back for it.
func TestMergesAreNoPlayers(t *testing.T) {
	dir := t.TempDir()
	cloud, local := filepath.Join(dir, "cloud"), filepath.Join(dir, "local")
	for _, d := range []string{cloud, local} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Well over what is kept in memory of each file's beginning.
	ffmpeg(t, "-f", "lavfi", "-i", "testsrc2=s=64x36:r=5:d=80", "-f", "lavfi", "-i", "anoisesrc=d=80:r=48000", "-ac", "4",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "pcm_s16le", "-metadata:s:a:0", "language=jpn", filepath.Join(cloud, "Show - 01.mkv"))
	sub := write(t, filepath.Join(dir, "s.srt"), strings.ReplaceAll(srt, "%", "text"))
	ffmpeg(t, "-i", filepath.Join(cloud, "Show - 01.mkv"), "-i", sub, "-map", "0:v", "-map", "0:a", "-map", "1:s", "-c", "copy", filepath.Join(local, "Show - 01.mkv"))

	var sent atomic.Int64
	link := rate.NewLimiter(rate.Inf, 64<<10)
	files := anitsuFiles("Animes/Letra S/Show", cloud)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		files.ServeHTTP(&slowWriter{w, r, link, &sent}, r)
	}))
	defer srv.Close()
	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}

	// Whoever checks one waits at the screen: that doesn't stand back.
	goOn := traffic.Force(true)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	tooLong := time.AfterFunc(15*time.Second, stop)
	opts := Options{
		Video:   []string{"Animes/Letra S/Show"},
		Subs:    TrackSource{Targets: []string{paths.FormatLocalTarget(local)}},
		Resolve: player.ResolveOptions{Client: client, TempDir: t.TempDir()},
		Sync:    true,
		Threads: 2, ChunkSizeMB: 1, RAMBufferMB: 16,
	}
	p := prepared(t, ctx, opts)
	if !tooLong.Stop() {
		t.Fatal("the check stood back")
	}
	goOn()
	if len(p.Jobs) != 1 || p.Jobs[0].Err != nil || p.Jobs[0].Sync() != "same as the video" {
		t.Fatalf("%d jobs: %+v", len(p.Jobs), p.Jobs)
	}

	opts.Sync = false // little of the video is in memory then
	p = prepared(t, t.Context(), opts)
	merge := func(out string) chan error {
		ended := make(chan error, 1)
		go func() {
			res, err := p.Download(traffic.Transfer(t.Context()), DownloadOptions{DestDir: filepath.Join(dir, out)})
			if err == nil && len(res.Files) != 1 {
				t.Errorf("merged %+v", res)
			}
			ended <- err
		}()
		return ended
	}
	link.SetLimit(8 << 20)
	stood := 0
	for ended := merge("one"); ended != nil; time.Sleep(20 * time.Millisecond) {
		if traffic.StandingBack() {
			stood++
		}
		select {
		case err := <-ended:
			if ended = nil; err != nil {
				t.Fatal(err)
			}
		default:
		}
	}
	if stood > 0 {
		t.Errorf("transfers stood back for the merge (%d times)", stood)
	}

	goOn = traffic.Force(true)
	before := sent.Load()
	ended := merge("two")
	select {
	case err := <-ended:
		t.Errorf("the merge didn't stand back for a player (%v)", err)
		ended <- err
	case <-time.After(2 * time.Second):
		if n := sent.Load() - before; n > 8<<20 {
			t.Errorf("%d bytes came while it stood back", n)
		}
	}
	goOn()
	if err := <-ended; err != nil {
		t.Error(err)
	}
}

// slowWriter sends at the speed of link, which it shares.
type slowWriter struct {
	http.ResponseWriter
	r    *http.Request
	link *rate.Limiter
	sent *atomic.Int64
}

func (w *slowWriter) Write(p []byte) (n int, err error) {
	for len(p) > 0 && err == nil {
		part := p[:min(len(p), 32<<10)]
		if err = w.link.WaitN(w.r.Context(), len(part)); err == nil {
			var m int
			m, err = w.ResponseWriter.Write(part)
			n, p = n+m, p[len(part):]
			w.sent.Add(int64(m))
		}
	}
	return n, err
}
