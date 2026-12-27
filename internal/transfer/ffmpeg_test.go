package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
		got := probeInput(context.Background(), dst, "").durationSec
		t.Fatalf("ReencodeFile accepted an input that broke off halfway: output plays %.1f s of 30 s", got)
	}
	if !strings.Contains(err.Error(), "reading the input failed") {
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
	opts.input = inputFacts{known: true, durationSec: 30}

	if err := ReencodeFile(context.Background(), url, dst, opts, nil, "ep01.mkv"); err != nil {
		t.Fatalf("ReencodeFile after one broken reply: %v", err)
	}
	if left.Load() > 0 {
		t.Fatal("the input never broke off: the test checked nothing")
	}
	if got := probeInput(context.Background(), dst, "").durationSec; got < 29 {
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
	if got := probeInput(context.Background(), url, "").durationSec; got < 29 || got > 31 {
		t.Errorf("probeInput(HTTP input) found %.2f s, want about 30", got)
	}

	opts := fastReencodeOpts()
	// MPEG-4 video: not the target codec, so the decision does not skip it.
	probed := inspect.VideoInfo{DurationSec: 1440, Video: []inspect.VideoStream{{Codec: "MPEG-4"}}}
	dec := DecideReencodeFromInfo(probed, nil, opts)
	if in := dec.EffectiveOpts.input; !in.known || in.durationSec != 1440 {
		t.Errorf("decision carries %+v, want a known duration of 1440 s", in)
	}
	dec = DecideReencodeFromInfo(probed, errors.New("probe failed"), opts)
	if in := dec.EffectiveOpts.input; in.known || in.durationSec != 0 {
		t.Errorf("decision from a failed probe carries %+v, want nothing known", in)
	}
	// Callers that skip probing pass an empty info and no error.
	dec = DecideReencodeFromInfo(inspect.VideoInfo{}, nil, opts)
	if dec.EffectiveOpts.input.known {
		t.Errorf("decision without a probe claims to know the input: %+v", dec.EffectiveOpts.input)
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
	// What the windows name is where it goes.
	other := t.TempDir()
	if got := ReencodeTempParent(ReencodeOptions{TempDir: other}); got != explicit {
		t.Errorf("ReencodeTempParent = %q with ANICLI_TMP_DIR, want %q", got, explicit)
	}
	t.Setenv("ANICLI_TMP_DIR", "")
	if got := ReencodeTempParent(ReencodeOptions{TempDir: other}); got != other {
		t.Errorf("ReencodeTempParent = %q with temp_dir, want %q", got, other)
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
	tr.SetStage(StageTranscoding, "Re-encoding...")

	tr.UpdateFile("ep01.mkv", 1000, 1000, "re-enc", "")
	// Prefetch of ep02 must not replace ep01 as CurrentFile while ep01 is re-encoding.
	tr.UpdateFile("ep02.mkv", 250, 1000, "running", "")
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

// makeShortVideo writes a small H.264 test video (secs seconds, w x h)
// in a container chosen by ext and returns its path.
func makeShortVideo(t *testing.T, secs float64, size, ext string) string {
	t.Helper()
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	src := filepath.Join(t.TempDir(), "src"+ext)
	cmd := exec.Command(ffmpegBin, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size="+size+":rate=24",
		"-t", strconv.FormatFloat(secs, 'f', -1, 64), "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("unable to create test video: %v (%s)", err, out)
	}
	return src
}

// makeMP4WithTextSubtitles writes a 4 s MP4 with two mov_text subtitle
// streams, "Hello" and "World".
func makeMP4WithTextSubtitles(t *testing.T) string {
	t.Helper()
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}
	dir := t.TempDir()
	var subs []string
	for _, text := range []string{"Hello", "World"} {
		p := filepath.Join(dir, text+".srt")
		if err := os.WriteFile(p, []byte("1\n00:00:00,500 --> 00:00:03,000\n"+text+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		subs = append(subs, p)
	}
	src := filepath.Join(dir, "subs.mp4")
	cmd := exec.Command(ffmpegBin, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=160x90:rate=24", "-i", subs[0], "-i", subs[1],
		"-map", "0:v", "-map", "1:s", "-map", "2:s", "-t", "4",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:s", "mov_text", src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("unable to create MP4 with mov_text subtitles: %v (%s)", err, out)
	}
	return src
}

// An MP4's text subtitles (mov_text) cannot go into Matroska as they are:
// ffmpeg failed the whole re-encode. They come out as SubRip, whether
// ReencodeFile probes the input itself, reads it over HTTP, or is handed
// what the decision's probe found.
func TestReencodeFileConvertsMP4TextSubtitles(t *testing.T) {
	src := makeMP4WithTextSubtitles(t)
	url, _ := serveBreakingInput(t, src, 0)
	// A skip rule makes the decision probe; the source's H.264 is not skipped.
	skipping := fastReencodeOpts()
	skipping.DisableSkipSameCodec = true
	skipping.SkipCodecs = []string{"AV1"}
	decided := DecideLocalReencode(context.Background(), src, skipping)
	if decided.SkipAll || !decided.EffectiveOpts.input.known {
		t.Fatal("the decision did not probe the input")
	}
	for _, c := range []struct {
		name string
		in   string
		opts ReencodeOptions
	}{
		{"local file", src, fastReencodeOpts()},
		{"HTTP input", url, fastReencodeOpts()},
		{"decided", src, decided.EffectiveOpts},
	} {
		t.Run(c.name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "out.mkv")
			if err := ReencodeFile(context.Background(), c.in, dst, c.opts, nil, "subs.mkv"); err != nil {
				t.Fatalf("ReencodeFile: %v", err)
			}
			info, err := inspect.InspectLocal(context.Background(), dst)
			if err != nil {
				t.Fatal(err)
			}
			if len(info.Subtitles) != 2 || info.Subtitles[0].Codec != "SRT" || info.Subtitles[1].Codec != "SRT" {
				t.Fatalf("output subtitles %+v, want two SubRip streams", info.Subtitles)
			}
			out, err := exec.Command("ffmpeg", "-v", "error", "-i", dst, "-map", "0:s:1", "-f", "srt", "-").Output()
			if err != nil || !strings.Contains(string(out), "World") {
				t.Fatalf("second subtitle stream lost its text: %q (%v)", out, err)
			}
		})
	}
}

// Only the subtitle streams Matroska cannot hold are converted; the rest
// are copied, and the indexes count subtitle streams alone.
func TestBuildFFmpegArgsConvertsOnlyMovText(t *testing.T) {
	opts := fastReencodeOpts().withDefaults()
	opts.input = inputFacts{known: true, subCodecs: []string{"ASS/SSA", "MOV_TEXT", "PGS", "SRT"}}
	args := strings.Join(buildFFmpegArgs("in.mp4", "out.mkv", opts), " ")
	if !strings.Contains(args, "-c:s copy -c:s:1 subrip -c:t copy") {
		t.Fatalf("args %q should copy subtitles and convert only the second stream", args)
	}
}

// libsvtav1 numbers its presets: the default "medium" made ffmpeg fail with
// `Unable to parse "preset" option value "medium"`.
func TestReencodeFileWithSVTAV1AndANamedPreset(t *testing.T) {
	if err := exec.Command("ffmpeg", "-hide_banner", "-h", "encoder=libsvtav1").Run(); err != nil {
		t.Skip("ffmpeg not available")
	}
	if out, _ := exec.Command("ffmpeg", "-hide_banner", "-h", "encoder=libsvtav1").Output(); strings.Contains(string(out), "not recognized") {
		t.Skip("ffmpeg has no libsvtav1")
	}
	src := makeShortVideo(t, 1, "320x180", ".mkv")
	dst := filepath.Join(t.TempDir(), "out.mkv")
	opts := ReencodeOptions{Enabled: true, VideoCodec: "libsvtav1", Preset: "medium", CRF: 35}
	if err := ReencodeFile(context.Background(), src, dst, opts, nil, "ep01.mkv"); err != nil {
		t.Fatalf("ReencodeFile with libsvtav1 and preset medium: %v", err)
	}
	info, err := inspect.InspectLocal(context.Background(), dst)
	if err != nil || len(info.Video) == 0 || info.Video[0].Codec != "AV1" {
		t.Fatalf("want an AV1 output, got %+v (%v)", info, err)
	}
}

var encoderOptionLine = func(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?m)^\s+` + regexp.QuoteMeta(name) + `\s`)
}

// Every preset name, and the CRF, must reach each encoder as a value its
// own options take: ffmpeg refuses to start on one they do not ("Unable to
// parse option value"), and ignores (with a warning) an option the encoder
// does not have. Hardware encoders cannot run here, but ffmpeg checks the
// values before it opens the device.
func TestEncoderArgsParseForEveryPresetName(t *testing.T) {
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	src := makeShortVideo(t, 0.25, "128x72", ".mkv")
	generic := []string{"-b:v", "-global_quality"} // AVCodecContext's, not the encoder's
	for _, enc := range []string{
		"libx264", "libx265", "libsvtav1",
		"h264_nvenc", "hevc_nvenc", "av1_nvenc",
		"h264_qsv", "hevc_qsv", "av1_qsv",
		"h264_amf", "hevc_amf", "av1_amf",
		"h264_vaapi", "hevc_vaapi", "av1_vaapi",
	} {
		t.Run(enc, func(t *testing.T) {
			t.Parallel()
			help, _ := exec.Command(ffmpegBin, "-hide_banner", "-h", "encoder="+enc).Output()
			if len(help) == 0 || strings.Contains(string(help), "not recognized") {
				t.Skipf("ffmpeg has no %s", enc)
			}
			tried := map[string]bool{}
			for _, preset := range x264Presets {
				own := append(presetArgs(enc, preset), qualityArgs(enc, 24)...)
				for _, a := range own {
					if strings.HasPrefix(a, "-") && !slices.Contains(generic, a) && !encoderOptionLine(a).Match(help) {
						t.Errorf("%s has no option %s (preset %s)", enc, a, preset)
					}
				}
				key := strings.Join(own, " ")
				if tried[key] {
					continue
				}
				tried[key] = true
				opts := ReencodeOptions{VideoCodec: enc, Preset: preset, CRF: 24}.withDefaults()
				dst := filepath.Join(t.TempDir(), "out.mkv")
				out, err := exec.Command(ffmpegBin, buildFFmpegArgs(src, dst, opts)...).CombinedOutput()
				for _, bad := range []string{"Unable to parse", "Error setting option", "Unrecognized option", "Invalid value"} {
					if strings.Contains(string(out), bad) {
						t.Errorf("%s refused %q (preset %s): %s", enc, key, preset, out)
					}
				}
				if strings.HasPrefix(enc, "lib") && err != nil {
					t.Errorf("%s with %q (preset %s) failed: %v (%s)", enc, key, preset, err, out)
				}
			}
		})
	}
}

// Hardware encoders ignore -crf: each gets its own constant-quality control.
func TestQualityArgsPerEncoder(t *testing.T) {
	for _, c := range []struct {
		enc  string
		want string
	}{
		{"libx265", "-crf 24"},
		{"libx264", "-crf 24"},
		{"libsvtav1", "-crf 24"},
		{"hevc_nvenc", "-rc vbr -cq 24 -b:v 0"},
		{"av1_nvenc", "-rc vbr -cq 24 -b:v 0"},
		{"hevc_qsv", "-global_quality 24"},
		{"hevc_vaapi", "-qp 24"},
		{"av1_vaapi", ""},
		{"h264_amf", "-rc cqp -qp_i 24 -qp_p 24 -qp_b 24"},
		{"hevc_amf", "-rc cqp -qp_i 24 -qp_p 24"},
		{"av1_amf", ""},
		{"hevc_videotoolbox", ""},
	} {
		if got := strings.Join(qualityArgs(c.enc, 24), " "); got != c.want {
			t.Errorf("qualityArgs(%s) = %q, want %q", c.enc, got, c.want)
		}
	}
	// The user's own quality flag wins.
	opts := ReencodeOptions{VideoCodec: "hevc_nvenc", CRF: 24, ExtraArgs: []string{"-cq", "30"}}.withDefaults()
	if args := strings.Join(buildFFmpegArgs("in.mkv", "out.mkv", opts), " "); strings.Contains(args, "-cq 24") {
		t.Errorf("extra -cq 30 should replace ours: %q", args)
	}
}

// presetArgs maps x264's names onto each encoder's own presets.
func TestPresetArgsPerEncoder(t *testing.T) {
	for _, c := range []struct {
		enc, preset, want string
	}{
		{"libx265", "slow", "-preset slow"},
		{"libsvtav1", "medium", "-preset 8"},
		{"libsvtav1", "ultrafast", "-preset 13"},
		{"libsvtav1", "placebo", "-preset 4"},
		{"libsvtav1", "6", "-preset 6"},
		{"hevc_nvenc", "medium", "-preset p4"},
		{"hevc_nvenc", "slow", "-preset p5"},
		{"hevc_nvenc", "ultrafast", "-preset p1"},
		{"hevc_nvenc", "placebo", "-preset p7"},
		{"hevc_nvenc", "p6", "-preset p6"},
		{"hevc_qsv", "ultrafast", "-preset veryfast"},
		{"hevc_qsv", "slower", "-preset slower"},
		{"hevc_qsv", "placebo", "-preset veryslow"},
		{"hevc_amf", "veryfast", "-quality speed"},
		{"hevc_amf", "medium", "-quality balanced"},
		{"hevc_amf", "slow", "-quality quality"},
		{"hevc_vaapi", "medium", ""},
		{"libaom-av1", "medium", ""},
		{"libvvenc", "medium", "-preset medium"},
	} {
		if got := strings.Join(presetArgs(c.enc, c.preset), " "); got != c.want {
			t.Errorf("presetArgs(%s, %s) = %q, want %q", c.enc, c.preset, got, c.want)
		}
	}
}

// -threads does not cap x265 (ffmpeg makes it x265's frame threads, which
// only adds memory); its worker pool is capped instead.
func TestX265ThreadsCapItsPool(t *testing.T) {
	opts := ReencodeOptions{VideoCodec: "libx265", Threads: 3, CRF: 24}.withDefaults()
	args := buildFFmpegArgs("in.mkv", "out.mkv", opts)
	if slices.Contains(args, "-threads") {
		t.Errorf("libx265 gets -threads: %q", args)
	}
	i := slices.Index(args, "-x265-params")
	if i < 0 || !strings.HasPrefix(args[i+1], "pools=3:frame-threads=2") {
		t.Fatalf("libx265 should get pools=3:frame-threads=2, got %q", args)
	}

	opts.ExtraArgs = []string{"-x265-params", "pools=8"}
	if args := buildFFmpegArgs("in.mkv", "out.mkv", opts); slices.Index(args, "-x265-params") != slices.Index(args, "pools=8")-1 {
		t.Errorf("extra -x265-params should replace ours: %q", args)
	}

	opts = ReencodeOptions{VideoCodec: "libx264", Threads: 3}.withDefaults()
	if args := strings.Join(buildFFmpegArgs("in.mkv", "out.mkv", opts), " "); !strings.Contains(args, "-threads 3") {
		t.Errorf("libx264 should get -threads 3: %q", args)
	}

	// On a low-RAM machine the lookahead shrinks, but never below the
	// preset's B-frame runs (x265 refused veryslow and placebo with 8).
	for preset, want := range map[string]int{"ultrafast": 0, "medium": 8, "slow": 16, "placebo": 16, "": 16} {
		if got := x265LowRAMLookahead(preset); got != want {
			t.Errorf("x265LowRAMLookahead(%q) = %d, want %d", preset, got, want)
		}
	}

	for n, want := range map[int]int{1: 1, 2: 1, 3: 1, 4: 2, 7: 2, 8: 3, 16: 4, 32: 5} {
		if got := x265FrameThreads(n); got != want {
			t.Errorf("x265FrameThreads(%d) = %d, want %d", n, got, want)
		}
	}
}

// The cause of an ffmpeg failure is logged first; what follows is mostly
// its consequences, and SVT-AV1 prints a banner whatever the log level.
func TestFFmpegErrorSummaryKeepsTheCause(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"bad option", []string{
			`[libsvtav1 @ 0x61c080227dc0] [Eval @ 0x7ffd3bf51770] Undefined constant or missing '(' in 'medium'`,
			`[libsvtav1 @ 0x61c080227dc0] Unable to parse "preset" option value "medium"`,
			`[libsvtav1 @ 0x61c080227dc0] Error setting option preset to value medium.`,
			`[vost#0:0/libsvtav1 @ 0x61c0802c7300] Error applying encoder options: Invalid argument`,
			`Error opening output file /home/u/.cache/anicli/tmp/reenc-1/Some Anime - 01.mkv.`,
			`Error opening output files: Invalid argument`,
		}, `[libsvtav1] [Eval] Undefined constant or missing '(' in 'medium' | [libsvtav1] Unable to parse "preset" option value "medium" | … | [vost#0:0/libsvtav1] Error applying encoder options: Invalid argument`},
		{"mov_text", []string{
			`[matroska @ 0x5df2dc435b80] Subtitle codec mov_text (94213) is not supported.`,
			`[out#0/matroska @ 0x5df2dc3a0980] Could not write header (incorrect codec parameters ?): Function not implemented`,
			`[vf#0:0 @ 0x5df2dc33d7c0] Error sending frames to consumers: Function not implemented`,
			`[vf#0:0 @ 0x5df2dc33d7c0] Task finished with error: Function not implemented`,
			`[vf#0:0 @ 0x5df2dc33d7c0] Terminating thread with error: Function not implemented`,
			`[out#0/matroska @ 0x5df2dc3a0980] Nothing was written into output file, because at least one of its streams received no packets.`,
		}, `[matroska] Subtitle codec mov_text (94213) is not supported. | [out#0/matroska] Could not write header (incorrect codec parameters ?): Function not implemented`},
		{"SVT banner", []string{
			"Svt[info]: -------------------------------------------",
			"Svt[info]: SVT [version]:	SVT-AV1 Encoder Lib v4.3.0",
			"Svt[warn]: Preset M12 is mapped to M11.",
			"Svt[error]: Instance 1: Source Width must be at least 4",
			"SvtMalloc[info]: you have no memory leak",
		}, "Svt[error]: Instance 1: Source Width must be at least 4"},
		{"late cause", append(slices.Repeat([]string{"[h264 @ 0x1] error while decoding MB 4 2, bytestream -5"}, 50),
			"[h264 @ 0x1] concealing 100 DC, 100 AC, 100 MV errors in P frame",
			"[out#0/matroska @ 0x2] Error muxing a packet: Input/output error",
			"Conversion failed!"),
			"[h264] error while decoding MB 4 2, bytestream -5 | [h264] concealing 100 DC, 100 AC, 100 MV errors in P frame | [out#0/matroska] Error muxing a packet: Input/output error"},
		{"only consequences", []string{"Conversion failed!"}, "Conversion failed!"},
	} {
		var e ffmpegStderr
		for _, l := range c.lines {
			e.add(l)
		}
		if got := e.summary(); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}

	var e ffmpegStderr
	e.add("[out#0/matroska @ 0x2] Error writing trailer: No space left on device")
	e.add("SvtMalloc[info]: you have no memory leak")
	if !e.noSpace {
		t.Error("a full disk went unnoticed")
	}
}

