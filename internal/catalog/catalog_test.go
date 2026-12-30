package catalog

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNormalizeAndSearch(t *testing.T) {
	if got := Normalize("Re:Zero"); got != "rezero" {
		t.Fatalf("Normalize(Re:Zero) = %q", got)
	}
	if got := Normalize("Café & Résumé!"); got != "caferesume" {
		t.Fatalf("Normalize(Café & Résumé!) = %q", got)
	}

	// Plain text takes a shorter way to the same.
	for _, title := range []string{"Re:Zero", "86 Eighty-Six!!", "K-ON!", "  ", "[A] b_C (2019)"} {
		if short, long := Normalize(title), Normalize("é"+title); long != "e"+short {
			t.Errorf("Normalize(%q) = %q, or %q", title, short, long)
		}
	}

	entries := []Entry{
		{ID: 1, Name: "Radiant", Title: "Radiant", Path: "Animes/Letra R"},
		{ID: 2, Name: "Re-Kan", Title: "Re-Kan", Path: "Animes/Letra R"},
		{ID: 3, Name: "Re-Zero kara Hajimeru Isekai Seikatsu", Title: "Re:Zero kara Hajimeru Isekai Seikatsu", Path: "Animes/Letra R", Image: "https://cdn.example/rezero.jpg"},
		{ID: 4, Name: "86 Eighty-Six", Title: "86 Eighty-Six", Path: "Animes/0-9", Image: "https://cdn.example/86.jpg"},
	}
	hits := Search(entries, "re:zero")
	if len(hits) != 1 || hits[0].ID != 3 {
		t.Fatalf("Search(re:zero) = %+v", hits)
	}

	matched := MatchCovers(entries, []string{
		"Animes/0-9/86 Eighty-Six/Season 1/ep01.mkv",
		"Animes/Letra R/Re-Zero kara Hajimeru Isekai Seikatsu/ep01.mkv",
	})
	if len(matched) != 2 {
		t.Fatalf("MatchCovers len = %d, want 2: %+v", len(matched), matched)
	}
	if matched["Animes/0-9/86 Eighty-Six"].ID != 4 {
		t.Fatalf("wrong 86 Eighty-Six cover match: %+v", matched)
	}
}

func TestMergeSearchDeduplicatesAndOrdersExactBeforeApprox(t *testing.T) {
	yr := int64(2016)
	local := []Entry{
		{ID: 3, Name: "Re-Zero", Path: "Animes/Letra R", Title: "Re:Zero", Year: &yr},
	}
	server := []ServerHit{
		{Name: "Re-Zero", Path: "Animes/Letra R/Re-Zero", Kind: "anime"}, // dup of local
		{Name: "Re:Zero Mangá", Path: "Mangas/Re-Zero", Kind: "manga"},   // exact non-anime server hit
		{Name: "Radiant", Path: "Animes/Letra R/Radiant", Kind: "anime"}, // approx server hit
	}
	hits := MergeSearch("re:zero", local, server)
	if len(hits) != 3 {
		t.Fatalf("expected 3 deduplicated hits, got %d: %+v", len(hits), hits)
	}
	if hits[0].Path != "Animes/Letra R/Re-Zero" || hits[0].Approx || hits[0].Year == nil {
		t.Fatalf("hit[0] unexpected: %+v", hits[0])
	}
	if hits[1].Path != "Mangas/Re-Zero" || hits[1].Approx || hits[1].Kind != "manga" {
		t.Fatalf("hit[1] unexpected: %+v", hits[1])
	}
	if hits[2].Path != "Animes/Letra R/Radiant" || !hits[2].Approx {
		t.Fatalf("hit[2] expected approx Radiant, got: %+v", hits[2])
	}
}

