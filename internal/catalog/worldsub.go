package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
)

const (
	WorldsubCacheTTL = 6 * time.Hour
)

// WorldfansubBaseURL is the WordPress catalog frontend indexing World Cloud releases.
// Defined as a var so tests can redirect it cleanly to an httptest server.
var WorldfansubBaseURL = config.DefaultWorldfansubBase

var (
	reHrefAttr       = regexp.MustCompile(`(?is)href\s*=\s*(?:"([^"]+)"|'([^']+)')`)
	reAniListCover   = regexp.MustCompile(`https?://[^\s"'<>);]*anilistcdn/media/anime/cover/[^\s"'<>);]+`)
	reOGImageMeta    = regexp.MustCompile(`(?is)<meta[^>]+property=["']og:image["'][^>]+content=["']([^"']+)["']`)
	reOGImageMetaAlt = regexp.MustCompile(`(?is)<meta[^>]+content=["']([^"']+)["'][^>]+property=["']og:image["']`)
)

type wpSeriesPost struct {
	ID    int64  `json:"id"`
	Slug  string `json:"slug"`
	Link  string `json:"link"`
	Title struct {
		Rendered string `json:"rendered"`
	} `json:"title"`
}

// LoadWorldsubCache reads the cached World Cloud / World Fansub catalog.
// Pass maxAge == 0 to accept any existing cache regardless of age.
func LoadWorldsubCache(maxAge time.Duration) ([]Entry, bool) {
	return loadFolderIndexCache(config.WorldsubCatalogCachePath(), maxAge)
}

// SaveWorldsubCache writes World Cloud / World Fansub entries atomically with 0600 permissions.
func SaveWorldsubCache(entries []Entry) error {
	return saveFolderIndexCache(config.WorldsubCatalogCachePath(), entries)
}

// LoadOrFetchWorldsub returns the cached World Cloud catalog when fresh, or fetches
// it from worldfansub.xyz and falls back to any stale cache on network errors.
func LoadOrFetchWorldsub(ctx context.Context, forceRefresh bool, onProgress func(done, total int)) ([]Entry, error) {
	return LoadOrFetchWorldsubFrom(ctx, WorldfansubBaseURL, forceRefresh, onProgress)
}

// LoadOrFetchWorldsubFrom loads cached or freshly crawled World Cloud entries from siteBase.
func LoadOrFetchWorldsubFrom(ctx context.Context, siteBase string, forceRefresh bool, onProgress func(done, total int)) ([]Entry, error) {
	if !forceRefresh {
		if cached, ok := LoadWorldsubCache(WorldsubCacheTTL); ok {
			return cached, nil
		}
	}
	entries, err := FetchWorldsubFrom(ctx, siteBase, onProgress)
	if err == nil && len(entries) > 0 {
		_ = SaveWorldsubCache(entries)
		return entries, nil
	}
	if stale, ok := LoadWorldsubCache(0); ok {
		return stale, nil
	}
	if err != nil {
		return nil, err
	}
	return nil, i18n.Error("empty World Cloud catalog")
}

// WorldsubListing is a World Cloud folder made from the catalog, for those the
// cloud itself does not list: its top one always, others now and then.
func WorldsubListing(entries []Entry, targetPath string) *anitsu.DirectoryListing {
	norm := paths.NormalizeWorldsubTarget(targetPath)
	driveRoot := paths.WorldsubTargetPrefix + "/0:"
	prefix := ""
	if norm == "" || norm == paths.WorldsubTargetPrefix || norm == driveRoot {
		norm = driveRoot
	} else {
		prefix = norm + "/"
	}
	seen := make(map[string]struct{})
	files := make([]anitsu.FileInfo, 0, len(entries))
	for _, e := range entries {
		folder := paths.NormalizeWorldsubTarget(e.Folder())
		if folder == "" {
			continue
		}
		var name string
		if prefix == "" {
			name = strings.TrimPrefix(folder, driveRoot+"/")
			if name == folder || name == "" {
				continue
			}
		} else {
			if len(folder) <= len(prefix) || !strings.EqualFold(folder[:len(prefix)], prefix) {
				continue
			}
			rest := folder[len(prefix):]
			if rest == "" {
				continue
			}
			if slash := strings.IndexByte(rest, '/'); slash >= 0 {
				rest = rest[:slash]
			}
			name = rest
		}
		key := strings.ToLower(name)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		files = append(files, anitsu.FileInfo{
			Name:        name,
			IsDirectory: true,
		})
	}
	return &anitsu.DirectoryListing{
		Path:  norm,
		Files: files,
	}
}

