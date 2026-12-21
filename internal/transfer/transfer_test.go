package transfer_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/inspect"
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
	longName := "Animes/Letra R/Re-Zero/Season 1/" + strings.Repeat("episodio_muito_longo_", 6) + "Instruções_01.mkv"
	files := map[string][]byte{
		longName:                                makeData(300_000, 1),
		"Animes/Letra R/Re-Zero/Season 2/2.mp4": makeData(123_457, 2),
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
		{RemotePath: "Animes/Letra R/Re-Zero/Season 2/2.mp4", Size: int64(len(files["Animes/Letra R/Re-Zero/Season 2/2.mp4"]))},
		{RemotePath: "Animes/Letra R/Re-Zero/cover.jpg", Size: int64(len(coverBytes)), IsCover: true, CoverData: coverBytes},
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

	// Verify the streamed archive embeds the O(1) PAX index and every DataOffset is exact!
	cipherBytes := out.Bytes()
	dec, err := crypto.NewRandomAccessDecryptor(bytes.NewReader(cipherBytes), int64(len(cipherBytes)), "exact-size-pass")
	if err != nil {
		t.Fatalf("NewRandomAccessDecryptor: %v", err)
	}
	metas, embedded, err := crypto.PeekEncryptedTarWithDecryptorMeta(context.Background(), dec, nil)
	if err != nil {
		t.Fatalf("PeekEncryptedTarWithDecryptorMeta: %v", err)
	}
	if !embedded {
		t.Fatal("expected StreamPlanToWriter to embed O(1) PAX global index header")
	}
	if len(metas) != 3 {
		t.Fatalf("indexed entries = %d, want 3", len(metas))
	}
	// Map expected payloads by RelPath (BuildPlan sorts plan.Items naturally!).
	wantByPath := map[string][]byte{}
	for _, it := range plan.Items {
		if it.IsCover {
			wantByPath[it.RelPath] = coverBytes
		} else {
			wantByPath[it.RelPath] = files[it.RemotePath]
		}
	}
	for i, m := range metas {
		want, ok := wantByPath[m.Path]
		if !ok {
			t.Fatalf("unexpected indexed path %q", m.Path)
		}
		cr, err := crypto.CipherRangeForPlain(m.DataOffset, m.Size)
		if err != nil {
			t.Fatalf("entry %d CipherRangeForPlain: %v", i, err)
		}
		sr, err := crypto.NewSubrangeDecryptReader(bytes.NewReader(cipherBytes[cr.Offset:cr.Offset+cr.Length]), dec.KeyMaterial(), cr)
		if err != nil {
			t.Fatalf("entry %d NewSubrangeDecryptReader: %v", i, err)
		}
		got, err := io.ReadAll(sr)
		if err != nil {
			t.Fatalf("entry %d ReadAll: %v", i, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("entry %d (%s) payload mismatch via embedded PAX index", i, m.Path)
		}
	}
}

func TestDownloadLocalParallelWriteAtAndFallback(t *testing.T) {
	ep1 := makeData(6*1024*1024+123, 3)
	ep2 := makeData(500_000, 9)
	cover := []byte("jpeg-bytes")

	files := map[string][]byte{
		"Animes/Letra R/Re-Zero/S1/ep01.mkv": ep1,
		"Animes/Letra R/Re-Zero/S2/ep02.mkv": ep2,
	}

	// 1. Parallel Range WriteAt
	srv := mockAnitsuServer(files, true)
	defer srv.Close()
	client, _ := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	destDir := t.TempDir()
	plan := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: "Animes/Letra R/Re-Zero/S1/ep01.mkv", Size: int64(len(ep1))},
		{RemotePath: "Animes/Letra R/Re-Zero/S2/ep02.mkv", Size: int64(len(ep2))},
		{RemotePath: "Animes/Letra R/Re-Zero/cover.jpg", Size: int64(len(cover)), IsCover: true, CoverData: cover},
	})

	if err := transfer.DownloadLocal(context.Background(), client, plan, transfer.LocalDownloadOptions{
		DestDir:     destDir,
		Threads:     4,
		Concurrency: 2,
		MinPartSize: 1 * 1024 * 1024,
	}); err != nil {
		t.Fatal(err)
	}

	got1, err := os.ReadFile(filepath.Join(destDir, "Re-Zero", "S1", "ep01.mkv"))
	if err != nil || !bytes.Equal(got1, ep1) {
		t.Fatalf("ep1 mismatch: err=%v len=%d", err, len(got1))
	}
	got2, err := os.ReadFile(filepath.Join(destDir, "Re-Zero", "S2", "ep02.mkv"))
	if err != nil || !bytes.Equal(got2, ep2) {
		t.Fatalf("ep2 mismatch: err=%v len=%d", err, len(got2))
	}
	gotC, err := os.ReadFile(filepath.Join(destDir, "Re-Zero", "cover.jpg"))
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
	gotFallback, _ := os.ReadFile(filepath.Join(destDir2, "Re-Zero", "S1", "ep01.mkv"))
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
		"Animes/Letra R/Re-Zero/Season 1/ep01.mkv": ep1,
		"Animes/Letra R/Re-Zero/Season 2/ep02.mkv": ep2,
	}
	srv := mockAnitsuServer(files, true)
	defer srv.Close()

	client, _ := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	plan := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: "Animes/Letra R/Re-Zero/Season 1/ep01.mkv", Size: int64(len(ep1))},
		{RemotePath: "Animes/Letra R/Re-Zero/Season 2/ep02.mkv", Size: int64(len(ep2))},
		{RemotePath: "Animes/Letra R/Re-Zero/cover.jpg", Size: int64(len(cover)), IsCover: true, CoverData: cover},
	})

	const pass = "e2e-stream-secret!"
	remoteDir := t.TempDir()

	// Case A: omitted container name -> Re-Zero.tar.enc containing Re-Zero/...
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
	if res.ContainerName != "Re-Zero.tar.enc" {
		t.Fatalf("ContainerName = %q, want Re-Zero.tar.enc", res.ContainerName)
	}
	encFile := filepath.Join(remoteDir, "Letra R", "Re-Zero.tar.enc")
	if res.RemoteTarget != encFile {
		t.Fatalf("RemoteTarget = %q, want %q", res.RemoteTarget, encFile)
	}
	info, err := os.Stat(encFile)
	if err != nil || info.Size() != res.CipherBytes {
		t.Fatalf("uploaded file stat err=%v size=%d want=%d", err, info.Size(), res.CipherBytes)
	}

	// Verify 1: Built-in DecryptAndExtractTar restores Re-Zero/...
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
	gotEp1, _ := os.ReadFile(filepath.Join(extract1, "Re-Zero", "Season 1", "ep01.mkv"))
	gotEp2, _ := os.ReadFile(filepath.Join(extract1, "Re-Zero", "Season 2", "ep02.mkv"))
	gotCov, _ := os.ReadFile(filepath.Join(extract1, "Re-Zero", "cover.jpg"))
	if !bytes.Equal(gotEp1, ep1) || !bytes.Equal(gotEp2, ep2) || !bytes.Equal(gotCov, cover) {
		t.Fatal("extracted content mismatch via built-in decrypt")
	}

	// Verify 2: Real OpenSSL CLI + tar restores identical tree!
	extract2 := t.TempDir()
	cmd := exec.Command("bash", "-c", fmt.Sprintf("%q enc -d -aes-256-cbc -pbkdf2 -pass pass:%s -in %q | tar -xf - -C %q", opensslBin, pass, encFile, extract2))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("openssl | tar extract failed: %v (%s)", err, string(out))
	}
	gotEp1OpenSSL, _ := os.ReadFile(filepath.Join(extract2, "Re-Zero", "Season 1", "ep01.mkv"))
	if !bytes.Equal(gotEp1OpenSSL, ep1) {
		t.Fatal("OpenSSL CLI extracted ep1 mismatch")
	}

	// Case B: Custom container name still includes Re-Zero/ inside!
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
	wantCustomTarget := filepath.Join(remoteDir, "Letra B", "BackupEspecial.tar.enc")
	if res2.RemoteTarget != wantCustomTarget {
		t.Fatalf("custom RemoteTarget = %q, want %q", res2.RemoteTarget, wantCustomTarget)
	}
	extract3 := t.TempDir()
	f3, _ := os.Open(wantCustomTarget)
	_, err = crypto.DecryptAndExtractTar(context.Background(), f3, pass, extract3, nil)
	_ = f3.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(extract3, "Re-Zero", "Season 1", "ep01.mkv")); err != nil {
		t.Fatalf("expected Re-Zero/ folder preserved inside custom container: %v", err)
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
	now = now.Add(20 * time.Second) // 20s paused should be excluded from ActiveElapsed / AvgSpeedBPS
	tracker.Resume()
	if got := tracker.Snapshot().Stage; got != transfer.StageStreaming {
		t.Fatalf("expected StageStreaming restored after Resume, got %q", got)
	}

	// Mark StageDone and advance clock by 10 minutes: Elapsed & AvgSpeedBPS must freeze!
	tracker.SetStage(transfer.StageDone, "Concluído")
	snapDone1 := tracker.Snapshot()
	if snapDone1.AvgSpeedBPS <= 0 || snapDone1.Elapsed <= 0 {
		t.Fatalf("expected positive frozen Elapsed and AvgSpeedBPS on StageDone, got elapsed=%v avg=%.1f", snapDone1.Elapsed, snapDone1.AvgSpeedBPS)
	}
	now = now.Add(10 * time.Minute)
	snapDone2 := tracker.Snapshot()
	if snapDone2.Elapsed != snapDone1.Elapsed || snapDone2.AvgSpeedBPS != snapDone1.AvgSpeedBPS {
		t.Fatalf("expected Elapsed/AvgSpeedBPS frozen after StageDone: before=(%v, %.1f) after=(%v, %.1f)",
			snapDone1.Elapsed, snapDone1.AvgSpeedBPS, snapDone2.Elapsed, snapDone2.AvgSpeedBPS)
	}
	if got := transfer.FormatElapsed(400 * time.Millisecond); got != "0.4s" {
		t.Fatalf("FormatElapsed(400ms) = %q, want 0.4s", got)
	}
}

