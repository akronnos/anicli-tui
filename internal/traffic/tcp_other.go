//go:build !linux

package traffic

import (
	"net"
	"time"
)

func tcpTimes(net.Conn) (busy, full time.Duration, ok bool) { return 0, 0, false }
