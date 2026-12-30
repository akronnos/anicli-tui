package releases_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/filelock"
	"anicli-tui/internal/releases"
	"anicli-tui/internal/releases/releasestest"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seadex/seadextest"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
	"anicli-tui/internal/tosho"
)

const (
	reZero3 = 54857
	reZero4 = 61316
	kon2    = 7791
	konFilm = 9617
	gib     = 1 << 30
)

type world struct {
	*testing.T
	sites   *releasestest.Sites
	aniList *seasonstest.Server
	seaDex  *seadextest.Server
	store   *releases.Store
	dir     string
	now     time.Time
}

func newWorld(t *testing.T) *world {
	t.Helper()
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	tosho.ResetCache()
	w := &world{T: t, dir: t.TempDir(), now: time.Date(2027, 2, 1, 12, 0, 0, 0, time.UTC)}
	w.aniList = seasonstest.Serve(t, &seasons.APIURL)
	w.sites = releasestest.Serve(t, releasestest.Addresses{Feed: &tosho.FeedURL, Arm: &releases.ArmURL, AniZip: &releases.AniZipURL})
	w.recommends()
	w.store = releases.New(filepath.Join(w.dir, "releases.json"))
	w.store.SetNow(func() time.Time { return w.now })
	return w
}

// recommends has SeaDex know entries, from now on.
func (w *world) recommends(entries ...seadex.Entry) {
	w.Helper()
	w.seaDex = seadextest.Serve(w.T, entries...)
}

// wait puts an anime on the list, as the window does.
func (w *world) wait(malID int64, with ...func(*releases.Wait)) releases.Wait {
	w.Helper()
	family, at, err := seasons.Family(context.Background(), malID)
	if err != nil || len(family) == 0 {
		w.Fatal(err)
	}
	add := releases.Wait{Anime: releases.Of(family[0], family), AnimeAt: at}
	for _, f := range with {
		f(&add)
	}
	out, added, err := w.store.Add(add)
	if err != nil || !added {
		w.Fatal(added, err)
	}
	return out
}

func (w *world) check(with ...func(*releases.Options)) []releases.News {
	w.Helper()
	opts := releases.Options{NyaaURL: w.sites.URL, Pause: time.Millisecond}
	for _, f := range with {
		f(&opts)
	}
	news, err := w.store.Check(context.Background(), opts)
	if err != nil {
		w.Fatal(err)
	}
	w.now = w.now.Add(7 * time.Hour)
	return news
}

func (w *world) only() releases.Wait {
	w.Helper()
	list, err := w.store.List()
	if err != nil || len(list) != 1 {
		w.Fatal(list, err)
	}
	return list[0]
}

func titles(rs []releases.Release) (out []string) {
	for _, r := range rs {
		out = append(out, r.Title)
	}
	return out
}

