// Package releasestest answers like Nyaa, AnimeTosho and the tables of
// numbers in tests, about the torrents it is given. Searches work as on the
// real sites (measured on 2026-12-24): words are found by how they begin,
// "|" is "or", and round brackets keep things together.
package releasestest

import (
	"cmp"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
)

// Torrent is one that the sites have.
type Torrent struct {
	Title   string
	AniDB   int64 // what AnimeTosho files it under
	Files   int
	Size    int64
	Seeders int
	At      time.Time
	Cat     string // of Nyaa; "" = English
	SeaDex  bool
	Only    string // "nyaa" or "tosho"; "" = on both
}

// Hash is the torrent's info hash here.
func (t Torrent) Hash() string {
	h := uint64(14695981039346656037)
	for _, b := range []byte(t.Title) {
		h = (h ^ uint64(b)) * 1099511628211
	}
	return fmt.Sprintf("%016x%016x%08x", h, h^0xabcdef, uint32(h))
}

// Sites are the stand-ins, running until the test ends.
type Sites struct {
	URL string // Nyaa's address; the others are under it

	mu       sync.Mutex
	torrents []Torrent
	numbers  map[int64][2]int64 // AniDB number and TheTVDB season, by MyAnimeList number
	down     map[string]int     // what a site answers with, instead of its results
	busy     map[string]int     // how many requests it refuses before that
	asked    []string
}

// Addresses are the variables that say where the sites are.
type Addresses struct{ Feed, Arm, AniZip *string }

// Serve starts the stand-ins, and points at to them.
func Serve(t testing.TB, at Addresses) *Sites {
	t.Helper()
	s := &Sites{numbers: make(map[int64][2]int64), down: make(map[string]int), busy: make(map[string]int)}
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.nyaa)
	mux.HandleFunc("/feed/json", s.tosho)
	mux.HandleFunc("/arm", s.arm)
	mux.HandleFunc("/zip", s.zip)
	srv := httptest.NewServer(mux)
	s.URL = srv.URL
	for v, path := range map[*string]string{at.Feed: "/feed", at.Arm: "/arm", at.AniZip: "/zip"} {
		old := *v
		*v = srv.URL + path
		t.Cleanup(func() { *v = old })
	}
	t.Cleanup(srv.Close)
	return s
}

// Post puts torrents on the sites.
func (s *Sites) Post(ts ...Torrent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.torrents = append(s.torrents, ts...)
}

// Number tells the tables an anime's AniDB number and TheTVDB season.
func (s *Sites) Number(mal, anidb int64, season int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.numbers[mal] = [2]int64{anidb, int64(season)}
}

// Down has a site ("nyaa", "tosho", "arm" or "zip") answer with an error, or
// as usual again when code is 0.
func (s *Sites) Down(site string, code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down[site] = code
}

// Busy has a site refuse the next n requests, as for being asked too often.
func (s *Sites) Busy(site string, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.busy[site] = n
}

// Asked returns what was asked since the last time: "nyaa QUERY",
// "tosho AIDS QUERY ORDER"…
func (s *Sites) Asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.asked
	s.asked = nil
	return out
}

// open notes a request, and answers it when the site is down.
func (s *Sites) open(w http.ResponseWriter, site, what string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, strings.TrimSpace(site+" "+what))
	if s.busy[site] > 0 {
		s.busy[site]--
		w.WriteHeader(http.StatusTooManyRequests)
		return false
	}
	if code := s.down[site]; code != 0 {
		w.WriteHeader(code)
		return false
	}
	return true
}

// find returns a page of the torrents that keep and a query match.
func (s *Sites) find(query, page string, bySize bool, keep func(Torrent) bool) (out []int, more bool) {
	const size = 75
	match := parse(query)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, t := range s.torrents {
		if keep(t) && match(words(t.Title)) {
			out = append(out, i)
		}
	}
	slices.SortStableFunc(out, func(a, b int) int {
		x, y := s.torrents[a], s.torrents[b]
		if bySize {
			return cmp.Compare(y.Size, x.Size)
		}
		return y.At.Compare(x.At)
	})
	n, _ := strconv.Atoi(page)
	from := min(len(out), (max(1, n)-1)*size)
	to := min(len(out), from+size)
	return out[from:to], to < len(out)
}

