package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
)

// WorkerURL is where the catalog comes from. Tests point it elsewhere.
var WorkerURL = "https://aniapi.kingvegeta.workers.dev"

const CacheTTL = 4 * time.Hour

type Entry struct {
	ID        int64    `json:"id"`
	MALID     int64    `json:"mal_id,omitempty"`
	Name      string   `json:"name"`
	Path      string   `json:"path"`
	Title     string   `json:"title"`
	AltTitles []string `json:"alt_titles,omitempty"`
	Year      *int64   `json:"year,omitempty"`
	Score     *float64 `json:"score,omitempty"`
	Episodes  *int64   `json:"episodes,omitempty"`
	Image     string   `json:"image"`
	Type      string   `json:"type,omitempty"`    // TV, Movie, OVA, ONA, Special…
	Genres    []string `json:"genres,omitempty"`  // themes and audiences too, in English: see GenreLabel
	Studios   []string `json:"studios,omitempty"` // that made it
	Fame      int64    `json:"fame,omitempty"`    // its place among all, by how many people of MyAnimeList have it
	About     int64    `json:"-"`                 // the ID that its synopsis has, if not its own
}

func (e Entry) Folder() string {
	return paths.JoinRemote(e.Path, e.Name)
}

// AllTitles returns all non-empty title variants associated with this catalog
// entry (display Title, folder Name, and all Jikan AltTitles), deduplicated.
func (e Entry) AllTitles() []string {
	seen := make(map[string]struct{}, 2+len(e.AltTitles))
	out := make([]string, 0, 2+len(e.AltTitles))
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if _, dup := seen[s]; dup {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	add(e.Title)
	add(e.Name)
	for _, a := range e.AltTitles {
		add(a)
	}
	return out
}

const cacheSchemaVersion = 4 // 4: type, genres, studios and fame, and the synopses

type cacheFile struct {
	Version   int     `json:"version,omitempty"`
	FetchedAt int64   `json:"fetched_at"`
	Entries   []Entry `json:"entries"`
}

func LoadCache(maxAge time.Duration) ([]Entry, bool) {
	raw, err := os.ReadFile(config.CatalogCachePath())
	if err != nil {
		return nil, false
	}
	var c cacheFile
	if err := json.Unmarshal(raw, &c); err != nil || len(c.Entries) == 0 {
		return nil, false
	}
	// Read again what an older version left (unless anything will do: maxAge 0).
	if maxAge > 0 && c.Version < cacheSchemaVersion {
		return nil, false
	}
	if maxAge > 0 && time.Since(time.Unix(c.FetchedAt, 0)) > maxAge {
		return nil, false
	}
	return c.Entries, true
}

func SaveCache(entries []Entry) error {
	data, err := json.Marshal(cacheFile{
		Version:   cacheSchemaVersion,
		FetchedAt: time.Now().Unix(),
		Entries:   entries,
	})
	if err != nil {
		return err
	}
	return config.WriteFileSecure(config.CatalogCachePath(), data)
}

func LoadOrFetch(ctx context.Context, forceRefresh bool, onProgress func(done, total int)) ([]Entry, error) {
	if !forceRefresh {
		if cached, ok := LoadCache(CacheTTL); ok {
			return cached, nil
		}
	}
	entries, err := Fetch(ctx, onProgress)
	if err != nil {
		// Fall back to stale cache if available
		if stale, ok := LoadCache(0); ok {
			return stale, nil
		}
		return nil, err
	}
	return entries, nil
}

func Fetch(ctx context.Context, onProgress func(done, total int)) ([]Entry, error) {
	return FetchFrom(ctx, WorkerURL, onProgress)
}

func FetchFrom(ctx context.Context, workerBase string, onProgress func(done, total int)) ([]Entry, error) {
	hc := &http.Client{Timeout: 90 * time.Second}
	var out []Entry
	synopses := make(map[int64]string)
	base := strings.TrimRight(workerBase, "/")

	for page := 1; page <= 50; page++ {
		q := url.Values{}
		q.Set("page", strconv.Itoa(page))
		q.Set("limit", "1000")
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/catalog?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "AniCLI/1.0")
		resp, err := hc.Do(req)
		if err != nil {
			return nil, i18n.Errorf("fetch catalog: %w", err)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_ = resp.Body.Close()
			return nil, i18n.Errorf("catalog: HTTP %d", resp.StatusCode)
		}
		var body struct {
			Total  int              `json:"total"`
			Animes []map[string]any `json:"animes"`
		}
		err = json.NewDecoder(resp.Body).Decode(&body)
		_ = resp.Body.Close()
		if err != nil {
			return nil, i18n.Errorf("decode catalog: %w", err)
		}
		if len(body.Animes) == 0 {
			break
		}
		for _, item := range body.Animes {
			id, ok := asInt64(item["id"])
			if !ok {
				continue
			}
			name, _ := item["name"].(string)
			if strings.TrimSpace(name) == "" {
				continue
			}
			var jikan map[string]any
			switch jv := item["jikan"].(type) {
			case string:
				_ = json.Unmarshal([]byte(jv), &jikan)
			case map[string]any:
				jikan = jv
			}
			title := firstNonEmpty(
				nestedStr(jikan, "title_english"),
				nestedStr(jikan, "title"),
				name,
			)
			altTitles := extractJikanAltTitles(jikan, title, name)
			image := firstNonEmpty(
				nestedStr(jikan, "images", "jpg", "image_url"),
				nestedStr(jikan, "images", "jpg", "small_image_url"),
			)
			year := nestedInt64Ptr(jikan, "year")
			if year == nil {
				year = nestedInt64Ptr(jikan, "aired", "prop", "from", "year")
			}
			score := nestedFloat64Ptr(jikan, "score")
			episodes := nestedInt64Ptr(jikan, "episodes")
			var malID int64
			if mp := nestedInt64Ptr(jikan, "mal_id"); mp != nil {
				malID = *mp
			} else if mp2, ok := asInt64(item["mal_id"]); ok {
				malID = mp2
			}
			if s, _ := jikan["synopsis"].(string); s != "" {
				if s = cleanSynopsis(s); s != "" {
					synopses[id] = s
				}
			}
			fame, _ := asInt64(jikan["popularity"])
			p, _ := item["path"].(string)
			out = append(out, Entry{
				ID:        id,
				MALID:     malID,
				Name:      name,
				Path:      p,
				Title:     title,
				AltTitles: altTitles,
				Year:      year,
				Score:     score,
				Episodes:  episodes,
				Image:     image,
				Type:      nestedStr(jikan, "type"),
				Genres:    genresOf(jikan),
				Studios:   nestedNames(jikan, "studios"),
				Fame:      fame,
			})
		}
		total := body.Total
		if len(out) > total {
			total = len(out)
		}
		if onProgress != nil {
			onProgress(len(out), total)
		}
		if body.Total > 0 && len(out) >= body.Total {
			break
		}
	}
	if len(out) == 0 {
		return nil, i18n.Error("empty catalog")
	}
	_ = saveSynopses(synopses)
	_ = SaveCache(out)
	return out, nil
}

