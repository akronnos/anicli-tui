package mal

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
)

func TestPKCEAuthorizeURLAndCodeExtraction(t *testing.T) {
	verifier, state, err := GeneratePKCE()
	if err != nil {
		t.Fatal(err)
	}
	if len(verifier) < 43 || len(verifier) > 128 {
		t.Fatalf("MAL PKCE verifier length out of spec [43..128]: %d", len(verifier))
	}
	u := AuthorizeURL(DefaultOAuthBase, "my-client-id", "http://localhost:3001/mal/callback", verifier, state)
	if !strings.Contains(u, "code_challenge_method=plain") || !strings.Contains(u, "code_challenge="+verifier) || !strings.Contains(u, "client_id=my-client-id") {
		t.Fatalf("unexpected MAL authorize URL: %s", u)
	}

	code, gotState, err := ExtractCodeFromInput("http://localhost:3001/mal/callback?code=abc123&state=" + state)
	if err != nil || code != "abc123" || gotState != state {
		t.Fatalf("ExtractCodeFromInput URL = (%q, %q, %v)", code, gotState, err)
	}
	code, _, err = ExtractCodeFromInput("raw_mal_code_xyz")
	if err != nil || code != "raw_mal_code_xyz" {
		t.Fatalf("ExtractCodeFromInput raw = (%q, %v)", code, err)
	}
}

