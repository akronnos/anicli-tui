// Package notify makes a sound when a transfer ends, for who isn't looking.
// Never on Windows: there it is of no use to its user.
package notify

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/host"
)

// Tests replace these.
var (
	goos     = runtime.GOOS
	isWSL    = host.WSL
	procDir  = "/proc"
	patience = 5 * time.Second // termux-notification waits forever without the app that goes with it
	pause    = 2 * time.Second // between two sounds
)

const bell = "\a"

var off atomic.Bool

// SetOff turns all sounds off, or on again.
func SetOff(v bool) { off.Store(v) }

// Sound makes one where aniCLI is seen. In Termux it comes with a
// notification, if it can: Termux keeps its terminal's sound to itself while
// it isn't on the screen.
type Sound struct {
	Out io.Writer // the terminal

	playing sync.Mutex
	noApp   bool // termux-notification doesn't answer

	mu   sync.Mutex
	busy bool
	next *[2]string
}

// Tell plays a sound without waiting for it. Of several that come at once,
// it plays the first and the last.
func (s *Sound) Tell(title, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next = &[2]string{title, text}
	if s.busy {
		return
	}
	s.busy = true
	go func() {
		for {
			s.mu.Lock()
			msg := s.next
			s.next, s.busy = nil, msg != nil
			s.mu.Unlock()
			if msg == nil {
				return
			}
			s.Play(msg[0], msg[1])
			time.Sleep(pause)
		}
	}()
}

// Play makes a sound. A notification says title and text. It may take some
// seconds.
func (s *Sound) Play(title, text string) {
	if off.Load() || goos == "windows" {
		return
	}
	s.playing.Lock()
	defer s.playing.Unlock()
	if isWSL() {
		s.playAway()
		return
	}
	if host.Termux() && !s.noApp {
		if _, err := exec.LookPath("termux-notification"); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), patience)
			defer cancel()
			if childproc.Run(exec.CommandContext(ctx, "termux-notification", "--id", "anicli", "--sound", "--title", title, "--content", text)) == nil {
				return
			}
			s.noApp = true
		}
	}
	_, _ = io.WriteString(s.Out, bell)
}

// playAway makes a sound only on the terminals that came through SSH: under
// WSL, the others are windows on Windows.
func (s *Sound) playAway() {
	if os.Getenv("TMUX") != "" {
		if ttys, ok := sshClients(); ok {
			for _, tty := range ttys {
				if f, err := os.OpenFile(tty, os.O_WRONLY, 0); err == nil {
					_, _ = io.WriteString(f, bell)
					_ = f.Close()
				}
			}
			return
		}
	}
	if os.Getenv("SSH_CONNECTION") != "" {
		_, _ = io.WriteString(s.Out, bell)
	}
}

// sshClients lists the terminals that show this tmux session through SSH.
// tmux itself would pass a sound on to all of them.
func sshClients() (ttys []string, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	out, err := childproc.Output(exec.CommandContext(ctx, "tmux", "list-clients", "-t", os.Getenv("TMUX_PANE"), "-F", "#{client_pid} #{client_tty}"))
	if err != nil {
		return nil, false
	}
	for line := range strings.Lines(string(out)) {
		pid, tty, _ := strings.Cut(strings.TrimSpace(line), " ")
		env, err := os.ReadFile(procDir + "/" + pid + "/environ")
		if err == nil && tty != "" && bytes.Contains(append([]byte{0}, env...), []byte("\x00SSH_CONNECTION=")) {
			ttys = append(ttys, tty)
		}
	}
	return ttys, true
}