func TestTrackerResetTransferPhaseClearsFinishedAtAndPreservesPhaseSpeed(t *testing.T) {
	now := time.Unix(1700001000, 0)
	tracker := transfer.NewTracker("MixedStream", nil)
	tracker.SetClock(func() time.Time { return now })

	// Phase 1 (e.g. remote pre-stage) hits StageDone at +2s.
	tracker.SetStage(transfer.StageRunning, "Restaurando parcial...")
	now = now.Add(2 * time.Second)
	tracker.AddBytes(1024 * 1024)
	tracker.SetStage(transfer.StageDone, "Restauração parcial concluída")

	// Phase 2 (StreamToRemote) resets transfer phase and uploads 10 MiB over 4s.
	tracker.ResetTransferPhase([]string{"ep01.mkv"}, []int64{10 * 1024 * 1024}, 10*1024*1024)
	tracker.SetStage(transfer.StageStreaming, "Transmitindo...")
	for i := 0; i < 4; i++ {
		now = now.Add(1 * time.Second)
		tracker.AddBytes(2560 * 1024)
		snapMid := tracker.Snapshot()
		if snapMid.SpeedBPS <= 0 || snapMid.AvgSpeedBPS <= 0 {
			t.Fatalf("tick %d: expected positive SpeedBPS and AvgSpeedBPS after ResetTransferPhase, got speed=%.1f avg=%.1f",
				i, snapMid.SpeedBPS, snapMid.AvgSpeedBPS)
		}
	}
	tracker.SetStage(transfer.StageDone, "Upload concluído")
	snap := tracker.Snapshot()
	if snap.Elapsed != 6*time.Second || snap.ActiveElapsed != 4*time.Second {
		t.Fatalf("expected Elapsed=6s ActiveElapsed=4s, got elapsed=%v active=%v", snap.Elapsed, snap.ActiveElapsed)
	}
	wantBPS := float64(10*1024*1024) / 4.0
	if snap.AvgSpeedBPS < wantBPS*0.9 || snap.SpeedBPS < wantBPS*0.9 {
		t.Fatalf("expected ~2.5 MiB/s AvgSpeedBPS and SpeedBPS on final StageDone, got avg=%.1f speed=%.1f", snap.AvgSpeedBPS, snap.SpeedBPS)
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

func TestBuildPlanWithExtrasAttachesOSTAlongAnime(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())

	epData := makeData(64*1024, 5)
	track1 := []byte("flac-track-01")
	track2 := []byte("flac-track-02")

	dirs := map[string][]anitsu.FileInfo{
		"": {
			{Name: "Animes", IsDirectory: true},
			{Name: "OSTs", IsDirectory: true},
		},
		"OSTs": {
			{Name: "Letra R", IsDirectory: true},
		},
		"OSTs/Letra R": {
			{Name: "Re-Zero Original Soundtrack [FLAC]", IsDirectory: true},
		},
		"OSTs/Letra R/Re-Zero Original Soundtrack [FLAC]": {
			{Name: "Disc 1", IsDirectory: true},
		},
		"OSTs/Letra R/Re-Zero Original Soundtrack [FLAC]/Disc 1": {
			{Name: "01.flac", IsDirectory: false, Size: int64(len(track1))},
		},
		"OSTs/Re-Zero Vocal Album": {
			{Name: "02.flac", IsDirectory: false, Size: int64(len(track2))},
		},
	}
	downloads := map[string][]byte{
		"Animes/Letra R/Re-Zero/Season 1/ep01.mkv":                       epData,
		"Animes/Letra R/Re-Zero/Season 2/ep02.mkv":                       epData,
		"OSTs/Letra R/Re-Zero Original Soundtrack [FLAC]/Disc 1/01.flac": track1,
		"OSTs/Re-Zero Vocal Album/02.flac":                               track2,
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/files":
			p := strings.Trim(r.URL.Query().Get("path"), "/")
			files, ok := dirs[p]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(anitsu.DirectoryListing{Path: p, Files: files})
		case "/api/search":
			_ = json.NewEncoder(w).Encode(anitsu.SearchResponse{
				Query: r.URL.Query().Get("q"),
				Results: []anitsu.SearchResult{
					{Name: "Re-Zero Vocal Album", Path: "OSTs/Re-Zero Vocal Album", Kind: "ost"},
					{Name: "Monster Musume OST", Path: "OSTs/Monster Musume OST", Kind: "ost"},
				},
			})
		case "/api/download":
			p := r.URL.Query().Get("path")
			data, ok := downloads[p]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			_, _ = w.Write(data)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}
	catEntries := []catalog.Entry{
		{ID: 1, MALID: 31240, Name: "Re-Zero", Path: "Animes/Letra R", Title: "Re:Zero kara Hajimeru Isekai Seikatsu"},
	}
	files := []anitsu.RemoteFile{
		{RemotePath: "Animes/Letra R/Re-Zero/Season 1/ep01.mkv", Size: int64(len(epData))},
		{RemotePath: "Animes/Letra R/Re-Zero/Season 2/ep02.mkv", Size: int64(len(epData))},
	}

	plan := transfer.BuildPlanWithExtras(context.Background(), files, transfer.PlanExtrasOptions{
		Client:        client,
		Catalog:       catEntries,
		IncludeCovers: false,
		IncludeOST:    true,
	})

	if plan.CommonDirName != "Re-Zero" {
		t.Fatalf("expected CommonDirName preserved as Re-Zero even with OSTs, got %q", plan.CommonDirName)
	}
	var gotRels []string
	for _, it := range plan.Items {
		gotRels = append(gotRels, it.RelPath)
	}
	joined := strings.Join(gotRels, "\n")
	if !strings.Contains(joined, "Re-Zero/Season 1/ep01.mkv") {
		t.Fatalf("missing anime episode in plan:\n%s", joined)
	}
	if !strings.Contains(joined, "Re-Zero/OST/Disc 1/01.flac") {
		t.Fatalf("missing flat indexed OST in plan:\n%s", joined)
	}
	if !strings.Contains(joined, "Re-Zero/OST/02.flac") {
		t.Fatalf("missing live-searched vocal album OST directly in OST/*:\n%s", joined)
	}
	if strings.Contains(joined, "OST/Re-Zero Original Soundtrack") || strings.Contains(joined, "OST/Re-Zero Vocal Album") {
		t.Fatalf("expected OST/* without redundant OST/<folder> wrapper:\n%s", joined)
	}
	if strings.Contains(joined, "Monster Musume") {
		t.Fatalf("unrelated OST should not be included:\n%s", joined)
	}

	// Single-subfolder anime ("86 Eighty-Six") with nested release subdir and OST folder "OSTs/0-9/86".
	dirs86 := map[string][]anitsu.FileInfo{
		"": {
			{Name: "OSTs", IsDirectory: true},
		},
		"OSTs": {
			{Name: "0-9", IsDirectory: true},
		},
		"OSTs/0-9": {
			{Name: "86", IsDirectory: true},
		},
		"OSTs/0-9/86": {
			{Name: "01 - Track.flac", IsDirectory: false, Size: int64(len(track1))},
			{Name: "Disc 2", IsDirectory: true},
		},
		"OSTs/0-9/86/Disc 2": {
			{Name: "02 - Track.flac", IsDirectory: false, Size: int64(len(track2))},
		},
	}
	srv86 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/files":
			p := strings.Trim(r.URL.Query().Get("path"), "/")
			if fs, ok := dirs86[p]; ok {
				_ = json.NewEncoder(w).Encode(anitsu.DirectoryListing{Path: p, Files: fs})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			_ = json.NewEncoder(w).Encode(anitsu.SearchResponse{})
		}
	}))
	defer srv86.Close()
	c86, _ := anitsu.NewClientWithCookie(srv86.URL, "sb-auth-auth-token.0=test")
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	plan86 := transfer.BuildPlanWithExtras(context.Background(), []anitsu.RemoteFile{
		{RemotePath: "Animes/0-9/86 Eighty-Six/[ANSK] 86 Eighty-Six [BD 1080p]/86 - Eighty Six BD 01-11/01.mkv", Size: int64(len(epData))},
	}, transfer.PlanExtrasOptions{
		Client:     c86,
		Catalog:    []catalog.Entry{{ID: 86, Name: "86 Eighty-Six", Path: "Animes/0-9", Title: "86"}},
		IncludeOST: true,
	})
	if plan86.CommonDirName != "86 Eighty-Six" {
		t.Fatalf("expected 86 CommonDirName=86 Eighty-Six, got %q", plan86.CommonDirName)
	}
	var rels86 []string
	for _, it := range plan86.Items {
		rels86 = append(rels86, it.RelPath)
	}
	joined86 := strings.Join(rels86, "\n")
	if !strings.Contains(joined86, "86 Eighty-Six/[ANSK] 86 Eighty-Six [BD 1080p]/86 - Eighty Six BD 01-11/01.mkv") {
		t.Fatalf("expected 86 episode bundled inside 86 Eighty-Six dir:\n%s", joined86)
	}
	if !strings.Contains(joined86, "86 Eighty-Six/OST/01 - Track.flac") || !strings.Contains(joined86, "86 Eighty-Six/OST/Disc 2/02 - Track.flac") {
		t.Fatalf("expected 86 OST bundled inside 86 Eighty-Six/OST/*:\n%s", joined86)
	}
	if strings.Contains(joined86, "OST/86/") {
		t.Fatalf("unexpected OST/86/ nesting:\n%s", joined86)
	}
}

func makeSyntheticTestVideo(t *testing.T, outPath, vcodec string) {
	t.Helper()
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	args := []string{
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=s=160x90:d=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", vcodec,
	}
	if strings.Contains(vcodec, "264") || strings.Contains(vcodec, "265") {
		args = append(args, "-preset", "ultrafast", "-crf", "28")
	}
	args = append(args, "-c:a", "aac", "-shortest", outPath)
	cmd := exec.Command(ffmpegBin, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("unable to create synthetic video with %s (%v: %s)", vcodec, err, string(out))
	}
}

func makeSyntheticTestMP4(t *testing.T, outPath string) {
	makeSyntheticTestVideo(t, outPath, "libx264")
}

func TestLocalUploadWithReencodeAndEmbeddedIndexAndDownloadReencode(t *testing.T) {
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not available")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	// 1. Create a local directory tree with a nested subdir containing 1 video + 1 subtitle file.
	srcParent := t.TempDir()
	animeDir := filepath.Join(srcParent, "Re-Zero")
	s1Dir := filepath.Join(animeDir, "Season 1")
	if err := os.MkdirAll(s1Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcMP4 := filepath.Join(s1Dir, "ep01.mp4")
	makeSyntheticTestMP4(t, srcMP4)
	subContent := []byte("1\n00:00:00,000 --> 00:00:01,000\nOlá Re:Zero\n")
	if err := os.WriteFile(filepath.Join(s1Dir, "ep01.srt"), subContent, 0o644); err != nil {
		t.Fatal(err)
	}

	plan, err := transfer.BuildLocalPlan([]string{animeDir})
	if err != nil {
		t.Fatalf("BuildLocalPlan failed: %v", err)
	}
	if plan.CommonDirName != "Re-Zero" || plan.DefaultContainerName() != "Re-Zero.tar.enc" {
		t.Fatalf("unexpected local plan LCA: CommonDirName=%q default=%q", plan.CommonDirName, plan.DefaultContainerName())
	}

	// 2. Upload local directory WITH FFmpeg re-encode (H.264 -> HEVC libx265 ultrafast).
	remoteDir := t.TempDir()
	const pass = "local-upload-reenc-pass!"
	reencOpts := transfer.ReencodeOptions{
		Enabled:    true,
		VideoCodec: "libx265",
		CRF:        30,
		Preset:     "ultrafast",
		AudioCodec: "copy",
	}
	res, err := transfer.UploadLocalToRemote(context.Background(), []string{animeDir}, transfer.StreamOptions{
		RemoteDir: remoteDir,
		Password:  pass,
		RcloneBin: rcloneBin,
		Reencode:  reencOpts,
	})
	if err != nil {
		t.Fatalf("UploadLocalToRemote failed: %v", err)
	}
	if res.ContainerName != "Re-Zero.tar.enc" || res.FilesCount != 2 {
		t.Fatalf("unexpected upload result: %+v", res)
	}

	// Verify Peek reads embedded PAX index instantaneously under Letra R/Re-Zero.tar.enc!
	encPath := filepath.Join(remoteDir, "Letra R", "Re-Zero.tar.enc")
	if res.RemoteTarget != encPath {
		t.Fatalf("upload RemoteTarget = %q, want %q", res.RemoteTarget, encPath)
	}
	idx, err := archive.Peek(context.Background(), encPath, archive.PeekOptions{Password: pass})
	if err != nil {
		t.Fatalf("archive.Peek uploaded archive failed: %v", err)
	}
	if !idx.EmbeddedIndex || idx.TotalFiles != 2 {
		t.Fatalf("expected embedded index with 2 files, got embedded=%v total=%d", idx.EmbeddedIndex, idx.TotalFiles)
	}

	extractDir := t.TempDir()
	f, err := os.Open(encPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = crypto.DecryptAndExtractTar(context.Background(), f, pass, extractDir, nil)
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	mkvOut := filepath.Join(extractDir, "Re-Zero", "Season 1", "ep01.mkv")
	if st, err := os.Stat(mkvOut); err != nil || st.Size() == 0 {
		t.Fatalf("expected re-encoded Re-Zero/Season 1/ep01.mkv in extracted container: err=%v", err)
	}
	gotSub, err := os.ReadFile(filepath.Join(extractDir, "Re-Zero", "Season 1", "ep01.srt"))
	if err != nil || !bytes.Equal(gotSub, subContent) {
		t.Fatalf("expected non-video file ep01.srt preserved verbatim")
	}

	// 3. Also test DownloadLocal AND StreamToRemote WITH FFmpeg re-encode enabled!
	mp4Bytes, err := os.ReadFile(srcMP4)
	if err != nil {
		t.Fatal(err)
	}
	srv := mockAnitsuServer(map[string][]byte{
		"Animes/Letra R/Re-Zero/Season 1/ep01.mp4": mp4Bytes,
		"Animes/Letra R/Re-Zero/Season 1/ep01.srt": subContent,
	}, true)
	defer srv.Close()
	client, _ := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	dlPlan := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: "Animes/Letra R/Re-Zero/Season 1/ep01.mp4", Size: int64(len(mp4Bytes))},
		{RemotePath: "Animes/Letra R/Re-Zero/Season 1/ep01.srt", Size: int64(len(subContent))},
	})

	dlOut := t.TempDir()
	if err := transfer.DownloadLocal(context.Background(), client, dlPlan, transfer.LocalDownloadOptions{
		DestDir:  dlOut,
		Threads:  2,
		Reencode: reencOpts,
	}); err != nil {
		t.Fatalf("DownloadLocal with re-encode failed: %v", err)
	}
	if st, err := os.Stat(filepath.Join(dlOut, "Re-Zero", "Season 1", "ep01.mkv")); err != nil || st.Size() == 0 {
		t.Fatalf("expected re-encoded downloaded Re-Zero/Season 1/ep01.mkv: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dlOut, "Re-Zero", "Season 1", "ep01.mkv.src")); err == nil {
		t.Fatalf("expected raw .src file cleaned up after DownloadLocal re-encode")
	}

	streamOutDir := t.TempDir()
	streamRes, err := transfer.StreamToRemote(context.Background(), client, dlPlan, transfer.StreamOptions{
		RemoteDir: streamOutDir,
		Password:  pass,
		Threads:   2,
		RcloneBin: rcloneBin,
		Reencode:  reencOpts,
	})
	if err != nil {
		t.Fatalf("StreamToRemote with re-encode failed: %v", err)
	}
	streamIdx, err := archive.Peek(context.Background(), streamRes.RemoteTarget, archive.PeekOptions{Password: pass})
	if err != nil || !streamIdx.EmbeddedIndex || streamIdx.TotalFiles != 2 {
		t.Fatalf("StreamToRemote re-encoded Peek = (%+v, %v)", streamIdx, err)
	}
}

