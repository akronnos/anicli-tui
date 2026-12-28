package transfer_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/traffic"
	"anicli-tui/internal/transfer"
)

// Downloads that stand back hardly go on, and are as good at the end.
func TestDownloadsStandBack(t *testing.T) {
	data := makeData(24<<20, 3)
	srv := mockAnitsuServer(map[string][]byte{"Anime/ep1.mkv": data}, true)
	defer srv.Close()
	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}
	plan := paths.Plan{Items: []paths.PlannedItem{{RemotePath: "Anime/ep1.mkv", RelPath: "Anime/ep1.mkv", Size: int64(len(data))}}}
	for _, isTransfer := range []bool{true, false} {
		dir, tracker := t.TempDir(), transfer.NewTracker("", nil)
		ctx := t.Context()
		if isTransfer {
			ctx = traffic.Transfer(ctx)
		}
		goOn := traffic.Force(true)
		ended := make(chan error, 1)
		go func() {
			ended <- transfer.DownloadLocal(ctx, client, plan, transfer.LocalDownloadOptions{DestDir: dir, Threads: 4, Concurrency: 1, Tracker: tracker})
		}()
		var stands bool
		select {
		case err = <-ended:
		case <-time.After(1500 * time.Millisecond):
			stands = true
			if n := tracker.Snapshot().DoneBytes; n > 1<<20 {
				t.Errorf("%d bytes came while it stood back", n)
			}
		}
		goOn()
		if stands {
			err = <-ended
		}
		if stands != isTransfer {
			t.Errorf("a transfer: %v, but it stood back: %v", isTransfer, stands)
		}
		got, rerr := os.ReadFile(filepath.Join(dir, "Anime", "ep1.mkv"))
		if err != nil || rerr != nil || !bytes.Equal(got, data) {
			t.Errorf("the download: %v; the file: %v, right: %v", err, rerr, bytes.Equal(got, data))
		}
	}
}

