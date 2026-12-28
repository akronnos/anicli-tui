package catalog

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"anicli-tui/internal/config"
	"anicli-tui/internal/paths"
)

const (
	CloudFoldersCacheTTL = 2 * time.Hour
	cloudFolderKept      = 7 * 24 * time.Hour // of one whose stamp is the same
	cloudIndexMaxCalls   = 500
	cloudIndexWorkers    = 6
)

// CloudDirItem is a minimal directory entry returned by an Anitsu listing callback,
// avoiding an import cycle between catalog and anitsu.
type CloudDirItem struct {
	Name        string
	IsDirectory bool
	Stamp       string // of a folder: another one once something in it is, or "" (anitsu.FileInfo.Stamp)
}

// CloudListFunc lists entries directly inside remotePath on Anitsu Cloud.
type CloudListFunc func(ctx context.Context, remotePath string) ([]CloudDirItem, error)

type cloudFoldersCache struct {
	Version   int      `json:"version,omitempty"`
	FetchedAt int64    `json:"fetched_at"`
	Entries   []Entry  `json:"entries"`
	Missing   []string `json:"missing,omitempty"` // folders that the cloud didn't list

	// Listed are the folders with nothing but Entries in them.
	Listed map[string]folderListed `json:"listed,omitempty"`
}

type folderListed struct {
	Stamp string `json:"stamp"`
	At    int64  `json:"at"`
}

// has reports whether it is known what is in dir, which has that stamp now.
func (c cloudFoldersCache) has(dir, stamp string) bool {
	l, ok := c.Listed[dir]
	age := time.Since(time.Unix(l.At, 0))
	return ok && stamp != "" && l.Stamp == stamp && age >= 0 && age < cloudFolderKept
}

// Those before 3 don't tell what is missing in them.
const cloudFoldersSchemaVersion = 3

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
	c, ok := readFolderIndex(cachePath, maxAge)
	return c.Entries, ok
}

func readFolderIndex(cachePath string, maxAge time.Duration) (c cloudFoldersCache, ok bool) {
	raw, err := os.ReadFile(cachePath)
	if err != nil {
		return c, false
	}
	if err := json.Unmarshal(raw, &c); err != nil || len(c.Entries) == 0 {
		return cloudFoldersCache{}, false
	}
	if maxAge > 0 && (c.Version < cloudFoldersSchemaVersion || time.Since(time.Unix(c.FetchedAt, 0)) > maxAge) {
		return cloudFoldersCache{}, false
	}
	return c, true
}

func saveFolderIndexCache(cachePath string, entries []Entry) error {
	return writeFolderIndex(cachePath, cloudFoldersCache{FetchedAt: time.Now().Unix(), Entries: entries})
}

func writeFolderIndex(cachePath string, c cloudFoldersCache) error {
	c.Version = cloudFoldersSchemaVersion
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return config.WriteFileSecure(cachePath, data)
}

// FetchCloudFolders scans top-level anime categories and alphabetical/seasonal
// bucket folders directly on Anitsu Cloud so MAL matching can find newly added
// anime, movies, and OVAs that are not yet indexed by the external Jikan worker.
//
// Folders that the cloud didn't list are asked for the next time. It is only an
// error if there are none at all.
func FetchCloudFolders(ctx context.Context, forceRefresh bool, listFn CloudListFunc) ([]Entry, error) {
	entries, err := fetchCategoryFolders(ctx, forceRefresh, listFn, config.CloudFoldersCachePath(), func(rootName string) bool {
		return !isNonAnimeRootCategory(rootName)
	})
	if len(entries) > 0 {
		err = nil
	}
	return entries, err
}

// FetchCloudOSTFolders scans top-level OST/music categories (e.g. "OSTs", "Músicas",
// "Soundtracks") directly on Anitsu Cloud and caches them separately for optional
// OST downloads alongside anime transfers. What there is comes with an error
// too, if the cloud didn't list all of them.
func FetchCloudOSTFolders(ctx context.Context, forceRefresh bool, listFn CloudListFunc) ([]Entry, error) {
	return fetchCategoryFolders(ctx, forceRefresh, listFn, config.CloudOSTFoldersCachePath(), isOSTRootCategory)
}