func TestDecideReencodeAndSkipSameCodecAcrossUploadDownloadStream(t *testing.T) {
	// 1. Decision helper unit checks.
	hevcInfo := inspect.VideoInfo{Video: []inspect.VideoStream{{Codec: "HEVC"}}}
	h264Info := inspect.VideoInfo{Video: []inspect.VideoStream{{Codec: "H.264"}}}

	dSkip := transfer.DecideReencodeFromInfo(hevcInfo, nil, transfer.ReencodeOptions{
		Enabled:    true,
		VideoCodec: "libx265",
		AudioCodec: "copy",
	})
	if !dSkip.SkipAll {
		t.Fatalf("expected SkipAll=true when HEVC already matches libx265, got %+v", dSkip)
	}

	flacAudio := []inspect.AudioStream{{Codec: "FLAC", Channels: 2}}
	hevcFLACInfo := inspect.VideoInfo{Video: hevcInfo.Video, Audio: flacAudio}
	dAudioOnly := transfer.DecideReencodeFromInfo(hevcFLACInfo, nil, transfer.ReencodeOptions{
		Enabled:    true,
		VideoCodec: "hevc_nvenc",
		AudioCodec: "aac",
	})
	if dAudioOnly.SkipAll || dAudioOnly.EffectiveOpts.VideoCodec != "copy" || dAudioOnly.EffectiveOpts.AudioCodec != "aac" {
		t.Fatalf("expected video copy + audio aac when HEVC already matches target, got %+v", dAudioOnly)
	}
	// Audio that would be copied as it is (already AAC, or no audio at all)
	// leaves nothing to do.
	for _, audio := range [][]inspect.AudioStream{{{Codec: "AAC", Channels: 2}}, nil} {
		info := inspect.VideoInfo{Video: hevcInfo.Video, Audio: audio}
		if d := transfer.DecideReencodeFromInfo(info, nil, transfer.ReencodeOptions{Enabled: true, VideoCodec: "libx265", AudioCodec: "aac"}); !d.SkipAll {
			t.Fatalf("expected SkipAll for HEVC with audio %+v and target aac, got %+v", audio, d)
		}
	}

	dEncode := transfer.DecideReencodeFromInfo(h264Info, nil, transfer.ReencodeOptions{
		Enabled:    true,
		VideoCodec: "libx265",
		AudioCodec: "copy",
	})
	if dEncode.SkipAll || dEncode.EffectiveOpts.VideoCodec != "libx265" {
		t.Fatalf("expected full reencode H.264 -> libx265, got %+v", dEncode)
	}

	dForced := transfer.DecideReencodeFromInfo(hevcInfo, nil, transfer.ReencodeOptions{
		Enabled:        true,
		ForceSameCodec: true,
		VideoCodec:     "libx265",
		AudioCodec:     "copy",
	})
	if dForced.SkipAll || dForced.EffectiveOpts.VideoCodec != "libx265" {
		t.Fatalf("expected ForceSameCodec to override skip, got %+v", dForced)
	}

	dProbeErr := transfer.DecideReencodeFromInfo(inspect.VideoInfo{}, context.DeadlineExceeded, transfer.ReencodeOptions{
		Enabled:    true,
		VideoCodec: "libx265",
		AudioCodec: "copy",
	})
	if dProbeErr.SkipAll {
		t.Fatalf("expected probe failure NOT to silently skip")
	}

	// Custom SkipCodecs list (e.g. AV1, AV2, H.266) works alongside or independently of target codec.
	for _, codecName := range []string{"AV1", "av01", "AV2", "av02", "libaom-av2", "H.266", "vvc", "V_MPEGI/ISO/VVC"} {
		info := inspect.VideoInfo{Video: []inspect.VideoStream{{Codec: codecName}}}
		dCustomSkip := transfer.DecideReencodeFromInfo(info, nil, transfer.ReencodeOptions{
			Enabled:    true,
			VideoCodec: "libx265",
			AudioCodec: "copy",
			SkipCodecs: []string{"AV1", "av2", "vvc"},
		})
		if !dCustomSkip.SkipAll {
			t.Fatalf("expected SkipCodecs to skip %q when target is libx265, got %+v", codecName, dCustomSkip)
		}
	}

	// DisableSkipSameCodec re-encodes same target (HEVC -> libx265) while STILL skipping configured SkipCodecs!
	dOnlyExtraOpts := transfer.ReencodeOptions{
		Enabled:              true,
		DisableSkipSameCodec: true,
		SkipCodecs:           []string{"AV1", "AV2", "H.266"},
		VideoCodec:           "libx265",
		AudioCodec:           "copy",
	}
	if dHEVCRun := transfer.DecideReencodeFromInfo(hevcInfo, nil, dOnlyExtraOpts); dHEVCRun.SkipAll {
		t.Fatalf("expected DisableSkipSameCodec not to skip HEVC, got %+v", dHEVCRun)
	}
	if dAV2Skip := transfer.DecideReencodeFromInfo(inspect.VideoInfo{Video: []inspect.VideoStream{{Codec: "AV2"}}}, nil, dOnlyExtraOpts); !dAV2Skip.SkipAll {
		t.Fatalf("expected DisableSkipSameCodec to still skip AV2 in SkipCodecs, got %+v", dAV2Skip)
	}
	// Audio-only transcode when video matches SkipCodecs and audio != copy:
	dCustomAudio := transfer.DecideReencodeFromInfo(inspect.VideoInfo{Video: []inspect.VideoStream{{Codec: "H.266"}}, Audio: flacAudio}, nil, transfer.ReencodeOptions{
		Enabled:    true,
		SkipCodecs: []string{"H.266"},
		VideoCodec: "libx265",
		AudioCodec: "aac",
	})
	if dCustomAudio.SkipAll || dCustomAudio.EffectiveOpts.VideoCodec != "copy" || dCustomAudio.EffectiveOpts.AudioCodec != "aac" {
		t.Fatalf("expected video copy + audio aac when H.266 is in SkipCodecs, got %+v", dCustomAudio)
	}
	// ForceSameCodec overrides even SkipCodecs!
	if dForceAll := transfer.DecideReencodeFromInfo(inspect.VideoInfo{Video: []inspect.VideoStream{{Codec: "AV1"}}}, nil, transfer.ReencodeOptions{
		Enabled:        true,
		ForceSameCodec: true,
		SkipCodecs:     []string{"AV1", "AV2", "H.266"},
		VideoCodec:     "libx265",
		AudioCodec:     "copy",
	}); dForceAll.SkipAll {
		t.Fatalf("expected ForceSameCodec to override SkipCodecs, got %+v", dForceAll)
	}

	// 2. End-to-end mixed H.265 + H.264 across UploadLocalToRemote, DownloadLocal, StreamToRemote.
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not available")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	srcRoot := t.TempDir()
	animeDir := filepath.Join(srcRoot, "86-EightySix")
	if err := os.MkdirAll(animeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	epHEVC := filepath.Join(animeDir, "ep01_hevc.mp4")
	epAVC := filepath.Join(animeDir, "ep02_avc.mp4")
	makeSyntheticTestVideo(t, epHEVC, "libx265")
	makeSyntheticTestVideo(t, epAVC, "libx264")

	origHEVCBytes, err := os.ReadFile(epHEVC)
	if err != nil {
		t.Fatal(err)
	}
	origAVCBytes, err := os.ReadFile(epAVC)
	if err != nil {
		t.Fatal(err)
	}

	reencOpts := transfer.ReencodeOptions{
		Enabled:    true,
		VideoCodec: "libx265",
		CRF:        30,
		Preset:     "ultrafast",
		AudioCodec: "copy",
	}
	const pass = "skip-same-codec-pass!"

	// Upload mixed directory: ep01_hevc.mp4 must stay .mp4 with identical bytes;
	// ep02_avc.mp4 must become ep02_avc.mkv transcoded to HEVC.
	uploadRemote := t.TempDir()
	upRes, err := transfer.UploadLocalToRemote(context.Background(), []string{animeDir}, transfer.StreamOptions{
		RemoteDir: uploadRemote,
		Password:  pass,
		RcloneBin: rcloneBin,
		Reencode:  reencOpts,
	})
	if err != nil {
		t.Fatalf("UploadLocalToRemote mixed failed: %v", err)
	}
	wantUp86 := filepath.Join(uploadRemote, "0-9", "86-EightySix.tar.enc")
	if upRes.RemoteTarget != wantUp86 {
		t.Fatalf("expected 86 local upload placed in Anitsu 0-9 bucket %q, got %q", wantUp86, upRes.RemoteTarget)
	}
	extractUp := t.TempDir()
	uf, err := os.Open(upRes.RemoteTarget)
	if err != nil {
		t.Fatal(err)
	}
	_, err = crypto.DecryptAndExtractTar(context.Background(), uf, pass, extractUp, nil)
	_ = uf.Close()
	if err != nil {
		t.Fatal(err)
	}
	gotSkippedUp, err := os.ReadFile(filepath.Join(extractUp, "86-EightySix", "ep01_hevc.mp4"))
	if err != nil {
		t.Fatalf("expected skipped HEVC file to retain .mp4 extension on upload: %v", err)
	}
	if !bytes.Equal(gotSkippedUp, origHEVCBytes) {
		t.Fatalf("skipped HEVC file bytes altered on upload")
	}
	encAVCUp := filepath.Join(extractUp, "86-EightySix", "ep02_avc.mkv")
	encInfoUp, err := inspect.InspectLocal(context.Background(), encAVCUp)
	if err != nil || len(encInfoUp.Video) == 0 || encInfoUp.Video[0].Codec != "HEVC" {
		t.Fatalf("expected uploaded ep02_avc.mkv in HEVC, got info=%+v err=%v", encInfoUp, err)
	}

	// Mock Anitsu server serving mixed ep01_hevc.mp4 + ep02_avc.mp4 and pure-HEVC folder.
	srv := mockAnitsuServer(map[string][]byte{
		"Animes/0-9/86-EightySix/ep01_hevc.mp4": origHEVCBytes,
		"Animes/0-9/86-EightySix/ep02_avc.mp4":  origAVCBytes,
	}, true)
	defer srv.Close()
	client, _ := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")

	mixedPlan := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: "Animes/0-9/86-EightySix/ep01_hevc.mp4", Size: int64(len(origHEVCBytes))},
		{RemotePath: "Animes/0-9/86-EightySix/ep02_avc.mp4", Size: int64(len(origAVCBytes))},
	})

	// DownloadLocal mixed: ep01_hevc.mp4 kept untouched, ep02_avc.mkv encoded to HEVC.
	dlDir := t.TempDir()
	if err := transfer.DownloadLocal(context.Background(), client, mixedPlan, transfer.LocalDownloadOptions{
		DestDir:  dlDir,
		Threads:  2,
		Reencode: reencOpts,
	}); err != nil {
		t.Fatalf("DownloadLocal mixed failed: %v", err)
	}
	gotDownloadedHEVC, err := os.ReadFile(filepath.Join(dlDir, "86-EightySix", "ep01_hevc.mp4"))
	if err != nil || !bytes.Equal(gotDownloadedHEVC, origHEVCBytes) {
		t.Fatalf("expected skipped HEVC download at ep01_hevc.mp4 with identical bytes, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dlDir, "86-EightySix", "ep01_hevc.mkv")); err == nil {
		t.Fatalf("did not expect transcoded .mkv for already-HEVC ep01_hevc.mp4")
	}
	dlAVCMKV := filepath.Join(dlDir, "86-EightySix", "ep02_avc.mkv")
	dlInfo, err := inspect.InspectLocal(context.Background(), dlAVCMKV)
	if err != nil || len(dlInfo.Video) == 0 || dlInfo.Video[0].Codec != "HEVC" {
		t.Fatalf("expected downloaded ep02_avc.mkv in HEVC, got info=%+v err=%v", dlInfo, err)
	}

	// Second DownloadLocal run should skip already-HEVC ep01_hevc.mp4 cleanly without error.
	tr2 := transfer.NewTracker("re-run", nil)
	if err := transfer.DownloadLocal(context.Background(), client, mixedPlan, transfer.LocalDownloadOptions{
		DestDir:  dlDir,
		Threads:  2,
		Reencode: reencOpts,
		Tracker:  tr2,
	}); err != nil {
		t.Fatalf("second DownloadLocal failed: %v", err)
	}
	snap2 := tr2.Snapshot()
	for _, f := range snap2.Files {
		if f.Status != "pulado" {
			t.Fatalf("expected second run file %s status=pulado, got %q", f.Name, f.Status)
		}
	}

	// StreamToRemote with ALL-HEVC items -> skips FFmpeg/disk completely and preserves exact bytes!
	pureHEVCPlan := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: "Animes/0-9/86-EightySix/ep01_hevc.mp4", Size: int64(len(origHEVCBytes))},
	})
	pureStreamDir := t.TempDir()
	pureRes, err := transfer.StreamToRemote(context.Background(), client, pureHEVCPlan, transfer.StreamOptions{
		RemoteDir: pureStreamDir,
		Password:  pass,
		Threads:   2,
		RcloneBin: rcloneBin,
		Reencode:  reencOpts,
	})
	if err != nil {
		t.Fatalf("StreamToRemote all-HEVC failed: %v", err)
	}
	extractPure := t.TempDir()
	pf, err := os.Open(pureRes.RemoteTarget)
	if err != nil {
		t.Fatal(err)
	}
	_, err = crypto.DecryptAndExtractTar(context.Background(), pf, pass, extractPure, nil)
	_ = pf.Close()
	if err != nil {
		t.Fatal(err)
	}
	gotStreamHEVC, err := os.ReadFile(filepath.Join(extractPure, "86-EightySix", "ep01_hevc.mp4"))
	if err != nil || !bytes.Equal(gotStreamHEVC, origHEVCBytes) {
		t.Fatalf("expected all-HEVC stream to skip FFmpeg and keep exact ep01_hevc.mp4 bytes, err=%v", err)
	}

	// StreamToRemote with mixed HEVC + H.264 -> skips HEVC zero-disk, encodes H.264 to .mkv.
	mixStreamDir := t.TempDir()
	mixRes, err := transfer.StreamToRemote(context.Background(), client, mixedPlan, transfer.StreamOptions{
		RemoteDir: mixStreamDir,
		Password:  pass,
		Threads:   2,
		RcloneBin: rcloneBin,
		Reencode:  reencOpts,
	})
	if err != nil {
		t.Fatalf("StreamToRemote mixed failed: %v", err)
	}
	extractMix := t.TempDir()
	mf, err := os.Open(mixRes.RemoteTarget)
	if err != nil {
		t.Fatal(err)
	}
	_, err = crypto.DecryptAndExtractTar(context.Background(), mf, pass, extractMix, nil)
	_ = mf.Close()
	if err != nil {
		t.Fatal(err)
	}
	gotMixHEVC, err := os.ReadFile(filepath.Join(extractMix, "86-EightySix", "ep01_hevc.mp4"))
	if err != nil || !bytes.Equal(gotMixHEVC, origHEVCBytes) {
		t.Fatalf("expected mixed stream to keep ep01_hevc.mp4 untouched, err=%v", err)
	}
	mixInfo, err := inspect.InspectLocal(context.Background(), filepath.Join(extractMix, "86-EightySix", "ep02_avc.mkv"))
	if err != nil || len(mixInfo.Video) == 0 || mixInfo.Video[0].Codec != "HEVC" {
		t.Fatalf("expected mixed stream ep02_avc.mkv in HEVC, got info=%+v err=%v", mixInfo, err)
	}
}

