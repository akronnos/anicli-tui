package tui

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/compare"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/releases"
	"anicli-tui/internal/releases/releasestest"
	"anicli-tui/internal/seadex/seadextest"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
	"anicli-tui/internal/tosho"
	"anicli-tui/internal/transfer"
)

// relTest is aniCLI with sites that have releases, and Re:Zero in focus in
// the catalog.
type relTest struct {
	*Model
	t       *testing.T
	sites   *releasestest.Sites
	aniList *seasonstest.Server
	file    string
	sounds  []string
}

const (
	relBD    = "[DB] Re:Zero kara Hajimeru Isekai Seikatsu 4th Season [Dual Audio 10bit BD1080p][HEVC-x265]"
	relVol   = "[ReinForce] Re:Zero kara Hajimeru Isekai Seikatsu 4th Season Vol.1 (BDRip 1920x1080 x264 FLAC)"
	relRemux = "[Blue] Re:Zero kara Hajimeru Isekai Seikatsu S04 [BD Remux 1080p AVC]"
)

func newRelTest(t *testing.T, w, h int) *relTest {
	t.Helper()
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	tosho.ResetCache()
	r := &relTest{Model: muxTestModel(t, w, h), t: t, file: filepath.Join(t.TempDir(), "releases.json")}
	r.aniList = seasonstest.Serve(t, &seasons.APIURL)
	seadextest.Serve(t)
	r.sites = releasestest.Serve(t, releasestest.Addresses{Feed: &tosho.FeedURL, Arm: &releases.ArmURL, AniZip: &releases.AniZipURL})
	r.sites.Number(61316, 19000, 4)
	r.settings.NyaaBaseURL = r.sites.URL
	r.releases.store, r.releases.pause = releases.New(r.file), time.Millisecond
	r.catAll = []catalog.Entry{reZeroEntry("x.jpg")}
	r.tab = TabCatalog
	r.filterCatalog()
	r.sound = func(title, text string) { r.sounds = append(r.sounds, title+"|"+text) }
	return r
}

func torrent(title string, files int, gib int64) releasestest.Torrent {
	return releasestest.Torrent{Title: title, AniDB: 19000, Files: files, Size: gib << 30, Seeders: 45, At: time.Now().Add(-50 * time.Hour)}
}

// press presses keys, and waits for what they start.
func (r *relTest) press(ks ...string) {
	r.t.Helper()
	for _, k := range ks {
		_, cmd := r.Update(keyMsgFromString(k))
		follow(r.Model, cmd)
	}
}

func (r *relTest) typed(text string) {
	for _, c := range text {
		pressKey(r.Model, c)
	}
}

// tick is the clock's: it starts what is due, and waits for it.
func (r *relTest) tick() {
	r.t.Helper()
	r.releases.next = time.Time{}
	follow(r.Model, r.releasesTick(time.Now()))
}

