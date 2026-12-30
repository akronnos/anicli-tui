package nyaa

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base32"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/anacrolix/torrent/metainfo"
	"golang.org/x/net/html"

	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/once"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/tosho"
)

const defaultHTTPTimeout = 25 * time.Second

type CategoryOption struct {
	ID    string
	Label i18n.Text
}

type FilterOption struct {
	ID    string
	Label i18n.Text
}

type SortOption struct {
	ID    string
	Label i18n.Text
}

var (
	CategoryOptions = []CategoryOption{
		{ID: "1_0", Label: "Anime (All)"},
		{ID: "1_2", Label: "Anime - English"},
		{ID: "1_3", Label: "Anime - Non-English"},
		{ID: "1_4", Label: "Anime - Raw"},
		{ID: "2_0", Label: "Audio / OST (All)"},
		{ID: "2_1", Label: "Lossless Audio"},
		{ID: "0_0", Label: "All Categories"},
	}

	FilterOptions = []FilterOption{
		{ID: "0", Label: "All##nyaa filter"},
		{ID: "1", Label: "No remakes"},
		{ID: "2", Label: "Trusted"},
	}

	SortOptions = []SortOption{
		{ID: "seeders", Label: "Seeders"},
		{ID: "id", Label: "Date"},
		{ID: "size", Label: "Size"},
		{ID: "downloads", Label: "Downloads"},
	}
)

type SearchOptions struct {
	Query      string
	BaseURL    string
	Category   string
	Filter     string
	Sort       string
	Order      string
	Page       int
	HTTPClient *http.Client
}

type TorrentItem struct {
	ID         string    `json:"id"`
	Title      string    `json:"title"`
	ViewURL    string    `json:"view_url"`
	TorrentURL string    `json:"torrent_url"`
	Magnet     string    `json:"magnet"`
	InfoHash   string    `json:"info_hash"`
	Category   string    `json:"category"`
	CategoryID string    `json:"category_id"`
	SizeText   string    `json:"size_text"`
	SizeBytes  int64     `json:"size_bytes"`
	Date       time.Time `json:"date"`
	DateText   string    `json:"date_text"`
	Seeders    int       `json:"seeders"`
	Leechers   int       `json:"leechers"`
	Downloads  int       `json:"downloads"`
	Trusted    bool      `json:"trusted"`
	Remake     bool      `json:"remake"`
	Comments   int       `json:"comments"`
}

// Target is how anicli names the release.
func (it TorrentItem) Target() string {
	src := cmp.Or(strings.TrimSpace(it.ViewURL), strings.TrimSpace(it.Magnet), strings.TrimSpace(it.TorrentURL), strings.TrimSpace(it.InfoHash))
	return paths.FormatNyaaTarget(src, "")
}

type SearchResult struct {
	Query       string        `json:"query"`
	Page        int           `json:"page"`
	HasNextPage bool          `json:"has_next_page"`
	Items       []TorrentItem `json:"items"`
}

type FileEntry struct {
	Index       int    `json:"index"`
	Path        string `json:"path"`         // includes torrent root folder when multi-file
	DisplayPath string `json:"display_path"` // inner path relative to torrent root
	Size        int64  `json:"size"`
}

type TorrentMeta struct {
	InfoHash    string      `json:"info_hash"`
	Title       string      `json:"title"`
	Source      string      `json:"source"`
	Magnet      string      `json:"magnet"`
	TorrentURL  string      `json:"torrent_url,omitempty"`
	TotalSize   int64       `json:"total_size"`
	IsMultiFile bool        `json:"is_multi_file"`
	TorrentData []byte      `json:"-"`
	Files       []FileEntry `json:"files"`
}

type SourceKind int

const (
	SourceNyaaID SourceKind = iota
	SourceTorrentURL
	SourceTorrentFile
	SourceMagnet
	SourceTosho // AnimeTosho release ("tosho:<id>", animetosho.net links)
)

type SourceSpec struct {
	Kind       SourceKind
	ID         string
	ViewURL    string
	TorrentURL string
	LocalFile  string
	Magnet     string
	InfoHash   string
	ToshoID    int64 // SourceTosho: release ID (0 = legacy link in ViewURL, resolved on fetch)
}

