package library

import (
	"context"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"anicli-tui/internal/player"
	"anicli-tui/internal/traffic"
)

// trickle gives a byte now and then, or all at once when it is over.
type trickle struct{ over atomic.Bool }

func (s *trickle) Read(p []byte) (int, error) {
	if s.over.Load() {
		return len(p), nil
	}
	time.Sleep(20 * time.Millisecond)
	return copy(p, "x"), nil
}

// What apps wait for comes before transfers, whichever protocol they use.
func TestTransfersStandBackForApps(t *testing.T) {
	needRclone(t)
	c := &cloud{files: map[string][]byte{"Show/ep01.mkv": blob("one", 3000)}}
	l := start(t, Sources{Client: c.client(t)})
	l.wantLs("/Anitsu", "Show/")
	l.wantLs("/Anitsu/Show", "ep01.mkv 3000")
	conns, data := make(chan net.Conn, 1), new(trickle)
	l.mu.Lock()
	for _, e := range l.entries {
		if !e.dir {
			e.open = func(ctx context.Context) (player.Item, func(), error) {
				conns <- traffic.Conn(ctx)
				return player.Item{Name: "ep01.mkv", Size: 3000, OpenAt: func(context.Context, int64) (io.ReadCloser, error) {
					return io.NopCloser(data), nil
				}}, func() {}, nil
			}
		}
	}
	l.mu.Unlock()

	for protocol, play := range map[string]func() int{
		"WebDAV": func() int {
			_, body := l.do(http.MethodGet, "/Anitsu/Show/ep01.mkv")
			return len(body)
		},
		"SMB": func() int {
			out, _ := l.smbRun(User, pass, "cat", ":smb:"+Share+"/Anitsu/Show/ep01.mkv")
			return len(out)
		},
	} {
		if traffic.StandingBack() {
			t.Fatal("they stand back for nobody")
		}
		data.over.Store(false)
		ended := make(chan int, 1)
		go func() { ended <- play() }()
		var conn net.Conn
		select {
		case conn = <-conns:
		case n := <-ended:
			t.Fatalf("%s: read %d bytes without opening it", protocol, n)
		}
		if p, ok := conn.(*peekedConn); !ok || p.NetConn().(*net.TCPConn) == nil {
			t.Errorf("%s: the connection of the app isn't known: %T", protocol, conn)
		}
		until := func(want bool) {
			t.Helper()
			for start := time.Now(); traffic.StandingBack() != want; time.Sleep(10 * time.Millisecond) {
				if time.Since(start) > 8*time.Second { // before it is tried whether that helps
					t.Fatalf("%s: transfers stand back: %v", protocol, !want)
				}
			}
		}
		until(true)
		data.over.Store(true)
		if n := <-ended; n != 3000 {
			t.Errorf("%s: read %d bytes", protocol, n)
		}
		until(false)
		l.streams.Clear() // the next one waits, too
	}
}
