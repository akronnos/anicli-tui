package releases

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"
)

type judged struct {
	Anime Anime
	Rows  []struct {
		Title, Date string
		Files       int
		Size        int64
		Sure        bool
		Fit         Fit
	}
}

// The torrents in judged.json are real ones, as Nyaa and AnimeTosho had them
// on 2026-12-24, and so is what AniList says of the anime. What each is was
// gone through by hand.
func judgedByHand(t *testing.T) (sets []judged) {
	t.Helper()
	raw, err := os.ReadFile("testdata/judged.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &sets); err != nil {
		t.Fatal(err)
	}
	return sets
}

func TestJudgeRealTitles(t *testing.T) {
	sets, n := judgedByHand(t), 0
	for _, s := range sets {
		j := newJudge(&s.Anime)
		for _, r := range s.Rows {
			at, err := time.Parse(time.DateOnly, r.Date)
			if err != nil {
				t.Fatal(err)
			}
			if got := j.judge(Read(r.Title), r.Files, r.Size, at, r.Sure); got != r.Fit {
				t.Errorf("%s: %q is %v, want %v", s.Anime.Names[0], r.Title, got, r.Fit)
			}
			n++
		}
	}
	if len(sets) != 14 || n < 250 {
		t.Fatalf("%d anime and %d titles", len(sets), n)
	}
}