func TestReencodeFileSkipsAttachedPicAndSurfacesENOSPC(t *testing.T) {
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}

	tmp := t.TempDir()
	inMP4 := filepath.Join(tmp, "with_cover.mp4")
	// Build an H.264 MP4 containing an odd-resolution (301x451) attached_pic MJPEG cover.
	buildCmd := exec.Command(ffmpegBin,
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=s=320x240:d=1",
		"-f", "lavfi", "-i", "color=c=red:s=301x451:d=0.1",
		"-map", "0:v", "-map", "1:v",
		"-c:v:0", "libx264", "-preset", "ultrafast",
		"-c:v:1", "mjpeg", "-frames:v:1", "1", "-disposition:v:1", "attached_pic",
		inMP4,
	)
	if out, cerr := buildCmd.CombinedOutput(); cerr != nil {
		t.Skipf("unable to create attached_pic test input: %v (%s)", cerr, string(out))
	}

	outMKV := filepath.Join(tmp, "out.mkv")
	opts := transfer.ReencodeOptions{
		Enabled:    true,
		VideoCodec: "libx265",
		CRF:        30,
		Preset:     "ultrafast",
		AudioCodec: "copy",
	}
	if err := transfer.ReencodeFile(context.Background(), inMP4, outMKV, opts, nil, "with_cover.mkv"); err != nil {
		t.Fatalf("ReencodeFile should ignore odd-dimension attached_pic via -map 0:V?: %v", err)
	}
	info, err := inspect.InspectLocal(context.Background(), outMKV)
	if err != nil || len(info.Video) == 0 || info.Video[0].Codec != "HEVC" {
		t.Fatalf("expected valid HEVC output, got info=%+v err=%v", info, err)
	}

	// Verify ENOSPC (exit 228) reports an actionable Portuguese disk-space error (Linux /dev/full).
	if _, serr := os.Stat("/dev/full"); serr == nil {
		fullErr := transfer.ReencodeFile(context.Background(), outMKV, "/dev/full", transfer.ReencodeOptions{
			Enabled:        true,
			ForceSameCodec: true,
			VideoCodec:     "libx264",
			Preset:         "ultrafast",
		}, nil, "Lain - 01.mkv")
		if fullErr == nil || !strings.Contains(strings.ToLower(fullErr.Error()), "espaço") {
			t.Fatalf("expected clear disk space error when writing /dev/full, got: %v", fullErr)
		}
	}
}

func TestResolveRemoteTargetAnitsuBuckets(t *testing.T) {
	c1, t1 := transfer.ResolveRemoteTarget(transfer.StreamOptions{RemoteDir: "gdrive:Animes"}, paths.Plan{
		CommonDirPath: "Animes/0-9/86 Eighty-Six",
		CommonDirName: "86 Eighty-Six",
	})
	if c1 != "86_Eighty-Six.tar.enc" || t1 != "gdrive:Animes/0-9/86_Eighty-Six.tar.enc" {
		t.Fatalf("got (%q, %q)", c1, t1)
	}

	// Already inside bucket dir -> must not double-nest "Letra R/Letra R".
	_, t2 := transfer.ResolveRemoteTarget(transfer.StreamOptions{RemoteDir: "gdrive:Animes/Letra R"}, paths.Plan{
		CommonDirPath: "Animes/Letra R/Re-Zero",
		CommonDirName: "Re-Zero",
	})
	if t2 != "gdrive:Animes/Letra R/Re-Zero.tar.enc" {
		t.Fatalf("double-nested bucket: %q", t2)
	}

	// Anitsu 0-9/.hack edge case inherits source Anitsu bucket when container omitted.
	_, t3 := transfer.ResolveRemoteTarget(transfer.StreamOptions{RemoteDir: "gdrive:Animes"}, paths.Plan{
		CommonDirPath: "Animes/0-9/Hack (Franquia)/Hack Sign",
		CommonDirName: "Hack Sign",
	})
	if t3 != "gdrive:Animes/0-9/Hack_Sign.tar.enc" {
		t.Fatalf("expected inherited 0-9 bucket for Hack Sign, got %q", t3)
	}

	// Flat bypass skips bucket creation.
	_, t4 := transfer.ResolveRemoteTarget(transfer.StreamOptions{RemoteDir: "gdrive:Animes", Flat: true}, paths.Plan{
		CommonDirName: "Re-Zero",
	})
	if t4 != "gdrive:Animes/Re-Zero.tar.enc" {
		t.Fatalf("expected flat target gdrive:Animes/Re-Zero.tar.enc, got %q", t4)
	}

	// Leading symbol folder (".hack Sign") keeps "0-9" bucket and preserves full name without spaces.
	c5, t5 := transfer.ResolveRemoteTarget(transfer.StreamOptions{RemoteDir: "gdrive:Animes"}, paths.Plan{
		CommonDirName: ".hack Sign",
	})
	if c5 != ".hack_Sign.tar.enc" || t5 != "gdrive:Animes/0-9/.hack_Sign.tar.enc" {
		t.Fatalf("expected .hack Sign -> .hack_Sign.tar.enc inside 0-9, got (%q, %q)", c5, t5)
	}
}

