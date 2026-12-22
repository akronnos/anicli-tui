package seasons

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"anicli-tui/internal/catalog"
)

func reZero() catalog.Entry {
	year, eps := int64(2016), int64(25)
	return catalog.Entry{Name: "Re-Zero kara Hajimeru Isekai Seikatsu", Path: "Animes/Letra R", Title: "Re:ZERO -Starting Life in Another World-",
		AltTitles: []string{"Re:Zero kara Hajimeru Isekai Seikatsu"}, Year: &year, Episodes: &eps}
}

// aniList answers like the real API did on 2026-12-21 for Re:Zero's folders.
func aniList(t *testing.T) (requests *atomic.Int32, fail *atomic.Int32) {
	t.Helper()
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	raw, err := os.ReadFile("testdata/rezero.json")
	if err != nil {
		t.Fatal(err)
	}
	var known map[string]json.RawMessage
	if err := json.Unmarshal(raw, &known); err != nil {
		t.Fatal(err)
	}
	requests, fail = new(atomic.Int32), new(atomic.Int32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if code := fail.Load(); code != 0 {
			w.WriteHeader(int(code))
			return
		}
		var q struct {
			Variables map[string]string `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
		}
		data := make(map[string]any)
		for k, title := range q.Variables {
			media := known[title]
			if media == nil {
				media = json.RawMessage("[]")
			}
			data[k] = map[string]any{"media": media}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	old := APIURL
	APIURL = srv.URL
	t.Cleanup(func() { APIURL = old; srv.Close() })
	return requests, fail
}

func TestLookupReZero(t *testing.T) {
	requests, fail := aniList(t)
	folders := map[string]struct {
		title string // "" is not known
		eps   int
	}{
		"[2016.1] Re Zero Kara Hajimeru Isekai Seikatsu":                     {}, // the catalog's own
		"[2016.2] Re Zero kara Hajimeru Break Time":                          {"Re:Zero kara Hajimeru Kyuukei Jikan (Break Time)", 11},
		"[2016.3] Re Zero Petit kara Hajimeru Isekai Seikatsu":               {},
		"[2018] Re Zero kara Hajimeru Isekai Seikatsu - Memory Snow":         {"Re:Zero kara Hajimeru Isekai Seikatsu OVA", 2},
		"[2019] Re Zero kara Hajimeru Isekai Seikatsu - Hyouketsu no Kizuna": {"Re:Zero kara Hajimeru Isekai Seikatsu OVA", 2},
		"[2019] Re Zero kara Hajimeru Isekai Seikatsu Shin Henshuu-ban":      {}, // the director's cut
		"[2020] Re Zero kara Hajimeru Break Time 2nd Season":                 {"Re:Zero kara Hajimeru Kyuukei Jikan (Break Time) 2nd Season", 13},
		"[2020] Re Zero kara Hajimeru Isekai Seikatsu 2nd Season":            {"Re:Zero kara Hajimeru Isekai Seikatsu 2nd Season", 13},
		"[2021] Re Zero kara Hajimeru Isekai Seikatsu 2nd Season Part 2":     {"Re:Zero kara Hajimeru Isekai Seikatsu 2nd Season Part 2", 12},
		"[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season":            {"Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season", 16},
		"[2024] Re:Zero kara Hajimeru Kyuukei Jikan (Break Time) 3rd Season": {"Re:Zero kara Hajimeru Kyuukei Jikan (Break Time) 3rd Season", 16},
		"[2026] Re-Zero kara Hajimeru Isekai Seikatsu 4th Season":            {"Re:Zero kara Hajimeru Isekai Seikatsu 4th Season", 19},
	}
	var names []string
	for f := range folders {
		names = append(names, f)
	}
	for round := range 2 { // the second from the cache
		got, err := Lookup(t.Context(), reZero(), names)
		if err != nil {
			t.Fatal(err)
		}
		images := make(map[string]string)
		for f, want := range folders {
			s, ok := got[f]
			if ok != (want.title != "") || s.Title != want.title || s.Episodes != want.eps {
				t.Errorf("%s: %+v, want %+v", f, s, want)
			}
			if ok && !strings.HasPrefix(s.Image, "https://") {
				t.Errorf("%s: image %q", f, s.Image)
			}
			if other, dup := images[s.Image]; ok && dup && s.Title != got[other].Title {
				t.Errorf("%s and %s share a cover", f, other)
			}
			images[s.Image] = f
		}
		if n := requests.Load(); n != 1 {
			t.Fatalf("round %d: %d requests", round, n)
		}
	}

	// Down: what is known stays, and nothing is remembered as missing.
	fail.Store(429)
	got, err := Lookup(t.Context(), reZero(), append(names, "Season 3"))
	if err == nil || len(got) != 9 {
		t.Fatalf("%d known, err %v", len(got), err)
	}
	fail.Store(0)
	got, err = Lookup(t.Context(), reZero(), []string{"Season 3"})
	if err != nil || len(got) != 0 || requests.Load() != 3 { // the fixture has no "Re-Zero … 3rd Season"
		t.Fatalf("%v, err %v, %d requests", got, err, requests.Load())
	}
}

func TestAsks(t *testing.T) {
	for folder, want := range map[string]string{
		"Season 1":     "",
		"Season 2":     "Re-Zero kara Hajimeru Isekai Seikatsu 2nd Season",
		"S03":          "Re-Zero kara Hajimeru Isekai Seikatsu 3rd Season",
		"2ª Temporada": "Re-Zero kara Hajimeru Isekai Seikatsu 2nd Season",
		"[BD 1080p]":   "",
		"Extras":       "",
		"OST":          "",
		"Especiais":    "",
		"NCOP":         "",
		"[Anitsu] Re Zero kara Hajimeru Isekai Seikatsu - [BD 1080p x265 AAC] [DUAL]": "",
		"Re Zero kara Hajimeru Isekai Seikatsu 2nd Season (BD 1080p)":                 "Re Zero kara Hajimeru Isekai Seikatsu 2nd Season",
		"[1999] Re Zero kara Hajimeru Isekai Seikatsu":                                "Re Zero kara Hajimeru Isekai Seikatsu", // a namesake
		"Re Zero kara Hajimeru Isekai Seikatsu S02":                                   "Re Zero kara Hajimeru Isekai Seikatsu 2nd Season",
		"[2018] Outro Nome": "Outro Nome",
	} {
		got, _, ok := query(reZero(), folder)
		if got != want || ok != (want != "") {
			t.Errorf("query(%q) = %q, %v; want %q", folder, got, ok, want)
		}
	}
	if !IsAnime(reZero(), "[2016.1] Re Zero Kara Hajimeru Isekai Seikatsu") || !IsAnime(reZero(), "Season 1") || !IsAnime(reZero(), "[BD 1080p]") ||
		IsAnime(reZero(), "[2019] Re Zero kara Hajimeru Isekai Seikatsu Shin Henshuu-ban") || IsAnime(reZero(), "Extras") {
		t.Error("IsAnime")
	}
}

func TestNamed(t *testing.T) {
	for _, c := range []struct {
		names []string
		want  string
	}{
		{[]string{"[2024] Re Zero 3rd Season"}, "Re Zero 3rd Season"},
		{[]string{"Show - 05.mkv", "Season 2"}, "Season 2"},
		{[]string{"Show S2"}, "Show S2"},
		{[]string{"Show_2nd_Season.tar.enc", "Letra S"}, "Show 2nd Season"},
		{[]string{"Extras", "Show 2nd Season"}, ""}, // its own name comes first
		{[]string{"Show", "Season 2"}, ""},
		{[]string{"Mob Psycho 100"}, ""},
		{nil, ""},
	} {
		if got := Named(c.names); got != c.want {
			t.Errorf("Named(%q) = %q, want %q", c.names, got, c.want)
		}
	}
}

func TestFolder(t *testing.T) {
	e := reZero()
	for path, want := range map[string]string{
		"Animes/Letra R/Re-Zero kara Hajimeru Isekai Seikatsu":            "",
		"/Animes/letra r/Re-Zero kara Hajimeru Isekai Seikatsu/S2/01.mkv": "S2",
		"Animes/Letra R/Re-Zero kara Hajimeru Isekai Seikatsu 2/S2":       "",
		"Animes/Letra R": "",
	} {
		if got := Folder(e, path); got != want {
			t.Errorf("Folder(%q) = %q, want %q", path, got, want)
		}
	}
}

// Another season's cover is worse than the anime's.
func TestPickPrefersNone(t *testing.T) {
	m := func(title string, year, eps int) media {
		var m media
		m.Title.Romaji, m.StartDate.Year, m.Episodes = title, year, eps
		return m
	}
	found := []media{m("Show", 2011, 148), m("Show", 1999, 62), m("Show 2nd Season", 2013, 12), m("Show: The Last Mission", 2013, 1), m("Show III", 2016, 10)}
	for _, c := range []struct {
		name string
		year int
		eps  int
	}{
		{"Show", 1999, 62}, {"Show", 2011, 148}, {"Show 2nd Season", 0, 12}, {"Show S2", 2013, 12}, {"Show Season 3", 0, 10},
		{"Show 4th Season", 0, 0}, {"Show Last Mission", 2013, 1}, {"Show Last Mission", 0, 0}, {"Show Movie", 2013, 0}, {"Show 2nd Season", 2020, 0},
	} {
		if s, _ := pick(c.name, c.year, found); s.Episodes != c.eps {
			t.Errorf("%s (%d): %+v, want %d episodes", c.name, c.year, s, c.eps)
		}
	}
}
