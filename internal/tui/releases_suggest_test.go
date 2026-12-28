package tui

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/releases"
)

const rz = "Re-Zero kara Hajimeru Isekai Seikatsu/"

// newSuggestTest is newRelTest with a list, and a backup that has the third
// season of Re:Zero from the web and 86 in BD. The fourth season, which ended
// three months ago, isn't there, and neither is an old anime.
func newSuggestTest(t *testing.T, w, h int) *relTest {
	t.Helper()
	r := newRelTest(t, w, h)
	r.settings.DefaultRemote, r.settings.DefaultPassword = "gdrive:Animes", "x"
	r.catAll, r.catLoaded = backupCatalog(), true
	item := func(id int64, title string, eps, year, score, monthsAgo int) mal.UserAnimeItem {
		return mal.UserAnimeItem{
			Node: mal.AnimeNode{ID: id, Title: title, NumEpisodes: eps, MediaType: "tv", StartSeason: mal.StartSeason{Year: year},
				Airing: mal.AiringFinished, EndDate: time.Now().AddDate(0, 0, -30*monthsAgo).Format(time.DateOnly)},
			ListStatus: mal.ListStatus{Status: mal.StatusCompleted, Score: score}}
	}
	r.malConnected, r.malRaw = true, []mal.UserAnimeItem{
		item(54857, "Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season", 16, 2024, 9, 20),
		item(61316, "Re:Zero kara Hajimeru Isekai Seikatsu 4th Season", 19, 2026, 10, 3),
		item(41457, "86", 11, 2021, 10, 60),
		item(9253, "Steins;Gate", 24, 2011, 10, 180),
	}
	r.rematchMAL()
	r.backupScan = func(_ context.Context, opts backup.Options) ([]backup.Container, string, error) {
		return []backup.Container{
			backupBox("gdrive:Animes/Letra R/RZ3.tar.enc", 20<<30, backupEpisodes(rz+"[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season/[X] Re Zero S3 - %02d [WEB-DL 1080p].mkv", 16)...),
			backupBox("gdrive:Animes/0-9/86.tar.enc", 20<<30, backupEpisodes("86/[X] 86 - %02d [BD 1080p].mkv", 11)...),
		}, "", nil
	}
	return r
}

// ticked is the clock's every second, for the suggestions.
func (r *relTest) ticked() {
	r.t.Helper()
	follow(r.Model, r.suggestTick())
}

func TestSuggestionsAreWaitedFor(t *testing.T) {
	r := newSuggestTest(t, 90, 40)
	r.sites.Post(torrent(relBD, 19, 23))
	r.press("L")
	r.hides("suggestions of what to wait for")
	r.press("s")
	r.shows("Suggestions", "the backup wasn't read on this device yet")
	r.press("enter", "x", " ", "a") // nothing there yet
	r.press("D")
	if r.modal != ModalBackup || r.backup.marks == nil {
		t.Fatalf("modal %d", r.modal)
	}
	r.press("esc", "L")
	r.shows("s 2 suggestions of what to wait for", "The BD of a season")
	r.press("s")
	r.shows("In the backup, without BD (1)", "› Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season", "only in WEB, 16 ep. · score 9",
		"Not in the backup (1)", "Re:Zero kara Hajimeru Isekai Seikatsu 4th Season", "ended in", "· score 10", "↵ Wait · ␣ Mark")
	r.hides("Steins", "only in BD")

	before := r.aniList.Requests.Load()
	r.press("down", " ")
	r.shows("› ● Re:Zero kara Hajimeru Isekai Seikatsu 4th Season", "↵ Wait for the marked one")
	r.press(" ", "a")
	r.shows("↵ Wait for the 2")
	r.press("a")
	r.shows("↵ Wait ·")
	r.press("up", "a", "enter")
	if r.releases.view != relList || len(r.releases.waits) != 2 || r.releases.suggest.adding != 0 {
		t.Fatalf("view %d, %+v", r.releases.view, r.releases.waits)
	}
	if n := r.aniList.Requests.Load() - before; n > 3 {
		t.Errorf("%d requests for two anime", n)
	}
	r.shows("Awaited releases", "3rd Season", "4th Season", "Out")
	r.hides("of what to wait for")
	if r.releases.busy || r.releases.waits[0].Checked.IsZero() || r.releases.waits[1].Checked.IsZero() {
		t.Error("they weren't searched for")
	}
	r.press("s")
	r.shows("Nothing to suggest")
	r.press("esc")
	r.shows("Awaited releases")

	// The keys of the list do nothing here: it isn't on screen.
	was, _ := r.releases.store.List()
	r.press("s", "t", "e", "r", "enter")
	if now, _ := r.releases.store.List(); r.releases.view != relSuggest || now[0].State != was[0].State || now[1].State != was[1].State {
		t.Errorf("view %d", r.releases.view)
	}
	r.press("s")

	// What is taken off the list isn't suggested again.
	r.press("x", "s")
	r.shows("Nothing to suggest")
}

