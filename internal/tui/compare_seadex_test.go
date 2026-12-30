package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/compare"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/player"
	"anicli-tui/internal/releases"
	"anicli-tui/internal/releases/releasestest"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seadex/seadextest"
	"anicli-tui/internal/tosho"
)

const (
	konFolder = "Animes/Letra K/K-ON!"
	konBest   = "nyaa:https://nyaa.si/view/1000"
	konAlt    = "nyaa:https://nyaa.si/view/1001"
)

// konOnSeaDex has K-ON! open in Compare sources, with SeaDex's best on a page that
// the search by name doesn't find, and another release that it does.
func konOnSeaDex(t *testing.T, w, h int, tags ...string) (*Model, *seadextest.Server) {
	t.Helper()
	files := func(name string) (items []player.Item, on []seadex.File) {
		for i := range 13 {
			n := fmt.Sprintf(name, i+1)
			items = append(items, player.Item{Name: n, Path: n, Rel: n, Source: player.SourceTorrent, Size: int64(500 + i)})
			on = append(on, seadex.File{Name: n, Size: int64(500 + i)})
		}
		return items, on
	}
	mine := compareSource(konFolder, "K-ON!", 13, 25, 90, "jpn por", "por")
	mine.Files = numbered(konFolder+"/K-ON! - %02d.mkv", 1, 13)
	best := compareSource(konBest, "[koala] Keion (BD)", 13, 10, 50, "jpn", "eng")
	alt := compareSource(konAlt, "[alt] K-ON! (BD)", 13, 20, 80, "jpn", "eng")
	var bestFiles, altFiles []seadex.File
	best.Files, bestFiles = files("[koala] K-ON! - %02d (BD 1080p HEVC).mkv")
	alt.Files, altFiles = files("[alt] K-ON! - %02d (BD 1080p HEVC).mkv")

	hidden := releasestest.Torrent{Title: "[koala] Keion (BD)", Size: 9 << 30, Seeders: 12}
	m, _, _ := compareModel(t, []compare.Source{mine, best, alt}, []compare.Found{
		{Target: "nyaa:https://nyaa.si/view/7", Title: "[Popular] K-ON! [1080p]", Site: "Nyaa", Seeders: 900},
		{Target: konAlt, Title: "[alt] K-ON! (BD)", Site: "Nyaa", Seeders: 40},
	})
	m.width, m.height = w, h
	read := m.compareRead
	m.catAll, m.catLoaded = backupModel(t, w, h).catAll, true // it also serves AniList
	knowsKON(m)
	m.compareRead = read
	sites := releasestest.Serve(t, releasestest.Addresses{Feed: &tosho.FeedURL, Arm: &releases.ArmURL, AniZip: &releases.AniZipURL})
	sites.Post(hidden)
	m.settings.NyaaBaseURL = sites.URL
	entry := seaDexHas(5680, "x", 0)
	entry.Releases = []seadex.Release{
		{Group: "alt", Tracker: "Nyaa", URL: "https://nyaa.si/view/1001", Hash: strings.Repeat("cd", 20), Files: altFiles},
		{Group: "koala", Best: true, Tracker: "Nyaa", URL: "https://nyaa.si/view/1000", Hash: hidden.Hash(), Tags: tags, Files: bestFiles},
	}
	return m, seadextest.Serve(t, entry)
}

func titlesOf(found []compare.Found) (out []string) {
	for _, f := range found {
		out = append(out, f.Title)
	}
	return out
}

func TestCompareShowsSeaDexsPicksFirst(t *testing.T) {
	m, srv := konOnSeaDex(t, 42, 60, "Deband Recommended")
	follow(m, m.openCompare([]string{konFolder}))
	if got := titlesOf(m.compare.found); !slices.Equal(got, []string{"[koala] Keion (BD)", "[alt] K-ON! (BD)", "[Popular] K-ON! [1080p]"}) {
		t.Fatalf("%q\n%s", got, screen(m))
	}
	view := flat(m)
	for _, want := range []string{"Nyaa · 9.0 GiB · 12 seeders · SeaDex: Best, Deband recommended", "Nyaa · 40 seeders · SeaDex: Alt", "Nyaa · 900 seeders"} {
		if !strings.Contains(view, want) {
			t.Errorf("no %q in\n%s", want, view)
		}
	}

	// Its best is the picture, although the score is the lowest.
	keys(m, "down", "down")
	follow(m, keys(m, "enter"))
	follow(m, keys(m, "enter"))
	if !slices.Equal(m.compare.role[muxVideo], []string{konBest}) || !slices.Equal(m.compare.role[muxAudio], []string{konFolder}) {
		t.Fatalf("the video of %q, the audio of %q", m.compare.role[muxVideo], m.compare.role[muxAudio])
	}
	view = flat(m)
	if !strings.Contains(view, "50/100 (A) · 13 ep SeaDex: Best, Deband recommended") || !strings.Contains(view, "80/100 (A) · 13 ep SeaDex: Alt") {
		t.Errorf("the cards:\n%s", view)
	}
	// The user's choice stands.
	keys(m, "g", "down", "down", "v")
	if !slices.Equal(m.compare.role[muxVideo], []string{konAlt}) {
		t.Errorf("chosen by hand: %q", m.compare.role[muxVideo])
	}

	// SeaDex is asked once, also when other words are searched for, and what it has
	// stays first.
	if n := len(srv.Asked()); n != 1 {
		t.Errorf("asked %d times", n)
	}
	follow(m, m.cmdCompareSearch("something else"))
	if got := titlesOf(m.compare.found); got[0] != "[koala] Keion (BD)" || len(srv.Asked()) != 0 {
		t.Errorf("%q", got)
	}
}

