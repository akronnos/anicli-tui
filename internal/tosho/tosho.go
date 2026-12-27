// Package tosho talks to AnimeTosho NEW (animetosho.net), which mirrors the
// anime torrents posted on Nyaa, TokyoTosho, AniDex, nekoBT and AniTracker.
//
// Searches use the public JSON feed (feed.animetosho.net/json), the API the
// site documents for automated clients; its HTML pages are not scraped. A
// release resolves to a .torrent through the site's download endpoint, so
// AnimeTosho releases download, stream and play through the same BitTorrent
// engine as Nyaa ("tosho:<id>" targets are torrent targets).
//
// Direct-download links (file hosts) are not used: the hosts AnimeTosho lists
// either sit behind JavaScript bot checks or need per-host tokens.
package tosho

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
)

const (
	DefaultSiteURL = "https://animetosho.net"
	DefaultFeedURL = "https://feed.animetosho.net"

	// PageSize is how many releases one JSON feed page holds.
	PageSize = 75
)

// SiteURL and FeedURL are the AnimeTosho endpoints in use; tests point them
// at a local server.
var (
	SiteURL = DefaultSiteURL
	FeedURL = DefaultFeedURL
)

const (
	// The JSON feed took 6–26 s to answer whenever Cloudflare had no copy
	// (measured 2026-12-20), so a 25 s timeout would fail real searches.
	feedTimeout = 60 * time.Second
	// .torrent files come from Cloudflare-cached storage (0.1–1.7 s).
	fileTimeout = 25 * time.Second

	// Repeating a search (paging back, re-sorting, reopening the tab) is
	// answered from memory instead of waiting on the feed again.
	searchCacheTTL = 10 * time.Minute
	searchCacheMax = 64
	knownMax       = 4096

	maxFeedBytes    = 32 << 20
	maxTorrentBytes = 16 << 20
	maxPageBytes    = 4 << 20
)

var defaultClient = &http.Client{}

// SortOption is one ordering of search results.
type SortOption struct {
	ID    string
	Label i18n.Text
}

// SortOptions lists the orderings the TUI cycles through. The feed itself
// orders by date or size; "seeders" re-sorts the page it returned.
var SortOptions = []SortOption{
	{ID: "", Label: "Newest##tosho"},
	{ID: "seeders", Label: "Seeders (page)"},
	{ID: "size-d", Label: "Largest"},
	{ID: "size-a", Label: "Smallest"},
	{ID: "date-a", Label: "Oldest"},
}

// SortLabel returns the display label of a sort ID.
func SortLabel(id string) string {
	id = NormalizeSort(id)
	for _, s := range SortOptions {
		if s.ID == id {
			return i18n.T(s.Label)
		}
	}
	return id
}

// NormalizeSort maps CLI spellings onto a SortOptions ID ("" = newest first).
func NormalizeSort(id string) string {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "", "date", "date-d", "recent", "new", "newest":
		return ""
	case "seeders", "seeds", "seed", "s":
		return "seeders"
	case "size", "size-d", "big", "largest":
		return "size-d"
	case "size-a", "small", "smallest":
		return "size-a"
	case "date-a", "old", "oldest":
		return "date-a"
	}
	return strings.ToLower(strings.TrimSpace(id))
}

func serverOrder(sortID string) string {
	switch sortID {
	case "size-d", "size-a", "date-a":
		return sortID
	}
	return ""
}

// Item is one release from the AnimeTosho feed.
type Item struct {
	ID         int64     `json:"id"`
	Title      string    `json:"title"`
	ViewURL    string    `json:"view_url"`
	TorrentURL string    `json:"torrent_url,omitempty"` // where its .torrent can be fetched
	Magnet     string    `json:"magnet,omitempty"`
	InfoHash   string    `json:"info_hash,omitempty"`
	NZBURL     string    `json:"nzb_url,omitempty"`
	SizeBytes  int64     `json:"size_bytes"`
	NumFiles   int       `json:"num_files"`
	Date       time.Time `json:"date"`
	Seeders    int       `json:"seeders"`
	Leechers   int       `json:"leechers"`
	Downloads  int       `json:"downloads"`
	SeaDex     bool      `json:"seadex"`           // marked a best release on SeaDex
	Origin     string    `json:"origin,omitempty"` // site it was posted on (Nyaa, nekoBT, …)
	OriginURL  string    `json:"origin_url,omitempty"`
	AniDBID    int64     `json:"anidb_aid,omitempty"` // AniDB anime ID, when matched
}

