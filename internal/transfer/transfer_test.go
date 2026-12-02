package transfer_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

func mockAnitsuServer(files map[string][]byte, honorRange bool) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/download" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		p := r.URL.Query().Get("path")
		data, ok := files[p]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		total := int64(len(data))
		rng := r.Header.Get("Range")
		if strings.HasPrefix(rng, "bytes=") {
			spec := strings.TrimPrefix(rng, "bytes=")
			a, b, _ := strings.Cut(spec, "-")
			start, _ := strconv.ParseInt(strings.TrimSpace(a), 10, 64)
			if start == 0 && strings.TrimSpace(b) == "0" {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", total))
				w.WriteHeader(http.StatusPartialContent)
				if total > 0 {
					_, _ = w.Write(data[:1])
				}
				return
			}
			if honorRange {
				end := total - 1
				if strings.TrimSpace(b) != "" {
					if parsed, err := strconv.ParseInt(strings.TrimSpace(b), 10, 64); err == nil && parsed < total {
						end = parsed
					}
				}
				slice := data[start : end+1]
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
				w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(slice)
				return
			}
		}
		w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}))
}

func makeData(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte((i*37 + int(seed)) % 251)
	}
	return b
}

func TestExactTarSizeMatchesStreamOutputAcrossUnicodeAndLongNames(t *testing.T) {
	longName := "Animes/Letra N/Naruto/Season 1/" + strings.Repeat("episodio_muito_longo_", 6) + "Instruções_01.mkv"
	files := map[string][]byte{
		longName:                              makeData(300_000, 1),
		"Animes/Letra N/Naruto/Season 2/2.mp4": makeData(123_457, 2),
	}
	srv := mockAnitsuServer(files, true)
	defer srv.Close()

	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}

	coverBytes := []byte("fake-jpg-cover-data")
	plan := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: longName, Size: int64(len(files[longName]))},
		{RemotePath: "Animes/Letra N/Naruto/Season 2/2.mp4", Size: int64(len(files["Animes/Letra N/Naruto/Season 2/2.mp4"]))},
		{RemotePath: "Animes/Letra N/Naruto/cover.jpg", Size: int64(len(coverBytes)), IsCover: true, CoverData: coverBytes},
	})

	modTime := time.Now().UTC().Truncate(time.Second)
	tarSize, err := transfer.ComputeExactTarSize(plan.Items, modTime)
	if err != nil {
		t.Fatal(err)
	}
	wantCipher := crypto.EncryptedSize(tarSize)

	var out bytes.Buffer
	err = transfer.StreamPlanToWriter(context.Background(), client, plan, &out, modTime, transfer.StreamOptions{
		Password:    "exact-size-pass",
		Threads:     4,
		ChunkSizeMB: 1,
		RAMBufferMB: 8,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if int64(out.Len()) != wantCipher {
		t.Fatalf("actual cipher bytes = %d, predicted = %d (tarSize=%d)", out.Len(), wantCipher, tarSize)
	}
}

func TestDownloadLocalParallelWriteAtAndFallback(t *testing.T) {
	ep1 := makeData(6*1024*1024+123, 3)
	ep2 := makeData(500_000, 9)
	cover := []byte("jpeg-bytes")

	files := map[string][]byte{
		"Animes/Letra N/Naruto/S1/ep01.mkv": ep1,
		"Animes/Letra N/Naruto/S2/ep02.mkv": ep2,
	}

	// 1. Parallel Range WriteAt
	srv := mockAnitsuServer(files, true)
	defer srv.Close()
	client, _ := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	destDir := t.TempDir()
	plan := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: "Animes/Letra N/Naruto/S1/ep01.mkv", Size: int64(len(ep1))},
		{RemotePath: "Animes/Letra N/Naruto/S2/ep02.mkv", Size: int64(len(ep2))},
		{RemotePath: "Animes/Letra N/Naruto/cover.jpg", Size: int64(len(cover)), IsCover: true, CoverData: cover},
	})

	if err := transfer.DownloadLocal(context.Background(), client, plan, transfer.LocalDownloadOptions{
		DestDir:     destDir,
		Threads:     4,
		Concurrency: 2,
		MinPartSize: 1 * 1024 * 1024,
	}); err != nil {
		t.Fatal(err)
	}

	got1, err := os.ReadFile(filepath.Join(destDir, "Naruto", "S1", "ep01.mkv"))
	if err != nil || !bytes.Equal(got1, ep1) {
		t.Fatalf("ep1 mismatch: err=%v len=%d", err, len(got1))
	}
	got2, err := os.ReadFile(filepath.Join(destDir, "Naruto", "S2", "ep02.mkv"))
	if err != nil || !bytes.Equal(got2, ep2) {
		t.Fatalf("ep2 mismatch: err=%v len=%d", err, len(got2))
	}
	gotC, err := os.ReadFile(filepath.Join(destDir, "Naruto", "cover.jpg"))
	if err != nil || !bytes.Equal(gotC, cover) {
		t.Fatalf("cover mismatch: err=%v", err)
	}

	// 2. Fallback when server ignores Range
	srvNoRange := mockAnitsuServer(files, false)
	defer srvNoRange.Close()
	clientNoRange, _ := anitsu.NewClientWithCookie(srvNoRange.URL, "sb-auth-auth-token.0=test")
	destDir2 := t.TempDir()
	if err := transfer.DownloadLocal(context.Background(), clientNoRange, plan, transfer.LocalDownloadOptions{
		DestDir:     destDir2,
		Threads:     4,
		Concurrency: 2,
		MinPartSize: 1 * 1024 * 1024,
	}); err != nil {
		t.Fatalf("fallback download failed: %v", err)
	}
	gotFallback, _ := os.ReadFile(filepath.Join(destDir2, "Naruto", "S1", "ep01.mkv"))
	if !bytes.Equal(gotFallback, ep1) {
		t.Fatal("fallback ep1 data mismatch")
	}
}