// Season 4 of an anime with a disc of its first volume, and then all of it.
func TestCheck(t *testing.T) {
	w := newWorld(t)
	w.sites.Number(reZero4, 19000, 4)
	w.sites.Number(reZero3, 18000, 3)
	at := func(days int) time.Time { return w.now.AddDate(0, 0, days) }
	w.sites.Post(
		releasestest.Torrent{Title: "[DB] Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season [Dual Audio 10bit BD1080p][HEVC-x265]", AniDB: 18000, Files: 16, Size: 9 * gib, At: at(-20)},
		releasestest.Torrent{Title: "[SubsPlease] Re Zero kara Hajimeru Isekai Seikatsu - 78 (1080p) [05BD70FE].mkv", AniDB: 19000, Files: 1, Size: gib, At: at(-30)},
		releasestest.Torrent{Title: "[ReinForce] Re Zero kara Hajimeru Isekai Seikatsu S4 Vol 1 (BDRip 1920x1080 x264 FLAC)", AniDB: 19000, Files: 4, Size: 12 * gib, At: at(-3), Cat: "1_4"},
	)
	w.wait(reZero4)
	if news := w.check(); len(news) != 0 {
		t.Fatalf("%+v", news)
	}
	got := w.only()
	if got.Anime.AniDB != 19000 || got.Anime.TVDB != 4 || got.Checked.IsZero() || got.Trouble != "" {
		t.Errorf("%+v", got)
	}
	if want := []string{"[ReinForce] Re Zero kara Hajimeru Isekai Seikatsu S4 Vol 1 (BDRip 1920x1080 x264 FLAC)"}; !slices.Equal(titles(got.Found), want) || len(got.Out()) != 0 || got.Why(got.Found[0]) != "only volume 1" {
		t.Fatalf("%q", titles(got.Found))
	}
	if asked := w.sites.Asked(); !slices.Contains(asked, "tosho 19000 bd|bluray") || !slices.Contains(asked, "nyaa zero hajimeru (bd|bluray|blu)") && !slices.ContainsFunc(asked, func(s string) bool {
		return strings.HasPrefix(s, "nyaa ((") && strings.HasSuffix(s, " (bd|bluray|blu)")
	}) || len(asked) != 3 {
		t.Errorf("%q", asked)
	}

	raw := releasestest.Torrent{Title: "[H-Enc] Re Zero kara Hajimeru Isekai Seikatsu 4th Season (BDRip 1080p HEVC FLAC)", Size: 30 * gib, At: at(0), Cat: "1_4", Only: "nyaa"}
	db := releasestest.Torrent{Title: "[DB] Re:Zero kara Hajimeru Isekai Seikatsu 4th Season [Dual Audio 10bit BD1080p][HEVC-x265]", AniDB: 19000, Files: 19, Size: 9*gib + 12345, Seeders: 80, At: at(0), SeaDex: true}
	w.sites.Post(raw, db)
	news := w.check()
	if len(news) != 1 || news[0].First || !slices.Equal(titles(news[0].Releases), []string{db.Title}) || news[0].Wait.Name() != got.Name() {
		t.Fatalf("%+v", news)
	}
	r := news[0].Releases[0]
	if r.Site != "Nyaa" || !strings.HasPrefix(r.Target, "nyaa:"+w.sites.URL+"/view/") || !strings.HasPrefix(r.Also, "tosho:") || r.Size != db.Size || r.Files != 19 || r.Seeders != 80 || !r.SeaDex || !r.Sure || !strings.HasPrefix(db.Hash(), r.Key) {
		t.Errorf("%+v", r)
	}
	if asked := w.sites.Asked(); len(asked) != 2 {
		t.Errorf("the tables were asked again: %q", asked)
	}
	got = w.only()
	if len(got.New()) != 1 || len(got.Found) != 3 || got.Found[0].Title != db.Title || got.Why(got.Found[1]) != "no subtitles" {
		t.Errorf("%q, new %q", titles(got.Found), titles(got.New()))
	}
	if news := w.check(); len(news) != 0 {
		t.Errorf("told twice: %+v", news)
	}
	if err := w.store.Saw([]releases.Wait{got}); err != nil {
		t.Fatal(err)
	}
	if err := w.store.Change(got.ID, func(w *releases.Wait) { w.Every = true }); err != nil {
		t.Fatal(err)
	}
	if got = w.only(); len(got.New()) != 0 || len(got.Out()) != 2 {
		t.Errorf("new %q, out %q", titles(got.New()), titles(got.Out()))
	}

	// On another device, where nothing was found before.
	other := releases.New(filepath.Join(t.TempDir(), "releases.json"))
	other.SetNow(func() time.Time { return w.now })
	shared, err := w.store.Export()
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Import(shared); err != nil {
		t.Fatal(err)
	}
	w.sites.Post(releasestest.Torrent{Title: "[Spartanoah] Re:ZERO Season 4 (BD 1080p HEVC Opus 2.0) [Dual Audio]", AniDB: 19000, Files: 19, Size: 20 * gib, At: at(1)})
	w.store = other
	if news := w.check(); len(news) != 1 || !news[0].First || len(news[0].Releases) != 1 || !strings.HasPrefix(news[0].Releases[0].Title, "[Spartanoah]") {
		t.Errorf("%+v", news)
	}
}