func TestSuggestionsAreRefused(t *testing.T) {
	r := newSuggestTest(t, 42, 37)
	r.press("D", "esc", "L", "s", "x")
	r.shows("Not in the backup (1)", "4th Season")
	r.hides("In the backup, without BD", "3rd Season kara")
	if len(r.releases.suggest.found) != 1 || r.releases.suggest.cur != 0 {
		t.Fatalf("%+v", r.releases.suggest)
	}
	if !strings.HasSuffix(r.statusMsg, "3rd Season won't be suggested any more") {
		t.Errorf("%q", r.statusMsg)
	}
	r.press("a", "delete")
	r.shows("Nothing to suggest")
	r.press("esc", "q", "L")
	r.hides("suggestions of", "suggestion of")
	if len(r.releases.waits) != 0 {
		t.Errorf("%+v", r.releases.waits)
	}
	all, err := releases.New(r.file).All()
	if err != nil || len(all) != 2 || all[0].State != releases.Gone {
		t.Errorf("%+v, err %v", all, err)
	}
}

// A backup that was read another day tells less by itself: AniList is asked
// as they are shown.
func TestSuggestionsAskAboutTheBackup(t *testing.T) {
	r := newSuggestTest(t, 42, 37)
	cs, _, _ := r.backupScan(t.Context(), backup.Options{})
	r.backup.inv = backup.Identify(t.Context(), cs, r.catAll, true)
	r.refreshBackup()
	r.press("L")
	if n := r.aniList.Requests.Load(); n != 0 {
		t.Fatalf("%d requests with only the list open", n)
	}
	r.press("s")
	if r.aniList.Requests.Load() == 0 {
		t.Error("AniList wasn't asked")
	}
	r.shows("only in WEB, 16 ep.")
}

// One that can't be looked up stays among the suggestions.
func TestSuggestionsWithoutAniList(t *testing.T) {
	r := newSuggestTest(t, 42, 37)
	r.press("D", "esc", "L", "s")
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir()) // nothing is known from before
	r.aniList.Fail.Store(1000)
	r.press("a", "enter")
	r.shows("AniList didn't answer: too many requests for now", "3rd Season", "4th Season")
	if r.releases.view != relSuggest || r.releases.suggest.adding != 0 || len(r.releases.waits) != 0 {
		t.Fatalf("%+v", r.releases.suggest)
	}
	r.aniList.Fail.Store(0)
	r.press("enter") // the one in focus: the marks went
	if len(r.releases.waits) != 1 || r.releases.waits[0].Anime.MAL != 54857 {
		t.Fatalf("%+v", r.releases.waits)
	}
	r.shows("one suggestion of what to wait for")
}

// They follow the backup and the user's list, but not while the backup is
// being read, when most of it seems to be missing.
func TestSuggestionsFollowTheBackup(t *testing.T) {
	r := newSuggestTest(t, 42, 37)
	r.press("D", "esc", "L", "s")
	feed := &backupFeed{wake: make(chan struct{}, 1)}
	r.backup.feed = feed
	r.backup.inv = r.backup.inv.Drop([]string{"gdrive:Animes/Letra R/RZ3.tar.enc"})
	r.refreshBackup()
	r.ticked()
	r.shows("In the backup, without BD (1)")
	r.backup.feed = nil
	r.ticked()
	r.shows("Not in the backup (2)")
	r.hides("without BD")
	r.ticked()
	if r.releases.suggest.busy {
		t.Error("worked out again, for nothing")
	}

	// Added by hand from the same window.
	if _, _, err := r.releases.store.Add(releases.Wait{Anime: releases.Anime{MAL: 61316, AniList: 5, Names: []string{"RZ4"}}}); err != nil {
		t.Fatal(err)
	}
	r.releases.suggest.stale = true
	r.ticked()
	r.shows("Not in the backup (1)")
	r.press("q")
	r.releases.suggest.stale = true
	if cmd := r.suggestTick(); cmd != nil {
		t.Error("worked out with the window closed")
	}
}