func TestEndToEndZeroDiskStreamWithRealRcloneAndOpenSSL(t *testing.T) {
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not available")
	}
	opensslBin, err := exec.LookPath("openssl")
	if err != nil {
		t.Skip("openssl not available")
	}

	ep1 := makeData(5*1024*1024+77, 11)
	ep2 := makeData(2*1024*1024+33, 22)
	cover := []byte("cover-jpg-payload")

	files := map[string][]byte{
		"Animes/Letra N/Naruto/Season 1/ep01.mkv": ep1,
		"Animes/Letra N/Naruto/Season 2/ep02.mkv": ep2,
	}
	srv := mockAnitsuServer(files, true)
	defer srv.Close()

	client, _ := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	plan := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: "Animes/Letra N/Naruto/Season 1/ep01.mkv", Size: int64(len(ep1))},
		{RemotePath: "Animes/Letra N/Naruto/Season 2/ep02.mkv", Size: int64(len(ep2))},
		{RemotePath: "Animes/Letra N/Naruto/cover.jpg", Size: int64(len(cover)), IsCover: true, CoverData: cover},
	})

	const pass = "e2e-stream-secret!"
	remoteDir := t.TempDir()

	// Case A: omitted container name -> Naruto.tar.enc containing Naruto/...
	res, err := transfer.StreamToRemote(context.Background(), client, plan, transfer.StreamOptions{
		RemoteDir:      remoteDir,
		ContainerName:  "",
		Password:       pass,
		Threads:        4,
		ChunkSizeMB:    1,
		RAMBufferMB:    16,
		DriveChunkSize: "64M",
		RcloneBin:      rcloneBin,
	})
	if err != nil {
		t.Fatalf("StreamToRemote default container failed: %v", err)
	}
	if res.ContainerName != "Naruto.tar.enc" {
		t.Fatalf("ContainerName = %q, want Naruto.tar.enc", res.ContainerName)
	}
	encFile := filepath.Join(remoteDir, "Naruto.tar.enc")
	info, err := os.Stat(encFile)
	if err != nil || info.Size() != res.CipherBytes {
		t.Fatalf("uploaded file stat err=%v size=%d want=%d", err, info.Size(), res.CipherBytes)
	}

	// Verify 1: Built-in DecryptAndExtractTar restores Naruto/...
	extract1 := t.TempDir()
	f, err := os.Open(encFile)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := crypto.DecryptAndExtractTar(context.Background(), f, pass, extract1, nil)
	_ = f.Close()
	if err != nil {
		t.Fatalf("DecryptAndExtractTar failed: %v", err)
	}
	if stats.Files != 3 {
		t.Fatalf("extracted files = %d, want 3", stats.Files)
	}
	gotEp1, _ := os.ReadFile(filepath.Join(extract1, "Naruto", "Season 1", "ep01.mkv"))
	gotEp2, _ := os.ReadFile(filepath.Join(extract1, "Naruto", "Season 2", "ep02.mkv"))
	gotCov, _ := os.ReadFile(filepath.Join(extract1, "Naruto", "cover.jpg"))
	if !bytes.Equal(gotEp1, ep1) || !bytes.Equal(gotEp2, ep2) || !bytes.Equal(gotCov, cover) {
		t.Fatal("extracted content mismatch via built-in decrypt")
	}

	// Verify 2: Real OpenSSL CLI + tar restores identical tree!
	extract2 := t.TempDir()
	cmd := exec.Command("bash", "-c", fmt.Sprintf("%q enc -d -aes-256-cbc -pbkdf2 -pass pass:%s -in %q | tar -xf - -C %q", opensslBin, pass, encFile, extract2))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("openssl | tar extract failed: %v (%s)", err, string(out))
	}
	gotEp1OpenSSL, _ := os.ReadFile(filepath.Join(extract2, "Naruto", "Season 1", "ep01.mkv"))
	if !bytes.Equal(gotEp1OpenSSL, ep1) {
		t.Fatal("OpenSSL CLI extracted ep1 mismatch")
	}

	// Case B: Custom container name still includes Naruto/ inside!
	res2, err := transfer.StreamToRemote(context.Background(), client, plan, transfer.StreamOptions{
		RemoteDir:      remoteDir,
		ContainerName:  "BackupEspecial",
		Password:       pass,
		Threads:        2,
		ChunkSizeMB:    1,
		RAMBufferMB:    8,
		DriveChunkSize: "64M",
		RcloneBin:      rcloneBin,
	})
	if err != nil {
		t.Fatalf("StreamToRemote custom container failed: %v", err)
	}
	if res2.ContainerName != "BackupEspecial.tar.enc" {
		t.Fatalf("ContainerName = %q, want BackupEspecial.tar.enc", res2.ContainerName)
	}
	extract3 := t.TempDir()
	f3, _ := os.Open(filepath.Join(remoteDir, "BackupEspecial.tar.enc"))
	_, err = crypto.DecryptAndExtractTar(context.Background(), f3, pass, extract3, nil)
	_ = f3.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(extract3, "Naruto", "Season 1", "ep01.mkv")); err != nil {
		t.Fatalf("expected Naruto/ folder preserved inside custom container: %v", err)
	}
}