func TestCheckFilm(t *testing.T) {
	w := newWorld(t)
	w.now = time.Date(2012, 8, 1, 0, 0, 0, 0, time.UTC)
	w.sites.Post(
		releasestest.Torrent{Title: "[Racist] K-ON! Movie (BD 1080p x264 10-bit FLAC) [Dual Audio]", At: w.now.AddDate(0, 0, -5), Size: 8 * gib},
		releasestest.Torrent{Title: "[X] K-ON! Movie [1080p CAM]", At: w.now.AddDate(0, 0, -100), Size: 2 * gib},
		releasestest.Torrent{Title: "[X] K-ON! Movie [WEB-DL 1080p]", At: w.now.AddDate(0, 0, -50), Size: 3 * gib},
		releasestest.Torrent{Title: "[MTBB] K-ON! S2 (BD 1080p) | K-ON!!", At: w.now.AddDate(0, 0, -6), Size: 30 * gib},
	)
	wait := w.wait(konFilm)
	news := w.check() // no table has its number
	if len(news) != 1 || !news[0].First || !slices.Equal(titles(news[0].Releases), []string{"[Racist] K-ON! Movie (BD 1080p x264 10-bit FLAC) [Dual Audio]"}) {
		t.Fatalf("%+v", news)
	}
	w.sites.Asked()
	if err := w.store.Change(wait.ID, func(w *releases.Wait) { w.Web = true }); err != nil {
		t.Fatal(err)
	}
	if got := w.only(); !got.Due(w.now) || !got.Checked.IsZero() {
		t.Error("the web wasn't looked at yet, and nobody will")
	}
	w.check()
	if got := titles(w.only().Out()); len(got) != 2 || !slices.Contains(got, "[X] K-ON! Movie [WEB-DL 1080p]") {
		t.Errorf("%q", got)
	}
	if asked := w.sites.Asked(); len(asked) != 2 || slices.ContainsFunc(asked, func(s string) bool { return strings.HasPrefix(s, "arm") || strings.Contains(s, "bluray") }) {
		t.Errorf("%q", asked)
	}
	w.now = w.now.AddDate(0, 0, 3)
	w.sites.Number(konFilm, 8000, 0)
	w.check()
	if got := w.only(); got.Anime.AniDB != 8000 {
		t.Errorf("its number is known by now: %+v", got.Anime)
	}
}

func TestCheckWhenSitesFail(t *testing.T) {
	w := newWorld(t)
	w.sites.Number(reZero4, 19000, 4)
	w.sites.Post(releasestest.Torrent{Title: "[DB] Re:Zero kara Hajimeru Isekai Seikatsu 4th Season [BD1080p]", AniDB: 19000, Files: 19, Size: 9 * gib, At: w.now})
	w.wait(reZero4)
	w.sites.Down("nyaa", 503)
	w.sites.Down("tosho", 500)
	w.sites.Down("arm", 500)
	started := w.now
	if news := w.check(); len(news) != 0 {
		t.Fatalf("%+v", news)
	}
	got := w.only()
	if !got.Checked.IsZero() || !got.Tried.Equal(started) || got.Trouble != "Nyaa is down; AnimeTosho is down" {
		t.Errorf("%+v", got)
	}
	if got.Anime.AniDB != 19000 {
		t.Error("the second table wasn't asked")
	}
	w.sites.Down("tosho", 0)
	w.sites.Busy("tosho", 1) // asked again a moment later
	if news := w.check(); len(news) != 1 {
		t.Fatalf("%+v", news)
	}
	if got := w.only(); got.Checked.IsZero() || got.Trouble != "Nyaa is down" {
		t.Errorf("%+v", got)
	}
	w.sites.Down("nyaa", 0)
	w.sites.Down("tosho", 404)
	w.check()
	if got := w.only(); got.Trouble != "AnimeTosho answered with error 404" || len(got.Out()) != 1 {
		t.Errorf("%+v", got)
	}

	// A site that doesn't answer isn't asked about every single anime.
	for _, id := range []int64{reZero3, kon2, konFilm} {
		w.wait(id)
	}
	w.sites.Asked()
	w.sites.Down("tosho", 0)
	w.sites.Down("nyaa", 503)
	w.check()
	n := 0
	for _, s := range w.sites.Asked() {
		if strings.HasPrefix(s, "nyaa") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("asked %d times", n)
	}
}

