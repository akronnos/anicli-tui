package catalog

import (
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/config"
)

const filterFeed = `{"total":5,"animes":[
 {"id":1,"name":"Frieren","path":"Animes/Letra F","jikan":{"title":"Sousou no Frieren","title_english":"Frieren","type":"TV","year":2023,"score":9.3,"episodes":28,"popularity":100,
  "genres":[{"name":"Adventure"},{"name":"Drama"}],"themes":[],"demographics":[{"name":"Shounen"}],"studios":[{"name":"Madhouse"}],
  "synopsis":"The hero&#039;s party\u001b[31m won.\n\n\nYears   \u202epass.\n\n[Written by MAL Rewrite]"}},
 {"id":2,"name":"Paprika","path":"Animes/Letra P","jikan":"{\"title\":\"Paprika\",\"type\":\"Movie\",\"year\":2006,\"score\":8.1,\"popularity\":300,\"genres\":[{\"name\":\"Science Fiction\"},{\"name\":\"Thriller\"},{\"name\":\"Earth\"}],\"themes\":[{\"name\":\"Sci-Fi\"},{\"name\":\"Psychological\"},{\"name\":\"A New Theme\"}],\"studios\":[{\"name\":\"Madhouse\"}],\"synopsis\":\"Dreams.\\n\\n(Source: ANN (edited))\"}"},
 {"id":3,"name":"K-On","path":"Animes/Letra K","jikan":{"title":"K-On!","type":"TV","year":2009,"score":7.9,"popularity":200,"genres":[{"name":"Comedy"},{"name":"Comedy"}],"themes":[{"name":"School"},{"name":"Music"}],"studios":[{"name":"Kyoto Animation"}],"synopsis":"[Written by MAL Rewrite]"}},
 {"id":4,"name":"Air","path":"Animes/Letra A","jikan":{"title":"Air","type":"TV","year":2005,"score":7.2,"popularity":400,"genres":[{"name":"Drama"},{"name":"Romance"}],"studios":[{"name":"Kyoto Animation"}]}},
 {"id":5,"name":"Unknown","path":"Animes/Letra U"}]}`

func filterEntries(t *testing.T) []Entry {
	t.Helper()
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(filterFeed)) }))
	defer srv.Close()
	if _, err := FetchFrom(t.Context(), srv.URL, nil); err != nil {
		t.Fatal(err)
	}
	es, ok := LoadCache(CacheTTL)
	if !ok || len(es) != 5 {
		t.Fatalf("kept %d, %v", len(es), ok)
	}
	return es
}

