package seasons

import (
	"strings"
	"sync/atomic"
	"testing"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/seasons/seasonstest"
)

func reZero() catalog.Entry {
	year, eps := int64(2016), int64(25)
	return catalog.Entry{MALID: 31240, Name: "Re-Zero kara Hajimeru Isekai Seikatsu", Path: "Animes/Letra R", Title: "Re:ZERO -Starting Life in Another World-",
		AltTitles: []string{"Re:Zero kara Hajimeru Isekai Seikatsu"}, Year: &year, Episodes: &eps}
}

func aniList(t *testing.T) (requests, fail *atomic.Int32) {
	t.Helper()
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	srv := seasonstest.Serve(t, &APIURL)
	return &srv.Requests, &srv.Fail
}

func TestLookupReZero(t *testing.T) {
	requests, _ := aniList(t)
	folders := map[string]struct {
		title string // "" is not known
		eps   int
	}{
		"[2016.1] Re Zero Kara Hajimeru Isekai Seikatsu":                     {}, // the catalog's own
		"[2016.2] Re Zero kara Hajimeru Break Time":                          {"Re:Zero kara Hajimeru Kyuukei Jikan (Break Time)", 11},
		"[2016.3] Re Zero Petit kara Hajimeru Isekai Seikatsu":               {"Re:Petit kara Hajimeru Isekai Seikatsu", 14},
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
		if n := requests.Load(); n > 3 || n == 0 {
			t.Fatalf("round %d: %d requests", round, n)
		}
	}

	before := requests.Load()
	got, err := Lookup(t.Context(), reZero(), []string{"Season 3", "Extras"}) // of an anime that is known
	if err != nil || got["Season 3"].Episodes != 16 || len(got) != 1 || requests.Load() != before {
		t.Fatalf("%v, err %v, %d requests", got, err, requests.Load()-before)
	}
}

func entry(id int64, name, title string, year int64, alt ...string) catalog.Entry {
	return catalog.Entry{MALID: id, Name: name, Path: "Animes", Title: title, AltTitles: alt, Year: &year}
}

// Folders as they are named in real backups, of anime whose seasons aren't
// numbered in their titles too.
func TestLookupAll(t *testing.T) {
	requests, fail := aniList(t)
	kon := entry(5680, "K-On", "K-ON!", 2009, "K-On!")
	usagi := entry(29787, "Gochuumon wa Usagi Desu ka", "Is the Order a Rabbit??", 2015, "Gochuumon wa Usagi Desu ka??", "Gochuumon wa Usagi Desu ka? 2")
	higu := entry(934, "Higurashi no Naku Koro Ni", "Higurashi: When They Cry", 2006, "Higurashi no Naku Koro ni")
	clannad := entry(2167, "Clannad", "Clannad", 2007)
	chuuni := entry(14741, "Chuunibyou demo Koi ga Shitai", "Love, Chunibyo & Other Delusions!", 2012, "Chuunibyou demo Koi ga Shitai!")
	want := []struct {
		Of
		id int64
	}{
		{Of{kon, "[2010] K-On Season 2 + Keikaku"}, 7791},
		{Of{kon, "[2011] K-On Movie"}, 9617},
		{Of{kon, "Season 3"}, 0},
		{Of{usagi, "05. [Season 03] Gochuumon wa Usagi Desu ka_ Bloom"}, 38337},
		{Of{usagi, "03. [Filme] Gochuumon wa Usagi Desu ka___ Dear My Sister"}, 33280},
		{Of{usagi, "01. [Season 01] Gochuumon wa Usagi Desu ka_"}, 21273},
		{Of{usagi, "Season 1"}, 21273},
		{Of{higu, "[2007.2] Higurashi no Naku Koro ni Kai [S2]"}, 1889},
		{Of{higu, "[2020] Higurashi no Naku Koro ni Gou [S4]"}, 41006},
		{Of{higu, "[2021] Higurashi no Naku Koro ni Sotsu [S5]"}, 48488},
		{Of{clannad, "[2007] Clannad Movie"}, 1723},
		{Of{clannad, "[2008] Clannad After Story"}, 4181},
		{Of{clannad, "[2008] Clannad OVA Mou Hitotsu no Sekai, Tomoyo-hen"}, 4059},
		{Of{chuuni, "Chuunibyou demo Koi ga Shitai! Ren"}, 18671},
		{Of{chuuni, "2 Temporada"}, 18671},
		{Of{chuuni, "Chuunibyou demo Koi ga Shitai! Movie - Take On Me"}, 35608},
		{Of{chuuni, "Chuunibyou demo Koi ga Shitai! Movie"}, 0},
	}
	of := make([]Of, len(want))
	for i, w := range want {
		of[i] = w.Of
	}

	// Too many requests: known as such without wait, tried again with it, and
	// nothing is remembered as missing.
	fail.Store(1)
	if got, err := LookupAll(t.Context(), of, false); err == nil || got[0].Title != "" {
		t.Fatalf("no error: %+v", got[0])
	}
	fail.Store(2)
	got, err := LookupAll(t.Context(), of, true)
	if err != nil {
		t.Fatal(err)
	}
	for i, w := range want {
		if got[i].MALID != w.id {
			t.Errorf("%s: %+v, want %d", w.Folder, got[i], w.id)
		}
	}
	if n := requests.Load(); n > 6 {
		t.Errorf("%d requests", n)
	}
	// An answer cut short is used, but not kept.
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	unknown := entry(99999999, "Nothing", "Nothing", 2020)
	if got, err := LookupAll(t.Context(), []Of{{unknown, "Season 2"}}, false); err != nil || got[0].Title != "" {
		t.Fatalf("%+v, %v", got, err)
	}
	n := requests.Load()
	if _, err := LookupAll(t.Context(), []Of{{unknown, "Season 2"}}, false); err != nil || requests.Load() != n {
		t.Error("asked again about an anime AniList doesn't know")
	}
}

