// Package anitsutest answers like the cloud in tests.
package anitsutest

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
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

	mu     sync.Mutex
	read   map[string]bool
	listed []string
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
	dirs := map[string]map[string]anitsu.FileInfo{"": {}}
	for p, data := range files {
		info := anitsu.FileInfo{Name: path.Base(p), Size: int64(len(data))}
		for dir := path.Dir(p); ; dir = path.Dir(dir) {
			if dir == "." {
				dir = ""
			}
			if dirs[dir] == nil {
				dirs[dir] = map[string]anitsu.FileInfo{}
			}
			dirs[dir][info.Name] = info
			if dir == "" {
				break
			}
			info = anitsu.FileInfo{Name: path.Base(dir), IsDirectory: true}
		}
	}
	s := &Server{read: make(map[string]bool)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.Trim(r.URL.Query().Get("path"), "/")
		switch r.URL.Path {
		case "/api/files":
			s.mu.Lock()
			s.listed = append(s.listed, p)
			s.mu.Unlock()
			if dirs[p] == nil {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(anitsu.DirectoryListing{Path: p, Files: slices.Collect(maps.Values(dirs[p]))})
		case "/api/search":
			_ = json.NewEncoder(w).Encode(anitsu.SearchResponse{})
		case "/api/download":
			data, ok := files[p]
			if !ok {
				http.NotFound(w, r)
				return
			}
			s.Reads.Add(1)
			s.mu.Lock()
			s.read[p] = true
			s.mu.Unlock()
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
