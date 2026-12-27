package inspect

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"anicli-tui/internal/anitsu"
)

func TestBufferedBlockReaderAtDeduplicationPrefetchAndLRU(t *testing.T) {
	const (
		blockSize = 1 << 20
		totalSize = 4 << 20
		maxBlocks = 2
	)

	data := make([]byte, totalSize)
	for i := range data {
		data[i] = byte((i * 31) ^ (i >> 9) ^ 0x5A)
	}

	started := make(chan struct{})
	release := make(chan struct{})
	var firstFetch sync.Once

	ra := NewBufferedBlockFuncReaderAt(totalSize, blockSize, maxBlocks, func(ctx context.Context, p []byte, off int64) (int, error) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if off == 0 {
			firstFetch.Do(func() {
				close(started)
				<-release
			})
		}
		end := off + int64(len(p))
		if end > totalSize {
			end = totalSize
		}
		return copy(p, data[off:end]), nil
	})

	ctx := context.Background()
	offsets := []int64{0, 1024, 64 << 10, 256 << 10, 512 << 10, blockSize - 128}
	var wg sync.WaitGroup
	errs := make(chan error, len(offsets))
	for _, off := range offsets {
		wg.Add(1)
		go func(o int64) {
			defer wg.Done()
			buf := make([]byte, 128)
			n, err := ra.ReadAtContext(ctx, buf, o)
			if err != nil {
				errs <- err
				return
			}
			if n != len(buf) || !bytes.Equal(buf, data[o:o+int64(len(buf))]) {
				errs <- os.ErrInvalid
			}
		}(off)
	}

	<-started
	time.Sleep(15 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent block read failed: %v", err)
		}
	}

	if got := ra.BackendCalls(); got != 1 {
		t.Fatalf("expected 1 deduplicated backend call for block 0, got %d", got)
	}
	if got := ra.BackendBytes(); got != blockSize {
		t.Fatalf("expected %d backend bytes, got %d", blockSize, got)
	}

	// Prefetch block 1 asynchronously and wait for it to populate cache.
	ra.PrefetchAsync(ctx, 1)
	deadline := time.Now().Add(2 * time.Second)
	for ra.BackendCalls() < 2 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if got := ra.BackendCalls(); got != 2 {
		t.Fatalf("expected async prefetch to issue 2nd backend call, got %d", got)
	}

	// Reading within prefetched block 1 must be served strictly from cache.
	b1 := make([]byte, 512)
	if _, err := ra.ReadAtContext(ctx, b1, blockSize+4096); err != nil {
		t.Fatalf("read block 1: %v", err)
	}
	if !bytes.Equal(b1, data[blockSize+4096:blockSize+4096+512]) {
		t.Fatalf("block 1 payload mismatch")
	}
	if got := ra.BackendCalls(); got != 2 {
		t.Fatalf("expected cached block 1 read without backend call, got %d calls", got)
	}

	// Touch block 0 so block 1 becomes LRU (maxBlocks = 2).
	b0 := make([]byte, 64)
	if _, err := ra.ReadAtContext(ctx, b0, 777); err != nil {
		t.Fatalf("touch block 0: %v", err)
	}
	if got := ra.BackendCalls(); got != 2 {
		t.Fatalf("expected cached block 0 touch to stay at 2 calls, got %d", got)
	}

	// Reading block 2 evicts block 1 (LRU), keeping block 0 warm.
	b2 := make([]byte, 256)
	if _, err := ra.ReadAtContext(ctx, b2, 2*blockSize+333); err != nil {
		t.Fatalf("read block 2: %v", err)
	}
	if !bytes.Equal(b2, data[2*blockSize+333:2*blockSize+333+256]) {
		t.Fatalf("block 2 payload mismatch")
	}
	if got := ra.BackendCalls(); got != 3 {
		t.Fatalf("expected block 2 fetch to bring calls to 3, got %d", got)
	}

	// Block 0 should still be cached.
	if _, err := ra.ReadAtContext(ctx, b0, 999); err != nil {
		t.Fatalf("re-read block 0: %v", err)
	}
	if got := ra.BackendCalls(); got != 3 {
		t.Fatalf("expected block 0 to stay MRU-cached (calls=3), got %d", got)
	}

	// Block 1 was evicted, so reading it requires a fresh backend fetch.
	if _, err := ra.ReadAtContext(ctx, b1, blockSize+128); err != nil {
		t.Fatalf("re-read evicted block 1: %v", err)
	}
	if got := ra.BackendCalls(); got != 4 {
		t.Fatalf("expected evicted block 1 re-read to trigger 4th call, got %d", got)
	}

	// Cancelled context on an uncached block returns context.Canceled without hanging.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := ra.ReadAtContext(cctx, make([]byte, 16), 3*blockSize); err == nil {
		t.Fatalf("expected error on cancelled context for uncached block")
	}
}

