//go:build !(aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris || zos)

package termimg

// CellAspect cannot query the cell pixel size on this platform; covers use
// DefaultCellAspect (square half-block pixels on typical fonts).
func CellAspect(fd uintptr) (aspect float64, ok bool) {
	return DefaultCellAspect, false
}

// CellPixels cannot query the cell pixel size on this platform.
func CellPixels(fd uintptr) (w, h float64, ok bool) {
	return 0, 0, false
}
