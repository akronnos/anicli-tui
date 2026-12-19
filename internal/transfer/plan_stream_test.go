package transfer_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// streamAndExtract streams plan through StreamPlanToWriter and extracts the
// decrypted tar into a temp dir, which it returns. When gate is not nil it is
// closed once 2 MiB of output have been written.
func streamAndExtract(t *testing.T, client *anitsu.Client, plan paths.Plan, opts transfer.StreamOptions, gate chan struct{}) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	opts.Password = "plan-pass"
	enc := &gatedBuffer{gate: gate, at: 2 << 20}
	if err := transfer.StreamPlanToWriter(ctx, client, plan, enc, time.Unix(1700000000, 0), opts, transfer.NewTracker("t", nil)); err != nil {
		t.Fatalf("StreamPlanToWriter: %v", err)
	}
	dir := t.TempDir()
	if _, err := crypto.DecryptAndExtractTar(context.Background(), bytes.NewReader(enc.buf.Bytes()), opts.Password, dir, nil); err != nil {
		t.Fatalf("decrypt/extract: %v", err)
	}
	return dir
}

type gatedBuffer struct {
	buf  bytes.Buffer
	gate chan struct{}
	at   int
	once sync.Once
}

func (g *gatedBuffer) Write(p []byte) (int, error) {
	n, err := g.buf.Write(p)
	if g.gate != nil && g.buf.Len() >= g.at {
		g.once.Do(func() { close(g.gate) })
	}
	return n, err
}

func assertExtracted(t *testing.T, dir string, want map[string][]byte) {
	t.Helper()
	for rel, data := range want {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		if !bytes.Equal(got, data) {
			t.Fatalf("%s: content mismatch (got %d bytes, want %d)", rel, len(got), len(data))
		}
	}
}

// Remote files of every size class (smaller than, equal to and larger than a
// chunk, and empty) interleaved with a local file and a cover go through the
// shared prefetcher with a ring too small to hold them all; every file must
// come out intact and in its own place.
func TestStreamPlanSharedReaderMixedItemsByteExact(t *testing.T) {
	const mib = 1 << 20
	remote := map[string][]byte{
		"Animes/Letra K/Kimi/S1/ep01.mkv": makeData(5*mib/2+7, 1),
		"Animes/Letra K/Kimi/S1/ep02.mkv": makeData(mib, 2),
		"Animes/Letra K/Kimi/OST/01.mp3":  makeData(300<<10, 3),
		"Animes/Letra K/Kimi/OST/02.mp3":  makeData(100, 4),
		"Animes/Letra K/Kimi/S1/ep03.mkv": makeData(3*mib+1, 5),
	}
	localData := makeData(700<<10, 6)
	localPath := filepath.Join(t.TempDir(), "extra.mkv")
	if err := os.WriteFile(localPath, localData, 0o644); err != nil {
		t.Fatal(err)
	}
	cover := []byte("jpeg")

	srv := mockAnitsuServer(remote, true)
	defer srv.Close()
	client, _ := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")

	r := func(rel, remotePath string) paths.PlannedItem {
		return paths.PlannedItem{RemotePath: remotePath, RelPath: rel, Size: int64(len(remote[remotePath]))}
	}
	plan := paths.Plan{CommonDirName: "Kimi", Items: []paths.PlannedItem{
		{RelPath: "Kimi/cover.jpg", IsCover: true, CoverData: cover, Size: int64(len(cover))},
		r("Kimi/OST/01.mp3", "Animes/Letra K/Kimi/OST/01.mp3"),
		r("Kimi/OST/02.mp3", "Animes/Letra K/Kimi/OST/02.mp3"),
		r("Kimi/S1/ep01.mkv", "Animes/Letra K/Kimi/S1/ep01.mkv"),
		{RelPath: "Kimi/S1/empty.ass", RemotePath: "Animes/Letra K/Kimi/S1/missing.ass", Size: 0},
		{RelPath: "Kimi/S1/extra.mkv", LocalPath: localPath, Size: int64(len(localData))},
		r("Kimi/S1/ep02.mkv", "Animes/Letra K/Kimi/S1/ep02.mkv"),
		r("Kimi/S1/ep03.mkv", "Animes/Letra K/Kimi/S1/ep03.mkv"),
	}}

	dir := streamAndExtract(t, client, plan, transfer.StreamOptions{Threads: 4, ChunkSizeMB: 1, RAMBufferMB: 8}, nil)
	assertExtracted(t, dir, map[string][]byte{
		"Kimi/cover.jpg":    cover,
		"Kimi/OST/01.mp3":   remote["Animes/Letra K/Kimi/OST/01.mp3"],
		"Kimi/OST/02.mp3":   remote["Animes/Letra K/Kimi/OST/02.mp3"],
		"Kimi/S1/ep01.mkv":  remote["Animes/Letra K/Kimi/S1/ep01.mkv"],
		"Kimi/S1/empty.ass": {},
		"Kimi/S1/extra.mkv": localData,
		"Kimi/S1/ep02.mkv":  remote["Animes/Letra K/Kimi/S1/ep02.mkv"],
		"Kimi/S1/ep03.mkv":  remote["Animes/Letra K/Kimi/S1/ep03.mkv"],
	})
}