// Episode paths are long, and the error ffmpeg logs about them came last:
// keeping the tail of the log cut off the line that said what was wrong.
func TestReencodeFileErrorNamesTheCause(t *testing.T) {
	src := makeShortVideo(t, 0.5, "160x90", ".mkv")
	dir := filepath.Join(t.TempDir(), "[SubsPlease] Sousou no Frieren - Beyond Journey's End (Season 2)", "Season 2")
	dst := filepath.Join(dir, "[SubsPlease] Sousou no Frieren - Beyond Journey's End - 29 (1080p) [ABCDEF12].mkv.reenc.tmp")
	opts := ReencodeOptions{Enabled: true, VideoCodec: "libx264", Preset: "medium", CRF: 30, ExtraArgs: []string{"-tune", "nosuchtune"}}
	err := ReencodeFile(context.Background(), src, dst, opts, nil, "ep.mkv")
	if err == nil {
		t.Fatal("ReencodeFile accepted an unknown x264 tune")
	}
	if !strings.Contains(err.Error(), "nosuchtune") {
		t.Fatalf("error does not say what was wrong: %v", err)
	}
	if strings.Contains(err.Error(), " @ 0x") {
		t.Errorf("error keeps ffmpeg's memory addresses: %v", err)
	}
}

// makeLowBitrateVideo writes a 6 s MP4 (H.264 at 60 kb/s, AAC) that any
// high-quality re-encode makes larger, as happens with sources already
// encoded at a low bitrate.
func makeLowBitrateVideo(t *testing.T) string {
	t.Helper()
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}
	src := filepath.Join(t.TempDir(), "low.mp4")
	cmd := exec.Command(ffmpegBin, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-t", "6", "-c:v", "libx264", "-preset", "ultrafast", "-b:v", "60k",
		"-c:a", "aac", "-b:a", "32k", src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("unable to create test video: %v (%s)", err, out)
	}
	return src
}

