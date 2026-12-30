// Package seadextest answers like SeaDex in tests.
package seadextest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"sync"
	"testing"

	"anicli-tui/internal/seadex"
)

// Server is a running stand-in for SeaDex.
type Server struct {
	mu       sync.Mutex
	asked    [][]int64
	torrents [][]string
	fail     bool
}

// AskedTorrents are the hashes of each request about torrents since the last
// call.
func (s *Server) AskedTorrents() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.torrents
	s.torrents = nil
	return out
}

// Asked are the anime of each request since the last call.
func (s *Server) Asked() [][]int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.asked
	s.asked = nil
	return out
}

// Fail has it answer with an error, or no more.
func (s *Server) Fail(yes bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = yes
}

var (
	reID   = regexp.MustCompile(`alID=(\d+)`)
	reHash = regexp.MustCompile(`infoHash="([^"]*)"`)
)

// Serve points seadex.URL at a stand-in that has entries, until the test ends.
func Serve(t testing.TB, entries ...seadex.Entry) *Server {
	t.Helper()
	s := &Server{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.URL.RawQuery) > 2048 { // measured on 2026-12-29
			http.Error(w, "Query string is too large", http.StatusBadRequest)
			return
		}
		if r.URL.Path == "/api/collections/torrents/records" {
			s.answerOf(w, r, entries)
			return
		}
		var ids []int64
		items := []any{}
		for _, m := range reID.FindAllStringSubmatch(r.FormValue("filter"), -1) {
			id, _ := strconv.ParseInt(m[1], 10, 64)
			ids = append(ids, id)
			for _, e := range entries {
				if e.AniList == id {
					items = append(items, item(e))
				}
			}
		}
		s.mu.Lock()
		s.asked = append(s.asked, ids)
		fail := s.fail
		s.mu.Unlock()
		if r.URL.Path != "/api/collections/entries/records" || r.FormValue("expand") != "trs" {
			t.Errorf("asked for %s", r.URL)
		}
		if fail {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"page": 1, "totalItems": len(items), "items": items})
	}))
	old := seadex.URL
	seadex.URL = srv.URL
	t.Cleanup(func() { seadex.URL = old; srv.Close() })
	return s
}

// answerOf is about torrents, which are told apart by small letters too.
func (s *Server) answerOf(w http.ResponseWriter, r *http.Request, entries []seadex.Entry) {
	var hashes []string
	items := []any{}
	for _, m := range reHash.FindAllStringSubmatch(r.FormValue("filter"), -1) {
		hashes = append(hashes, m[1])
		for _, e := range entries {
			for _, rel := range e.Releases {
				if rel.Hash == m[1] {
					items = append(items, record(rel))
				}
			}
		}
	}
	s.mu.Lock()
	s.torrents = append(s.torrents, hashes)
	fail := s.fail
	s.mu.Unlock()
	if fail {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"page": 1, "totalItems": len(items), "items": items})
}

func item(e seadex.Entry) any {
	trs := []any{}
	for _, r := range e.Releases {
		trs = append(trs, record(r))
	}
	return map[string]any{"alID": e.AniList, "expand": map[string]any{"trs": trs}}
}

func record(r seadex.Release) any {
	files := []any{}
	for _, f := range r.Files {
		files = append(files, map[string]any{"name": f.Name, "length": f.Size})
	}
	hash := r.Hash
	if hash == "" {
		hash = "<redacted>"
	}
	return map[string]any{"releaseGroup": r.Group, "isBest": r.Best, "dualAudio": r.Dual, "tracker": r.Tracker, "url": r.URL, "infoHash": hash, "tags": append([]string{}, r.Tags...), "files": files}
}