// later has all that is waited for look as if it had been searched for long ago.
func (r *relTest) later() {
	r.t.Helper()
	raw, err := os.ReadFile(r.file)
	if err != nil {
		r.t.Fatal(err)
	}
	var list map[string][]map[string]any
	if err := json.Unmarshal(raw, &list); err != nil {
		r.t.Fatal(err)
	}
	for _, w := range list["waits"] {
		w["checked"], w["tried"] = time.Now().Add(-30*time.Hour), time.Now().Add(-30*time.Hour)
	}
	raw, _ = json.Marshal(list)
	if err := os.WriteFile(r.file, raw, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// shows wants texts on the screen, which is only looked at in English.
func (r *relTest) shows(want ...string) {
	r.t.Helper()
	if inEnglish() {
		wantOnScreen(r.t, r.Model, want...)
	}
}

func (r *relTest) hides(texts ...string) {
	r.t.Helper()
	view := strings.Join(strings.Fields(screen(r.Model)), " ")
	for _, s := range texts {
		if strings.Contains(view, s) {
			r.t.Fatalf("%q is in:\n%s", s, screen(r.Model))
		}
	}
}

// The season of the anime in focus is waited for, and the window tells how
// far it is; once it is out, aniCLI says so by itself.
func TestReleasesFromAddingToOut(t *testing.T) {
	r := newRelTest(t, 90, 40)
	r.sites.Post(torrent(relVol, 5, 9))
	r.press("L")
	r.shows("The BD of a season", "a shows the seasons")
	r.press("a")
	r.shows("Of the anime in focus, Re:ZERO:", "› Re:Zero kara Hajimeru Isekai Seikatsu 4th Season", "19 ep.")
	if first := r.releases.add.found[0]; first.MALID != 65450 {
		t.Fatalf("the latest isn't first: %+v", first)
	}
	r.press("enter")
	r.shows("Awaited releases", "4th Season", "For now: only volume 1", "Will do: BD", "Looked for now")
	if len(r.releases.waits) != 1 || r.releases.waits[0].Anime.MAL != 61316 || r.releases.waits[0].Anime.AniDB != 19000 {
		t.Fatalf("%+v", r.releases.waits)
	}

	// Added again, it stays as it is.
	r.press("a")
	r.shows("✓ on the list")
	r.press("down", "up", "enter")
	if len(r.releases.waits) != 1 || !strings.Contains(r.statusMsg, "is on the list already") {
		t.Fatalf("%q, %d on the list", r.statusMsg, len(r.releases.waits))
	}

	// With the window closed, nothing is searched before it is time...
	r.press("esc")
	r.sites.Post(torrent(relBD, 19, 30))
	r.sites.Asked()
	r.tick()
	if asked := r.sites.Asked(); len(asked) != 0 {
		t.Fatalf("too early: %q", asked)
	}
	r.hides(" out ")
	r.later()
	r.tick()
	r.shows("Out: Re:Zero kara Hajimeru Isekai Seikatsu 4th Season · L shows them", " out ")
	if len(r.sounds) != 1 || !strings.Contains(r.sounds[0], "4th Season|[DB] BD 1080p HEVC dual · 30.0 GiB") {
		t.Fatalf("sounds %q", r.sounds)
	}
	// ...and a tap on the mark in the header opens the window.
	r.statusMsg = ""
	r.Update(tea.MouseMsg{X: r.frame.relBadge[0], Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if r.modal != ModalReleases {
		t.Fatal("the mark in the header does nothing")
	}
	r.shows("Out · new", "[DB] BD 1080p HEVC dual · 30.0 GiB · S:45 · 2 days ago")
	r.press("enter")
	r.shows("What will do (1)", "› "+relBD, "new · [DB]", "Won't do (1)", "only volume 1 · [ReinForce]")
	r.press("esc", "esc")
	if r.modal != ModalNone || r.releases.news != 0 {
		t.Fatalf("modal %v, %d new", r.modal, r.releases.news)
	}
	r.hides(" out ")
	r.press("L")
	r.shows("Out", "[DB] BD")
	r.hides("new ·", "· new")

	// Turned off, only r searches.
	r.settings.ReleaseChecks = false
	r.sites.Post(torrent(relRemux, 19, 100))
	r.later()
	r.tick()
	r.shows("aniCLI only looks with r", "Out")
	r.hides("2 releases")
	r.press("r")
	r.shows("Out: 2 releases · new")
	if !strings.HasPrefix(r.statusMsg, "Out: ") || strings.Contains(r.statusMsg, "L shows") { // it's open
		t.Fatalf("status %q", r.statusMsg)
	}
	r.press("r")
	if !strings.Contains(r.statusMsg, "Nothing new") {
		t.Fatalf("status %q", r.statusMsg)
	}
	if len(r.sounds) != 2 {
		t.Fatalf("sounds %q", r.sounds)
	}
}

// Any anime is found by its name, and one that is out already tells so at
// once, without a sound.
func TestReleasesAddByName(t *testing.T) {
	r := newRelTest(t, 42, 37)
	r.catAll, r.catVis = nil, nil
	r.sites.Post(releasestest.Torrent{Title: "[Umi] K-ON! Movie (BD 1080p HEVC)", Files: 1, Size: 8 << 30, Seeders: 3, At: time.Now().Add(-1000 * time.Hour)})
	r.press("L", "a")
	r.shows("Type the name")
	r.press("enter") // nothing to do
	r.typed("none like that")
	r.press("enter")
	r.shows("Nothing has that name on AniList")
	r.releases.add.in.SetValue("")
	r.typed("k-on movie")
	r.shows("↵ Look up")
	r.press("enter")
	r.shows("Movie · 12/2011", "↵ Wait")
	r.press("enter")
	r.shows("Out · new", "[Umi] BD 1080p HEVC · 8.0 GiB")
	if len(r.sounds) != 0 || r.releases.view != relList {
		t.Fatalf("sounds %q, view %v", r.sounds, r.releases.view)
	}

	// Without AniList there is nothing to choose from.
	r.aniList.Fail.Store(1000)
	r.press("a")
	r.typed("clannad")
	r.press("enter")
	r.shows("AniList didn't answer")
	r.press("esc")
	if r.modal != ModalReleases || r.releases.view != relList {
		t.Fatal("esc doesn't go back to the list")
	}
}

// The MAL tab's anime may not be in the catalog.
func TestReleasesAddFromMAL(t *testing.T) {
	r := newRelTest(t, 42, 37)
	r.malConnected, r.tab = true, TabMAL
	r.malRaw = []mal.UserAnimeItem{{Node: mal.AnimeNode{ID: 7791, Title: "K-On!!"}}}
	r.rematchMAL()
	r.press("L", "a")
	r.shows("Of the anime in focus, K-On!!:", "› K-ON!!", "Movie")
}

// What came out can be seen, fetched and compared as in the searches, and
// Esc comes back to the window.
func TestReleasesActions(t *testing.T) {
	r := newRelTest(t, 90, 40)
	r.compareSearch = func(context.Context, string, compare.SearchOptions) ([]compare.Found, []string, error) {
		return nil, nil, nil
	}
	r.compareRead = func(_ context.Context, target string, _ compare.Options) compare.Source {
		return compare.Source{Target: target}
	}
	r.sites.Post(torrent(relBD, 19, 30), torrent(relRemux, 19, 100), torrent(relVol, 5, 9))
	r.press("L", "a")
	r.press("enter", "enter")
	rows := r.releases.rows()
	if len(rows) != 3 || rows[0].why != "" || rows[1].why != "" || rows[2].why == "" {
		t.Fatalf("%+v", rows)
	}
	one, two := rows[0].Target, rows[1].Target
	r.press("down")
	for _, key := range []string{"d", "s", "w"} {
		keys(r.Model, key)
		got := map[string][]string{"d": r.dlTargets, "s": r.streamTargets, "w": r.saveListTargets}[key]
		if r.modal == ModalReleases || !slices.Equal(got, []string{two}) {
			t.Fatalf("%s: window %v with %q", key, r.modal, got)
		}
		r.shows("Re:Zero kara Hajimeru") // the title, not an address
		r.press("esc")
		if r.modal != ModalReleases || r.releases.view != relOne || r.releases.at != 1 {
			t.Fatalf("esc after %s: window %v, view %v, row %d", key, r.modal, r.releases.view, r.releases.at)
		}
	}
	keys(r.Model, "enter")
	if r.modal != ModalRemotePeek || r.peekTarget != two || r.peekName != rows[1].Title {
		t.Fatalf("enter: window %v of %q", r.modal, r.peekTarget)
	}
	r.press("esc")
	if r.modal != ModalReleases {
		t.Fatalf("esc after the files: window %v", r.modal)
	}

	// Space marks some of them.
	r.press("up", " ", " ")
	r.shows("● " + rows[0].Title[:20])
	r.press("F")
	if r.modal != ModalCompare || len(r.compare.rows) != 2 || r.compare.rows[0].target != one {
		t.Fatalf("F: window %v, %+v", r.modal, r.compare.rows)
	}
	r.press("esc")
	if r.modal != ModalReleases {
		t.Fatalf("esc after comparing: window %v", r.modal)
	}

	// From elsewhere, Esc goes where it always did.
	keys(r.Model, "d")
	r.modal = ModalNone // as when it is started
	keys(r.Model, "j", "d")
	if r.modal != ModalDownload {
		t.Fatalf("window %v", r.modal)
	}
	r.press("esc")
	if r.modal != ModalNone {
		t.Fatalf("esc goes to window %v", r.modal)
	}
}

// What will do is chosen for each.
func TestReleasesChoices(t *testing.T) {
	r := newRelTest(t, 42, 40)
	raw := torrent("[Cru-Raws] Re:Zero kara Hajimeru Isekai Seikatsu 4th Season (BD 1080p)", 19, 60)
	raw.Cat = "1_4"
	r.sites.Post(torrent(relRemux, 19, 100), torrent("[Green] Re:Zero kara Hajimeru Isekai Seikatsu S04 (WEB-DL 1080p) [Batch]", 19, 20), raw)
	r.press("L", "a")
	r.press("enter")
	r.shows("Out · new", "Blue")
	r.press("e", " ")
	r.shows("What will do", "[✓] A complete WEB version too", "[ ] Discs too")
	r.press("esc") // it takes another search
	r.shows("Out: 2 releases", "Will do: BD, or complete WEB")
	r.press("e", "down", "enter", "down")
	r.typed("-remux")
	r.shows("[✓] Discs too", "-remux")
	r.press("enter")
	r.shows("Out: 2 releases", "discs too, without subtitles or in another language · -remux")
	w := r.releases.waits[0]
	if !w.Web || !w.Every || w.Words != "-remux" || slices.ContainsFunc(w.Out(), func(x releases.Release) bool { return x.Title == relRemux }) {
		t.Fatalf("%+v", w)
	}
	r.press("enter")
	r.shows("Won't do (1)", "has “remux”")

	r.press("t")
	r.press("esc")
	r.shows("✓ You have it")
	r.sites.Asked()
	r.later()
	r.tick()
	r.press("r")
	if asked := r.sites.Asked(); len(asked) != 0 || !strings.Contains(r.statusMsg, "You have everything") {
		t.Fatalf("asked %q, status %q", asked, r.statusMsg)
	}
	r.press("t")
	r.hides("You have it")
	r.press("x")
	r.shows("The BD of a season")
	if list, err := r.releases.store.List(); err != nil || len(list) != 0 {
		t.Fatalf("%+v, err %v", list, err)
	}
}

// A transfer of the whole release ends the wait.
func TestReleasesGotByATransfer(t *testing.T) {
	r := newRelTest(t, 90, 40)
	r.sites.Post(torrent(relBD, 19, 30))
	r.press("L", "a")
	r.press("enter", "enter", "esc", "esc")
	target := r.releases.waits[0].Out()[0].Target
	fail := true
	r.runSaved = func(_ context.Context, j queue.Job, _ queue.Env, tr *transfer.Tracker) error {
		if fail {
			tr.SetStage(transfer.StageCancelled, "Cancelled")
			return context.Canceled
		}
		tr.SetStage(transfer.StageDone, "ready")
		return nil
	}
	state := func() releases.State {
		list, err := r.releases.store.List()
		if err != nil || len(list) != 1 {
			t.Fatalf("%+v, err %v", list, err)
		}
		return list[0].State
	}
	for _, c := range []struct {
		what string
		job  queue.Job
		fail bool
		got  bool
	}{
		{"cancelled", queue.Job{Kind: queue.Download, Targets: []string{target}}, true, false},
		{"only what fits", queue.Job{Kind: queue.Download, Targets: []string{target}, WhatFits: true}, false, false},
		{"one file", queue.Job{Kind: queue.Download, Targets: []string{target + "|ep01.mkv"}}, false, false},
		{"another torrent", queue.Job{Kind: queue.Stream, Targets: []string{"nyaa:1"}}, false, false},
		{"covers of it", queue.Job{Kind: queue.Covers, Targets: []string{target}}, false, false},
		{"all of it", queue.Job{Kind: queue.Stream, Targets: []string{"nyaa:1", target}}, false, true},
	} {
		fail = c.fail
		done := r.jobsFinished.Load()
		r.enqueueSaved(c.job, "", "", nil)
		waitUntil(t, c.what, func() bool { return r.jobsFinished.Load() > done })
		if got := state() == releases.Got; got != c.got {
			t.Fatalf("%s: got is %v", c.what, got)
		}
	}
	r.tick()
	if !strings.Contains(r.statusMsg, "You have Re:Zero") || r.releases.waits[0].State != releases.Got {
		t.Fatalf("status %q, %+v", r.statusMsg, r.releases.waits)
	}
}

// The card of its transfer has a torrent's name, not the number in its link.
func TestTorrentsAreTransferredByName(t *testing.T) {
	r := newRelTest(t, 90, 40)
	r.sites.Post(torrent(relBD, 19, 30))
	r.runSaved = func(_ context.Context, _ queue.Job, _ queue.Env, tr *transfer.Tracker) error {
		tr.SetStage(transfer.StageDone, "ready")
		return nil
	}
	r.press("L", "a")
	r.press("enter", "enter", "d")
	if len(r.dlTargets) != 1 {
		t.Fatalf("to be downloaded: %q", r.dlTargets)
	}
	target := r.dlTargets[0]
	r.startDownloadJobWithOpts([]string{target}, t.TempDir(), "", false, false, transfer.ReencodeOptions{}, false)
	r.startDownloadJobWithOpts([]string{target + "|ep01.mkv"}, t.TempDir(), "", false, false, transfer.ReencodeOptions{}, false)
	r.startStreamJobWithOpts([]backup.Batch{{Targets: []string{target}}}, "bk:Animes", "secret", false, false, transfer.ReencodeOptions{})
	want := map[string]bool{"↓ " + relBD: true, "↓ ep01.mkv": true, "↑ Stream " + relBD: true}
	for _, j := range r.jobs {
		if !want[j.Label] {
			t.Errorf("a card is called %q", j.Label)
		}
		delete(want, j.Label)
	}
	if len(want) > 0 {
		t.Errorf("no cards for %v", want)
	}
	waitUntil(t, "the transfers", func() bool { return r.jobsFinished.Load() == 3 })
}

// What a site answers with is told, and one added during a search is
// searched for after it.
func TestReleasesWhenSitesFail(t *testing.T) {
	r := newRelTest(t, 42, 37)
	r.sites.Down("nyaa", 503)
	r.sites.Down("tosho", 503)
	r.press("L", "a")
	r.press("enter")
	r.shows("Nyaa is down; AnimeTosho is down")

	r.sites.Down("nyaa", 0)
	r.sites.Down("tosho", 0)
	first := r.searchReleases([]string{r.releases.waits[0].ID}, false)
	r.press("a")
	for r.releases.add.found[r.releases.add.cur].MALID == 61316 {
		r.press("down")
	}
	r.press("enter")
	if len(r.releases.waits) != 2 || len(r.releases.queued) != 1 {
		t.Fatalf("%d on the list, queued %q", len(r.releases.waits), r.releases.queued)
	}
	r.shows("Not looked for yet")
	follow(r.Model, first)
	for _, w := range r.releases.waits {
		if w.Checked.IsZero() || w.Trouble != "" {
			t.Errorf("%s: searched at %v, %q", w.Name(), w.Checked, w.Trouble)
		}
	}
	if r.releases.busy || len(r.releases.queued) != 0 {
		t.Fatal("still searching")
	}
}

// Whatever the window shows, it fits; on short screens ? shows the keys.
func TestReleasesFit(t *testing.T) {
	for _, size := range [][2]int{{36, 14}, {42, 21}, {42, 37}, {66, 20}, {120, 40}} {
		r := newRelTest(t, size[0], size[1])
		r.sites.Post(torrent(relBD, 19, 30), torrent(relRemux, 19, 100), torrent(relVol, 5, 9))
		fits := func(what string) {
			t.Helper()
			assertFits(t, r.View(), size[0], size[1], what)
		}
		r.press("L")
		fits("empty")
		r.press("a")
		for range r.releases.add.found {
			fits("adding")
			at := r.releases.add.cur
			title := r.releases.add.found[at].Title
			r.shows("› " + strings.Join(strings.Fields(title)[:2], " "))
			r.press("enter", "a")
			for r.releases.add.cur < at {
				r.press("down")
			}
			r.press("down")
		}
		r.press("esc")
		for range r.releases.waits {
			fits("list")
			r.press("enter")
			for range r.releases.rows() {
				fits("one")
				r.press("down")
			}
			r.press("?")
			fits("keys")
			if short := size[1] < 24; short != r.more.open {
				t.Errorf("%v: help is %v", size, r.more.open)
			}
			r.press("esc")
			if r.releases.view == relOne {
				r.press("esc")
			}
			r.press("e")
			for range 3 {
				fits("what will do")
				r.press("down")
			}
			r.press("esc", "down")
			if r.releases.view != relList || r.modal != ModalReleases {
				t.Fatalf("%v: view %v, window %v", size, r.releases.view, r.modal)
			}
		}
	}
}

// Whatever there is to say, nothing loses its end on a phone, even with its
// keyboard open.
func TestReleasesOnNarrowScreens(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		now := time.Now()
		const long = "Youkoso Jitsuryoku Shijou Shugi no Kyoushitsu e 4th Season: 2-nensei-hen 1 Gakki"
		bd := releases.Release{Key: "a", Target: "nyaa:1", Site: "Nyaa", Title: "[Spartanoah] Youkoso Jitsuryoku Shijou Shugi no Kyoushitsu e S04 (BD 1080p HEVC 10bit FLAC Dual-Audio) | Classroom of the Elite Season 4", Size: 23 << 30, Seeders: 145, Date: now.AddDate(0, 0, -3), Fit: releases.All, SeaDex: true}
		remux := releases.Release{Key: "b", Target: "nyaa:2", Site: "Nyaa", Title: "[UmaruMeowsterSubs] Youkoso Jitsuryoku Shijou Shugi no Kyoushitsu e S04 (BD Remux 1080p AVC FLAC LPCM) [Dual Audio]", Size: 106 << 30, Seeders: 5, Date: now.AddDate(0, 0, -5), Fit: releases.All}
		disc := releases.Release{Key: "c", Target: "nyaa:3", Site: "Nyaa", Title: "[BDMV] Youkoso Jitsuryoku Shijou Shugi no Kyoushitsu e 4th Season Vol.1-3", Size: 120 << 30, Date: now.AddDate(0, 0, -9), Fit: releases.Some, Subs: releases.NoSubs}
		waits := []releases.Wait{
			{ID: "anilist:1", Anime: releases.Anime{AniList: 1, Names: []string{long}, Year: 2026, Month: 4, Episodes: 13}, Found: []releases.Release{bd, remux, disc}, Checked: now, Tried: now},
			{ID: "anilist:2", Anime: releases.Anime{AniList: 2, Names: []string{"Mushoku Tensei III: Isekai Ittara Honki Dasu"}, Year: 2026, Month: 7}, Found: []releases.Release{disc}, Checked: now, Tried: now, Trouble: "Nyaa: the site didn't answer: it took too long (try again in a moment)"},
			{ID: "anilist:3", Anime: releases.Anime{AniList: 3, Names: []string{"Mahou Shoujo Madoka★Magica Movie 4: Walpurgis no Kaiten"}, Year: now.Year() + 1, Month: 2, Film: true}, Checked: now, Tried: now, Web: true, Every: true, Words: "dual 1080p -remux -\"dubbed in spanish\""},
			{ID: "anilist:4", Anime: releases.Anime{AniList: 4, Names: []string{"Gochuumon wa Usagi desu ka? Movie: ～We Are Family!～"}}, State: releases.Got, Checked: now, Tried: now},
		}
		for name, open := range map[string]func(r *relTest){
			"list":     func(r *relTest) {},
			"last":     func(r *relTest) { r.press("up") },
			"keys":     func(r *relTest) { r.press("?") },
			"releases": func(r *relTest) { r.press("enter") },
			"marked":   func(r *relTest) { r.press("enter", " ", "down", " ") },
			"none":     func(r *relTest) { r.press("down", "down", "enter") },
			"downloading": func(r *relTest) {
				r.press("enter", "d")
				r.shows("1 target(s)", "[Spartanoah] Youkoso Jitsuryoku Shijou Shugi no Kyoushitsu e S04 (BD 1080p HEVC")
			},
			"sending": func(r *relTest) {
				r.press("enter", "s")
				r.shows("1 target(s)", "[Spartanoah] Youkoso Jitsuryoku Shijou Shugi no Kyoushitsu e S04 (BD 1080p HEVC")
			},
			"what will do": func(r *relTest) {
				r.press("down", "down", "e", "down", "down")
			},
			"adding": func(r *relTest) { r.press("a") },
			"adding, nothing found": func(r *relTest) {
				r.press("a")
				r.typed("/a name that nobody gave to any anime")
				r.press("enter")
			},
			"adding without AniList": func(r *relTest) {
				seasons.APIURL = "http://127.0.0.1:1"
				r.press("a")
				r.typed("madoka magica")
				r.press("enter")
			},
			"searching": func(r *relTest) {
				r.releases.busy, r.releases.asked = true, true
				r.releases.step.Store(&releases.Step{Wait: waits[0], Total: 4, Done: 1})
			},
			"unreadable": func(r *relTest) {
				if err := os.WriteFile(r.file, []byte("{"), 0o600); err != nil {
					r.t.Fatal(err)
				}
				r.refreshReleases()
			},
		} {
			for _, dim := range [][2]int{{42, 60}, {36, 64}, {42, 37}, {42, 21}, {44, 24}} {
				r := newRelTest(t, dim[0], dim[1])
				r.settings.ReleaseChecks = false // as they were: nothing is searched for
				raw, err := json.Marshal(map[string]any{"waits": waits})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(r.file, raw, 0o600); err != nil {
					t.Fatal(err)
				}
				r.press("L")
				r.View()
				open(r)
				at := name + " at " + strconv.Itoa(dim[0]) + "x" + strconv.Itoa(dim[1])
				assertFits(t, r.View(), dim[0], dim[1], at)
				// The names of releases that aren't in focus are shortened.
				cut := slices.DeleteFunc(cutTexts(t, screen(r.Model)), func(ln string) bool {
					name, _, _ := strings.Cut(strings.TrimLeft(ln, " │▌─●"), "…")
					return slices.ContainsFunc(waits[0].Found, func(rel releases.Release) bool { return strings.HasPrefix(rel.Title, name) && len(name) > 10 })
				})
				if len(cut) > 0 {
					t.Errorf("%s:\n%s", at, strings.Join(cut, "\n"))
				}
				assertTaps(t, r.Model, at)
			}
		}
	})
}