var (
	reViewID       = regexp.MustCompile(`(?i)/view/(\d+)`)
	reDownloadID   = regexp.MustCompile(`(?i)/download/(\d+)\.torrent`)
	reNumericID    = regexp.MustCompile(`^\d{4,12}$`)
	reHexInfoHash  = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	reB32InfoHash  = regexp.MustCompile(`^[A-Z2-7]{32}$`)
	reDigitsRegexp = regexp.MustCompile(`\d+`)
)

func CategoryLabel(id string) string {
	for _, c := range CategoryOptions {
		if c.ID == id {
			return i18n.T(c.Label)
		}
	}
	return id
}

func FilterLabel(id string) string {
	for _, f := range FilterOptions {
		if f.ID == id {
			return i18n.T(f.Label)
		}
	}
	return id
}

func SortLabel(id string) string {
	for _, s := range SortOptions {
		if s.ID == id {
			return i18n.T(s.Label)
		}
	}
	return id
}

func normalizeBaseURL(raw string) string {
	u := strings.TrimRight(strings.TrimSpace(raw), "/")
	if u == "" {
		u = config.DefaultNyaaURL
	}
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		u = "https://" + u
	}
	return u
}

func Search(ctx context.Context, opts SearchOptions) (SearchResult, error) {
	base := normalizeBaseURL(opts.BaseURL)
	cat := strings.TrimSpace(opts.Category)
	if cat == "" {
		cat = "1_0"
	}
	flt := strings.TrimSpace(opts.Filter)
	if flt == "" {
		flt = "0"
	}
	srt := strings.TrimSpace(opts.Sort)
	if srt == "" {
		srt = "seeders"
	}
	ord := strings.TrimSpace(opts.Order)
	if ord == "" {
		ord = "desc"
	}
	page := opts.Page
	if page < 1 {
		page = 1
	}

	u, err := url.Parse(base + "/")
	if err != nil {
		return SearchResult{}, i18n.Errorf("invalid Nyaa base URL: %w", err)
	}
	q := u.Query()
	q.Set("f", flt)
	q.Set("c", cat)
	q.Set("s", srt)
	q.Set("o", ord)
	if strings.TrimSpace(opts.Query) != "" {
		q.Set("q", strings.TrimSpace(opts.Query))
	}
	if page > 1 {
		q.Set("p", strconv.Itoa(page))
	}
	u.RawQuery = q.Encode()

	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: defaultHTTPTimeout}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return SearchResult{}, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; aniCLI-TUI/2.0)")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")

	resp, err := hc.Do(req)
	if err != nil {
		return SearchResult{}, i18n.Errorf("search Nyaa (%s): %w", base, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return SearchResult{}, i18n.Errorf("Nyaa returned %w", &tosho.HTTPError{Code: resp.StatusCode, URL: u.String()})
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return SearchResult{}, i18n.Errorf("read Nyaa's answer: %w", err)
	}

	items, hasNext, err := ParseSearchHTML(body, base)
	if err != nil {
		return SearchResult{}, err
	}
	return SearchResult{
		Query:       strings.TrimSpace(opts.Query),
		Page:        page,
		HasNextPage: hasNext,
		Items:       items,
	}, nil
}