// videoStreamHash returns the size and MD5 of the packets of p's first
// video stream: the same for a stream copy, different for a re-encode.
func videoStreamHash(t *testing.T, p string) string {
	t.Helper()
	return streamHash(t, p, "0:v:0")
}

// streamHash is videoStreamHash for the stream that spec maps.
func streamHash(t *testing.T, p, spec string) string {
	t.Helper()
	out, err := exec.Command("ffmpeg", "-v", "error", "-i", p, "-map", spec, "-c", "copy",
		"-f", "streamhash", "-hash", "md5", "-").Output()
	if err != nil {
		t.Fatalf("hash %s of %s: %v", spec, p, err)
	}
	for _, ln := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(ln, "0,") {
			return strings.Join(strings.Fields(ln), " ")
		}
	}
	t.Fatalf("no stream hash for %s in %q", p, out)
	return ""
}

func fileSize(t *testing.T, p string) int64 {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Size()
}

// A re-encode is lossy: one that comes out no smaller than its source (here
// 3.6 times larger) only makes the video worse. The source's video stream
// is then copied as it is, however ReencodeFile reads the source; audio
// keeps its own setting, and a video filter, which ffmpeg cannot apply to a
// copied stream, is left out. --force-reencode keeps the re-encode, and so
// does a copy that fails.
func TestReencodeFileKeepsTheSourceVideoWhenTheReencodeIsNoSmaller(t *testing.T) {
	src := makeLowBitrateVideo(t)
	srcHash := videoStreamHash(t, src)
	srcSize := fileSize(t, src)
	inflate := ReencodeOptions{Enabled: true, VideoCodec: "libx264", Preset: "ultrafast", CRF: 10, AudioCodec: "copy"}

	encode := func(t *testing.T, input string, opts ReencodeOptions, prepare func(dst string)) (string, *Tracker) {
		t.Helper()
		dst := filepath.Join(t.TempDir(), "out.mkv")
		if prepare != nil {
			prepare(dst)
		}
		tr := NewTracker("test", nil)
		if err := ReencodeFile(context.Background(), input, dst, opts, tr, "ep01.mkv"); err != nil {
			t.Fatalf("ReencodeFile: %v", err)
		}
		if _, err := os.Stat(dst + ".copy"); err == nil {
			if st, _ := os.Stat(dst + ".copy"); !st.IsDir() {
				t.Error("the copy's temporary file was left behind")
			}
		}
		return dst, tr
	}
	expectCopy := func(t *testing.T, dst string, tr *Tracker) {
		t.Helper()
		if got := videoStreamHash(t, dst); got != srcHash {
			t.Errorf("video was not copied from the source:\n got %s\nwant %s", got, srcHash)
		}
		if act := tr.Snapshot().Activity; !strings.Contains(act, "the original video was kept") {
			t.Errorf("activity does not say the original was kept: %q", act)
		}
	}
	expectReencode := func(t *testing.T, dst string) {
		t.Helper()
		if videoStreamHash(t, dst) == srcHash {
			t.Error("the re-encode was replaced by the source's video")
		}
		if sz := fileSize(t, dst); sz < srcSize*2 {
			t.Errorf("output is %d bytes, want the re-encode (over %d)", sz, srcSize*2)
		}
	}

	t.Run("local file", func(t *testing.T) {
		dst, tr := encode(t, src, inflate, nil)
		expectCopy(t, dst, tr)
		if sz := fileSize(t, dst); sz > srcSize*11/10 {
			t.Errorf("output is %d bytes, source %d", sz, srcSize)
		}
		info, err := inspect.InspectLocalWithFFprobe(context.Background(), dst, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(info.Audio) != 1 {
			t.Errorf("output has %d audio streams, want 1", len(info.Audio))
		}
	})
	t.Run("HTTP input", func(t *testing.T) {
		url, _ := serveBreakingInput(t, src, 0)
		dst, tr := encode(t, url, inflate, nil)
		expectCopy(t, dst, tr)
	})
	t.Run("audio still converted", func(t *testing.T) {
		opts := inflate
		opts.AudioCodec = "libopus"
		opts.ExtraArgs = []string{"-b:a", "16k"} // under the source's 32k AAC
		dst, tr := encode(t, src, opts, nil)
		expectCopy(t, dst, tr)
		info, err := inspect.InspectLocalWithFFprobe(context.Background(), dst, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(info.Audio) != 1 || !strings.EqualFold(info.Audio[0].Codec, "opus") {
			t.Errorf("audio = %+v, want one Opus stream", info.Audio)
		}
	})
	t.Run("video filter left out", func(t *testing.T) {
		opts := inflate
		opts.ExtraArgs = []string{"-vf", "scale=320:-2"}
		dst, tr := encode(t, src, opts, nil)
		expectCopy(t, dst, tr)
	})
	t.Run("force-reencode keeps the re-encode", func(t *testing.T) {
		opts := inflate
		opts.ForceSameCodec = true
		dst, _ := encode(t, src, opts, nil)
		expectReencode(t, dst)
	})
	t.Run("a failed copy keeps the re-encode", func(t *testing.T) {
		dst, tr := encode(t, src, inflate, func(dst string) {
			// ffmpeg cannot write its copy over a directory.
			if err := os.MkdirAll(filepath.Join(dst+".copy", "x"), 0o755); err != nil {
				t.Fatal(err)
			}
		})
		expectReencode(t, dst)
		if act := tr.Snapshot().Activity; !strings.Contains(act, "failed") {
			t.Errorf("activity does not say the copy failed: %q", act)
		}
	})
}

// Converting the audio can grow a file by itself, when the probe cannot
// tell a lossy track's bitrate (Matroska does not record it). When that
// hides what the video re-encode saved, the copy, which carries the same
// converted audio, is the larger one, and the re-encode stays.
func TestReencodeFileComparesWithTheCopyWhenAudioIsConverted(t *testing.T) {
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}
	src := filepath.Join(t.TempDir(), "src.mkv")
	cmd := exec.Command(ffmpegBin, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=160x90:rate=24",
		"-f", "lavfi", "-i", "anoisesrc=sample_rate=48000,aformat=channel_layouts=stereo",
		"-t", "6", "-c:v", "libx264", "-preset", "ultrafast", "-crf", "18",
		"-c:a", "libopus", "-b:a", "6k", src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("unable to create test video: %v (%s)", err, out)
	}
	dst := filepath.Join(t.TempDir(), "out.mkv")
	opts := ReencodeOptions{Enabled: true, VideoCodec: "libx264", Preset: "ultrafast", CRF: 40, AudioCodec: "aac", ExtraArgs: []string{"-b:a", "512k"}}
	if err := ReencodeFile(context.Background(), src, dst, opts, nil, "ep01.mkv"); err != nil {
		t.Fatal(err)
	}
	if s, d := fileSize(t, src), fileSize(t, dst); d*100 <= s*95 {
		t.Fatalf("output %d bytes, source %d: the test needs the AAC to outweigh what the video saved", d, s)
	}
	if videoStreamHash(t, dst) == videoStreamHash(t, src) {
		t.Error("the re-encode was replaced by a larger copy of the source's video")
	}
}

// A re-encode that saves enough is kept.
func TestReencodeFileKeepsAReencodeThatSavesEnough(t *testing.T) {
	src := makeReencodeInput(t) // H.264 at CRF 30
	dst := filepath.Join(t.TempDir(), "out.mkv")
	if err := ReencodeFile(context.Background(), src, dst, fastReencodeOpts(), nil, "ep01.mkv"); err != nil {
		t.Fatal(err)
	}
	if videoStreamHash(t, dst) == videoStreamHash(t, src) {
		t.Error("a re-encode that saved enough was replaced by the source's video")
	}
	if s, d := fileSize(t, src), fileSize(t, dst); d >= s {
		t.Errorf("re-encode is %d bytes, source %d: the test needs one that shrinks", d, s)
	}
}

func TestReencodeSavesEnough(t *testing.T) {
	for _, c := range []struct {
		src, out int64
		want     bool
	}{
		{1000, 500, true},
		{1000, 950, true},  // 5% saved
		{1000, 951, false}, // just under 5%
		{1000, 1000, false},
		{1000, 3600, false},
		{0, 500, true}, // source size unknown: keep, as before
		{1000, 0, true},
	} {
		if got := reencodeSavesEnough(c.src, c.out); got != c.want {
			t.Errorf("reencodeSavesEnough(%d, %d) = %v, want %v", c.src, c.out, got, c.want)
		}
	}
}

func TestWithoutFilters(t *testing.T) {
	in := []string{"-tune", "animation", "-vf", "scale=-2:720", "-b:a", "96k", "-filter:v:0", "fps=24", "-filter:V", "yadif", "-filter_complex", "[0:v]null", "-af", "volume=2", "-filter:a:1", "loudnorm", "-map_metadata", "0"}
	want := []string{"-tune", "animation", "-b:a", "96k", "-af", "volume=2", "-filter:a:1", "loudnorm", "-map_metadata", "0"}
	if got := withoutFilters(in, false); !slices.Equal(got, want) {
		t.Errorf("withoutFilters(video):\n got %q\nwant %q", got, want)
	}
	want = []string{"-tune", "animation", "-b:a", "96k", "-map_metadata", "0"}
	if got := withoutFilters(in, true); !slices.Equal(got, want) {
		t.Errorf("withoutFilters(video and audio):\n got %q\nwant %q", got, want)
	}
}

// makeAudioTracksVideo writes a 3 s video (H.264) in a container chosen by
// ext with one audio track per entry of tracks, each given as the ffmpeg
// output options for it (codec, bitrate, layout filter).
func makeAudioTracksVideo(t *testing.T, ext string, tracks ...[]string) string {
	t.Helper()
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}
	src := filepath.Join(t.TempDir(), "src"+ext)
	args := []string{"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=160x90:rate=24:duration=3"}
	for range tracks {
		args = append(args, "-f", "lavfi", "-i", "anoisesrc=sample_rate=48000:amplitude=0.2:duration=3")
	}
	args = append(args, "-map", "0:v")
	for i := range tracks {
		args = append(args, "-map", strconv.Itoa(i+1)+":a")
	}
	args = append(args, "-c:v", "libx264", "-preset", "ultrafast")
	for i, opts := range tracks {
		for _, o := range opts {
			args = append(args, strings.ReplaceAll(o, "{i}", strconv.Itoa(i)))
		}
	}
	args = append(args, src)
	if out, err := exec.Command(ffmpegBin, args...).CombinedOutput(); err != nil {
		t.Skipf("unable to create test video: %v (%s)", err, out)
	}
	return src
}

