//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris || zos

package cli

import (
	"errors"

	"golang.org/x/sys/unix"
)

// stdioBroken reports whether standard output or standard error is a pipe
// or socket whose reader is gone: poll flags it POLLERR (Linux pipes) or
// POLLHUP (BSD pipes, sockets). Terminals, files and /dev/null never are,
// short of a terminal hangup, which ends the run anyway.
func stdioBroken() bool {
	fds := []unix.PollFd{{Fd: 1, Events: unix.POLLOUT}, {Fd: 2, Events: unix.POLLOUT}}
	for {
		_, err := unix.Poll(fds, 0)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return false
		}
		break
	}
	for _, fd := range fds {
		if fd.Revents&(unix.POLLERR|unix.POLLHUP) != 0 {
			return true
		}
	}
	return false
}