func TestStartHTTPReadSeekerServerSpecialFilenamesAndSeekableStream(t *testing.T) {
	payload := []byte("0123456789abcdef-special-filename-payload")
	trickyNames := []string{
		"[SubsPlease] Show {1080p} {v2}.mkv",
		"Anime {unclosed brace #1 ?%.mp4",
		"Sub/Nested/[Tag] {Group} Ep 01.mkv",
	}
	for _, name := range trickyNames {
		url, closeFn, err := transfer.StartHTTPReadSeekerServer(context.Background(), name, int64(len(payload)), func(context.Context) (io.ReadSeeker, error) {
			return bytes.NewReader(payload), nil
		})
		if err != nil {
			t.Fatalf("StartHTTPReadSeekerServer(%q) failed: %v", name, err)
		}
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			closeFn()
			t.Fatalf("NewRequest(%q) failed: %v", url, err)
		}
		req.Header.Set("Range", "bytes=10-15")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			closeFn()
			t.Fatalf("HTTP Range GET(%q) failed: %v", url, err)
		}
		got, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		closeFn()
		if resp.StatusCode != http.StatusPartialContent || string(got) != "abcdef" {
			t.Fatalf("Range GET(%q) = status %d body=%q, want 206 'abcdef'", name, resp.StatusCode, string(got))
		}
	}

	// Verify ReencodeLocalPlanItems over a seekable OpenStream with '{1080p}' filename never panics.
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	tmp := t.TempDir()
	inMP4 := filepath.Join(tmp, "src.mp4")
	buildCmd := exec.Command(ffmpegBin,
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=c=blue:s=160x120:d=1",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p",
		inMP4,
	)
	if out, cerr := buildCmd.CombinedOutput(); cerr != nil {
		t.Skipf("unable to create H264 sample: %v (%s)", cerr, string(out))
	}
	rawMP4, err := os.ReadFile(inMP4)
	if err != nil {
		t.Fatal(err)
	}
	plan := paths.Plan{
		CommonDirName: "Show",
		Items: []paths.PlannedItem{
			{
				RelPath: "Show/[Tag] {1080p} ep01.mp4",
				Size:    int64(len(rawMP4)),
				OpenStream: func(context.Context) (io.ReadCloser, error) {
					return nopReadSeekCloser{bytes.NewReader(rawMP4)}, nil
				},
			},
		},
	}
	cleanup, err := transfer.ReencodeLocalPlanItems(context.Background(), &plan, transfer.StreamOptions{
		Reencode: transfer.ReencodeOptions{
			Enabled:    true,
			HTTPInput:  true,
			SkipCodecs: []string{"av1"},
			VideoCodec: "libx265",
			CRF:        30,
			Preset:     "ultrafast",
		},
	}, nil)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		t.Fatalf("ReencodeLocalPlanItems with curly-brace OpenStream failed: %v", err)
	}
	if plan.Items[0].LocalPath == "" || !strings.HasSuffix(plan.Items[0].RelPath, ".mkv") {
		t.Fatalf("expected transcoded local MKV item, got %+v", plan.Items[0])
	}
}

type nopReadSeekCloser struct{ *bytes.Reader }

func (nopReadSeekCloser) Close() error { return nil }

func TestHTTPInputAndRcloneTempRemoteStagingFFmpeg(t *testing.T) {
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not available")
	}

	tmp := t.TempDir()
	inMP4 := filepath.Join(tmp, "src.mp4")
	buildCmd := exec.Command(ffmpegBin,
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=s=160x120:d=1",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p",
		inMP4,
	)
	if out, cerr := buildCmd.CombinedOutput(); cerr != nil {
		t.Skipf("unable to create synthetic H264 input: %v (%s)", cerr, string(out))
	}
	rawMP4, err := os.ReadFile(inMP4)
	if err != nil {
		t.Fatal(err)
	}

	srv := mockAnitsuServer(map[string][]byte{
		"Animes/Letra H/HttpDemo/ep01.mp4": rawMP4,
	}, true)
	defer srv.Close()

	cli, err := anitsu.NewClientWithCookie(srv.URL, "cookie=ok")
	if err != nil {
		t.Fatal(err)
	}

	scratchRoot := filepath.Join(tmp, "rclone-scratch")
	remoteOut := filepath.Join(tmp, "rclone-final")
	if err := os.MkdirAll(scratchRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(remoteOut, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Stream over loopback HTTP FFmpeg input + temp_remote rclone staging!
	plan := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: "Animes/Letra H/HttpDemo/ep01.mp4", RelPath: "HttpDemo/ep01.mp4", Size: int64(len(rawMP4))},
	})
	const pass = "scratch-pass-99!"
	res, err := transfer.StreamToRemote(context.Background(), cli, plan, transfer.StreamOptions{
		RemoteDir: ":local:" + remoteOut,
		Flat:      true,
		Password:  pass,
		RcloneBin: rcloneBin,
		Reencode: transfer.ReencodeOptions{
			Enabled:    true,
			HTTPInput:  true,
			TempRemote: ":local:" + scratchRoot,
			VideoCodec: "libx265",
			CRF:        30,
			Preset:     "ultrafast",
			AudioCodec: "copy",
		},
	})
	if err != nil {
		t.Fatalf("StreamToRemote with HTTPInput+TempRemote failed: %v", err)
	}

	// Verify scratch directory was completely cleaned up after streaming!
	leftover, err := os.ReadDir(scratchRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(leftover) != 0 {
		t.Fatalf("expected temp_remote scratch dir %s to be empty after cleanup, got %+v", scratchRoot, leftover)
	}

	// Decrypt final container and verify video was re-encoded to HEVC .mkv!
	verifyDir := filepath.Join(tmp, "verify-stream")
	if _, err := archive.Restore(context.Background(), ":local:"+filepath.Join(remoteOut, res.ContainerName), archive.RestoreOptions{
		DestDir:   verifyDir,
		Password:  pass,
		RcloneBin: rcloneBin,
	}); err != nil {
		t.Fatalf("Restore verification failed: %v", err)
	}
	outMKV := filepath.Join(verifyDir, "HttpDemo", "ep01.mkv")
	vinfo, err := inspect.InspectLocal(context.Background(), outMKV)
	if err != nil || len(vinfo.Video) == 0 || vinfo.Video[0].Codec != "HEVC" {
		t.Fatalf("expected HEVC re-encoded ep01.mkv in final archive, got info=%+v err=%v", vinfo, err)
	}

	// 2. DownloadLocal with HTTPInput=true must produce HEVC .mkv without creating any .src file!
	// StreamToRemote rewrote plan's items in place (the re-encoded .mkv name
	// and size), so plan the original file again.
	dlPlan := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: "Animes/Letra H/HttpDemo/ep01.mp4", RelPath: "HttpDemo/ep01.mp4", Size: int64(len(rawMP4))},
	})
	dlDest := filepath.Join(tmp, "dl-http")
	if err := transfer.DownloadLocal(context.Background(), cli, dlPlan, transfer.LocalDownloadOptions{
		DestDir: dlDest,
		Reencode: transfer.ReencodeOptions{
			Enabled:    true,
			HTTPInput:  true,
			VideoCodec: "libx265",
			CRF:        30,
			Preset:     "ultrafast",
		},
	}); err != nil {
		t.Fatalf("DownloadLocal with HTTPInput failed: %v", err)
	}
	dlMKV := filepath.Join(dlDest, "HttpDemo", "ep01.mkv")
	dlInfo, err := inspect.InspectLocal(context.Background(), dlMKV)
	if err != nil || len(dlInfo.Video) == 0 || dlInfo.Video[0].Codec != "HEVC" {
		t.Fatalf("expected HEVC output from DownloadLocal HTTPInput, got info=%+v err=%v", dlInfo, err)
	}
	if _, serr := os.Stat(dlMKV + ".src"); serr == nil {
		t.Fatalf("expected zero .src temp file when HTTPInput succeeded")
	}
}