// With no number to go by, what is waited for may be behind many releases of
// the other seasons.
func TestCheckReadsMorePages(t *testing.T) {
	w := newWorld(t)
	for i := range 160 {
		w.sites.Post(releasestest.Torrent{Title: fmt.Sprintf("[X] Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season - %03d (BD 1080p)", i), Files: 1, Size: gib, At: w.now.Add(-time.Duration(i) * 2 * time.Hour)})
	}
	w.sites.Post(releasestest.Torrent{Title: "[DB] Re:Zero kara Hajimeru Isekai Seikatsu 4th Season [BD1080p]", Files: 19, Size: 9 * gib, At: w.now.AddDate(0, 0, -30)})
	w.wait(reZero4)
	if news := w.check(); len(news) != 1 || len(news[0].Releases) != 1 {
		t.Fatalf("%+v", news)
	}
	w.sites.Asked()
	w.check() // by now only what is newer than the last time matters
	if asked := w.sites.Asked(); len(asked) != 4 {
		t.Errorf("%d requests: %q", len(asked), asked)
	}
}

// What is told of the subtitles is where a release is listed, and its name.
func TestCheckTellsSubtitles(t *testing.T) {
	w := newWorld(t)
	w.sites.Number(reZero4, 19000, 4)
	want := map[string]string{}
	post := func(why string, r releasestest.Torrent) {
		r.AniDB, r.Files, r.Size, r.At = 19000, 19, 9*gib, w.now
		w.sites.Post(r)
		want[r.Title] = why
	}
	post("", releasestest.Torrent{Title: "[Erai-raws] Re:Zero kara Hajimeru Isekai Seikatsu 4th Season [BD 1080p]", Only: "tosho"})
	post("no subtitles", releasestest.Torrent{Title: "[H-Raws] Re:Zero kara Hajimeru Isekai Seikatsu 4th Season [BD 1080p]", Only: "tosho"})
	post("no subtitles", releasestest.Torrent{Title: "[X] Re:Zero kara Hajimeru Isekai Seikatsu 4th Season [BD 1080p]", Cat: "1_4"})
	post("subtitles in another language", releasestest.Torrent{Title: "[Y] Re:Zero kara Hajimeru Isekai Seikatsu 4th Season [BD 1080p]", Cat: "1_3"})
	post("", releasestest.Torrent{Title: "[Z] Re:Zero kara Hajimeru Isekai Seikatsu 4th Season [BD 1080p] [PT-BR]", Cat: "1_3"})
	w.wait(reZero4)
	w.check()
	got := w.only()
	for _, r := range got.Found {
		if why, ok := want[r.Title]; !ok || got.Why(r) != why {
			t.Errorf("%q: %q, want %q", r.Title, got.Why(r), why)
		}
		delete(want, r.Title)
	}
	if len(want) > 0 {
		t.Errorf("not found: %q", want)
	}
}

// Who waits for the web too isn't told of the weekly episodes.
func TestCheckForTheWeb(t *testing.T) {
	w := newWorld(t)
	w.sites.Number(reZero4, 19000, 4)
	const whole = "[Judas] Re:Zero kara Hajimeru Isekai Seikatsu (Season 4) [WEB 1080p][HEVC] (Batch)"
	w.sites.Post(
		releasestest.Torrent{Title: whole, AniDB: 19000, Files: 19, Size: 6 * gib, At: w.now},
		releasestest.Torrent{Title: "[SubsPlease] Re:Zero kara Hajimeru Isekai Seikatsu S4 - 05 (1080p) [05BD70FE].mkv", AniDB: 19000, Files: 1, Size: gib, At: w.now},
		releasestest.Torrent{Title: "[X] Re:Zero kara Hajimeru Isekai Seikatsu S4 Vol 1 (BD 1080p)", AniDB: 19000, Files: 4, Size: 9 * gib, At: w.now},
	)
	w.wait(reZero4, func(a *releases.Wait) { a.Web = true })
	if news := w.check(); len(news) != 1 || !slices.Equal(titles(news[0].Releases), []string{whole}) {
		t.Errorf("%+v", news)
	}
	if got := titles(w.only().Found); len(got) != 2 || slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "[SubsPlease]") }) {
		t.Errorf("found %q", got)
	}
	if asked := w.sites.Asked(); !slices.Contains(asked, "tosho 19000 size-d") { // the largest come first
		t.Errorf("asked %q", asked)
	}
}