func TestStalledRangeChunkRecoversViaIdleWatchdog(t *testing.T) {
	restore := transfer.SetReadIdleTimeout(250 * time.Millisecond)
	defer restore()

	const fileSize = 3*1024*1024 + 512*1024 // 3.5 MiB -> 4 chunks of 1 MiB
	payload := makeData(fileSize, 42)
	const remotePath = "Animes/Letra S/SAO/ep01.mkv"

	var chunk1Attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/download" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
		a, b, _ := strings.Cut(rng, "-")
		start, _ := strconv.ParseInt(strings.TrimSpace(a), 10, 64)
		end, _ := strconv.ParseInt(strings.TrimSpace(b), 10, 64)
		if end >= int64(len(payload)) {
			end = int64(len(payload)) - 1
		}
		slice := payload[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
		w.WriteHeader(http.StatusPartialContent)

		// Stall chunk #1 (start == 1 MiB) indefinitely on its first attempt after 16 KiB!
		if start == 1024*1024 && chunk1Attempts.Add(1) == 1 {
			_, _ = w.Write(slice[:16*1024])
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
			return
		}
		_, _ = w.Write(slice)
	}))
	defer srv.Close()

	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}
	plan := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: remotePath, Size: int64(len(payload))},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	tracker := transfer.NewTracker("SAO", nil)
	var encOut bytes.Buffer
	err = transfer.StreamPlanToWriter(ctx, client, plan, &encOut, time.Now().UTC().Truncate(time.Second), transfer.StreamOptions{
		Password:    "watchdog-pass",
		Threads:     4,
		ChunkSizeMB: 1,
		RAMBufferMB: 8,
	}, tracker)
	if err != nil {
		t.Fatalf("StreamPlanToWriter failed instead of recovering from stalled chunk: %v", err)
	}
	if chunk1Attempts.Load() < 2 {
		t.Fatalf("expected stalled chunk #1 to be retried, got attempts=%d", chunk1Attempts.Load())
	}

	// Decrypt and verify exact byte-for-byte payload integrity.
	extractDir := t.TempDir()
	stats, err := crypto.DecryptAndExtractTar(context.Background(), bytes.NewReader(encOut.Bytes()), "watchdog-pass", extractDir, nil)
	if err != nil {
		t.Fatalf("decrypt/extract failed: %v", err)
	}
	if stats.Files != 1 {
		t.Fatalf("extracted files = %d, want 1", stats.Files)
	}
	got, err := os.ReadFile(filepath.Join(extractDir, "SAO", "ep01.mkv"))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("recovered payload mismatch: err=%v len=%d want=%d", err, len(got), len(payload))
	}
}

