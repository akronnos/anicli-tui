//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris || zos

package termimg

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"

	"anicli-tui/internal/i18n"
)

var errNotTerminal = i18n.Error("not a terminal")

// QueryTerminal writes queries (see GraphicsQueries) to out and collects
// the answers from in, which is in raw mode meanwhile (no echo). It returns
// once the closing DA1 reply arrived or after timeout; terminals answer in
// milliseconds, so the timeout only matters for remote or silent ones.
func QueryTerminal(in, out *os.File, queries string, timeout time.Duration) (Caps, error) {
	ifd := int(in.Fd())
	if !term.IsTerminal(ifd) || !term.IsTerminal(int(out.Fd())) {
		return Caps{}, errNotTerminal
	}
	old, err := term.MakeRaw(ifd)
	if err != nil {
		return Caps{}, err
	}
	defer func() { _ = term.Restore(ifd, old) }()
	if _, err := out.WriteString(queries); err != nil {
		return Caps{}, err
	}
	var buf []byte
	tmp := make([]byte, 1024)
	deadline := time.Now().Add(timeout)
	for !RepliesComplete(buf) && len(buf) < 64<<10 {
		left := time.Until(deadline)
		if left <= 0 {
			break
		}
		fds := []unix.PollFd{{Fd: int32(ifd), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, int(left.Milliseconds())+1)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil || n == 0 {
			break
		}
		r, err := unix.Read(ifd, tmp)
		if r > 0 {
			buf = append(buf, tmp[:r]...)
		}
		if r == 0 && err == nil {
			break // EOF
		}
		if err != nil && !errors.Is(err, unix.EINTR) && !errors.Is(err, unix.EAGAIN) {
			break
		}
	}
	return ParseReplies(buf), nil
}