type readerFunc func(p []byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// What stands back comes in small pieces, so the player never waits behind a
// large one.
func TestReadsAreShortWhileTheyStandBack(t *testing.T) {
	most := 0
	src := io.NopCloser(readerFunc(func(p []byte) (int, error) {
		most = max(most, len(p))
		return 1, nil
	}))
	for _, back := range []bool{false, true} {
		goOn := traffic.Force(back)
		most = 0
		for range 3 {
			if _, err := transfer.ReadOnceWithIdleTimeout(traffic.Transfer(t.Context()), src, nil, make([]byte, 1<<20), time.Minute); err != nil {
				t.Fatal(err)
			}
		}
		goOn()
		if short := most <= 256<<10; short != back {
			t.Errorf("standing back: %v, but it read %d bytes at a time", back, most)
		}
	}
}

// A piece of a torrent takes long while transfers stand back. That is no
// stalled connection.
func TestSlowReadsWhileTheyStandBackAreNoStall(t *testing.T) {
	const timeout = 200 * time.Millisecond
	for _, c := range []struct {
		name                   string
		back, isTransfer, dies bool
		after                  time.Duration
	}{
		{"a transfer that stands back", true, true, false, 5 * timeout},
		{"one that needn't", false, true, true, 5 * timeout},
		{"no transfer", true, false, true, 5 * timeout},
		{"one that goes on, and gets nothing", true, true, true, 0},
	} {
		ctx := t.Context()
		if c.isTransfer {
			ctx = traffic.Transfer(ctx)
		}
		goOn := traffic.Force(c.back)
		pr, pw := io.Pipe()
		if c.after > 0 {
			time.AfterFunc(c.after, func() { _, _ = pw.Write([]byte("data")) })
		} else {
			time.AfterFunc(2*timeout, goOn)
		}
		start := time.Now()
		n, err := transfer.ReadOnceWithIdleTimeout(ctx, pr, nil, make([]byte, 100), timeout)
		if died := errors.Is(err, transfer.ErrReadIdleTimeout); died != c.dies || !died && n != 4 {
			t.Errorf("%s: %d bytes, %v", c.name, n, err)
		}
		if took := time.Since(start); took > 10*timeout {
			t.Errorf("%s: it took %v", c.name, took)
		}
		_ = pr.Close()
		goOn()
	}

	// Who gives up needn't wait for the players.
	defer traffic.Force(true)()
	ctx, stop := context.WithCancel(traffic.Transfer(t.Context()))
	pr, _ := io.Pipe()
	time.AfterFunc(2*timeout, stop)
	start := time.Now()
	if _, err := transfer.ReadOnceWithIdleTimeout(ctx, pr, nil, make([]byte, 100), timeout); err == nil || time.Since(start) > 5*timeout {
		t.Errorf("cancelled: %v after %v", err, time.Since(start))
	}
}

// A block is late because transfers stood back. That is no reason to ask for
// it again.
func TestBlocksThatHadToWaitAreNotAskedForAgain(t *testing.T) {
	defer transfer.SetRangeStragglerTimeout(300 * time.Millisecond)()
	const chunk = 256 << 10
	var asked atomic.Int32
	release := make(chan struct{})
	fetch := func(ctx context.Context, start, _ int64, dst []byte) error {
		if start == 0 {
			asked.Add(1)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		clear(dst)
		return nil
	}
	read := func() int {
		r := transfer.NewFuncOrderedRangeReader(t.Context(), 6*chunk, 4, chunk, 6*chunk, nil, fetch)
		defer r.Close()
		n, err := io.Copy(io.Discard, r)
		if n != 6*chunk || err != nil {
			t.Errorf("read %d bytes: %v", n, err)
		}
		return int(asked.Swap(0))
	}
	goOn := traffic.Force(true)
	time.AfterFunc(1200*time.Millisecond, func() { release <- struct{}{} })
	if n := read(); n != 1 {
		t.Errorf("asked for %d times while transfers stood back", n)
	}
	goOn()
	time.AfterFunc(1200*time.Millisecond, func() { close(release) })
	if n := read(); n < 2 {
		t.Errorf("asked for %d times although it was slow by itself", n)
	}
}

// What ffmpeg reads for a transfer comes through a server here.
func TestWhatFFmpegReadsStandsBack(t *testing.T) {
	seen := make(chan bool, 1)
	open := func(ctx context.Context, off int64) (io.ReadCloser, error) {
		seen <- traffic.IsTransfer(ctx)
		return io.NopCloser(strings.NewReader("0123456789"[off:])), nil
	}
	for _, isTransfer := range []bool{true, false} {
		ctx := t.Context()
		if isTransfer {
			ctx = traffic.Transfer(ctx)
		}
		url, end, err := transfer.StartStreamHTTPInput(ctx, "ep.mkv", 10, open)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := io.ReadAll(resp.Body); string(b) != "0123456789" || <-seen != isTransfer {
			t.Errorf("read %q; it should be known that it is a transfer: %v", b, isTransfer)
		}
		_ = resp.Body.Close()
		end()
	}
}

// state is how the kernel says a process is: T for a stopped one.
func state(pid string) string {
	b, _ := os.ReadFile("/proc/" + strings.TrimSpace(pid) + "/stat")
	if _, after, ok := strings.Cut(string(b), ") "); ok {
		return after[:1]
	}
	return ""
}

// rclone goes on sending what it has in memory, so it is stopped itself.
func TestUploadsStandBack(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	tmp, src := t.TempDir(), t.TempDir()
	pidFile, got := filepath.Join(tmp, "pid"), filepath.Join(tmp, "got")
	rclone := filepath.Join(tmp, "rclone")
	script := "#!/bin/sh\n[ $1 = version ] && { echo rclone v1.76.1; exit; }\necho $$ > '" + pidFile + "'\nwhile :; do n=$(head -c 65536 | tee -a '" + got + "' | wc -c); [ \"$n\" -gt 0 ] || exit 0; sleep 0.01; done\n"
	if err := os.WriteFile(rclone, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "ep1.mkv"), makeData(4<<20, 5), 0o644); err != nil {
		t.Fatal(err)
	}
	plan, err := transfer.BuildLocalPlan([]string{src})
	if err != nil {
		t.Fatal(err)
	}
	goOn := traffic.Force(true)
	ended := make(chan error, 1)
	go func() {
		_, err := transfer.StreamToRemote(traffic.Transfer(t.Context()), nil, plan, transfer.StreamOptions{RemoteDir: "gdrive:x", Password: "p", RcloneBin: rclone})
		ended <- err
	}()
	stopped := false
	for start := time.Now(); !stopped && time.Since(start) < 5*time.Second; time.Sleep(10 * time.Millisecond) {
		pid, _ := os.ReadFile(pidFile)
		stopped = len(pid) > 0 && state(string(pid)) == "T"
	}
	if !stopped {
		t.Error("rclone went on")
	}
	select {
	case err := <-ended:
		t.Errorf("it ended while it was to stand back: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	goOn()
	if err := <-ended; err != nil {
		t.Error(err)
	}
	if n := len(must(os.ReadFile(got))); n < 4<<20 {
		t.Errorf("only %d bytes were sent", n)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
