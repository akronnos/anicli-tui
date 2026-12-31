package backup

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
)

func entry(id int64, name, title string, year, eps int64, alt ...string) catalog.Entry {
	return catalog.Entry{ID: id, MALID: id, Name: name, Path: "Animes/Letra X", Title: title, AltTitles: alt, Year: &year, Episodes: &eps}
}

func anime() []catalog.Entry {
	return []catalog.Entry{
		entry(31240, "Re-Zero kara Hajimeru Isekai Seikatsu", "Re:ZERO -Starting Life in Another World-", 2016, 25, "Re:Zero kara Hajimeru Isekai Seikatsu"),
		entry(41457, "86 Eighty-Six", "86 Eighty-Six", 2021, 11, "86"),
		entry(934, "Higurashi no Naku Koro Ni", "Higurashi: When They Cry", 2006, 26, "Higurashi no Naku Koro ni"),
		entry(5680, "K-On", "K-ON!", 2009, 13, "K-On!"),
		entry(4304, "Kodomo no Jikan", "A Forbidden Time", 2007, 7, "Kodomo no Jikan"),
		entry(8861, "Yosuga no Sora", "Yosuga no Sora: In Solitude", 2010, 12, "Yosuga no Sora"),
		entry(38826, "Tenki no Ko", "Weathering with You", 2019, 1, "Tenki no Ko"),
		entry(1535, "Death Note", "Death Note", 2006, 37),
		entry(14741, "Chuunibyou demo Koi ga Shitai", "Love, Chunibyo & Other Delusions!", 2012, 12, "Chuunibyou demo Koi ga Shitai!"),
	}
}

func episodes(format string, from, to int) []File {
	var out []File
	for i := from; i <= to; i++ {
		out = append(out, File{Path: fmt.Sprintf(format, i), Size: int64(1000 + i + len(format))})
	}
	return out
}

func box(name string, files ...[]File) Container {
	c := Container{Target: "gdrive:Animes/" + name, Name: name, Read: true, Files: slices.Concat(files...)}
	for _, f := range c.Files {
		c.Size += f.Size
	}
	return c
}

func item(id int64, title, status string, eps, year, score int, media string) mal.UserAnimeItem {
	return mal.UserAnimeItem{Node: mal.AnimeNode{ID: id, Title: title, NumEpisodes: eps, MediaType: media, StartSeason: mal.StartSeason{Year: year, Season: "spring"}},
		ListStatus: mal.ListStatus{Status: status, Score: score}}
}

func english(it mal.UserAnimeItem, title string) mal.UserAnimeItem {
	it.Node.AlternativeTitles.En = title
	return it
}

func completed(s string) bool { return s == mal.StatusCompleted }

