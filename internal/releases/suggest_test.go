package releases

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
)

var christmas = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

// owner is a user with a list, and with a backup of some of it.
type owner struct {
	list       []mal.MatchedAnime
	entries    []catalog.Entry
	containers []backup.Container
}

// has puts an anime on the list, and what files name in the backup, n of
// each: "[Group] Name - %02d.mkv". Each container is one of files.
func (o *owner) has(id int64, title, ended string, score, n int, files ...string) *mal.UserAnimeItem {
	e := catalog.Entry{ID: id, MALID: id, Name: title, Title: title, Path: "Animes/Letra X", Episodes: new(int64(n))}
	o.entries = append(o.entries, e)
	for i, f := range files {
		c := backup.Container{Target: fmt.Sprintf("gdrive:%d-%d.tar.enc", id, i), Name: title + ".tar.enc", Read: true}
		for _, f := range strings.Split(f, "|") {
			count := n
			if rest, ok := strings.CutPrefix(f, "3x"); ok {
				f, count = rest, 3
			}
			for k := 1; k <= count; k++ {
				name := f
				if strings.Contains(f, "%") {
					name = fmt.Sprintf(f, k)
				}
				c.Files = append(c.Files, backup.File{Path: title + "/" + name, Size: int64(k) << 20})
			}
		}
		o.containers = append(o.containers, c)
	}
	o.list = append(o.list, mal.MatchedAnime{AnitsuEntry: &e, MatchKind: mal.MatchMALID, Item: mal.UserAnimeItem{
		Node:       mal.AnimeNode{ID: id, Title: title, NumEpisodes: n, MediaType: "tv", Airing: mal.AiringFinished, EndDate: ended},
		ListStatus: mal.ListStatus{Status: mal.StatusCompleted, Score: score}}})
	return &o.list[len(o.list)-1].Item
}

func (o *owner) report() *backup.Report {
	return backup.Identify(context.Background(), o.containers, o.entries, true).Report(o.list, nil)
}

func told(some []Suggestion) []string {
	out := []string{}
	for _, s := range some {
		out = append(out, s.Name+": "+s.Why())
	}
	return out
}