func TestOAuthExchangeRefreshAndAPIv2Client(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANICLI_CONFIG_DIR", tmp)
	t.Setenv("ANICLI_DATA_DIR", tmp)

	var refreshed atomic.Int32
	var lastPutStatus, lastPutScore, lastPutEps string
	var deletedID string

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/oauth/token":
			_ = r.ParseForm()
			gt := r.Form.Get("grant_type")
			if gt == "authorization_code" {
				if r.Form.Get("code") != "good-code" || r.Form.Get("code_verifier") != "verif123" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(Token{
					AccessToken:  "access-1",
					RefreshToken: "refresh-1",
					TokenType:    "Bearer",
					ExpiresIn:    3600,
				})
				return
			}
			if gt == "refresh_token" && r.Form.Get("refresh_token") == "refresh-1" {
				refreshed.Add(1)
				_ = json.NewEncoder(w).Encode(Token{
					AccessToken:  "access-2",
					RefreshToken: "refresh-2",
					TokenType:    "Bearer",
					ExpiresIn:    3600,
				})
				return
			}
			w.WriteHeader(http.StatusUnauthorized)

		case r.Method == http.MethodGet && r.URL.Path == "/v2/users/@me":
			if r.Header.Get("Authorization") == "Bearer expired-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(UserProfile{
				ID:   42,
				Name: "akron_mal",
				Statistics: AnimeStats{
					NumItemsWatching:    3,
					NumItemsPlanToWatch: 12,
					NumItemsCompleted:   99,
					NumItems:            114,
					MeanScore:           8.15,
				},
			})

		case r.Method == http.MethodGet && r.URL.Path == "/v2/users/@me/animelist":
			if r.URL.Query().Get("offset") == "1" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []UserAnimeItem{
						{
							Node: AnimeNode{
								ID:                41457,
								Title:             "86 Eighty-Six",
								NumEpisodes:       11,
								AlternativeTitles: AltTitles{En: "86 EIGHTY-SIX"},
							},
							ListStatus: ListStatus{Status: StatusPlanToWatch, Score: 0, NumEpisodesWatched: 0},
						},
					},
					"paging": map[string]any{},
				})
				return
			}
			ended := map[string]string{} // MyAnimeList tells only what it is asked for
			for _, f := range strings.Split(r.URL.Query().Get("fields"), ",") {
				ended[f] = map[string]string{"status": AiringFinished, "end_date": "2016-09-19"}[f]
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []UserAnimeItem{
					{
						Node: AnimeNode{
							Airing:            ended["status"],
							EndDate:           ended["end_date"],
							ID:                31240,
							Title:             "Re:Zero kara Hajimeru Isekai Seikatsu",
							NumEpisodes:       25,
							AlternativeTitles: AltTitles{En: "Re:ZERO -Starting Life in Another World-"},
						},
						ListStatus: ListStatus{Status: StatusWatching, Score: 9, NumEpisodesWatched: 12},
					},
				},
				"paging": map[string]any{"next": srv.URL + "/v2/users/@me/animelist?offset=1"},
			})

		case r.Method == http.MethodPut && r.URL.Path == "/v2/anime/31240/my_list_status":
			_ = r.ParseForm()
			lastPutStatus = r.Form.Get("status")
			lastPutScore = r.Form.Get("score")
			lastPutEps = r.Form.Get("num_watched_episodes")
			_ = json.NewEncoder(w).Encode(ListStatus{
				Status:             lastPutStatus,
				Score:              10,
				NumEpisodesWatched: 25,
			})

		case r.Method == http.MethodDelete && r.URL.Path == "/v2/anime/41457/my_list_status":
			deletedID = "41457"
			w.WriteHeader(http.StatusOK)

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Exchange code & verify 0600 token persistence
	tok, err := ExchangeCode(context.Background(), srv.URL+"/oauth", "cid", "", "http://localhost:3001/mal/callback", "good-code", "verif123")
	if err != nil || tok.AccessToken != "access-1" {
		t.Fatalf("ExchangeCode = (%+v, %v)", tok, err)
	}
	if err := SaveToken(tok); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(config.MALSessionPath())
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mal session perm = %v (err=%v), want 0600", st.Mode().Perm(), err)
	}

	// 2. Client auto-refresh on expired token
	expired := Token{
		AccessToken:  "expired-token",
		RefreshToken: "refresh-1",
		ExpiresAt:    time.Now().Unix() - 10,
	}
	client := NewClientWithBases(srv.URL+"/v2", srv.URL+"/oauth", "cid", "", expired, true)
	prof, err := client.GetMe(context.Background())
	if err != nil || prof.Name != "akron_mal" || refreshed.Load() != 1 {
		t.Fatalf("GetMe with refresh = (%+v, err=%v, refreshed=%d)", prof, err, refreshed.Load())
	}

	// 3. Paginated animelist + MatchAgainstCatalog (by MALID AND normalized title fallback!)
	items, err := client.GetUserAnimeList(context.Background(), "", "")
	if err != nil || len(items) != 2 {
		t.Fatalf("GetUserAnimeList = (%d, %v)", len(items), err)
	}
	if ended := items[0].Node.Ended(); ended.Format(time.DateOnly) != "2016-09-19" || !items[1].Node.Ended().IsZero() {
		t.Errorf("ended on %s", ended)
	}
	catEntries := []catalog.Entry{
		{ID: 1, MALID: 31240, Name: "Re-Zero", Path: "Animes/Letra R", Title: "Re:Zero"},
		{ID: 2, MALID: 0, Name: "86 Eighty-Six", Path: "Animes/0-9", Title: "86 Eighty-Six"}, // matched via normalized title fallback!
	}
	matched := MatchAgainstCatalog(items, catEntries)
	if !matched[0].AvailableInAnitsu() || matched[0].AnitsuFolder() != "Animes/Letra R/Re-Zero" {
		t.Fatalf("expected MALID match for Re:Zero, got %+v", matched[0])
	}
	if !matched[1].AvailableInAnitsu() || matched[1].AnitsuFolder() != "Animes/0-9/86 Eighty-Six" {
		t.Fatalf("expected title fallback match for 86 Eighty-Six, got %+v", matched[1])
	}

	idx := BuildIndex(matched)
	if it, ok := idx.Lookup(31240, ""); !ok || FormatInlineBadge(it) != "[ASS 12/25 ★9]" {
		t.Fatalf("unexpected inline badge: ok=%v badge=%q", ok, FormatInlineBadge(it))
	}

	// 4. Update & Delete status
	sc, ep := 10, 25
	updated, err := client.UpdateAnimeStatus(context.Background(), 31240, UpdateInput{
		Status:          StatusCompleted,
		Score:           &sc,
		EpisodesWatched: &ep,
	})
	if err != nil || updated.Status != StatusCompleted || lastPutScore != "10" || lastPutEps != "25" {
		t.Fatalf("UpdateAnimeStatus failed: (%+v, %v)", updated, err)
	}
	if err := client.DeleteAnimeStatus(context.Background(), 41457); err != nil || deletedID != "41457" {
		t.Fatalf("DeleteAnimeStatus failed: err=%v deleted=%q", err, deletedID)
	}
}

