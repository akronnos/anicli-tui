//go:build !unix && !windows

package nyaa

import "os"

// lockFile always succeeds where there are no file locks: stages are then
// told apart by age alone.
func lockFile(*os.File) (bool, error) { return true, nil }
