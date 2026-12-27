package benchmarks

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// wanDirServer serves a file tree to rclone's http backend the way a cloud
// drive behaves over the internet: every request (listing, HEAD or ranged
// GET) waits ttfb before answering, and bodies are paced to bytesPerSec per
// connection. Directory URLs (ending in "/") return an HTML index, which is
// what the http backend parses to list them.
type wanDirServer struct {
	files       map[string][]byte // "Backups/Letra A/Anime.tar.enc" -> bytes
	ttfb        time.Duration
	headTTFB    time.Duration // of a HEAD, if not the same
	bytesPerSec float64       // per connection
	linkPerSec  float64       // whole link, shared by all connections (0 = no limit)

	linkMu   sync.Mutex
	linkFree time.Time

	reqs     atomic.Int64
	gets     atomic.Int64
	bodySent atomic.Int64
	mu       sync.Mutex
	trace    []string
	start    time.Time
}

const linkSlack = 50 * time.Millisecond

func (s *wanDirServer) record(r *http.Request) {
	s.reqs.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.trace != nil {
		s.trace = append(s.trace, fmt.Sprintf("%6dms %s %s %s", time.Since(s.start).Milliseconds(), r.Method, r.URL.Path, r.Header.Get("Range")))
	}
}

func (s *wanDirServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.record(r)
	wait := s.ttfb
	if r.Method == http.MethodHead && s.headTTFB > 0 {
		wait = s.headTTFB
	}
	select {
	case <-time.After(wait):
	case <-r.Context().Done():
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/")
	if p == "" || strings.HasSuffix(p, "/") {
		s.serveDir(w, p)
		return
	}
	data, ok := s.files[p]
	if !ok {
		http.NotFound(w, r)
		return
	}
	total := int64(len(data))
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Last-Modified", time.Unix(1700000000, 0).UTC().Format(http.TimeFormat))
	start, end := int64(0), total-1
	status := http.StatusOK
	if spec, ok := strings.CutPrefix(r.Header.Get("Range"), "bytes="); ok {
		a, b, _ := strings.Cut(spec, "-")
		if a == "" { // suffix range
			n, _ := strconv.ParseInt(b, 10, 64)
			start = max(0, total-n)
		} else {
			start, _ = strconv.ParseInt(a, 10, 64)
			if v, err := strconv.ParseInt(b, 10, 64); err == nil && v < total {
				end = v
			}
		}
		if start < 0 || start > end {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		status = http.StatusPartialContent
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
	}
	body := data[start : end+1]
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	s.gets.Add(1)
	began := time.Now()
	const piece = 32 * 1024
	for sent := 0; sent < len(body); {
		k := min(piece, len(body)-sent)
		if _, err := w.Write(body[sent : sent+k]); err != nil {
			return
		}
		sent += k
		s.bodySent.Add(int64(k))
		due := began.Add(time.Duration(float64(sent) / s.bytesPerSec * float64(time.Second)))
		if s.linkPerSec > 0 {
			s.linkMu.Lock()
			// A sleep that ends late is made up for: only a pause longer
			// than that is lost to the link.
			if idle := time.Now().Add(-linkSlack); s.linkFree.Before(idle) {
				s.linkFree = idle
			}
			s.linkFree = s.linkFree.Add(time.Duration(float64(k) / s.linkPerSec * float64(time.Second)))
			if s.linkFree.After(due) {
				due = s.linkFree
			}
			s.linkMu.Unlock()
		}
		if d := time.Until(due); d > 0 {
			select {
			case <-time.After(d):
			case <-r.Context().Done():
				return
			}
		}
	}
}

func (s *wanDirServer) serveDir(w http.ResponseWriter, dir string) {
	seen := map[string]bool{}
	for p := range s.files {
		rest, ok := strings.CutPrefix(p, dir)
		if !ok || rest == "" {
			continue
		}
		if i := strings.Index(rest, "/"); i >= 0 {
			seen[rest[:i+1]] = true
		} else {
			seen[rest] = true
		}
	}
	if len(seen) == 0 && dir != "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("<html><body>\n")
	for _, n := range names {
		fmt.Fprintf(&b, "<a href=\"%s\">%s</a>\n", (&url.URL{Path: n}).EscapedPath(), n)
	}
	b.WriteString("</body></html>\n")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(b.String()))
}

// startWANRemote serves files behind an rclone remote named "wan:" (set up
// through RCLONE_CONFIG_WAN_* for this test's rclone processes, which see no
// other remote: RCLONE_CONFIG names an empty file).
//
// The remote's URL names the server "localhost": rclone writes the served
// remote's URL on the line where `rclone serve http` reports its own
// loopback address, which a parser can mistake for it (as anicli's did
// before 2026-12), unlike a cloud remote's.
func startWANRemote(tb testing.TB, s *wanDirServer) {
	tb.Helper()
	if _, err := exec.LookPath("rclone"); err != nil {
		tb.Skip("rclone isn't installed")
	}
	srv := httptest.NewServer(s)
	tb.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		tb.Fatal(err)
	}
	conf := filepath.Join(tb.TempDir(), "rclone.conf")
	if err := os.WriteFile(conf, nil, 0o600); err != nil {
		tb.Fatal(err)
	}
	tb.Setenv("RCLONE_CONFIG", conf)
	tb.Setenv("RCLONE_CONFIG_WAN_TYPE", "http")
	tb.Setenv("RCLONE_CONFIG_WAN_URL", "http://localhost:"+u.Port()+"/")
}
