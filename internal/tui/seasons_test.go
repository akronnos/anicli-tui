package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/compare"
	"anicli-tui/internal/seasons"
)

const reZeroFolder = "Animes/Letra R/Re-Zero kara Hajimeru Isekai Seikatsu"

func reZeroEntry(image string) catalog.Entry {
	year, eps := int64(2016), int64(25)
	return catalog.Entry{ID: 9, MALID: 31240, Name: "Re-Zero kara Hajimeru Isekai Seikatsu", Path: "Animes/Letra R", Title: "Re:ZERO", Image: image,
		AltTitles: []string{"Re:Zero kara Hajimeru Isekai Seikatsu"}, Year: &year, Episodes: &eps}
}

// serveSeasons answers for AniList, knowing only the third season, and serves
// the covers: as many bytes as tell them apart.
func serveSeasons(t *testing.T) (srv *httptest.Server, asked *[]string) {
	t.Helper()
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	asked = new([]string)
	covers := map[string][]byte{
		"/anime.png":   testCoverPNG(t, 20, 30, color.RGBA{200, 0, 0, 255}),
		"/season3.png": testCoverPNG(t, 40, 60, color.RGBA{0, 0, 200, 255}),
	}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if img, ok := covers[r.URL.Path]; ok {
			_, _ = w.Write(img)
			return
		}
		var q struct {
			Variables map[string]string `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		data := map[string]any{}
		for k, title := range q.Variables {
			*asked = append(*asked, title)
			media := []any{}
			if strings.HasSuffix(title, "3rd Season") {
				media = append(media, map[string]any{"title": map[string]any{"romaji": title}, "episodes": 16, "startDate": map[string]any{"year": 2024},
					"coverImage": map[string]any{"large": "http://" + r.Host + "/season3.png"}})
			}
			data[k] = map[string]any{"media": media}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	old := seasons.APIURL
	seasons.APIURL = srv.URL + "/graphql"
	t.Cleanup(func() { seasons.APIURL = old; srv.Close() })
	return srv, asked
}

func TestSeasonFoldersHaveTheirOwnCover(t *testing.T) {
	m, _ := newCoverTestModel(t, 120, 40)
	srv, asked := serveSeasons(t)
	m.coverFetch = fetchCoverData
	m.catAll = []catalog.Entry{reZeroEntry(srv.URL + "/anime.png")}
	m.tab = TabBrowser
	m.applyListing(&anitsu.DirectoryListing{Path: reZeroFolder, Files: []anitsu.FileInfo{
		{Name: "[2016.1] Re Zero kara Hajimeru Isekai Seikatsu", IsDirectory: true},
		{Name: "[2019] Re Zero kara Hajimeru Isekai Seikatsu Shin Henshuu-ban", IsDirectory: true},
		{Name: "[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season", IsDirectory: true},
		{Name: "Extras", IsDirectory: true},
	}})
	width := func(folder string) int {
		t.Helper()
		for i, f := range m.visFiles {
			if f.Name == folder {
				m.browserCur = i
			}
		}
		m.cover.want = coverRef{}
		m.syncCover()
		if key := m.cover.want.key; m.cover.items[key] == nil {
			loadFocusedCover(t, m)
		}
		it := m.cover.items[m.cover.want.key]
		if it == nil || it.err != nil {
			t.Fatalf("%s: %+v", folder, it)
		}
		return it.img.Bounds().Dx()
	}
	if w := width("[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season"); w != 40 {
		t.Errorf("the third season has the cover %d wide", w)
	}
	for _, f := range []string{"[2016.1] Re Zero kara Hajimeru Isekai Seikatsu", "[2019] Re Zero kara Hajimeru Isekai Seikatsu Shin Henshuu-ban", "Extras"} {
		if w := width(f); w != 20 {
			t.Errorf("%s has the cover %d wide, not the anime's", f, w)
		}
	}
	if len(*asked) != 2 { // the two seasons that aren't the catalog's own, once
		t.Errorf("asked about %q", *asked)
	}
	// Inside the season too.
	m.applyListing(&anitsu.DirectoryListing{Path: reZeroFolder + "/[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season", Files: []anitsu.FileInfo{{Name: "ep01.mkv"}}})
	if w := width("ep01.mkv"); w != 40 {
		t.Errorf("an episode of it has the cover %d wide", w)
	}
	// Folders of the disk and of the backup, and releases, by their names.
	for _, c := range []struct {
		hints []string
		size  int
	}{
		{[]string{"[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season"}, 60},
		{[]string{"ep01.mkv", "Re Zero kara Hajimeru Isekai Seikatsu 3rd Season"}, 60},
		{[]string{"Season 3", "Re-Zero kara Hajimeru Isekai Seikatsu"}, 60},
		{[]string{"Re Zero kara Hajimeru Isekai Seikatsu S3"}, 60},
		{[]string{"Re-Zero_kara_Hajimeru_Isekai_Seikatsu.tar.enc"}, 30},
		{[]string{"Re Zero kara Hajimeru Isekai Seikatsu 2nd Season"}, 30}, // not known here
	} {
		data, _, err := fetchCoverData(context.Background(), coverRef{hints: c.hints}, [][]catalog.Entry{m.catAll})
		img, _, derr := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || derr != nil || img.Height != c.size {
			t.Errorf("%q: a cover %d high, want %d (%v, %v)", c.hints, img.Height, c.size, err, derr)
		}
	}
	// Offline: the anime's cover.
	seasons.APIURL = "http://127.0.0.1:1"
	ref := coverRef{entry: m.catAll[0], seasons: []string{"[2020] Re Zero kara Hajimeru Isekai Seikatsu 2nd Season"}}
	if data, title, err := fetchCoverData(context.Background(), ref, nil); err != nil || len(data) == 0 || title != "" {
		t.Errorf("offline: %d bytes, %q, %v", len(data), title, err)
	}
}

// The user's case: two director's cuts and the TV series.
func TestCompareTellsEditionsApart(t *testing.T) {
	cut := reZeroFolder + "/[2019] Re Zero kara Hajimeru Isekai Seikatsu Shin Henshuu-ban"
	lasting := func(s compare.Source, min float64) compare.Source { s.Info.DurationSec = min * 60; return s }
	m, _, _ := compareModel(t, []compare.Source{
		lasting(compareSource(cut, "Shin Henshuu-ban", 13, 20, 78, "jpn", "por"), 49),
		lasting(compareSource("tosho:1", "[FLE] ReZERO", 25, 25, 93, "jpn eng", "eng"), 24.5),
		lasting(compareSource("tosho:2", "[OZR] ReZero DC", 13, 24, 89, "jpn", "eng"), 49.3),
	}, []compare.Found{{Target: "tosho:1", Title: "[FLE] ReZERO"}, {Target: "tosho:2", Title: "[OZR] ReZero DC"}})
	_, _ = serveSeasons(t)
	m.catAll = []catalog.Entry{reZeroEntry("x.jpg")}
	m.tab = TabBrowser
	m.applyListing(&anitsu.DirectoryListing{Path: reZeroFolder, Files: []anitsu.FileInfo{{Name: strings.TrimPrefix(cut, reZeroFolder+"/"), IsDirectory: true}}})
	settle(m, keys(m, "F"))
	keys(m, "down", "down")
	settle(m, keys(m, "enter"))
	view := screen(m)
	if !strings.Contains(view, "Outra edição: episódios de") || !strings.Contains(view, "cada fonte é de uma") || strings.Contains(view, "★") || strings.Contains(view, "Mux: ") {
		t.Fatalf("the TV series passes for the director's cut:\n%s", view)
	}
	settle(m, keys(m, "enter"))
	view = screen(m)
	if m.compare.role != [muxRoles]string{"tosho:2", "", cut} || !strings.Contains(view, "89/100 (A) ★ · 13 ep, 49 min") {
		t.Fatalf("suggested %q:\n%s", m.compare.role, view)
	}
	if strings.Contains(view, "13 de 25") || !strings.Contains(view, "93/100 (A) · 25 ep, 25 min") {
		t.Fatalf("counted against the first season:\n%s", view)
	}

	// By hand it can still be tried, with a warning.
	m.compare.role = [muxRoles]string{"tosho:1", "", cut}
	keys(m, "g", "enter")
	if m.modal != ModalMux || !m.statusIsErr {
		t.Fatalf("modal %d, no warning", m.modal)
	}
}

func TestCompareCountsAgainstTheSeason(t *testing.T) {
	s3 := reZeroFolder + "/[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season"
	m, _, _ := compareModel(t, []compare.Source{compareSource(s3, "S3", 8, 20, 78, "jpn", "por")}, nil)
	_, _ = serveSeasons(t)
	m.catAll = []catalog.Entry{reZeroEntry("x.jpg")}
	settle(m, m.openCompare([]string{s3}))
	if view := screen(m); !strings.Contains(view, "8 de 16 ep") {
		t.Fatalf("no count of the season:\n%s", view)
	}
}