func (s *Sites) nyaa(w http.ResponseWriter, r *http.Request) {
	if id, ok := strings.CutPrefix(r.URL.Path, "/view/"); ok {
		s.page(w, id)
		return
	}
	if r.URL.Path != "/" { // the torrents themselves aren't here
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	if !s.open(w, "nyaa", q.Get("q")) {
		return
	}
	found, more := s.find(q.Get("q"), q.Get("p"), false, func(t Torrent) bool { return t.Only != "tosho" })
	fmt.Fprint(w, `<html><body><table class="torrent-list"><tbody>`)
	for _, i := range found {
		t := s.torrents[i]
		title := html.EscapeString(t.Title)
		fmt.Fprintf(w, `<tr class="default"><td><a href="/?c=%s"></a></td><td colspan="2"><a href="/view/%d" title="%s">%s</a></td>
<td class="text-center"><a href="/download/%d.torrent"></a><a href="magnet:?xt=urn:btih:%s"></a></td>
<td class="text-center">%.1f GiB</td><td class="text-center" data-timestamp="%d">x</td><td class="text-center">%d</td><td class="text-center">0</td><td class="text-center">0</td></tr>`,
			cmp.Or(t.Cat, "1_2"), 1000+i, title, title, 1000+i, t.Hash(), float64(t.Size)/(1<<30), t.At.Unix(), t.Seeders)
	}
	fmt.Fprint(w, `</tbody></table>`)
	if more {
		fmt.Fprint(w, `<ul class="pagination"><li class="next"><a href="/?p=2">Next</a></li></ul>`)
	}
	fmt.Fprint(w, `</body></html>`)
}

// page is that of a torrent.
func (s *Sites) page(w http.ResponseWriter, id string) {
	if !s.open(w, "page", id) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n, _ := strconv.Atoi(id)
	if n -= 1000; n < 0 || n >= len(s.torrents) || s.torrents[n].Only == "tosho" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	t := s.torrents[n]
	fmt.Fprintf(w, `<html><body><h3 class="panel-title">
	%s
</h3><div class="panel-body"><div class="row"><div class="col-md-1">Date:</div><div class="col-md-5" data-timestamp="%d">x</div></div>
<div class="row"><div class="col-md-1">Seeders:</div><div class="col-md-5"><span style="color: green;">%d</span></div></div>
<div class="row"><div class="col-md-1">File size:</div><div class="col-md-5">%.1f GiB</div><div class="col-md-1">Leechers:</div><div class="col-md-5"><span>3</span></div></div>
<div class="row"><div class="col-md-offset-6 col-md-1">Info hash:</div><div class="col-md-5"><kbd>%s</kbd></div></div></div>
<h3 class="panel-title">File list</h3></body></html>`, html.EscapeString(t.Title), t.At.Unix(), t.Seeders, float64(t.Size)/(1<<30), t.Hash())
}

func (s *Sites) tosho(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if !s.open(w, "tosho", strings.Join(strings.Fields(q.Get("aids")+" "+q.Get("q")+" "+q.Get("order")), " ")) {
		return
	}
	aid, _ := strconv.ParseInt(q.Get("aids"), 10, 64)
	found, _ := s.find(q.Get("q"), q.Get("page"), q.Get("order") == "size-d", func(t Torrent) bool { return t.Only != "nyaa" && (aid == 0 || t.AniDB == aid) })
	out := []map[string]any{}
	for _, i := range found {
		t := s.torrents[i]
		out = append(out, map[string]any{"id": 5000 + i, "title": t.Title, "timestamp": t.At.Unix(), "info_hash": t.Hash(), "seeders": t.Seeders, "total_size": t.Size,
			"num_files": t.Files, "is_seadex": t.SeaDex, "nyaa_id": 1000 + i, "anidb_aid": t.AniDB})
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Sites) number(r *http.Request, key string) ([2]int64, bool) {
	id, _ := strconv.ParseInt(r.URL.Query().Get(key), 10, 64)
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.numbers[id]
	return n, ok
}

func (s *Sites) arm(w http.ResponseWriter, r *http.Request) {
	if !s.open(w, "arm", r.URL.Query().Get("source")+" "+r.URL.Query().Get("id")) {
		return
	}
	n, ok := s.number(r, "id")
	if !ok {
		http.NotFound(w, r)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"anidb": n[0], "thetvdb-season": n[1]})
}

func (s *Sites) zip(w http.ResponseWriter, r *http.Request) {
	if !s.open(w, "zip", r.URL.Query().Get("mal_id")) {
		return
	}
	n, ok := s.number(r, "mal_id")
	if !ok {
		http.NotFound(w, r)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"mappings": map[string]any{"anidb_id": n[0]}})
}

func words(title string) []string {
	return strings.FieldsFunc(strings.ToLower(title), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// parse reads a query: "((mushoku tensei)|(jobless reincarnation)) (bd|blu)".
func parse(q string) func(title []string) bool {
	type test = func([]string) bool
	in := []rune(strings.ToLower(q))
	var either func() test
	one := func() test {
		switch in[0] {
		case '(':
			in = in[1:]
			t := either()
			if len(in) > 0 { // ")"
				in = in[1:]
			}
			return t
		case '"':
			end := slices.Index(in[1:], '"') + 1
			want := words(string(in[1:end]))
			in = in[end+1:]
			return func(title []string) bool {
				for i := range title {
					if i+len(want) <= len(title) && slices.Equal(title[i:i+len(want)], want) {
						return true
					}
				}
				return len(want) == 0
			}
		}
		n := 0
		for n < len(in) && !strings.ContainsRune(` ()|"`, in[n]) {
			n++
		}
		word := string(in[:n])
		in = in[n:]
		return func(title []string) bool {
			return slices.ContainsFunc(title, func(w string) bool { return strings.HasPrefix(w, word) })
		}
	}
	all := func() test {
		var tests []test
		for len(in) > 0 && in[0] != ')' && in[0] != '|' {
			if in[0] == ' ' {
				in = in[1:]
				continue
			}
			tests = append(tests, one())
		}
		return func(title []string) bool { return !slices.ContainsFunc(tests, func(t test) bool { return !t(title) }) }
	}
	either = func() test {
		tests := []test{all()}
		for len(in) > 0 && in[0] == '|' {
			in = in[1:]
			tests = append(tests, all())
		}
		return func(title []string) bool { return slices.ContainsFunc(tests, func(t test) bool { return t(title) }) }
	}
	return either()
}
