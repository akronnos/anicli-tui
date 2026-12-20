//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris || zos

package cli

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/player"
)

type zeros struct{}

func (zeros) ReadAt(p []byte, _ int64) (int, error) {
	clear(p)
	return len(p), nil
}

type sectionCloser struct{ *io.SectionReader }

func (sectionCloser) Close() error { return nil }

// A player that hangs up mid-episode (it does on every seek and subtitle or
// audio track switch) makes the play server write to a closed connection.
// The SIGPIPE that raises must not end the run: it closed the TUI, and
// `anicli play`, without a word.
func TestPlayerHangupKeepsTheRunGoing(t *testing.T) {
	seen := make(chan bool, 64)
	sigpipeSeen = func(broken bool) { seen <- broken }
	t.Cleanup(func() { sigpipeSeen = nil })

	ctx, stop := runContext()
	defer stop()

	const size = 256 << 20
	lib := &player.Library{Items: []player.Item{{
		Name: "ep01.mkv",
		Size: size,
		OpenSeeker: func(context.Context) (io.ReadSeekCloser, error) {
			return sectionCloser{io.NewSectionReader(zeros{}, 0, size)}, nil
		},
	}}}
	sess, err := player.Serve(ctx, lib, player.ServeOptions{Bind: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	u, err := url.Parse(sess.ItemURL(0))
	if err != nil {
		t.Fatal(err)
	}

	// Hang up mid-body until the server gets a SIGPIPE (a reset can come
	// first and end the response without one).
	gotSIGPIPE := false
	for try := 0; try < 20 && !gotSIGPIPE; try++ {
		c, err := net.Dial("tcp", u.Host)
		if err != nil {
			t.Fatalf("hangup %d: %v (the play server is gone)", try, err)
		}
		fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: %s\r\nRange: bytes=%d-\r\n\r\n", u.RequestURI(), u.Host, try<<20)
		if _, err := io.ReadFull(c, make([]byte, 128<<10)); err != nil {
			t.Fatalf("hangup %d: read: %v", try, err)
		}
		_ = c.Close()
		select {
		case broken := <-seen:
			if broken {
				t.Fatal("a closed player connection was taken for a broken stdout")
			}
			gotSIGPIPE = true
		case <-time.After(500 * time.Millisecond):
		}
	}
	if !gotSIGPIPE {
		t.Skip("no SIGPIPE raised by 20 hangups on this system")
	}
	if ctx.Err() != nil {
		t.Fatalf("the run ended after a player hung up: %v", ctx.Err())
	}

	// The next request (the player reopening at the new position) works.
	req, _ := http.NewRequest(http.MethodGet, u.String(), nil)
	req.Header.Set("Range", "bytes=1000-1999")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request after the hangups: %v", err)
	}
	n, _ := io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || n != 1000 {
		t.Fatalf("after the hangups: %s, %d bytes", resp.Status, n)
	}
}

// TestSIGPIPEHelperProcess is the "anicli" of the stdout test: it writes
// lines until its run context ends, then says so on stderr.
func TestSIGPIPEHelperProcess(t *testing.T) {
	if os.Getenv("SIGPIPE_HELPER") != "1" {
		t.Skip("helper process")
	}
	ctx, stop := runContext()
	defer stop()
	deadline := time.Now().Add(10 * time.Second)
	for ctx.Err() == nil && time.Now().Before(deadline) {
		fmt.Println("line")
		time.Sleep(10 * time.Millisecond)
	}
	if ctx.Err() != nil {
		fmt.Fprintln(os.Stderr, "run ended")
		os.Exit(3)
	}
	fmt.Fprintln(os.Stderr, "still running")
	os.Exit(4)
}

// `anicli … | head`: once nobody reads stdout, the run ends through its
// context (helpers stopped on the way out) instead of the process dying.
func TestClosedStdoutEndsTheRun(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestSIGPIPEHelperProcess$")
	cmd.Env = append(os.Environ(), "SIGPIPE_HELPER=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := bufio.NewReader(out).ReadString('\n'); err != nil {
		_ = cmd.Process.Kill()
		t.Fatalf("helper: %v", err)
	}
	_ = out.Close() // like head(1) exiting
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("helper did not exit")
	}
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() != 3 || !strings.Contains(stderr.String(), "run ended") {
		t.Fatalf("helper: %v, stderr %q", err, stderr.String())
	}
}
