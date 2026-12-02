package mal

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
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
								ID:                20,
								Title:             "Naruto",
								NumEpisodes:       220,
								AlternativeTitles: AltTitles{En: "Naruto"},
							},
							ListStatus: ListStatus{Status: StatusPlanToWatch, Score: 0, NumEpisodesWatched: 0},
						},
					},
					"paging": map[string]any{},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []UserAnimeItem{
					{
						Node: AnimeNode{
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

		case r.Method == http.MethodDelete && r.URL.Path == "/v2/anime/20/my_list_status":
			deletedID = "20"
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
	catEntries := []catalog.Entry{
		{ID: 1, MALID: 31240, Name: "Re-Zero", Path: "Animes/Letra R", Title: "Re:Zero"},
		{ID: 2, MALID: 0, Name: "Naruto", Path: "Animes/Letra N", Title: "Naruto"}, // matched via normalized title fallback!
	}
	matched := MatchAgainstCatalog(items, catEntries)
	if !matched[0].AvailableInAnitsu() || matched[0].AnitsuFolder() != "Animes/Letra R/Re-Zero" {
		t.Fatalf("expected MALID match for Re:Zero, got %+v", matched[0])
	}
	if !matched[1].AvailableInAnitsu() || matched[1].AnitsuFolder() != "Animes/Letra N/Naruto" {
		t.Fatalf("expected title fallback match for Naruto, got %+v", matched[1])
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
	if err := client.DeleteAnimeStatus(context.Background(), 20); err != nil || deletedID != "20" {
		t.Fatalf("DeleteAnimeStatus failed: err=%v deleted=%q", err, deletedID)
	}
}
