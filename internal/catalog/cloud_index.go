package catalog

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"anicli-tui/internal/config"
	"anicli-tui/internal/paths"
)

const (
	CloudFoldersCacheTTL = 2 * time.Hour
	cloudIndexMaxCalls   = 500
	cloudIndexWorkers    = 6
)

// CloudDirItem is a minimal directory entry returned by an Anitsu listing callback,
// avoiding an import cycle between catalog and anitsu.
type CloudDirItem struct {
	Name        string
	IsDirectory bool
}

// CloudListFunc lists entries directly inside remotePath on Anitsu Cloud.
type CloudListFunc func(ctx context.Context, remotePath string) ([]CloudDirItem, error)

type cloudFoldersCache struct {
	Version   int     `json:"version,omitempty"`
	FetchedAt int64   `json:"fetched_at"`
	Entries   []Entry `json:"entries"`
}

const cloudFoldersSchemaVersion = 2

func LoadCloudFoldersCache(maxAge time.Duration) ([]Entry, bool) {
	return loadFolderIndexCache(config.CloudFoldersCachePath(), maxAge)
}

func SaveCloudFoldersCache(entries []Entry) error {
	return saveFolderIndexCache(config.CloudFoldersCachePath(), entries)
}

func LoadCloudOSTFoldersCache(maxAge time.Duration) ([]Entry, bool) {
	return loadFolderIndexCache(config.CloudOSTFoldersCachePath(), maxAge)
}

func SaveCloudOSTFoldersCache(entries []Entry) error {
	return saveFolderIndexCache(config.CloudOSTFoldersCachePath(), entries)
}

func loadFolderIndexCache(cachePath string, maxAge time.Duration) ([]Entry, bool) {
	raw, err := os.ReadFile(cachePath)
	if err != nil {
		return nil, false
	}
	var c cloudFoldersCache
	if err := json.Unmarshal(raw, &c); err != nil || len(c.Entries) == 0 {
		return nil, false
	}
	if maxAge > 0 && c.Version < cloudFoldersSchemaVersion {
		return nil, false
	}
	if maxAge > 0 && time.Since(time.Unix(c.FetchedAt, 0)) > maxAge {
		return nil, false
	}
	return c.Entries, true
}

func saveFolderIndexCache(cachePath string, entries []Entry) error {
	data, err := json.Marshal(cloudFoldersCache{
		Version:   cloudFoldersSchemaVersion,
		FetchedAt: time.Now().Unix(),
		Entries:   entries,
	})
	if err != nil {
		return err
	}
	return config.WriteFileSecure(cachePath, data)
}

// FetchCloudFolders scans top-level anime categories and alphabetical/seasonal
// bucket folders directly on Anitsu Cloud so MAL matching can find newly added
// anime, movies, and OVAs that are not yet indexed by the external Jikan worker.
func FetchCloudFolders(ctx context.Context, forceRefresh bool, listFn CloudListFunc) ([]Entry, error) {
	return fetchCategoryFolders(ctx, forceRefresh, listFn, config.CloudFoldersCachePath(), func(rootName string) bool {
		return !isNonAnimeRootCategory(rootName)
	})
}

// FetchCloudOSTFolders scans top-level OST/music categories (e.g. "OSTs", "Músicas",
// "Soundtracks") directly on Anitsu Cloud and caches them separately for optional
// OST downloads alongside anime transfers.
func FetchCloudOSTFolders(ctx context.Context, forceRefresh bool, listFn CloudListFunc) ([]Entry, error) {
	return fetchCategoryFolders(ctx, forceRefresh, listFn, config.CloudOSTFoldersCachePath(), isOSTRootCategory)
}