// Normalize folds accents and compatibility equivalents (NFKD), maps
// multiplication sign '×' -> 'x' (e.g. "Spy × Family" == "Spy x Family"),
// lowercases, and keeps only letters and digits:
// "Re:Zero" and "re zero" both become "rezero"; "Ação" becomes "acao".
func Normalize(s string) string {
	if out, ok := normalizeASCII(s); ok {
		return out
	}
	decomposed := norm.NFKD.String(strings.ToLower(s))
	var b strings.Builder
	b.Grow(len(decomposed))
	for _, r := range decomposed {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		if r == '×' {
			b.WriteByte('x')
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// normalizeASCII is Normalize for the plain text that most titles are. The
// whole catalog is gone through for each title looked for.
func normalizeASCII(s string) (string, bool) {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= utf8.RuneSelf:
			return "", false
		case 'A' <= c && c <= 'Z':
			out = append(out, c+'a'-'A')
		case 'a' <= c && c <= 'z', '0' <= c && c <= '9':
			out = append(out, c)
		}
	}
	return string(out), true
}

func Matches(text, query string) bool {
	qn := Normalize(query)
	if qn == "" {
		return true
	}
	n := Normalize(text)
	if strings.Contains(n, qn) {
		return true
	}
	words := normalizedWords(query)
	if len(words) <= 1 {
		return false
	}
	for _, w := range words {
		if !strings.Contains(n, w) {
			return false
		}
	}
	return true
}

// Search performs ranked local search identical to AniGUI:
// exact (1000) > prefix (800) > query-prefix (700) > contains (600) > all words (400).
func Search(entries []Entry, query string) []Entry {
	qn := Normalize(query)
	if qn == "" {
		return nil
	}
	words := normalizedWords(query)
	type scored struct {
		score int
		entry Entry
	}
	var hits []scored
	for _, e := range entries {
		best := 0
		for _, field := range e.AllTitles() {
			n := Normalize(field)
			if n == "" {
				continue
			}
			var sc int
			switch {
			case n == qn:
				sc = 1000
			case strings.HasPrefix(n, qn):
				diff := len(n) - len(qn)
				if diff > 100 {
					diff = 100
				}
				sc = 800 - diff
			case len(n) >= 3 && strings.HasPrefix(qn, n):
				diff := len(qn) - len(n)
				if diff > 100 {
					diff = 100
				}
				sc = 700 - diff
			case strings.Contains(n, qn):
				pos := strings.Index(n, qn)
				if pos > 100 {
					pos = 100
				}
				sc = 600 - pos
			case len(words) > 1 && containsAll(n, words):
				sc = 400
			}
			if sc > best {
				best = sc
			}
		}
		if best > 0 {
			hits = append(hits, scored{score: best, entry: e})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return strings.ToLower(hits[i].entry.Title) < strings.ToLower(hits[j].entry.Title)
	})
	out := make([]Entry, len(hits))
	for i, h := range hits {
		out[i] = h.entry
	}
	return out
}

// FilterByLetter filters catalog entries by A-Z initial or '#' for non-letters.
func FilterByLetter(entries []Entry, letter rune) []Entry {
	if letter == 0 {
		return entries
	}
	upper := unicode.ToUpper(letter)
	var out []Entry
	for _, e := range entries {
		t := strings.TrimSpace(e.Title)
		if t == "" {
			t = strings.TrimSpace(e.Name)
		}
		if t == "" {
			continue
		}
		first := unicode.ToUpper([]rune(t)[0])
		if upper == '#' {
			if first < 'A' || first > 'Z' {
				out = append(out, e)
			}
		} else if first == upper {
			out = append(out, e)
		}
	}
	return out
}

// MatchCovers finds all catalog entries with cover artwork whose Folder() is an
// ancestor folder (or exact match) of any of the given remote file or folder paths.
func MatchCovers(entries []Entry, remotePaths []string) map[string]Entry {
	return matchFolders(entries, remotePaths, true)
}

// MatchFolders finds all catalog entries whose Folder() is an ancestor folder
// (or exact match) of any of the given remote file or folder paths.
func MatchFolders(entries []Entry, remotePaths []string) map[string]Entry {
	return matchFolders(entries, remotePaths, false)
}

func matchFolders(entries []Entry, remotePaths []string, requireImage bool) map[string]Entry {
	byFolder := make(map[string]Entry, len(entries))
	byFolderLower := make(map[string]Entry, len(entries))
	for _, e := range entries {
		if requireImage && strings.TrimSpace(e.Image) == "" {
			continue
		}
		f := strings.Trim(e.Folder(), "/")
		if f == "" {
			continue
		}
		byFolder[f] = e
		byFolderLower[strings.ToLower(f)] = e
	}

	matched := make(map[string]Entry)
	for _, rp := range remotePaths {
		segs := paths.SplitRemote(rp)
		// Walk prefixes from root down to full path
		for l := 1; l <= len(segs); l++ {
			cand := strings.Join(segs[:l], "/")
			if e, ok := byFolder[cand]; ok {
				matched[cand] = e
				continue
			}
			if e, ok := byFolderLower[strings.ToLower(cand)]; ok {
				matched[cand] = e
			}
		}
	}
	return matched
}

// CoverFilename picks the cover filename (defaulting to "cover.jpg").
func CoverFilename(imageURL string) string {
	u, err := url.Parse(imageURL)
	if err == nil {
		ext := strings.ToLower(path.Ext(u.Path))
		switch ext {
		case ".jpg", ".jpeg", ".png", ".webp":
			if ext == ".jpeg" {
				ext = ".jpg"
			}
			return "cover" + ext
		}
	}
	return "cover.jpg"
}

// FetchCoverBytes downloads a cover image (using local cache first).
func FetchCoverBytes(ctx context.Context, entry Entry) ([]byte, string, error) {
	if strings.TrimSpace(entry.Image) == "" {
		return nil, "", i18n.Error("the anime has no cover URL in the catalog")
	}
	filename := CoverFilename(entry.Image)
	cacheFile := filepath.Join(config.CoversCacheDir(), fmt.Sprintf("%d%s", entry.ID, path.Ext(filename)))
	data, err := fetchImageCached(ctx, entry.Image, cacheFile)
	if err != nil {
		return nil, "", err
	}
	return data, filename, nil
}

// LargeImageURL returns the bigger rendition of artwork on a known CDN, for
// covers drawn as real images: MyAnimeList ".../38319.jpg" → ".../38319l.jpg"
// (424×600 instead of 225×318) and AniList "/cover/medium/" →
// "/cover/large/" (~460×650). ok is false for other URLs.
func LargeImageURL(imageURL string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(imageURL))
	if err != nil {
		return "", false
	}
	switch {
	case u.Host == "cdn.myanimelist.net" && strings.HasPrefix(u.Path, "/images/"):
		ext := path.Ext(u.Path)
		base := strings.TrimSuffix(u.Path, ext)
		if ext == "" || base == "" || base[len(base)-1] < '0' || base[len(base)-1] > '9' {
			return "", false // already a sized variant (…l.jpg, …t.jpg)
		}
		u.Path = base + "l" + ext
		return u.String(), true
	case strings.HasSuffix(u.Host, "anilist.co") && strings.Contains(u.Path, "/cover/medium/"):
		u.Path = strings.Replace(u.Path, "/cover/medium/", "/cover/large/", 1)
		return u.String(), true
	}
	return "", false
}

