//go:build !unix && !windows

package filelock

import "os"

// lockFile always succeeds where there are no file locks.
func lockFile(*os.File) (bool, error) { return true, nil }
