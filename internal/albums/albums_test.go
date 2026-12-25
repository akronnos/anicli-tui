package albums

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/albums/albumstest"
)

// titles are those of the albums whose covers these are.
func titles(t *testing.T, covers []string) (out []string) {
	t.Helper()
	for _, c := range covers {
		if c == "" {
			out = append(out, "")
			continue
		}
		resp, err := http.Get(c)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: HTTP %d", c, resp.StatusCode)
		}
		out = append(out, string(data))
	}
	return out
}

// Albums of the cloud as they are named and tagged there, with what Apple's
// store answers about them (the closest of it). None may get another's cover.
func TestFindRealAlbums(t *testing.T) {
	raw, err := os.ReadFile("testdata/judged.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Names  []string
		Albums []struct {
			Folder, Album, Artist string
			Year                  int
			Songs                 []int
			Got                   string
		}
		Store map[string][][]any
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Names[0], func(t *testing.T) {
			t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
			sold := make(map[string][]albumstest.Album)
			for term, found := range c.Store {
				for _, r := range found {
					a := albumstest.Album{Artist: r[0].(string), Title: r[1].(string), Songs: int(r[2].(float64)), Date: r[3].(string)}
					if len(r) > 4 {
						a.Genre = r[4].(string)
					}
					sold[term] = append(sold[term], a)
				}
			}
			store := albumstest.Serve(t, &APIURL, sold)
			var some []Album
			for _, a := range c.Albums {
				some = append(some, New(a.Folder, Tags{Album: a.Album, Artist: a.Artist, Year: a.Year}, a.Songs...))
			}
			for i, got := range titles(t, Find(t.Context(), c.Names, some)) {
				if got != c.Albums[i].Got {
					t.Errorf("%s (%s): got %q, not %q", c.Albums[i].Folder, c.Albums[i].Album, got, c.Albums[i].Got)
				}
			}
			asked := store.Asked()
			for _, term := range asked {
				if _, ok := c.Store[term]; !ok {
					t.Errorf("asked about %q, of which nothing is known here", term)
				}
			}
			if slices.Sort(asked); len(slices.Compact(asked)) != len(asked) {
				t.Errorf("asked twice: %q", asked)
			}
			// The first terms are about the anime, and tell of most of them.
			if len(asked) > 2+3*len(some) {
				t.Errorf("%d questions for %d albums", len(asked), len(some))
			}
		})
	}
}

