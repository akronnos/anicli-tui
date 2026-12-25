// Package albumstest answers like the index of Apple's store in tests, and
// makes songs with tags.
package albumstest

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// Album is one that the stand-in sells.
type Album struct {
	Artist, Title string
	Songs         int
	Date          string // "2016-08"
	Genre         string
}

// Server is a running stand-in for the store.
type Server struct {
	Fail   atomic.Int32           // how many requests to refuse
	Refuse func(term string) bool // which ones too, when set

	mu    sync.Mutex
	asked []string
}

// Asked are the terms looked for since the last call, in order.
func (s *Server) Asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.asked
	s.asked = nil
	return out
}

// Serve points apiURL (albums.APIURL) at a stand-in until the test ends. found
// has the albums for each term that finds any. The contents of the cover of an
// album are its title.
func Serve(t testing.TB, apiURL *string, found map[string][]Album) *Server {
	t.Helper()
	s := &Server{}
	var titles []string
	type answer struct {
		Artist  string `json:"artistName"`
		Title   string `json:"collectionName"`
		Songs   int    `json:"trackCount"`
		Date    string `json:"releaseDate"`
		Genre   string `json:"primaryGenreName"`
		Artwork string `json:"artworkUrl100"`
	}
	answers := make(map[string][]answer)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n, ok := strings.CutPrefix(r.URL.Path, "/art/"); ok {
			n, ok = strings.CutSuffix(n, "/600x600bb.jpg")
			if i, err := strconv.Atoi(n); ok && err == nil && i < len(titles) {
				w.Header().Set("Content-Type", "image/jpeg")
				_, _ = w.Write([]byte(titles[i]))
				return
			}
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		term := q.Get("term")
		s.mu.Lock()
		s.asked = append(s.asked, term)
		s.mu.Unlock()
		if q.Get("entity") != "album" || q.Get("country") != "JP" || len(q) != 5 || len(r.Cookies()) > 0 {
			t.Errorf("asked the store %s", r.URL.RawQuery)
		}
		if ua := r.UserAgent(); strings.Contains(strings.ToLower(ua), "anicli") {
			t.Errorf("told the store who asks: %q", ua)
		}
		if s.Fail.Load() > 0 || s.Refuse != nil && s.Refuse(term) {
			s.Fail.Add(-1)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"resultCount": len(answers[term]), "results": answers[term]})
	}))
	for term, albums := range found {
		for _, a := range albums {
			answers[term] = append(answers[term], answer{a.Artist, a.Title, a.Songs, a.Date + "-24T07:00:00Z", a.Genre, fmt.Sprintf("%s/art/%d/100x100bb.jpg", srv.URL, len(titles))})
			titles = append(titles, a.Title)
		}
	}
	old := *apiURL
	*apiURL = srv.URL
	t.Cleanup(func() { *apiURL = old; srv.Close() })
	return s
}

// MP3 is the beginning of a song with some tags, by the names that ID3v2.3 has
// for them: TALB, TPE1, TYER, and APIC for a picture.
func MP3(tags ...string) []byte {
	var frames []byte
	for i := 0; i+1 < len(tags); i += 2 {
		text := append([]byte{3}, tags[i+1]...)
		frames = append(frames, tags[i]...)
		frames = binary.BigEndian.AppendUint32(frames, uint32(len(text)))
		frames = append(append(frames, 0, 0), text...)
	}
	n := len(frames)
	head := []byte{'I', 'D', '3', 3, 0, 0, byte(n >> 21 & 0x7f), byte(n >> 14 & 0x7f), byte(n >> 7 & 0x7f), byte(n & 0x7f)}
	return append(append(head, frames...), "\xff\xfbsound"...)
}
