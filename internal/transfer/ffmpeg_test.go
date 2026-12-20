package transfer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/inspect"
)

// makeReencodeInput writes a 30 s Matroska test video (H.264 + AAC) and
// returns its path. It is long enough that losing half of it is far more
// than the slack encodeEndedEarly allows.
func makeReencodeInput(t *testing.T) string {
	t.Helper()
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}
	src := filepath.Join(t.TempDir(), "src.mkv")
	cmd := exec.Command(ffmpegBin, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-t", "30", "-c:v", "libx264", "-preset", "ultrafast", "-crf", "30",
		"-c:a", "aac", "-b:a", "64k", src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("unable to create test video: %v (%s)", err, out)
	}
	return src
}

// fastReencodeOpts transcodes quickly enough for tests.
func fastReencodeOpts() ReencodeOptions {
	return ReencodeOptions{Enabled: true, VideoCodec: "libx264", Preset: "ultrafast", CRF: 35, AudioCodec: "copy"}
}

var errConnReset = errors.New("connection reset by peer")

// breakingReader reads f from off. The first time it reaches failAt it fails
// like a reset connection while breaks are left (using one), and reads on
// otherwise.
type breakingReader struct {
	f       *os.File
	off     int64
	failAt  int64
	breaks  *atomic.Int32
	settled bool // reached failAt: broke there or read on
	broke   bool
}

func (r *breakingReader) Read(p []byte) (int, error) {
	if r.broke {
		return 0, errConnReset
	}
	if r.off >= r.failAt && !r.settled {
		r.settled = true
		if r.breaks.Add(-1) >= 0 {
			r.broke = true
			return 0, errConnReset
		}
	}
	if !r.settled {
		if rem := r.failAt - r.off; int64(len(p)) > rem {
			p = p[:rem]
		}
	}
	n, err := r.f.Read(p)
	r.off += int64(n)
	return n, err
}

func (r *breakingReader) Close() error { return r.f.Close() }

// serveBreakingInput serves src as an HTTP input whose replies break off
// on reaching the middle of the file, breaks times in all (ffmpeg's retries
// from there count too); after that they read on. It returns the URL and
// the count of breaks left.
func serveBreakingInput(t *testing.T, src string, breaks int32) (string, *atomic.Int32) {
	t.Helper()
	st, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	left := new(atomic.Int32)
	left.Store(breaks)
	url, closeFn, err := StartStreamHTTPInput(context.Background(), "ep01.mkv", st.Size(), func(_ context.Context, off int64) (io.ReadCloser, error) {
		f, err := os.Open(src)
		if err != nil {
			return nil, err
		}
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			f.Close()
			return nil, err
		}
		return &breakingReader{f: f, off: off, failAt: st.Size() / 2, breaks: left}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeFn)
	return url, left
}

func lowerReconnectDelay(t *testing.T) {
	prev := httpInputReconnectDelayMax
	httpInputReconnectDelayMax = 0 // one immediate retry, then give up
	t.Cleanup(func() { httpInputReconnectDelayMax = prev })
}

// ffmpeg exits 0 when reading its input fails partway, after finishing the
// output with what it read. That half episode must be an error, not a
// finished re-encode.
func TestReencodeFileRejectsAnHTTPInputThatBreaksOff(t *testing.T) {
	src := makeReencodeInput(t)
	lowerReconnectDelay(t)
	url, _ := serveBreakingInput(t, src, 1000)
	dst := filepath.Join(t.TempDir(), "out.mkv")

	err := ReencodeFile(context.Background(), url, dst, fastReencodeOpts(), NewTracker("test", nil), "ep01.mkv")
	if err == nil {
		got := probeInputDuration(context.Background(), dst, "")
		t.Fatalf("ReencodeFile accepted an input that broke off halfway: output plays %.1f s of 30 s", got)
	}
	if !strings.Contains(err.Error(), "leitura da entrada falhou") {
		t.Errorf("error does not say the input failed: %v", err)
	}
	if _, serr := os.Stat(dst); !os.IsNotExist(serr) {
		t.Errorf("incomplete output left at %s (stat err=%v)", dst, serr)
	}
}

// A reply that breaks off once is resumed from where it stopped, and the
// whole video comes out.
func TestReencodeFileResumesAnHTTPInputThatBreaksOffOnce(t *testing.T) {
	src := makeReencodeInput(t)
	lowerReconnectDelay(t)
	url, left := serveBreakingInput(t, src, 1)
	dst := filepath.Join(t.TempDir(), "out.mkv")
	// With the duration known nothing probes the input first, so the one
	// break lands in ffmpeg's own read (one request from byte 0).
	opts := fastReencodeOpts()
	opts.durationSec = 30

	if err := ReencodeFile(context.Background(), url, dst, opts, nil, "ep01.mkv"); err != nil {
		t.Fatalf("ReencodeFile after one broken reply: %v", err)
	}
	if left.Load() > 0 {
		t.Fatal("the input never broke off: the test checked nothing")
	}
	if got := probeInputDuration(context.Background(), dst, ""); got < 29 {
		t.Fatalf("output plays %.1f s, want the whole 30 s", got)
	}
}

