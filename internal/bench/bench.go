package bench

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/childproc"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

type Measurement struct {
	Name       string
	Bytes      int64
	Duration   time.Duration
	MBPerSec   float64
	Note       string
	Parameters map[string]string
}

type OfflineReport struct {
	CryptoResults   []Measurement
	DownloadResults []Measurement
	StreamResults   []Measurement
	RcloneResult    *Measurement
	BestThreads     int
	BestRAMMB       int
}

type LiveReport struct {
	DownloadMB         int
	UploadMB           int
	AnitsuResults      []Measurement
	RcloneDriveResults []Measurement
	RecommendedThreads int
	RecommendedChunk   string
}

type LiveOptions struct {
	Client      *anitsu.Client
	RemoteFile  string
	RemoteDir   string
	RcloneBin   string
	RcloneFlags []string
	DownloadMB  int // sample size for Anitsu download test (default 64)
	UploadMB    int // sample size for rclone upload test (default 64)
	ChunkSizeMB int // Range chunk size in MiB for download test (default 4)
	OnStep      func(string)
}

// CandidateDriveChunks returns Google Drive chunk sizes that are meaningful
// for an upload sample of uploadMB MiB (never testing chunk sizes larger than
// the sample itself, where --drive-chunk-size would have zero effect).
func CandidateDriveChunks(uploadMB int) []string {
	switch {
	case uploadMB >= 256:
		return []string{"32M", "64M", "128M", "256M"}
	case uploadMB >= 128:
		return []string{"32M", "64M", "128M"}
	case uploadMB >= 64:
		return []string{"16M", "32M", "64M"}
	case uploadMB >= 32:
		return []string{"8M", "16M", "32M"}
	default:
		return []string{"8M", "16M"}
	}
}

// PickBestThreads picks the lowest thread count whose throughput is within 5%
// of the peak rate (avoiding unnecessary concurrency from small network jitter).
func PickBestThreads(threads []int, rates []float64) int {
	bestRate := 0.0
	for _, r := range rates {
		if r > bestRate {
			bestRate = r
		}
	}
	if bestRate <= 0 {
		return 0
	}
	threshold := bestRate * 0.95
	for i, r := range rates {
		if i < len(threads) && r >= threshold {
			return threads[i]
		}
	}
	return threads[0]
}

// PickBestChunk picks the smallest drive chunk size whose throughput is within
// 5% of the peak rate (minimizing RAM usage and inter-chunk pause windows).
func PickBestChunk(chunks []string, rates []float64) string {
	bestRate := 0.0
	for _, r := range rates {
		if r > bestRate {
			bestRate = r
		}
	}
	if bestRate <= 0 {
		return ""
	}
	threshold := bestRate * 0.95
	for i, r := range rates {
		if i < len(chunks) && r >= threshold {
			return chunks[i]
		}
	}
	return chunks[0]
}