func TestFuncOrderedRangeReaderStragglerRecoveryAndFatalError(t *testing.T) {
	restoreStraggler := transfer.SetRangeStragglerTimeout(40 * time.Millisecond)
	defer restoreStraggler()

	const chunkSz = 256 * 1024
	const totalSz = 4*chunkSz + 777 // 5 chunks
	want := bytes.Repeat([]byte("STRAGGLER-DATA-0123456789ABCDEF!"), totalSz/32+1)[:totalSz]

	var (
		mu             sync.Mutex
		chunk0Attempts int
		sawAborted     bool
		activities     []string
	)
	tracker := transfer.NewTracker("straggler", func(s transfer.Snapshot) {
		if s.Activity != "" {
			mu.Lock()
			activities = append(activities, s.Activity)
			mu.Unlock()
		}
	})

	rr := transfer.NewFuncOrderedRangeReader(context.Background(), totalSz, 3, chunkSz, 4*chunkSz, tracker, func(reqCtx context.Context, start, end int64, dst []byte) error {
		if start == 0 {
			mu.Lock()
			chunk0Attempts++
			attempt := chunk0Attempts
			mu.Unlock()
			if attempt == 1 {
				// Simulate a single throttled/stalled TCP socket while chunks 1..2 finish fast.
				<-reqCtx.Done()
				mu.Lock()
				sawAborted = true
				mu.Unlock()
				return reqCtx.Err()
			}
		}
		copy(dst, want[start:end+1])
		return nil
	})
	defer rr.Close()

	got, err := io.ReadAll(rr)
	if err != nil {
		t.Fatalf("OrderedRangeReader straggler recovery failed: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("OrderedRangeReader data mismatch: len=%d want=%d", len(got), len(want))
	}
	mu.Lock()
	defer mu.Unlock()
	if !sawAborted || chunk0Attempts < 2 {
		t.Fatalf("expected straggler timeout to abort attempt 1 and retry chunk 0, sawAborted=%v attempts=%d", sawAborted, chunk0Attempts)
	}

	// FatalRangeError must stop retries immediately without backing off 8 times.
	var calls atomic.Int32
	fatalErr := errors.New("range unsupported fatal")
	frr := transfer.NewFuncOrderedRangeReader(context.Background(), chunkSz, 1, chunkSz, chunkSz, nil, func(reqCtx context.Context, start, end int64, dst []byte) error {
		calls.Add(1)
		return transfer.FatalRangeError{Err: fatalErr}
	})
	defer frr.Close()
	_, rerr := io.ReadAll(frr)
	if !errors.Is(rerr, fatalErr) {
		t.Fatalf("expected FatalRangeError, got %v", rerr)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected FatalRangeError to abort after 1 attempt, got %d", calls.Load())
	}
}

// The straggler guard must re-arm for each retry of the head-of-line chunk.
// A retry registers while the ring is already full, so no completed chunk
// wakes the reader afterwards: unless registering an attempt wakes it, the
// second stalled attempt is never aborted and Read blocks forever.
func TestFuncOrderedRangeReaderRearmsStragglerGuardForRetry(t *testing.T) {
	restoreStraggler := transfer.SetRangeStragglerTimeout(40 * time.Millisecond)
	defer restoreStraggler()

	const chunkSz = 256 * 1024
	const totalSz = 4*chunkSz + 777 // 5 chunks: 3 workers fill the 4-slot ring behind chunk 0
	want := bytes.Repeat([]byte("REARM-STRAGGLER-0123456789abcdef"), totalSz/32+1)[:totalSz]

	var chunk0Attempts atomic.Int32
	rr := transfer.NewFuncOrderedRangeReader(context.Background(), totalSz, 3, chunkSz, 4*chunkSz, nil, func(reqCtx context.Context, start, end int64, dst []byte) error {
		if start == 0 && chunk0Attempts.Add(1) <= 2 {
			// The first two attempts stall until the straggler guard aborts them.
			<-reqCtx.Done()
			return reqCtx.Err()
		}
		copy(dst, want[start:end+1])
		return nil
	})

	type result struct {
		data []byte
		err  error
	}
	done := make(chan result, 1)
	go func() {
		data, err := io.ReadAll(rr)
		done <- result{data, err}
	}()
	select {
	case res := <-done:
		_ = rr.Close()
		if res.err != nil {
			t.Fatalf("read failed: %v", res.err)
		}
		if !bytes.Equal(res.data, want) {
			t.Fatalf("data mismatch: len=%d want=%d", len(res.data), len(want))
		}
	case <-time.After(10 * time.Second):
		_ = rr.Close()
		<-done
		t.Fatalf("Read blocked: the straggler guard was not re-armed for the retry of chunk 0 (attempts=%d)", chunk0Attempts.Load())
	}
	if got := chunk0Attempts.Load(); got != 3 {
		t.Fatalf("expected 3 fetches of chunk 0 (2 straggler aborts, then success), got %d", got)
	}
}

// `--skip-existing` must recognize containers uploaded by earlier versions:
// main put "No Game No Life.tar.enc" flat in the remote dir, early v2 put it
// in the bucket folder with its spaces kept. None may be uploaded again.
func TestSkipExistingFindsContainersFromEarlierVersions(t *testing.T) {
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed")
	}
	// A skipped stream never downloads; if the check misses, downloads fail fast.
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}

	layouts := []struct {
		name string
		rel  string // existing container, relative to the remote dir
	}{
		{"main flat layout", "No Game No Life.tar.enc"},
		{"early v2 bucket layout", "Letra N/No Game No Life.tar.enc"},
		{"current layout", "Letra N/No_Game_No_Life.tar.enc"},
	}
	for _, l := range layouts {
		t.Run(l.name, func(t *testing.T) {
			remoteRoot := t.TempDir()
			existing := filepath.Join(remoteRoot, filepath.FromSlash(l.rel))
			if err := os.MkdirAll(filepath.Dir(existing), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(existing, []byte("Salted__ existing backup"), 0o644); err != nil {
				t.Fatal(err)
			}
			wantTarget := ":local:" + remoteRoot + "/" + l.rel
			opts := transfer.StreamOptions{
				RemoteDir:    ":local:" + remoteRoot,
				Password:     "skip-pass",
				RcloneBin:    rcloneBin,
				SkipExisting: true,
			}

			plan := paths.BuildPlan([]paths.PlannedItem{
				{RemotePath: "Animes/Letra N/No Game No Life/ep01.mkv", RelPath: "No Game No Life/ep01.mkv", Size: 1024},
			})
			res, err := transfer.StreamToRemote(context.Background(), client, plan, opts)
			if err != nil || !res.Skipped || res.RemoteTarget != wantTarget {
				t.Fatalf("StreamToRemote: skipped=%v target=%q err=%v, want skip of %q", res.Skipped, res.RemoteTarget, err, wantTarget)
			}

			srcDir := filepath.Join(t.TempDir(), "No Game No Life")
			if err := os.MkdirAll(srcDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(srcDir, "ep01.mkv"), []byte("video"), 0o644); err != nil {
				t.Fatal(err)
			}
			res, err = transfer.UploadLocalToRemote(context.Background(), []string{srcDir}, opts)
			if err != nil || !res.Skipped || res.RemoteTarget != wantTarget {
				t.Fatalf("UploadLocalToRemote: skipped=%v target=%q err=%v, want skip of %q", res.Skipped, res.RemoteTarget, err, wantTarget)
			}
		})
	}
}

// --skip-existing must look for the container with the user's extra rclone
// flags. A flag such as --config decides which remote a name refers to;
// without it the check missed the container and uploaded it again.
func TestSkipExistingPassesExtraRcloneFlags(t *testing.T) {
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
	remoteRoot := t.TempDir()
	existing := filepath.Join(remoteRoot, "Letra N", "No_Game_No_Life.tar.enc")
	if err := os.MkdirAll(filepath.Dir(existing), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(existing, []byte("Salted__ existing backup"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A skipped stream never downloads; if the check misses, downloads fail fast.
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}

	wantTarget := "aniclitest:" + remoteRoot + "/Letra N/No_Game_No_Life.tar.enc"
	opts := transfer.StreamOptions{
		RemoteDir:    "aniclitest:" + remoteRoot,
		Password:     "skip-pass",
		RcloneBin:    rcloneBin,
		RcloneFlags:  []string{"--config", conf},
		SkipExisting: true,
	}
	plan := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: "Animes/Letra N/No Game No Life/ep01.mkv", RelPath: "No Game No Life/ep01.mkv", Size: 1024},
	})
	res, err := transfer.StreamToRemote(context.Background(), client, plan, opts)
	if err != nil || !res.Skipped || res.RemoteTarget != wantTarget {
		t.Fatalf("StreamToRemote: skipped=%v target=%q err=%v, want skip of %q", res.Skipped, res.RemoteTarget, err, wantTarget)
	}

	srcDir := filepath.Join(t.TempDir(), "No Game No Life")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "ep01.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = transfer.UploadLocalToRemote(context.Background(), []string{srcDir}, opts)
	if err != nil || !res.Skipped || res.RemoteTarget != wantTarget {
		t.Fatalf("UploadLocalToRemote: skipped=%v target=%q err=%v, want skip of %q", res.Skipped, res.RemoteTarget, err, wantTarget)
	}
	if got, err := os.ReadFile(existing); err != nil || string(got) != "Salted__ existing backup" {
		t.Fatalf("existing container was overwritten (err=%v)", err)
	}
}

func TestSeekableStreamReaderSeekDrainAndReposition(t *testing.T) {
	payload := make([]byte, 512*1024)
	for i := range payload {
		payload[i] = byte(i * 31)
	}
	var opens atomic.Int32
	rs := transfer.NewSeekableStreamReader(context.Background(), int64(len(payload)), 64*1024, func(ctx context.Context, off int64) (io.ReadCloser, error) {
		opens.Add(1)
		return io.NopCloser(bytes.NewReader(payload[off:])), nil
	})
	defer rs.Close()

	// Forward Seek within <=256 KiB should drain in-place without reopening stream.
	buf := make([]byte, 1024)
	if _, err := io.ReadFull(rs, buf); err != nil {
		t.Fatal(err)
	}
	if _, err := rs.Seek(64*1024, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	buf2 := make([]byte, 1024)
	if _, err := io.ReadFull(rs, buf2); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf2, payload[64*1024:64*1024+1024]) {
		t.Fatalf("forward drain mismatch")
	}
	if opens.Load() != 1 {
		t.Fatalf("expected 1 open for small forward seek, got %d", opens.Load())
	}

	// SeekEnd should work cleanly and reopen at exact tail.
	if _, err := rs.Seek(-512, io.SeekEnd); err != nil {
		t.Fatal(err)
	}
	tail, err := io.ReadAll(rs)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(tail, payload[len(payload)-512:]) {
		t.Fatalf("SeekEnd tail mismatch")
	}
	if opens.Load() != 2 {
		t.Fatalf("expected 2 opens after SeekEnd, got %d", opens.Load())
	}
}

func TestDownloadCoversAndExtrasForRemoteAndPlainTargets(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())

	ngnlCover := []byte("fake-ngnl-jpg")
	tenkiCover := []byte("fake-tenki-jpg")
	ngnlTrack := []byte("ngnl-flac-bytes")
	tenkiTrack := []byte("tenki-flac-bytes")

	dirs := map[string][]anitsu.FileInfo{
		"": {
			{Name: "OSTs", IsDirectory: true},
		},
		"OSTs": {
			{Name: "Letra N", IsDirectory: true},
			{Name: "Tenki no Ko OST", IsDirectory: true},
		},
		"OSTs/Letra N": {
			{Name: "No Game No Life OST", IsDirectory: true},
		},
		"OSTs/Letra N/No Game No Life OST": {
			{Name: "01.flac", IsDirectory: false, Size: int64(len(ngnlTrack))},
		},
		"OSTs/Tenki no Ko OST": {
			{Name: "02.flac", IsDirectory: false, Size: int64(len(tenkiTrack))},
		},
	}
	downloads := map[string][]byte{
		"OSTs/Letra N/No Game No Life OST/01.flac": ngnlTrack,
		"OSTs/Tenki no Ko OST/02.flac":             tenkiTrack,
	}

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/covers/ngnl.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(ngnlCover)
		case "/covers/tenki.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(tenkiCover)
		case "/api/files":
			p := strings.Trim(r.URL.Query().Get("path"), "/")
			files, ok := dirs[p]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(anitsu.DirectoryListing{Path: p, Files: files})
		case "/api/search":
			_ = json.NewEncoder(w).Encode(anitsu.SearchResponse{})
		case "/api/download":
			p := r.URL.Query().Get("path")
			data, ok := downloads[p]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			_, _ = w.Write(data)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}

	entries := []catalog.Entry{
		{ID: 101, Name: "No Game No Life", Path: "Animes/Letra N", Title: "No Game No Life", Image: srv.URL + "/covers/ngnl.jpg"},
		{ID: 102, Name: "Tenki no Ko", Path: "Animes/Letra T", Title: "Tenki no Ko", Image: srv.URL + "/covers/tenki.jpg"},
	}

	// 1. Standalone covers for .tar.enc container and plain rclone directory.
	coversOut := t.TempDir()
	targets := []string{
		"remote:gdrive:Animes/Letra N/No_Game_No_Life.tar.enc",
		"gdrive:Animes/Letra T/Tenki no Ko",
	}
	savedCovers, err := transfer.DownloadCoversOnly(context.Background(), targets, entries, coversOut, nil)
	if err != nil {
		t.Fatalf("DownloadCoversOnly remote failed: %v", err)
	}
	if savedCovers != 2 {
		t.Fatalf("savedCovers = %d, want 2", savedCovers)
	}
	if got, gerr := os.ReadFile(filepath.Join(coversOut, "No Game No Life", "cover.jpg")); gerr != nil || !bytes.Equal(got, ngnlCover) {
		t.Fatalf("NGNL cover mismatch: err=%v got=%q", gerr, got)
	}
	if got, gerr := os.ReadFile(filepath.Join(coversOut, "Tenki no Ko", "cover.jpg")); gerr != nil || !bytes.Equal(got, tenkiCover) {
		t.Fatalf("Tenki cover mismatch: err=%v got=%q", gerr, got)
	}

	// 2. Standalone DownloadExtrasOnly fetches cover.jpg + OST/* into each anime folder.
	extrasOut := t.TempDir()
	savedExtras, err := transfer.DownloadExtrasOnly(context.Background(), client, targets, transfer.PlanExtrasOptions{
		Catalog:       entries,
		IncludeCovers: true,
		IncludeOST:    true,
	}, transfer.LocalDownloadOptions{
		DestDir:     extrasOut,
		Threads:     2,
		Concurrency: 2,
	})
	if err != nil {
		t.Fatalf("DownloadExtrasOnly remote failed: %v", err)
	}
	if savedExtras != 4 {
		t.Fatalf("savedExtras = %d, want 4", savedExtras)
	}
	if got, gerr := os.ReadFile(filepath.Join(extrasOut, "No Game No Life", "OST", "01.flac")); gerr != nil || !bytes.Equal(got, ngnlTrack) {
		t.Fatalf("NGNL OST mismatch: err=%v got=%q", gerr, got)
	}
	if got, gerr := os.ReadFile(filepath.Join(extrasOut, "Tenki no Ko", "OST", "02.flac")); gerr != nil || !bytes.Equal(got, tenkiTrack) {
		t.Fatalf("Tenki OST mismatch: err=%v got=%q", gerr, got)
	}
}