// ParseSearchHTML parses a Nyaa search results HTML page into structured items.
func ParseSearchHTML(htmlBytes []byte, baseURL string) ([]TorrentItem, bool, error) {
	doc, err := html.Parse(bytes.NewReader(htmlBytes))
	if err != nil {
		return nil, false, i18n.Errorf("parse Nyaa's HTML: %w", err)
	}
	base := normalizeBaseURL(baseURL)

	var items []TorrentItem
	hasNext := false

	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "tr":
				if hasClass(n, "default") || hasClass(n, "success") || hasClass(n, "danger") {
					if it, ok := parseTorrentRow(n, base); ok {
						items = append(items, it)
					}
					return
				}
			case "li":
				if hasClass(n, "next") && !hasClass(n, "disabled") {
					hasNext = true
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return items, hasNext, nil
}

func parseTorrentRow(tr *html.Node, baseURL string) (TorrentItem, bool) {
	var tds []*html.Node
	for c := tr.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && c.Data == "td" {
			tds = append(tds, c)
		}
	}
	if len(tds) < 6 {
		return TorrentItem{}, false
	}

	var it TorrentItem
	it.Trusted = hasClass(tr, "success")
	it.Remake = hasClass(tr, "danger")

	// Cell 0: category icon link
	for _, a := range findLinks(tds[0]) {
		href := getAttr(a, "href")
		if strings.Contains(href, "c=") {
			if u, err := url.Parse(href); err == nil {
				it.CategoryID = u.Query().Get("c")
			}
		}
		if title := strings.TrimSpace(getAttr(a, "title")); title != "" {
			it.Category = title
		}
	}

	// Cell 1: title link + optional comments count
	for _, a := range findLinks(tds[1]) {
		href := strings.TrimSpace(getAttr(a, "href"))
		if href == "" {
			continue
		}
		if strings.Contains(href, "#comments") || hasClass(a, "comments") {
			if m := reDigitsRegexp.FindString(textContent(a)); m != "" {
				it.Comments, _ = strconv.Atoi(m)
			}
			continue
		}
		if strings.Contains(href, "/view/") {
			it.ViewURL = resolveURL(baseURL, href)
			if m := reViewID.FindStringSubmatch(href); len(m) == 2 {
				it.ID = m[1]
			}
			title := strings.TrimSpace(getAttr(a, "title"))
			if title == "" {
				title = strings.TrimSpace(textContent(a))
			}
			it.Title = title
		}
	}
	if it.Title == "" {
		return TorrentItem{}, false
	}

	// Cell 2: .torrent + magnet:? links
	for _, a := range findLinks(tds[2]) {
		href := strings.TrimSpace(getAttr(a, "href"))
		low := strings.ToLower(href)
		switch {
		case strings.HasPrefix(low, "magnet:?"):
			it.Magnet = href
			it.InfoHash = ExtractInfoHash(href)
		case strings.HasSuffix(low, ".torrent") || strings.Contains(low, "/download/"):
			it.TorrentURL = resolveURL(baseURL, href)
		}
	}

	// Cell 3: Size
	it.SizeText = strings.TrimSpace(textContent(tds[3]))
	it.SizeBytes = ParseSizeText(it.SizeText)

	// Cell 4: Date
	it.DateText = strings.TrimSpace(textContent(tds[4]))
	if tsStr := strings.TrimSpace(getAttr(tds[4], "data-timestamp")); tsStr != "" {
		if ts, err := strconv.ParseInt(tsStr, 10, 64); err == nil && ts > 0 {
			it.Date = time.Unix(ts, 0).UTC()
		}
	}
	if it.Date.IsZero() && it.DateText != "" {
		if parsed, err := time.Parse("2006-01-02 15:04", it.DateText); err == nil {
			it.Date = parsed.UTC()
		}
	}

	// Cells 5..7: Seeders, Leechers, Downloads
	it.Seeders, _ = strconv.Atoi(strings.TrimSpace(textContent(tds[5])))
	if len(tds) > 6 {
		it.Leechers, _ = strconv.Atoi(strings.TrimSpace(textContent(tds[6])))
	}
	if len(tds) > 7 {
		it.Downloads, _ = strconv.Atoi(strings.TrimSpace(textContent(tds[7])))
	}
	return it, true
}