func TestNormalizeUnicodeAltTitlesAndCloudFolders(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())

	if Normalize("Spy × Family") != Normalize("Spy x Family") {
		t.Fatalf("expected Spy × Family == Spy x Family: %q vs %q", Normalize("Spy × Family"), Normalize("Spy x Family"))
	}
	if Normalize("Ｈｕｎｔｅｒ × Ｈｕｎｔｅｒ") != "hunterxhunter" {
		t.Fatalf("expected NFKD fullwidth normalization, got %q", Normalize("Ｈｕｎｔｅｒ × Ｈｕｎｔｅｒ"))
	}

	// Verify FetchFrom extracts AltTitles and string-encoded mal_id, and Search matches AltTitles.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total": 1,
			"animes": []map[string]any{
				{
					"id":   10,
					"name": "Shingeki no Kyojin",
					"path": "Animes/Letra S",
					"jikan": map[string]any{
						"mal_id":         "16498",
						"title":          "Shingeki no Kyojin",
						"title_english":  "Attack on Titan",
						"title_japanese": "進撃の巨人",
						"title_synonyms": []string{"AoT", "SnK"},
						"titles": []map[string]any{
							{"type": "Default", "title": "Shingeki no Kyojin"},
							{"type": "Synonym", "title": "Advancing Giants"},
						},
					},
				},
			},
		})
	}))
	defer srv.Close()

	entries, err := FetchFrom(context.Background(), srv.URL, nil)
	if err != nil || len(entries) != 1 {
		t.Fatalf("FetchFrom = (%d, %v)", len(entries), err)
	}
	if entries[0].MALID != 16498 {
		t.Fatalf("expected MALID=16498, got %d", entries[0].MALID)
	}
	if len(Search(entries, "Advancing Giants")) != 1 || len(Search(entries, "Shingeki no Kyojin")) != 1 {
		t.Fatalf("expected Search to match AltTitles, got alt=%+v", entries[0].AltTitles)
	}

	// Verify FetchCloudFolders scans anime buckets & Filmes while skipping Mangas and not descending into anime dirs.
	tree := map[string][]CloudDirItem{
		"": {
			{Name: "Animes", IsDirectory: true},
			{Name: "Filmes", IsDirectory: true},
			{Name: "Mangas", IsDirectory: true},
		},
		"Animes": {
			{Name: "0-9", IsDirectory: true},
			{Name: "Letra R", IsDirectory: true},
			{Name: "Em Lançamento", IsDirectory: true},
		},
		"Animes/0-9": {
			{Name: "86 Eighty-Six", IsDirectory: true},
		},
		"Animes/Letra R": {
			{Name: "Re-Zero", IsDirectory: true},
		},
		"Animes/Em Lançamento": {
			{Name: "Sousou no Frieren", IsDirectory: true},
		},
		"Filmes": {
			{Name: "Kimi no Na wa", IsDirectory: true},
		},
		"Mangas": {
			{Name: "Berserk", IsDirectory: true},
		},
	}
	cloud, err := FetchCloudFolders(context.Background(), true, func(_ context.Context, rp string) ([]CloudDirItem, error) {
		return tree[rp], nil
	})
	if err != nil {
		t.Fatalf("FetchCloudFolders failed: %v", err)
	}
	if len(cloud) != 4 {
		t.Fatalf("expected 4 cloud anime folders (skipping Mangas), got %d: %+v", len(cloud), cloud)
	}
	merged := MergeEntries(entries, cloud)
	if len(merged) != 5 {
		t.Fatalf("expected 5 merged entries, got %d", len(merged))
	}

	// Verify FetchCloudOSTFolders scans OSTs/ separately and MatchOSTEntries avoids false positives.
	ostTree := map[string][]CloudDirItem{
		"": {
			{Name: "Animes", IsDirectory: true},
			{Name: "OSTs", IsDirectory: true},
		},
		"OSTs": {
			{Name: "Letra R", IsDirectory: true},
			{Name: "86 Eighty-Six Original Soundtrack [FLAC]", IsDirectory: true},
			{Name: "Monster Musume OST", IsDirectory: true},
		},
		"OSTs/Letra R": {
			{Name: "Re-Zero kara Hajimeru Isekai Seikatsu OST [Hi-Res]", IsDirectory: true},
		},
	}
	ostFolders, err := FetchCloudOSTFolders(context.Background(), true, func(_ context.Context, rp string) ([]CloudDirItem, error) {
		return ostTree[rp], nil
	})
	if err != nil {
		t.Fatalf("FetchCloudOSTFolders failed: %v", err)
	}
	if len(ostFolders) != 3 {
		t.Fatalf("expected 3 OST folders, got %d: %+v", len(ostFolders), ostFolders)
	}
	rezeroOST := MatchOSTEntries(ostFolders, []string{"Re:Zero kara Hajimeru Isekai Seikatsu", "Re-Zero"})
	if len(rezeroOST) != 1 || rezeroOST[0].Name != "Re-Zero kara Hajimeru Isekai Seikatsu OST [Hi-Res]" {
		t.Fatalf("MatchOSTEntries(Re:Zero) = %+v", rezeroOST)
	}
	if monsterFalse := MatchOSTEntries(ostFolders, []string{"Monster"}); len(monsterFalse) != 0 {
		t.Fatalf("Monster should not false-match Monster Musume OST: %+v", monsterFalse)
	}
}