func TestSuggestionsOnNarrowScreens(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		long := []string{"Youkoso Jitsuryoku Shijou Shugi no Kyoushitsu e 4th Season: 2-nensei-hen 1 Gakki", "Ore dake Level Up na Ken Season 2: Arise from the Shadow",
			"Silent Witch: Chinmoku no Majo no Kakushigoto", "Chainsaw Man Movie: Reze-hen", "Mahou Shoujo Madoka★Magica Movie 4: Walpurgis no Kaiten"}
		for name, open := range map[string]func(r *relTest){
			"suggestions": func(r *relTest) { r.shows("Not in the backup") },
			"marked":      func(r *relTest) { r.press("a"); r.shows("↵ Wait for the 7") },
			"last":        func(r *relTest) { r.press("end"); r.shows("Steins") },
			"keys":        func(r *relTest) { r.press("?") }, // which tall windows show already
			"adding":      func(r *relTest) { r.releases.suggest.adding = 3 },
			"failed":      func(r *relTest) { r.releases.suggest.err = "AniList didn't answer: too many requests for now" },
			"list":        func(r *relTest) { r.press("esc"); r.shows("s 7 suggestions of what to wait for") },
			"list, scrolled": func(r *relTest) {
				for i, name := range long { // the first is taller than what is left of the window
					w := releases.Wait{Anime: releases.Anime{AniList: int64(i + 1), Names: []string{name + ": " + long[0]}, Year: 2026}, Words: "dual 1080p hevc -remux -\"dubbed in spanish\""}
					if _, _, err := r.releases.store.Add(w); err != nil {
						r.t.Fatal(err)
					}
				}
				r.settings.ReleaseChecks = false
				r.press("esc", "q", "L")
				r.releases.suggest.found = r.releases.suggest.found[:7]
				r.shows("s 7 suggestions of what to wait for")
				r.press("end")
				r.shows("s 7 suggestions of what to wait for")
			},
			"nothing": func(r *relTest) { r.press("a", "x") },
			"no MAL":  func(r *relTest) { r.press("a", "x"); r.malConnected = false },
			"unread":  func(r *relTest) { r.releases.suggest, r.backup.marks = relSuggesting{}, nil },
			"reading": func(r *relTest) { r.releases.suggest, r.backup.feed = relSuggesting{}, &backupFeed{} },
		} {
			for _, dim := range [][2]int{{42, 60}, {36, 64}, {42, 37}, {42, 21}, {44, 24}} {
				r := newSuggestTest(t, dim[0], dim[1])
				for i := range r.malRaw {
					if r.malRaw[i].Node.ID == 9253 { // the last of them
						r.malRaw[i].Node.EndDate, r.malRaw[i].ListStatus.Score = time.Now().AddDate(-1, 0, 0).Format(time.DateOnly), 0
					}
				}
				for i, title := range long {
					it := r.malRaw[1]
					it.Node.ID, it.Node.Title, it.ListStatus.Score = int64(900_000+i), title, 5+i
					r.malRaw = append(r.malRaw, it)
				}
				r.rematchMAL()
				r.press("D", "esc", "L", "s")
				r.statusMsg = ""
				at := name + " at " + strconv.Itoa(dim[0]) + "x" + strconv.Itoa(dim[1])
				if n := len(r.releases.suggest.found); n != 8 {
					t.Fatalf("%s: %d suggestions", at, n)
				}
				r.releases.suggest.found = slices.DeleteFunc(r.releases.suggest.found, func(f releases.Suggestion) bool { return f.MAL == 61316 })
				r.View()
				open(r)
				if dim[1] == 21 && name == "keys" {
					r.shows("doesn't suggest it any more", "What your backup only has from WEB")
				} else if dim[1] == 21 && name == "suggestions" {
					r.shows("↵ Wait · ", "? More · Esc")
				}
				assertFits(t, r.View(), dim[0], dim[1], at)
				if cut := cutTexts(t, screen(r.Model)); len(cut) > 0 {
					t.Errorf("%s:\n%s", at, strings.Join(cut, "\n"))
				}
				assertTaps(t, r.Model, at)
			}
		}
	})
}