func audioCodecs(t *testing.T, p string) []string {
	t.Helper()
	info, err := inspect.InspectLocalWithFFprobe(context.Background(), p, "")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, a := range info.Audio {
		out = append(out, fmt.Sprintf("%s/%d", a.Codec, a.Channels))
	}
	return out
}

// libopus refuses most channel layouts, 5.1(side) among them, which is how
// ffmpeg decodes AC3, E-AC3 and DTS 5.1: converting such a track to Opus
// failed the whole re-encode. It gets the nearest layout libopus takes,
// even next to a track that is copied (a copied stream cannot be filtered).
func TestReencodeFileConvertsSurroundToOpus(t *testing.T) {
	src := makeAC3SurroundVideo(t)
	for _, c := range []struct {
		name  string
		input func(t *testing.T) string
	}{
		{"local file", func(*testing.T) string { return src }},
		{"HTTP input", func(t *testing.T) string { url, _ := serveBreakingInput(t, src, 0); return url }},
	} {
		t.Run(c.name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "out.mkv")
			opts := ReencodeOptions{Enabled: true, VideoCodec: "copy", AudioCodec: "libopus"}
			if err := ReencodeFile(context.Background(), c.input(t), dst, opts, nil, "ep01.mkv"); err != nil {
				t.Fatalf("ReencodeFile: %v", err)
			}
			if got, want := audioCodecs(t, dst), []string{"Opus/2", "Opus/6"}; !slices.Equal(got, want) {
				t.Errorf("audio = %v, want %v", got, want)
			}
			if streamHash(t, dst, "0:a:0") != streamHash(t, src, "0:a:0") {
				t.Error("the Opus track was converted again instead of copied")
			}
		})
	}
}