func TestSuggest(t *testing.T) {
	var o owner
	o.has(1, "Alpha", "2015-03-30", 7, 12, "Alpha [WEB-DL 1080p]/Alpha - %02d.mkv")
	o.has(2, "Bravo", "2016-03-30", 9, 12, "[SubsPlease] Bravo - %02d (1080p) [ABCD1234].mkv")
	o.has(3, "Charlie", "2010-03-30", 8, 12, "[X] Charlie [DVD 480p]/[X] Charlie - %02d.mkv")
	o.has(4, "Delta", "2015-03-30", 10, 12, "[X] Delta - %02d [BD 1080p].mkv")
	o.has(5, "Echo", "2015-03-30", 10, 12, "[X] Echo - %02d [WEB 1080p].mkv", "[Y] Echo - %02d [BD 1080p].mkv")
	o.has(6, "Foxtrot", "2015-03-30", 10, 12, "[X] Foxtrot - %02d.mkv") // nobody knows from what
	o.has(7, "Golf", "", 10, 12, "[X] Golf - %02d [WEB 1080p].mkv").Node.Airing = "currently_airing"
	o.has(8, "Hotel", "2015-03-30", 0, 12, "[X] Hotel - %02d [WEB 1080p].mkv", "3x[Y] Hotel - %02d [BD 1080p].mkv")
	o.has(9, "India", "2015-03-30", 0, 12, "[X] India - %02d [WEB 1080p].mkv").ListStatus.Status = mal.StatusDropped
	o.has(10, "Juliett", "2015-03-30", 0, 1, "[X] Juliett [WEB 1080p].mkv").Node.MediaType = "movie"
	o.has(11, "Kilo", "2015-03-30", 10, 12, "[Anime BD]/[X] Kilo - %02d [WEB 1080p].mkv") // the file's name counts first
	o.has(12, "Lima", "2015-03-30", 5, 12, "[Erai-raws] Lima - %02d [BD 1080p].mkv")
	o.has(13, "Mike", "2015-03-30", 5, 13, "[X] Mike - %02d [BD 1080p].mkv|3xExtras/[X] Mike - %02d Especial [WEB 1080p].mkv") // the specials aside

	o.has(20, "November", "2026-09-28", 0, 12)
	o.has(21, "Oscar", "2026-06-24", 10, 12)
	o.has(22, "Papa", "2025-01", 10, 12)
	o.has(23, "Quebec", "2024-12-20", 10, 12) // over two years ago
	o.has(24, "Romeo", "2026-09-19", 0, 1).Node.MediaType = "movie"
	o.has(25, "Sierra", "2026-09-19", 9, 1).Node.MediaType = "special" // comes with its season
	o.has(26, "Tango", "2026-03-26", 0, 12).ListStatus.Status = mal.StatusDropped
	o.has(27, "Uniform", "", 0, 12).Node.Airing = "not_yet_aired"
	o.has(28, "Victor", "", 0, 12) // it ended, nobody says when
	o.has(29, "Whiskey", "2026", 0, 12).ListStatus.Status = mal.StatusPlanToWatch
	// Folders that nobody recognises: the first may be it, the others can't.
	o.has(30, "X-Ray", "2026-09-19", 0, 12, "Something Nobody Knows/Part %02d.mkv")
	o.has(31, "Chess", "2026-08-19", 0, 12, "[2019] Another Thing/Part %02d.mkv").Node.StartSeason.Year = 2026
	o.has(32, "Sheriff", "2026-07-19", 0, 12, "Yet Another/Part %02d.mkv|Yet Another/Part 1%02d.mkv")

	// In the backup, and not on the list.
	o.has(40, "Yankee", "", 0, 12, "[X] Yankee - %02d [WEB 1080p].mkv")
	o.has(41, "Zulu", "", 0, 12, "3x[X] Zulu - %02d [WEB 1080p].mkv") // maybe still airing
	o.list = o.list[:len(o.list)-2]

	want := []string{
		"Kilo: only in WEB, 12 ep. · score 10",
		"Bravo: only in WEB, 12 ep. · score 9",
		"Charlie: only in DVD, 12 ep. · score 8",
		"Alpha: only in WEB, 12 ep. · score 7",
		"Hotel: 12 ep. in WEB and 3 in BD",
		"Juliett: only in WEB",
		"Yankee: only in WEB, 12 ep.",
		"Oscar: ended in 06/2026 · score 10",
		"Papa: ended in 01/2025 · score 10",
		"November: ended in 09/2026",
		"Romeo: premiered in 09/2026",
		"Chess: ended in 08/2026",
		"Sheriff: ended in 07/2026",
		"Whiskey: ended in 2026",
	}
	if got := told(Suggest(o.report(), nil, christmas)); !slices.Equal(got, want) {
		t.Errorf("suggested\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	known := []Wait{
		{ID: "anilist:1", Anime: Anime{MAL: 2, AniList: 1}},
		{ID: "anilist:2", Anime: Anime{MAL: 21, AniList: 2}, State: Got},
		{ID: "mal:20", Anime: Anime{MAL: 20}, State: Gone},
		{ID: "anilist:4", Anime: Anime{AniList: 4}},
	}
	got := told(Suggest(o.report(), known, christmas))
	for _, name := range []string{"Bravo", "Oscar", "November"} {
		if strings.Contains(strings.Join(got, "\n"), name) {
			t.Errorf("%s was decided already: %q", name, got)
		}
	}
	if len(got) != len(want)-3 {
		t.Errorf("%q", got)
	}
	if got := Suggest(nil, nil, christmas); got != nil {
		t.Errorf("without a backup: %q", told(got))
	}
}

func TestSourceOf(t *testing.T) {
	for file, want := range map[string]Source{
		"Anime/[X] Anime - 01 [BD 1080p].mkv":                         BD,
		"Anime [BDRip]/[2020] Season 1/Anime - 01.mkv":                BD,
		"Anime [BD]/Season 2 [WEB-DL]/Anime - 01.mkv":                 Web,
		"Anime/[Erai-raws] Anime - 01 [1080p][Multiple Subtitle].mkv": Web,
		"[HorribleSubs] Anime/Anime - 01.mkv":                         Web,
		"[SubsPlease] Anime [BD]/Anime - 01.mkv":                      BD,
		"Anime/Anime - 01 [1080p].mkv":                                Untold,
		"Kodomo no Jikan (TV)/Kodomo no Jikan - 01.mkv":               Untold,
		"Anime 01 [HDTV 720p].mkv":                                    TV,
		"":                                                            Untold,
	} {
		if got := sourceOf(file); got != want {
			t.Errorf("%s: %q, want %q", file, got, want)
		}
	}
}

// Several are waited for with a single request, and those that aren't wanted
// aren't suggested again, on any device.
func TestAddSuggested(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	aniList := seasonstest.Serve(t, &seasons.APIURL)
	s, _ := device(t)
	some := []Suggestion{
		{MAL: 54857, Name: "Re:Zero 3", names: []string{"Re:Zero 3"}},
		{MAL: 61316, Name: "Re:Zero 4", names: []string{"Re:Zero 4"}},
		{MAL: 999999, Name: "Só no MAL", names: []string{"Só no MAL", "", "Only There", "Só no MAL"}, episodes: 12, year: 2025},
	}
	added, err := s.AddSuggested(t.Context(), some)
	must(t, err)
	if len(added) != 3 || added[0].ID != fmt.Sprint("anilist:", seasonstest.AniList(54857)) || added[0].Anime.Season != 3 || len(added[0].Anime.Others) == 0 || added[0].AnimeAt.IsZero() {
		t.Fatalf("%+v", added)
	}
	if a := added[2]; a.ID != "mal:999999" || !slices.Equal(a.Anime.Names, []string{"Só no MAL", "Only There"}) || a.Anime.Episodes != 12 || a.Anime.Year != 2025 {
		t.Errorf("%+v", a)
	}
	if n := aniList.Requests.Load(); n > 3 {
		t.Errorf("%d requests", n)
	}
	before := aniList.Requests.Load()
	if again, err := s.AddSuggested(t.Context(), some[:1]); err != nil || len(again) != 0 || aniList.Requests.Load() != before {
		t.Errorf("%+v, err %v, %d requests more", again, err, aniList.Requests.Load()-before)
	}
	if got := listed(t, s); len(got) != 3 {
		t.Errorf("%q", got)
	}
}

func TestAddSuggestedWithoutAniList(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	aniList := seasonstest.Serve(t, &seasons.APIURL)
	s, _ := device(t)
	known := Suggestion{MAL: 54857, Name: "Re:Zero 3", names: []string{"Re:Zero 3"}}
	if _, _, err := seasons.Family(t.Context(), known.MAL); err != nil {
		t.Fatal(err)
	}
	aniList.Fail.Store(100)
	added, err := s.AddSuggested(t.Context(), []Suggestion{{MAL: 41457, Name: "86", names: []string{"86"}}, known})
	if err == nil || len(added) != 1 || added[0].Anime.MAL != known.MAL {
		t.Errorf("%+v, err %v", added, err)
	}
	if got := listed(t, s); len(got) != 1 {
		t.Errorf("%q", got)
	}
}

func TestRefuse(t *testing.T) {
	pc, _ := device(t)
	phone, _ := device(t)
	_, _, err := phone.Add(Wait{Anime: Anime{MAL: 8, AniList: 80, Names: []string{"B"}}})
	must(t, err)
	must(t, pc.Refuse([]Suggestion{{MAL: 7, Name: "A", names: []string{"A"}}, {MAL: 9, Name: "C", names: []string{"C"}}}))
	must(t, pc.Refuse([]Suggestion{{MAL: 7, Name: "A", names: []string{"A"}}}))
	if got := listed(t, pc); len(got) != 0 {
		t.Errorf("listed: %q", got)
	}
	data, err := pc.Export()
	must(t, err)
	must(t, phone.Import(data))
	all, err := phone.All()
	must(t, err)
	if len(all) != 3 || !slices.Equal(listed(t, phone), []string{"B"}) {
		t.Fatalf("%+v", all)
	}
	must(t, phone.Refuse([]Suggestion{{MAL: 8, Name: "B", names: []string{"B"}}})) // it is waited for already
	if all, _ = phone.All(); len(all) != 3 || !slices.Equal(listed(t, phone), []string{"B"}) {
		t.Errorf("%+v", all)
	}
	if _, added, err := phone.Add(Wait{Anime: Anime{MAL: 7, Names: []string{"A"}}}); err != nil || !added { // by hand, after all
		t.Error(added, err)
	}
	if got := listed(t, phone); len(got) != 2 {
		t.Errorf("%q", got)
	}
}