// One title for each of the rules, which the real ones may obey by chance.
func TestJudgeByEachRule(t *testing.T) {
	const kusuriya, kaguya3, madoka, mushoku3, classroom4 = 54492, 43608, 48820, 59193, 59708
	const stone4, stone4part3, bleachPart2 = 57592, 62568, 53998
	const part2, first, twoNames, number, shortWord, otherCount, sameWords, inParts, filmPart2, sameNoNumber, withSpecial = 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11
	of := map[int64]Anime{
		part2:       {Names: []string{"86 Part 2", "86 EIGHTY-SIX Part 2"}, First: []string{"86", "86 EIGHTY-SIX"}, Others: []string{"86", "86 EIGHTY-SIX"}, Part: 2, Before: 11, TVDB: 1, Episodes: 12, Year: 2021, Month: 10},
		shortWord:   {Names: []string{"Some Show: Go"}, First: []string{"Some Show"}, Others: []string{"Some Show"}, Season: 2, Episodes: 12, Year: 2021, Month: 4},
		inParts:     {Names: []string{"Some Show Part 3"}, First: []string{"Some Show"}, Others: []string{"Some Show", "Some Show Part 2"}, Part: 3, TVDB: 1, Episodes: 12, Year: 2021, Month: 4},
		filmPart2:   {Names: []string{"Kizumonogatari II: Nekketsu-hen", "Kizumonogatari Part 2: Nekketsu-hen"}, First: []string{"Bakemonogatari"}, Others: []string{"Bakemonogatari", "Kizumonogatari I: Tekketsu-hen", "Kizumonogatari Part 1: Tekketsu-hen"}, Part: 2, Film: true, Episodes: 1, Year: 2016, Month: 8},
		sameWords:   {Names: []string{"Some Show III: The Long Road"}, First: []string{"Some Show"}, Others: []string{"Some Show", "Some Show II: The Long Road"}, Season: 3, Episodes: 12, Year: 2021, Month: 4},
		withSpecial: {Names: []string{"Some Show III: The Long Road"}, First: []string{"Some Show"}, Others: []string{"Some Show", "Some Show II", "Some Show: The Long Road - Picnic"}, Season: 3, Episodes: 12, Year: 2021, Month: 4},
		// The second season has no number, so the subtitle alone is its.
		sameNoNumber: {Names: []string{"Some Show III: The Long Road"}, First: []string{"Some Show"}, Others: []string{"Some Show", "Some Show: The Long Road"}, Season: 3, Episodes: 12, Year: 2021, Month: 4},
		otherCount:   {Names: []string{"Some Show 3rd Season"}, First: []string{"Some Show"}, Others: []string{"Some Show", "Some Show 2nd Season"}, Season: 3, TVDB: 2, Episodes: 12, Year: 2021, Month: 4},
		number:       {Names: []string{"86", "86 EIGHTY-SIX"}, Others: []string{"86 Part 2", "86 EIGHTY-SIX Part 2"}, Season: 1, Episodes: 11, Year: 2021, Month: 4},
		first:        {Names: []string{"K-On!", "K-ON!"}, Others: []string{"K-On!!", "K-ON! Season 2", "K-ON! Movie"}, Episodes: 13, Year: 2009, Month: 4},
		twoNames:     {Names: []string{"Kage no Jitsuryokusha ni Naritakute!", "The Eminence in Shadow"}, Others: []string{"Kage no Jitsuryokusha ni Naritakute! 2nd Season", "The Eminence in Shadow Season 2"}, Episodes: 20, Year: 2022, Month: 10},
	}
	for _, s := range judgedByHand(t) {
		of[s.Anime.MAL] = s.Anime
	}
	at := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		anime int64
		title string
		files int
		sure  bool
		want  Fit
	}{
		// Its second season goes on counting, but whoever files it here knows better.
		{kusuriya, "[X] Kusuriya no Hitorigoto (25-48) (BD 1080p)", 24, false, None},
		{kusuriya, "[X] Kusuriya no Hitorigoto (25-48) (BD 1080p)", 24, true, All},
		{kusuriya, "[X] Kusuriya no Hitorigoto 07 (BD 1080p).mkv", 0, false, Some},
		// AniList has this name for the first season alone, but the others go by it, too.
		{kusuriya, "[X][药屋少女的呢喃][01-24][BDRip 1080p]", 0, false, All},
		{kusuriya, "[X][药屋少女的呢喃][25-48][BDRip 1080p]", 0, false, None},
		// What is in the first brackets may be a group, or the anime.
		{kusuriya, "[Kusuriya no Hitorigoto] Sousou no Frieren (BD 1080p)", 24, false, None},
		{kusuriya, "[Kusuriya no Hitorigoto][01-24][BDRip 1080p]", 24, false, All},
		// Part 2 is a second season to some.
		{part2, "[X] 86 S2 (BD 1080p)", 12, false, All},
		{part2, "[X] 86 Part 2 (BD 1080p)", 12, false, All},
		{part2, "[X] 86 Part 1 (BD 1080p)", 12, false, None},
		{part2, "[X] 86 (BD 1080p)", 11, false, None},
		{part2, "[X] 86 S01 (BD 1080p)", 23, false, All},
		{part2, "[X] 86 S01 (BD 1080p)", 11, false, Some},
		{part2, "[X] 86 S01E12-E23 (BD 1080p)", 0, false, All},
		{part2, "[X] 86 S01E01-E11 (BD 1080p)", 0, false, None},
		{number, "[X] 86 (BD 1080p)", 11, false, All},
		{number, "[86][01-11][BDRip 1080p]", 11, false, All},
		{number, "[X] 86 - 05 (BD 1080p)", 0, false, Some},
		{number, "[X] 86 S2 (BD 1080p)", 12, false, None},
		{first, "[X] K-On! (BD 1080p)", 13, false, All},
		{first, "[X] K-ON! S2 (BD 1080p)", 26, false, None},
		{twoNames, "[X] The Eminence in Shadow - Kage no Jitsuryokusha ni Naritakute! (BD 1080p)", 20, false, All},
		{twoNames, "[X] The Eminence in Shadow - Master of Garden (BD 1080p)", 20, false, None},
		// A film of the same anime, or together with it.
		{kaguya3, "[X] Kaguya-sama wa Kokurasetai: First Kiss wa Owaranai (BD 1080p)", 40, false, None},
		{kaguya3, "[X] Kaguya-sama wa Kokurasetai: First Kiss wa Owaranai (BD 1080p)", 40, true, None},
		{kaguya3, "[X] Kaguya-sama wa Kokurasetai S01-S03 + First Kiss wa Owaranai (BD 1080p)", 40, false, All},
		{kaguya3, "[X] Kaguya-sama Ultra Romantic & First Kiss wa Owaranai [Complete] (BD 1080p)", 17, false, All},
		{madoka, "[X] Kaiten (BD 1080p)", 1, true, All},
		{madoka, "[X] Kaiten (BD 1080p)", 1, false, None},
		{madoka, "[X] Kaiten (2013) (BD 1080p)", 1, true, None},
		{madoka, "[X] Kaiten S2 (BD 1080p)", 1, true, None},
		// Filed under it, but of another season.
		{mushoku3, "[X] Mushoku Tensei (BD 1080p)", 14, true, All},
		{mushoku3, "[X] Mushoku Tensei (BD 1080p)", 14, false, None},
		{mushoku3, "[X] Mushoku Tensei S2 (BD 1080p)", 14, true, None},
		// It is said to be the first part by the second one alone.
		{mushoku3, "[X] Mushoku Tensei S3 Part 1 (BD 1080p)", 0, false, All},
		{mushoku3, "[X] Mushoku Tensei S3 Part 2 (BD 1080p)", 0, false, None},
		{mushoku3, "[X] Mushoku Tensei S3 (15-26) (BD 1080p)", 0, false, None},
		{mushoku3, "[X] Mushoku Tensei Part 1 (BD 1080p)", 0, false, None},
		{classroom4, "[X] Youkoso Jitsuryoku S4 Part 1 (BD 1080p)", 0, false, Some},
		{stone4, "[X] Dr. Stone: Science Future (BD 1080p)", 12, false, All},
		{stone4, "[X] Dr. Stone: Science Future Cour 1 (BD 1080p)", 12, false, All},
		{stone4, "[X] Dr. Stone S04E13-E24 (BD 1080p)", 12, false, None},
		// A later part: what has only the first ones is no pack of the season.
		{stone4part3, "[X] Dr. Stone: Science Future Part 3 (BD 1080p)", 13, false, All},
		{stone4part3, "[X] Dr. Stone: Science Future Part 2 (BD 1080p)", 12, false, None},
		{stone4part3, "[X] Dr. Stone: Science Future (BD 1080p)", 37, false, All},
		{stone4part3, "[X] Dr. Stone: Science Future (BD 1080p)", 24, false, Some},
		{stone4part3, "[X] Dr. Stone: Science Future (BD 1080p)", 24, true, All},
		{stone4part3, "[X] Dr. Stone: Science Future (01-24) (BD 1080p)", 0, false, None},
		{stone4part3, "[X] Dr. Stone: Science Future (25-37) (BD 1080p)", 0, false, All},
		{stone4part3, "[X] Dr. Stone S3 (BD 1080p)", 22, false, None},
		{stone4part3, "[X] Dr. Stone S4 (BD 1080p)", 37, false, All},
		{stone4part3, "[X] Dr. Stone S4 (BD 1080p)", 0, false, All},
		{inParts, "[X] Some Show S1 (BD 1080p)", 36, false, All},
		{inParts, "[X] Some Show S1 (BD 1080p)", 24, false, Some}, // as each part has about as many
		{filmPart2, "[X] Kizumonogatari Part 2 (BD 1080p)", 1, false, All},
		{filmPart2, "[X] Kizumonogatari Part 1 (BD 1080p)", 1, false, None},
		{filmPart2, "[X] Bakemonogatari (BD 1080p)", 15, false, None},
		// Within the season, or counted from the first one on.
		{classroom4, "[X] Youkoso Jitsuryoku S04E01-E16 (BD 1080p)", 0, false, All},
		{classroom4, "[X] Youkoso Jitsuryoku S04E17-E32 (BD 1080p)", 0, false, None},
		{classroom4, "[X] Youkoso Jitsuryoku S4 - 39-54 (BD 1080p)", 0, false, All},
		// The whole season is called what its first part is.
		{bleachPart2, "[X] Bleach: Sennen Kessen-hen (BD 1080p)", 0, false, None},
		{bleachPart2, "[X] Bleach: Sennen Kessen-hen (BD 1080p)", 13, false, None},
		{bleachPart2, "[X] Bleach: Sennen Kessen-hen (BD 1080p)", 26, false, All},
		{bleachPart2, "[X] Bleach: Sennen Kessen-hen (27-40) (BD 1080p)", 14, false, None},
		{bleachPart2, "[X] Bleach: Sennen Kessen-hen Season 1 (BD 1080p)", 26, false, None},
		{bleachPart2, "[X] Bleach: Sennen Kessen-hen - Ketsubetsu-tan (01-13) (BD 1080p)", 13, false, All},
		{mushoku3, "[X] Mushoku Tensei Isekai Ittara Honki Dasu S3 (BD 1080p)", 0, false, All},
		// Its own word is too short to tell it, and its own number is what counts.
		{shortWord, "[X] Some Show Go (BD 1080p)", 12, false, All},
		{shortWord, "[X] Some Show Let It Go (BD 1080p)", 12, false, None},
		{otherCount, "[X] Some Show S3 (BD 1080p)", 12, false, All},
		{otherCount, "[X] Some Show S2 (BD 1080p)", 12, false, None},
		{sameWords, "[X] Some Show The Long Road S3 (BD 1080p)", 12, false, All},
		{sameWords, "[X] Some Show The Long Road S2 (BD 1080p)", 12, false, None},
		{withSpecial, "[X] Its Name in English - The Long Road (BD 1080p)", 12, false, All},
		{sameNoNumber, "[X] Some Show The Long Road S3 (BD 1080p)", 12, false, All},
		{sameNoNumber, "[X] Some Show The Long Road (BD 1080p)", 12, false, None},
		// With the season's number, the beginning of the name is enough.
		{classroom4, "[X] Youkoso Jitsuryoku S4 (BD 1080p)", 0, false, All},
		{classroom4, "[X] Youkoso Japari Park S4 (BD 1080p)", 0, false, None},
	} {
		a := of[c.anime]
		if got := newJudge(&a).judge(Read(c.title), c.files, 0, at, c.sure); got != c.want {
			t.Errorf("%q (sure: %v) is %v of %s, want %v", c.title, c.sure, got, a.Names[0], c.want)
		}
	}
}