// RunOffline benchmarks pure AES-256-CBC throughput, local HTTP Range parallel
// download, zero-disk RAM-ring streaming (HTTP -> tar -> AES-256-CBC), and
// local `rclone rcat` pipe throughput. Never touches live internet services.
func RunOffline(ctx context.Context, sizeMB int, rcloneBin string, onStep func(string)) (OfflineReport, error) {
	if sizeMB < 4 {
		sizeMB = 4
	}
	if rcloneBin == "" {
		rcloneBin = "rclone"
	}
	totalBytes := int64(sizeMB) * 1024 * 1024
	payload := makePatternData(totalBytes)
	const pass = "bench-secret-password"

	var rep OfflineReport

	// 1. Pure OpenSSL AES-256-CBC streaming throughput across write chunk sizes.
	for _, bufKB := range []int{64, 256, 1024} {
		if onStep != nil {
			onStep(i18n.F("AES-256-CBC benchmark (buffer %d KiB)...", bufKB))
		}
		start := time.Now()
		ew, err := crypto.NewEncryptWriter(io.Discard, pass)
		if err != nil {
			return rep, err
		}
		step := bufKB * 1024
		for off := 0; off < len(payload); off += step {
			end := off + step
			if end > len(payload) {
				end = len(payload)
			}
			if _, err := ew.Write(payload[off:end]); err != nil {
				return rep, err
			}
		}
		if err := ew.Close(); err != nil {
			return rep, err
		}
		dur := time.Since(start)
		rep.CryptoResults = append(rep.CryptoResults, Measurement{
			Name:     fmt.Sprintf("AES-256-CBC (%d KiB)", bufKB),
			Bytes:    totalBytes,
			Duration: dur,
			MBPerSec: mbps(totalBytes, dur),
		})
	}

	// Spin up local high-speed Range-capable HTTP server.
	srv := NewRangeMockServer(payload, 0)
	defer srv.Close()

	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=bench")
	if err != nil {
		return rep, err
	}

	tmpDir, err := os.MkdirTemp("", "anicli-bench-*")
	if err != nil {
		return rep, err
	}
	defer os.RemoveAll(tmpDir)

	// 2. Local parallel HTTP Range download across thread counts.
	bestDLRate := 0.0
	rep.BestThreads = 4
	for _, threads := range []int{1, 2, 4, 8} {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		if onStep != nil {
			onStep(i18n.F("HTTP Range download benchmark (%d threads)...", threads))
		}
		destDir := filepath.Join(tmpDir, fmt.Sprintf("dl-%d", threads))
		plan := paths.BuildPlan([]paths.PlannedItem{
			{RemotePath: "Animes/Bench/video.mkv", Size: totalBytes},
		})
		start := time.Now()
		err := transfer.DownloadLocal(ctx, client, plan, transfer.LocalDownloadOptions{
			DestDir:     destDir,
			Threads:     threads,
			Concurrency: 1,
			MinPartSize: 1 * 1024 * 1024,
			Force:       true,
		})
		if err != nil {
			return rep, err
		}
		dur := time.Since(start)
		rate := mbps(totalBytes, dur)
		if rate > bestDLRate {
			bestDLRate = rate
			rep.BestThreads = threads
		}
		rep.DownloadResults = append(rep.DownloadResults, Measurement{
			Name:     fmt.Sprintf("HTTP Range WriteAt (%dT)", threads),
			Bytes:    totalBytes,
			Duration: dur,
			MBPerSec: rate,
		})
		_ = os.RemoveAll(destDir)
	}

	// 3. Zero-disk RAM-ring streaming (HTTP Range -> OrderedRangeReader -> tar -> AES-256-CBC).
	bestStreamRate := 0.0
	rep.BestRAMMB = 64
	streamConfigs := [][2]int{{1, 16}, {4, 32}, {8, 64}}
	for _, cfg := range streamConfigs {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		threads, ramMB := cfg[0], cfg[1]
		if onStep != nil {
			onStep(i18n.F("RAM stream benchmark (%dT, %d MiB RAM)...", threads, ramMB))
		}
		plan := paths.BuildPlan([]paths.PlannedItem{
			{RemotePath: "Animes/Bench/video.mkv", Size: totalBytes},
		})
		start := time.Now()
		err := transfer.StreamPlanToWriter(ctx, client, plan, io.Discard, time.Now().UTC().Truncate(time.Second), transfer.StreamOptions{
			Password:    pass,
			Threads:     threads,
			ChunkSizeMB: 2,
			RAMBufferMB: ramMB,
		}, nil)
		if err != nil {
			return rep, err
		}
		dur := time.Since(start)
		rate := mbps(totalBytes, dur)
		if rate > bestStreamRate {
			bestStreamRate = rate
			rep.BestRAMMB = ramMB
		}
		rep.StreamResults = append(rep.StreamResults, Measurement{
			Name:     fmt.Sprintf("Stream tar+AES (%dT / %dM RAM)", threads, ramMB),
			Bytes:    totalBytes,
			Duration: dur,
			MBPerSec: rate,
		})
	}

	// 4. End-to-end local rclone rcat pipe throughput if rclone is installed.
	if _, err := exec.LookPath(rcloneBin); err == nil {
		if onStep != nil {
			onStep(i18n.T("End-to-end benchmark with rclone rcat to a local folder..."))
		}
		rcloneDir := filepath.Join(tmpDir, "rclone-out")
		_ = os.MkdirAll(rcloneDir, 0o755)
		plan := paths.BuildPlan([]paths.PlannedItem{
			{RemotePath: "Animes/Bench/video.mkv", Size: totalBytes},
		})
		start := time.Now()
		res, err := transfer.StreamToRemote(ctx, client, plan, transfer.StreamOptions{
			RemoteDir:      rcloneDir,
			ContainerName:  "bench-test",
			Password:       pass,
			Threads:        4,
			ChunkSizeMB:    2,
			RAMBufferMB:    32,
			DriveChunkSize: "64M",
			RcloneBin:      rcloneBin,
		})
		if err == nil {
			dur := time.Since(start)
			m := Measurement{
				Name:     "Stream + rclone rcat (local)",
				Bytes:    res.CipherBytes,
				Duration: dur,
				MBPerSec: mbps(res.CipherBytes, dur),
			}
			rep.RcloneResult = &m
		}
	}

	return rep, nil
}

