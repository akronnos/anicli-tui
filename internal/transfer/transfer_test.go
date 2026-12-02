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