// cloudIndexTime is enough for the cloud to make the scan wait once for the
// next minute.
const cloudIndexTime = 2 * time.Minute

func fetchCategoryFolders(
	ctx context.Context,
	forceRefresh bool,
	listFn CloudListFunc,
	cachePath string,
	acceptRoot func(name string) bool,
) ([]Entry, error) {
	index, fresh := readFolderIndex(cachePath, CloudFoldersCacheTTL)
	if forceRefresh || !fresh {
		index, _ = readFolderIndex(cachePath, 0)
		fresh = false
	}
	if listFn == nil || fresh && len(index.Missing) == 0 {
		return index.Entries, nil
	}

	scanCtx, cancel := context.WithTimeout(ctx, cloudIndexTime)
	defer cancel()

	// The folders to list, each as deep as its path is long: categories like
	// Animes/Filmes/OSTs, bucket dirs like Letra R or 0-9, and sub-buckets.
	// Those of the items themselves are never listed.
	type folder struct{ dir, stamp string }
	var queue []folder
	if fresh { // only what is missing in it
		for _, dir := range index.Missing {
			queue = append(queue, folder{dir: dir})
		}
		index.Missing = nil
	} else {
		rootItems, err := listFn(scanCtx, "")
		if err != nil {
			return index.Entries, err
		}
		for _, it := range rootItems {
			if it.IsDirectory && strings.TrimSpace(it.Name) != "" && acceptRoot(it.Name) {
				queue = append(queue, folder{strings.Trim(it.Name, "/"), it.Stamp})
			}
		}
	}
	before := index
	if !fresh {
		index = cloudFoldersCache{FetchedAt: time.Now().Unix()}
	}
	listed := make(map[string]folderListed, len(before.Listed))
	if fresh {
		maps.Copy(listed, before.Listed)
	}
	index.Listed = listed

	var (
		mu       sync.Mutex
		firstErr error
		seen     = make(map[string]bool, 1024)
	)
	add := func(e Entry) {
		if key := normFolderKey(e.Folder()); key != "" && !seen[key] {
			seen[key] = true
			index.Entries = append(index.Entries, e)
		}
	}
	for _, e := range index.Entries {
		seen[normFolderKey(e.Folder())] = true
	}
	asBefore := func(dir string) { // what was in it the last time
		for _, e := range before.Entries {
			if e.Path == dir || strings.HasPrefix(e.Path, dir+"/") {
				add(e)
			}
		}
	}
	for calls := 0; len(queue) > 0; {
		level := queue
		queue = nil
		sem := make(chan struct{}, cloudIndexWorkers)
		var wg sync.WaitGroup
		for _, f := range level {
			dir := f.dir
			if !forceRefresh && before.has(dir, f.stamp) {
				mu.Lock()
				listed[dir] = before.Listed[dir]
				asBefore(dir)
				mu.Unlock()
				continue
			}
			if calls++; calls > cloudIndexMaxCalls {
				break
			}
			sem <- struct{}{}
			wg.Go(func() {
				defer func() { <-sem }()
				items, err := listFn(scanCtx, dir)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					firstErr = cmp.Or(firstErr, err)
					index.Missing = append(index.Missing, dir)
					asBefore(dir)
					return
				}
				only := true
				for _, child := range items {
					switch {
					case !child.IsDirectory || strings.TrimSpace(child.Name) == "":
					case strings.Count(dir, "/") < 2 && IsBucketFolderName(child.Name):
						only = false
						queue = append(queue, folder{paths.JoinRemote(dir, child.Name), child.Stamp})
					default:
						add(Entry{Name: child.Name, Path: dir, Title: child.Name})
					}
				}
				if only && f.stamp != "" {
					listed[dir] = folderListed{Stamp: f.stamp, At: time.Now().Unix()}
				}
			})
		}
		wg.Wait()
	}

	if len(index.Entries) > 0 {
		_ = writeFolderIndex(cachePath, index)
	}
	return index.Entries, firstErr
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
