package player

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/traffic"
	"anicli-tui/internal/transfer"
)

// What a device asks for of one item is what one player reads, in several
// requests.
func TestRequestsOfOnePlayer(t *testing.T) {
	s := NewStreams(-1, nil)
	ask := func(item int, from string) *traffic.Stream {
		t.Helper()
		it := Item{Name: "ep.mkv", Size: 4, OpenAt: func(context.Context, int64) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("data")), nil
		}}
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = from
		rs, err := s.open(t.Context(), item, it.Name, it, request{s, item, clientHost(r)})
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		return rs.(*heardReader).stream
	}
	first := ask(1, "10.0.0.1:5000")
	if ask(1, "10.0.0.1:6000") != first {
		t.Error("its next request is another player's")
	}
	if ask(1, "10.0.0.2:5000") == first {
		t.Error("another device is the same player")
	}
	if ask(2, "10.0.0.1:5000") == first {
		t.Error("another item is the same one")
	}
}

// What aniCLI's own ffmpeg reads is no player's, and is a transfer when that
// of who serves it is.
func TestFFmpegIsNoPlayer(t *testing.T) {
	for _, c := range []struct{ noPlayer, isTransfer bool }{{false, false}, {true, false}, {true, true}} {
		begun, goOn := make(chan bool, 1), make(chan struct{})
		lib := &Library{Items: []Item{{Name: "ep.mkv", Size: 4, OpenAt: func(ctx context.Context, _ int64) (io.ReadCloser, error) {
			begun <- traffic.IsTransfer(ctx)
			<-goOn
			return io.NopCloser(strings.NewReader("data")), nil
		}}}}
		ctx := t.Context()
		if c.isTransfer {
			ctx = traffic.Transfer(ctx)
		}
		sess, err := Serve(ctx, lib, ServeOptions{NoPlayer: c.noPlayer})
		if err != nil {
			t.Fatal(err)
		}
		got := make(chan string, 1)
		go func() {
			resp, err := http.Get(sess.ItemURL(0))
			if err != nil {
				got <- err.Error()
				return
			}
			defer resp.Body.Close()
			data, _ := io.ReadAll(resp.Body)
			got <- string(data)
		}()
		if is := <-begun; is != c.isTransfer {
			t.Errorf("%+v: read as a transfer: %v", c, is)
		}
		stood := false
		for start := time.Now(); !stood && time.Since(start) < time.Second; time.Sleep(20 * time.Millisecond) {
			stood = traffic.StandingBack()
		}
		if stood == c.noPlayer {
			t.Errorf("%+v: transfers stood back: %v", c, stood)
		}
		close(goOn)
		if data := <-got; data != "data" {
			t.Errorf("%+v: read %q", c, data)
		}
		sess.Close()
		for start := time.Now(); traffic.StandingBack() && time.Since(start) < 15*time.Second; time.Sleep(20 * time.Millisecond) {
		}
	}
}

const linkSpeed = 8 << 20 // bytes a second

// link is a network that all requests to a cloud share.
func link(t *testing.T, size int64) *anitsu.Client {
	t.Helper()
	all := rate.NewLimiter(linkSpeed, 32<<10)
	block := pattern(16<<10, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		from, to := int64(0), size-1
		if a, b, ok := strings.Cut(strings.TrimPrefix(r.Header.Get("Range"), "bytes="), "-"); ok {
			from, _ = strconv.ParseInt(a, 10, 64)
			if n, err := strconv.ParseInt(b, 10, 64); err == nil {
				to = n
			}
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, to, size))
		w.Header().Set("Content-Length", strconv.FormatInt(to-from+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		for left := to - from + 1; left > 0; {
			n := min(left, int64(len(block)))
			if all.WaitN(r.Context(), int(n)) != nil {
				return
			}
			if _, err := w.Write(block[:n]); err != nil {
				return
			}
			left -= n
		}
	}))
	t.Cleanup(srv.Close)
	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// What a player waits for comes first, although four downloads are under way.
// Once it has enough, they get the rest.
func TestTransfersLeaveTheNetworkToThePlayer(t *testing.T) {
	const size = 200 << 20
	client := link(t, size)
	plan := paths.Plan{}
	dir := t.TempDir()
	for i := range 4 {
		name := fmt.Sprintf("Anime/ep%d.mkv", i+1)
		plan.Items = append(plan.Items, paths.PlannedItem{RemotePath: name, RelPath: name, Size: size})
	}
	tracker := transfer.NewTracker("", nil)
	ctx, stop := context.WithCancel(traffic.Transfer(t.Context()))
	ended := make(chan error, 1)
	go func() {
		ended <- transfer.DownloadLocal(ctx, client, plan, transfer.LocalDownloadOptions{DestDir: filepath.Join(dir, "out"), Threads: 1, Concurrency: 4, Tracker: tracker})
	}()
	defer func() {
		stop()
		<-ended
	}()
	done := func() int64 { return tracker.Snapshot().DoneBytes }
	for start := time.Now(); done() < 4<<20; time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatalf("only %d bytes came: %v", done(), tracker.Snapshot().Err)
		}
	}

	lib := &Library{Items: []Item{{Name: "ep.mkv", Size: size, OpenAt: func(ctx context.Context, off int64) (io.ReadCloser, error) {
		if traffic.Conn(ctx) == nil {
			t.Error("the player's connection isn't known")
		}
		return client.OpenDownloadFrom(ctx, "Anime/ep9.mkv", off)
	}}}}
	sess, err := Serve(t.Context(), lib, ServeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	resp, err := http.Get(sess.ItemURL(0))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	start, before := time.Now(), done()
	const buffer = 16 << 20 // 2 s of the link, or 10 s of a fifth
	if _, err := io.CopyN(io.Discard, resp.Body, buffer); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	t.Logf("the player had its data after %.1f s; %.1f MiB came for the downloads meanwhile", took.Seconds(), float64(done()-before)/(1<<20))
	if took > 6*time.Second {
		t.Errorf("the player waited for %v", took)
	}

	// Now it has enough.
	for start = time.Now(); ; {
		before = done()
		time.Sleep(500 * time.Millisecond)
		if done()-before > linkSpeed/4 {
			break
		}
		if time.Since(start) > 15*time.Second {
			t.Fatalf("the downloads still stand back: %d bytes", done())
		}
	}
	t.Logf("the downloads had the network again after %.1f s", time.Since(start).Seconds())
}