// What is far too small for a season has only its opening, or the like.
func TestJudgeBySize(t *testing.T) {
	j := newJudge(&Anime{Names: []string{"Some Show"}, Episodes: 12, Year: 2021, Month: 4})
	for size, want := range map[int64]Fit{0: All, 500 << 20: Some, 2 << 30: All} { // 0 = the site doesn't say
		if got := j.judge(Read("[X] Some Show (BD 1080p)"), 0, size, time.Time{}, false); got != want {
			t.Errorf("one of %d bytes is %v, want %v", size, got, want)
		}
	}
}

// A disc can't have what wasn't on TV yet.
func TestJudgeBeforeTheEnd(t *testing.T) {
	of := map[int64]Anime{}
	for _, s := range judgedByHand(t) {
		of[s.Anime.MAL] = s.Anime
	}
	on, over := time.Date(2026, 5, 20, 0, 0, 0, 0, time.UTC), time.Date(2026, 7, 20, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		title     string
		files     int
		then, now Fit
	}{
		{"[X] Dr. Stone: Science Future (BD 1080p)", 0, Some, All},
		{"[X] Dr. Stone: Science Future (WEB 1080p)", 0, Some, All},
		{"[X] Dr. Stone: Science Future Part 3 (BD 1080p)", 0, Some, All},
		{"[X] Dr. Stone: Science Future Part 3 (WEB 1080p)", 0, All, All}, // some are put there all at once
		{"[X] Dr. Stone: Science Future Part 3 (BD 1080p)", 13, All, All}, // and there it is, after all
		{"[X] Dr. Stone: Science Future (BD 1080p)", 37, All, All},
		{"[X] Dr. Stone: New World (BD 1080p)", 0, None, None},
	} {
		a := of[62568] // from April to June
		j := newJudge(&a)
		if then, now := j.judge(Read(c.title), c.files, 0, on, false), j.judge(Read(c.title), c.files, 0, over, false); then != c.then || now != c.now {
			t.Errorf("%q (%d files) is %v in May and %v in July, want %v and %v", c.title, c.files, then, now, c.then, c.now)
		}
	}
	few := newJudge(&Anime{Names: []string{"Some OVA"}, Episodes: 6, Year: 2026, Month: 5}) // it may all come out on one day
	if got := few.judge(Read("[X] Some OVA (BD 1080p)"), 0, 0, on, false); got != All {
		t.Errorf("the OVA is %v", got)
	}
}

