package benchmarks

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// netSim is a Range-capable mock of the Anitsu download API that behaves like
// a real WAN link instead of loopback: every request waits ttfb before its
// first byte and is paced to bytesPerSec, so wall time reflects connection
// scheduling (idle connections, head-of-line waits, per-file cold starts)
// rather than memcpy speed. Every slowEvery-th request runs slowFactor times
// slower, like a throttled Drive-backed connection.
type netSim struct {
	files       map[string][]byte
	ttfb        time.Duration
	bytesPerSec float64
	slowEvery   int64
	slowFactor  float64
	reqs        atomic.Int64
}

func (s *netSim) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	data, ok := s.files[r.URL.Query().Get("path")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	n := s.reqs.Add(1)
	rate := s.bytesPerSec
	if s.slowEvery > 0 && n%s.slowEvery == 0 {
		rate /= s.slowFactor
	}
	total := int64(len(data))
	start, end := int64(0), total-1
	status := http.StatusOK
	if spec, ok := strings.CutPrefix(r.Header.Get("Range"), "bytes="); ok {
		a, b, _ := strings.Cut(spec, "-")
		start, _ = strconv.ParseInt(a, 10, 64)
		if v, err := strconv.ParseInt(b, 10, 64); err == nil && v < total {
			end = v
		}
		if start < 0 || start > end {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		status = http.StatusPartialContent
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
	}
	body := data[start : end+1]
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))

	select {
	case <-time.After(s.ttfb):
	case <-r.Context().Done():
		return
	}
	w.WriteHeader(status)
	began := time.Now()
	const piece = 32 * 1024
	for sent := 0; sent < len(body); {
		k := min(piece, len(body)-sent)
		if _, err := w.Write(body[sent : sent+k]); err != nil {
			return
		}
		sent += k
		due := began.Add(time.Duration(float64(sent) / rate * float64(time.Second)))
		if d := time.Until(due); d > 0 {
			select {
			case <-time.After(d):
			case <-r.Context().Done():
				return
			}
		}
	}
}

func newNetSim(b *testing.B, sim *netSim) *anitsu.Client {
	b.Helper()
	srv := httptest.NewServer(sim)
	b.Cleanup(srv.Close)
	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=bench")
	if err != nil {
		b.Fatal(err)
	}
	return client
}

func simPlan(prefix string, count int, size int) (map[string][]byte, paths.Plan, int64) {
	files := make(map[string][]byte, count)
	items := make([]paths.PlannedItem, 0, count)
	var total int64
	for i := range count {
		p := fmt.Sprintf("Animes/Letra B/Bench/%s%02d.mkv", prefix, i+1)
		data := makeBenchData(size)
		data[0] = byte(i) // distinct payloads, so a mixed-up file shows up
		files[p] = data
		items = append(items, paths.PlannedItem{RemotePath: p, Size: int64(size)})
		total += int64(size)
	}
	return files, paths.BuildPlan(items), total
}

// BenchmarkStreamWAN measures the zero-disk stream (Range -> tar -> AES) over a
// simulated WAN: 150 ms to first byte and 4 MB/s per connection, 4 threads,
// 2 MiB chunks and a 16 MiB ring (the defaults scaled down 4x so a run takes
// seconds). "season" is 6 episodes of 12 MiB; "ost" is 24 tracks of 1.5 MiB,
// each smaller than one chunk.
func BenchmarkStreamWAN(b *testing.B) {
	for _, sc := range []struct {
		name  string
		count int
		size  int
	}{
		{"season_6x12MiB", 6, 12 << 20},
		{"ost_24x1.5MiB", 24, 3 << 19},
	} {
		b.Run(sc.name, func(b *testing.B) {
			files, plan, total := simPlan(sc.name[:3], sc.count, sc.size)
			client := newNetSim(b, &netSim{files: files, ttfb: 150 * time.Millisecond, bytesPerSec: 4e6})
			b.SetBytes(total)
			b.ResetTimer()
			for range b.N {
				err := transfer.StreamPlanToWriter(context.Background(), client, plan, io.Discard, time.Unix(1700000000, 0), transfer.StreamOptions{
					Password:    "bench-password",
					Threads:     4,
					ChunkSizeMB: 2,
					RAMBufferMB: 16,
				}, nil)
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkDownloadWAN measures local multi-connection download of one 32 MiB
// file over 4 connections at 4 MB/s each (150 ms to first byte), where every
// 4th request runs 4x slower, as Drive-backed connections often do.
func BenchmarkDownloadWAN(b *testing.B) {
	files, plan, total := simPlan("dl", 1, 32<<20)
	sim := &netSim{files: files, ttfb: 150 * time.Millisecond, bytesPerSec: 4e6, slowEvery: 4, slowFactor: 4}
	client := newNetSim(b, sim)
	destDir := b.TempDir()
	b.SetBytes(total)
	b.ResetTimer()
	for range b.N {
		sim.reqs.Store(0)
		err := transfer.DownloadLocal(context.Background(), client, plan, transfer.LocalDownloadOptions{
			DestDir:     destDir,
			Threads:     4,
			Concurrency: 1,
			MinPartSize: 1 << 20,
			Force:       true,
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}
