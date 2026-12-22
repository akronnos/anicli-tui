//go:build !unix

package tui

import "io/fs"

func deviceOf(fs.FileInfo) (dev uint64, ok bool) { return 0, false }
