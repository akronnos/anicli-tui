package archive

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"anicli-tui/internal/transfer"
)

// A stalled `rclone cat` must be killed by the idle watchdog and the stream
// resumed. Closing the pipe alone could not do it: Close waited for rclone to
// write or exit, so the stall lasted until rclone gave up on its own.
func TestStalledRcloneCatIsAbortedByIdleWatchdog(t *testing.T) {
	tmp := t.TempDir()
	payload := bytes.Repeat([]byte("0123456789abcdef"), 4096) // 64 KiB
	dataPath := filepath.Join(tmp, "Show.tar.enc")
	if err := os.WriteFile(dataPath, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	// The first `cat` hangs without writing a byte; later ones serve the range.
	mark := filepath.Join(tmp, "stalled-once")
	fake := filepath.Join(tmp, "rclone")
	script := fmt.Sprintf(`#!/bin/sh
[ "$1" = "cat" ] || exit 1
if [ ! -e %[1]q ]; then
  : > %[1]q
  exec sleep 30
fi
off=0
cnt=-1
while [ $# -gt 0 ]; do
  case "$1" in
    --offset) off=$2; shift 2 ;;
    --count) cnt=$2; shift 2 ;;
    *) shift ;;
  esac
done
tail -c +$((off + 1)) %[2]q | head -c "$cnt"
`, mark, dataPath)
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	defer transfer.SetReadIdleTimeout(300 * time.Millisecond)()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := &RemoteSource{target: "gdrive:Animes/Show.tar.enc", size: int64(len(payload)), rcloneBin: fake}
	rc, err := src.openSingleResumedRangeStream(ctx, 0, src.size, RemoteStreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()

	type result struct {
		data []byte
		err  error
	}
	done := make(chan result, 1)
	started := time.Now()
	go func() {
		b, rerr := io.ReadAll(rc)
		done <- result{b, rerr}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("read failed: %v", r.err)
		}
		if !bytes.Equal(r.data, payload) {
			t.Fatalf("got %d bytes, want the %d-byte payload", len(r.data), len(payload))
		}
		t.Logf("stream resumed %v after the stall", time.Since(started).Round(time.Millisecond))
	case <-time.After(10 * time.Second):
		cancel() // kills the stalled rclone so the reader returns
		<-done
		t.Fatal("the idle watchdog did not abort the stalled rclone cat (300ms timeout, still stuck after 10s)")
	}
}
