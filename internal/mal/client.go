package mal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/catalog"
)

const (
	StatusAll         = ""
	StatusWatching    = "watching"
	StatusCompleted   = "completed"
	StatusOnHold      = "on_hold"
	StatusDropped     = "dropped"
	StatusPlanToWatch = "plan_to_watch"
)

var AllStatuses = []string{
	StatusAll,
	StatusWatching,
	StatusPlanToWatch,
	StatusCompleted,
	StatusOnHold,
	StatusDropped,
}

var EditableStatuses = []string{
	StatusWatching,
	StatusPlanToWatch,
	StatusCompleted,
	StatusOnHold,
	StatusDropped,
}

func StatusLabelPT(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case StatusWatching:
		return "Assistindo"
	case StatusCompleted:
		return "Completo"
	case StatusPlanToWatch:
		return "Planejo Ver"
	case StatusOnHold:
		return "Em Pausa"
	case StatusDropped:
		return "Dropado"
	default:
		return "Todos"
	}
}

func StatusShortTag(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case StatusWatching:
		return "ASS"
	case StatusCompleted:
		return "OK"
	case StatusPlanToWatch:
		return "PTW"
	case StatusOnHold:
		return "PAU"
	case StatusDropped:
		return "DRP"
	default:
		return "MAL"
	}
}

// ParseStatus accepts English MAL codes or friendly aliases (ptw, watching,
// assistindo, completo, etc.).
func ParseStatus(in string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(in)) {
	case "", "all", "todos":
		return StatusAll, nil
	case "watching", "watch", "w", "assistindo":
		return StatusWatching, nil
	case "completed", "complete", "done", "c", "ok", "completo", "completos":
		return StatusCompleted, nil
	case "plan_to_watch", "ptw", "p", "planejo", "planejover", "plan":
		return StatusPlanToWatch, nil
	case "on_hold", "onhold", "hold", "h", "pausa", "empausa":
		return StatusOnHold, nil
	case "dropped", "drop", "d", "dropado", "dropados":
		return StatusDropped, nil
	default:
		return "", fmt.Errorf("status MAL inválido %q (use: watching, plan_to_watch, completed, on_hold, dropped)", in)
	}
}

type AnimeStats struct {
	NumItemsWatching    int     `json:"num_items_watching"`
	NumItemsCompleted   int     `json:"num_items_completed"`
	NumItemsOnHold      int     `json:"num_items_on_hold"`
	NumItemsDropped     int     `json:"num_items_dropped"`
	NumItemsPlanToWatch int     `json:"num_items_plan_to_watch"`
	NumItems            int     `json:"num_items"`
	NumEpisodes         int     `json:"num_episodes"`
	MeanScore           float64 `json:"mean_score"`
}

type UserProfile struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	Statistics AnimeStats `json:"anime_statistics"`
}

type AltTitles struct {
	Synonyms []string `json:"synonyms"`
	En       string   `json:"en"`
	Ja       string   `json:"ja"`
}

type StartSeason struct {
	Year   int    `json:"year"`
	Season string `json:"season"`
}

type ListStatus struct {
	Status             string `json:"status"`
	Score              int    `json:"score"`
	NumEpisodesWatched int    `json:"num_episodes_watched"`
	IsRewatching       bool   `json:"is_rewatching"`
	TimesRewatched     int    `json:"num_times_rewatched,omitempty"`
	UpdatedAt          string `json:"updated_at"`
}

// Picture is MAL's poster artwork. main_picture is a default field of every
// anime node, so list requests return it without asking.
type Picture struct {
	Medium string `json:"medium,omitempty"`
	Large  string `json:"large,omitempty"`
}

// URL prefers the medium size: plenty for terminal covers and ~4× smaller.
func (p Picture) URL() string {
	if p.Medium != "" {
		return p.Medium
	}
	return p.Large
}

// LargeURL prefers the large size, for covers drawn as real images.
func (p Picture) LargeURL() string {
	if p.Large != "" {
		return p.Large
	}
	return p.Medium
}