// The answer comes after the search, and the cursor stays on its release.
func TestCompareKeepsItsPlaceWhenSeaDexAnswers(t *testing.T) {
	m, _ := konOnSeaDex(t, 42, 37)
	_ = m.openCompare([]string{konFolder})
	src := m.compareRead(context.Background(), konFolder, compare.Options{})
	m.Update(msgCompareRead{seq: m.compare.seq, src: src})
	found, _, _ := m.compareSearch(context.Background(), "", compare.SearchOptions{})
	_, cmd := m.Update(msgCompareFound{seq: m.compare.searchSeq, found: found})
	if !m.compare.asking || cmd == nil {
		t.Fatal("SeaDex wasn't asked")
	}
	m.compare.cur = 2 // the first that was found
	on := m.compare.focusTargets()
	follow(m, cmd)
	if m.compare.asking || len(m.compare.found) != 3 || !slices.Equal(m.compare.focusTargets(), on) {
		t.Errorf("from %q to %q", on, m.compare.focusTargets())
	}

	// The answer to an earlier comparison is dropped.
	m.Update(msgCompareSeaDex{seq: m.compare.seq - 1})
	if len(m.compare.found) != 3 {
		t.Errorf("%q", titlesOf(m.compare.found))
	}
}

// Right after aniCLI opens, and without a login, the catalog isn't there yet.
func TestCompareAsksSeaDexBeforeTheCatalogLoads(t *testing.T) {
	m, _ := konOnSeaDex(t, 42, 60)
	kept := m.catAll
	m.catAll, m.catLoaded = nil, false
	follow(m, m.openCompare([]string{konFolder}))
	if view := flat(m); len(m.compare.found) != 2 || !strings.Contains(view, "SeaDex couldn't be asked what it recommends: ") {
		t.Fatalf("without any catalog:\n%s", view)
	}
	if err := catalog.SaveCache(kept); err != nil {
		t.Fatal(err)
	}
	follow(m, m.openCompare([]string{konFolder})) // it wasn't asked, so it is now
	if got := titlesOf(m.compare.found); len(got) != 3 || got[0] != "[koala] Keion (BD)" {
		t.Errorf("%q\n%s", got, screen(m))
	}
}

func TestCompareWithoutSeaDex(t *testing.T) {
	m, srv := konOnSeaDex(t, 42, 60)
	srv.Fail(true)
	follow(m, m.openCompare([]string{konFolder}))
	if view := flat(m); len(m.compare.found) != 2 || !strings.Contains(view, "SeaDex couldn't be asked what it recommends: SeaDex: HTTP 502") {
		t.Errorf("%d found\n%s", len(m.compare.found), view)
	}
	if follow(m, m.openCompare([]string{konFolder})); len(m.compare.found) != 2 || m.compare.seaDexErr == "" {
		t.Errorf("it still doesn't answer: %d found, %q", len(m.compare.found), m.compare.seaDexErr)
	}
	// A new search asks it again.
	srv.Fail(false)
	follow(m, m.cmdCompareSearch("K-ON"))
	if len(m.compare.found) != 3 || m.compare.seaDexErr != "" {
		t.Errorf("%d found, %q", len(m.compare.found), m.compare.seaDexErr)
	}
}

// All of what SeaDex says can be read on a phone, in both languages.
func TestCompareWithSeaDexOnAPhone(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		for _, h := range []int{37, 21} {
			m, _ := konOnSeaDex(t, 42, h, "Broken", "Deband Required", "Misplaced Special")
			follow(m, m.openCompare([]string{konFolder}))
			says := seadex.Says{Best: true, Tags: []string{"Broken", "Deband Required", "Misplaced Special"}}.String()
			keys(m, "down", "down")
			if on := m.compare.focusTargets(); !slices.Equal(on, []string{konAlt}) { // its best is broken
				t.Fatalf("first comes %q", on)
			}
			keys(m, "down")
			if view := flat(m); !strings.Contains(view, says) {
				t.Errorf("no %q at 42x%d:\n%s", says, h, screen(m))
			}
			for _, l := range strings.Split(screen(m), "\n") {
				if ansi.StringWidth(l) > 42 {
					t.Errorf("%d wide at 42x%d: %q", ansi.StringWidth(l), h, l)
				}
			}
			follow(m, keys(m, "enter"))
			keys(m, "g", "down")
			if view := flat(m); !strings.Contains(view, says) {
				t.Errorf("the card has no %q at 42x%d:\n%s", says, h, screen(m))
			}
		}
		if i18n.T("Best##seadex") == "" {
			t.Error("no name")
		}
	})
}