// What a film that isn't out on disc yet may be called once it is.
func TestJudgeFilmToCome(t *testing.T) {
	sets := judgedByHand(t)
	at := slices.IndexFunc(sets, func(s judged) bool { return s.Anime.MAL == 48820 })
	j := newJudge(&sets[at].Anime)
	out := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	for title, want := range map[string]Fit{
		"[rosie x WonderhoyRips] Puella Magi Madoka Magica the Movie -Walpurgisnacht Rising- (2026) [1080p BD][HEVC][FLAC][JPN][ENG Sub]": All,
		"[Group] Mahou Shoujo Madoka Magica Movie 4: Walpurgis no Kaiten (BD 1080p HEVC)":                                                 All,
		"Puella.Magi.Madoka.Magica.The.Movie.Walpurgisnacht.Rising.2026.1080p.BluRay.x265.10bit-X":                                        All,
		"[MTBB] Madoka Magica Movie 4 (BD 1080p)":                                                                                         All,
		"[MTBB] Mahou Shoujo Madoka Magica Movie 1-4 (BD 1080p)":                                                                          All,
		"[Moozzi2] Gekijouban Mahou Shoujo Madoka Magica - Walpurgis no Kaiten (BD 1920x1080 x.265 FLACx3) Movie":                         All,
		"劇場版 魔法少女まどか☆マギカ〈ワルプルギスの廻天〉 (BD 1080p)":                                                                                           All,
		"Walpurgisnacht Rising (2026) [BD 1080p]":                                                                                         All,
		"[Headpatter] Mahou Shoujo Madoka Magica Movie 3: Rebellion (BD 1080p)":                                                           None,
		"Mahou Shoujo Madoka Magica (BD 1080p) [Batch]":                                                                                   None,
		"[X] Mahou Shoujo Madoka Magica Movie 1-3 (BD 1080p)":                                                                             None,
		"[X] Puella Magi Madoka Magica the Movie: Eternal (BD 1080p)":                                                                     None,
	} {
		if got := j.judge(Read(title), 0, 0, out, false); got != want {
			t.Errorf("%q is %v, want %v", title, got, want)
		}
	}
	for _, title := range []string{"[X] Mahou Shoujo Madoka Magica Movie 1-3 (BD 1080p)", "[X] Madoka Magica Movie 3 (BD 1080p)"} {
		if got := j.judge(Read(title), 0, 0, out, true); got != None {
			t.Errorf("filed under the wrong film, %q is %v", title, got)
		}
	}
	if got := j.judge(Read("[MTBB] Madoka Magica Movie 4 (BD 1080p)"), 0, 0, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), true); got != None {
		t.Errorf("from before the film came out: %v", got)
	}
}