func boxes() []Container {
	higu := "Higurashi no Naku Koro Ni/"
	return []Container{
		box("Re_Zero_Directors_Cut[SOURCE].tar.enc", episodes("[OZR] ReZero kara Hajimeru Isekai Seikatsu - Shin Henshuu-ban [BDRip 1920x1080 HEVC FLAC]/[OZR] ReZero kara Hajimeru Isekai Seikatsu - Shin Henshuu-ban - %02d [BDRip].mkv", 1, 13)),
		box("Re_Zero_Memory_Snow.tar.enc", []File{{Path: "[FLE] Re ZERO Starting Life in Another World - Memory Snow (2018) (BD 1080p HEVC FLAC) [Dual Audio] [287D999E].mkv", Size: 5}}),
		box("86.tar.enc", episodes("86 Eighty-Six/[Anitsu] 86 Eighty Six S01 [BD 1080p x265 Opus] [DUAL]/[Anitsu] 86 - Eighty-Six - S01E%02d [BD 1080p].mkv", 1, 23)),
		box("When_They_Cry.tar.enc",
			episodes(higu+"[2006] Higurashi no Naku Koro ni [S1]/Higurashi no Naku Koro ni - %02d [BD].mkv", 1, 26),
			episodes(higu+"[2007.2] Higurashi no Naku Koro ni Kai [S2]/Higurashi no Naku Koro ni Kai - %02d [BD].mkv", 1, 20)),
		box("Higurashi_1.tar.enc", episodes(higu+"[2006] Higurashi no Naku Koro ni [S1]/Higurashi no Naku Koro ni - %02d [BD].mkv", 1, 1)),
		box("KJ.tar.enc", []File{{Path: "Kodomo no Jikan/Lolicons Anônimos/Kodomo_no_Jikan_1st_-_Abertura_[V1].mkv", Size: 1}, {Path: "Kodomo no Jikan/Lolicons Anônimos/Kodomo_no_Jikan_2nd_OVA_01_[V1].mkv", Size: 1}},
			episodes("Kodomo no Jikan/Lolicons Anônimos/Kodomo_no_Jikan_1st_%02d_[V1][DVD-480P][FE4F7855].mkv", 1, 12)),
		box("Yosuga.tar.enc", []File{{Path: "Yosuga_no_Sora_- [Group][BD-1080P]/Yosuga_no_Sora_01_BASE_[V1].mkv", Size: 1}, {Path: "Yosuga_no_Sora_- [Group][BD-1080P]/Yosuga_no_Sora_02_KAZUHA_e_AKIRA_02_[V1].mkv", Size: 1},
			{Path: "Yosuga_no_Sora_- [Group][BD-1080P]/Yosuga_no_Sora_03_KAZUHA_03_[V1].mkv", Size: 1}, {Path: "Yosuga_no_Sora_- [Group][BD-1080P]/Yosuga_no_Sora_04_AKIRA_03_[V1].mkv", Size: 1}}),
		box("TNK.tar.enc", []File{{Path: "Tenki no Ko/Tenki no Ko [BD 1080p].mkv", Size: 9000}}),
		box("Weathering_with_You.tar.enc", []File{{Path: "Tenki no Ko/Tenki no Ko [BD 1080p].mkv", Size: 9000}}),
		box("Chuu.tar.enc", episodes("Chuunibyou demo Koi ga Shitai/2 Temporada/[Infinite] Chuunibyou demo Koi ga Shitai! Ren - %02d [BD].mkv", 1, 12),
			[]File{{Path: "Chuunibyou demo Koi ga Shitai/Filmes/Filme 2/Chuunibyou demo Koi ga Shitai! Movie - Take On Me [BD].mkv", Size: 2}, {Path: "Chuunibyou demo Koi ga Shitai/Filmes/Filme 2/Chuunibyou demo Koi ga Shitai! Movie - Take On Me - Especial 1 [BD].mkv", Size: 2}}),
		{Target: "gdrive:Animes/Old.tar.enc", Name: "Old.tar.enc", Size: 7, Err: "another password"},
	}
}

func list() []mal.UserAnimeItem {
	return []mal.UserAnimeItem{
		item(31240, "Re:Zero kara Hajimeru Isekai Seikatsu", "completed", 25, 2016, 9, "tv"),
		item(36286, "Re:Zero kara Hajimeru Isekai Seikatsu - Memory Snow", "completed", 1, 2018, 8, "movie"),
		item(42203, "Re:Zero kara Hajimeru Isekai Seikatsu 2nd Season Part 2", "completed", 12, 2021, 9, "tv"),
		item(54857, "Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season", "watching", 16, 2024, 0, "tv"),
		english(item(41457, "86", "completed", 11, 2021, 10, "tv"), "86 EIGHTY-SIX"),
		item(48569, "86 Part 2", "completed", 12, 2022, 10, "tv"),
		item(934, "Higurashi no Naku Koro ni", "completed", 26, 2006, 10, "tv"),
		item(2403, "Kodomo no Jikan (TV)", "completed", 12, 2007, 7, "tv"),
		item(1535, "Death Note", "completed", 37, 2006, 10, "tv"),
		item(777, "One That Is Not", "completed", 12, 2020, 5, "tv"),
		item(888, "Other That Is Not", "plan_to_watch", 12, 2020, 0, "tv"),
	}
}

func names(as []Anime) (out []string) {
	for _, a := range as {
		out = append(out, a.Name)
	}
	return out
}

func find(t *testing.T, as []Anime, name string) Anime {
	t.Helper()
	i := slices.IndexFunc(as, func(a Anime) bool { return strings.HasPrefix(a.Name, name) })
	if i < 0 {
		t.Fatalf("no %s in %q", name, names(as))
	}
	return as[i]
}