func TestWhatWasFoundIsRemembered(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	names := []string{"Some Show", "ある番組"}
	store := albumstest.Serve(t, &APIURL, map[string][]albumstest.Album{
		"ある番組":       {{Artist: "One", Title: "「ある番組」OPテーマ「First Song」", Songs: 3, Date: "2020-01"}},
		"Second One": {{Artist: "One", Title: "Second One - Single", Songs: 2, Date: "2020-02"}},
	})
	some := []Album{
		New("Some Show OP - First Song [One]", Tags{Year: 2020}, 3),
		New("Some Show ED - Second One [One]", Tags{Year: 2020}, 2),
		New("Some Show ED - Unknown Thing [Nobody]", Tags{Year: 2020}, 2),
	}
	want := []string{"「ある番組」OPテーマ「First Song」", "Second One - Single", ""}
	find := func(some ...Album) []string { return titles(t, Find(t.Context(), names, some)) }

	// Refused in the middle, what was asked before that isn't asked again.
	store.Refuse = func(term string) bool { return term == "Second One One" }
	if got := find(some...); !slices.Equal(got, []string{want[0], "", ""}) {
		t.Errorf("refused: %q", got)
	}
	if got := store.Asked(); !slices.Equal(got, []string{"ある番組", "Some Show", "One", "Nobody", "Second One One"}) {
		t.Errorf("asked %q", got)
	}
	store.Refuse = nil
	if got := find(some...); !slices.Equal(got, want) {
		t.Errorf("then: %q", got)
	}
	if got := store.Asked(); !slices.Equal(got, []string{"Second One One", "Unknown Thing Nobody", "Second One", "Unknown Thing"}) {
		t.Errorf("then asked %q", got)
	}
	// Once all of it was asked, nothing is any more: not even for what isn't sold.
	if got := find(some...); !slices.Equal(got, want) {
		t.Errorf("again: %q", got)
	}
	if got := store.Asked(); len(got) > 0 {
		t.Errorf("asked again: %q", got)
	}
	// Another album is news.
	if find(New("Some Show ED - Third [One]", Tags{Year: 2020}, 2)); len(store.Asked()) == 0 {
		t.Error("asked nothing about another album")
	}

	// What is old is asked again, that it isn't sold sooner than the rest.
	age := func(days int64) {
		all := loadCache()
		for k, r := range all {
			r.At -= days * 24 * 3600
			all[k] = r
		}
		raw, _ := json.Marshal(all)
		if err := os.WriteFile(cachePath(), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	age(15)
	if got := find(some...); !slices.Equal(got, want) {
		t.Errorf("after two weeks: %q", got)
	}
	if got := store.Asked(); !slices.Contains(got, "Unknown Thing") || slices.Contains(got, "Second One") {
		t.Errorf("after two weeks asked %q", got)
	}
	age(200)
	if got := find(some...); !slices.Equal(got, want) || !slices.Contains(store.Asked(), "Second One") {
		t.Errorf("after months: %q", got)
	}
	// A broken file is no file.
	if err := os.WriteFile(cachePath(), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := find(some...); !slices.Equal(got, want) {
		t.Errorf("without memory: %q", got)
	}
}

func TestFindGivesUp(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	some := []Album{New("Song [Singer]", Tags{}, 2)}
	if got := Find(t.Context(), []string{"Show"}, some); !slices.Equal(got, []string{""}) { // nobody answers
		t.Errorf("offline: %q", got)
	}
	store := albumstest.Serve(t, &APIURL, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := Find(ctx, []string{"Show"}, some); !slices.Equal(got, []string{""}) || len(store.Asked()) > 0 {
		t.Errorf("cancelled: %q", got)
	}
	if len(loadCache()) > 0 {
		t.Error("remembers what nobody said")
	}
	if got := Find(t.Context(), []string{"Show"}, nil); len(got) > 0 || len(store.Asked()) > 0 {
		t.Errorf("for no albums: %q", got)
	}
}

// The songs of characters are seldom sold: time goes to the others first.
func TestCharactersComeLast(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	store := albumstest.Serve(t, &APIURL, nil)
	Find(t.Context(), []string{"Show"}, []Album{New("Show Character Song - Red Moon [A]", Tags{}, 2), New("Show OP - Blue Sky [B]", Tags{}, 2)})
	if got := store.Asked(); !slices.Equal(got, []string{"Show", "B", "Blue Sky B", "Blue Sky", "A", "Red Moon A", "Red Moon"}) {
		t.Errorf("asked %q", got)
	}
	if n := len(loadCache()); n != 2 { // what each term told is of no use once all were asked
		t.Errorf("remembers %d things of two albums", n)
	}
}

// What the real albums don't show.
func TestPick(t *testing.T) {
	names := []string{"Some Show", "ある番組"}
	op := New("2020.01.10 - Some Show OP - Blue Sky [One]", Tags{}, 2)
	for _, c := range []struct {
		why  string
		a    Album
		sold result
		by   how
		want bool
	}{
		{"its title is in Japanese", op, result{Artist: "One", Title: "TVアニメ「ある番組」OPテーマ「青い空」", Songs: 2, Date: "2020-01-10"}, byArtist, true},
		{"an ending", op, result{Artist: "One", Title: "TVアニメ「ある番組」EDテーマ「青い空」", Songs: 2, Date: "2020-01-10"}, byArtist, false},
		{"to sing along", op, result{Artist: "One", Title: "TVアニメ「ある番組」OPテーマ「青い空」", Songs: 2, Date: "2020-01-10", Genre: "Karaoke"}, byArtist, false},
		{"the first one", New("Some Show Original Soundtrack 1", Tags{Year: 2020}, 20), result{Artist: "Two", Title: "Some Show Original Soundtrack 1", Songs: 20, Date: "2020-03-10"}, byAnime, true},
		{"the second one", New("Some Show Original Soundtrack 1", Tags{Year: 2020}, 20), result{Artist: "Two", Title: "Some Show Original Soundtrack 2", Songs: 20, Date: "2020-03-10"}, byAnime, false},
		{"of the same year", New("Blue Sky", Tags{Year: 2020}, 2), result{Artist: "Two", Title: "Blue Sky", Songs: 2, Date: "2020-03-10"}, byTitle, true},
		{"nobody knows of when", New("Blue Sky", Tags{}, 2), result{Artist: "Two", Title: "Blue Sky", Songs: 2}, byTitle, false},
	} {
		c.sold.Artwork = "x"
		if got := pick(c.a, names, []result{c.sold}, c.by) == 0; got != c.want {
			t.Errorf("%s: took it: %v", c.why, got)
		}
	}
}

func TestWhatFoldersTellOfAnAlbum(t *testing.T) {
	names := []string{"Some Show", "ある番組"}
	for _, c := range []struct {
		folder string
		tags   Tags
		title  string
		artist string
		when   string
		kinds  int
	}{
		{"2017.08.23 - Some Show TV OP&ED - Blue Sky (LACM-14637) mp3", Tags{}, "Blue Sky", "", "2017-8", opening | ending},
		{"Some Show ED Single - Second [MYTH & ROID]", Tags{Year: 2016}, "Second", "MYTH & ROID", "2016-0", ending},
		{"ED_Single_-_Oracion_[Kayano_Ai]", Tags{}, "Oracion", "Kayano Ai", "0-0", ending},
		{"[Nipponsei] Some Show OP - Third [One]", Tags{Album: "Third (TV)", Artist: "Two", Year: 2020}, "Third", "Two", "2020-0", opening},
		{"2009.04.22 - K-On! TV1 ED - Don't Say Lazy (PCCG-70045)", Tags{Album: `Don't say "lazy"`, Artist: "Various Artists"}, "Don't say lazy", "", "2009-4", ending},
		{"Some Show Original Soundtrack 2", Tags{}, "Some Show Original Soundtrack 2", "", "0-0", soundtrack},
		{"Some Show Character Song Vol. 1", Tags{}, "Some Show Character Song Vol. 1", "", "0-0", character},
		{"OST", Tags{}, "", "", "0-0", soundtrack},
		{"OST", Tags{Album: "不明なタイトル", Artist: "不明なアーティスト"}, "", "", "0-0", soundtrack},
		{"Fourth", Tags{Album: "Unknown Album", Artist: "V.A."}, "Fourth", "", "0-0", 0},
		{"Some Show", Tags{Album: "ある番組"}, "", "", "0-0", 0},
	} {
		a := New(c.folder, c.tags, 4)
		if got := fmt.Sprintf("%d-%d", a.Year, a.Month); a.title(names) != c.title || a.artist() != c.artist || got != c.when || kindsOf(a.Names...) != c.kinds {
			t.Errorf("%s: %q by %q of %s, kinds %d (%q)", c.folder, a.title(names), a.artist(), got, kindsOf(a.Names...), a.Names)
		}
	}
	for title, want := range map[string]int{
		"Show Original Soundtrack 2": 2, "DEATH NOTE (Original Soundtrack Ⅱ)": 2, "Show サウンドトラックCD Vol.12": 12, "Show Original Soundtrack": 0,
		"Show OST III": 3, "Show Album V": 5, "Show Soundtrack - 2016": 0, "2nd Song": 0,
	} {
		if got := numberOf(title); got != want {
			t.Errorf("%s has the number %d", title, got)
		}
	}
}

func TestSameArtist(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"Suzuki Konomi", "Konomi Suzuki", 1}, {"Ryouko Shiraishi", "Ryoko Shiraishi", 1}, {"OxT", "OxT", 1}, {"fhana", "fhána", 1},
		{"MYTH & ROID", "MYTH & ROID, Somebody", 1}, {"鈴木このみ", "鈴木このみ & 誰か", 1}, {"nonoc", "Somebody", -1}, {"鈴木このみ", "前島麻由", -1},
		{"Suzuki Konomi", "鈴木このみ", 0}, {"Various Artists", "nonoc", 0}, {"Kajiura Yuki", "Various Artists", 0}, {"", "nonoc", 0},
		{"VA", "nonoc", 0}, {"Suzuki", "Suzuki Masayuki", 0}, {"Lia (feat. Somebody)", "Lia", 1},
	} {
		if got := sameArtist(c.a, c.b); got != c.want {
			t.Errorf("%q and %q: %d", c.a, c.b, got)
		}
	}
}

func TestSays(t *testing.T) {
	for _, c := range []struct {
		title, own string
		want       bool
	}{
		{"TVアニメ「番組」OPテーマ「First Song」 - EP", "First Song", true},
		{"TVアニメーション『Angel Beats!』OP&ED My Soul, Your Beats! / Brave Song - EP", "My Soul, Your Beats!", true},
		{`Don't say "lazy" - EP`, "Don't Say Lazy", true},
		{"Show Original Soundtrack Future Soundscape IV", "Future Soundscape I", false},
		{"Show Original Soundtrack Future Soundscape I", "Future Soundscape I", true},
		{"Show Original Soundtrack Future Soundscapes", "Future Soundscape", false},
		{"Redone - Single", "Redo", false},
		{"The Redo Song", "Redo", false}, // short: a part of anything
		{"「けいおん!」イメージソング 秋山澪", "イメージソング 秋山澪", true},
		{"イメージソング2", "イメージソング", false},
		{"新しいイメージソングです", "イメージソング", true},
	} {
		if got := says(c.title, []string{fold(c.own)}); got != c.want {
			t.Errorf("%q says %q: %v", c.title, c.own, got)
		}
	}
}

func FuzzPick(f *testing.F) {
	f.Add("2017.08.23 - Show TV OP - Song (LACM-1) mp3", "Song", "Singer", "TVアニメ「Show」OPテーマ「Song」 - EP", "2017-08-23")
	f.Add("", "", "", "", "")
	f.Fuzz(func(t *testing.T, folder, album, artist, title, date string) {
		a := New(folder, Tags{Album: album, Artist: artist, Year: 2017}, 4)
		names := []string{"Show", album}
		if i := pick(a, names, []result{{artist, title, 4, date, "", "x"}}, byAnime); i > 0 {
			t.Errorf("took number %d of one", i)
		}
		if term := a.title(names); strings.TrimSpace(term) != term {
			t.Errorf("would look for %q", term)
		}
	})
}

// The tests above are only as good as what is in the file.
func TestJudgedHasEnough(t *testing.T) {
	raw, _ := os.ReadFile("testdata/judged.json")
	var cases []struct {
		Albums []struct{ Got string }
		Store  map[string][][]any
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	found, missing, sold := 0, 0, 0
	for _, c := range cases {
		for _, a := range c.Albums {
			if a.Got != "" {
				found++
			} else {
				missing++
			}
		}
		for rs := range maps.Values(c.Store) {
			sold += len(rs)
		}
	}
	if found < 40 || missing < 20 || sold < 300 {
		t.Errorf("%d found, %d not, %d sold", found, missing, sold)
	}
}