// makeAC3SurroundVideo writes a video with an Opus stereo track and an AC3
// 5.1 one, which ffmpeg decodes as 5.1(side).
func makeAC3SurroundVideo(t *testing.T) string {
	return makeAudioTracksVideo(t, ".mkv",
		[]string{"-c:a:{i}", "libopus", "-b:a:{i}", "64k", "-filter:a:{i}", "aformat=channel_layouts=stereo"},
		[]string{"-c:a:{i}", "ac3", "-filter:a:{i}", "aformat=channel_layouts=5.1(side)"})
}

// Converting a lossy track again costs quality: a track already in the
// target codec is copied, and so is one whose bitrate is no higher than
// what the encoder would spend (here AAC at 64k against Opus's 96k for
// stereo). Higher-bitrate lossy tracks and lossless ones are converted.
// --force-reencode converts them all.
func TestReencodeFileCopiesAudioThatConvertingWouldWorsen(t *testing.T) {
	src := makeAudioTracksVideo(t, ".mp4", // MP4 records each track's bitrate
		[]string{"-c:a:{i}", "aac", "-b:a:{i}", "64k", "-filter:a:{i}", "aformat=channel_layouts=stereo"},
		[]string{"-c:a:{i}", "ac3", "-b:a:{i}", "192k", "-filter:a:{i}", "aformat=channel_layouts=stereo"},
		[]string{"-c:a:{i}", "libopus", "-b:a:{i}", "48k", "-filter:a:{i}", "aformat=channel_layouts=stereo"},
		[]string{"-c:a:{i}", "flac", "-filter:a:{i}", "aformat=channel_layouts=stereo"})
	run := func(t *testing.T, opts ReencodeOptions) string {
		t.Helper()
		dst := filepath.Join(t.TempDir(), "out.mkv")
		if err := ReencodeFile(context.Background(), src, dst, opts, nil, "ep01.mkv"); err != nil {
			t.Fatalf("ReencodeFile: %v", err)
		}
		return dst
	}
	t.Run("rules", func(t *testing.T) {
		dst := run(t, ReencodeOptions{Enabled: true, VideoCodec: "copy", AudioCodec: "libopus"})
		if got, want := audioCodecs(t, dst), []string{"AAC/2", "Opus/2", "Opus/2", "Opus/2"}; !slices.Equal(got, want) {
			t.Errorf("audio = %v, want %v", got, want)
		}
		for _, i := range []string{"0", "2"} {
			if streamHash(t, dst, "0:a:"+i) != streamHash(t, src, "0:a:"+i) {
				t.Errorf("audio track %s was converted instead of copied", i)
			}
		}
	})
	t.Run("force-reencode", func(t *testing.T) {
		dst := run(t, ReencodeOptions{Enabled: true, ForceSameCodec: true, VideoCodec: "copy", AudioCodec: "libopus"})
		if got, want := audioCodecs(t, dst), []string{"Opus/2", "Opus/2", "Opus/2", "Opus/2"}; !slices.Equal(got, want) {
			t.Errorf("audio = %v, want %v", got, want)
		}
		if streamHash(t, dst, "0:a:2") == streamHash(t, src, "0:a:2") {
			t.Error("--force-reencode copied the Opus track")
		}
	})
}

