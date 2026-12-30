package releases_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/releases"
	"anicli-tui/internal/releases/releasestest"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seasons"
)

// pick is how SeaDex has a torrent of the sites, which is the nth there.
func pick(n int, t releasestest.Torrent, group string, best bool, episodes int, kind string, tags ...string) seadex.Release {
	r := seadex.Release{Group: group, Best: best, Tracker: "Nyaa", URL: fmt.Sprint("https://nyaa.si/view/", 1000+n), Hash: t.Hash(), Tags: tags}
	for ep := range episodes {
		r.Files = append(r.Files, seadex.File{Name: fmt.Sprintf("Season 1/%s - %02d (%s).mkv", group, ep+1, kind), Size: 2 * gib})
	}
	return r
}

func (w *world) aniListOf(mal int64) (id int64, episodes int) {
	w.Helper()
	family, _, err := seasons.Family(w.Context(), mal)
	if err != nil {
		w.Fatal(err)
	}
	return family[0].AniList, family[0].Episodes
}

// SeaDex is asked by the anime's number, so it also tells of a release that goes
// by a name that no search finds.
func TestCheckTakesWhatSeaDexRecommends(t *testing.T) {
	w := newWorld(t)
	w.sites.Number(reZero4, 19000, 4)
	id, episodes := w.aniListOf(reZero4)
	if episodes == 0 {
		episodes = 18
	}
	hidden := releasestest.Torrent{Title: "[Grp] RZ Season Four [BD 1080p HEVC]", Files: episodes, Size: 40 * gib, Seeders: 70, At: w.now.AddDate(0, 0, -1), Only: "nyaa"}
	known := releasestest.Torrent{Title: "[DB] Re Zero kara Hajimeru Isekai Seikatsu S4 (BD 1080p)", AniDB: 19000, Files: episodes, Size: 9 * gib, Seeders: 300, At: w.now.AddDate(0, 0, -1)}
	web := releasestest.Torrent{Title: "[W] RZ Four", Files: episodes, Size: 9 * gib, At: w.now.AddDate(0, 0, -1), Only: "nyaa"}
	w.sites.Post(hidden, known, web)
	private := seadex.Release{Group: "PMR", Best: true, Tracker: "AB", URL: "/torrents.php?id=1"}
	w.recommends(seadex.Entry{AniList: id, Releases: []seadex.Release{
		private, pick(0, hidden, "Grp", true, episodes, "BD 1080p HEVC", "Deband Required"), pick(2, web, "W", false, episodes, "WEB 1080p")}})
	w.wait(reZero4)
	w.sites.Asked()
	news := w.check()
	if len(news) != 1 || !slices.Equal(titles(news[0].Releases), []string{hidden.Title, known.Title}) {
		t.Fatalf("%+v", news)
	}
	r := news[0].Releases[0]
	if r.Seeders != 70 || r.Date.IsZero() || !r.Sure || !r.SeaDex || r.Says == nil || !r.Says.Best || !strings.HasSuffix(r.About(w.now), " · ★ SeaDex: Best, Deband required") || news[0].Releases[1].Says != nil {
		t.Errorf("%+v, %s", r, r.About(w.now))
	}
	if asked := w.sites.Asked(); !slices.Contains(asked, "page 1000") || slices.Contains(asked, "page 1002") {
		t.Errorf("only a page that may be of use is read: %q", asked)
	}
	if asked := w.seaDex.Asked(); len(asked) != 1 || !slices.Equal(asked[0], []int64{id}) {
		t.Errorf("SeaDex was asked %v", asked)
	}

	// Its page is read once, and it is news once.
	if news := w.check(); len(news) != 0 || slices.Contains(w.sites.Asked(), "page 1000") {
		t.Errorf("%+v", news)
	}

	// Without SeaDex, what it said stays, and the trouble is told.
	w.seaDex.Fail(true)
	w.check()
	if got := w.only(); got.Trouble != "SeaDex is down" || len(got.Out()) != 2 || got.Out()[0].Says == nil {
		t.Errorf("%q, %+v", got.Trouble, got.Out())
	}
}

// Broken is told of along with the warning, and the one that takes its place is
// news. What isn't whole isn't out.
func TestCheckWithWhatSeaDexWarnsOf(t *testing.T) {
	w := newWorld(t)
	w.sites.Number(reZero4, 19000, 4)
	id, episodes := w.aniListOf(reZero4)
	if episodes == 0 {
		episodes = 18
	}
	of := func(title string) releasestest.Torrent {
		return releasestest.Torrent{Title: title, AniDB: 19000, Files: episodes, Size: 40 * gib, Seeders: 70, At: w.now.AddDate(0, 0, -1)}
	}
	half, broken, fixed := of("[Half] Re Zero kara Hajimeru Isekai Seikatsu S4 (BD 1080p)"), of("[Grp] Re Zero kara Hajimeru Isekai Seikatsu S4 (BD 1080p)"), of("[Grp] Re Zero kara Hajimeru Isekai Seikatsu S4 (BD 1080p) [v2]")
	fixed.Seeders = 1
	w.sites.Post(half, broken)
	entry := seadex.Entry{AniList: id, Releases: []seadex.Release{pick(0, half, "Half", true, episodes, "BD 1080p", "Incomplete"), pick(1, broken, "Grp", true, episodes, "BD 1080p", "Broken")}}
	w.recommends(entry)
	w.wait(reZero4)
	news := w.check()
	if len(news) != 1 || !slices.Equal(titles(news[0].Releases), []string{broken.Title}) || !strings.Contains(news[0].Releases[0].About(w.now), "SeaDex: Best, broken") {
		t.Fatalf("%+v", news)
	}
	got := w.only()
	if i := slices.IndexFunc(got.Found, func(r releases.Release) bool { return r.Title == half.Title }); i < 0 || got.Why(got.Found[i]) != "incomplete" {
		t.Errorf("%+v", got.Found)
	}

	w.sites.Post(fixed)
	entry.Releases = append(entry.Releases, pick(2, fixed, "Grp", true, episodes, "BD 1080p"))
	entry.Releases[0].Tags = nil // it was completed
	w.recommends(entry)
	news = w.check()
	if len(news) != 1 || !slices.Equal(slices.Sorted(slices.Values(titles(news[0].Releases))), []string{fixed.Title, half.Title}) {
		t.Fatalf("%+v", news)
	}
	if out := titles(w.only().Out()); len(out) != 3 || out[2] != broken.Title {
		t.Errorf("what is broken comes last: %q", out)
	}

	// What it no longer has is a release like the others.
	entry.Releases = entry.Releases[1:]
	w.recommends(entry)
	w.check()
	for _, r := range w.only().Found {
		if gone := r.Title == half.Title; gone != (r.Says == nil) || gone == r.SeaDex {
			t.Errorf("%+v", r)
		}
	}
}