func TestReport(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	srv := seasonstest.Serve(t, &seasons.APIURL)
	matched := mal.MatchAgainstCatalog(list(), anime())

	inv := Identify(t.Context(), boxes(), anime(), false)
	if n := srv.Requests.Load(); inv.Warning != "" || n == 0 || n > 5 {
		t.Fatalf("%d requests, warning %q", n, inv.Warning)
	}
	r := inv.Report(matched, completed)

	if got := names(r.Missing); !slices.Equal(got, []string{"Death Note", "One That Is Not"}) {
		t.Errorf("missing %q", got)
	}
	if got := names(r.Partial); !slices.Equal(got, []string{"Higurashi no Naku Koro Ni", "Re-Zero kara Hajimeru Isekai Seikatsu", "Yosuga no Sora"}) {
		t.Errorf("partial %q", got)
	}
	if got := names(r.Whole); !slices.Equal(got, []string{"86 Eighty-Six", "Chuunibyou demo Koi ga Shitai", "Kodomo no Jikan", "Tenki no Ko"}) {
		t.Errorf("whole %q", got)
	}

	// The director's cut isn't taken for the first season, but is told of.
	rz := find(t, r.Partial, "Re-Zero")
	var lacks []string
	for _, it := range rz.Lacks() {
		lacks = append(lacks, it.Name())
	}
	if !slices.Equal(lacks, []string{"Re:Zero kara Hajimeru Isekai Seikatsu", "Re:Zero kara Hajimeru Isekai Seikatsu 2nd Season Part 2"}) {
		t.Errorf("Re:Zero lacks %q", lacks)
	}
	if u := rz.Unknown(); len(u) != 1 || u[0].Name() != "ReZero kara Hajimeru Isekai Seikatsu - Shin Henshuu-ban" || len(rz.Containers) != 2 {
		t.Errorf("unknown %+v in %d containers", u, len(rz.Containers))
	}
	// Two containers of one season count once; the second season lacks four.
	hi := find(t, r.Partial, "Higurashi")
	if s := hi.Short(); len(s) != 1 || s[0].MALID != 1889 || len(s[0].Episodes) != 20 || s[0].Want != 24 || len(hi.Lacks()) != 0 {
		t.Errorf("short %+v, lacks %+v", s, hi.Lacks())
	}
	for id, want := range map[int64]Mark{41457: Whole, 48569: Whole, 934: Whole, 2403: Whole, 36286: Whole, 31240: None, 1535: None, 777: None} {
		if got := r.Item(id); got != want {
			t.Errorf("item %d is %v, want %v", id, got, want)
		}
	}
	// "01 BASE", "02 KAZUHA e AKIRA 02", "03 KAZUHA 03", "04 AKIRA 03".
	if y := find(t, r.Partial, "Yosuga"); len(y.Groups) != 1 || len(y.Groups[0].Episodes) != 4 || len(y.Short()) != 1 {
		t.Errorf("Yosuga: %+v", y.Groups[0])
	}
	ch := find(t, r.Whole, "Chuuni")
	if len(ch.Groups) != 2 || ch.Groups[0].MALID != 18671 || ch.Groups[1].MALID != 35608 || ch.Groups[1].Extras != 1 {
		t.Errorf("Chuunibyou: %+v %+v", ch.Groups[0], ch.Groups[1])
	}

	if len(r.Copies) != 2 || r.Copies[0].Size != 9000 || !r.Copies[0].Whole || r.Copies[1].Whole || r.Spare() != 9000+r.Copies[1].Size {
		t.Errorf("copies %+v", r.Copies)
	}
	if len(r.Unread) != 1 || r.Unread[0].Name != "Old.tar.enc" {
		t.Errorf("unread %+v", r.Unread)
	}

	// Other statuses.
	if got := names(inv.Report(matched, func(s string) bool { return s == mal.StatusPlanToWatch }).Missing); !slices.Equal(got, []string{"Other That Is Not"}) {
		t.Errorf("planned and missing: %q", got)
	}
	all := inv.Report(matched, nil)
	if n := len(find(t, all.Partial, "Re-Zero").Lacks()); n != 3 {
		t.Errorf("with every status Re:Zero lacks %d", n)
	}

	// Offline, it goes by what it knows; without a catalog, by the names.
	n := srv.Requests.Load()
	if again := Identify(t.Context(), boxes(), anime(), true).Report(matched, completed); len(again.Partial) != 3 || srv.Requests.Load() != n {
		t.Errorf("offline: partial %q, %d more requests", names(again.Partial), srv.Requests.Load()-n)
	}
	bare := Identify(t.Context(), boxes(), nil, false).Report(nil, completed)
	if len(bare.Whole) == 0 || len(bare.Missing) != 0 || srv.Requests.Load() != n {
		t.Errorf("without a catalog: %q", names(bare.Whole))
	}
}

