package transfer

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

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