// The user's list can tell seasons apart by itself.
func TestAmong(t *testing.T) {
	known := []Known{{Titles: []string{"Re:Zero kara Hajimeru Isekai Seikatsu"}, Year: 2016, Series: true},
		{Titles: []string{"Re:Zero kara Hajimeru Isekai Seikatsu 2nd Season Part 2"}, Year: 2021, Series: true},
		{Titles: []string{"Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season"}, Year: 2024, Series: true}}
	for folder, want := range map[string]int{"[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season": 2, "Season 3": 2, "Season 2": -1, "Season 1": -1, "Extras": -1,
		"[2021] Re Zero kara Hajimeru Isekai Seikatsu 2nd Season Part 2": 1, "[2019] Re Zero kara Hajimeru Isekai Seikatsu Shin Henshuu-ban": -1} {
		if got := Among(reZero(), folder, known); got != want {
			t.Errorf("Among(%q) = %d, want %d", folder, got, want)
		}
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
		"[2018] Other Name": "Other Name",
		"Re.Zero.kara.Hajimeru.Isekai.Seikatsu.S01.1080p.BluRay.Dual-Audio.Opus2.0.x265-Me": "",
		"Re.Zero.kara.Hajimeru.Isekai.Seikatsu.S02.1080p.BluRay.Dual-Audio.Opus2.0.x265-Me": "Re Zero kara Hajimeru Isekai Seikatsu 2nd Season",
	} {
		got, _, ok := query(reZero(), folder)
		if got != want || ok != (want != "") {
			t.Errorf("query(%q) = %q, %v; want %q", folder, got, ok, want)
		}
	}
	if !IsAnime(reZero(), "[2016.1] Re Zero Kara Hajimeru Isekai Seikatsu") || !IsAnime(reZero(), "Season 1") || !IsAnime(reZero(), "[BD 1080p]") ||
		!IsAnime(reZero(), "Re.Zero.kara.Hajimeru.Isekai.Seikatsu.S01.1080p.BluRay.Opus2.0.x265-Me") || IsAnime(reZero(), "Re.Zero.kara.Hajimeru.Isekai.Seikatsu.S02.1080p.BluRay.Opus2.0.x265-Me") ||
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
		{"Show 4th Season", 0, 0}, {"Show Last Mission", 2013, 1}, {"Show Last Mission", 0, 1}, {"Show Mission", 0, 1}, {"Show Another Mission", 0, 0}, {"Show Movie", 2013, 0}, {"Show 2nd Season", 2020, 0},
	} {
		s := Season{}
		if at := pick(catalog.Entry{Name: "Show"}, c.name, c.year, found); at >= 0 {
			s = found[at].season()
		}
		if s.Episodes != c.eps {
			t.Errorf("%s (%d): %+v, want %d episodes", c.name, c.year, s, c.eps)
		}
	}
}

// The names of an anime are the same however they are divided, and a season
// may have a name of its own after its number.
func TestAmongByNumber(t *testing.T) {
	const name = "Youkoso Jitsuryoku Shijou Shugi no Kyoushitsu e"
	anime := entry(35507, name, "Classroom of the Elite", 2017, "You-jitsu", "You-zitsu")
	known := []Known{
		{Titles: []string{name}, Year: 2017, Series: true},
		{Titles: []string{name + " 2nd Season", "Youjitsu 2"}, Year: 2022, Series: true},
		{Titles: []string{name + " 4th Season: 2-nensei-hen 1 Gakki", "Youjitsu"}, Year: 2026, Series: true},
		{Titles: []string{name + " Bangai-hen 3rd Season"}, Year: 2024, Series: true}, // a spin-off's
		{Titles: []string{name + " 6th Season: Tokubetsu-hen"}, Year: 2027},
	}
	for folder, want := range map[string]int{
		"[Anitsu] Youjitsu 2nd Season [BD 1080p x265 Opus] [DUAL]": 1,
		"[Anitsu] Youjitsu 4th Season [1080p HEVC 10Bit DUAL]":     2,
		"[2026] Classroom of the Elite S4":                         2,
		"Season 4":                                                 2,
		"[2019] Youjitsu 4th Season":                               -1,
		"Youjitsu 4th Season Part 2":                               -1,
		"Youjitsu 3rd Season":                                      -1,
		"Youjitsu 6th Season":                                      -1, // not a series
		"Other 4th Season":                                         -1,
	} {
		if got := Among(anime, folder, known); got != want {
			t.Errorf("Among(%q) = %d, want %d", folder, got, want)
		}
	}
	known = append(known, Known{Titles: []string{name + " 4th Season: 2-nensei-hen 2 Gakki"}, Year: 2026, Series: true})
	if got := Among(anime, "Youjitsu 4th Season", known); got != -1 {
		t.Errorf("it could be either, and took %d", got)
	}
}