func TestMarksAndFolders(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seasonstest.Serve(t, &seasons.APIURL)
	r := Identify(t.Context(), boxes(), anime(), false).Report(mal.MatchAgainstCatalog(list(), anime()), completed)
	const rz = "Animes/Letra X/Re-Zero kara Hajimeru Isekai Seikatsu"
	if r.Anime(rz, 0) != Part || r.Anime("Animes/Letra X/86 Eighty-Six/", 0) != Whole || r.Anime("Animes/Letra X/Death Note", 1535) != None || r.Anime("worldsub/86", 41457) != Whole {
		t.Error("marks of the anime")
	}
	dirs := []string{"[2016.1] Re Zero Kara Hajimeru Isekai Seikatsu", "[2018] Re Zero kara Hajimeru Isekai Seikatsu - Memory Snow",
		"[2020] Re Zero kara Hajimeru Isekai Seikatsu 2nd Season", "[2021] Re Zero kara Hajimeru Isekai Seikatsu 2nd Season Part 2", "Extras"}
	if got := r.Seasons(rz, dirs); len(got) != 1 || got[dirs[1]] != Whole {
		t.Errorf("marks of the seasons: %v", got)
	}
	if got := r.Seasons("Animes/Letra X/Higurashi no Naku Koro Ni", []string{"[2006] Higurashi no Naku Koro ni", "[2007] Higurashi no Naku Koro ni Kai", "[2009] Higurashi no Naku Koro ni Rei"}); len(got) != 2 ||
		got["[2006] Higurashi no Naku Koro ni"] != Whole || got["[2007] Higurashi no Naku Koro ni Kai"] != Part {
		t.Errorf("marks of Higurashi: %v", got)
	}

	a := find(t, r.Partial, "Re-Zero")
	targets, lost := a.Wanted(t.Context(), dirs)
	if !slices.Equal(targets, []string{rz + "/" + dirs[0], rz + "/" + dirs[3]}) || len(lost) != 0 {
		t.Errorf("wanted %q, lost %q", targets, lost)
	}
	if targets, lost = a.Wanted(t.Context(), dirs[:3]); len(targets) != 1 || len(lost) != 1 {
		t.Errorf("wanted %q, lost %q", targets, lost)
	}
	hi := find(t, r.Partial, "Higurashi")
	if targets, lost = hi.Wanted(t.Context(), []string{"[2006] Higurashi no Naku Koro ni", "[2007] Higurashi no Naku Koro ni Kai"}); len(targets) != 1 || !strings.HasSuffix(targets[0], "Kai") || len(lost) != 0 {
		t.Errorf("wanted %q, lost %q", targets, lost)
	}
	if targets, lost = hi.Wanted(t.Context(), []string{"[2006] Higurashi no Naku Koro ni"}); len(targets) != 0 || !slices.Equal(lost, []string{"Higurashi no Naku Koro ni Kai"}) {
		t.Errorf("wanted %q, lost %q", targets, lost)
	}
	dn := find(t, r.Missing, "Death Note")
	if targets, _ = dn.Wanted(t.Context(), []string{"[Group] [BD 1080p]"}); !slices.Equal(targets, []string{"Animes/Letra X/Death Note"}) {
		t.Errorf("wanted %q", targets)
	}
	// Where what is missing would go.
	if r.Home(a) != nil || r.Home(hi) != nil || r.Home(find(t, r.Whole, "86")).Name != "86.tar.enc" || r.Home(dn) != nil {
		t.Error("homes")
	}
}

