// Package seasonstest answers like AniList in tests, with what it really had
// on 2026-12-21 of a few anime and all that is related to them.
package seasonstest

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

//go:embed families.json
var families []byte

// Server is a running stand-in for AniList.
type Server struct {
	Requests atomic.Int32
	Fail     atomic.Int32 // how many requests to answer with "too many"
}

// Serve points apiURL (seasons.APIURL) at a stand-in until the test ends.
// Of the anime it knows, covers (when given) has the address of each cover.
func Serve(t testing.TB, apiURL *string, covers ...func(id int64) string) *Server {
	t.Helper()
	var known map[int64]map[string]any
	if err := json.Unmarshal(families, &known); err != nil {
		t.Fatal(err)
	}
	var node func(id int64, steps int) map[string]any
	node = func(id int64, steps int) map[string]any {
		out := map[string]any{"type": "ANIME", "id": AniList(id), "duration": Minutes}
		for k, v := range known[id] {
			if k != "rel" {
				out[k] = v
			}
		}
		for _, c := range covers {
			out["coverImage"] = map[string]any{"large": c(id)}
		}
		if steps > 0 {
			edges := []any{map[string]any{"relationType": "CHARACTER", "node": map[string]any{"type": "ANIME", "idMal": 1}},
				map[string]any{"relationType": "ADAPTATION", "node": map[string]any{"type": "MANGA", "idMal": 2}}}
			rel, _ := known[id]["rel"].([]any)
			for _, r := range rel {
				to := int64(r.([]any)[1].(float64))
				edges = append(edges, map[string]any{"relationType": r.([]any)[0], "node": node(to, steps-1)})
			}
			out["relations"] = map[string]any{"edges": edges}
		}
		return out
	}
	s := &Server{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.Requests.Add(1)
		if s.Fail.Load() > 0 {
			s.Fail.Add(-1)
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		var q struct {
			Variables struct {
				IDs  []int64 `json:"ids"`
				Text string  `json:"text"`
			} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
		}
		found := []any{}
		if q.Variables.Text != "" {
			for _, id := range named(known, q.Variables.Text) {
				found = append(found, node(id, 0))
			}
		}
		for _, id := range q.Variables.IDs {
			if known[id] != nil {
				found = append(found, node(id, 2))
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"Page": map[string]any{"media": found}}})
	}))
	old := *apiURL
	*apiURL = srv.URL
	t.Cleanup(func() { *apiURL = old; srv.Close() })
	return s
}

// Minutes is how long an episode of any anime is here.
const Minutes = 24

// AniList is the number that the anime with a MyAnimeList one has here. The
// real ones weren't kept.
func AniList(malID int64) int64 { return malID + 1_000_000 }

// named are the anime with all the words of text in a title, the shortest
// title first.
func named(known map[int64]map[string]any, text string) (ids []int64) {
	length := make(map[int64]int)
	for id, a := range known {
		title, _ := a["title"].(map[string]any)
		for _, t := range title {
			t, _ := t.(string)
			if !slices.ContainsFunc(strings.Fields(strings.ToLower(text)), func(w string) bool { return !strings.Contains(strings.ToLower(t), w) }) && (length[id] == 0 || len(t) < length[id]) {
				length[id] = len(t)
			}
		}
		if length[id] > 0 {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b int64) int {
		if length[a] != length[b] {
			return length[a] - length[b]
		}
		return int(a - b)
	})
	return ids
}