// ParseSource classifies any raw Nyaa specifier: numeric ID, view URL,
// .torrent download URL, local .torrent file, magnet:? URI, or 40-hex/32-base32 hash.
func ParseSource(raw, baseURL string) (SourceSpec, error) {
	s := strings.TrimSpace(raw)
	if pt := paths.ParseTarget(s); pt.Kind == paths.TargetNyaa && pt.NyaaSource != "" {
		s = strings.TrimSpace(pt.NyaaSource)
	}
	if s == "" {
		return SourceSpec{}, i18n.Error("empty Nyaa target")
	}
	if ts, ok := paths.ParseToshoSource(s); ok {
		spec := SourceSpec{Kind: SourceTosho, ToshoID: ts.ID, ViewURL: ts.Link}
		if ts.ID > 0 {
			spec.ID = strconv.FormatInt(ts.ID, 10)
			spec.ViewURL = tosho.ViewURL(ts.ID)
			spec.TorrentURL = tosho.TorrentURL(ts.ID)
		}
		return spec, nil
	}
	if paths.HasToshoPrefix(s) {
		return SourceSpec{}, i18n.Errorf("AnimeTosho source not recognised: %q (use tosho:<id> or the release's link)", raw)
	}
	base := normalizeBaseURL(baseURL)
	low := strings.ToLower(s)

	if strings.HasPrefix(low, "magnet:?") {
		return SourceSpec{
			Kind:     SourceMagnet,
			Magnet:   s,
			InfoHash: ExtractInfoHash(s),
		}, nil
	}
	if reNumericID.MatchString(s) {
		return SourceSpec{
			Kind:       SourceNyaaID,
			ID:         s,
			ViewURL:    base + "/view/" + s,
			TorrentURL: base + "/download/" + s + ".torrent",
		}, nil
	}
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		if m := reViewID.FindStringSubmatch(s); len(m) == 2 {
			u, _ := url.Parse(s)
			origin := base
			if u != nil && u.Scheme != "" && u.Host != "" {
				origin = u.Scheme + "://" + u.Host
			}
			return SourceSpec{
				Kind:       SourceNyaaID,
				ID:         m[1],
				ViewURL:    s,
				TorrentURL: origin + "/download/" + m[1] + ".torrent",
			}, nil
		}
		if m := reDownloadID.FindStringSubmatch(s); len(m) == 2 {
			return SourceSpec{
				Kind:       SourceTorrentURL,
				ID:         m[1],
				TorrentURL: s,
			}, nil
		}
		return SourceSpec{
			Kind:       SourceTorrentURL,
			TorrentURL: s,
		}, nil
	}
	expanded := paths.ExpandLocalPath(s)
	if info, err := os.Stat(expanded); err == nil && !info.IsDir() {
		return SourceSpec{
			Kind:      SourceTorrentFile,
			LocalFile: expanded,
		}, nil
	}
	if reHexInfoHash.MatchString(s) || reB32InfoHash.MatchString(strings.ToUpper(s)) {
		ih := normalizeInfoHash(s)
		return SourceSpec{
			Kind:     SourceMagnet,
			Magnet:   "magnet:?xt=urn:btih:" + ih,
			InfoHash: ih,
		}, nil
	}
	return SourceSpec{}, i18n.Errorf("Nyaa/torrent source not recognised: %q", raw)
}

type MetaOptions struct {
	BaseURL       string
	HTTPClient    *http.Client
	MagnetTimeout time.Duration // fallback timeout for bare magnet metadata exchange
}

// FetchTorrentMeta loads file list, sizes, and infohash for any Nyaa source.
// HTTP .torrent URLs and local .torrent files resolve immediately without
// waiting on peers; bare magnets fall back to embedded DHT/tracker metadata.
func FetchTorrentMeta(ctx context.Context, rawSource string, opts MetaOptions) (TorrentMeta, error) {
	return once.Do(ctx, "torrent "+opts.BaseURL+" "+rawSource, nil, func() (TorrentMeta, error) {
		return fetchTorrentMeta(ctx, rawSource, opts)
	})
}

