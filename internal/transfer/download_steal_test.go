package transfer_test

import (
	"bytes"
	"context"
	"encoding/json"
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
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// rangeServer serves data with Range support. A request whose range starts
// exactly at slowFrom (only the first such one) trickles 32 KiB every 50 ms;
// starts lists every range start it saw.
type rangeServer struct {
	data     []byte
	slowFrom int64
	slowUsed atomic.Bool
	mu       sync.Mutex
	starts   []int64
	onStart  func(start int64)
}

func (s *rangeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	spec := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
	lo, hi, _ := strings.Cut(spec, "-")
	start, _ := strconv.ParseInt(lo, 10, 64)
	end := int64(len(s.data)) - 1
	if v, err := strconv.ParseInt(hi, 10, 64); err == nil && v < end {
		end = v
	}
	s.mu.Lock()
	s.starts = append(s.starts, start)
	s.mu.Unlock()
	if s.onStart != nil {
		s.onStart(start)
	}
	body := s.data[start : end+1]
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(s.data)))
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusPartialContent)
	if start != s.slowFrom || !s.slowUsed.CompareAndSwap(false, true) {
		_, _ = w.Write(body)
		return
	}
	fl, _ := w.(http.Flusher)
	for sent := 0; sent < len(body); {
		k := min(32<<10, len(body)-sent)
		if _, err := w.Write(body[sent : sent+k]); err != nil {
			return
		}
		if fl != nil {
			fl.Flush()
		}
		sent += k
		select {
		case <-time.After(50 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
	}
}

func (s *rangeServer) sawStartIn(lo, hi int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, st := range s.starts {
		if st > lo && st <= hi {
			return true
		}
	}
	return false
}

func stealData() []byte {
	data := make([]byte, 4<<20)
	for i := range data {
		data[i] = byte((i*131 + 17) % 253)
	}
	return data
}

// The connection for the last segment is slow. The others finish their own
// segments and then split its remainder between them, instead of idling
// until it is done; the file must still come out byte for byte.
func TestParallelDownloadStealsFromSlowConnection(t *testing.T) {
	data := stealData()
	const remote = "Animes/Letra S/Show/ep01.mkv"
	rs := &rangeServer{data: data, slowFrom: 3 << 20}
	srv := httptest.NewServer(rs)
	defer srv.Close()
	client, _ := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")

	out := t.TempDir()
	err := transfer.DownloadLocal(context.Background(), client, paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: remote, Size: int64(len(data))},
	}), transfer.LocalDownloadOptions{DestDir: out, Threads: 4, MinPartSize: 256 << 10})
	if err != nil {
		t.Fatalf("DownloadLocal: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(out, "Show", "ep01.mkv"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("downloaded file differs from source (err=%v)", err)
	}
	if !rs.sawStartIn(3<<20, 4<<20) {
		t.Fatal("no connection took over part of the slow segment")
	}
}

// A run cancelled after segments were split leaves those splits in
// .part.state (out of order). The next run must take them up as they are and
// finish the file byte for byte.
func TestParallelDownloadResumesSplitSegments(t *testing.T) {
	data := stealData()
	const remote = "Animes/Letra S/Show/ep01.mkv"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rs := &rangeServer{data: data, slowFrom: 3 << 20}
	rs.onStart = func(start int64) {
		if start > 3<<20 { // a split of the slow segment started: stop the run
			cancel()
		}
	}
	srv := httptest.NewServer(rs)
	defer srv.Close()
	client, _ := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")

	out := t.TempDir()
	plan := paths.BuildPlan([]paths.PlannedItem{{RemotePath: remote, Size: int64(len(data))}})
	opts := transfer.LocalDownloadOptions{DestDir: out, Threads: 4, MinPartSize: 256 << 10}
	if err := transfer.DownloadLocal(ctx, client, plan, opts); err == nil {
		t.Fatal("first run should have been cancelled")
	}
	dest := filepath.Join(out, "Show", "ep01.mkv")
	raw, err := os.ReadFile(dest + ".part.state")
	if err != nil {
		t.Fatalf("no resume state after cancel: %v", err)
	}
	var st struct {
		Segments []struct{ Start, End, Done int64 } `json:"segments"`
	}
	if err := json.Unmarshal(raw, &st); err != nil || len(st.Segments) <= 4 {
		t.Fatalf("state has %d segments (err=%v), want the split ones too", len(st.Segments), err)
	}

	srv2 := httptest.NewServer(&rangeServer{data: data, slowFrom: -1})
	defer srv2.Close()
	client2, _ := anitsu.NewClientWithCookie(srv2.URL, "sb-auth-auth-token.0=test")
	if err := transfer.DownloadLocal(context.Background(), client2, plan, opts); err != nil {
		t.Fatalf("resume: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("resumed file differs from source (err=%v)", err)
	}
}

// A .part.state whose segments overlap, leave a gap or claim more than they
// hold is not trusted: the download starts over and still comes out right.
func TestParallelDownloadRejectsInconsistentPartState(t *testing.T) {
	data := stealData()
	total := int64(len(data))
	const remote = "Animes/Letra S/Show/ep01.mkv"
	for name, segs := range map[string]string{
		"overlap":   fmt.Sprintf(`[{"start":0,"end":%d,"done":0},{"start":%d,"end":%d,"done":0}]`, total/2, total/2, total-1),
		"gap":       fmt.Sprintf(`[{"start":0,"end":%d,"done":0},{"start":%d,"end":%d,"done":0}]`, total/2-2, total/2, total-1),
		"done>size": fmt.Sprintf(`[{"start":0,"end":%d,"done":%d},{"start":%d,"end":%d,"done":0}]`, total/2-1, total, total/2, total-1),
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(&rangeServer{data: data, slowFrom: -1})
			defer srv.Close()
			client, _ := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
			out := t.TempDir()
			dest := filepath.Join(out, "Show", "ep01.mkv")
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dest+".part", make([]byte, total), 0o644); err != nil {
				t.Fatal(err)
			}
			state := fmt.Sprintf(`{"total":%d,"segments":%s}`, total, segs)
			if err := os.WriteFile(dest+".part.state", []byte(state), 0o600); err != nil {
				t.Fatal(err)
			}
			err := transfer.DownloadLocal(context.Background(), client, paths.BuildPlan([]paths.PlannedItem{
				{RemotePath: remote, Size: total},
			}), transfer.LocalDownloadOptions{DestDir: out, Threads: 4, MinPartSize: 256 << 10})
			if err != nil {
				t.Fatalf("DownloadLocal: %v", err)
			}
			got, err := os.ReadFile(dest)
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("file differs from source (err=%v)", err)
			}
		})
	}
}
