// Package seasonstest answers like AniList in tests, with what it really had
// on 2026-12-21 of a few anime and all that is related to them.
package seasonstest

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
		out := map[string]any{"type": "ANIME"}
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
				IDs []int64 `json:"ids"`
			} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
		}
		found := []any{}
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
