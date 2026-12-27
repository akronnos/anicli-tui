package stats

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/tally"
	"anicli-tui/internal/watch"
)

// now is a Thursday.
var now = time.Date(2026, 12, 24, 20, 0, 0, 0, time.Local)

// entry is one of the user's list: "Title" in a status, seen of episodes, with
// a score, everybody's average, and genres.
func entry(title, status string, seen, episodes, score int, mean float64, genres ...string) mal.UserAnimeItem {
	it := mal.UserAnimeItem{
		Node:       mal.AnimeNode{ID: int64(len(title)), Title: title, NumEpisodes: episodes, Mean: mean, MediaType: "tv", EpisodeSeconds: 1800, StartSeason: mal.StartSeason{Year: 2014}},
		ListStatus: mal.ListStatus{Status: status, Score: score, NumEpisodesWatched: seen},
	}
	for _, g := range genres {
		it.Node.Genres = append(it.Node.Genres, mal.Tag{Name: g})
	}
	return it
}

func TestListStatistics(t *testing.T) {
	film := entry("Film", mal.StatusCompleted, 1, 1, 10, 8, "Drama")
	film.Node.MediaType, film.Node.EpisodeSeconds, film.Node.StartSeason.Year = "movie", 7200, 1998
	again := entry("Again", mal.StatusCompleted, 12, 12, 9, 9.2, "Drama", "Action")
	again.ListStatus.TimesRewatched = 2
	again.Node.Studios = []mal.Tag{{Name: "Bones"}}
	untimed := entry("Untimed", mal.StatusCompleted, 3, 3, 0, 7)
	untimed.Node.EpisodeSeconds, untimed.Node.MediaType, untimed.Node.StartSeason.Year = 0, "odd", 0
	airing := entry("Airing", mal.StatusWatching, 4, 0, 6, 7.1, "Action")
	l := listOf([]mal.UserAnimeItem{
		film, again, untimed, airing,
		entry("Half", mal.StatusWatching, 10, 24, 7, 7.2, "Action"),
		entry("Paused", mal.StatusOnHold, 2, 12, 0, 6),
		entry("Planned", mal.StatusPlanToWatch, 0, 10, 0, 8, "Horror"),
		entry("Dropped", mal.StatusDropped, 1, 12, 2, 6.5, "Action"),
	})
	want := &List{
		Anime:    8,
		Statuses: []Named{{Name: "watching", Count: 2}, {Name: "completed", Count: 3}, {Name: "on_hold", Count: 1}, {Name: "dropped", Count: 1}, {Name: "plan_to_watch", Count: 1}},
		Episodes: 1 + 36 + 3 + 4 + 10 + 2 + 1,
		Hours:    2 + 18 + 2 + 5 + 1 + .5,
		Untimed:  3,
		Left:     Left{Anime: 3, Episodes: 14 + 10 + 10, Hours: 17, Open: 1},
		Scored:   5, Score: 6.8, Others: 7.6,
		Scores:  [10]int{1: 1, 5: 1, 6: 1, 8: 1, 9: 1},
		Above:   []Opinion{{"Film", 10, 8}},
		Below:   []Opinion{{"Dropped", 2, 6.5}, {"Airing", 6, 7.1}},
		Genres:  []Named{{Name: "Action", Count: 4, Hours: 25.5, Scored: 4, Score: 6}, {Name: "Drama", Count: 2, Hours: 20, Scored: 2, Score: 9.5}},
		Studios: []Named{{Name: "Bones", Count: 1, Hours: 18, Scored: 1, Score: 9}},
		Types: []Named{
			{Name: "TV", Count: 5, Hours: 26.5, Scored: 4, Score: 6}, {Name: "?", Count: 1}, {Name: "Movie", Count: 1, Hours: 2, Scored: 1, Score: 10},
		},
		Decades: []Named{{Name: "1990", Count: 1, Hours: 2, Scored: 1, Score: 10}, {Name: "2010", Count: 5, Hours: 26.5, Scored: 4, Score: 6}},
		Year:    Named{Name: "2014", Count: 5, Hours: 26.5, Scored: 4, Score: 6},
		Longest: []Named{{Name: "Again", Count: 36, Hours: 18}, {Name: "Half", Count: 10, Hours: 5}, {Name: "Film", Count: 1, Hours: 2}, {Name: "Airing", Count: 4, Hours: 2}, {Name: "Paused", Count: 2, Hours: 1}, {Name: "Dropped", Count: 1, Hours: .5}},
	}
	same(t, l, want)
	if got := liked([]Named{{Name: "two tens", Scored: 2, Score: 10}, {Name: "a", Scored: 5, Score: 8}, {Name: "b", Scored: 9, Score: 8}, {Name: "c", Scored: 3, Score: 9}}, 3); fmt.Sprint(names(got)) != "[c b a]" {
		t.Errorf("likes %v", got)
	}
	if listOf(nil) != nil {
		t.Error("no list has statistics")
	}
}

