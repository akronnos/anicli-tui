package nyaa

import (
	"time"

	"golang.org/x/sys/unix"
)

// giveUpAfter has the system hang up when nothing confirms what was sent for
// that long. It would go on for a quarter of an hour, and not ask whether
// somebody is there meanwhile.
func giveUpAfter(fd uintptr, d time.Duration) {
	_ = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, int(d.Milliseconds()))
}