// stallingBody serves data until stallAt, then sends nothing more until the
// client goes away, like a server that stops sending but keeps the
// connection open.
type stallingBody struct {
	*bytes.Reader
	ctx     context.Context
	stallAt int64
}

func (s *stallingBody) Read(p []byte) (int, error) {
	pos := s.Size() - int64(s.Len())
	if pos >= s.stallAt {
		<-s.ctx.Done()
		return 0, s.ctx.Err()
	}
	if rem := s.stallAt - pos; int64(len(p)) > rem {
		p = p[:rem]
	}
	return s.Reader.Read(p)
}

// A remote file whose server stops sending must end the HTTP input's reply
// (ffmpeg then asks again from that offset) instead of keeping ffmpeg
// waiting forever.
func TestRemoteHTTPInputEndsAStalledReply(t *testing.T) {
	defer SetReadIdleTimeout(300 * time.Millisecond)()
	payload := bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MiB
	stallAt := int64(len(payload) / 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/download" {
			http.NotFound(w, r)
			return
		}
		body := &stallingBody{Reader: bytes.NewReader(payload), ctx: r.Context(), stallAt: stallAt}
		http.ServeContent(w, r, "ep01.mkv", time.Time{}, body)
	}))
	defer srv.Close()
	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}
	url, closeFn, err := StartRemoteHTTPInput(context.Background(), client, "Animes/Letra S/Show/ep01.mkv", int64(len(payload)))
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if ctx.Err() != nil {
		t.Fatalf("the reply hung on the stalled server until the test gave up after %v", time.Since(start).Round(time.Second))
	}
	if int64(len(got)) != stallAt {
		t.Errorf("reply ended after %d bytes, want the %d sent before the stall", len(got), stallAt)
	}
}

// The progress percentage needs the input's duration. An HTTP input is
// probed as a URL, and a decision hands over the duration its probe found.
func TestReencodeDurationOfHTTPInputs(t *testing.T) {
	src := makeReencodeInput(t)
	url, _ := serveBreakingInput(t, src, 0)
	if got := probeInputDuration(context.Background(), url, ""); got < 29 || got > 31 {
		t.Errorf("probeInputDuration(HTTP input) = %.2f s, want about 30", got)
	}

	opts := fastReencodeOpts()
	dec := DecideReencodeFromInfo(inspect.VideoInfo{DurationSec: 1440}, nil, opts)
	if dec.EffectiveOpts.durationSec != 1440 {
		t.Errorf("decision carries duration %.0f s, want 1440", dec.EffectiveOpts.durationSec)
	}
	dec = DecideReencodeFromInfo(inspect.VideoInfo{DurationSec: 1440}, errors.New("probe failed"), opts)
	if dec.EffectiveOpts.durationSec != 0 {
		t.Errorf("decision from a failed probe carries duration %.0f s, want 0", dec.EffectiveOpts.durationSec)
	}
}

func TestEncodeEndedEarly(t *testing.T) {
	for _, c := range []struct {
		outSec, durSec float64
		want           bool
	}{
		{15, 30, true},      // half of a short clip
		{1436, 1440, false}, // 4 s short of a 24 min episode: within 5 s
		{1430, 1440, true},  // 10 s short of it
		{115.5, 120, true},  // 4.5 s short of 2 min: more than 2%
		{118, 120, false},   // 2 s short of 2 min: within 2%
		{28.5, 30, true},    // 1.5 s short of 30 s: more than the 1 s floor
		{29.2, 30, false},   // within the 1 s floor
		{0.96, 1, false},    // a 1 s clip ends one frame before its duration
		{100, 0, true},      // no known duration: any read error counts
	} {
		if got := encodeEndedEarly(int64(c.outSec*1e6), c.durSec); got != c.want {
			t.Errorf("encodeEndedEarly(%.1f s of %.0f s) = %v, want %v", c.outSec, c.durSec, got, c.want)
		}
	}
}

