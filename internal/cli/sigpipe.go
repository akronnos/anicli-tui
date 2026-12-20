package cli

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

// sigpipeSeen, when set (tests), is told about every SIGPIPE the run gets
// and whether it found standard output or standard error broken.
var sigpipeSeen func(stdioBroken bool)

// runContext is the context a command runs in. SIGINT, SIGTERM and SIGHUP
// (the terminal closed) end the run through it, so its helpers are stopped
// on the way out; so does a SIGPIPE from a closed stdout or stderr (as in
// `anicli … | head`), which would otherwise kill the process outright.
func runContext() (context.Context, context.CancelFunc) {
	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	ctx, stopPipe := cancelOnBrokenStdio(ctx)
	return ctx, func() {
		stopPipe()
		stopSignals()
	}
}

// cancelOnBrokenStdio returns a context that is cancelled when a SIGPIPE
// comes while standard output or standard error is a pipe or socket nobody
// reads any more.
//
// A program that asks for SIGPIPE gets it for a write to any closed pipe or
// connection, whatever the file descriptor. Most of them are no reason to
// stop: a video player drops its connection to the play server whenever it
// seeks or switches subtitle or audio tracks, an HTTP peer resets an
// upload, a helper exits before reading all its input. Those SIGPIPEs are
// dropped: the write that raised one fails with EPIPE, and its caller deals
// with that. Without asking for SIGPIPE at all, a closed stdout would kill
// anicli before it could stop its helpers.
func cancelOnBrokenStdio(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGPIPE)
	go func() {
		for {
			select {
			case <-sigs:
				broken := stdioBroken()
				if broken {
					cancel()
				}
				if sigpipeSeen != nil {
					sigpipeSeen(broken)
				}
				if broken {
					return
				}
			case <-ctx.Done():
				// Still subscribed until stop: later SIGPIPEs are dropped, so
				// writes to the closed pipe keep failing instead of killing
				// anicli while it shuts down.
				return
			}
		}
	}()
	return ctx, func() {
		signal.Stop(sigs)
		cancel()
	}
}
