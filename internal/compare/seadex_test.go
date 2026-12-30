package compare

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/player"
	"anicli-tui/internal/releases"
	"anicli-tui/internal/releases/releasestest"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seadex/seadextest"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
	"anicli-tui/internal/tosho"
)

const (
	konOne  = 5680
	reZero  = 31240
	reZero3 = 54857
)

func twoAnime() []catalog.Entry {
	year, eps, rzYear, rzEps := int64(2009), int64(13), int64(2016), int64(25)
	return []catalog.Entry{{ID: 5, MALID: konOne, Name: "K-ON!", Path: "Animes/Letra K", Title: "K-ON!", Year: &year, Episodes: &eps},
		{ID: 1, MALID: reZero, Name: "Re-Zero kara Hajimeru Isekai Seikatsu", Path: "Animes/Letra R", Title: "Re:Zero kara Hajimeru Isekai Seikatsu", Year: &rzYear, Episodes: &rzEps}}
}

// recommended is a release as SeaDex has it, whose page is the nth of the sites.
func recommended(group string, best bool, n int, name string, episodes int, tags ...string) seadex.Release {
	r := seadex.Release{Group: group, Best: best, Tracker: "Nyaa", URL: fmt.Sprint("https://nyaa.si/view/", 1000+n), Hash: fmt.Sprintf("%040d", n+1), Tags: tags}
	for i := range episodes {
		r.Files = append(r.Files, seadex.File{Name: fmt.Sprintf(name, i+1), Size: int64(1000 + i)})
	}
	return r
}

// videos are the files of a source, as they are read.
func videosOf(kind player.SourceKind, folder, name string, n int) (out []player.Item) {
	for i := range n {
		base := fmt.Sprintf(name, i+1)
		out = append(out, player.Item{Name: base, Path: folder + "/" + base, Rel: base, Source: kind, Size: int64(1000 + i)})
	}
	return out
}

func called(target string, picture, total int, audio, subs string) Source {
	s := src(1080, picture, total, audio, subs)
	s.Target = target
	return s
}

func konSource(kind player.SourceKind, target, folder, name string, n int) Source {
	s := called(target, 20, 70, "jpn", "")
	s.Label, s.Files = folder[strings.LastIndex(folder, "/")+1:], videosOf(kind, folder, name, n)
	return s
}

func seaDexSites(t *testing.T, entries ...seadex.Entry) (*releasestest.Sites, *seadextest.Server) {
	t.Helper()
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seasonstest.Serve(t, &seasons.APIURL)
	sites := releasestest.Serve(t, releasestest.Addresses{Feed: &tosho.FeedURL, Arm: &releases.ArmURL, AniZip: &releases.AniZipURL})
	return sites, seadextest.Serve(t, entries...)
}