func TestInspectRemoteFileUsesBufferedBlocksAndMinimalRangeCalls(t *testing.T) {
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg isn't installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe isn't installed")
	}

	dir := t.TempDir()
	fontPath := filepath.Join(dir, "OverlordFont.ttf")
	fontPayload := bytes.Repeat([]byte("OTTOOVERLORDFONT"), (1<<20+65536)/16)
	if err := os.WriteFile(fontPath, fontPayload, 0o600); err != nil {
		t.Fatal(err)
	}

	mkvPath := filepath.Join(dir, "overlord_test.mkv")
	cmd := exec.Command(ffmpegBin,
		"-y",
		"-f", "lavfi", "-i", "testsrc=size=1280x720:rate=24:d=2",
		"-f", "lavfi", "-i", "sine=frequency=480:duration=2",
		"-attach", fontPath,
		"-metadata:s:t", "mimetype=application/x-truetype-font",
		"-c:v", "libx264", "-preset", "ultrafast", "-crf", "28",
		"-c:a", "aac",
		"-metadata:s:a:0", "language=jpn",
		"-metadata:s:a:0", "title=JPN AAC 2.0",
		mkvPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg generate >1MiB mkv failed: %v\n%s", err, string(out))
	}

	mkvData, err := os.ReadFile(mkvPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(mkvData) <= 1<<20 {
		t.Fatalf("expected synthetic MKV > 1 MiB, got %d bytes", len(mkvData))
	}

	var rangeCalls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/download" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Cookie") != "session=test" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Range") != "" {
			rangeCalls.Add(1)
		}
		http.ServeContent(w, r, "overlord_test.mkv", time.Time{}, bytes.NewReader(mkvData))
	}))
	defer srv.Close()

	client, err := anitsu.NewClientWithCookie(srv.URL, "session=test")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	info, err := InspectRemoteFile(ctx, client, "/Animes/O/Overlord/ep01.mkv", int64(len(mkvData)))
	if err != nil {
		t.Fatalf("InspectRemoteFile failed: %v", err)
	}
	if info.Engine != "ffprobe" {
		t.Fatalf("expected engine ffprobe, got %q", info.Engine)
	}
	if len(info.Video) != 1 || info.Video[0].Width != 1280 || info.Video[0].Height != 720 {
		t.Fatalf("unexpected video streams: %+v", info.Video)
	}
	if len(info.Audio) != 1 {
		t.Fatalf("unexpected audio streams: %+v", info.Audio)
	}
	if info.FontCount < 1 {
		t.Fatalf("expected embedded font attachment to be reported, got FontCount=%d", info.FontCount)
	}
	if info.DurationSec <= 0 || info.Score.Total <= 0 {
		t.Fatalf("expected positive duration and score, got dur=%.2f score=%d", info.DurationSec, info.Score.Total)
	}
	if calls := rangeCalls.Load(); calls > 8 {
		t.Fatalf("expected buffered block reads to keep HTTP Range requests <= 8, got %d", calls)
	}
}
