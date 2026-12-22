//go:build unix

package childproc

import (
	"os/exec"
	"syscall"
)

// Suspend stops a running program where it is, until Resume.
func Suspend(cmd *exec.Cmd) error { return cmd.Process.Signal(syscall.SIGSTOP) }

// Resume has a suspended program go on.
func Resume(cmd *exec.Cmd) error { return cmd.Process.Signal(syscall.SIGCONT) }