// AniList has as one entry of two episodes what are two on MyAnimeList: the
// file's title tells which of them it is.
func TestTwoOVAsInOneEntry(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seasonstest.Serve(t, &seasons.APIURL)
	const rz = "Animes/Letra X/Re-Zero kara Hajimeru Isekai Seikatsu"
	snow := []File{{Path: "[FLE] Re ZERO Starting Life in Another World - Memory Snow (2018) (BD 1080p HEVC FLAC) [287D999E].mkv", Size: 5}}
	bond := []File{{Path: "Re-Zero kara Hajimeru Isekai Seikatsu/[2019] Re Zero kara Hajimeru Isekai Seikatsu - Hyouketsu no Kizuna/[Anitsu] Re Zero - Hyouketsu no Kizuna [BD].mkv", Size: 6}}
	frozen := []File{{Path: "Re-Zero kara Hajimeru Isekai Seikatsu/[Group] Re ZERO -Starting Life in Another World- The Frozen Bond [BD].mkv", Size: 7}}
	ovas := append(list(), english(item(38414, "Re:Zero kara Hajimeru Isekai Seikatsu - Hyouketsu no Kizuna", "completed", 1, 2019, 7, "ova"), "Re:ZERO -Starting Life in Another World- The Frozen Bond"))
	dirs := []string{"[2018] Re Zero kara Hajimeru Isekai Seikatsu - Memory Snow", "[2019] Re Zero kara Hajimeru Isekai Seikatsu - Hyouketsu no Kizuna"}
	for name, c := range map[string]struct {
		files      []File
		snow, bond Mark
	}{
		"Memory Snow":         {snow, Whole, None},
		"Hyouketsu no Kizuna": {bond, None, Whole},
		"The Frozen Bond":     {frozen, None, Whole},
		"both":                {slices.Concat(snow, bond), Whole, Whole},
	} {
		r := Identify(t.Context(), []Container{box("RZ.tar.enc", c.files)}, anime(), false).Report(mal.MatchAgainstCatalog(ovas, anime()), completed)
		if a, b := r.Item(36286), r.Item(38414); a != c.snow || b != c.bond {
			t.Errorf("%s: Memory Snow is %q, Hyouketsu no Kizuna %q", name, a, b)
		}
		if got := r.Seasons(rz, dirs); got[dirs[0]] != c.snow || got[dirs[1]] != c.bond {
			t.Errorf("%s: folders marked %v", name, got)
		}
		if a := find(t, r.Partial, "Re-Zero"); len(a.Short()) != 0 || len(a.Unknown()) != 0 {
			t.Errorf("%s: short %+v, unknown %+v", name, a.Short(), a.Unknown())
		}
		// Without the list, the folders' names are what there is to go by.
		r = Identify(t.Context(), []Container{box("RZ.tar.enc", c.files)}, anime(), false).Report(nil, completed)
		if got := r.Seasons(rz, dirs); name != "The Frozen Bond" && (got[dirs[0]] != c.snow || got[dirs[1]] != c.bond) {
			t.Errorf("%s, no list: folders marked %v", name, got)
		}
	}
}

// The World Cloud has a folder for each season and no IDs. What was saved
// from there counts, and what wasn't is known there by its title.
func TestWorldCloud(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seasonstest.Serve(t, &seasons.APIURL)
	cloud := func(name, title string) catalog.Entry {
		return catalog.Entry{ID: -1, Name: name, Path: "worldsub:/0:/Re Zero", Title: title}
	}
	entries := append(anime(), cloud("3. Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season [BD]", "Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season"))
	cs := []Container{
		box("Do World Cloud.tar.enc", episodes("3. Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season [BD]/%02d.mkv", 1, 16)),
		box("86.tar.enc", episodes("86 Eighty-Six/%02d.mkv", 1, 23)),
		box("Death Note.tar.enc", episodes("Death Note/Death Note - %02d.mkv", 1, 30)),
	}
	// The list is by Anitsu's folders.
	r := Identify(t.Context(), cs, entries, false).Report(mal.MatchAgainstCatalog(list(), anime()), nil)
	if r.Item(54857) != Whole || r.Item(31240) != None {
		t.Errorf("the third season is %v, the first %v", r.Item(54857), r.Item(31240))
	}
	if rz := find(t, r.Missing, "Re-Zero"); len(rz.Items) != 3 || slices.ContainsFunc(rz.Items, func(it Item) bool { return it.Node.ID == 54857 }) {
		t.Errorf("missing of Re:Zero: %+v", rz.Items)
	}
	for _, c := range []struct {
		folder string
		want   Mark
	}{
		{"86 - Eighty-Six [BD]", Whole},
		{"3. Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season [BD]", Whole},
		{"Re:Zero kara Hajimeru Isekai Seikatsu 2nd Season Part 2", None},
		{"Death Note (2006) [BD]", Part},
		{"Death Note (2015)", None}, // another, of the same name
		{"[BD]", None},
	} {
		if got := r.Titled(seasons.Title(c.folder)); got != c.want {
			t.Errorf("%s is %v, want %v", c.folder, got, c.want)
		}
	}
}