func TestMatchAgainstCatalogMultiSeasonAltTitlesAndNoFalsePositives(t *testing.T) {
	catEntries := []catalog.Entry{
		{
			ID: 1, MALID: 31240, Name: "Re-Zero", Path: "Animes/Letra R",
			Title:     "Re:ZERO -Starting Life in Another World-",
			AltTitles: []string{"Re:Zero kara Hajimeru Isekai Seikatsu"},
		},
		{
			ID: 2, MALID: 41457, Name: "86 Eighty-Six", Path: "Animes/0-9",
			Title:     "86 Eighty-Six",
			AltTitles: []string{"86"},
		},
		{
			ID: 3, MALID: 11757, Name: "Sword Art Online", Path: "Animes/Letra S",
			Title: "Sword Art Online",
		},
		{
			ID: 4, MALID: 36475, Name: "Sword Art Online Alternative Gun Gale Online", Path: "Animes/Letra S",
			Title: "Sword Art Online Alternative: Gun Gale Online",
		},
		{
			ID: 5, MALID: 39535, Name: "Mushoku Tensei", Path: "Animes/Letra M",
			Title:     "Mushoku Tensei: Jobless Reincarnation",
			AltTitles: []string{"Mushoku Tensei: Isekai Ittara Honki Dasu"},
		},
		{
			ID: 6, MALID: 37999, Name: "Kaguya-sama wa Kokurasetai", Path: "Animes/Letra K",
			Title:     "Kaguya-sama: Love is War",
			AltTitles: []string{"Kaguya-sama wa Kokurasetai: Tensai-tachi no Renai Zunousen"},
		},
		{
			ID: 7, MALID: 0, Name: "Spy x Family [BD 1080p]", Path: "Animes/Letra S",
			Title: "Spy x Family [BD 1080p]",
		},
		{
			ID: 8, MALID: 0, Name: "Oshi no Ko", Path: "Animes/Letra O",
			Title: "Oshi no Ko",
		},
		{
			ID: 9, MALID: 0, Name: "Kono Subarashii Sekai ni Shukufuku o!", Path: "Animes/Letra K",
			Title: "Kono Subarashii Sekai ni Shukufuku o!",
		},
		{
			ID: 10, MALID: 0, Name: "Sousou no Frieren (Frieren Beyond Journey's End)", Path: "Animes/Em Lançamento",
			Title: "Sousou no Frieren (Frieren Beyond Journey's End)",
		},
		{
			ID: 11, MALID: 40748, Name: "Jujutsu Kaisen", Path: "Animes/Letra J",
			Title: "Jujutsu Kaisen",
		},
		{
			ID: 12, MALID: 14813, Name: "Yahari Ore no Seishun Love Comedy wa Machigatteiru", Path: "Animes/Letra Y",
			Title: "Yahari Ore no Seishun Love Comedy wa Machigatteiru.",
		},
		{
			ID: 13, MALID: 0, Name: "Spice and Wolf", Path: "Animes/Letra S",
			Title: "Spice and Wolf",
		},
		{
			ID: 14, MALID: 0, Name: "Tokyo Ghoul (2014)", Path: "Animes/Letra T",
			Title: "Tokyo Ghoul (2014)",
		},
		{
			ID: 15, MALID: 20583, Name: "Haikyu!!", Path: "Animes/Letra H",
			Title: "Haikyu!!",
		},
		// Entries specifically to verify zero false positives on unrelated MAL titles!
		{ID: 16, MALID: 30307, Name: "Monster Musume no Iru Nichijou", Path: "Animes/Letra M", Title: "Monster Musume"},
		{ID: 17, MALID: 35203, Name: "In Another World With My Smartphone", Path: "Animes/Letra I", Title: "In Another World With My Smartphone"},
		{ID: 18, MALID: 10087, Name: "Fate-Zero", Path: "Animes/Letra F", Title: "Fate/Zero"},
		{ID: 19, MALID: 57181, Name: "Blue Box", Path: "Animes/Letra B", Title: "Blue Box"},
		// Folder with zero Jikan metadata to test leading Re:Zero compound token
		{ID: 20, MALID: 0, Name: "Steins-Gate", Path: "Animes/Letra S", Title: "Steins-Gate"},
	}

	malItems := []UserAnimeItem{
		// Multi-season / sequels / OVAs / movies that MUST match!
		{Node: AnimeNode{ID: 31240, Title: "Re:Zero kara Hajimeru Isekai Seikatsu"}, ListStatus: ListStatus{Status: StatusCompleted}},
		{Node: AnimeNode{ID: 42203, Title: "Re:Zero kara Hajimeru Isekai Seikatsu 2nd Season Part 2"}, ListStatus: ListStatus{Status: StatusWatching}},
		{Node: AnimeNode{ID: 54857, Title: "Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season"}},
		{Node: AnimeNode{ID: 36286, Title: "Re:Zero kara Hajimeru Isekai Seikatsu: Memory Snow"}},
		{Node: AnimeNode{ID: 48569, Title: "86 Part 2", AlternativeTitles: AltTitles{En: "86 Eighty-Six Part 2"}}},
		{Node: AnimeNode{ID: 21881, Title: "Sword Art Online II"}},
		{Node: AnimeNode{ID: 40540, Title: "Sword Art Online: Alicization - War of Underworld 2nd Season"}},
		{Node: AnimeNode{ID: 31765, Title: "Sword Art Online Movie: Ordinal Scale"}},
		{Node: AnimeNode{ID: 51179, Title: "Mushoku Tensei II: Isekai Ittara Honki Dasu"}},
		{Node: AnimeNode{ID: 40591, Title: "Kaguya-sama wa Kokurasetai? Tensai-tachi no Renai Zunousen"}},
		{Node: AnimeNode{ID: 50265, Title: "Spy × Family"}},
		{Node: AnimeNode{ID: 55791, Title: "[Oshi no Ko] 2nd Season"}},
		{Node: AnimeNode{ID: 32937, Title: "Kono Subarashii Sekai ni Shukufuku wo! 2"}},
		{Node: AnimeNode{ID: 52991, Title: "Sousou no Frieren", AlternativeTitles: AltTitles{En: "Frieren: Beyond Journey's End"}}},
		{Node: AnimeNode{ID: 48561, Title: "Jujutsu Kaisen 0 Movie"}},
		{Node: AnimeNode{ID: 39547, Title: "Yahari Ore no Seishun Love Comedy wa Machigatteiru. Kan"}},
		{Node: AnimeNode{ID: 2966, Title: "Spice & Wolf"}},
		{Node: AnimeNode{ID: 22319, Title: "Toukyou Ghoul"}},
		{Node: AnimeNode{ID: 28891, Title: "Haikyuu!! Second Season"}},
		{Node: AnimeNode{ID: 30484, Title: "Steins;Gate 0"}},

		// Unrelated anime that MUST NOT false-match!
		{Node: AnimeNode{ID: 14467, Title: "K"}},
		{Node: AnimeNode{ID: 11111, Title: "Another"}},
		{Node: AnimeNode{ID: 19, Title: "Monster"}},
		{Node: AnimeNode{ID: 34662, Title: "Fate/Apocrypha"}},
		{Node: AnimeNode{ID: 49596, Title: "Blue Lock"}},
	}

	matched := MatchAgainstCatalog(malItems, catEntries)
	wantFolders := []string{
		"Animes/Letra R/Re-Zero",
		"Animes/Letra R/Re-Zero",
		"Animes/Letra R/Re-Zero",
		"Animes/Letra R/Re-Zero",
		"Animes/0-9/86 Eighty-Six",
		"Animes/Letra S/Sword Art Online",
		"Animes/Letra S/Sword Art Online",
		"Animes/Letra S/Sword Art Online",
		"Animes/Letra M/Mushoku Tensei",
		"Animes/Letra K/Kaguya-sama wa Kokurasetai",
		"Animes/Letra S/Spy x Family [BD 1080p]",
		"Animes/Letra O/Oshi no Ko",
		"Animes/Letra K/Kono Subarashii Sekai ni Shukufuku o!",
		"Animes/Em Lançamento/Sousou no Frieren (Frieren Beyond Journey's End)",
		"Animes/Letra J/Jujutsu Kaisen",
		"Animes/Letra Y/Yahari Ore no Seishun Love Comedy wa Machigatteiru",
		"Animes/Letra S/Spice and Wolf",
		"Animes/Letra T/Tokyo Ghoul (2014)",
		"Animes/Letra H/Haikyu!!",
		"Animes/Letra S/Steins-Gate",
		// Negative cases must remain unmatched ("")
		"",
		"",
		"",
		"",
		"",
	}

	for i, want := range wantFolders {
		got := matched[i].AnitsuFolder()
		if got != want {
			t.Errorf("case %d (%q): got folder=%q (kind=%q), want %q",
				i, malItems[i].Node.Title, got, matched[i].MatchKind, want)
		}
	}

	// Verify exact MALID wins over franchise match in BuildIndex.ByFolder!
	idx := BuildIndex(matched)
	if it, ok := idx.Lookup(0, "Animes/Letra R/Re-Zero"); !ok || it.Node.ID != 31240 {
		t.Fatalf("expected BuildIndex ByFolder to prefer exact MALID match (31240), got ok=%v id=%d", ok, it.Node.ID)
	}
}