func fetchTorrentMeta(ctx context.Context, rawSource string, opts MetaOptions) (TorrentMeta, error) {
	spec, err := ParseSource(rawSource, opts.BaseURL)
	if err != nil {
		return TorrentMeta{}, err
	}

	switch spec.Kind {
	case SourceTorrentFile:
		raw, rerr := os.ReadFile(spec.LocalFile)
		if rerr != nil {
			return TorrentMeta{}, i18n.Errorf("read .torrent file %s: %w", spec.LocalFile, rerr)
		}
		return metaFromTorrentBytes(raw, rawSource, "")

	case SourceNyaaID, SourceTorrentURL:
		raw, ferr := downloadBytes(ctx, opts.HTTPClient, spec.TorrentURL)
		if ferr == nil {
			m, merr := metaFromTorrentBytes(raw, rawSource, spec.TorrentURL)
			if merr == nil {
				return m, nil
			}
			ferr = merr
		}
		// Fallback: scrape magnet from view page if .torrent endpoint failed or was removed.
		if spec.ViewURL != "" {
			if mag, title, mErr := scrapeMagnetFromViewPage(ctx, opts.HTTPClient, spec.ViewURL); mErr == nil && mag != "" {
				spec.Kind = SourceMagnet
				spec.Magnet = mag
				spec.InfoHash = ExtractInfoHash(mag)
				return fetchMagnetMetaViaSwarm(ctx, spec.Magnet, title, rawSource, opts.MagnetTimeout)
			}
		}
		return TorrentMeta{}, i18n.Errorf("download .torrent (%s): %w", spec.TorrentURL, ferr)

	case SourceMagnet:
		if m, _, known := knownMagnet(spec, rawSource); known {
			return m, nil
		}
		return fetchMagnetMetaViaSwarm(ctx, spec.Magnet, "", rawSource, opts.MagnetTimeout)

	case SourceTosho:
		return fetchToshoMeta(ctx, spec, rawSource, opts)
	}
	return TorrentMeta{}, i18n.Error("torrent source not supported")
}

// fetchToshoMeta reads an AnimeTosho release's .torrent (stored by
// AnimeTosho, or the origin site's copy it redirects to). When neither can
// be read, it joins the swarm through the release's magnet instead.
func fetchToshoMeta(ctx context.Context, spec SourceSpec, rawSource string, opts MetaOptions) (TorrentMeta, error) {
	id := spec.ToshoID
	if id <= 0 {
		rid, err := tosho.ResolveID(ctx, opts.HTTPClient, spec.ViewURL)
		if err != nil {
			return TorrentMeta{}, err
		}
		id = rid
	}
	raw, torrentURL, ferr := tosho.FetchTorrent(ctx, opts.HTTPClient, id)
	if ferr == nil {
		m, merr := metaFromTorrentBytes(raw, rawSource, torrentURL)
		if merr == nil {
			return m, nil
		}
		ferr = merr
	}
	if err := ctx.Err(); err != nil {
		return TorrentMeta{}, err
	}
	if mag, title, merr := tosho.Magnet(ctx, opts.HTTPClient, id); merr == nil && mag != "" {
		return fetchMagnetMetaViaSwarm(ctx, mag, title, rawSource, opts.MagnetTimeout)
	}
	return TorrentMeta{}, i18n.Errorf("download .torrent from AnimeTosho (%s): %w", torrentURL, ferr)
}

func metaFromTorrentBytes(raw []byte, rawSource, torrentURL string) (TorrentMeta, error) {
	mi, err := metainfo.Load(bytes.NewReader(raw))
	if err != nil {
		return TorrentMeta{}, i18n.Errorf("decode .torrent metainfo: %w", err)
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return TorrentMeta{}, i18n.Errorf("read the .torrent's info: %w", err)
	}
	ih := mi.HashInfoBytes().HexString()
	m := mi.Magnet(nil, &info)

	out := metaFromParsedInfo(&info, ih, m.String(), rawSource, torrentURL)
	out.TorrentData = raw
	return out, nil
}

