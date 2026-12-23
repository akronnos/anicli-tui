//go:build !unix

package childproc

import (
	"errors"
	"os/exec"
)

// CanSuspend tells whether running programs can be suspended here.
const CanSuspend = false

// Suspend stops a running program where it is, until Resume. Not here.
func Suspend(*exec.Cmd) error { return errors.ErrUnsupported }

// Resume has a suspended program go on.
func Resume(*exec.Cmd) error { return errors.ErrUnsupported }
