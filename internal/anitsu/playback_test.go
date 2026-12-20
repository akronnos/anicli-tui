package anitsu

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type zeroReaderAt struct{}

func (zeroReaderAt) ReadAt(p []byte, _ int64) (int, error) {
	clear(p)
	return len(p), nil
}

// A media player drops its request on every seek and subtitle or audio
// track switch. Playback requests must go over HTTP/2 so the next request
// reuses the connection instead of paying TCP and TLS handshakes again;
// bulk downloads stay on HTTP/1.1 connections.
func TestPlaybackReusesOneHTTP2ConnectionAcrossHangups(t *testing.T) {
	const size = 64 << 20
	var (
		conns  atomic.Int64
		mu     sync.Mutex
		protos []int
	)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		protos = append(protos, r.ProtoMajor)
		mu.Unlock()
		http.ServeContent(w, r, "ep01.mkv", time.Time{}, io.NewSectionReader(zeroReaderAt{}, 0, size))
	}))
	srv.EnableHTTP2 = true
	srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			conns.Add(1)
		}
	}
	srv.StartTLS()
	defer srv.Close()

	c, err := NewClientWithCookie(srv.URL, "sb-access-token=test")
	if err != nil {
		t.Fatal(err)
	}
	trust := srv.Client().Transport.(*http.Transport).TLSClientConfig
	for _, hc := range []*http.Client{c.playHTTP, c.dlHTTP} {
		hc.Transport.(*http.Transport).TLSClientConfig = trust.Clone()
	}

	ctx := context.Background()
	for i := range 4 {
		rc, err := c.OpenPlaybackFrom(ctx, "Animes/Show/ep01.mkv", int64(i)<<20)
		if err != nil {
			t.Fatalf("playback open %d: %v", i, err)
		}
		if _, err := io.ReadFull(rc, make([]byte, 256<<10)); err != nil {
			t.Fatalf("playback read %d: %v", i, err)
		}
		_ = rc.Close() // the player hangs up mid-episode
	}
	if n := conns.Load(); n != 1 {
		t.Fatalf("playback opened %d connections for 4 requests, want 1 reused", n)
	}

	rc, err := c.OpenDownloadFrom(ctx, "Animes/Show/ep01.mkv", 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadFull(rc, make([]byte, 64<<10))
	_ = rc.Close()

	mu.Lock()
	defer mu.Unlock()
	if len(protos) != 5 {
		t.Fatalf("server saw %d requests, want 5", len(protos))
	}
	for i, p := range protos[:4] {
		if p != 2 {
			t.Fatalf("playback request %d used HTTP/%d, want HTTP/2", i, p)
		}
	}
	if protos[4] != 1 {
		t.Fatalf("download used HTTP/%d, want HTTP/1.1", protos[4])
	}
}

// Without its own client (a Client built some other way), playback falls
// back to the download client instead of failing.
func TestPlaybackFallsBackToTheDownloadClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "ep01.mkv", time.Time{}, io.NewSectionReader(zeroReaderAt{}, 0, 1<<20))
	}))
	defer srv.Close()
	c, err := NewClientWithCookie(srv.URL, "sb-access-token=test")
	if err != nil {
		t.Fatal(err)
	}
	c.playHTTP = nil
	rc, err := c.OpenPlaybackFrom(context.Background(), "Animes/Show/ep01.mkv", 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	n, err := io.Copy(io.Discard, rc)
	if err != nil || n != 1<<20-1000 {
		t.Fatalf("read %d bytes, %v", n, err)
	}
}