// RunLive benchmarks real Anitsu download concurrency (with TLS/TCP warm-up)
// and/or real Google Drive rclone rcat upload chunk sizes, measuring pure upload
// duration (excluding cleanup) and auto-deleting temp remote files afterwards.
func RunLive(ctx context.Context, opts LiveOptions) (LiveReport, error) {
	dlMB := opts.DownloadMB
	if dlMB < 8 {
		dlMB = 64
	}
	upMB := opts.UploadMB
	if upMB < 8 {
		upMB = dlMB
	}
	rcloneBin := opts.RcloneBin
	if rcloneBin == "" {
		rcloneBin = "rclone"
	}
	onStep := opts.OnStep

	rep := LiveReport{
		DownloadMB: dlMB,
		UploadMB:   upMB,
	}

	// A. Real Anitsu parallel Range download sample (if authenticated client + file available).
	if opts.Client != nil && strings.TrimSpace(opts.RemoteFile) != "" {
		pr, err := opts.Client.Probe(ctx, opts.RemoteFile)
		if err != nil {
			return rep, i18n.Errorf("probe test file %q: %w", opts.RemoteFile, err)
		}
		window := int64(dlMB) * 1024 * 1024
		if pr.Total < window {
			window = pr.Total
		}
		rep.DownloadMB = int(window / (1024 * 1024))
		if rep.DownloadMB < 1 && window > 0 {
			rep.DownloadMB = 1
		}

		// Warm up DNS + TLS handshake before timing 1T so low thread counts aren't unfairly penalized.
		warmBytes := int64(2 * 1024 * 1024)
		if window < warmBytes {
			warmBytes = window
		}
		if warmBytes > 0 {
			if onStep != nil {
				onStep(i18n.T("Warming up the Anitsu connection (2 MiB)..."))
			}
			wrr := transfer.NewOrderedRangeReader(ctx, opts.Client, opts.RemoteFile, warmBytes, 1, warmBytes, 8*1024*1024, nil)
			_, _ = io.Copy(io.Discard, wrr)
			_ = wrr.Close()
		}

		// Pick realistic chunk size while ensuring even 8T has multiple chunks to stay busy.
		chunkMB := opts.ChunkSizeMB
		if chunkMB <= 0 {
			chunkMB = 4
		}
		chunkBytes := int64(chunkMB) * 1024 * 1024
		if maxChunk := window / 8; maxChunk < chunkBytes {
			chunkBytes = maxChunk
		}
		if chunkBytes < 1*1024*1024 {
			chunkBytes = 1 * 1024 * 1024
		}
		if chunkBytes > 8*1024*1024 {
			chunkBytes = 8 * 1024 * 1024
		}

		threadCounts := []int{1, 2, 4, 6, 8}
		rates := make([]float64, 0, len(threadCounts))
		for _, threads := range threadCounts {
			if ctx.Err() != nil {
				return rep, ctx.Err()
			}
			if onStep != nil {
				onStep(i18n.F("Anitsu live (%d MiB, %d threads, %d MiB blocks)...", rep.DownloadMB, threads, chunkBytes/(1024*1024)))
			}
			ramBudget := int64(threads) * chunkBytes * 2
			if ramBudget < 64*1024*1024 {
				ramBudget = 64 * 1024 * 1024
			}
			start := time.Now()
			rr := transfer.NewOrderedRangeReader(ctx, opts.Client, opts.RemoteFile, window, threads, chunkBytes, ramBudget, nil)
			n, copyErr := io.Copy(io.Discard, rr)
			_ = rr.Close()
			if copyErr != nil {
				return rep, i18n.Errorf("live download (%d threads): %w", threads, copyErr)
			}
			dur := time.Since(start)
			rate := mbps(n, dur)
			rates = append(rates, rate)
			rep.AnitsuResults = append(rep.AnitsuResults, Measurement{
				Name:     fmt.Sprintf("Anitsu Download (%dT)", threads),
				Bytes:    n,
				Duration: dur,
				MBPerSec: rate,
			})
		}
		rep.RecommendedThreads = PickBestThreads(threadCounts, rates)
	}

	// B. Real rclone Google Drive chunk-size upload test (auto-cleans temp file AFTER stopping timer).
	if strings.TrimSpace(opts.RemoteDir) != "" {
		if _, err := exec.LookPath(rcloneBin); err != nil {
			return rep, i18n.Errorf("rclone not found: %w", err)
		}
		testBytes := int64(upMB) * 1024 * 1024
		payload := makePatternData(testBytes)
		chunks := CandidateDriveChunks(upMB)
		rates := make([]float64, 0, len(chunks))

		for _, chunk := range chunks {
			if ctx.Err() != nil {
				return rep, ctx.Err()
			}
			if onStep != nil {
				onStep(i18n.F("rclone live upload (%d MiB, chunk %s)...", upMB, chunk))
			}
			name := fmt.Sprintf(".anicli-bench-%d-%s.tar.enc", time.Now().UnixNano(), chunk)
			target := transfer.JoinRclonePath(opts.RemoteDir, name)

			modTime := time.Now().UTC().Truncate(time.Second)
			tarSize := int64(512) + ((testBytes+511)/512)*512 + 1024
			cipherSize := crypto.EncryptedSize(tarSize)

			var extraFlags []string
			for _, f := range opts.RcloneFlags {
				if !strings.HasPrefix(f, "--drive-chunk-size") {
					extraFlags = append(extraFlags, f)
				}
			}
			args := []string{
				"rcat",
				"--size", strconv.FormatInt(cipherSize, 10),
				"--drive-chunk-size", chunk,
			}
			args = append(args, extraFlags...)
			args = append(args, target)

			cmd := exec.CommandContext(ctx, rcloneBin, args...)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			pr, pw := io.Pipe()
			cmd.Stdin = pr

			start := time.Now()
			if err := childproc.Start(cmd); err != nil {
				_ = pr.Close()
				_ = pw.Close()
				return rep, i18n.Errorf("start rclone: %w", err)
			}

			var werr error
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				bw := bufio.NewWriterSize(pw, 1024*1024)
				ew, err := crypto.NewEncryptWriter(bw, "live-bench-temp")
				if err != nil {
					werr = err
					_ = pw.CloseWithError(err)
					return
				}
				tw := tar.NewWriter(ew)
				err = tw.WriteHeader(&tar.Header{
					Name:     "bench/sample.bin",
					Mode:     0o644,
					Size:     testBytes,
					ModTime:  modTime,
					Typeflag: tar.TypeReg,
					Format:   tar.FormatUSTAR,
				})
				if err == nil {
					_, err = tw.Write(payload)
				}
				if err == nil {
					err = tw.Close()
				}
				if err == nil {
					err = ew.Close()
				}
				if err == nil {
					err = bw.Flush()
				}
				werr = err
				if err != nil {
					_ = pw.CloseWithError(err)
				} else {
					_ = pw.Close()
				}
			}()

			cmdErr := cmd.Wait()
			_ = pr.Close()
			wg.Wait()
			// Stop timer BEFORE remote cleanup so deletefile latency never corrupts upload throughput!
			dur := time.Since(start)

			// Delete with the flags the upload used: one such as --config
			// decides which remote the target names.
			delArgs := append([]string{"deletefile"}, extraFlags...)
			_ = childproc.Run(exec.CommandContext(context.Background(), rcloneBin, append(delArgs, "--drive-use-trash=false", target)...))

			if werr != nil {
				return rep, werr
			}
			if cmdErr != nil {
				return rep, i18n.Errorf("rclone upload chunk %s failed: %w (%s)", chunk, cmdErr, strings.TrimSpace(stderr.String()))
			}
			rate := mbps(cipherSize, dur)
			rates = append(rates, rate)
			rep.RcloneDriveResults = append(rep.RcloneDriveResults, Measurement{
				Name:     fmt.Sprintf("rclone upload (%s)", chunk),
				Bytes:    cipherSize,
				Duration: dur,
				MBPerSec: rate,
			})
		}
		rep.RecommendedChunk = PickBestChunk(chunks, rates)
	}

	return rep, nil
}

