package nyaa

import (
	"net"
	"syscall"
	"time"

	"github.com/anacrolix/torrent"
)

// A connection may die without anybody hanging up: the network went away, or
// the router forgot about it. anacrolix notices once nothing has come for 150
// s, as it turns off what TCP has for that, and all that was asked of those
// peers waits. So peers are called through a dialer that has the system ask
// who is silent whether they are still there.
const (
	silentFor   = 10 * time.Second // until it asks
	silentPause = 5 * time.Second  // before it asks again
	silentMost  = 3                // times, until it hangs up
	unheardFor  = 20 * time.Second // the longest that what was sent may go without an answer, where that can be told
)

// peerDialers are what peers are called with.
func peerDialers() (all []torrent.Dialer) {
	d := &net.Dialer{
		FallbackDelay:   -1, // there is one for each network
		KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: silentFor, Interval: silentPause, Count: silentMost},
		Control: func(_, _ string, c syscall.RawConn) error {
			_ = c.Control(func(fd uintptr) { giveUpAfter(fd, unheardFor) }) // it works without that too
			return nil
		},
	}
	for _, network := range []string{"tcp4", "tcp6"} {
		all = append(all, torrent.NetworkDialer{Network: network, Dialer: d})
	}
	return all
}
