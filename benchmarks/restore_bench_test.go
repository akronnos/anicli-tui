package benchmarks

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// Benchmarks of what reads a container in long stretches: restoring all of
// it or an episode, and playing. The WAN ones run over a link as Google
// Drive's was measured to be on 2026-12-22: it takes about a second to start
// answering a read, and then a single answer fills the link.
//
//	go test -run '^$' -bench 'Restore|Play' -benchtime 3x ./benchmarks/
const (
	driveHead = 300 * time.Millisecond
	driveTTFB = 950 * time.Millisecond
	driveLink = 57e6
)

// benchSeason packs episodes of size bytes into w the way uploads do.
func benchSeason(b *testing.B, w io.Writer, episodes, size int) {
	b.Helper()
	dir := b.TempDir()
	noise := rand.NewChaCha8([32]byte{})
	var items []paths.PlannedItem
	for i := range episodes {
		ep := make([]byte, size)
		_, _ = noise.Read(ep)
		p := filepath.Join(dir, fmt.Sprintf("ep%02d.mkv", i+1))
		if err := os.WriteFile(p, ep, 0o600); err != nil {
			b.Fatal(err)
		}
		items = append(items, paths.PlannedItem{RelPath: "Anime/" + filepath.Base(p), LocalPath: p, Size: int64(size), PreserveRelPath: true})
	}
	if err := transfer.StreamPlanToWriter(context.Background(), nil, paths.Plan{Items: items}, w,
		time.Unix(1700000000, 0), transfer.StreamOptions{Password: "password"}, nil); err != nil {
		b.Fatal(err)
	}
}

// benchDrive serves such a season as wan:Backups/Letra A/Anime.tar.enc.
func benchDrive(b *testing.B, episodes, size int) (s *wanDirServer, target string, cipherSize int64) {
	b.Helper()
	b.Setenv("ANICLI_CACHE_DIR", b.TempDir())
	var data bytes.Buffer
	benchSeason(b, &data, episodes, size)
	s = &wanDirServer{
		files:       map[string][]byte{"Backups/Letra A/Anime.tar.enc": data.Bytes()},
		headTTFB:    driveHead,
		ttfb:        driveTTFB,
		bytesPerSec: driveLink,
		linkPerSec:  driveLink,
	}
	startWANRemote(b, s)
	return s, "wan:Backups/Letra A/Anime.tar.enc", int64(data.Len())
}

func benchRestore(b *testing.B, target string, cipherSize int64, only ...string) {
	b.Helper()
	for b.Loop() {
		dest, err := os.MkdirTemp(b.TempDir(), "out")
		if err != nil {
			b.Fatal(err)
		}
		if _, err := archive.Restore(context.Background(), target, archive.RestoreOptions{
			DestDir: dest, Password: "password", KnownSize: cipherSize, SelectPaths: only,
		}); err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		if err := os.RemoveAll(dest); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
}

// BenchmarkRestoreWAN restores a container of four episodes and one of them.
func BenchmarkRestoreWAN(b *testing.B) {
	const size = 48 << 20
	s, target, cipherSize := benchDrive(b, 4, size)
	for _, c := range []struct {
		name string
		only []string
		size int64
	}{{"whole", nil, 4 * size}, {"episode", []string{"Anime/ep03.mkv"}, size}} {
		b.Run(c.name, func(b *testing.B) {
			b.SetBytes(c.size)
			resetTraffic(s)
			benchRestore(b, target, cipherSize, c.only...)
			reportTraffic(b, s)
		})
	}
}

// BenchmarkPlayWAN reads an episode on from its middle, as a player does
// when it seeks.
func BenchmarkPlayWAN(b *testing.B) {
	const size, stretch = 128 << 20, 48 << 20
	s, target, _ := benchDrive(b, 1, size)
	pb, err := archive.OpenPlayback(context.Background(), target, archive.PlaybackOptions{Password: "password"})
	if err != nil {
		b.Fatal(err)
	}
	defer pb.Close()
	e := pb.Entries("Anime/ep01.mkv")[0]
	var first time.Duration
	b.SetBytes(stretch)
	resetTraffic(s)
	for b.Loop() {
		began := time.Now()
		rc, err := pb.OpenEntryAt(context.Background(), e, size/2)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := io.CopyN(io.Discard, rc, 1); err != nil {
			b.Fatal(err)
		}
		first += time.Since(began)
		if _, err := io.CopyN(io.Discard, rc, stretch-1); err != nil {
			b.Fatal(err)
		}
		_ = rc.Close()
	}
	b.ReportMetric(float64(first.Milliseconds())/float64(b.N), "ms-first/op")
	reportTraffic(b, s)
}

// BenchmarkRestoreLocal restores a container of a folder of this computer:
// how fast it is when it isn't the link that limits it. Set TMPDIR to have it
// on another disk.
func BenchmarkRestoreLocal(b *testing.B) {
	const size = 64 << 20
	b.Setenv("ANICLI_CACHE_DIR", b.TempDir())
	f, err := os.Create(filepath.Join(b.TempDir(), "Anime.tar.enc"))
	if err != nil {
		b.Fatal(err)
	}
	benchSeason(b, f, 4, size)
	st, err := f.Stat()
	if err != nil {
		b.Fatal(err)
	}
	_ = f.Close()
	for _, c := range []struct{ name, prefix string }{{"file", ""}, {"rclone", ":local:"}} {
		b.Run(c.name, func(b *testing.B) {
			b.SetBytes(4 * size)
			benchRestore(b, c.prefix+f.Name(), st.Size())
		})
	}
}