// FetchCoverBytesLarge is FetchCoverBytes preferring the LargeImageURL
// rendition (cached apart), falling back to the catalog image.
func FetchCoverBytesLarge(ctx context.Context, entry Entry) ([]byte, string, error) {
	if large, ok := LargeImageURL(entry.Image); ok {
		filename := CoverFilename(entry.Image)
		cacheFile := filepath.Join(config.CoversCacheDir(), fmt.Sprintf("%d-l%s", entry.ID, path.Ext(filename)))
		if data, err := fetchImageCached(ctx, large, cacheFile); err == nil {
			return data, filename, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
	}
	return FetchCoverBytes(ctx, entry)
}

// FetchImageURL downloads artwork that has no catalog entry (e.g. a
// MyAnimeList main_picture) through the same on-disk cover cache, keyed by
// a hash of the URL so it never collides with catalog IDs.
func FetchImageURL(ctx context.Context, imageURL string) ([]byte, error) {
	if strings.TrimSpace(imageURL) == "" {
		return nil, i18n.Error("empty cover URL")
	}
	sum := sha256.Sum256([]byte(imageURL))
	name := "url-" + hex.EncodeToString(sum[:10]) + path.Ext(CoverFilename(imageURL))
	return fetchImageCached(ctx, imageURL, filepath.Join(config.CoversCacheDir(), name))
}

// FetchCoverURL is FetchImageURL for a cover, in its bigger rendition when
// large is set and there is one. It also gives the file name to save it as.
func FetchCoverURL(ctx context.Context, imageURL string, large bool) (data []byte, filename string, err error) {
	if large {
		if big, ok := LargeImageURL(imageURL); ok {
			if data, err := FetchImageURL(ctx, big); err == nil {
				return data, CoverFilename(big), nil
			}
			if err := ctx.Err(); err != nil {
				return nil, "", err
			}
		}
	}
	data, err = FetchImageURL(ctx, imageURL)
	return data, CoverFilename(imageURL), err
}

// imageClient downloads artwork (shared, so covers reuse connections).
var imageClient = &http.Client{Timeout: 20 * time.Second}

func fetchImageCached(ctx context.Context, imageURL, cacheFile string) ([]byte, error) {
	if data, err := os.ReadFile(cacheFile); err == nil && len(data) > 0 {
		return data, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imageURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "AniCLI/1.0")
	resp, err := imageClient.Do(req)
	if err != nil {
		return nil, i18n.Errorf("download cover: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, i18n.Errorf("cover HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 20*1024*1024))
	if err != nil {
		return nil, i18n.Errorf("read cover: %w", err)
	}
	if len(data) == 0 {
		return nil, i18n.Error("empty cover")
	}
	writeCacheAtomic(cacheFile, data)
	return data, nil
}

// writeCacheAtomic stores data via a temp file + rename, so concurrent
// readers (the TUI cover panel while a download embeds the same cover) never
// see a half-written file. Cache failures are non-fatal.
func writeCacheAtomic(cacheFile string, data []byte) {
	dir := filepath.Dir(cacheFile)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(cacheFile)+".*.tmp")
	if err != nil {
		return
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(tmp.Name(), cacheFile) != nil {
		_ = os.Remove(tmp.Name())
	}
}

func normalizedWords(q string) []string {
	fields := strings.Fields(q)
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if nw := Normalize(f); nw != "" {
			out = append(out, nw)
		}
	}
	return out
}