type AnimeNode struct {
	ID                int64       `json:"id"`
	Title             string      `json:"title"`
	MainPicture       Picture     `json:"main_picture,omitzero"`
	NumEpisodes       int         `json:"num_episodes"`
	Mean              float64     `json:"mean"`
	MediaType         string      `json:"media_type"`
	StartSeason       StartSeason `json:"start_season"`
	AlternativeTitles AltTitles   `json:"alternative_titles"`
	EpisodeSeconds    int         `json:"average_episode_duration,omitempty"`
	Airing            string      `json:"status,omitempty"`   // see AiringFinished
	EndDate           string      `json:"end_date,omitempty"` // "2026-09-28", "2026-09" or "2026"
	Genres            []Tag       `json:"genres,omitempty"`
	Studios           []Tag       `json:"studios,omitempty"`
}

// AiringFinished is the Airing of an anime whose last episode came out.
const AiringFinished = "finished_airing"

// Ended is when its last episode came out, or the first day that it may have
// been. It is zero for what goes on, or has no date.
func (n AnimeNode) Ended() time.Time {
	if n.Airing != AiringFinished {
		return time.Time{}
	}
	for _, layout := range []string{time.DateOnly, "2006-01", "2006"} {
		if t, err := time.Parse(layout, n.EndDate); err == nil {
			return t
		}
	}
	return time.Time{}
}

// Tag is a genre or a studio.
type Tag struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type UserAnimeItem struct {
	Node       AnimeNode  `json:"node"`
	ListStatus ListStatus `json:"list_status"`
}

type UpdateInput struct {
	Status          string // optional if empty
	Score           *int   // 0..10
	EpisodesWatched *int
}

// MatchedAnime pairs a user's MAL list item with its matched Anitsu catalog
// entry (if available on Anitsu Cloud).
type MatchedAnime struct {
	Item        UserAnimeItem
	AnitsuEntry *catalog.Entry
	MatchKind   string `json:"match_kind,omitempty"`
}

func (m MatchedAnime) AvailableInAnitsu() bool {
	return m.AnitsuEntry != nil
}

func (m MatchedAnime) IsFranchiseMatch() bool {
	return m.AnitsuEntry != nil && m.MatchKind == MatchFranchise
}

func (m MatchedAnime) AnitsuFolder() string {
	if m.AnitsuEntry == nil {
		return ""
	}
	return m.AnitsuEntry.Folder()
}

// Index provides O(1) lookup of a user's MAL status by MAL ID or Anitsu folder
// path so Catálogo and Buscar can render inline MAL badges effortlessly.
type Index struct {
	ByMALID  map[int64]UserAnimeItem
	ByFolder map[string]UserAnimeItem
}

func matchKindRank(kind string) int {
	switch kind {
	case MatchMALID:
		return 3
	case MatchTitle:
		return 2
	case MatchFranchise:
		return 1
	default:
		return 0
	}
}

func statusRank(status string) int {
	switch status {
	case StatusWatching:
		return 5
	case StatusPlanToWatch:
		return 4
	case StatusOnHold:
		return 3
	case StatusCompleted:
		return 2
	case StatusDropped:
		return 1
	default:
		return 0
	}
}

func BuildIndex(matched []MatchedAnime) Index {
	idx := Index{
		ByMALID:  make(map[int64]UserAnimeItem, len(matched)),
		ByFolder: make(map[string]UserAnimeItem, len(matched)),
	}
	folderScore := make(map[string]int, len(matched))
	for _, m := range matched {
		idx.ByMALID[m.Item.Node.ID] = m.Item
		if m.AnitsuEntry != nil {
			key := strings.ToLower(strings.Trim(m.AnitsuEntry.Folder(), "/"))
			sc := matchKindRank(m.MatchKind)*10 + statusRank(m.Item.ListStatus.Status)
			if prev, exists := folderScore[key]; !exists || sc > prev {
				folderScore[key] = sc
				idx.ByFolder[key] = m.Item
			}
		}
	}
	return idx
}

