package bench

import (
	"archive/tar"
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
	"anicli-tui/internal/crypto"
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
	AnitsuResults      []Measurement
	RcloneDriveResults []Measurement
	RecommendedThreads int
	RecommendedChunk   string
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
			onStep(fmt.Sprintf("Benchmark AES-256-CBC (buffer %d KiB)...", bufKB))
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
			onStep(fmt.Sprintf("Benchmark download HTTP Range (%d threads)...", threads))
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
			onStep(fmt.Sprintf("Benchmark stream RAM (%dT, %d MiB RAM)...", threads, ramMB))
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
			onStep("Benchmark fim-a-fim com rclone rcat local...")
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

// RunLive benchmarks real Anitsu download concurrency (sample range window)
// and/or real Google Drive rclone rcat upload chunk sizes, cleaning up temp
// remote files automatically.
func RunLive(
	ctx context.Context,
	client *anitsu.Client,
	remoteFile string,
	remoteDir string,
	rcloneBin string,
	sampleMB int,
	onStep func(string),
) (LiveReport, error) {
	if sampleMB < 4 {
		sampleMB = 16
	}
	if rcloneBin == "" {
		rcloneBin = "rclone"
	}
	var rep LiveReport

	// A. Real Anitsu parallel Range download sample (if authenticated client + file available).
	if client != nil && strings.TrimSpace(remoteFile) != "" {
		pr, err := client.Probe(ctx, remoteFile)
		if err != nil {
			return rep, fmt.Errorf("probe arquivo de teste %q: %w", remoteFile, err)
		}
		window := int64(sampleMB) * 1024 * 1024
		if pr.Total < window {
			window = pr.Total
		}
		bestRate := 0.0
		for _, threads := range []int{1, 2, 4, 6, 8} {
			if ctx.Err() != nil {
				return rep, ctx.Err()
			}
			if onStep != nil {
				onStep(fmt.Sprintf("Anitsu live (%d MiB, %d threads)...", window/(1024*1024), threads))
			}
			start := time.Now()
			rr := transfer.NewOrderedRangeReader(ctx, client, remoteFile, window, threads, 2*1024*1024, 32*1024*1024, nil)
			n, copyErr := io.Copy(io.Discard, rr)
			_ = rr.Close()
			if copyErr != nil {
				return rep, fmt.Errorf("download live (%d threads): %w", threads, copyErr)
			}
			dur := time.Since(start)
			rate := mbps(n, dur)
			if rate > bestRate {
				bestRate = rate
				rep.RecommendedThreads = threads
			}
			rep.AnitsuResults = append(rep.AnitsuResults, Measurement{
				Name:     fmt.Sprintf("Anitsu Download (%dT)", threads),
				Bytes:    n,
				Duration: dur,
				MBPerSec: rate,
			})
		}
	}

	// B. Real rclone Google Drive chunk-size upload test (auto-cleans temp file).
	if strings.TrimSpace(remoteDir) != "" {
		if _, err := exec.LookPath(rcloneBin); err != nil {
			return rep, fmt.Errorf("rclone não encontrado: %w", err)
		}
		testBytes := int64(sampleMB) * 1024 * 1024
		payload := makePatternData(testBytes)
		bestRate := 0.0

		for _, chunk := range []string{"32M", "64M", "128M", "256M"} {
			if ctx.Err() != nil {
				return rep, ctx.Err()
			}
			if onStep != nil {
				onStep(fmt.Sprintf("rclone upload live (%d MiB, chunk %s)...", sampleMB, chunk))
			}
			name := fmt.Sprintf(".anicli-bench-%d-%s.tar.enc", time.Now().UnixNano(), chunk)
			target := transfer.JoinRclonePath(remoteDir, name)

			// Encrypt payload in memory into a small tar stream via pipe
			modTime := time.Now().UTC().Truncate(time.Second)
			tarSize := int64(512) + ((testBytes+511)/512)*512 + 1024
			cipherSize := crypto.EncryptedSize(tarSize)

			cmd := exec.CommandContext(ctx, rcloneBin, "rcat",
				"--size", strconv.FormatInt(cipherSize, 10),
				"--drive-chunk-size", chunk,
				target,
			)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			pr, pw := io.Pipe()
			cmd.Stdin = pr

			start := time.Now()
			if err := cmd.Start(); err != nil {
				_ = pr.Close()
				_ = pw.Close()
				return rep, fmt.Errorf("iniciar rclone: %w", err)
			}

			var werr error
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				ew, err := crypto.NewEncryptWriter(pw, "live-bench-temp")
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

			// Always delete the temporary remote test file.
			_ = exec.CommandContext(context.Background(), rcloneBin, "deletefile", target).Run()

			if werr != nil {
				return rep, werr
			}
			if cmdErr != nil {
				return rep, fmt.Errorf("rclone upload chunk %s falhou: %w (%s)", chunk, cmdErr, strings.TrimSpace(stderr.String()))
			}
			dur := time.Since(start)
			rate := mbps(cipherSize, dur)
			if rate > bestRate {
				bestRate = rate
				rep.RecommendedChunk = chunk
			}
			rep.RcloneDriveResults = append(rep.RcloneDriveResults, Measurement{
				Name:     fmt.Sprintf("rclone upload (%s)", chunk),
				Bytes:    cipherSize,
				Duration: dur,
				MBPerSec: rate,
			})
		}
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