func TestWhatTheFeedSaysIsKept(t *testing.T) {
	es := filterEntries(t)
	for i, want := range []string{"TV|Adventure,Drama,Shounen|Madhouse", "Movie|Sci-Fi,Suspense,Psychological,A New Theme|Madhouse", "TV|Comedy,School,Music|Kyoto Animation", "TV|Drama,Romance|Kyoto Animation", "||"} {
		if got := es[i].Type + "|" + strings.Join(es[i].Genres, ",") + "|" + strings.Join(es[i].Studios, ","); got != want {
			t.Errorf("%s has %q, want %q", es[i].Name, got, want)
		}
	}
	if es[0].Fame != 100 {
		t.Errorf("popularity %d", es[0].Fame)
	}
	about := Synopses()
	if len(about) != 2 || about[1] != "The hero's party[31m won.\nYears pass." || about[2] != "Dreams." {
		t.Errorf("synopses %v", about)
	}
	raw, err := os.ReadFile(config.CatalogCachePath())
	if err != nil || strings.Contains(string(raw), "Dreams") {
		t.Errorf("the catalog carries the synopses, %v", err)
	}
	if err := os.WriteFile(config.CatalogCachePath(), []byte(strings.Replace(string(raw), `"version":4`, `"version":3`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadCache(CacheTTL); ok {
		t.Error("what an older version kept, without genres, is good enough")
	}
	if es, ok := LoadCache(0); !ok || len(es) != 5 {
		t.Error("offline, it isn't")
	}
	if err := os.Remove(config.SynopsesCachePath()); err != nil || Synopses() != nil {
		t.Errorf("synopses out of nowhere, %v", err)
	}
}

func names(es []Entry) string {
	var out []string
	for _, e := range es {
		out = append(out, e.Name)
	}
	return strings.Join(out, " ")
}

func TestFilterPicks(t *testing.T) {
	es := filterEntries(t)
	for _, c := range []struct {
		f    Filter
		want string
		says string
	}{
		{Filter{}, "Frieren Paprika K-On Air Unknown", ""},
		{Filter{Genres: []string{"Drama"}}, "Frieren Air", "Drama"},
		{Filter{Genres: []string{"Drama", "Romance"}}, "Air", "Drama · Romance"},
		{Filter{Studios: []string{"Madhouse"}}, "Frieren Paprika", "Madhouse"},
		{Filter{Studios: []string{"Madhouse", "Kyoto Animation"}, Types: []string{"TV"}}, "Frieren K-On Air", "Madhouse ou Kyoto Animation · TV"},
		{Filter{Types: []string{"Movie"}}, "Paprika", "Filme"},
		{Filter{Years: []Years{{2000, 2009}}}, "Paprika K-On Air", "2000 a 2009"},
		{Filter{Years: []Years{{2005, 2005}, {2020, 2029}}}, "Frieren Air", "2005 ou 2020 a 2029"},
		{Filter{Score: 7.9}, "Frieren Paprika K-On", "nota 7.9 ou mais"},
		{Filter{Order: ByScore}, "Frieren Paprika K-On Air Unknown", "por nota"},
		{Filter{Order: ByYear}, "Frieren K-On Paprika Air Unknown", "por ano"},
		{Filter{Order: ByFame, Types: []string{"TV"}}, "Frieren K-On Air", "TV · por popularidade"},
		{Filter{Order: ByFame}, "Frieren K-On Paprika Air Unknown", "por popularidade"},
		{Filter{Genres: []string{"Mecha"}}, "", "Mecha"},
	} {
		if got := names(c.f.Pick(es)); got != c.want {
			t.Errorf("%+v picks %q, want %q", c.f, got, c.want)
		}
		if got := c.f.String(); got != c.says {
			t.Errorf("%+v says %q, want %q", c.f, got, c.says)
		}
	}
	if got := names(es); got != "Frieren Paprika K-On Air Unknown" {
		t.Errorf("sorting changed what it was given: %q", got)
	}
}

func TestFilterChoices(t *testing.T) {
	es := filterEntries(t)
	show := func(f Filter, k Kind) string {
		var out []string
		for _, c := range f.Choices(es, k) {
			s := c.Label + ":" + string(rune('0'+c.Count))
			if c.On {
				s = "*" + s
			}
			out = append(out, s)
		}
		return strings.Join(out, " ")
	}
	var f Filter
	for _, c := range []struct {
		k    Kind
		on   string
		want string // before
	}{
		{Genre, "Drama", "Drama:2 A New Theme:1 Aventura:1 Comédia:1 Escola:1 Ficção científica:1 Música:1 Psicológico:1 Romance:1 Shounen:1 Suspense:1"},
		{Studio, "Kyoto Animation", "Kyoto Animation:1 Madhouse:1"},
		{Type, "TV", "TV:1"},
		{Year, "2000-2009", "2000 a 2009:1 2005:1"},
		{Score, "7", "9 ou mais:0 8.5 ou mais:0 8 ou mais:0 7.5 ou mais:0 7 ou mais:1 6.5 ou mais:1 6 ou mais:1 5 ou mais:1"},
	} {
		if got := show(f, c.k); got != c.want {
			t.Errorf("%s lists %q, want %q", c.k, got, c.want)
		}
		f.Toggle(c.k, c.on)
	}
	if got := names(f.Pick(es)); got != "Air" {
		t.Errorf("picks %q", got)
	}
	// Those that are on stay in the list, and so do the others of their kind.
	if got := show(f, Studio); got != "*Kyoto Animation:1" {
		t.Errorf("studios %q", got)
	}
	if got := show(Filter{Studios: []string{"Madhouse"}}, Studio); got != "Kyoto Animation:2 *Madhouse:2" {
		t.Errorf("another studio can't be added: %q", got)
	}
	if got := show(Filter{Types: []string{"TV"}}, Type); got != "*TV:3 Filme:1" {
		t.Errorf("nor another type: %q", got)
	}
	if got := show(Filter{Years: []Years{{2023, 2023}}}, Year); got != "2020 a 2029:1 2000 a 2009:3 *2023:1 2009:1 2006:1 2005:1" {
		t.Errorf("nor another year: %q", got)
	}
	if got := show(Filter{Score: 9}, Score); !strings.HasPrefix(got, "*9 ou mais:1 8.5 ou mais:1 8 ou mais:2 ") {
		t.Errorf("nor a lower score: %q", got)
	}
	if got := show(Filter{Genres: []string{"Mecha"}, Studios: []string{"Gone"}}, Studio); got != "*Gone:0" {
		t.Errorf("what is asked for vanished: %q", got)
	}
	if got := show(Filter{Order: ByYear}, Sorting); got != "Título:0 Nota:0 *Mais novos:0 Mais populares no MyAnimeList:0" {
		t.Errorf("orders %q", got)
	}
	for k, want := range map[Kind]string{Genre: "Drama", Studio: "Kyoto Animation", Type: "TV", Year: "2000 a 2009", Score: "7 ou mais", Sorting: "Título"} {
		if got := f.Asked(k); got != want {
			t.Errorf("%s says %q, want %q", k, got, want)
		}
	}
	was := f
	for k, v := range map[Kind]string{Genre: "Drama", Studio: "Kyoto Animation", Type: "TV", Year: "2000-2009", Score: "7"} {
		f.Toggle(k, v)
	}
	if !f.Empty() || f.Asked(Genre) != "" || f.Asked(Score) != "" || names(was.Pick(es)) != "Air" {
		t.Errorf("turned off, it is %+v, and the other %+v", f, was)
	}
	f.Toggle(Sorting, string(ByFame))
	f.Toggle(Year, "nonsense")
	if f.Order != ByFame || !f.Empty() {
		t.Errorf("it is %+v", f)
	}
}

func TestParseWhatAFilterAsksFor(t *testing.T) {
	for in, want := range map[string]string{"comédia": "Comedy", "COMEDY": "Comedy", "ficcao cientifica": "Sci-Fi", "sci fi": "Sci-Fi", "Thriller": "Suspense",
		"garota mágica": "Mahou Shoujo", "cgdct": "CGDCT", "iyashikei": "Iyashikei", "slice-of-life": "Slice of Life", "infantil": "Kids", "xyz": "", "": ""} {
		if got, ok := ParseGenre(in); got != want || ok != (want != "") {
			t.Errorf("genre %q is %q, %v", in, got, ok)
		}
	}
	for in, want := range map[string]string{"filme": "Movie", "movie": "Movie", "tv": "TV", "ona": "ONA", "especial": "Special", "especial de tv": "TV Special", "xyz": "", "": ""} {
		if got, ok := ParseType(in); got != want || ok != (want != "") {
			t.Errorf("type %q is %q, %v", in, got, ok)
		}
	}
	for in, want := range map[string]Years{"2015": {2015, 2015}, " 2010 - 2019 ": {2010, 2019}, "15": {}, "2019-2010": {}, "2010-": {}, "x": {}, "2010-2300": {}} {
		if got, err := ParseYears(in); got != want || (err != nil) != (want == Years{}) {
			t.Errorf("years %q are %v, %v", in, got, err)
		}
	}
	for g, pt := range genreNames { // each has one name, and is found by it
		if got, ok := ParseGenre(pt); !ok || got != g {
			t.Errorf("%q finds %q, not %q", pt, got, g)
		}
	}
}

func TestBorrowFromTheOtherCatalog(t *testing.T) {
	known := filterEntries(t)
	year := int64(2024)
	ws := []Entry{
		{ID: -1, Name: "Sousou no Frieren [BD]", Title: "Sousou no Frieren", Path: "worldsub:/0:"},
		{ID: -2, Name: "K-On S2", Title: "K-On! Season 2", Path: "worldsub:/0:", Year: &year},
		{ID: -3, Name: "Nobody knows", Title: "Nobody knows"},
		{ID: -4, Name: "Air", Title: "Air", Type: "OVA"},
		{ID: -5, Name: "Air", Title: "Air", Year: &year},
	}
	got := Borrow(ws, known)
	if e := got[0]; e.About != 1 || e.Type != "TV" || !slices.Contains(e.Genres, "Drama") || *e.Year != 2023 || *e.Score != 9.3 || e.Fame != 100 || e.ID != -1 {
		t.Errorf("the same anime: %+v", e)
	}
	if e := got[1]; e.About != 3 || !slices.Contains(e.Genres, "School") || *e.Year != 2024 || e.Score != nil || e.Fame != 0 {
		t.Errorf("another season: %+v", e)
	}
	if e := got[2]; e.About != 0 || e.Type != "" {
		t.Errorf("an unknown one: %+v", e)
	}
	if e := got[3]; e.About != 0 || e.Type != "OVA" || e.Genres != nil {
		t.Errorf("one that had its own: %+v", e)
	}
	if e := got[4]; *e.Year != 2024 || *e.Score != 7.2 || e.About != 4 {
		t.Errorf("one that had its year: %+v", e)
	}
	if ws[0].About != 0 {
		t.Error("it changed what it was given")
	}
	if got := Borrow(ws, nil); got[0].About != 0 {
		t.Error("from nothing")
	}
}