func TestAskSeaDexKnowsTheSeason(t *testing.T) {
	const third = "Re-Zero kara Hajimeru Isekai Seikatsu/[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season"
	one := seadex.Entry{AniList: seasonstest.AniList(konOne), Releases: []seadex.Release{
		recommended("alt", false, 1, "[alt] K-ON! - %02d (BD 1080p HEVC).mkv", 13),
		recommended("broken", true, 2, "[broken] K-ON! - %02d (BD 1080p).mkv", 13, "Broken"),
		recommended("koala", true, 0, "[koala] K-ON! - %02d (BD 1080p AVC).mkv", 13, "Deband Recommended")}}
	two := seadex.Entry{AniList: seasonstest.AniList(reZero3), Releases: []seadex.Release{
		{Group: "PMR", Best: true, Tracker: "AB", URL: "/torrents.php?id=1", Files: recommended("", true, 0, "RZ - %02d (BD 1080p HEVC).mkv", 16).Files}, recommended("only", false, 3, "RZ - %02d (BD 1080p).mkv", 16)}}
	groups := func(s *SeaDex) (out []string) {
		if s != nil {
			for _, f := range s.found {
				out = append(out, strings.Trim(strings.Fields(f.Title)[0], "[]"))
			}
		}
		return out
	}
	first := []string{"koala", "alt", "broken"}
	for name, c := range map[string]struct {
		src  Source
		want []string
	}{
		"on Anitsu":                  {konSource(player.SourceAnitsu, "Animes/Letra K/K-ON!", "Animes/Letra K/K-ON!", "K-ON! - %02d.mkv", 13), first},
		"its other season there":     {konSource(player.SourceAnitsu, "Animes/Letra R/"+third, "Animes/Letra R/"+third, "Re Zero S3 - %02d.mkv", 16), []string{"only"}},
		"a torrent":                  {konSource(player.SourceTorrent, "nyaa:5", "[Grp] K-ON! (BD 1080p)", "[Grp] K-ON! - %02d (BD 1080p).mkv", 13), first},
		"a folder on the disk":       {konSource(player.SourceLocal, "local:/home/someone/Downloads/K-ON!", "/home/someone/Downloads/K-ON!", "%02d.mkv", 13), first},
		"on a remote":                {konSource(player.SourceRclone, "x:Videos/K-ON!", "x:Videos/K-ON!", "%02d.mkv", 13), first},
		"in a container":             {konSource(player.SourceArchive, "remote:x:RZ.tar.enc", third, "Re Zero S3 - %02d.mkv", 16), []string{"only"}},
		"a file on the disk":         {konSource(player.SourceLocal, "local:/home/someone/Downloads/K-ON! - 01.mkv", "/home/someone/Downloads", "K-ON! - %02d.mkv", 1), first},
		"something that isn't known": {konSource(player.SourceLocal, "local:/home/someone/Holidays", "/home/someone/Holidays", "%02d.mkv", 3), nil},
	} {
		t.Run(name, func(t *testing.T) {
			_, srv := seaDexSites(t, one, two)
			got, err := AskSeaDex(t.Context(), []Source{c.src}, twoAnime())
			if err != nil || !slices.Equal(groups(got), c.want) {
				t.Fatalf("%q, %v, want %q", groups(got), err, c.want)
			}
			if c.want == nil {
				if n := len(srv.Asked()); n != 0 {
					t.Errorf("asked %d times", n)
				}
				return
			}
			if notes := len(got.Notes); (notes == 1) != (c.want[0] == "only") {
				t.Errorf("notes: %q", got.Notes)
			}
			for _, f := range got.found {
				if want := map[bool]string{true: "K-ON! (2009)"}[c.want[0] == "koala"]; f.For != want { // a K-ON! may be of two
					t.Errorf("it is for %q, want %q", f.For, want)
				}
			}
		})
	}

	// Of a source with both, each release tells its season.
	_, srv := seaDexSites(t, one, two)
	both := konSource(player.SourceAnitsu, "Animes/Letra K/K-ON!", "Animes/Letra K/K-ON!", "K-ON! - %02d.mkv", 13)
	both.Files = append(both.Files, videosOf(player.SourceAnitsu, "Animes/Letra R/"+third, "Re Zero S3 - %02d.mkv", 16)...)
	got, err := AskSeaDex(t.Context(), []Source{both}, twoAnime())
	if err != nil || !slices.Equal(groups(got), append(slices.Clone(first), "only")) || got.found[0].For != "K-ON! (2009)" || !strings.Contains(got.found[3].For, "3rd Season") {
		t.Fatalf("%+v, %v", got, err)
	}
	if want := "SeaDex: Best, Deband recommended for K-ON! (2009)"; !strings.HasSuffix(got.found[0].Summary(), want) || strings.Contains(got.found[0].Summary(), "seeders") {
		t.Errorf("%q", got.found[0].Summary())
	}
	// Two seasons with a name in common, as far as names of folders go: the year or
	// the season tells, or else both show, the first one first.
	const konTwo = 7791
	other := seadex.Entry{AniList: seasonstest.AniList(konTwo), Releases: []seadex.Release{recommended("two", true, 5, "K-ON!! - %02d (BD 1080p).mkv", 26)}}
	second := twoAnime()
	second[0].MALID = konTwo // the catalog may have the number of the second
	for _, c := range []struct {
		folder  string
		entries []catalog.Entry
		want    []string
	}{
		{"K-ON!", second, append(slices.Clone(first), "two")},
		{"K-ON!", twoAnime(), append(slices.Clone(first), "two")},
		{"K-ON! (2009)", second, first},
		{"K-ON!! (2010)", second, []string{"two"}},
		{"K-ON!! (2010)", twoAnime(), []string{"two"}},
	} {
		seaDexSites(t, one, other)
		got, err := AskSeaDex(t.Context(), []Source{konSource(player.SourceLocal, "local:/home/someone/"+c.folder, "/home/someone/"+c.folder, "%02d.mkv", 12)}, c.entries)
		if err != nil || !slices.Equal(groups(got), c.want) {
			t.Errorf("%s: %q, %v, want %q", c.folder, groups(got), err, c.want)
			continue
		}
		if len(c.want) > 3 && (got.found[0].For != "K-ON! (2009)" || got.found[3].For != "K-ON!! (2010)") {
			t.Errorf("%s: for %q and %q", c.folder, got.found[0].For, got.found[3].For)
		}
	}
	_, srv = seaDexSites(t, one, two)
	if _, err := AskSeaDex(t.Context(), []Source{both}, twoAnime()); err != nil {
		t.Fatal(err)
	}

	// What it said is known from then on.
	srv.Asked()
	srv.Fail(true)
	if again, err := AskSeaDex(t.Context(), []Source{both}, twoAnime()); err != nil || len(again.found) != 4 || len(srv.Asked()) != 0 {
		t.Errorf("%+v, %v", again, err)
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	if none, err := AskSeaDex(t.Context(), []Source{both}, twoAnime()); err == nil || len(none.First(nil)) != 0 {
		t.Errorf("%+v, %v", none, err)
	}
}

func TestSeaDexGoesFirst(t *testing.T) {
	sites, _ := seaDexSites(t)
	hidden, listed := releasestest.Torrent{Title: "[koala] Keion", Size: 9 << 30, Seeders: 12}, releasestest.Torrent{Title: "[alt] K-ON!", Seeders: 3}
	sites.Post(hidden, listed)
	best, alt := seadex.Says{Best: true}, seadex.Says{}
	s := &SeaDex{found: []Found{
		{Target: "nyaa:https://nyaa.si/view/1000", Title: "[koala] K-ON! (BD)", Site: "Nyaa", Seeders: Unknown, SeaDex: true, Says: &best},
		{Target: "nyaa:https://nyaa.si/view/1001", Title: "[alt] K-ON! (BD)", Site: "Nyaa", Seeders: Unknown, SeaDex: true, Says: &alt, For: "K-ON!", hash: listed.Hash()},
		{Target: "nyaa:https://nyaa.si/view/9999", Title: "[gone] K-ON! (BD)", Site: "Nyaa", Seeders: Unknown, SeaDex: true, Says: &alt},
	}}
	found := []Found{{Target: "nyaa:other", Title: "Other", Seeders: 500}, {Target: "tosho:7", Title: "[alt] K-ON! on AnimeTosho", Site: "AnimeTosho", Seeders: 3, hash: listed.Hash()}}
	s.LookUp(t.Context(), found, SearchOptions{NyaaBaseURL: sites.URL})
	if asked := slices.Sorted(slices.Values(sites.Asked())); !slices.Equal(asked, []string{"page 1000", "page 9999"}) {
		t.Errorf("asked %q", asked)
	}
	got := s.First(found)
	var titles []string
	for _, f := range got {
		titles = append(titles, f.Title)
	}
	if want := []string{"[koala] Keion", "[alt] K-ON! on AnimeTosho", "[gone] K-ON! (BD)", "Other"}; !slices.Equal(titles, want) {
		t.Fatalf("%q", titles)
	}
	if got[0].Seeders != 12 || got[0].Size != 9<<30 || got[1].Says != &alt || got[1].For != "K-ON!" || !got[1].SeaDex || got[2].Seeders != Unknown || got[3].Says != nil {
		t.Errorf("%+v", got)
	}
	if found[1].Says != nil {
		t.Error("what was found was changed")
	}
	var none *SeaDex
	if got := none.First(found); len(got) != 2 {
		t.Errorf("%+v", got)
	}
	none.LookUp(t.Context(), found, SearchOptions{})
	none.Mark(&Source{})
}

// A source is known by its files, wherever they are, and what it is of SeaDex
// goes before the score.
func TestSuggestTakesSeaDexsBest(t *testing.T) {
	const name = "[G] K-ON! - %02d.mkv"
	marked := func(says seadex.Says, name string) mark {
		m := mark{says, make(map[string]int64)}
		for _, f := range videosOf(0, "", name, 13) {
			m.files[strings.ToLower(f.Name)] = f.Size
		}
		return m
	}
	mine := called("mine", 25, 90, "jpn por", "por")
	mine.Files = videosOf(player.SourceAnitsu, "K-ON!", "K-ON! - %02d.mkv", 13)
	of := func(target string, picture, total int) Source {
		s := called(target, picture, total, "jpn", "")
		s.Files = videosOf(player.SourceTorrent, "x", strings.Replace(name, "G", target, 1), 13)
		return s
	}
	for _, c := range []struct {
		name string
		says map[string]seadex.Says
		want string // whose picture; "" for no merge
	}{
		{"by the score", nil, ""},
		{"the best", map[string]seadex.Says{"low": {Best: true}, "high": {}}, "low"},
		{"another that it has", map[string]seadex.Says{"high": {}}, "high"},
		{"the best is broken", map[string]seadex.Says{"low": {Best: true, Tags: []string{"Broken"}}, "high": {}}, "high"},
		{"all it has isn't whole", map[string]seadex.Says{"low": {Best: true, Tags: []string{"Incomplete"}}}, ""},
	} {
		s := &SeaDex{}
		for target, says := range c.says {
			s.marks = append(s.marks, marked(says, strings.Replace(name, "G", target, 1)))
		}
		sources := []Source{mine, of("low", 10, 50), of("high", 20, 80)}
		for i := range sources {
			s.Mark(&sources[i])
			if says, ok := c.says[sources[i].Target]; ok != (sources[i].Says != nil) || ok && sources[i].Says.Best != says.Best {
				t.Errorf("%s: %s is %v", c.name, sources[i].Target, sources[i].Says)
			}
		}
		got := ""
		if p := Suggest(sources); p.Video >= 0 {
			got = sources[p.Video].Target
			if p.Audio != 0 || p.Subs != 0 {
				t.Errorf("%s: %+v", c.name, p)
			}
		}
		if got != c.want {
			t.Errorf("%s: the picture is of %q, want %q", c.name, got, c.want)
		}
	}

	// Most of its episodes have to be there, of the same size.
	s := &SeaDex{marks: []mark{marked(seadex.Says{Best: true}, name)}}
	other := of("G", 10, 50)
	for i := range 7 {
		other.Files[i].Size++
	}
	if s.Mark(&other); other.Says != nil {
		t.Error("6 of 13 episodes are enough")
	}
	other.Files[0].Size--
	if s.Mark(&other); other.Says == nil {
		t.Error("7 of 13 episodes aren't enough")
	}
}

// Seasons of one release stay one release when only one of them has the note.
func TestReleasesDespiteTheDebandNote(t *testing.T) {
	of := func(folders ...string) (out []string) {
		var items []player.Item
		for _, folder := range folders {
			items = append(items, videosOf(player.SourceLocal, folder, "Show - %02d.mkv", 12)...)
		}
		for i := range items {
			items[i].Rel = items[i].Path
		}
		for _, r := range releasesOf("local:/x/Show", "Show", items) {
			out = append(out, fmt.Sprintf("%+v", r))
		}
		return out
	}
	for _, folders := range [][]string{
		{"Show/[uba] Show S1 (BD 1080p)", "Show/[uba] Show S2 (BD 1080p)"},
		{"Show/Season 1", "Show/Season 2"},
		{"Show/Show S1 (BD 1080p) [uba]", "Show/Show S1 (BD 1080p) [YURI]"},
	} {
		plain := of(folders...)
		folders[0] += " [Deband]"
		if got := strings.ReplaceAll(strings.Join(of(folders...), "\n"), " [Deband]", ""); got != strings.Join(plain, "\n") {
			t.Errorf("%q:\n%s\nwithout the note:\n%s", folders, got, strings.Join(plain, "\n"))
		}
	}
}