// Source is the torrent source spec of the release ("tosho:<id>").
func (it Item) Source() string {
	return paths.ToshoSource{ID: it.ID}.Canonical()
}

// SearchOptions configures Search.
type SearchOptions struct {
	// Query is the search text; "aid:<n>" (or "anidb:<n>") inside it
	// restricts results to one AniDB anime.
	Query      string
	AniDBID    int64 // overrides an "aid:" token in Query
	Sort       string
	Page       int
	Refresh    bool // skip the in-memory cache
	FeedURL    string
	HTTPClient *http.Client
}

// SearchResult is one page of search results.
type SearchResult struct {
	Query       string `json:"query"`
	AniDBID     int64  `json:"anidb_aid,omitempty"`
	Sort        string `json:"sort,omitempty"`
	Page        int    `json:"page"`
	HasNextPage bool   `json:"has_next_page"`
	Cached      bool   `json:"-"`
	Items       []Item `json:"items"`
}

var reAniDBToken = regexp.MustCompile(`(?i)^(?:aid|anidb):(\d{1,9})$`)

// ParseQuery splits "aid:<n>" / "anidb:<n>" tokens out of a search text.
func ParseQuery(raw string) (text string, aid int64) {
	var words []string
	for _, f := range strings.Fields(raw) {
		if m := reAniDBToken.FindStringSubmatch(f); m != nil {
			if n, err := strconv.ParseInt(m[1], 10, 64); err == nil && n > 0 {
				aid = n
				continue
			}
		}
		words = append(words, f)
	}
	return strings.Join(words, " "), aid
}

// Search queries the AnimeTosho JSON feed. Pages hold PageSize releases;
// HasNextPage is set when the page came back full.
func Search(ctx context.Context, opts SearchOptions) (SearchResult, error) {
	text, aid := ParseQuery(opts.Query)
	if opts.AniDBID > 0 {
		aid = opts.AniDBID
	}
	page := max(1, opts.Page)
	sortID := NormalizeSort(opts.Sort)

	q := url.Values{}
	if text != "" {
		q.Set("q", text)
	}
	if aid > 0 {
		q.Set("aids", strconv.FormatInt(aid, 10))
	}
	if o := serverOrder(sortID); o != "" {
		q.Set("order", o)
	}
	if page > 1 {
		q.Set("page", strconv.Itoa(page))
	}
	reqURL := feedBase(opts.FeedURL) + "/json"
	if enc := q.Encode(); enc != "" {
		reqURL += "?" + enc
	}

	items, cached, err := cachedFeed(ctx, opts.HTTPClient, reqURL, opts.Refresh)
	if err != nil {
		return SearchResult{}, err
	}
	full := len(items) >= PageSize
	items = append([]Item(nil), items...) // never reorder the cached page
	if sortID == "seeders" {
		sort.SliceStable(items, func(i, j int) bool { return items[i].Seeders > items[j].Seeders })
	}
	remember(items)
	return SearchResult{
		Query:       text,
		AniDBID:     aid,
		Sort:        sortID,
		Page:        page,
		HasNextPage: full,
		Cached:      cached,
		Items:       items,
	}, nil
}

func feedBase(raw string) string {
	b := strings.TrimRight(strings.TrimSpace(raw), "/")
	if b == "" {
		b = strings.TrimRight(FeedURL, "/")
	}
	return b
}

func siteBase() string {
	return strings.TrimRight(SiteURL, "/")
}

// ViewURL is the release page on AnimeTosho.
func ViewURL(id int64) string {
	return siteBase() + "/view/" + strconv.FormatInt(id, 10)
}

// DownloadURL is the site's .torrent endpoint for a release. It redirects to
// the copy AnimeTosho stores or, when it keeps none (large batches), to the
// origin site's .torrent.
func DownloadURL(id int64) string {
	return siteBase() + "/download/" + strconv.FormatInt(id, 10) + "/torrent"
}

// TorrentURL returns where a release's .torrent can be fetched: the storage
// URL a search in this process returned (saves the site's redirect hop), or
// DownloadURL, which needs only the ID.
func TorrentURL(id int64) string {
	if k, ok := lookupKnown(id); ok && k.torrentURL != "" {
		return k.torrentURL
	}
	return DownloadURL(id)
}

// --- feed cache -----------------------------------------------------------

type feedEntry struct {
	at    time.Time
	items []Item
}