func (idx Index) Lookup(malID int64, folderPath string) (UserAnimeItem, bool) {
	if malID > 0 {
		if it, ok := idx.ByMALID[malID]; ok {
			return it, true
		}
	}
	if folderPath != "" {
		key := strings.ToLower(strings.Trim(folderPath, "/"))
		if it, ok := idx.ByFolder[key]; ok {
			return it, true
		}
	}
	return UserAnimeItem{}, false
}

// FormatInlineBadge renders a compact status badge for Catálogo/Buscar rows,
// e.g. "[PTW]", "[ASS 5/12 ★9]", "[OK ★8]".
func FormatInlineBadge(it UserAnimeItem) string {
	tag := StatusShortTag(it.ListStatus.Status)
	var extra []string
	if it.ListStatus.Status == StatusWatching || it.ListStatus.Status == StatusOnHold {
		if it.Node.NumEpisodes > 0 {
			extra = append(extra, fmt.Sprintf("%d/%d", it.ListStatus.NumEpisodesWatched, it.Node.NumEpisodes))
		} else if it.ListStatus.NumEpisodesWatched > 0 {
			extra = append(extra, fmt.Sprintf("%dep", it.ListStatus.NumEpisodesWatched))
		}
	}
	if it.ListStatus.Score > 0 {
		extra = append(extra, fmt.Sprintf("★%d", it.ListStatus.Score))
	}
	if len(extra) == 0 {
		return "[" + tag + "]"
	}
	return "[" + tag + " " + strings.Join(extra, " ") + "]"
}

// Client is a concurrency-safe MyAnimeList API v2 client with automatic token refresh.
type Client struct {
	apiBase      string
	oauthBase    string
	clientID     string
	clientSecret string
	persist      bool
	http         *http.Client

	mu    sync.Mutex
	token Token
}

func NewClient(clientID, clientSecret string, tok Token, persist bool) *Client {
	return NewClientWithBases(DefaultAPIBase, DefaultOAuthBase, clientID, clientSecret, tok, persist)
}

func NewClientWithBases(apiBase, oauthBase, clientID, clientSecret string, tok Token, persist bool) *Client {
	if apiBase == "" {
		apiBase = DefaultAPIBase
	}
	if oauthBase == "" {
		oauthBase = DefaultOAuthBase
	}
	return &Client{
		apiBase:      strings.TrimRight(apiBase, "/"),
		oauthBase:    strings.TrimRight(oauthBase, "/"),
		clientID:     strings.TrimSpace(clientID),
		clientSecret: strings.TrimSpace(clientSecret),
		persist:      persist,
		http:         &http.Client{Timeout: 30 * time.Second},
		token:        tok,
	}
}

func (c *Client) CurrentToken() Token {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token
}

func (c *Client) ensureAccessToken(ctx context.Context, forceRefresh bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if !forceRefresh && !c.token.NeedsRefresh(time.Now().Unix()) {
		return c.token.AccessToken, nil
	}
	if c.token.RefreshToken == "" || c.clientID == "" {
		if !forceRefresh && c.token.AccessToken != "" {
			return c.token.AccessToken, nil
		}
		return "", errors.New("token MAL expirado; execute `anicli mal login` novamente")
	}
	refreshed, err := RefreshToken(ctx, c.oauthBase, c.clientID, c.clientSecret, c.token)
	if err != nil {
		return "", err
	}
	c.token = refreshed
	if c.persist {
		_ = SaveToken(refreshed)
	}
	return refreshed.AccessToken, nil
}

func (c *Client) doRequest(ctx context.Context, method, fullURL, formBody string) ([]byte, error) {
	access, err := c.ensureAccessToken(ctx, false)
	if err != nil {
		return nil, err
	}

	for attempt := 0; attempt < 2; attempt++ {
		var bodyReader io.Reader
		if formBody != "" {
			bodyReader = strings.NewReader(formBody)
		}
		req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+access)
		req.Header.Set("User-Agent", "AniCLI/1.0")
		if formBody != "" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("requisição MAL falhou: %w", err)
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			if newAccess, rerr := c.ensureAccessToken(ctx, true); rerr == nil {
				access = newAccess
				continue
			}
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			var errObj struct {
				Error   string `json:"error"`
				Message string `json:"message"`
			}
			_ = json.Unmarshal(raw, &errObj)
			msg := errObj.Message
			if msg == "" {
				msg = errObj.Error
			}
			if msg == "" {
				msg = strings.TrimSpace(string(raw))
			}
			if len(msg) > 200 {
				msg = msg[:200]
			}
			return nil, fmt.Errorf("MAL HTTP %d: %s", resp.StatusCode, msg)
		}
		return raw, nil
	}
	return nil, errors.New("sessão MAL expirada")
}

