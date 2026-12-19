package bench_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/bench"
)

func TestCandidateDriveChunksNeverExceedUploadSample(t *testing.T) {
	cases := []struct {
		uploadMB int
		want     []string
	}{
		{16, []string{"8M", "16M"}},
		{32, []string{"8M", "16M", "32M"}},
		{64, []string{"16M", "32M", "64M"}},
		{128, []string{"32M", "64M", "128M"}},
		{256, []string{"32M", "64M", "128M", "256M"}},
	}
	for _, tc := range cases {
		got := bench.CandidateDriveChunks(tc.uploadMB)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("CandidateDriveChunks(%d) = %v, want %v", tc.uploadMB, got, tc.want)
		}
	}
}

func TestPickBestParsimonyPrefersSaferOptionWithin5Percent(t *testing.T) {
	// 6T achieves 98% of 8T -> should pick 6T instead of chasing 2% jitter.
	if got := bench.PickBestThreads([]int{1, 2, 4, 6, 8}, []float64{10, 20, 38, 49.0, 50.0}); got != 6 {
		t.Fatalf("PickBestThreads = %d, want 6", got)
	}
	// 8T is clearly faster (>5% ahead of 6T) -> should pick 8T.
	if got := bench.PickBestThreads([]int{1, 2, 4, 6, 8}, []float64{10, 20, 35, 42.0, 50.0}); got != 8 {
		t.Fatalf("PickBestThreads = %d, want 8", got)
	}

	// 64M is within 5% of 128M -> should prefer 64M for lower RAM/stall windows.
	if got := bench.PickBestChunk([]string{"32M", "64M", "128M"}, []float64{30.0, 48.0, 50.0}); got != "64M" {
		t.Fatalf("PickBestChunk = %q, want 64M", got)
	}
	// 128M is >5% faster than 64M -> should pick 128M.
	if got := bench.PickBestChunk([]string{"32M", "64M", "128M"}, []float64{30.0, 40.0, 50.0}); got != "128M" {
		t.Fatalf("PickBestChunk = %q, want 128M", got)
	}
}

func TestRunLiveAgainstMockServerAndLocalRclone(t *testing.T) {
	payload := make([]byte, 12*1024*1024)
	for i := range payload {
		payload[i] = byte((i*23 + 7) & 0xff)
	}
	srv := bench.NewRangeMockServer(payload, 0)
	defer srv.Close()

	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=bench")
	if err != nil {
		t.Fatal(err)
	}

	remoteDir := ""
	rcloneBin := ""
	if p, err := exec.LookPath("rclone"); err == nil {
		rcloneBin = p
		remoteDir = t.TempDir()
	}

	rep, err := bench.RunLive(context.Background(), bench.LiveOptions{
		Client:      client,
		RemoteFile:  "Animes/Bench/ep01.mkv",
		RemoteDir:   remoteDir,
		RcloneBin:   rcloneBin,
		DownloadMB:  8,
		UploadMB:    8,
		ChunkSizeMB: 2,
	})
	if err != nil {
		t.Fatalf("RunLive failed: %v", err)
	}
	if len(rep.AnitsuResults) != 5 {
		t.Fatalf("expected 5 Anitsu thread results, got %d", len(rep.AnitsuResults))
	}
	if rep.RecommendedThreads <= 0 {
		t.Fatalf("expected positive RecommendedThreads, got %d", rep.RecommendedThreads)
	}
	if remoteDir != "" {
		if len(rep.RcloneDriveResults) != 2 {
			t.Fatalf("expected 2 chunk results for 8 MiB upload (8M, 16M), got %d", len(rep.RcloneDriveResults))
		}
		if rep.RecommendedChunk == "" {
			t.Fatal("expected non-empty RecommendedChunk")
		}
	}
}

// The upload benchmark must delete its test files with the extra rclone flags
// it uploaded them with. Without them, a remote reached through a flag such as
// --config kept every .anicli-bench-* file.
func TestRunLiveCleansUpWithExtraRcloneFlags(t *testing.T) {
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed")
	}
	// The remote exists only in a config file named by a flag; keep the
	// user's own rclone config out of reach.
	t.Setenv("RCLONE_CONFIG", filepath.Join(t.TempDir(), "absent.conf"))
	conf := filepath.Join(t.TempDir(), "rclone.conf")
	if err := os.WriteFile(conf, []byte("[aniclitest]\ntype = local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	rep, err := bench.RunLive(context.Background(), bench.LiveOptions{
		RemoteDir:   "aniclitest:" + dir,
		RcloneBin:   rcloneBin,
		RcloneFlags: []string{"--config", conf},
		UploadMB:    8,
	})
	if err != nil {
		t.Fatalf("RunLive: %v", err)
	}
	if len(rep.RcloneDriveResults) == 0 {
		t.Fatal("the upload benchmark did not run")
	}
	left, err := filepath.Glob(filepath.Join(dir, ".anicli-bench-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) > 0 {
		t.Fatalf("the benchmark left %d test file(s) on the remote: %v", len(left), left)
	}
}