func TestMatchSequelsSpecialsAndRelations(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())

	catEntries := []catalog.Entry{
		{ID: 1, MALID: 29803, Name: "Overlord", Path: "Animes/Letra O", Title: "Overlord"},
		{ID: 2, MALID: 21, Name: "One Piece", Path: "Animes/Letra O", Title: "One Piece"},
		{ID: 3, MALID: 40748, Name: "Jujutsu Kaisen", Path: "Animes/Letra J", Title: "Jujutsu Kaisen"},
		{ID: 4, MALID: 356, Name: "Fate-stay night", Path: "Animes/Letra F", Title: "Fate/stay night"},
		{ID: 5, MALID: 38000, Name: "Kimetsu no Yaiba", Path: "Animes/Letra K", Title: "Kimetsu no Yaiba"},
		{ID: 6, MALID: 37430, Name: "Tensei shitara Slime Datta Ken", Path: "Animes/Letra T", Title: "Tensei shitara Slime Datta Ken"},
		{ID: 7, MALID: 5081, Name: "Bakemonogatari", Path: "Animes/Letra B", Title: "Bakemonogatari"},
		{ID: 8, MALID: 19, Name: "Monster", Path: "Animes/Letra M", Title: "Monster"},
	}

	// Mock MAL API v2 returning `/anime/{id}?fields=related_anime` (2-hop chain: Owarimonogatari -> Nisemonogatari -> Bakemonogatari).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/anime/11597":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 11597,
				"related_anime": []map[string]any{
					{"node": map[string]any{"id": 5081, "title": "Bakemonogatari"}, "relation_type": "prequel"},
				},
			})
		case "/v2/anime/31181":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 31181,
				"related_anime": []map[string]any{
					{"node": map[string]any{"id": 11597, "title": "Nisemonogatari"}, "relation_type": "prequel"},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 0, "related_anime": []any{}})
		}
	}))
	defer srv.Close()

	items := []UserAnimeItem{
		{Node: AnimeNode{ID: 48895, Title: "Overlord IV"}, ListStatus: ListStatus{Status: StatusWatching}},
		{Node: AnimeNode{ID: 48896, Title: "Overlord Movie 3: Sei Oukoku-hen"}},
		{Node: AnimeNode{ID: 31138, Title: "Overlord Ple Ple Pleiades"}},
		{Node: AnimeNode{ID: 50410, Title: "One Piece Film: Red"}},
		{Node: AnimeNode{ID: 485610, Title: "Gekijouban Jujutsu Kaisen 0"}},
		{Node: AnimeNode{ID: 22297, Title: "Fate/stay night [Unlimited Blade Works]"}},
		{Node: AnimeNode{ID: 47778, Title: "Kimetsu no Yaiba: Yuukaku-hen", AlternativeTitles: AltTitles{En: "Demon Slayer: Kimetsu no Yaiba Entertainment District Arc"}}},
		{Node: AnimeNode{ID: 41487, Title: "Tensura Nikki: Tensei shitara Slime Datta Ken"}},
		{Node: AnimeNode{ID: 11597, Title: "Nisemonogatari"}, ListStatus: ListStatus{Status: StatusPlanToWatch}},
		{Node: AnimeNode{ID: 31181, Title: "Owarimonogatari"}, ListStatus: ListStatus{Status: StatusPlanToWatch}},
		// Single-word prefix safety: "Monster" in catalog MUST NOT match "Monster Musume"!
		{Node: AnimeNode{ID: 30307, Title: "Monster Musume no Iru Nichijou"}},
	}

	pre := MatchAgainstCatalog(items, catEntries)
	// First 8 items must match locally without relation API calls; Monogatari items wait for relation resolution.
	localWants := []string{
		"Animes/Letra O/Overlord",
		"Animes/Letra O/Overlord",
		"Animes/Letra O/Overlord",
		"Animes/Letra O/One Piece",
		"Animes/Letra J/Jujutsu Kaisen",
		"Animes/Letra F/Fate-stay night",
		"Animes/Letra K/Kimetsu no Yaiba",
		"Animes/Letra T/Tensei shitara Slime Datta Ken",
	}
	for i, want := range localWants {
		if got := pre[i].AnitsuFolder(); got != want {
			t.Errorf("local match %d (%q): got %q, want %q", i, items[i].Node.Title, got, want)
		}
	}
	if got := pre[10].AnitsuFolder(); got != "" {
		t.Fatalf("expected zero false match for %q vs Monster, got %q", items[10].Node.Title, got)
	}

	cli := NewClientWithBases(srv.URL+"/v2", srv.URL+"/oauth", "", "", Token{
		AccessToken: "tok",
		ExpiresAt:   time.Now().Add(time.Hour).Unix(),
	}, false)
	rels, changed := ResolveMissingRelations(context.Background(), cli, pre, 20)
	if !changed {
		t.Fatalf("expected ResolveMissingRelations to fetch missing edges")
	}
	post := MatchAgainstCatalogWithRelations(items, catEntries, rels)
	if got := post[8].AnitsuFolder(); got != "Animes/Letra B/Bakemonogatari" {
		t.Errorf("expected Nisemonogatari -> Bakemonogatari via 1-hop relation, got %q", got)
	}
	if got := post[9].AnitsuFolder(); got != "Animes/Letra B/Bakemonogatari" {
		t.Errorf("expected Owarimonogatari -> Bakemonogatari via 2-hop relation, got %q", got)
	}
	if got := post[10].AnitsuFolder(); got != "" {
		t.Errorf("expected Monster Musume to stay unmatched after relation check, got %q", got)
	}
}