func TestOpinionsAndLongestAnime(t *testing.T) {
	items := []mal.UserAnimeItem{entry("Nobody else scored it", mal.StatusCompleted, 1, 1, 10, 0)}
	for i := range 12 {
		items = append(items, entry(fmt.Sprint("Almost as liked by others ", i), mal.StatusCompleted, i+2, 13, 8, 7.7))
	}
	l := listOf(items)
	if fmt.Sprintf("%.1f", l.Others) != "7.7" || len(l.Above)+len(l.Below) != 0 {
		t.Errorf("others give %.2f; above %v, below %v", l.Others, l.Above, l.Below)
	}
	if len(l.Longest) != mostLongest || l.Longest[0].Count != 13 {
		t.Errorf("longest: %v", l.Longest)
	}
}

func names(of []Named) (out []string) {
	for _, n := range of {
		out = append(out, n.Name)
	}
	return out
}

// same compares what is worked out with what should be, where averages have
// their last digits.
func same(t *testing.T, got, want any) {
	t.Helper()
	round := func(v any) (out map[string]any) {
		raw, err := json.Marshal(v)
		if err == nil {
			err = json.Unmarshal(raw, &out)
		}
		if err != nil {
			t.Fatal(err)
		}
		var walk func(v any) any
		walk = func(v any) any {
			switch v := v.(type) {
			case map[string]any:
				for k := range v {
					v[k] = walk(v[k])
				}
			case []any:
				for i := range v {
					v[i] = walk(v[i])
				}
			case float64:
				return fmt.Sprintf("%.3f", v)
			}
			return v
		}
		walk(out)
		return out
	}
	g, w := round(got), round(want)
	for k := range w {
		if !reflect.DeepEqual(g[k], w[k]) {
			t.Errorf("%s:\n got %v\nwant %v", k, g[k], w[k])
		}
		delete(g, k)
	}
	if len(g) > 0 {
		t.Errorf("not expected: %v", g)
	}
}

// at is an hour of the day so many days ago.
func at(ago int) time.Time { return now.AddDate(0, 0, -ago).Add(-time.Hour) }

func day(ago int) string { return tally.DateOf(at(ago)) }