// NewRangeMockServer starts an in-memory HTTP server matching Anitsu's
// `/api/download` endpoint (supporting Range requests + optional per-request latency).
func NewRangeMockServer(data []byte, latency time.Duration) *httptest.Server {
	total := int64(len(data))
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if latency > 0 {
			time.Sleep(latency)
		}
		rng := r.Header.Get("Range")
		if strings.HasPrefix(rng, "bytes=") {
			spec := strings.TrimPrefix(rng, "bytes=")
			a, b, _ := strings.Cut(spec, "-")
			start, _ := strconv.ParseInt(strings.TrimSpace(a), 10, 64)
			end := total - 1
			if strings.TrimSpace(b) != "" {
				if parsed, err := strconv.ParseInt(strings.TrimSpace(b), 10, 64); err == nil && parsed < total {
					end = parsed
				}
			}
			if start < 0 || start > end || start >= total {
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				return
			}
			slice := data[start : end+1]
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
			w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(slice)
			return
		}
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}))
}

func makePatternData(n int64) []byte {
	b := make([]byte, n)
	var x uint64 = 0x9e3779b97f4a7c15
	for i := 0; i < len(b); i += 8 {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		remain := len(b) - i
		if remain >= 8 {
			b[i] = byte(x)
			b[i+1] = byte(x >> 8)
			b[i+2] = byte(x >> 16)
			b[i+3] = byte(x >> 24)
			b[i+4] = byte(x >> 32)
			b[i+5] = byte(x >> 40)
			b[i+6] = byte(x >> 48)
			b[i+7] = byte(x >> 56)
		} else {
			for j := 0; j < remain; j++ {
				b[i+j] = byte(x >> (8 * j))
			}
		}
	}
	return b
}

func mbps(bytes int64, dur time.Duration) float64 {
	if dur <= 0 {
		return 0
	}
	return (float64(bytes) / (1024 * 1024)) / dur.Seconds()
}