func fetchCategoryFolders(
	ctx context.Context,
	forceRefresh bool,
	listFn CloudListFunc,
	cachePath string,
	acceptRoot func(name string) bool,
) ([]Entry, error) {
	if !forceRefresh {
		if cached, ok := loadFolderIndexCache(cachePath, CloudFoldersCacheTTL); ok {
			return cached, nil
		}
	}
	if listFn == nil {
		if stale, ok := loadFolderIndexCache(cachePath, 0); ok {
			return stale, nil
		}
		return nil, nil
	}

	scanCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()

	rootItems, err := listFn(scanCtx, "")
	if err != nil {
		if stale, ok := loadFolderIndexCache(cachePath, 0); ok {
			return stale, nil
		}
		return nil, err
	}

	type dirTask struct {
		path  string
		depth int
	}

	var queue []dirTask
	for _, it := range rootItems {
		if !it.IsDirectory || strings.TrimSpace(it.Name) == "" {
			continue
		}
		if !acceptRoot(it.Name) {
			continue
		}
		queue = append(queue, dirTask{path: strings.Trim(it.Name, "/"), depth: 1})
	}

	var (
		mu      sync.Mutex
		entries []Entry
		seen    = make(map[string]struct{}, 1024)
		calls   atomic.Int32
	)
	calls.Store(1) // root listing

	addEntry := func(parentPath, name string) {
		folder := paths.JoinRemote(parentPath, name)
		key := normFolderKey(folder)
		if key == "" {
			return
		}
		mu.Lock()
		if _, dup := seen[key]; !dup {
			seen[key] = struct{}{}
			entries = append(entries, Entry{
				Name:  name,
				Path:  parentPath,
				Title: name,
			})
		}
		mu.Unlock()
	}

	// Breadth-first scan by depth (depth 1: categories like Animes/Filmes/OSTs;
	// depth 2: bucket dirs like Letra R, 0-9; depth 3: sub-buckets). Actual
	// item folders are NEVER descended into.
	for len(queue) > 0 && scanCtx.Err() == nil {
		level := queue
		queue = nil

		var nextMu sync.Mutex
		var nextQueue []dirTask

		sem := make(chan struct{}, cloudIndexWorkers)
		var wg sync.WaitGroup

		for _, task := range level {
			if scanCtx.Err() != nil {
				break
			}
			if int(calls.Add(1)) > cloudIndexMaxCalls {
				break
			}
			wg.Add(1)
			sem <- struct{}{}
			go func(t dirTask) {
				defer wg.Done()
				defer func() { <-sem }()

				items, lerr := listFn(scanCtx, t.path)
				if lerr != nil {
					return
				}
				for _, child := range items {
					if !child.IsDirectory || strings.TrimSpace(child.Name) == "" {
						continue
					}
					if t.depth < 3 && IsBucketFolderName(child.Name) {
						nextMu.Lock()
						nextQueue = append(nextQueue, dirTask{
							path:  paths.JoinRemote(t.path, child.Name),
							depth: t.depth + 1,
						})
						nextMu.Unlock()
						continue
					}
					addEntry(t.path, child.Name)
				}
			}(task)
		}
		wg.Wait()
		queue = nextQueue
	}

	if len(entries) > 0 {
		_ = saveFolderIndexCache(cachePath, entries)
	}
	return entries, nil
}

// MergeEntries combines primary (Jikan catalog) entries with supplemental
// entries (such as live Anitsu Cloud folders), preserving primary metadata and
// deduplicating by normalized folder path.
func MergeEntries(primary, extra []Entry) []Entry {
	if len(extra) == 0 {
		return primary
	}
	seen := make(map[string]struct{}, len(primary)+len(extra))
	out := make([]Entry, 0, len(primary)+len(extra))
	for _, e := range primary {
		k := normFolderKey(e.Folder())
		if k != "" {
			seen[k] = struct{}{}
		}
		out = append(out, e)
	}
	for _, e := range extra {
		k := normFolderKey(e.Folder())
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, e)
	}
	return out
}

func isOSTRootCategory(name string) bool {
	n := Normalize(name)
	switch n {
	case "ost", "osts", "soundtrack", "soundtracks", "musica", "musicas", "music":
		return true
	}
	return strings.HasPrefix(n, "ost")
}

func isNonAnimeRootCategory(name string) bool {
	n := Normalize(name)
	switch n {
	case "manga", "mangas", "hq", "hqs", "comic", "comics",
		"novel", "novels", "lightnovel", "lightnovels",
		"livro", "livros", "book", "books",
		"musica", "musicas", "music", "ost", "osts", "soundtrack", "soundtracks",
		"jogo", "jogos", "game", "games", "visualnovel", "visualnovels",
		"wallpaper", "wallpapers", "imagem", "imagens", "artbook", "artbooks",
		"dorama", "doramas", "liveaction":
		return true
	}
	return strings.HasPrefix(n, "manga") || strings.HasPrefix(n, "lightnovel") || isOSTRootCategory(name)
}