func TestRead(t *testing.T) {
	for _, c := range []struct {
		title string
		want  Title
		label string
	}{
		{"[DB] Youkoso Jitsuryoku Shijou Shugi no Kyoushitsu e 4th Season: 2-nensei-hen 1 Gakki | Classroom of the Elite 4th Season: Second Year, First Semester [Dual Audio 10bit BD1080p][HEVC-x265]",
			Title{Source: BD, Height: 1080, Codec: "HEVC", Dual: true, seasons: []int{4}}, "BD 1080p HEVC dual"},
		{"[Spartanoah] Classroom of the Elite Season 4 (BD Remux 1080p AVC FLAC2.0) | Youkoso Jitsuryoku Shijou Shugi no Kyoushitsu e",
			Title{Source: BD, Remux: true, Height: 1080, Codec: "AVC", seasons: []int{4}}, "BD remux 1080p AVC"},
		{"[/a/nonymous] Mushoku Tensei: Jobless Reincarnation S03E01-E07 (1080p BD Remux 2.0 pcm)",
			Title{Source: BD, Remux: true, Height: 1080, seasons: []int{3}, episodes: span{1, 7}}, "BD remux 1080p"},
		{"[PMR] [BDMV][Mushoku Tensei Jobless Reincarnation Season 3[Vol.1][JPN] | Mushoku Tensei III: Isekai Ittara Honki Dasu",
			Title{Source: BD, Disc: true, seasons: []int{3}, volumes: span{1, 1}}, "BD disco"},
		{"[rosie x WonderhoyRips] Puella Magi Madoka Magica the Movie -Walpurgisnacht Rising- (2026) [1080p CAM V2][HEVC][FLAC][JPN][ENG Sub]",
			Title{Source: Cam, Height: 1080, Codec: "HEVC", years: []int{2026}, film: true}, "1080p HEVC"},
		{"[WF] Oshi no Ko 2nd Season [BD 1080p x265 OPUS][DUAL][PT-BR] (My Star! | S02 | Dublado)",
			Title{Source: BD, Height: 1080, Codec: "HEVC", Dual: true, Portuguese: true, seasons: []int{2}}, "BD 1080p HEVC dual PT-BR"},
		{"[SubsPlease] Youkoso Jitsuryoku Shijou Shugi no Kyoushitsu e S4 (01-16) (1080p) [Batch]",
			Title{Height: 1080, seasons: []int{4}, episodes: span{1, 16}, complete: true}, "1080p"},
		{"Classroom.of.the.Elite.S04E14.1080p.CR.WEB-DL.DUAL.AAC2.0.H.264-VARYG",
			Title{Source: Web, Height: 1080, Codec: "AVC", Dual: true, seasons: []int{4}, episodes: span{14, 14}}, "WEB 1080p AVC dual"},
		{"[EMBER] Spy x Family (2022) (Season 1 | Part 02 [EP: 13-25]) [BDRip] [1080p Dual Audio HEVC 10 bits DDP]",
			Title{Source: BD, Height: 1080, Codec: "HEVC", Dual: true, seasons: []int{1}, parts: []int{2}, years: []int{2022}, episodes: span{13, 25}}, "BD 1080p HEVC dual"},
		{"[Trix] K-ON! - S01+02+OVA+Movie [Dual Audio] (BD 1080p AV1)",
			Title{Source: BD, Height: 1080, Codec: "AV1", Dual: true, seasons: []int{1, 2}}, "BD 1080p AV1 dual"},
		{"[DBD-Raws][药屋少女的呢喃 第二季/Kusuriya no Hitorigoto S2][13-18TV][BOX3][1080P][BDRip][HEVC-10bit][FLAC][MKV]",
			Title{Source: BD, Height: 1080, Codec: "HEVC", seasons: []int{2}, volumes: span{3, 3}}, "BD 1080p HEVC"},
		{"[Judas] Mushishi Zoku Shou (DVD 480p)", Title{Source: DVD, Height: 480}, "DVD 480p"},
		{"[Group][Some Show][05][BDRip]", Title{Source: BD, episodes: span{5, 5}}, "BD"},
		{"[Group][Some Show] 05 [BDRip]", Title{Source: BD, episodes: span{5, 5}}, "BD"},
		{"Some Show [05] [BDRip]", Title{Source: BD, episodes: span{5, 5}}, "BD"},
		{"[Some Show][05][BDRip]", Title{Source: BD, episodes: span{5, 5}}, "BD"},
		{"[Group] 86 [BDRip]", Title{Source: BD}, "BD"},
		{"Some Show [BDRip] 05", Title{Source: BD, episodes: span{5, 5}}, "BD"},
		{"[Group] Some Show BD-BOX 2 [1080p]", Title{Source: BD, Height: 1080, volumes: span{2, 2}}, "BD 1080p"},
		{"[Group] Some Show S00E02 (BD) | Some Show II | OVA (S02E00)", Title{Source: BD, seasons: []int{2}, inSeason: true, extras: true}, "BD"},
		{"[Group] Some Show S01E17.5 (OVA) [BDRip]", Title{Source: BD, seasons: []int{1}, episodes: span{17, 17}, inSeason: true, extras: true}, "BD"},
		{"[Group] Some Show S01E01-E12 + S00E01 [BDRip]", Title{Source: BD, seasons: []int{1}, episodes: span{1, 1}, inSeason: true}, "BD"},
		{"[Group] Some Show: Culling Game - Zenpen [BDRip]", Title{Source: BD, parts: []int{1}}, "BD"},
		{"[Group] Some Show: Culling Game - Kouhen [BDRip]", Title{Source: BD, parts: []int{2}}, "BD"},
		{"[Group] Some Show S4 Part 3+4 [BDRip] (Some Show - Kouhen)", Title{Source: BD, seasons: []int{4}, parts: []int{3, 4}}, "BD"},
		{"[Group] Some Show S31 [BDRip]", Title{Source: BD, seasons: []int{31}}, "BD"},
		{"[OST] Some Show [BDRip]", Title{Source: BD, extras: true}, "BD"},
		{"[Group] Some Show - Specials [BDRip]", Title{Source: BD, extras: true}, "BD"},
		{"[Group] Some Show S1+S2 + Specials [BDRip]", Title{Source: BD, seasons: []int{1, 2}}, "BD"},
		{"", Title{}, ""},
		{"[]()|/ - ~", Title{}, ""},
	} {
		got := Read(c.title)
		if got.Label() != c.label {
			t.Errorf("%q: label %q, want %q", c.title, got.Label(), c.label)
		}
		c.want.names, c.want.group = got.names, got.group
		c.want.film = c.want.film || got.film
		if !slices.Equal(got.seasons, c.want.seasons) || !slices.Equal(got.parts, c.want.parts) || !slices.Equal(got.years, c.want.years) ||
			got.Source != c.want.Source || got.Disc != c.want.Disc || got.Remux != c.want.Remux || got.Height != c.want.Height || got.Codec != c.want.Codec ||
			got.Dual != c.want.Dual || got.Portuguese != c.want.Portuguese || got.volumes != c.want.volumes || got.episodes != c.want.episodes || got.complete != c.want.complete || got.extras != c.want.extras || got.inSeason != c.want.inSeason && c.want.inSeason {
			t.Errorf("%q:\n got %+v\nwant %+v", c.title, got, c.want)
		}
	}
	if g := Read("[Spartanoah] Classroom of the Elite Season 4 (BD 1080p)").Group(); g != "Spartanoah" {
		t.Errorf("group %q", g)
	}
}