// Titles whose last word isn't among markerEnds skip the patterns, so every
// ending they take has to be there.
func TestEveryMarkerIsLookedAt(t *testing.T) {
	for _, end := range []string{"the Final Season", "Final Chapters", "Final Part", "Final Season Part 2", "Final Season part iv", "Final Seasonpart2",
		"2nd Season", "11th cour", "Second Part", "third chapter", "4th Chapters", "Season 2", "cour 02", "Part VIII", "Temporada 3", "Vol. 4", "volume ii",
		"2ª Temporada", "3a temporada", "Dai 2-ki", "dai2ki", "2ki", "2-ki", "II-ki", "iiki", "S3", "s12", "The Movie", "Movie", "Gekijouban", "Eiga", "film", "Movie",
		"OVA", "OAD", "ONA", "Special", "Specials", "SP", "Recap", "Picture Drama", "Mini Anime", "Short", "Shorts", "Omake", "Gaiden", "Side Story", "Spin-off", "Spinoff",
		"After Story", "Another Story", "Prologue", "Epilogue", "Extra Edition", "Director's Cut", "Directors Cut", "Soushuuhen", "Tokubetsu-hen", "tokubetsuhen",
		"Kanketsu-hen", "kanketsuhen", "Zoku-hen", "zokuhen", "Zoku", "Zenpen", "Kouhen", "Kessen", "Brotherhood", "Shippuuden", "Shippuden", "Kan", "Movie 2", "OVA III",
		"viii", "VII", "vi", "IV", "iii", "II", "V", "R2", "Kai", "Gou", "Sotsu", "2", "0"} {
		title := "Mahou no Hanashi " + end
		if !reTrailingDigit.MatchString(title) && !slices.ContainsFunc(reTrailingSuffixes, func(re *regexp.Regexp) bool { return re.MatchString(title) }) {
			t.Errorf("no pattern takes %q", title)
		}
		if got := stripTrailingSeasonMarkers(title); got != "Mahou no Hanashi" {
			t.Errorf("%q gives %q", title, got)
		}
	}
	for _, title := range []string{"Mahou no Hanashi", "Kimi no Na wa.", "Action", "", "Show movie!?"} {
		if endsInMarker(title) {
			t.Errorf("%q goes through the patterns", title)
		}
	}
}
