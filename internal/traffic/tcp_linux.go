package traffic

import (
	"net"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// tcpTimes tells how long c had data on its way so far, and for how much of
// that the other side had no room for more.
func tcpTimes(c net.Conn) (busy, full time.Duration, ok bool) {
	if w, wraps := c.(interface{ NetConn() net.Conn }); wraps {
		c = w.NetConn()
	}
	sc, is := c.(syscall.Conn) // nil isn't one
	if !is {
		return 0, 0, false
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return 0, 0, false
	}
	var info *unix.TCPInfo
	var ierr error
	if err := raw.Control(func(fd uintptr) {
		info, ierr = unix.GetsockoptTCPInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_INFO)
	}); err != nil || ierr != nil {
		return 0, 0, false
	}
	return time.Duration(info.Busy_time) * time.Microsecond, time.Duration(info.Rwnd_limited) * time.Microsecond, true
}