func TestQuery(t *testing.T) {
	for _, c := range []struct {
		names []string
		tags  []string
		want  string
	}{
		{[]string{"Youkoso Jitsuryoku Shijou Shugi no Kyoushitsu e 4th Season 2-nensei-hen Ichi Gakki", "Classroom of the Elite 4th Season: Second Year, First Semester"},
			[]string{"bd", "bluray", "blu"}, "((youkoso jitsuryoku)|(classroom elite)) (bd|bluray|blu)"},
		{[]string{"Mahou Shoujo Madoka☆Magica: Walpurgis no Kaiten", "Puella Magi Madoka Magica the Movie -Walpurgisnacht: Rising-"}, nil, "((madoka magica)|(puella magi))"},
		{[]string{"Kaguya-sama wa Kokurasetai: Ultra Romantic", "Kaguya-sama: Love is War -Ultra Romantic-"}, []string{"bd"}, "kaguya sama (bd)"},
		{[]string{"K-ON!!", "K-ON! Season 2"}, []string{"bd"}, `"K-ON" (bd)`},
		{[]string{"86", ""}, nil, `"86"`},
		{nil, []string{"bd"}, "(bd)"},
	} {
		a := Anime{Names: c.names}
		if got := a.query(c.tags...); got != c.want {
			t.Errorf("%q: %s, want %s", c.names, got, c.want)
		}
	}
	// What the seasons are called besides may be left out, but not in a film.
	for _, c := range []struct {
		anime Anime
		want  string
	}{
		{Anime{Names: []string{"Dr. STONE: SCIENCE FUTURE Part 3", "Dr. STONE SCIENCE FUTURE Cour 3"}, First: []string{"Dr. STONE", "Dcst"}}, "dr stone"},
		{Anime{Names: []string{"BLEACH: Sennen Kessen-hen", "BLEACH: Thousand-Year Blood War"}, First: []string{"BLEACH"}}, "bleach"},
		{Anime{Names: []string{"Overlord: Sei Oukoku-hen", "OVERLORD: The Sacred Kingdom"}, First: []string{"Overlord"}, Film: true}, "((overlord sei)|(overlord sacred))"},
		{Anime{Names: []string{"Gundam Build Divers"}, First: []string{"Kidou Senshi Gundam", "Gundam"}}, "gundam"},
		{Anime{Names: []string{"Fate/Zero"}, First: []string{"Fate"}}, "fate zero"}, // too little to go by
	} {
		if got := c.anime.query(); got != c.want {
			t.Errorf("%q: %s, want %s", c.anime.Names, got, c.want)
		}
	}
}