// Folders of many anime aren't the one whose title begins like them.
func TestMatchByTitleKnowsSharedFolders(t *testing.T) {
	entries := []Entry{{ID: 1, Title: "Down Load"}, {ID: 2, Title: "Home!"}, {ID: 3, Title: "Special A"}, {ID: 4, Title: "Music Girl"}, {ID: 5, Title: "Anime Sanjuushi"}, {ID: 6, Title: "Extra Olympia Kyklos"}, {ID: 7, Title: "SP"}}
	for name, want := range map[string]int64{
		"Downloads": 0, "Download": 0, "downloads.tar.enc": 0, "home": 0, "Special": 0, "Music": 0, "Animes": 0, "Extra": 0, "SP": 0,
		"Down Load": 1, "Down Load S2": 1, "HOME!": 2, "Home!.tar.enc": 2, "Special A": 3, "Music Girl": 4, "Anime Sanjuushi": 5, "Extra Olympia": 6,
	} {
		if m, _ := MatchByTitle(name, entries); m.ID != want {
			t.Errorf("%s is %q", name, m.Title)
		}
	}
}

func TestUndotted(t *testing.T) {
	for name, want := range map[string]string{
		"Elfen.Lied.S01.1080p.BluRay.Dual-Audio.Opus2.0.x265-BlackRose":               "Elfen Lied S01",
		"Elfen.Lied.S00E01.1080p.BluRay.Opus2.0.x265-Me":                              "Elfen Lied S00E01",
		"86.Eighty.Six.S01E02.REPACK.1080p.Blu-ray.Opus2.0.x265-koala":                "86 Eighty Six S01E02",
		"Show.S01.DUAL.BD.1080p.HEVC-Me":                                              "Show S01",
		"Clannad.2007.S02E03.1080p.BluRay.Opus2.0.H.265-ChucksMux":                    "Clannad (2007) S02E03",
		"Weathering.With.You.2019.2160p.WEB-DL.x265-Me":                               "Weathering With You (2019)",
		"91.Days.S01E07.A.Poor.Player.1080p.BluRay.Remux.Dual-Audio.FLAC2.0.H.264-Me": "91 Days S01E07 A Poor Player",
		"Show.S01":                       "Show.S01", // one dot may be the title's: "Dr.Stone"
		"A.I.C.O. Incarnation":           "A.I.C.O. Incarnation",
		"[Me] Show - 01 [BD.1080p.x265]": "[Me] Show - 01 [BD.1080p.x265]",
		"1080p.x265.mkv":                 "1080p", // something is left
		"":                               "",
	} {
		if got := Undotted(name); got != want {
			t.Errorf("Undotted(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestExtractCleanAnimeNameAndMatchByTitle(t *testing.T) {
	cases := map[string]string{
		"No_Game_No_Life.tar.enc":                                           "No Game No Life",
		"[Anitsu] Tenki no Ko [BD 2160p x265 FLAC] [DUAL].tar.enc":          "Tenki no Ko",
		"[2014] Re-Zero Season 2 [BD 1080p x265 FLAC] [DUAL][D92C8EC5].mkv": "Re-Zero",
		"Sousou no Frieren Extras":                                          "Sousou no Frieren",
	}
	for in, want := range cases {
		if got := ExtractCleanAnimeName(in); got != want {
			t.Fatalf("ExtractCleanAnimeName(%q) = %q, want %q", in, got, want)
		}
	}

	entries := []Entry{
		{ID: 1, Name: "No Game No Life", Title: "No Game No Life", Path: "Animes/Letra N", Image: "https://cdn/ngnl.jpg"},
		{ID: 2, Name: "Re-Zero", Title: "Re:Zero kara Hajimeru Isekai Seikatsu", AltTitles: []string{"Re:Zero"}, Path: "Animes/Letra R"},
		{ID: 3, Name: "Re-Zero", Title: "Re:Zero kara Hajimeru Isekai Seikatsu", Path: "Animes/Letra R", Image: "https://cdn/rezero.jpg"},
	}

	if m, ok := MatchByTitle("No_Game_No_Life.tar.enc", entries); !ok || m.ID != 1 {
		t.Fatalf("MatchByTitle(No_Game_No_Life.tar.enc) = (%+v, %v)", m, ok)
	}
	// Tie-breaker prefers entry with cover image (ID 3 over ID 2).
	if m, ok := MatchByTitle("Re:Zero Season 2", entries); !ok || m.ID != 3 {
		t.Fatalf("expected Re:Zero Season 2 to match ID 3 (with Image), got (%+v, %v)", m, ok)
	}
}

// Releases put the words of a title in another order, and leave its marks out.
func TestMatchByTitleInAnyOrder(t *testing.T) {
	entries := []Entry{
		{ID: 1, Name: "Umineko no Naku Koro ni", Title: "Umineko: When They Cry", AltTitles: []string{"When They Cry 3"}},
		{ID: 2, Name: "Higurashi no Naku Koro Ni", Title: "Higurashi: When They Cry"},
		{ID: 3, Name: "Beyond the End", Title: "Journey's End: Beyond"},
		{ID: 4, Name: "Sky Blue", Title: "Sky Blue"},
		{ID: 5, Name: "Song Of The Sea [OVA]", Title: "The Song of Sea"},
		{ID: 6, Name: "Song Of The Sea [TV]", Title: "The Song of Sea", Image: "https://cdn/song.jpg"},
	}
	for name, want := range map[string]int{
		"When They Cry Higurashi S03":            2,
		"When They Cry Higurashi":                2,
		"[G] When They Cry - Umineko [BD 1080p]": 1,
		"They Cry When Higurashi":                2,
		"Beyond Journeys End":                    3, // the mark isn't a space
		"Of the Sea The Song":                    0, // a word more
		"Sea of the Song":                        6, // the one with a cover, as always
		"Blue Sky":                               0, // too few to tell
		"When They Cry Higurashis":               0,
		"When They Cry Hirugashi":                0, // the same letters
	} {
		if e, _ := MatchByTitle(name, entries); int(e.ID) != want {
			t.Errorf("%q is %d (%s), want %d", name, e.ID, e.Name, want)
		}
	}
	// A title that starts the same goes first.
	entries = append(entries, Entry{ID: 7, Name: "When They Cry Higur", Title: "When They Cry Higur"})
	if e, _ := MatchByTitle("When They Cry Higurashi", entries); e.ID != 7 {
		t.Errorf("found %+v", e)
	}
}

func TestParseSeasonDateAndScoring(t *testing.T) {
	if m := ParseSeasonDate("Re-Zero_S02.tar.enc"); !m.HasSeason || m.Season != 2 {
		t.Fatalf("Re-Zero_S02.tar.enc -> %+v, want Season=2", m)
	}
	if m := ParseSeasonDate("Attack on Titan 2nd Season (2017)"); !m.HasSeason || m.Season != 2 || m.Year != 2017 {
		t.Fatalf("2nd Season (2017) -> %+v", m)
	}
	if m := ParseSeasonDate("Overlord III Original Soundtrack [2018.10.24]"); !m.HasSeason || m.Season != 3 || m.Year != 2018 || m.Month != 10 || m.Day != 24 {
		t.Fatalf("Overlord III [2018.10.24] -> %+v", m)
	}
	if m := ParseSeasonDate("3ª Temporada (Fall 2024)"); !m.HasSeason || m.Season != 3 || m.Year != 2024 || m.Month != 10 {
		t.Fatalf("3a Temporada (Fall 2024) -> %+v", m)
	}
	if m := ParseSeasonDate("[Re-Zero OST] (16.06.22)"); m.HasSeason || m.Year != 2016 || m.Month != 6 || m.Day != 22 {
		t.Fatalf("(16.06.22) -> %+v", m)
	}
	if m := ParseSeasonDate("Complete OST (Season 1-3)"); !m.IsMultiSeason || m.HasSeason {
		t.Fatalf("Season 1-3 span must set IsMultiSeason=true and HasSeason=false, got %+v", m)
	}
	// Ensure numbers in titles, discs, and resolutions never produce false season/year matches.
	for _, benign := range []string{
		"[ANSK] 86 Eighty-Six [BD 1080p x265]",
		"Mob Psycho 100 [1920x1080 HEVC]",
		"Disc 2",
		"CD II",
		"No. 6 - 01.mkv",
	} {
		if m := ParseSeasonDate(benign); m.HasSeason || m.Year != 0 {
			t.Fatalf("unexpected season/year from %q: %+v", benign, m)
		}
	}

	s1 := ParseSeasonDate("Season 1 (2016)")
	s2 := ParseSeasonDate("Season 2 (2020)")
	ostS2 := ParseSeasonDate("Re-Zero 2nd Season OST (2020-10-28)")
	if ScoreSeasonDateMatch(s1, ostS2) >= 0 {
		t.Fatalf("Season 1 must reject Season 2 OST")
	}
	if sc := ScoreSeasonDateMatch(s2, ostS2); sc <= 0 {
		t.Fatalf("Season 2 must positively match Season 2 OST, got %d", sc)
	}
}