// FetchWorldsubFrom scrapes all public WordPress series pages at siteBase to
// discover cloud.worldsub.workers.dev/0:/... folder links and poster covers.
func FetchWorldsubFrom(ctx context.Context, siteBase string, onProgress func(done, total int)) ([]Entry, error) {
	base := strings.TrimRight(strings.TrimSpace(siteBase), "/")
	if base == "" {
		base = WorldfansubBaseURL
	}
	hc := &http.Client{Timeout: 25 * time.Second}

	posts, err := fetchWPSeriesPosts(ctx, hc, base)
	if err != nil {
		return nil, err
	}
	if len(posts) == 0 {
		return nil, nil
	}

	const workers = 12
	type result struct {
		idx     int
		folders []string
		image   string
	}
	jobs := make(chan int, len(posts))
	results := make([]result, len(posts))
	var doneCount atomic.Int64

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if ctx.Err() != nil {
					return
				}
				p := posts[idx]
				folders, img, _ := fetchWorldfansubSeriesPage(ctx, hc, p.Link)
				results[idx] = result{idx: idx, folders: folders, image: img}
				d := int(doneCount.Add(1))
				if onProgress != nil {
					onProgress(d, len(posts))
				}
			}
		}()
	}
	for i := range posts {
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	if ctx.Err() != nil && doneCount.Load() == 0 {
		return nil, ctx.Err()
	}

	seenFolders := make(map[string]struct{}, len(posts))
	out := make([]Entry, 0, len(posts))
	for i, p := range posts {
		res := results[i]
		if len(res.folders) == 0 {
			continue
		}
		cleanTitle := cleanHTMLText(p.Title.Rendered)
		if cleanTitle == "" {
			cleanTitle = p.Slug
		}
		for fIdx, normFolder := range res.folders {
			k := strings.ToLower(strings.Trim(normFolder, "/"))
			if k == "" {
				continue
			}
			if _, dup := seenFolders[k]; dup {
				continue
			}
			seenFolders[k] = struct{}{}

			parent, leaf := splitLastRemoteSegment(normFolder)
			if leaf == "" {
				continue
			}
			entryTitle := cleanTitle
			var altTitles []string
			if len(res.folders) > 1 {
				if Matches(leaf, cleanTitle) {
					entryTitle = leaf
				} else {
					entryTitle = cleanTitle + " — " + leaf
				}
				if !strings.EqualFold(entryTitle, cleanTitle) {
					altTitles = append(altTitles, cleanTitle)
				}
			}
			// Negative ID avoids collisions with Anitsu positive IDs in CoversCacheDir.
			negID := -(p.ID*100 + int64(fIdx))
			if negID == 0 {
				negID = -int64(i*100 + fIdx + 1)
			}
			out = append(out, Entry{
				ID:        negID,
				Name:      leaf,
				Path:      parent,
				Title:     entryTitle,
				AltTitles: altTitles,
				Image:     res.image,
			})
		}
	}

	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Title) < strings.ToLower(out[j].Title)
	})
	return out, nil
}

func fetchWPSeriesPosts(ctx context.Context, hc *http.Client, base string) ([]wpSeriesPost, error) {
	var all []wpSeriesPost
	totalPages := 0
	for page := 1; page <= 50; page++ {
		if totalPages > 0 && page > totalPages {
			break
		}
		u := fmt.Sprintf("%s/wp-json/wp/v2/series?per_page=100&page=%d", base, page)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "AniCLI/1.0")
		req.Header.Set("Accept", "application/json")

		resp, err := hc.Do(req)
		if err != nil {
			if page > 1 && len(all) > 0 {
				break
			}
			return nil, i18n.Errorf("fetch World Fansub series: %w", err)
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusBadRequest && page > 1 {
			break
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			if page > 1 && len(all) > 0 {
				break
			}
			return nil, fmt.Errorf("world fansub HTTP %d", resp.StatusCode)
		}
		if rerr != nil {
			return nil, rerr
		}
		if tp, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("X-WP-TotalPages"))); err == nil && tp > 0 {
			totalPages = tp
		}
		var pageItems []wpSeriesPost
		if err := json.Unmarshal(raw, &pageItems); err != nil {
			return nil, i18n.Errorf("decode World Fansub series: %w", err)
		}
		if len(pageItems) == 0 {
			break
		}
		all = append(all, pageItems...)
	}
	return all, nil
}

func fetchWorldfansubSeriesPage(ctx context.Context, hc *http.Client, pageURL string) ([]string, string, error) {
	pageURL = strings.TrimSpace(pageURL)
	if pageURL == "" {
		return nil, "", i18n.Error("empty series URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "AniCLI/1.0")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")

	resp, err := hc.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, "", err
	}
	folders, img := ExtractWorldsubSeriesLinks(string(raw))
	return folders, img, nil
}

// ExtractWorldsubSeriesLinks parses World Cloud /0:/... links and poster cover
// URLs from a World Fansub series HTML document.
func ExtractWorldsubSeriesLinks(htmlDoc string) (folders []string, imageURL string) {
	seen := make(map[string]struct{})
	for _, m := range reHrefAttr.FindAllStringSubmatch(htmlDoc, -1) {
		rawHref := m[1]
		if rawHref == "" {
			rawHref = m[2]
		}
		href := strings.TrimSpace(html.UnescapeString(rawHref))
		if href == "" || !paths.IsWorldsubURL(href) {
			continue
		}
		low := strings.ToLower(href)
		if strings.Contains(low, "download.aspx") || strings.Contains(low, ":search") {
			continue
		}
		norm := paths.NormalizeWorldsubTarget(href)
		_, rel, ok := paths.SplitWorldsubPath(norm)
		if !ok || rel == "" {
			continue
		}
		key := strings.ToLower(norm)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		folders = append(folders, norm)
	}

	if cover := reAniListCover.FindString(htmlDoc); cover != "" {
		imageURL = html.UnescapeString(cover)
	} else {
		for _, re := range []*regexp.Regexp{reOGImageMeta, reOGImageMetaAlt} {
			if m := re.FindStringSubmatch(htmlDoc); len(m) > 1 {
				cand := strings.TrimSpace(html.UnescapeString(m[1]))
				low := strings.ToLower(cand)
				if cand != "" && !strings.Contains(low, "favicon") && !strings.Contains(low, "logo") {
					imageURL = cand
					break
				}
			}
		}
	}
	return folders, imageURL
}

func cleanHTMLText(s string) string {
	return strings.Join(strings.Fields(html.UnescapeString(s)), " ")
}

func splitLastRemoteSegment(p string) (parent, leaf string) {
	trimmed := strings.Trim(strings.TrimSpace(p), "/")
	if idx := strings.LastIndexByte(trimmed, '/'); idx >= 0 {
		return trimmed[:idx], trimmed[idx+1:]
	}
	return "", trimmed
}