// A check may be cut short: the next one begins with what that left out.
func TestCheckTakesTurns(t *testing.T) {
	w := newWorld(t)
	first := w.wait(reZero4)
	other := w.wait(reZero3)
	for _, only := range []string{first.ID, other.ID} { // whichever the list has first
		w.check(func(o *releases.Options) { o.Which = func(w releases.Wait) bool { return w.ID == only } })
		var order []string
		w.check(func(o *releases.Options) { o.OnStep = func(s releases.Step) { order = append(order, s.Wait.ID) } })
		if len(order) != 2 || order[1] != only {
			t.Errorf("after %s alone, %q", only, order)
		}
	}
}

// The user goes on using the list while a check is on.
func TestCheckWhileTheListChanges(t *testing.T) {
	w := newWorld(t)
	w.sites.Post(
		releasestest.Torrent{Title: "[DB] Re:Zero kara Hajimeru Isekai Seikatsu 4th Season [BD1080p]", Files: 19, Size: 9 * gib, At: w.now},
		releasestest.Torrent{Title: "[DB] Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season [BD1080p]", Files: 16, Size: 9 * gib, At: w.now},
	)
	gone, words := w.wait(reZero3), w.wait(reZero4)
	news := w.check(func(o *releases.Options) {
		o.OnStep = func(s releases.Step) {
			if s.Total != 2 || s.Done > 1 {
				t.Errorf("%+v", s)
			}
			change := func(w *releases.Wait) { w.State = releases.Gone }
			if s.Wait.ID == words.ID {
				change = func(w *releases.Wait) { w.Words = "dual" }
			}
			if err := w.store.Change(s.Wait.ID, change); err != nil {
				t.Error(err)
			}
		}
	})
	if len(news) != 0 {
		t.Errorf("%+v", news)
	}
	if got := w.only(); got.ID == gone.ID || got.Words != "dual" || len(got.Found) != 1 || got.Checked.IsZero() {
		t.Errorf("%+v", got)
	}

	// It is marked as the user's while it is being looked for.
	if err := w.store.Change(words.ID, func(w *releases.Wait) { w.State, w.Found = releases.Waiting, nil }); err != nil {
		t.Fatal(err)
	}
	w.check(func(o *releases.Options) {
		o.OnStep = func(s releases.Step) {
			_ = w.store.Change(s.Wait.ID, func(w *releases.Wait) { w.State = releases.Got })
		}
	})
	if got := w.only(); got.State != releases.Got || len(got.Found) != 0 {
		t.Errorf("%+v", got)
	}
	if err := w.store.Change(words.ID, func(w *releases.Wait) { w.State = releases.Waiting }); err != nil {
		t.Fatal(err)
	}

	// The web is asked for while the discs are being looked for.
	w.check(func(o *releases.Options) {
		o.OnStep = func(s releases.Step) { _ = w.store.Change(s.Wait.ID, func(w *releases.Wait) { w.Web = true }) }
	})
	if got := w.only(); !got.Due(w.now.Add(-7 * time.Hour)) {
		t.Error("the web won't be looked at")
	}

	ctx, cancel := context.WithCancel(context.Background())
	_, err := w.store.Check(ctx, releases.Options{NyaaURL: w.sites.URL, OnStep: func(releases.Step) { cancel() }})
	if !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	lock, held, err := filelock.Try(filepath.Join(w.dir, "releases.check.lock"))
	if err != nil || !held {
		t.Fatal("still held", err)
	}
	if _, err := w.store.Check(context.Background(), releases.Options{NyaaURL: w.sites.URL}); !errors.Is(err, releases.ErrChecking) {
		t.Error(err)
	}
	lock.Release()
	if news, err := w.store.Check(context.Background(), releases.Options{Which: func(releases.Wait) bool { return false }}); news != nil || err != nil {
		t.Error(news, err)
	}
}

// An anime is looked up again: when it was put on the list, nobody knew how
// many episodes it would have.
func TestCheckLearnsOfTheAnime(t *testing.T) {
	w := newWorld(t)
	w.wait(reZero4, func(a *releases.Wait) {
		a.Anime.Episodes, a.Anime.Others, a.AnimeAt = 0, nil, a.AnimeAt.Add(-time.Hour)
	})
	w.check()
	if got := w.only(); got.Anime.Episodes == 0 || len(got.Anime.Others) < 10 {
		t.Errorf("%+v", got.Anime)
	}
}