var (
	feedMu    sync.Mutex
	feedCache = map[string]feedEntry{}
)

func cachedFeed(ctx context.Context, hc *http.Client, reqURL string, refresh bool) ([]Item, bool, error) {
	now := time.Now()
	if !refresh {
		feedMu.Lock()
		e, ok := feedCache[reqURL]
		feedMu.Unlock()
		if ok && now.Sub(e.at) < searchCacheTTL {
			return e.items, true, nil
		}
	}
	items, err := fetchFeed(ctx, hc, reqURL)
	if err != nil {
		return nil, false, err
	}
	feedMu.Lock()
	defer feedMu.Unlock()
	if len(feedCache) >= searchCacheMax {
		oldestKey, oldest := "", now
		for k, e := range feedCache {
			if e.at.Before(oldest) {
				oldestKey, oldest = k, e.at
			}
		}
		delete(feedCache, oldestKey)
	}
	feedCache[reqURL] = feedEntry{at: now, items: items}
	return items, false, nil
}

// ResetCache forgets cached searches and releases (tests).
func ResetCache() {
	feedMu.Lock()
	feedCache = map[string]feedEntry{}
	feedMu.Unlock()
	knownMu.Lock()
	known = map[int64]knownRelease{}
	knownMu.Unlock()
}

func fetchFeed(ctx context.Context, hc *http.Client, reqURL string) ([]Item, error) {
	body, err := get(ctx, hc, reqURL, feedTimeout, maxFeedBytes, "application/json")
	if err != nil {
		return nil, i18n.Errorf("search AnimeTosho: %w", err)
	}
	var raw []rawItem
	if err := json.Unmarshal(body, &raw); err != nil {
		var apiErr struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &apiErr) == nil && (apiErr.Error != "" || apiErr.Message != "") {
			return nil, fmt.Errorf("AnimeTosho: %s", strings.TrimSpace(apiErr.Error+" "+apiErr.Message))
		}
		return nil, i18n.Errorf("invalid answer from AnimeTosho: %w", err)
	}
	items := make([]Item, 0, len(raw))
	for _, r := range raw {
		if r.ID <= 0 {
			continue
		}
		items = append(items, r.item())
	}
	return items, nil
}

// --- releases seen in searches ---------------------------------------------

type knownRelease struct {
	torrentURL string
	magnet     string
	title      string
}

var (
	knownMu sync.Mutex
	known   = map[int64]knownRelease{}
)

func remember(items []Item) {
	knownMu.Lock()
	defer knownMu.Unlock()
	if len(known)+len(items) > knownMax {
		known = map[int64]knownRelease{}
	}
	for _, it := range items {
		known[it.ID] = knownRelease{torrentURL: it.TorrentURL, magnet: it.Magnet, title: it.Title}
	}
}

func lookupKnown(id int64) (knownRelease, bool) {
	knownMu.Lock()
	defer knownMu.Unlock()
	k, ok := known[id]
	return k, ok
}

// --- release resolution ---------------------------------------------------

var (
	reViewLocation = regexp.MustCompile(`/view/(\d{1,12})/?$`)
	reDownloadLink = regexp.MustCompile(`/download/(\d{1,12})/torrent`)
)