func TestTitleOf(t *testing.T) {
	for name, want := range map[string]string{
		"[Shadow Garden] Kage no Jitsuryokusha ni Naritakute! 2nd Season - 01v2 [D7644E32] [BDRip 1080p HEVC FLAC].mkv": "Kage no Jitsuryokusha ni Naritakute! 2nd Season",
		"[Anitsu] Sousou no Frieren - S01E01 [BD 1080p x265 Opus] [DUAL][2C84B686].mkv":                                 "Sousou no Frieren",
		"Sousou no Frieren - S02E01 [BD].mkv":                                    "Sousou no Frieren S2",
		"Kodomo_no_Jikan_1st_01_[V1][Lolicons_Anonimos][DVD-480P][FE4F7855].mkv": "Kodomo no Jikan 1st",
		"Cowboy Bebop - Episódio 01 [BDRip HEVC 1080p][Trial Áudio].mkv":         "Cowboy Bebop",
		"[EA-Seitokai]K-On!!_-_12_[1920x1080][BDRIP][h264][78B042D9].mkv":        "K-On!!",
		"91 Days - 01 [BD].mkv": "91 Days",
		"86 - 01.mkv":           "86",
		"01.mkv":                "",
		"Elfen.Lied.S01E05.1080p.BluRay.Dual-Audio.Opus2.0.x265-BlackRose.mkv":                    "Elfen Lied",
		"Clannad.2007.S02E03.1080p.BluRay.Opus2.0.H.265-ChucksMux.mkv":                            "Clannad (2007) S2",
		"Weathering.With.You.2019.1080p.BluRay.x265-Me.mkv":                                       "Weathering With You (2019)",
		"[Moshi Moshi] Cowboy Bebop The Movie - Knockin' on Heaven's Door [BDRip 1080p HVEC].mkv": "Cowboy Bebop The Movie - Knockin' on Heaven's Door",
		"[FLE] Re ZERO - Memory Snow (2018) (BD 1080p HEVC FLAC) [Dual Audio].mkv":                "Re ZERO - Memory Snow (2018)",
	} {
		if got := titleOf(name); got != want {
			t.Errorf("titleOf(%q) = %q, want %q", name, got, want)
		}
	}
}

// A container called like a film and a series is of the one that its files are.
func TestFilmOrSeriesOfOneTitle(t *testing.T) {
	one, many := int64(1), int64(12)
	cat := []catalog.Entry{
		{ID: 1, MALID: 6922, Name: "[2010] UBW Movie", Title: "UBW", Type: "Movie", Episodes: &one, Fame: 1},
		{ID: 2, MALID: 22297, Name: "[2014] UBW", Title: "UBW", Type: "TV", Episodes: &many, Fame: 2},
	}
	for file, want := range map[string]int64{"UBW - 01.mkv UBW - 02.mkv": 2, "UBW.mkv": 1} {
		for _, dir := range []string{"UBW/", ""} {
			var files []File
			for _, f := range strings.SplitAfter(file, ".mkv") {
				if f = strings.TrimSpace(f); f != "" {
					files = append(files, File{Path: dir + f, Size: 1 << 30})
				}
			}
			inv := Identify(t.Context(), []Container{box("UBW.tar.enc", files)}, cat, true)
			if len(inv.Groups) != 1 || inv.Groups[0].Entry.ID != want {
				t.Errorf("%q in %q: %+v, want %d", file, dir, inv.Groups, want)
			}
		}
	}
}