func (c *Client) GetMe(ctx context.Context) (UserProfile, error) {
	raw, err := c.doRequest(ctx, http.MethodGet, c.apiBase+"/users/@me?fields=anime_statistics", "")
	if err != nil {
		return UserProfile{}, err
	}
	var prof UserProfile
	if err := json.Unmarshal(raw, &prof); err != nil {
		return UserProfile{}, fmt.Errorf("decodificar perfil MAL: %w", err)
	}
	return prof, nil
}

// GetUserAnimeList fetches all pages of the authenticated user's anime list
// (filtered by status if non-empty).
func (c *Client) GetUserAnimeList(ctx context.Context, statusFilter, sortBy string) ([]UserAnimeItem, error) {
	q := url.Values{}
	q.Set("fields", "list_status{num_times_rewatched},num_episodes,mean,start_season,alternative_titles,media_type,average_episode_duration,genres,studios,status,end_date")
	q.Set("limit", "500")
	q.Set("nsfw", "true")
	if strings.TrimSpace(statusFilter) != "" {
		q.Set("status", strings.TrimSpace(statusFilter))
	}
	if strings.TrimSpace(sortBy) != "" {
		q.Set("sort", strings.TrimSpace(sortBy))
	} else {
		q.Set("sort", "list_updated_at")
	}

	nextURL := c.apiBase + "/users/@me/animelist?" + q.Encode()
	var all []UserAnimeItem

	for page := 0; page < 20 && nextURL != ""; page++ {
		raw, err := c.doRequest(ctx, http.MethodGet, nextURL, "")
		if err != nil {
			return nil, err
		}
		var resp struct {
			Data   []UserAnimeItem `json:"data"`
			Paging struct {
				Next string `json:"next"`
			} `json:"paging"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, fmt.Errorf("decodificar lista MAL: %w", err)
		}
		all = append(all, resp.Data...)
		nextURL = resp.Paging.Next
	}
	return all, nil
}

func (c *Client) UpdateAnimeStatus(ctx context.Context, malID int64, input UpdateInput) (ListStatus, error) {
	if malID <= 0 {
		return ListStatus{}, errors.New("MAL ID inválido")
	}
	form := url.Values{}
	if strings.TrimSpace(input.Status) != "" {
		form.Set("status", strings.TrimSpace(input.Status))
	}
	if input.Score != nil {
		sc := *input.Score
		if sc < 0 {
			sc = 0
		}
		if sc > 10 {
			sc = 10
		}
		form.Set("score", strconv.Itoa(sc))
	}
	if input.EpisodesWatched != nil {
		ep := *input.EpisodesWatched
		if ep < 0 {
			ep = 0
		}
		form.Set("num_watched_episodes", strconv.Itoa(ep))
	}
	if len(form) == 0 {
		return ListStatus{}, errors.New("nenhum campo informado para atualizar no MAL")
	}

	endpoint := fmt.Sprintf("%s/anime/%d/my_list_status", c.apiBase, malID)
	raw, err := c.doRequest(ctx, http.MethodPut, endpoint, form.Encode())
	if err != nil {
		return ListStatus{}, err
	}
	var st ListStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return ListStatus{}, fmt.Errorf("decodificar resposta MAL update: %w", err)
	}
	return st, nil
}

func (c *Client) DeleteAnimeStatus(ctx context.Context, malID int64) error {
	if malID <= 0 {
		return errors.New("MAL ID inválido")
	}
	endpoint := fmt.Sprintf("%s/anime/%d/my_list_status", c.apiBase, malID)
	_, err := c.doRequest(ctx, http.MethodDelete, endpoint, "")
	return err
}