func TestTrackerSlidingWindowDoesNotCollapseDuringDriveChunkUpload(t *testing.T) {
	now := time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC)
	tracker := transfer.NewTracker("SAO", nil)
	tracker.SetClock(func() time.Time { return now })
	tracker.SetTotalBytes(53 * 1024 * 1024 * 1024)
	tracker.SetStage(transfer.StageStreaming, "Transmitindo")

	// Burst 250 MiB over 5 seconds (50 MiB/s), simulating rclone filling its chunk buffer.
	for i := 1; i <= 5; i++ {
		now = now.Add(1 * time.Second)
		tracker.AddBytes(50 * 1024 * 1024)
	}

	// Simulate 10 seconds of zero stdin reads while rclone uploads a chunk to Google Drive,
	// with the TUI polling Snapshot() every 200ms (50 ticks).
	for tick := 0; tick < 50; tick++ {
		now = now.Add(200 * time.Millisecond)
		snap := tracker.Snapshot()
		if snap.SpeedBPS < 10*1024*1024 {
			t.Fatalf("tick %d (t=%s): speed collapsed to %.1f B/s during normal Drive chunk upload", tick, now.Format(time.TimeOnly), snap.SpeedBPS)
		}
		if snap.ETA <= 0 {
			t.Fatalf("tick %d: ETA collapsed to --:-- during normal Drive chunk upload", tick)
		}
	}

	// Even at 35s since last byte (< 45s stall cutoff), fallback average keeps speed & ETA alive.
	now = now.Add(25 * time.Second)
	snapMid := tracker.Snapshot()
	if snapMid.SpeedBPS <= 0 || snapMid.ETA <= 0 {
		t.Fatalf("expected non-zero speed & ETA at 35s pause, got speed=%.1f eta=%v", snapMid.SpeedBPS, snapMid.ETA)
	}

	// Beyond 45s with zero bytes moved -> genuine stall reported as 0 B/s & ETA --:--.
	now = now.Add(15 * time.Second)
	snapStall := tracker.Snapshot()
	if snapStall.SpeedBPS != 0 || snapStall.ETA != 0 {
		t.Fatalf("expected 0 speed/ETA after >45s genuine stall, got speed=%.1f eta=%v", snapStall.SpeedBPS, snapStall.ETA)
	}

	// Pause & Resume should preserve StageStreaming instead of reverting to StageRunning.
	tracker.Pause()
	if got := tracker.Snapshot().Stage; got != transfer.StagePaused {
		t.Fatalf("expected StagePaused, got %q", got)
	}
	tracker.Resume()
	if got := tracker.Snapshot().Stage; got != transfer.StageStreaming {
		t.Fatalf("expected StageStreaming restored after Resume, got %q", got)
	}
}

func TestStreamToRemoteSurfacesRcloneErrorOverClosedPipe(t *testing.T) {
	payload := makeData(4*1024*1024, 7)
	files := map[string][]byte{
		"Animes/Letra S/SAO/ep01.mkv": payload,
	}
	srv := mockAnitsuServer(files, true)
	defer srv.Close()

	// Fake rclone binary that prints a Drive rate-limit error to stderr and exits non-zero.
	fakeRclone := filepath.Join(t.TempDir(), "fake-rclone")
	script := "#!/bin/sh\nhead -c 16384 >/dev/null\necho '2026/12/02 15:00:00 ERROR : googleapi: Error 403: rateLimitExceeded' >&2\nexit 1\n"
	if err := os.WriteFile(fakeRclone, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	client, _ := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	plan := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: "Animes/Letra S/SAO/ep01.mkv", Size: int64(len(payload))},
	})
	tracker := transfer.NewTracker("SAO", nil)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_, err := transfer.StreamToRemote(ctx, client, plan, transfer.StreamOptions{
		RemoteDir:   "gdrive:Animes",
		Password:    "pass123",
		Threads:     2,
		ChunkSizeMB: 1,
		RAMBufferMB: 8,
		RcloneBin:   fakeRclone,
		Tracker:     tracker,
	})
	if err == nil {
		t.Fatal("expected error from failing fake rclone")
	}
	if !strings.Contains(err.Error(), "rateLimitExceeded") {
		t.Fatalf("expected real rclone stderr error, got: %v", err)
	}
	snap := tracker.Snapshot()
	if snap.Stage != transfer.StageError || snap.Err == nil {
		t.Fatalf("expected tracker StageError with Err set, got stage=%q err=%v", snap.Stage, snap.Err)
	}
}