// What the user asked for holds for SeaDex's releases like for any other, and
// SeaDex knows more than the title says.
func TestCheckOfPicksByWords(t *testing.T) {
	w := newWorld(t)
	w.sites.Number(reZero4, 19000, 4)
	id, episodes := w.aniListOf(reZero4)
	if episodes == 0 {
		episodes = 18
	}
	bare := releasestest.Torrent{Title: "[Grp] RZ Four", Files: episodes, Size: 40 * gib, At: w.now.AddDate(0, 0, -1), Only: "nyaa"}
	w.sites.Post(bare)
	rel := pick(0, bare, "Grp", true, episodes, "BD 1080p HEVC")
	w.recommends(seadex.Entry{AniList: id, Releases: []seadex.Release{rel}})
	w.wait(reZero4, func(w *releases.Wait) { w.Words = "dual" })
	if news := w.check(); len(news) != 0 {
		t.Fatalf("%+v", news)
	}
	got := w.only()
	if len(got.Found) != 1 || got.Why(got.Found[0]) != "doesn't have “dual”" || !strings.HasPrefix(got.Found[0].Title, "[Grp] ") || !strings.HasSuffix(got.Found[0].Title, " (BD 1080p HEVC)") {
		t.Fatalf("%+v", got.Found)
	}
	rel.Dual = true
	w.recommends(seadex.Entry{AniList: id, Releases: []seadex.Release{rel}})
	w.check()
	if got := w.only(); len(got.Out()) != 1 {
		t.Errorf("%+v", got.Found)
	}
}

// Pages that are gone don't make Nyaa count as down, and what a page couldn't tell
// the first time is read later.
func TestCheckWithPagesThatAreGone(t *testing.T) {
	w := newWorld(t)
	w.sites.Number(reZero4, 19000, 4)
	id, episodes := w.aniListOf(reZero4)
	if episodes == 0 {
		episodes = 18
	}
	hidden := releasestest.Torrent{Title: "[Grp] RZ Season Four [BD 1080p HEVC]", Files: episodes, Size: 40 * gib, Seeders: 70, At: w.now.AddDate(0, 0, -1), Only: "nyaa"}
	w.sites.Post(hidden)
	var picks []seadex.Release
	for i := range 3 { // none of them is on the site
		gone := hidden
		gone.Title += fmt.Sprint(i)
		picks = append(picks, pick(100+i, gone, fmt.Sprint("Gone", i), false, episodes, "BD 1080p"))
	}
	w.recommends(seadex.Entry{AniList: id, Releases: append(picks, pick(0, hidden, "Grp", true, episodes, "BD 1080p HEVC"))})
	w.sites.Down("page", 500)
	w.wait(reZero4)
	w.check()
	if got := w.only(); len(got.Found) != 4 || got.Found[0].Seeders != 0 || got.Found[0].Title == hidden.Title {
		t.Fatalf("%+v", got.Found)
	}
	w.sites.Down("page", 0)
	w.check()
	got := w.only()
	if got.Trouble != "" || got.Found[0].Title != hidden.Title || got.Found[0].Seeders != 70 {
		t.Errorf("%q, %+v", got.Trouble, got.Found[0])
	}
	w.sites.Asked()
	w.check()
	if asked := w.sites.Asked(); !slices.ContainsFunc(asked, func(a string) bool { return strings.HasPrefix(a, "nyaa ") }) || slices.Contains(asked, "page 1000") {
		t.Errorf("asked %q", asked)
	}
}

// People put a release under this very anime, whatever its title says.
func TestCheckOfAPickThatIsCalledOtherwise(t *testing.T) {
	w := newWorld(t)
	w.sites.Number(reZero4, 19000, 4)
	id, episodes := w.aniListOf(reZero4)
	if episodes == 0 {
		t.Fatal("how many episodes?")
	}
	odd := releasestest.Torrent{Title: "[Odd] Re Zero kara Hajimeru Isekai Seikatsu 2nd Season (BD 1080p)", Files: episodes, Size: 40 * gib, At: w.now.AddDate(0, 0, -1), Only: "nyaa"}
	some := odd
	some.Title += " v2"
	w.sites.Post(odd, some)
	w.recommends(seadex.Entry{AniList: id, Releases: []seadex.Release{pick(0, odd, "Odd", true, episodes, "BD 1080p"), pick(1, some, "Odd", false, episodes-5, "BD 1080p")}})
	w.wait(reZero4)
	w.check()
	if got := w.only(); len(got.Found) != 2 || !slices.Equal(titles(got.Out()), []string{odd.Title}) {
		t.Errorf("out: %q, found %+v", titles(got.Out()), got.Found)
	}
}
