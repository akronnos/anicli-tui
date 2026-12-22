//go:build unix

package tui

import (
	"io/fs"
	"syscall"
)

// deviceOf is the disk that a file is on.
func deviceOf(info fs.FileInfo) (dev uint64, ok bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(st.Dev), true
}
