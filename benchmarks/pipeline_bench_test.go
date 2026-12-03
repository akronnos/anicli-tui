package benchmarks

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/bench"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

func makeBenchData(size int) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte((i*31 + 17) & 0xff)
	}
	return b
}

// BenchmarkOpenSSLAES256CBC measures pure OpenSSL-compatible AES-256-CBC
// streaming encryption throughput across write chunk sizes.
func BenchmarkOpenSSLAES256CBC(b *testing.B) {
	const totalBytes = 32 * 1024 * 1024
	payload := makeBenchData(totalBytes)

	for _, bufKB := range []int{64, 256, 1024} {
		b.Run(fmt.Sprintf("buf_%dKiB", bufKB), func(b *testing.B) {
			b.SetBytes(totalBytes)
			b.ResetTimer()
			step := bufKB * 1024
			for i := 0; i < b.N; i++ {
				ew, err := crypto.NewEncryptWriter(io.Discard, "bench-password")
				if err != nil {
					b.Fatal(err)
				}
				for off := 0; off < len(payload); off += step {
					end := off + step
					if end > len(payload) {
						end = len(payload)
					}
					if _, err := ew.Write(payload[off:end]); err != nil {
						b.Fatal(err)
					}
				}
				if err := ew.Close(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkTarEncryptStream measures uncompressed tar + AES-256-CBC streaming throughput.
func BenchmarkTarEncryptStream(b *testing.B) {
	const totalBytes = 32 * 1024 * 1024
	payload := makeBenchData(totalBytes)
	b.SetBytes(totalBytes)
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		ew, err := crypto.NewEncryptWriter(io.Discard, "bench-password")
		if err != nil {
			b.Fatal(err)
		}
		tw := tar.NewWriter(ew)
		if err := tw.WriteHeader(&tar.Header{
			Name:     "Re-Zero/Season 1/ep01.mkv",
			Mode:     0o644,
			Size:     totalBytes,
			ModTime:  time.Unix(1700000000, 0),
			Typeflag: tar.TypeReg,
		}); err != nil {
			b.Fatal(err)
		}
		if _, err := tw.Write(payload); err != nil {
			b.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			b.Fatal(err)
		}
		if err := ew.Close(); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkParallelRangeDownload benchmarks local WriteAt HTTP Range download
// across thread counts (1, 2, 4, 8).
func BenchmarkParallelRangeDownload(b *testing.B) {
	const totalBytes = 16 * 1024 * 1024
	payload := makeBenchData(totalBytes)
	srv := bench.NewRangeMockServer(payload, 0)
	defer srv.Close()

	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=bench")
	if err != nil {
		b.Fatal(err)
	}
	plan := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: "Animes/Bench/ep01.mkv", Size: totalBytes},
	})

	for _, threads := range []int{1, 2, 4, 8} {
		b.Run(fmt.Sprintf("threads_%d", threads), func(b *testing.B) {
			destDir := b.TempDir()
			b.SetBytes(totalBytes)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				err := transfer.DownloadLocal(context.Background(), client, plan, transfer.LocalDownloadOptions{
					DestDir:     destDir,
					Threads:     threads,
					Concurrency: 1,
					MinPartSize: 1 * 1024 * 1024,
					Force:       true,
				})
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkOrderedRAMRingStream benchmarks the full zero-disk pipeline:
// local HTTP Range -> parallel bounded-RAM ring -> tar -> OpenSSL AES-256-CBC.
func BenchmarkOrderedRAMRingStream(b *testing.B) {
	const totalBytes = 16 * 1024 * 1024
	payload := makeBenchData(totalBytes)
	srv := bench.NewRangeMockServer(payload, 0)
	defer srv.Close()

	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=bench")
	if err != nil {
		b.Fatal(err)
	}
	plan := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: "Animes/Bench/ep01.mkv", Size: totalBytes},
	})
	modTime := time.Unix(1700000000, 0)

	for _, cfg := range [][2]int{{1, 16}, {4, 32}, {8, 64}} {
		threads, ramMB := cfg[0], cfg[1]
		b.Run(fmt.Sprintf("T%d_RAM%dMiB", threads, ramMB), func(b *testing.B) {
			b.SetBytes(totalBytes)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				err := transfer.StreamPlanToWriter(context.Background(), client, plan, io.Discard, modTime, transfer.StreamOptions{
					Password:    "bench-password",
					Threads:     threads,
					ChunkSizeMB: 2,
					RAMBufferMB: ramMB,
				}, nil)
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkEndToEndRcloneRcat measures the entire pipeline into real `rclone rcat`
// targeting a local temp directory (verifies zero-disk pipe + rclone overhead).
func BenchmarkEndToEndRcloneRcat(b *testing.B) {
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		b.Skip("rclone not installed")
	}
	const totalBytes = 16 * 1024 * 1024
	payload := makeBenchData(totalBytes)
	srv := bench.NewRangeMockServer(payload, 0)
	defer srv.Close()

	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=bench")
	if err != nil {
		b.Fatal(err)
	}
	plan := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: "Animes/Bench/ep01.mkv", Size: totalBytes},
	})

	outDir := b.TempDir()
	b.SetBytes(totalBytes)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := transfer.StreamToRemote(context.Background(), client, plan, transfer.StreamOptions{
			RemoteDir:      outDir,
			ContainerName:  "bench-out",
			Password:       "bench-password",
			Threads:        4,
			ChunkSizeMB:    2,
			RAMBufferMB:    32,
			DriveChunkSize: "64M",
			RcloneBin:      rcloneBin,
		})
		if err != nil {
			b.Fatal(err)
		}
		_ = os.Remove(res.RemoteTarget)
	}
}