func TestMultiSeasonOSTPlacementBySeasonAndDate(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())

	y2019 := int64(2019)
	y2020 := int64(2020)

	tracks := map[string][]byte{
		"OSTs/Re-Zero Season 1 OST/01.flac":             []byte("rz-s1"),
		"OSTs/Re-Zero 2nd Season OST/02.flac":           []byte("rz-s2"),
		"OSTs/Re-Zero Complete/Season 1/Disc 1/03.flac": []byte("rz-s1-split"),
		"OSTs/Re-Zero Complete/Season 2/04.flac":        []byte("rz-s2-split"),
		"OSTs/Re-Zero Vocal Album/05.flac":              []byte("rz-general"),
		"OSTs/Kaguya-sama (2019) OST/19.flac":           []byte("kg-2019"),
		"OSTs/Kaguya-sama (2020) OST/20.flac":           []byte("kg-2020"),
		"OSTs/Spy Fam OST (2022-06-22)/c1.flac":         []byte("spy-c1"),
		"OSTs/Spy Fam OST (2022-12-21)/c2.flac":         []byte("spy-c2"),
		"OSTs/Vinland Season 1 OST/v1.flac":             []byte("vin-s1"),
		"OSTs/Vinland Season 2 OST/v2.flac":             []byte("vin-s2"),
		"OSTs/Overlord (2015) OST/ov1.flac":             []byte("ov-s1"),
		"OSTs/Overlord II (2018) OST/ov2.flac":          []byte("ov-s2"),
	}
	dirs := map[string][]anitsu.FileInfo{
		"": {
			{Name: "OSTs", IsDirectory: true},
		},
		"OSTs": {
			{Name: "Re-Zero Season 1 OST", IsDirectory: true},
			{Name: "Re-Zero 2nd Season OST", IsDirectory: true},
			{Name: "Re-Zero Complete", IsDirectory: true},
			{Name: "Re-Zero Vocal Album", IsDirectory: true},
			{Name: "Kaguya-sama (2019) OST", IsDirectory: true},
			{Name: "Kaguya-sama (2020) OST", IsDirectory: true},
			{Name: "Spy Fam OST (2022-06-22)", IsDirectory: true},
			{Name: "Spy Fam OST (2022-12-21)", IsDirectory: true},
			{Name: "Vinland Season 1 OST", IsDirectory: true},
			{Name: "Vinland Season 2 OST", IsDirectory: true},
			{Name: "Overlord (2015) OST", IsDirectory: true},
			{Name: "Overlord II (2018) OST", IsDirectory: true},
		},
		"OSTs/Re-Zero Season 1 OST":             {{Name: "01.flac", Size: int64(len(tracks["OSTs/Re-Zero Season 1 OST/01.flac"]))}},
		"OSTs/Re-Zero 2nd Season OST":           {{Name: "02.flac", Size: int64(len(tracks["OSTs/Re-Zero 2nd Season OST/02.flac"]))}},
		"OSTs/Re-Zero Complete":                 {{Name: "Season 1", IsDirectory: true}, {Name: "Season 2", IsDirectory: true}},
		"OSTs/Re-Zero Complete/Season 1":        {{Name: "Disc 1", IsDirectory: true}},
		"OSTs/Re-Zero Complete/Season 1/Disc 1": {{Name: "03.flac", Size: int64(len(tracks["OSTs/Re-Zero Complete/Season 1/Disc 1/03.flac"]))}},
		"OSTs/Re-Zero Complete/Season 2":        {{Name: "04.flac", Size: int64(len(tracks["OSTs/Re-Zero Complete/Season 2/04.flac"]))}},
		"OSTs/Re-Zero Vocal Album":              {{Name: "05.flac", Size: int64(len(tracks["OSTs/Re-Zero Vocal Album/05.flac"]))}},
		"OSTs/Kaguya-sama (2019) OST":           {{Name: "19.flac", Size: int64(len(tracks["OSTs/Kaguya-sama (2019) OST/19.flac"]))}},
		"OSTs/Kaguya-sama (2020) OST":           {{Name: "20.flac", Size: int64(len(tracks["OSTs/Kaguya-sama (2020) OST/20.flac"]))}},
		"OSTs/Spy Fam OST (2022-06-22)":         {{Name: "c1.flac", Size: int64(len(tracks["OSTs/Spy Fam OST (2022-06-22)/c1.flac"]))}},
		"OSTs/Spy Fam OST (2022-12-21)":         {{Name: "c2.flac", Size: int64(len(tracks["OSTs/Spy Fam OST (2022-12-21)/c2.flac"]))}},
		"OSTs/Vinland Season 1 OST":             {{Name: "v1.flac", Size: int64(len(tracks["OSTs/Vinland Season 1 OST/v1.flac"]))}},
		"OSTs/Vinland Season 2 OST":             {{Name: "v2.flac", Size: int64(len(tracks["OSTs/Vinland Season 2 OST/v2.flac"]))}},
		"OSTs/Overlord (2015) OST":              {{Name: "ov1.flac", Size: int64(len(tracks["OSTs/Overlord (2015) OST/ov1.flac"]))}},
		"OSTs/Overlord II (2018) OST":           {{Name: "ov2.flac", Size: int64(len(tracks["OSTs/Overlord II (2018) OST/ov2.flac"]))}},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/files":
			p := strings.Trim(r.URL.Query().Get("path"), "/")
			if fs, ok := dirs[p]; ok {
				_ = json.NewEncoder(w).Encode(anitsu.DirectoryListing{Path: p, Files: fs})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case "/api/search":
			_ = json.NewEncoder(w).Encode(anitsu.SearchResponse{})
		case "/api/download":
			p := r.URL.Query().Get("path")
			if data, ok := tracks[p]; ok {
				w.Header().Set("Content-Length", strconv.Itoa(len(data)))
				_, _ = w.Write(data)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}
	cat := []catalog.Entry{
		{ID: 1, Name: "Re-Zero", Path: "Animes/Letra R", Title: "Re:Zero"},
		{ID: 2, Name: "Kaguya-sama", Path: "Animes/Letra K", Title: "Kaguya-sama", Year: &y2019},
		{ID: 3, Name: "Kaguya-sama 2nd Season", Path: "Animes/Letra K", Title: "Kaguya-sama 2nd Season", Year: &y2020},
		{ID: 4, Name: "Spy Fam", Path: "Animes/Letra S", Title: "Spy Fam"},
		{ID: 5, Name: "Vinland", Path: "Animes/Letra V", Title: "Vinland"},
	}

	// 1. Multi-season by season number + split multi-season OST container + general fallback.
	planRZ := transfer.BuildPlanWithExtras(context.Background(), []anitsu.RemoteFile{
		{RemotePath: "Animes/Letra R/Re-Zero/Season 1/ep01.mkv", Size: 100},
		{RemotePath: "Animes/Letra R/Re-Zero/Season 2/ep02.mkv", Size: 100},
	}, transfer.PlanExtrasOptions{Client: client, Catalog: cat, IncludeOST: true})
	relsRZ := make(map[string]bool)
	for _, it := range planRZ.Items {
		relsRZ[it.RelPath] = true
	}
	for _, want := range []string{
		"Re-Zero/Season 1/OST/01.flac",
		"Re-Zero/Season 1/OST/Disc 1/03.flac",
		"Re-Zero/Season 2/OST/02.flac",
		"Re-Zero/Season 2/OST/04.flac",
		"Re-Zero/OST/05.flac",
	} {
		if !relsRZ[want] {
			t.Fatalf("missing %q in Re-Zero plan: %+v", want, relsRZ)
		}
	}

	// 2. Selecting ONLY Season 2 places Season 2 OST into Re-Zero/Season 2/OST and excludes Season 1 OST.
	planRZ2 := transfer.BuildPlanWithExtras(context.Background(), []anitsu.RemoteFile{
		{RemotePath: "Animes/Letra R/Re-Zero/Season 2/ep02.mkv", Size: 100},
	}, transfer.PlanExtrasOptions{Client: client, Catalog: cat, IncludeOST: true})
	for _, it := range planRZ2.Items {
		if strings.Contains(it.RelPath, "01.flac") || strings.Contains(it.RelPath, "03.flac") {
			t.Fatalf("Season 2 selection must exclude Season 1 OST %q", it.RelPath)
		}
	}
	var sawS2OST bool
	for _, it := range planRZ2.Items {
		if it.RelPath == "Re-Zero/Season 2/OST/02.flac" {
			sawS2OST = true
		}
	}
	if !sawS2OST {
		t.Fatalf("expected Re-Zero/Season 2/OST/02.flac in Season 2-only plan: %+v", planRZ2.Items)
	}

	// 3. Catalog year enrichment routes year-labeled OSTs into Season 1 (2019) and Season 2 (2020).
	planKG := transfer.BuildPlanWithExtras(context.Background(), []anitsu.RemoteFile{
		{RemotePath: "Animes/Letra K/Kaguya-sama/Season 1/01.mkv", Size: 100},
		{RemotePath: "Animes/Letra K/Kaguya-sama/Season 2/01.mkv", Size: 100},
	}, transfer.PlanExtrasOptions{Client: client, Catalog: cat, IncludeOST: true})
	relsKG := make(map[string]bool)
	for _, it := range planKG.Items {
		relsKG[it.RelPath] = true
	}
	if !relsKG["Kaguya-sama/Season 1/OST/19.flac"] || !relsKG["Kaguya-sama/Season 2/OST/20.flac"] {
		t.Fatalf("expected catalog-year matched OSTs for Kaguya-sama: %+v", relsKG)
	}

	// 4. Same-year Cours matched by exact YYYY-MM date proximity.
	planSpy := transfer.BuildPlanWithExtras(context.Background(), []anitsu.RemoteFile{
		{RemotePath: "Animes/Letra S/Spy Fam/2022-04 - Part 1/01.mkv", Size: 100},
		{RemotePath: "Animes/Letra S/Spy Fam/2022-10 - Part 2/01.mkv", Size: 100},
	}, transfer.PlanExtrasOptions{Client: client, Catalog: cat, IncludeOST: true})
	relsSpy := make(map[string]bool)
	for _, it := range planSpy.Items {
		relsSpy[it.RelPath] = true
	}
	if !relsSpy["Spy Fam/2022-04 - Part 1/OST/c1.flac"] || !relsSpy["Spy Fam/2022-10 - Part 2/OST/c2.flac"] {
		t.Fatalf("expected same-year cour date matched OSTs for Spy Fam: %+v", relsSpy)
	}

	// 5. Date-only subfolders matched by chronological Season 1 / Season 2 OSTs.
	planVin := transfer.BuildPlanWithExtras(context.Background(), []anitsu.RemoteFile{
		{RemotePath: "Animes/Letra V/Vinland/[2019] TV/01.mkv", Size: 100},
		{RemotePath: "Animes/Letra V/Vinland/[2023] Sequel/01.mkv", Size: 100},
	}, transfer.PlanExtrasOptions{Client: client, Catalog: cat, IncludeOST: true})
	relsVin := make(map[string]bool)
	for _, it := range planVin.Items {
		relsVin[it.RelPath] = true
	}
	if !relsVin["Vinland/[2019] TV/OST/v1.flac"] || !relsVin["Vinland/[2023] Sequel/OST/v2.flac"] {
		t.Fatalf("expected chronological date->season OSTs for Vinland: %+v", relsVin)
	}

	// 6. Sibling containers via AttachExtrasForRoots & local disk DownloadExtrasOnly keep season OSTs separate.
	localRZ := filepath.Join(t.TempDir(), "Re-Zero")
	if err := os.MkdirAll(filepath.Join(localRZ, "Season 1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(localRZ, "Season 2"), 0o755); err != nil {
		t.Fatal(err)
	}
	outLocal := t.TempDir()
	saved, err := transfer.DownloadExtrasOnly(context.Background(), client, []string{
		paths.FormatLocalTarget(localRZ),
		"gdrive:Animes/Letra O/Overlord (2015)",
		"gdrive:Animes/Letra O/Overlord II (2018)",
	}, transfer.PlanExtrasOptions{
		Catalog:    cat,
		IncludeOST: true,
	}, transfer.LocalDownloadOptions{DestDir: outLocal, Threads: 2, Concurrency: 2})
	if err != nil {
		t.Fatalf("DownloadExtrasOnly multi-season failed: %v", err)
	}
	if saved < 6 {
		t.Fatalf("expected >= 6 OST files across local multi-season + sibling Overlord targets, got %d", saved)
	}
	for rel, want := range map[string]string{
		"Re-Zero/Season 1/OST/01.flac":    "rz-s1",
		"Re-Zero/Season 2/OST/02.flac":    "rz-s2",
		"Overlord (2015)/OST/ov1.flac":    "ov-s1",
		"Overlord II (2018)/OST/ov2.flac": "ov-s2",
	} {
		got, gerr := os.ReadFile(filepath.Join(outLocal, filepath.FromSlash(rel)))
		if gerr != nil || string(got) != want {
			t.Fatalf("multi-season DownloadExtrasOnly %s: err=%v got=%q want=%q", rel, gerr, got, want)
		}
	}
}

// Regression: when the loopback-HTTP re-encode attempt failed, the raw source
// was downloaded to <final>.src and probed locally. If that local probe said
// "skip" (already the target codec), a duplicated network branch ran again:
// with a now-working remote probe it downloaded the whole video a second time
// straight to the destination and returned, leaving the multi-GB .src behind.
func TestDownloadSkipAfterLocalProbeKeepsRawSourceWithoutRedownload(t *testing.T) {
	realFFmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	realFFprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not available")
	}
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh not available for ffmpeg/ffprobe wrappers")
	}

	// HEVC inside MP4: the native EBML fallback cannot read it, so the remote
	// decision depends on ffprobe over HTTP, which the wrappers below break.
	srcVideo := filepath.Join(t.TempDir(), "ep01.mp4")
	makeSyntheticTestVideo(t, srcVideo, "libx265")
	videoBytes, err := os.ReadFile(srcVideo)
	if err != nil {
		t.Fatal(err)
	}

	// ffmpeg refuses HTTP inputs (the loopback re-encode fails); ffprobe fails
	// its first two HTTP probes, then works (a transient network problem).
	binDir := t.TempDir()
	state := filepath.Join(binDir, "http-probes")
	ffmpegWrapper := "#!/bin/sh\nfor a in \"$@\"; do case \"$a\" in http://*) echo 'simulated HTTP input failure' >&2; exit 1;; esac; done\nexec " + strconv.Quote(realFFmpeg) + " \"$@\"\n"
	ffprobeWrapper := "#!/bin/sh\nfor a in \"$@\"; do case \"$a\" in http://*)\n" +
		"  n=$(cat " + strconv.Quote(state) + " 2>/dev/null || echo 0); n=$((n+1)); echo \"$n\" > " + strconv.Quote(state) + "\n" +
		"  if [ \"$n\" -le 2 ]; then echo 'simulated probe failure' >&2; exit 1; fi;;\n" +
		"esac; done\nexec " + strconv.Quote(realFFprobe) + " \"$@\"\n"
	for name, body := range map[string]string{"ffmpeg": ffmpegWrapper, "ffprobe": ffprobeWrapper} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	const remote = "Animes/Letra S/Show/ep01.mp4"
	srv := mockAnitsuServer(map[string][]byte{remote: videoBytes}, true)
	defer srv.Close()
	client, _ := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")

	out := t.TempDir()
	err = transfer.DownloadLocal(context.Background(), client, paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: remote, Size: int64(len(videoBytes))},
	}), transfer.LocalDownloadOptions{
		DestDir: out,
		Threads: 2,
		Reencode: transfer.ReencodeOptions{
			Enabled:    true,
			Bin:        filepath.Join(binDir, "ffmpeg"),
			HTTPInput:  true,
			VideoCodec: "libx265",
			Preset:     "ultrafast",
			AudioCodec: "copy",
		},
	})
	if err != nil {
		t.Fatalf("DownloadLocal: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(out, "Show", "ep01.mp4"))
	if err != nil || !bytes.Equal(got, videoBytes) {
		t.Fatalf("expected the original HEVC video kept as Show/ep01.mp4 (err=%v)", err)
	}
	_ = filepath.WalkDir(out, func(p string, d os.DirEntry, werr error) error {
		if werr == nil && !d.IsDir() && (strings.HasSuffix(p, ".src") || strings.HasSuffix(p, ".part")) {
			t.Errorf("leftover temporary file after skip: %s", p)
		}
		return nil
	})
}

type countingResponseWriter struct {
	http.ResponseWriter
	n *atomic.Int64
}

func (c countingResponseWriter) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	c.n.Add(int64(n))
	return n, err
}