func metaFromParsedInfo(info *metainfo.Info, infoHash, magnetURI, rawSource, torrentURL string) TorrentMeta {
	bestName := info.BestName()
	isMulti := info.IsDir()
	files := info.UpvertedFiles()
	entries := make([]FileEntry, 0, len(files))
	var total int64

	if !isMulti {
		sz := info.TotalLength()
		total = sz
		name := bestName
		if len(files) == 1 && len(files[0].BestPath()) > 0 {
			name = strings.Join(files[0].BestPath(), "/")
		}
		entries = append(entries, FileEntry{
			Index:       0,
			Path:        name,
			DisplayPath: name,
			Size:        sz,
		})
	} else {
		for idx, fi := range files {
			inner := strings.Join(fi.BestPath(), "/")
			full := path.Join(bestName, inner)
			if bestName == "" || bestName == metainfo.NoName {
				full = inner
			}
			entries = append(entries, FileEntry{
				Index:       idx,
				Path:        full,
				DisplayPath: inner,
				Size:        fi.Length,
			})
			total += fi.Length
		}
	}

	return TorrentMeta{
		InfoHash:    infoHash,
		Title:       bestName,
		Source:      rawSource,
		Magnet:      magnetURI,
		TorrentURL:  torrentURL,
		TotalSize:   total,
		IsMultiFile: isMulti,
		Files:       entries,
	}
}

func downloadBytes(ctx context.Context, hc *http.Client, targetURL string) ([]byte, error) {
	if hc == nil {
		hc = &http.Client{Timeout: defaultHTTPTimeout}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; aniCLI-TUI/2.0)")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, statusError(resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 16<<20))
}

type statusError int

func (e statusError) Error() string { return fmt.Sprintf("HTTP %d", int(e)) }

// ErrNoPage is for a torrent that Nyaa doesn't have, or not any more.
var ErrNoPage = i18n.Error("Nyaa has no page for it")

// Page reads what the page of a torrent says of it. source is anything that
// names one with a page: its number, or the address.
func Page(ctx context.Context, source string, opts MetaOptions) (TorrentItem, error) {
	spec, err := ParseSource(source, opts.BaseURL)
	if err != nil {
		return TorrentItem{}, err
	}
	if spec.ViewURL == "" {
		return TorrentItem{}, ErrNoPage
	}
	raw, err := downloadBytes(ctx, opts.HTTPClient, spec.ViewURL)
	if err == statusError(http.StatusNotFound) {
		return TorrentItem{}, ErrNoPage
	}
	if err != nil {
		return TorrentItem{}, err
	}
	doc, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		return TorrentItem{}, err
	}
	it := TorrentItem{ViewURL: spec.ViewURL}
	label := "" // of the box that comes next
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		switch {
		case n.Type != html.ElementNode:
		case n.Data == "h3" && hasClass(n, "panel-title") && it.Title == "":
			it.Title = strings.TrimSpace(textContent(n))
		case n.Data == "div" && hasClass(n, "col-md-1"):
			label = strings.TrimSpace(textContent(n))
			return
		case n.Data == "div" && hasClass(n, "col-md-5") && label != "":
			text := strings.TrimSpace(textContent(n))
			switch label {
			case "Date:":
				if at, err := strconv.ParseInt(getAttr(n, "data-timestamp"), 10, 64); err == nil {
					it.Date = time.Unix(at, 0).UTC()
				}
			case "Seeders:":
				it.Seeders, _ = strconv.Atoi(text)
			case "Leechers:":
				it.Leechers, _ = strconv.Atoi(text)
			case "File size:":
				it.SizeText, it.SizeBytes = text, ParseSizeText(text)
			case "Info hash:":
				it.InfoHash = strings.ToLower(text)
			}
			label = ""
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	if it.Title == "" || it.InfoHash == "" {
		return TorrentItem{}, ErrNoPage
	}
	return it, nil
}

