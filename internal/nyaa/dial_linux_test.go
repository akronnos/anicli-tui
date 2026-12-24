package nyaa

import (
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The system asks who is silent whether they are there, and doesn't wait for
// long for an answer to what was sent.
func TestTheSystemNoticesWhoIsGone(t *testing.T) {
	for i, at := range []string{"127.0.0.1:0", "[::1]:0"} {
		d := peerDialers()[i]
		t.Run(d.DialerNetwork(), func(t *testing.T) {
			ln, err := net.Listen(d.DialerNetwork(), at)
			if err != nil {
				t.Skip(err) // there may be no IPv6
			}
			defer ln.Close()
			c, err := d.Dial(t.Context(), ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			raw, err := c.(syscall.Conn).SyscallConn()
			if err != nil {
				t.Fatal(err)
			}
			_ = raw.Control(func(fd uintptr) {
				for _, o := range []struct {
					name                string
					level, option, want int
				}{
					{"asks", unix.SOL_SOCKET, unix.SO_KEEPALIVE, 1},
					{"after", unix.IPPROTO_TCP, unix.TCP_KEEPIDLE, 10},
					{"then every", unix.IPPROTO_TCP, unix.TCP_KEEPINTVL, 5},
					{"times", unix.IPPROTO_TCP, unix.TCP_KEEPCNT, 3},
					{"waits for an answer", unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, 20_000},
				} {
					if got, err := unix.GetsockoptInt(int(fd), o.level, o.option); err != nil || got != o.want {
						t.Errorf("%s: %d, not %d, %v", o.name, got, o.want, err)
					}
				}
			})
		})
	}
}

// Peers are called so that this holds for them.
func TestPeersAreCalledSo(t *testing.T) {
	a, torA, _ := storedTorrent(t, 4)
	b, torB, _ := storedTorrent(t, 4)
	torA.DownloadAll()
	torB.DownloadAll()
	torA.AddPeers(b.PeerInfo())
	_ = a
	to := fmt.Sprintf("0100007F:%04X", b.Client.LocalPort())
	for start := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		// "sl local remote state queues timer:when ...", where 01 is
		// connected, and timer 02 waits to ask whether somebody is there.
		raw, err := os.ReadFile("/proc/self/net/tcp")
		if err != nil {
			t.Skip(err)
		}
		var seen []string
		for line := range strings.Lines(string(raw)) {
			if f := strings.Fields(line); len(f) > 5 && f[2] == to && f[3] == "01" {
				seen = append(seen, f[5])
				if strings.HasPrefix(f[5], "02:") {
					return
				}
			}
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("the system asks nobody: %q", seen)
		}
	}
}