// A crash mid-way through a parallel download leaves a pre-sized .part plus
// its .part.state. The next run must resume from the recorded segment offsets,
// fetch only the missing bytes, and produce a byte-identical file.
func TestParallelDownloadResumesFromPartState(t *testing.T) {
	const total = 512 * 1024
	data := make([]byte, total)
	for i := range data {
		data[i] = byte((i*31 + 7) % 251)
	}
	const remote = "Animes/Letra S/Show/ep01.mkv"
	inner := mockAnitsuServer(map[string][]byte{remote: data}, true)
	defer inner.Close()
	var (
		served    atomic.Int64
		minStart  atomic.Int64
		rangeReqs atomic.Int64
	)
	minStart.Store(total)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if spec, ok := strings.CutPrefix(r.Header.Get("Range"), "bytes="); ok {
			lo, _, _ := strings.Cut(spec, "-")
			if start, err := strconv.ParseInt(lo, 10, 64); err == nil {
				rangeReqs.Add(1)
				for cur := minStart.Load(); start < cur && !minStart.CompareAndSwap(cur, start); cur = minStart.Load() {
				}
			}
		}
		inner.Config.Handler.ServeHTTP(countingResponseWriter{w, &served}, r)
	}))
	defer srv.Close()
	client, _ := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")

	out := t.TempDir()
	dest := filepath.Join(out, "Show", "ep01.mkv")
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		t.Fatal(err)
	}
	// Segment 0 finished, segment 1 got 100 KiB in before the "crash"; the
	// rest of the pre-sized file is still zero holes.
	const seg1Done = 100 * 1024
	part := make([]byte, total)
	copy(part[:total/2], data[:total/2])
	copy(part[total/2:total/2+seg1Done], data[total/2:total/2+seg1Done])
	if err := os.WriteFile(dest+".part", part, 0o644); err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{"total":%d,"segments":[{"start":0,"end":%d,"done":%d},{"start":%d,"end":%d,"done":%d}]}`,
		total, total/2-1, total/2, total/2, total-1, seg1Done)
	if err := os.WriteFile(dest+".part.state", []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}

	err := transfer.DownloadLocal(context.Background(), client, paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: remote, Size: total},
	}), transfer.LocalDownloadOptions{DestDir: out, Threads: 2, MinPartSize: 64 * 1024})
	if err != nil {
		t.Fatalf("DownloadLocal resume: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("resumed file differs from source (err=%v)", err)
	}
	// Only the missing bytes may be asked for. The second connection may split
	// them with the first (work stealing), and over loopback the first one's
	// reply past the split is already sent by then, so the byte count can
	// exceed the missing bytes, but no request may reach into finished ones.
	missingFrom := int64(total/2 + seg1Done)
	if rangeReqs.Load() == 0 || minStart.Load() < missingFrom {
		t.Fatalf("resume requested from offset %d (%d range requests), want only offsets >= %d", minStart.Load(), rangeReqs.Load(), missingFrom)
	}
	if want := int64(total/2 - seg1Done); served.Load() < want || served.Load() > 2*want {
		t.Fatalf("resume fetched %d bytes, want the %d missing ones (at most twice that with a split)", served.Load(), want)
	}
	for _, leftover := range []string{dest + ".part", dest + ".part.state"} {
		if _, err := os.Stat(leftover); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed after completion (stat err=%v)", filepath.Base(leftover), err)
		}
	}
}

// The ffmpeg/ffprobe HTTP input must serve the bytes at the offset asked for.
// An upstream that ignores Range sends the file from byte 0, so skip forward
// to the offset; a ranged reply from another offset must fail instead of being
// served as the bytes asked for.
func TestRemoteHTTPInputServesTheRequestedOffset(t *testing.T) {
	payload := make([]byte, 1<<20)
	for i := range payload {
		payload[i] = byte(i % 251)
	}
	var wrongStart atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/download" {
			http.NotFound(w, r)
			return
		}
		if wrongStart.Load() {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
		} else {
			w.WriteHeader(http.StatusOK) // ignores Range
		}
		_, _ = w.Write(payload)
	}))
	defer srv.Close()
	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}
	mediaURL, closeFn, err := transfer.StartRemoteHTTPInput(context.Background(), client, "Animes/Letra S/Show/ep01.mkv", int64(len(payload)))
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()

	// Far enough that the input opens a new upstream request at the offset.
	const off = 600_000
	fetch := func() []byte {
		req, err := http.NewRequest(http.MethodGet, mediaURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", off))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body) // a failed upstream cuts the reply short
		return body
	}

	if got := fetch(); !bytes.Equal(got, payload[off:]) {
		t.Errorf("upstream ignoring Range: got %d bytes that are not payload[%d:] (%d bytes)", len(got), off, len(payload)-off)
	}
	wrongStart.Store(true)
	if got := fetch(); !bytes.HasPrefix(payload[off:], got) {
		t.Errorf("upstream answering from another offset: served %d bytes that are not payload[%d:]", len(got), off)
	}
}

// Closing an HTTP input must end its goroutines instead of leaving one waiting
// on the caller's context: restore and upload open an input per video under
// one long-lived context.
func TestHTTPInputCloseEndsItsGoroutines(t *testing.T) {
	inputGoroutines := func() int {
		buf := make([]byte, 4<<20)
		n := runtime.Stack(buf, true)
		count := 0
		for _, g := range strings.Split(string(buf[:n]), "\n\n") {
			if strings.Contains(g, "transfer.StartHTTPReadSeekerServer") {
				count++
			}
		}
		return count
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	payload := []byte("video")
	open := func(context.Context) (io.ReadSeeker, error) { return bytes.NewReader(payload), nil }

	const inputs = 20
	for i := 0; i < inputs; i++ {
		_, closeFn, err := transfer.StartHTTPReadSeekerServer(ctx, "ep.mkv", int64(len(payload)), open)
		if err != nil {
			t.Fatal(err)
		}
		closeFn()
	}
	deadline := time.Now().Add(5 * time.Second)
	for inputGoroutines() > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if left := inputGoroutines(); left > 0 {
		t.Fatalf("%d goroutines of %d closed HTTP inputs still running while their context lives on", left, inputs)
	}
}