// A server that answers every Range request with the whole file: files no
// larger than a chunk are taken as is (the request covered the whole file
// anyway) and larger ones fall back to plain sequential GETs.
func TestStreamPlanServerIgnoringRange(t *testing.T) {
	remote := map[string][]byte{
		"Animes/Letra N/NGNL/ep01.mkv": makeData(3<<20+11, 7),
		"Animes/Letra N/NGNL/op.mp3":   makeData(200<<10, 8),
		"Animes/Letra N/NGNL/ep02.mkv": makeData(2<<20, 9),
		"Animes/Letra N/NGNL/ed.mp3":   makeData(1<<20, 10),
	}
	srv := mockAnitsuServer(remote, false)
	defer srv.Close()
	client, _ := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")

	var items []paths.PlannedItem
	want := map[string][]byte{}
	for _, name := range []string{"ep01.mkv", "op.mp3", "ep02.mkv", "ed.mp3"} {
		rp := "Animes/Letra N/NGNL/" + name
		items = append(items, paths.PlannedItem{RemotePath: rp, RelPath: "NGNL/" + name, Size: int64(len(remote[rp]))})
		want["NGNL/"+name] = remote[rp]
	}
	dir := streamAndExtract(t, client, paths.Plan{CommonDirName: "NGNL", Items: items}, transfer.StreamOptions{Threads: 4, ChunkSizeMB: 1, RAMBufferMB: 8}, nil)
	assertExtracted(t, dir, want)
}

// The prefetcher reaches the next file while the current one is half sent,
// and that next file comes back whole instead of ranged. The current file
// must be finished from where it stopped (one Range request from its offset)
// and the next sent by the per-file fallback, with no byte lost or repeated.
func TestStreamPlanResumesFileWhenLaterFileIgnoresRange(t *testing.T) {
	const mib = 1 << 20
	a := makeData(7*mib/2, 11) // 4 chunks; the last two hang until abandoned
	b := makeData(5*mib/2, 12) // ignores Range
	const pathA, pathB = "Animes/Letra S/SAO/ep01.mkv", "Animes/Letra S/SAO/ep02.mkv"

	var resumedAt atomic.Int64
	resumedAt.Store(-1)
	// ep02 answers only once 2 MiB of output are out, so its whole-file
	// reply lands while ep01 is mid-way, whatever the scheduling.
	gate := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data []byte
		switch r.URL.Query().Get("path") {
		case pathA:
			data = a
		case pathB:
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(b)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(b)
			return
		default:
			http.NotFound(w, r)
			return
		}
		spec := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
		lo, hi, _ := strings.Cut(spec, "-")
		start, _ := strconv.ParseInt(lo, 10, 64)
		end := int64(len(data)) - 1
		if hi == "" {
			resumedAt.Store(start)
		} else {
			end, _ = strconv.ParseInt(hi, 10, 64)
			if start >= 2*mib {
				<-r.Context().Done() // prefetch of A's tail never arrives
				return
			}
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(data[start : end+1])
	}))
	defer srv.Close()
	client, _ := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")

	plan := paths.Plan{CommonDirName: "SAO", Items: []paths.PlannedItem{
		{RemotePath: pathA, RelPath: "SAO/ep01.mkv", Size: int64(len(a))},
		{RemotePath: pathB, RelPath: "SAO/ep02.mkv", Size: int64(len(b))},
	}}
	dir := streamAndExtract(t, client, plan, transfer.StreamOptions{Threads: 4, ChunkSizeMB: 1, RAMBufferMB: 8}, gate)
	assertExtracted(t, dir, map[string][]byte{"SAO/ep01.mkv": a, "SAO/ep02.mkv": b})
	if got := resumedAt.Load(); got != 2*mib {
		t.Fatalf("ep01 resumed at %d, want %d (the bytes the prefetcher had delivered)", got, 2*mib)
	}
}