func TestWatchedStatistics(t *testing.T) {
	seen := func(anime string, ago int, hours float64, watched bool) watch.Episode {
		return watch.Episode{Anime: anime, At: at(ago), WatchedAt: map[bool]time.Time{true: at(ago)}[watched], Watched: watched, Seen: hours * 3600}
	}
	again := seen("B", 50, 1, true)
	again.At = at(0) // played again since
	src := Sources{Now: now, Episodes: []watch.Episode{
		seen("A", 40, .4, true), seen("A", 40, .4, true), seen("A", 41, .2, false),
		seen("B", 1, .5, true), // counted on the day too, with what else was seen
		{Anime: "C", Watched: true, At: at(3), WatchedAt: at(3)}, {Anime: "C"}, // by hand
		again,
	}, Log: tally.Log{Device: "a", Days: map[string]map[string]tally.Day{
		day(0): {"a": {SeenMs: 30 * 60000}},
		day(1): {"a": {Episodes: 2, SeenMs: 60 * 60000}, "b": {Episodes: 1, SeenMs: 30 * 60000}},
		day(2): {"b": {Episodes: 1, SeenMs: 24 * 60000}},
		day(4): {"a": {Done: 3}}, // nothing was watched
	}}}
	same(t, watchedOf(src), &Watched{
		Since: day(50), Episodes: 5, ByHand: 1, Hours: 1 + .2 + .8 + .4 + 1.5 + .5,
		Days:  []Date{{day(50), 1, 1}, {day(41), 0, .2}, {day(40), 2, .8}, {day(2), 1, .4}, {day(1), 3, 1.5}, {day(0), 0, .5}},
		Month: Date{day(29), 4, 2.4}, Most: Date{day(1), 3, 1.5},
		Streak: 3, Longest: 3,
		Anime: []Named{{Name: "B", Count: 2, Hours: 1.5}, {Name: "A", Count: 2, Hours: 1}},
	})

	delete(src.Log.Days, day(0)) // yesterday's goes on until today is over
	src.Episodes = src.Episodes[:3]
	if w := watchedOf(src); w.Streak != 2 || w.Longest != 2 {
		t.Errorf("up to yesterday: %d days in a row, at most %d", w.Streak, w.Longest)
	}
	delete(src.Log.Days, day(1))
	if w := watchedOf(src); w.Streak != 0 || w.Longest != 2 {
		t.Errorf("up to the day before: %d days in a row, at most %d", w.Streak, w.Longest)
	}

	// A device that began to count after some episodes. What was seen of one
	// the day before counts on both days, and is dated on the last.
	src.Episodes = []watch.Episode{seen("A", 1, .4, true), seen("A", 1, .4, true), seen("A", 1, .2, true), seen("B", 0, .5, true)}
	src.Log.Days = map[string]map[string]tally.Day{
		day(1): {"a": {Episodes: 1, SeenMs: 12 * 60000}},
		day(0): {"a": {Episodes: 1, SeenMs: 18 * 60000}},
	}
	days := func(want ...Date) { t.Helper(); same(t, Watched{Days: watchedOf(src).Days}, Watched{Days: want}) }
	days(Date{day(1), 3, 1}, Date{day(0), 1, .3})
	src.Log.Days[day(0)]["b"] = tally.Day{SeenMs: 1}
	days(Date{day(1), 3, 1}, Date{day(0), 1, .5})

	src.Log.Days, src.Episodes = nil, []watch.Episode{seen("A", 29, .4, true), seen("A", 30, .4, true)}
	if m := watchedOf(src).Month; m.Episodes != 1 {
		t.Errorf("the last 30 days have %d episodes", m.Episodes)
	}
	if watchedOf(Sources{Now: now, Episodes: []watch.Episode{{Anime: "A"}}, Log: tally.Log{Days: map[string]map[string]tally.Day{day(1): {"a": {Done: 1}}}}}) != nil {
		t.Error("nothing was watched")
	}
}

func TestTransferStatistics(t *testing.T) {
	flow := func(b, ms, top int64) tally.Flow { return tally.Flow{Bytes: b, Timed: b, Ms: ms, Top: top} }
	src := Sources{Now: now, Log: tally.Log{Device: "a", Days: map[string]map[string]tally.Day{
		day(5): {"a": {Episodes: 2, SeenMs: 5000}}, // watched only
		day(3): {"a": {Received: flow(3000, 1000, 2500), Done: 2, Failed: 1}, "b": {Sent: flow(800, 2000, 500), Done: 1}},
		day(1): {"a": {Received: flow(1000, 1000, 1100), Done: 1, Episodes: 9, SeenMs: 1}, "c": {Episodes: 1, SeenMs: 1}},
		day(0): {"b": {Moved: tally.Flow{Bytes: 70}, Checked: tally.Flow{Bytes: 50}, Encoded: 2, Before: 100, After: 40, Done: 3}},
	}}}
	here := Work{Received: Flow{4000, 2000, 2500}, Done: 3, Failed: 1}
	same(t, transfersOf(src), &Transfers{
		Since: day(3),
		Work:  Work{Received: Flow{4000, 2000, 2500}, Sent: Flow{800, 400, 500}, Moved: Flow{Bytes: 70}, Checked: Flow{Bytes: 50}, Done: 7, Failed: 1, Encoded: 2, Before: 100, After: 40},
		Here:  &here, Fastest: []Fastest{{day(3), 2500, false}, {day(3), 500, true}},
		Days: []WorkDay{
			{day(3), Work{Received: Flow{3000, 3000, 2500}, Sent: Flow{800, 400, 500}, Done: 3, Failed: 1}},
			{day(1), Work{Received: Flow{1000, 1000, 1100}, Done: 1}},
			{day(0), Work{Moved: Flow{Bytes: 70}, Checked: Flow{Bytes: 50}, Encoded: 2, Before: 100, After: 40, Done: 3}},
		},
	})
	for _, d := range src.Log.Days {
		delete(d, "b")
	}
	if tr := transfersOf(src); tr.Here != nil || tr.Since != day(3) || len(tr.Fastest) != 1 {
		t.Errorf("alone: %+v", tr)
	}
	if transfersOf(Sources{Now: now, Log: tally.Log{Days: map[string]map[string]tally.Day{day(1): {"a": {Episodes: 1}}}}}) != nil {
		t.Error("watching is no transfer")
	}
}

