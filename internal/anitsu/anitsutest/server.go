// Package anitsutest answers like the cloud in tests.
package anitsutest

import (
	"bytes"
	"encoding/json"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"anicli-tui/internal/anitsu"
)

// Server is a running stand-in for the cloud.
type Server struct {
	URL    string
	Client *anitsu.Client // with a session
	Reads  atomic.Int32   // the downloads so far

	mu      sync.Mutex
	read    map[string]bool
	listed  []string
	refuse  func(path string) (retryAfter string, refused bool)
	refused int
	files   map[string][]byte
	dirs    map[string]map[string]anitsu.FileInfo
	dates   map[string]int // of the folders: how many changes each saw
}

// Put has data at p from now on, or nothing there if it is nil. As on the cloud,
// only the date of the folder that something appeared in, or went from, changes.
func (s *Server) Put(p string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.put(p, data)
}

func (s *Server) put(p string, data []byte) {
	name, dir := path.Base(p), path.Dir(p)
	if data == nil {
		delete(s.files, p)
		delete(s.dirs[in(dir)], name)
		s.dates[in(dir)]++
		return
	}
	s.files[p] = data
	info := anitsu.FileInfo{Name: name, Size: int64(len(data))}
	for {
		dir = in(dir)
		if s.dirs[dir] == nil {
			s.dirs[dir] = map[string]anitsu.FileInfo{}
		}
		if _, ok := s.dirs[dir][info.Name]; !ok {
			s.dates[dir]++
		}
		s.dirs[dir][info.Name] = info
		if dir == "" {
			return
		}
		info = anitsu.FileInfo{Name: path.Base(dir), IsDirectory: true}
		dir = path.Dir(dir)
	}
}

func in(dir string) string {
	if dir == "." {
		return ""
	}
	return dir
}

// list is what is in p.
func (s *Server) list(p string) (files []anitsu.FileInfo, ok bool) {
	for name, f := range s.dirs[p] {
		if f.IsDirectory {
			f.Modified = time.Date(2026, 6, 22, 0, 0, s.dates[strings.TrimPrefix(p+"/"+name, "/")], 0, time.UTC).Format("2006-01-02T15:04:05.000000")
		}
		files = append(files, f)
	}
	return files, s.dirs[p] != nil
}

// Refuse has the server say 429 to the listings of the paths that refuse tells,
// and to searches, whose path is "?". A Retry-After of "" isn't sent.
func (s *Server) Refuse(refuse func(path string) (retryAfter string, refused bool)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuse = refuse
}

// Limit has the server list n folders per window, as the cloud does sixty a
// minute. It is one of whole seconds.
func (s *Server) Limit(n int, window time.Duration) {
	var from time.Time
	left := 0
	s.Refuse(func(string) (string, bool) {
		if time.Since(from) >= window {
			from, left = time.Now(), n
		}
		left--
		return strconv.Itoa(int(math.Ceil((window - time.Since(from)).Seconds()))), left < 0
	})
}

// Refused is how many times it said 429.
func (s *Server) Refused() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refused
}

func (s *Server) refuses(w http.ResponseWriter, asked string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refuse == nil {
		return false
	}
	retryAfter, refused := s.refuse(asked)
	if !refused {
		return false
	}
	s.refused++
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write([]byte(`{"detail":"Too many requests. Please slow down."}`))
	return true
}

// Listed are the folders that were listed so far, each as often as it was.
func (s *Server) Listed() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.listed)
}

// Read are the files that something was downloaded of so far, sorted.
func (s *Server) Read() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(maps.Keys(s.read))
}

// Serve has the files, by path, until the test ends. Searches find nothing.
func Serve(t testing.TB, files map[string][]byte) *Server {
	t.Helper()
	s := &Server{
		read:  make(map[string]bool),
		files: make(map[string][]byte, len(files)),
		dirs:  map[string]map[string]anitsu.FileInfo{"": {}},
		dates: make(map[string]int),
	}
	for p, data := range files {
		if data == nil {
			data = []byte{}
		}
		s.put(p, data)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.Trim(r.URL.Query().Get("path"), "/")
		if r.URL.Path != "/api/download" {
			asked := p
			if r.URL.Path == "/api/search" {
				asked = "?"
			}
			if s.refuses(w, asked) {
				return
			}
		}
		switch r.URL.Path {
		case "/api/files":
			s.mu.Lock()
			s.listed = append(s.listed, p)
			list, ok := s.list(p)
			s.mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(anitsu.DirectoryListing{Path: p, Files: list})
		case "/api/search":
			_ = json.NewEncoder(w).Encode(anitsu.SearchResponse{})
		case "/api/download":
			s.mu.Lock()
			data, ok := s.files[p]
			if ok {
				s.read[p] = true
			}
			s.mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			s.Reads.Add(1)
			http.ServeContent(w, r, path.Base(p), time.Time{}, bytes.NewReader(data))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	var err error
	if s.Client, err = anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test"); err != nil {
		t.Fatal(err)
	}
	s.URL = srv.URL
	return s
}