// MatchOSTEntries finds OST entries from ostIndex that match the given anime
// title variants (folder name, display title, alt titles). Uses exact stripped
// matching or safe word-boundary prefix matching to avoid false positives.
func MatchOSTEntries(ostIndex []Entry, titleVariants []string) []Entry {
	if len(ostIndex) == 0 || len(titleVariants) == 0 {
		return nil
	}
	exactTargets := make(map[string]struct{}, len(titleVariants)*2)
	var prefixWords [][]string

	for _, t := range titleVariants {
		cleaned := StripOSTSuffixes(t)
		if nk := Normalize(cleaned); nk != "" {
			exactTargets[nk] = struct{}{}
		}
		if base := StripSeasonMarkers(cleaned); base != "" {
			if bk := Normalize(base); bk != "" {
				exactTargets[bk] = struct{}{}
			}
		}
		if orig := Normalize(t); orig != "" {
			exactTargets[orig] = struct{}{}
		}
		ws := ostNormWords(cleaned)
		if len(ws) >= 2 && joinedOSTWordLen(ws) >= 8 {
			prefixWords = append(prefixWords, ws)
		}
	}

	seen := make(map[string]struct{}, 4)
	var matched []Entry
	for _, e := range ostIndex {
		key := normFolderKey(e.Folder())
		if key == "" {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		candName := StripOSTSuffixes(e.Name)
		candBase := StripSeasonMarkers(candName)
		candNorm := Normalize(candName)
		candBaseNorm := Normalize(candBase)
		if candNorm == "" && candBaseNorm == "" {
			continue
		}
		hit := false
		if _, ok := exactTargets[candNorm]; ok {
			hit = true
		} else if _, ok := exactTargets[candBaseNorm]; ok && candBaseNorm != "" {
			hit = true
		} else if _, ok := exactTargets[Normalize(e.Name)]; ok {
			hit = true
		} else {
			candWords := ostNormWords(candName)
			for _, tw := range prefixWords {
				if len(candWords) >= len(tw) && ostWordPrefix(candWords, tw) {
					hit = true
					break
				}
			}
		}
		if hit {
			seen[key] = struct{}{}
			matched = append(matched, e)
		}
	}
	return matched
}

// StripOSTSuffixes removes trailing bracket tags and common soundtrack markers
// (e.g. "[FLAC]", "(2016)", "Original Soundtrack", "OST", "Complete Collection").
func StripOSTSuffixes(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Strip bracket/paren groups iteratively from ends and inline tags.
	for _, openClose := range [][2]byte{{'[', ']'}, {'(', ')'}} {
		for {
			start := strings.IndexByte(s, openClose[0])
			if start < 0 {
				break
			}
			end := strings.IndexByte(s[start:], openClose[1])
			if end < 0 {
				break
			}
			s = strings.TrimSpace(s[:start] + " " + s[start+end+1:])
		}
	}
	suffixes := []string{
		"original soundtrack complete",
		"original soundtracks",
		"original soundtrack",
		"complete song collection",
		"complete soundtrack",
		"theme song collection",
		"theme songs",
		"character song collection",
		"character songs",
		"vocal collection",
		"vocal album",
		"soundtrack collection",
		"soundtracks",
		"soundtrack",
		"ost complete",
		"complete",
		"osts",
		"ost",
		"trilha sonora",
		"bgm",
	}
	for iter := 0; iter < 4; iter++ {
		changed := false
		lower := strings.ToLower(strings.TrimRight(s, " -:_–—/"))
		for _, suf := range suffixes {
			if strings.HasSuffix(lower, " "+suf) || strings.HasSuffix(lower, "-"+suf) || strings.HasSuffix(lower, "_"+suf) {
				cut := len(lower) - len(suf)
				cand := strings.TrimSpace(strings.TrimRight(s[:cut], " -:_–—/"))
				if len(Normalize(cand)) >= 4 {
					s = cand
					changed = true
					break
				}
			}
		}
		if !changed {
			break
		}
	}
	return strings.TrimSpace(s)
}

func ostNormWords(s string) []string {
	fields := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if nf := Normalize(f); nf != "" {
			out = append(out, nf)
		}
	}
	return out
}

func joinedOSTWordLen(words []string) int {
	n := 0
	for _, w := range words {
		n += len(w)
	}
	return n
}

func ostWordPrefix(full, prefix []string) bool {
	if len(prefix) == 0 || len(prefix) > len(full) {
		return false
	}
	for i := range prefix {
		if full[i] != prefix[i] {
			return false
		}
	}
	return true
}

// IsBucketFolderName reports whether a folder directly inside a top-level
// category (e.g. inside "Animes/" or "Filmes/") is a grouping container like
// "0-9", "Letra R", "A", "Em Lançamento", or "2025" rather than an anime title.
func IsBucketFolderName(name string) bool {
	return paths.IsBucketFolderName(name)
}