// ResolveID turns a legacy AnimeTosho link ("…/view/<slug>.n<nyaa id>",
// from animetosho.org or the old .net format) into an AnimeTosho NEW
// release ID. animetosho.net answers such links with a redirect to
// /view/<id>; a page served directly is read for its .torrent link.
func ResolveID(ctx context.Context, hc *http.Client, link string) (int64, error) {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil || !strings.HasPrefix(u.EscapedPath(), "/view/") {
		return 0, i18n.Errorf("invalid AnimeTosho link: %q", link)
	}
	target := siteBase() + u.EscapedPath()

	ctx, cancel := context.WithTimeout(ctx, fileTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	base := hc
	if base == nil {
		base = defaultClient
	}
	noFollow := *base
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noFollow.Do(req)
	if err != nil {
		return 0, i18n.Errorf("resolve AnimeTosho link: %w", err)
	}
	defer resp.Body.Close()

	if loc := resp.Header.Get("Location"); resp.StatusCode >= 300 && resp.StatusCode < 400 && loc != "" {
		if lu, perr := url.Parse(loc); perr == nil {
			if m := reViewLocation.FindStringSubmatch(lu.Path); m != nil {
				return strconv.ParseInt(m[1], 10, 64)
			}
		}
		return 0, i18n.Errorf("AnimeTosho redirected %s to %s (it isn't a release)", link, loc)
	}
	if resp.StatusCode != http.StatusOK {
		return 0, i18n.Errorf("AnimeTosho returned HTTP %d for %s", resp.StatusCode, link)
	}
	page, err := io.ReadAll(io.LimitReader(resp.Body, maxPageBytes))
	if err != nil {
		return 0, err
	}
	if m := reDownloadLink.FindSubmatch(page); m != nil {
		return strconv.ParseInt(string(m[1]), 10, 64)
	}
	return 0, i18n.Errorf("release not found on AnimeTosho: %s", link)
}

// FetchTorrent downloads a release's .torrent and returns it with the URL it
// came from.
func FetchTorrent(ctx context.Context, hc *http.Client, id int64) ([]byte, string, error) {
	u := TorrentURL(id)
	body, err := get(ctx, hc, u, fileTimeout, maxTorrentBytes, "")
	if err != nil && u != DownloadURL(id) && ctx.Err() == nil {
		// A stored copy can move; the site's endpoint knows where it is now.
		u = DownloadURL(id)
		body, err = get(ctx, hc, u, fileTimeout, maxTorrentBytes, "")
	}
	if err != nil {
		return nil, u, err
	}
	return body, u, nil
}

// Magnet returns a release's magnet link and title: from a search in this
// process when possible, otherwise from the feed's release details (slow).
func Magnet(ctx context.Context, hc *http.Client, id int64) (magnet, title string, err error) {
	if k, ok := lookupKnown(id); ok && k.magnet != "" {
		return k.magnet, k.title, nil
	}
	d, err := FetchDetails(ctx, hc, id)
	if err != nil {
		return "", "", err
	}
	if d.Magnet == "" {
		return "", d.Title, i18n.Error("the release has no magnet on AnimeTosho")
	}
	return d.Magnet, d.Title, nil
}

// DetailFile is one file of a release, as AnimeTosho lists it.
type DetailFile struct {
	Path string `json:"path"` // relative to the torrent's top folder
	Size int64  `json:"size"`
}

// Details is the feed's per-release record.
type Details struct {
	Item
	TorrentName string       `json:"torrent_name,omitempty"`
	Files       []DetailFile `json:"files"`
}

// FetchDetails reads a release's record from the JSON feed
// (json?show=torrent&id=…). It is slow (6–17 s measured), so transfers
// read the .torrent instead and use this only as a fallback.
func FetchDetails(ctx context.Context, hc *http.Client, id int64) (Details, error) {
	reqURL := feedBase("") + "/json?show=torrent&id=" + strconv.FormatInt(id, 10)
	body, err := get(ctx, hc, reqURL, feedTimeout, maxFeedBytes, "application/json")
	if err != nil {
		return Details{}, i18n.Errorf("details of AnimeTosho release %d: %w", id, err)
	}
	var raw struct {
		rawItem
		Files []struct {
			Filename optString `json:"filename"`
			Name     optString `json:"name"`
			Size     flexInt   `json:"size"`
		} `json:"files"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return Details{}, i18n.Errorf("invalid answer from AnimeTosho: %w", err)
	}
	if raw.ID <= 0 {
		return Details{}, i18n.Errorf("AnimeTosho release %d not found", id)
	}
	d := Details{Item: raw.item(), TorrentName: string(raw.TorrentName)}
	for _, f := range raw.Files {
		p := string(f.Filename)
		if p == "" {
			p = string(f.Name)
		}
		d.Files = append(d.Files, DetailFile{Path: p, Size: int64(f.Size)})
	}
	remember([]Item{d.Item})
	return d, nil
}

// --- HTTP -----------------------------------------------------------------

// HTTPError is an answer that isn't what was asked for.
type HTTPError struct {
	Code int
	URL  string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("HTTP %d (%s)", e.Code, e.URL) }

// get fetches reqURL with Go's default User-Agent: no client or user
// details go to AnimeTosho.
func get(ctx context.Context, hc *http.Client, reqURL string, timeout time.Duration, limit int64, accept string) ([]byte, error) {
	if hc == nil {
		hc = defaultClient
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, &HTTPError{Code: resp.StatusCode, URL: reqURL}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, i18n.Errorf("answer larger than %d MiB (%s)", limit>>20, reqURL)
	}
	return body, nil
}

// --- feed JSON --------------------------------------------------------------

type rawItem struct {
	ID           flexInt   `json:"id"`
	Title        optString `json:"title"`
	Link         optString `json:"link"`
	Timestamp    flexInt   `json:"timestamp"`
	TorrentURL   optString `json:"torrent_url"`
	TorrentName  optString `json:"torrent_name"`
	InfoHash     optString `json:"info_hash"`
	MagnetURI    optString `json:"magnet_uri"`
	NZBURL       optString `json:"nzb_url"`
	Seeders      flexInt   `json:"seeders"`
	Leechers     flexInt   `json:"leechers"`
	Downloads    flexInt   `json:"torrent_downloaded_count"`
	TotalSize    flexInt   `json:"total_size"`
	NumFiles     flexInt   `json:"num_files"`
	IsSeaDex     bool      `json:"is_seadex"`
	ArticleTitle optString `json:"article_title"`
	ArticleURL   optString `json:"article_url"`
	NyaaID       flexInt   `json:"nyaa_id"`
	NyaaSubdom   optString `json:"nyaa_subdom"`
	AniDexID     flexInt   `json:"anidex_id"`
	ToshoID      flexInt   `json:"tosho_id"`
	NekoBTID     flexInt   `json:"nekobt_id"`
	AniDBAID     flexInt   `json:"anidb_aid"`
}

func (r rawItem) item() Item {
	it := Item{
		ID:         int64(r.ID),
		Title:      strings.TrimSpace(string(r.Title)),
		ViewURL:    strings.TrimSpace(string(r.Link)),
		TorrentURL: strings.TrimSpace(string(r.TorrentURL)),
		Magnet:     strings.TrimSpace(string(r.MagnetURI)),
		InfoHash:   strings.ToLower(strings.TrimSpace(string(r.InfoHash))),
		NZBURL:     strings.TrimSpace(string(r.NZBURL)),
		SizeBytes:  max(0, int64(r.TotalSize)),
		NumFiles:   max(0, int(r.NumFiles)),
		Seeders:    max(0, int(r.Seeders)),
		Leechers:   max(0, int(r.Leechers)),
		Downloads:  max(0, int(r.Downloads)),
		SeaDex:     r.IsSeaDex,
		OriginURL:  strings.TrimSpace(string(r.ArticleURL)),
		AniDBID:    max(0, int64(r.AniDBAID)),
	}
	if it.Title == "" {
		it.Title = strings.TrimSpace(string(r.TorrentName))
	}
	if it.ViewURL == "" {
		it.ViewURL = ViewURL(it.ID)
	}
	if ts := int64(r.Timestamp); ts > 0 {
		it.Date = time.Unix(ts, 0).UTC()
	}
	it.Origin = originName(string(r.ArticleTitle), string(r.NyaaSubdom), r)
	return it
}

func originName(article, nyaaSubdom string, r rawItem) string {
	switch strings.ToLower(strings.TrimSpace(article)) {
	case "nyaa":
		return "Nyaa"
	case "sukebei":
		return "Sukebei"
	case "nbt", "nekobt":
		return "nekoBT"
	case "tt", "tokyotosho":
		return "TokyoTosho"
	case "anidex", "ad":
		return "AniDex"
	case "at", "anitracker":
		return "AniTracker"
	case "":
	default:
		return strings.TrimSpace(article)
	}
	switch {
	case r.NyaaID > 0 && strings.EqualFold(nyaaSubdom, "sukebei"):
		return "Sukebei"
	case r.NyaaID > 0:
		return "Nyaa"
	case r.NekoBTID > 0:
		return "nekoBT"
	case r.ToshoID > 0:
		return "TokyoTosho"
	case r.AniDexID > 0:
		return "AniDex"
	}
	return ""
}

// flexInt decodes a JSON number, numeric string or null (as 0).
type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		*f = flexInt(n)
		return nil
	}
	if x, err := strconv.ParseFloat(s, 64); err == nil {
		*f = flexInt(int64(x))
		return nil
	}
	*f = 0 // unexpected text: treat as unknown rather than failing the page
	return nil
}

// optString decodes a JSON string, or null/other values as "" / their text.
type optString string

func (o *optString) UnmarshalJSON(b []byte) error {
	t := strings.TrimSpace(string(b))
	if t == "null" || t == "" {
		*o = ""
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*o = optString(s)
		return nil
	}
	*o = optString(t)
	return nil
}