// With the video copied, converting audio whose bitrate the probe cannot
// tell (Matroska does not record it) can leave the file larger: then the
// source's audio is kept, unless --force-reencode is set.
func TestReencodeFileKeepsTheSourceAudioWhenConvertingGrowsTheFile(t *testing.T) {
	src := makeAudioTracksVideo(t, ".mkv",
		[]string{"-c:a:{i}", "libopus", "-b:a:{i}", "8k", "-filter:a:{i}", "aformat=channel_layouts=stereo"})
	opts := ReencodeOptions{Enabled: true, VideoCodec: "copy", AudioCodec: "aac"}
	encode := func(t *testing.T, opts ReencodeOptions) (string, *Tracker) {
		t.Helper()
		dst := filepath.Join(t.TempDir(), "out.mkv")
		tr := NewTracker("test", nil)
		if err := ReencodeFile(context.Background(), src, dst, opts, tr, "ep01.mkv"); err != nil {
			t.Fatalf("ReencodeFile: %v", err)
		}
		return dst, tr
	}
	t.Run("kept", func(t *testing.T) {
		dst, tr := encode(t, opts)
		if streamHash(t, dst, "0:a:0") != streamHash(t, src, "0:a:0") {
			t.Errorf("audio = %v, want the source's Opus copied", audioCodecs(t, dst))
		}
		if act := tr.Snapshot().Activity; !strings.Contains(act, "the original audio was kept") {
			t.Errorf("activity does not say the original audio was kept: %q", act)
		}
	})
	t.Run("force-reencode", func(t *testing.T) {
		forced := opts
		forced.ForceSameCodec = true
		dst, _ := encode(t, forced)
		if got := audioCodecs(t, dst); !slices.Equal(got, []string{"AAC/2"}) {
			t.Errorf("audio = %v, want the AAC conversion kept", got)
		}
	})
}