func TestWhatNamesSayOfAVideo(t *testing.T) {
	read := make(titles)
	for name, want := range map[string]string{
		"Overlord/[2] Overlord II/[Anitsu] Overlord II [BD 1080p x265 AAC] [DUAL]/[Anitsu] Overlord II - 01 [BD 1080p x265 AAC] [DUAL].mkv": "Anitsu 1080 HEVC",
		"Elfen Lied + OVA [Mattmurdock] [BD 1080p]/Elfen Lied - 01 [BD 1080p x265 AAC 5.1][Mattmurdock].mkv":                                "Mattmurdock 1080 HEVC",
		"K-On/[1] K-On + Live House/K-On + Especial [x3vyx studio] [BD 1080p]/[x3vyx] K-On! - 01.mkv":                                       "x3vyx 1080 ",
		"Kodomo no Jikan/Lolicons/Kodomo_no_Jikan_1st_-_Abertura_[V1][Lolicons_Anonimos][DVD-480P][B353B861].mkv":                           "Lolicons Anonimos 480 ",
		"[Aya_&_AnimeP2P]_Suzumiya_Haruhi_no_Yuuutsu_(2009)_01_[09260970].mkv":                                                              "Aya & AnimeP2P 0 ",
		"Show/[EA] Show [BD 1080p HEVC]/Extras/Show 2nd Season [Another Title] - 01.mkv":                                                    "EA 1080 HEVC",
		"Show/[2] Show 2nd Season/Extras/Show - ED ~[Darling in the Night] ver.~.mkv":                                                       " 0 ",
		"Cowboy Bebop/Cowboy Bebop - Episódio 01 [BDRip HEVC 1080p][Trial Áudio].mkv":                                                       " 1080 HEVC",
		"Show/3. [Filme] Show/Show [OVA].mkv":                                                                                               " 0 ",
		"Show.S01E01.1080p.BluRay.x264-GROUP.mkv":                                                                                           "GROUP 1080 AVC",
		"Show S01/Show S01E01 2160p WEB-DL DDP5.1 H.265-Yami.mkv":                                                                           "Yami 2160 HEVC",
		"Show.S01E01.720p.WEB-DL.mkv": " 720 ",
		"No Game No Life/No Game no Life 01 [BD 1080p][HEVC x265 10bit][Multi-Dub][Multi-Subs].mkv": " 1080 HEVC",
		"Show/[SubVision] Show - 01 (BD 1920x816 x265 10Bit) [DE90BFA2].mkv":                        "SubVision 816 HEVC",
		"Show/[EA] Kage no Jitsuryokusha! - 01 (BDRip 1080p HEVC FLAC) [akronnos].mkv":              "EA 1080 HEVC",
		"Show/[DUAL][1080p] Show/Show - 01 [Anipakku][5CA4282E].mkv":                                "Anipakku 1080 ",
		"Show/[Old] Show [BD 720p x264]/[New] Show - 01 [BD 1080p x265].mkv":                        "New 1080 HEVC",
		"Show/[EA] Show/[Filme] Show.mkv":                                                           "EA 0 ",
		"Show/Show - 01 [Kouhai][Anipakku].mkv":                                                     "Anipakku 0 ",
	} {
		group, height, codec := read.made(name)
		if got := fmt.Sprintf("%s %d %s", group, height, codec); got != want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, want)
		}
	}
	for height, want := range map[int]string{0: "", 480: "SD", 576: "SD", 720: "720p", 816: "1080p", 1080: "1080p", 1440: "1440p", 1600: "2160p", 2160: "2160p"} {
		if got := class(height); got != want {
			t.Errorf("%d lines are %q, want %q", height, got, want)
		}
	}
}

// kept writes a reading of the backup, which has a file of so many bytes for
// each name, and two dates.
func kept(t *testing.T, target string, files map[string]int64) map[string]any {
	t.Helper()
	sum := int64(0)
	var list []map[string]any
	for p, s := range files {
		list = append(list, map[string]any{"p": p, "s": s})
		sum += s
	}
	return map[string]any{
		"name": filepath.Base(target), "size": sum, "files": list,
		"sign": fmt.Sprintf("%s|%d|%d|%s|%d|%d|", target, at(20).Unix(), sum-10, strings.Replace(target, ".tar", ".part2.tar", 1), at(2).Unix(), 10),
	}
}

