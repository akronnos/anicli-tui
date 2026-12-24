package notify

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// anywhere has the test start as on a plain Linux, with no programs but
// those it makes.
func anywhere(t *testing.T) (bin string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs shell scripts")
	}
	for _, v := range []string{"TMUX", "TMUX_PANE", "SSH_CONNECTION", "TERMUX_VERSION", "PREFIX"} {
		t.Setenv(v, "")
	}
	bin = t.TempDir()
	t.Setenv("PATH", bin)
	was, wsl, proc, wait, gap := goos, isWSL, procDir, patience, pause
	t.Cleanup(func() {
		goos, isWSL, procDir, patience, pause = was, wsl, proc, wait, gap
		SetOff(false)
	})
	goos, isWSL = "linux", func() bool { return false }
	return bin
}

func program(t *testing.T, bin, name, script string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func played(s *Sound) string {
	var out bytes.Buffer
	s.Out = &out
	s.Play("title", "text")
	return out.String()
}

func TestTheTerminalSounds(t *testing.T) {
	anywhere(t)
	if got := played(&Sound{}); got != bell {
		t.Errorf("on Linux: %q", got)
	}
	SetOff(true)
	if got := played(&Sound{}); got != "" {
		t.Errorf("turned off: %q", got)
	}
	SetOff(false)
	goos = "windows"
	if got := played(&Sound{}); got != "" {
		t.Errorf("on Windows: %q", got)
	}
}

// Under WSL the terminal is a window on Windows, but for those that come
// through SSH.
func TestNoSoundOnWindowsTerminals(t *testing.T) {
	bin := anywhere(t)
	isWSL = func() bool { return true }
	if got := played(&Sound{}); got != "" {
		t.Errorf("in a window: %q", got)
	}
	t.Setenv("SSH_CONNECTION", "10.0.0.2 50000 10.0.0.1 22")
	if got := played(&Sound{}); got != bell {
		t.Errorf("through SSH: %q", got)
	}

	// The same tmux session is on a window, on a phone, and on a window
	// that has a variable of a like name. aniCLI was started from the phone.
	procDir = t.TempDir()
	list := ""
	ttys := make([]string, 3)
	for i, env := range []string{"HOME=/\x00", "HOME=/\x00SSH_CONNECTION=10.0.0.2 1 10.0.0.1 22\x00", "MY_SSH_CONNECTION=no\x00"} {
		if err := os.Mkdir(filepath.Join(procDir, fmt.Sprint(100+i)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(procDir, fmt.Sprint(100+i), "environ"), []byte(env), 0o644); err != nil {
			t.Fatal(err)
		}
		ttys[i] = filepath.Join(t.TempDir(), "tty")
		if err := os.WriteFile(ttys[i], nil, 0o644); err != nil {
			t.Fatal(err)
		}
		list += fmt.Sprintf("echo '%d %s'\n", 100+i, ttys[i])
	}
	t.Setenv("TMUX", "/tmp/tmux-1000/default,1,0")
	t.Setenv("TMUX_PANE", "%7")
	program(t, bin, "tmux", "[ \"$1 $2 $3\" = 'list-clients -t %7' ] || exit 1\n"+list)
	if got := played(&Sound{}); got != "" {
		t.Errorf("in tmux, which passes it on to the window: %q", got)
	}
	for i, want := range []string{"", bell, ""} {
		if got, err := os.ReadFile(ttys[i]); err != nil || string(got) != want {
			t.Errorf("client %d got %q, %v, want %q", i, got, err, want)
		}
	}

	program(t, bin, "tmux", "exit 1")
	if got := played(&Sound{}); got != bell {
		t.Errorf("tmux doesn't answer: %q", got)
	}
}

func TestTermuxNotifies(t *testing.T) {
	bin := anywhere(t)
	t.Setenv("TERMUX_VERSION", "0.118")
	if got := played(&Sound{}); got != bell {
		t.Errorf("without the command: %q", got)
	}

	said := filepath.Join(t.TempDir(), "said")
	program(t, bin, "termux-notification", `for a in "$@"; do echo "$a"; done >>'`+said+"'")
	s := &Sound{}
	if got := played(s); got != "" {
		t.Errorf("with a notification, the terminal says %q too", got)
	}
	b, _ := os.ReadFile(said)
	if want := []string{"--id", "anicli", "--sound", "--title", "title", "--content", "text"}; !slices.Equal(strings.Fields(string(b)), want) {
		t.Errorf("notified with %q", b)
	}

	// The command is there, but not the app that it needs: it never ends.
	patience = 200 * time.Millisecond
	program(t, bin, "termux-notification", "exec /bin/sleep 20")
	if got := played(s); got != bell {
		t.Errorf("without the app: %q", got)
	}
	start := time.Now()
	if got := played(s); got != bell || time.Since(start) > patience {
		t.Errorf("the second time without the app: %q after %v", got, time.Since(start))
	}
}

type slowOut struct {
	mu    sync.Mutex
	times []time.Time
}

func (o *slowOut) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.times = append(o.times, time.Now())
	return len(p), nil
}

func (o *slowOut) heard() []time.Time {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.times)
}

// Many transfers that end at once make two sounds, and the next one that
// ends is heard again.
func TestManyAtOnceSoundTwice(t *testing.T) {
	bin := anywhere(t)
	pause = 300 * time.Millisecond
	said := filepath.Join(t.TempDir(), "said")
	t.Setenv("TERMUX_VERSION", "0.118")
	program(t, bin, "termux-notification", `echo "$5" >>'`+said+"'")
	out := &slowOut{}
	s := &Sound{Out: out}
	lines := func() []string {
		b, _ := os.ReadFile(said)
		return strings.Fields(string(b))
	}
	until := func(n int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); len(lines()) < n; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("told %q, want %d", lines(), n)
			}
		}
	}
	s.Tell("0", "")
	until(1)
	start := time.Now()
	for i := 1; i <= 20; i++ {
		s.Tell(fmt.Sprint(i), "")
	}
	until(2)
	if d := time.Since(start); d < pause/2 {
		t.Errorf("the second sound came after %v", d)
	}
	time.Sleep(2 * pause)
	s.Tell("21", "")
	until(3)
	time.Sleep(2 * pause)
	if got := lines(); !slices.Equal(got, []string{"0", "20", "21"}) || len(out.heard()) != 0 {
		t.Errorf("told %q, and %d sounds of the terminal", got, len(out.heard()))
	}
	for busy := true; busy; time.Sleep(time.Millisecond) { // it looks at pause, which is about to change
		s.mu.Lock()
		busy = s.busy
		s.mu.Unlock()
	}
}