func TestKeepAudioTrack(t *testing.T) {
	opus := ReencodeOptions{AudioCodec: "libopus"}
	for _, c := range []struct {
		name  string
		track inspect.AudioStream
		opts  ReencodeOptions
		want  bool
	}{
		{"same codec", inspect.AudioStream{Codec: "Opus", Channels: 2, BitrateBPS: 160000}, opus, true},
		{"same codec, ffprobe name", inspect.AudioStream{Codec: "opus", Channels: 2}, opus, true},
		{"same codec, skip same off, saves", inspect.AudioStream{Codec: "Opus", Channels: 2, BitrateBPS: 160000}, ReencodeOptions{AudioCodec: "libopus", DisableSkipSameCodec: true}, false},
		{"same codec, skip same off, would not save", inspect.AudioStream{Codec: "Opus", Channels: 2, BitrateBPS: 96000}, ReencodeOptions{AudioCodec: "libopus", DisableSkipSameCodec: true}, true},
		{"lossless source", inspect.AudioStream{Codec: "FLAC", Channels: 2, BitrateBPS: 900000}, opus, false},
		{"TrueHD source", inspect.AudioStream{Codec: "TrueHD", Channels: 8}, opus, false},
		{"lossy to lossless", inspect.AudioStream{Codec: "AAC", Channels: 2}, ReencodeOptions{AudioCodec: "flac"}, true},
		{"lossy, bitrate unknown", inspect.AudioStream{Codec: "AAC", Channels: 2}, opus, false},
		{"lossy, would not save", inspect.AudioStream{Codec: "AAC", Channels: 2, BitrateBPS: 100000}, opus, true},
		{"lossy, saves", inspect.AudioStream{Codec: "AAC", Channels: 2, BitrateBPS: 192000}, opus, false},
		{"E-AC3 5.1 at 224k to Opus 320k", inspect.AudioStream{Codec: "EAC3", Channels: 6, BitrateBPS: 224000}, opus, true},
		{"E-AC3 5.1 at 640k to Opus 320k", inspect.AudioStream{Codec: "EAC3", Channels: 6, BitrateBPS: 640000}, opus, false},
		{"lossy, -b:a under it", inspect.AudioStream{Codec: "AAC", Channels: 2, BitrateBPS: 100000}, ReencodeOptions{AudioCodec: "libopus", ExtraArgs: []string{"-b:a", "64k"}}, false},
		{"lossy, quality mode", inspect.AudioStream{Codec: "AAC", Channels: 2, BitrateBPS: 100000}, ReencodeOptions{AudioCodec: "aac", DisableSkipSameCodec: true, ExtraArgs: []string{"-q:a", "2"}}, false},
		{"force", inspect.AudioStream{Codec: "Opus", Channels: 2}, ReencodeOptions{AudioCodec: "libopus", ForceSameCodec: true}, false},
		{"unknown codec", inspect.AudioStream{Channels: 2}, opus, false},
	} {
		if got := keepAudioTrack(c.track, c.opts); got != c.want {
			t.Errorf("%s: keepAudioTrack = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestTargetAudioBitrate(t *testing.T) {
	for _, c := range []struct {
		codec    string
		extra    []string
		channels int
		want     int64
	}{
		{"libopus", nil, 2, 96000},
		{"libopus", nil, 6, 320000},
		{"aac", nil, 2, 128000},
		{"aac", nil, 6, 341000},
		{"eac3", nil, 8, 448000},
		{"libvorbis", nil, 2, 0}, // quality-based
		{"libopus", nil, 9, 0},
		{"libopus", []string{"-b:a", "128k"}, 6, 128000},
		{"libvorbis", []string{"-ab", "1.5M"}, 2, 1500000},
		{"libopus", []string{"-b:a:0", "64k"}, 2, 0},
		{"aac", []string{"-q:a", "2"}, 2, 0},
		{"aac", []string{"-b:a", "lots"}, 2, 0},
	} {
		opts := ReencodeOptions{AudioCodec: c.codec, ExtraArgs: c.extra}
		if got := targetAudioBitrate(opts, c.channels); got != c.want {
			t.Errorf("targetAudioBitrate(%s %q, %d ch) = %d, want %d", c.codec, c.extra, c.channels, got, c.want)
		}
	}
}

func TestAudioTrackArgs(t *testing.T) {
	tracks := []inspect.AudioStream{{Codec: "Opus", Channels: 2}, {Codec: "AC3", Channels: 6, BitrateBPS: 448000}, {Codec: "FLAC", Channels: 2}}
	known := inputFacts{known: true, audio: tracks}
	for _, c := range []struct {
		name string
		opts ReencodeOptions
		want []string
	}{
		{"opus", ReencodeOptions{AudioCodec: "libopus", input: known},
			[]string{"-c:a:0", "copy", "-filter:a:1", opusLayoutFilter, "-filter:a:2", opusLayoutFilter}},
		{"aac", ReencodeOptions{AudioCodec: "aac", input: known}, nil},
		{"input unknown", ReencodeOptions{AudioCodec: "libopus"}, []string{"-filter:a", opusLayoutFilter}},
		{"user audio filter", ReencodeOptions{AudioCodec: "libopus", input: known, ExtraArgs: []string{"-af", "loudnorm"}}, nil},
		{"copy", ReencodeOptions{AudioCodec: "copy", input: known}, nil},
	} {
		if got := audioTrackArgs(c.opts); !slices.Equal(got, c.want) {
			t.Errorf("%s: audioTrackArgs = %q, want %q", c.name, got, c.want)
		}
	}
}
