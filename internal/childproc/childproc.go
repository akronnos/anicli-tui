// Package childproc starts the helper processes anicli runs for its own
// work (rclone, ffmpeg, ffprobe) so that they do not outlive it.
//
// anicli stops its helpers when it exits normally, but nothing did when it
// was killed: by SIGKILL, a crash, or a write to a closed pipe (`anicli
// remote peek … | head`). Its `rclone serve` and `rclone rcd` daemons then
// kept running indefinitely, and a transcode or an upload kept going. On
// Linux, helpers started here get SIGKILL from the kernel the moment anicli
// dies, however it dies. Elsewhere they start as usual.
//
// Processes meant to outlive anicli, such as a video player or a browser
// opened for login, are started with exec.Cmd directly.
package childproc

import (
	"bytes"
	"errors"
	"os/exec"
	"syscall"
	"time"
)

// Start starts cmd, like cmd.Start.
func Start(cmd *exec.Cmd) error {
	return start(cmd)
}

// Run starts cmd and waits for it, like cmd.Run.
func Run(cmd *exec.Cmd) error {
	if err := Start(cmd); err != nil {
		return err
	}
	return cmd.Wait()
}

// Killed reports whether err is of a process that something else ended without
// asking it, as the system does when memory runs out. So does the context of an
// exec.CommandContext: look at that first.
func Killed(err error) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGKILL
}

// SuspendWhile suspends cmd, which runs, while stop says so. It asks a few
// times a second, until ended is closed.
func SuspendWhile(cmd *exec.Cmd, ended <-chan struct{}, stop func() bool) {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for stopped := false; ; {
		select {
		case <-ended:
			return
		case <-tick.C:
		}
		switch stop := stop(); {
		case stop && !stopped:
			_ = Suspend(cmd)
			stopped = true
		case !stop && stopped:
			_ = Resume(cmd)
			stopped = false
		}
	}
}

// Output runs cmd and returns its standard output, like cmd.Output: when
// cmd.Stderr is nil, an *exec.ExitError carries what it wrote there.
func Output(cmd *exec.Cmd) ([]byte, error) {
	if cmd.Stdout != nil {
		return nil, errors.New("exec: Stdout already set")
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	captureErr := cmd.Stderr == nil
	if captureErr {
		cmd.Stderr = &stderr
	}
	err := Run(cmd)
	var ee *exec.ExitError
	if captureErr && errors.As(err, &ee) {
		ee.Stderr = stderr.Bytes()
	}
	return stdout.Bytes(), err
}