func containsAll(haystack string, words []string) bool {
	for _, w := range words {
		if !strings.Contains(haystack, w) {
			return false
		}
	}
	return true
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func nestedVal(m map[string]any, keys ...string) any {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok || mm == nil {
			return nil
		}
		cur = mm[k]
	}
	return cur
}

func nestedStr(m map[string]any, keys ...string) string {
	s, _ := nestedVal(m, keys...).(string)
	return s
}

func extractJikanAltTitles(jikan map[string]any, primaryTitle, name string) []string {
	if jikan == nil {
		return nil
	}
	seen := make(map[string]struct{}, 8)
	if pt := strings.TrimSpace(primaryTitle); pt != "" {
		seen[pt] = struct{}{}
	}
	if nm := strings.TrimSpace(name); nm != "" {
		seen[nm] = struct{}{}
	}
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if _, dup := seen[s]; dup {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	add(nestedStr(jikan, "title"))
	add(nestedStr(jikan, "title_english"))
	add(nestedStr(jikan, "title_japanese"))
	if syns, ok := jikan["title_synonyms"].([]any); ok {
		for _, raw := range syns {
			if s, ok := raw.(string); ok {
				add(s)
			}
		}
	}
	if titles, ok := jikan["titles"].([]any); ok {
		for _, raw := range titles {
			if obj, ok := raw.(map[string]any); ok {
				if s, ok := obj["title"].(string); ok {
					add(s)
				}
			}
		}
	}
	return out
}

func asInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		if err == nil {
			return parsed, true
		}
		return 0, false
	default:
		return 0, false
	}
}

func nestedInt64Ptr(m map[string]any, keys ...string) *int64 {
	v, ok := asInt64(nestedVal(m, keys...))
	if !ok {
		return nil
	}
	return &v
}

func nestedFloat64Ptr(m map[string]any, keys ...string) *float64 {
	v, ok := nestedVal(m, keys...).(float64)
	if !ok {
		return nil
	}
	return &v
}