func TestBackupStatistics(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	twice := map[string]int64{"Akira/[G] Akira [BD 2160p x265].mkv": 4000}
	raw, err := json.Marshal(map[string]any{
		"account:Animes/Letra S/Show.tar.enc":  kept(t, "account:Animes/Letra S/Show.tar.enc", map[string]int64{"Show/[Anitsu] Show - 01 [BD 1080p x265].mkv": 300, "Show/[anitsu] Show - 02 [BD 1080p x265].mkv": 310, "Show/Show - 03.mkv": 100}), // both spellings once: capitals win
		"account:Animes/Letra A/Akira.tar.enc": kept(t, "account:Animes/Letra A/Akira.tar.enc", twice),
		"another:Animes/Letra A/Akira.tar.enc": kept(t, "another:Animes/Letra A/Akira.tar.enc", twice),
	})
	if err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(os.Getenv("ANICLI_CACHE_DIR"), "backup.json")
	if err := os.WriteFile(cache, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	read := time.Date(2026, 12, 23, 19, 50, 0, 0, time.Local)
	if err := os.Chtimes(cache, read, read); err != nil {
		t.Fatal(err)
	}
	entries := []catalog.Entry{{Name: "Show", MALID: 4}, {Name: "Akira", MALID: 5}, {Name: "Gone", MALID: 7}}
	items := []mal.UserAnimeItem{entry("Show", mal.StatusCompleted, 3, 3, 8, 8), entry("Akira", mal.StatusCompleted, 1, 1, 9, 8), entry("Gone fo", mal.StatusCompleted, 1, 1, 9, 8), entry("Planned it", mal.StatusPlanToWatch, 0, 1, 0, 8)}
	items[2].Node.Title, items[0].Node.NumEpisodes = "Gone", 5
	src, err := Read(t.Context(), watch.Open(), mal.MatchAgainstCatalogWithRelations(items, entries, nil), entries)
	if err != nil {
		t.Fatal(err)
	}
	src.Now = now
	b := Of(src).Backup
	if !b.ReadAt.Equal(read) {
		t.Errorf("read at %v", b.ReadAt)
	}
	b.ReadAt = read
	same(t, b, &Backup{
		ReadAt: read, Containers: 3, Videos: 5, Bytes: 8710, Twice: 4000,
		Anime:     []Named{{Name: "Akira", Count: 1, Bytes: 8000}, {Name: "Show", Count: 3, Bytes: 710}},
		Remotes:   []Named{{Name: "account", Count: 2, Bytes: 4710}, {Name: "another", Count: 1, Bytes: 4000}},
		Groups:    []Named{{Name: "Anitsu", Count: 2, Bytes: 610}, {Name: "G", Count: 2, Bytes: 8000}, {Name: "", Count: 1, Bytes: 100}},
		Quality:   []Named{{Name: "2160p", Count: 2, Bytes: 8000}, {Name: "1080p", Count: 2, Bytes: 610}, {Name: "", Count: 1, Bytes: 100}},
		Codecs:    []Named{{Name: "HEVC", Count: 4, Bytes: 8610}, {Name: "", Count: 1, Bytes: 100}},
		Sent:      []Sent{{day(20), 8680}, {day(2), 30}},
		Completed: &Completed{Anime: 3, Whole: 1, Part: 1},
	})

	if src, err = Read(t.Context(), watch.Open(), nil, entries); err != nil {
		t.Fatal(err)
	}
	if b := Of(src).Backup; b.Completed != nil || b.Twice != 4000 {
		t.Errorf("without a list, %+v were completed, and %d bytes are there twice", b.Completed, b.Twice)
	}
	b = backupOf(Sources{Backup: &backup.Inventory{Containers: []backup.Container{{Target: "/mnt/hd/Re:Zero.tar.enc", Size: 5}, {Target: "/mnt/hd/Show.tar.enc", Size: 6}}}})
	if len(b.Remotes) != 1 || b.Remotes[0] != (Named{Name: "local", Count: 2, Bytes: 11}) || b.Unread != 2 {
		t.Errorf("in folders: %+v", b)
	}

	if err := os.Remove(cache); err != nil {
		t.Fatal(err)
	}
	if src, err = Read(t.Context(), watch.Open(), nil, entries); err != nil {
		t.Fatal(err)
	}
	src.Now = now
	if st := Of(src); st.Backup != nil || st.List != nil || st.Watched != nil || st.Transfers != nil {
		t.Errorf("out of nothing: %+v", st)
	}
	if backupOf(Sources{Backup: &backup.Inventory{}}) != nil {
		t.Error("nothing was read")
	}
}