func scrapeMagnetFromViewPage(ctx context.Context, hc *http.Client, viewURL string) (magnet, title string, err error) {
	raw, err := downloadBytes(ctx, hc, viewURL)
	if err != nil {
		return "", "", err
	}
	doc, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		return "", "", err
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if n.Data == "a" {
				href := strings.TrimSpace(getAttr(n, "href"))
				if strings.HasPrefix(strings.ToLower(href), "magnet:?") && magnet == "" {
					magnet = href
				}
			}
			if n.Data == "h3" && hasClass(n, "panel-title") && title == "" {
				title = strings.TrimSpace(textContent(n))
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return magnet, title, nil
}

// SelectMetaFiles filters meta.Files against innerSelects (empty -> all files;
// folder prefix or exact relative path supported, matching both Path and DisplayPath).
func SelectMetaFiles(meta TorrentMeta, innerSelects []string) []FileEntry {
	if len(innerSelects) == 0 {
		return append([]FileEntry(nil), meta.Files...)
	}
	hasAll := false
	cleanFilters := make([]string, 0, len(innerSelects))
	for _, s := range innerSelects {
		norm := strings.Trim(strings.ReplaceAll(strings.TrimSpace(s), "\\", "/"), "/")
		if norm == "" {
			hasAll = true
			break
		}
		cleanFilters = append(cleanFilters, norm)
	}
	if hasAll || len(cleanFilters) == 0 {
		return append([]FileEntry(nil), meta.Files...)
	}

	var matched []FileEntry
	for _, f := range meta.Files {
		fp := strings.Trim(strings.ReplaceAll(f.Path, "\\", "/"), "/")
		fd := strings.Trim(strings.ReplaceAll(f.DisplayPath, "\\", "/"), "/")
		ok := false
		for _, flt := range cleanFilters {
			if fp == flt || strings.HasPrefix(fp, flt+"/") || fd == flt || strings.HasPrefix(fd, flt+"/") {
				ok = true
				break
			}
		}
		if ok {
			matched = append(matched, f)
		}
	}
	return matched
}

// ExtractInfoHash extracts a lowercase 40-char hex infohash from a magnet URI or string.
func ExtractInfoHash(raw string) string {
	s := strings.TrimSpace(raw)
	if u, err := url.Parse(s); err == nil {
		for _, xt := range u.Query()["xt"] {
			const pfx = "urn:btih:"
			if strings.HasPrefix(strings.ToLower(xt), pfx) {
				return normalizeInfoHash(xt[len(pfx):])
			}
		}
	}
	return ""
}

func normalizeInfoHash(raw string) string {
	s := strings.TrimSpace(raw)
	if reHexInfoHash.MatchString(s) {
		return strings.ToLower(s)
	}
	up := strings.ToUpper(s)
	if reB32InfoHash.MatchString(up) {
		if decoded, err := base32.StdEncoding.DecodeString(up); err == nil && len(decoded) == 20 {
			return hex.EncodeToString(decoded)
		}
	}
	return strings.ToLower(s)
}

// ParseSizeText parses Nyaa human size strings (e.g. "1.4 GiB", "350.2 MiB").
func ParseSizeText(s string) int64 {
	fields := strings.Fields(strings.TrimSpace(s))
	if len(fields) == 0 {
		return 0
	}
	num, err := strconv.ParseFloat(strings.ReplaceAll(fields[0], ",", ""), 64)
	if err != nil || num < 0 {
		return 0
	}
	unit := ""
	if len(fields) > 1 {
		unit = strings.ToLower(fields[1])
	}
	mult := float64(1)
	switch unit {
	case "kib":
		mult = 1024
	case "mib":
		mult = 1024 * 1024
	case "gib":
		mult = 1024 * 1024 * 1024
	case "tib":
		mult = 1024 * 1024 * 1024 * 1024
	case "kb":
		mult = 1000
	case "mb":
		mult = 1000 * 1000
	case "gb":
		mult = 1000 * 1000 * 1000
	case "tb":
		mult = 1000 * 1000 * 1000 * 1000
	}
	return int64(num * mult)
}

func hasClass(n *html.Node, cls string) bool {
	for _, a := range n.Attr {
		if a.Key == "class" {
			for _, f := range strings.Fields(a.Val) {
				if f == cls {
					return true
				}
			}
		}
	}
	return false
}

func getAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func findLinks(root *html.Node) []*html.Node {
	var out []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			out = append(out, n)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return out
}

func textContent(root *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return b.String()
}

func resolveURL(baseURL, href string) string {
	if strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://") {
		return href
	}
	b, err := url.Parse(baseURL)
	if err != nil {
		return href
	}
	ref, err := url.Parse(href)
	if err != nil {
		return href
	}
	return b.ResolveReference(ref).String()
}
