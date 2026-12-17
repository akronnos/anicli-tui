//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris || zos

package termimg

import "golang.org/x/sys/unix"

// CellAspect reports the width/height ratio of one character cell of the
// terminal on fd, from the pixel size the terminal publishes in its window
// size (Termux, xterm, kitty, foot, WezTerm…). ok is false — and the default
// returned — when the terminal reports no pixel size or an implausible one.
func CellAspect(fd uintptr) (aspect float64, ok bool) {
	w, h, ok := CellPixels(fd)
	if !ok {
		return DefaultCellAspect, false
	}
	return clampAspect(w / h)
}

// CellPixels reports the pixel size of one character cell of the terminal
// on fd, when the terminal publishes it (see CellAspect).
func CellPixels(fd uintptr) (w, h float64, ok bool) {
	ws, err := unix.IoctlGetWinsize(int(fd), unix.TIOCGWINSZ)
	if err != nil || ws.Col == 0 || ws.Row == 0 || ws.Xpixel == 0 || ws.Ypixel == 0 {
		return 0, 0, false
	}
	return float64(ws.Xpixel) / float64(ws.Col), float64(ws.Ypixel) / float64(ws.Row), true
}