func TestCreateReencodeTempDirPrefersRealDiskOverTmpfs(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "cache")
	dlDir := filepath.Join(root, "downloads")
	smallTmp := filepath.Join(root, "small_tmp")
	t.Setenv("ANICLI_CACHE_DIR", cacheDir)
	t.Setenv("ANICLI_DATA_DIR", filepath.Join(root, "data"))
	t.Setenv("ANICLI_TMP_DIR", "")
	t.Setenv("TMPDIR", smallTmp)

	cleanCache := filepath.Clean(filepath.Join(cacheDir, "tmp"))
	cleanDL := filepath.Clean(filepath.Join(dlDir, ".tmp"))
	cleanTmp := filepath.Clean(smallTmp)

	mockSpace := func(p string) (uint64, bool, bool) {
		c := filepath.Clean(p)
		switch {
		case c == cleanTmp || strings.HasPrefix(c, cleanTmp+string(filepath.Separator)):
			// Simulate /tmp as a 1.9 GiB tmpfs mount.
			return 1900 << 20, true, true
		case c == cleanDL || strings.HasPrefix(c, cleanDL+string(filepath.Separator)):
			// Simulate DownloadDir on a 900 GiB disk.
			return 900 << 30, false, true
		case c == cleanCache || strings.HasPrefix(c, cleanCache+string(filepath.Separator)):
			// Simulate CacheDir on a 50 GiB disk.
			return 50 << 30, false, true
		default:
			return 10 << 30, false, true
		}
	}

	dir, avail, err := createReencodeTempDirWithRanker(ReencodeOptions{
		FallbackTempDir: cleanDL,
	}, "test-reenc-", mockSpace)
	if err != nil {
		t.Fatalf("createReencodeTempDirWithRanker failed: %v", err)
	}
	defer os.RemoveAll(dir)

	if !strings.HasPrefix(dir, cleanDL) {
		t.Fatalf("expected largest non-tmpfs DownloadDir %q, got %q", cleanDL, dir)
	}
	if avail != 900<<30 {
		t.Fatalf("expected avail=%d, got %d", uint64(900<<30), avail)
	}
}

func TestCreateReencodeTempDirRespectsExplicitOverrides(t *testing.T) {
	explicit := filepath.Join(t.TempDir(), "custom-scratch")
	t.Setenv("ANICLI_TMP_DIR", explicit)

	dir, _, err := CreateReencodeTempDir(ReencodeOptions{}, "explicit-")
	if err != nil {
		t.Fatalf("CreateReencodeTempDir with ANICLI_TMP_DIR failed: %v", err)
	}
	defer os.RemoveAll(dir)
	if !strings.HasPrefix(dir, explicit) {
		t.Fatalf("expected temp dir under ANICLI_TMP_DIR %q, got %q", explicit, dir)
	}
}

func TestFFmpegNoSpaceErrorDetection(t *testing.T) {
	if !isFFmpegNoSpaceError(errors.New("exit status 228"), "Error writing trailer: No space left on device") {
		t.Fatalf("expected detection from stderr text")
	}
}

func TestEffectiveFFmpegThreadsAndLowRAM(t *testing.T) {
	// 4 cores, 3.6 GiB RAM -> auto uses 3 threads (leaving 1 core free, no 2x slowdown).
	if got := effectiveFFmpegThreads(ReencodeOptions{}, 4, 3600<<20); got != 3 {
		t.Fatalf("expected 3 threads on 4-core 3.6GiB system, got %d", got)
	}
	// Ultra-tight <=2 GiB RAM -> caps down to 2 threads.
	if got := effectiveFFmpegThreads(ReencodeOptions{}, 4, 2<<30); got != 2 {
		t.Fatalf("expected 2 threads on 4-core 2GiB system, got %d", got)
	}
	// Explicit override respected.
	if got := effectiveFFmpegThreads(ReencodeOptions{Threads: 4}, 4, 3600<<20); got != 4 {
		t.Fatalf("expected explicit 4 threads, got %d", got)
	}
}

func TestTrackerTranscodeProgressDoesNotGetOverwrittenByPrefetch(t *testing.T) {
	tr := NewTracker("Stream Test", nil)
	tr.InitFiles([]string{"ep01.mkv", "ep02.mkv"}, []int64{1000, 1000})
	tr.SetTotalBytes(2000)
	tr.SetStage(StageTranscoding, "Re-encodando...")

	tr.UpdateFile("ep01.mkv", 1000, 1000, "re-enc", "")
	// Prefetch of ep02 must not replace ep01 as CurrentFile while ep01 is re-encoding.
	tr.UpdateFile("ep02.mkv", 250, 1000, "baixando", "")
	tr.SetTranscodeProgress(0.01, 0.5, 1980, 2000, "0.50x", "ffmpeg  1% · 00:10/16:40 · 0.50x")

	snap := tr.Snapshot()
	if snap.CurrentFile != "ep01.mkv" {
		t.Fatalf("expected CurrentFile=ep01.mkv during re-encode, got %q", snap.CurrentFile)
	}
	if snap.EncodePercent <= 0 || snap.EncodePercent > 1.5 {
		t.Fatalf("expected EncodePercent ~0.5%% (0.01/2), got %.2f", snap.EncodePercent)
	}
	if snap.EncodeSpeed != "0.50x" {
		t.Fatalf("expected EncodeSpeed=0.50x, got %q", snap.EncodeSpeed)
	}
	// Immediate ETA right at 1% of episode 1 instead of "--:--": ~1980 + 2000 = 3980s.
	if snap.ETA < 3900*time.Second || snap.ETA > 4050*time.Second {
		t.Fatalf("expected immediate transcode ETA ~3980s at 1%%, got %v", snap.ETA)
	}
}
