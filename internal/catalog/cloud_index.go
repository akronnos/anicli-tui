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
	cloudIndexMaxCalls   = 150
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

const cloudFoldersSchemaVersion = 1

func LoadCloudFoldersCache(maxAge time.Duration) ([]Entry, bool) {
	raw, err := os.ReadFile(config.CloudFoldersCachePath())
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

func SaveCloudFoldersCache(entries []Entry) error {
	data, err := json.Marshal(cloudFoldersCache{
		Version:   cloudFoldersSchemaVersion,
		FetchedAt: time.Now().Unix(),
		Entries:   entries,
	})
	if err != nil {
		return err
	}
	return config.WriteFileSecure(config.CloudFoldersCachePath(), data)
}

// FetchCloudFolders scans top-level anime categories and alphabetical/seasonal
// bucket folders directly on Anitsu Cloud so MAL matching can find newly added
// anime, movies, and OVAs that are not yet indexed by the external Jikan worker.
func FetchCloudFolders(ctx context.Context, forceRefresh bool, listFn CloudListFunc) ([]Entry, error) {
	if !forceRefresh {
		if cached, ok := LoadCloudFoldersCache(CloudFoldersCacheTTL); ok {
			return cached, nil
		}
	}
	if listFn == nil {
		if stale, ok := LoadCloudFoldersCache(0); ok {
			return stale, nil
		}
		return nil, nil
	}

	scanCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	rootItems, err := listFn(scanCtx, "")
	if err != nil {
		if stale, ok := LoadCloudFoldersCache(0); ok {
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
		if isNonAnimeRootCategory(it.Name) {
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

	// Breadth-first scan by depth (depth 1: categories like Animes/Filmes;
	// depth 2: bucket dirs like Animes/Letra R, Animes/0-9; depth 3: sub-buckets
	// like Animes/Temporada/2026). Actual anime folders are NEVER descended into.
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
		_ = SaveCloudFoldersCache(entries)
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
	return strings.HasPrefix(n, "manga") || strings.HasPrefix(n, "lightnovel")
}

// IsBucketFolderName reports whether a folder directly inside a top-level
// category (e.g. inside "Animes/" or "Filmes/") is a grouping container like
// "0-9", "Letra R", "A", "Em Lançamento", or "2025" rather than an anime title.
func IsBucketFolderName(name string) bool {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	normed := Normalize(trimmed)

	// Single letter / symbol bucket: "#", "A".."Z"
	runes := []rune(trimmed)
	if len(runes) == 1 && (runes[0] == '#' || unicode.IsLetter(runes[0])) {
		return true
	}

	// Range / numeric buckets: "0-9", "0 - 9", "A-Z", "A - F", etc.
	switch normed {
	case "09", "az", "0z", "numeros", "simbolos",
		"animes", "filmes", "movies", "ovas", "ova", "especiais", "specials",
		"lancamentos", "emlancamento", "emandamento", "temporada", "temporadas",
		"novos", "recentes", "outros", "dublados", "dublado", "legendados", "legendado",
		"completos", "completo", "colecao", "colecoes", "classicos", "donghua", "donghuas",
		"bluray", "bd", "4k", "1080p", "720p":
		return true
	}

	// "Letra A", "Letra B", "Letra #", "Letra 0-9"
	if strings.HasPrefix(lower, "letra ") || strings.HasPrefix(lower, "letras ") {
		return true
	}

	// Year buckets: "2024", "2025", "2026"
	if len(trimmed) == 4 && isAllDigits(trimmed) && (strings.HasPrefix(trimmed, "19") || strings.HasPrefix(trimmed, "20")) {
		return true
	}

	// Seasonal/category prefixes: "Temporada 2025", "Animes 2025", "Em Lançamento ..."
	for _, pref := range []string{
		"temporada ", "season ", "em lancamento", "em lançamento",
		"em andamento", "lancamentos ", "lançamentos ", "animes ", "filmes ",
	} {
		if strings.HasPrefix(lower, pref) {
			return true
		}
	}

	return false
}

func isAllDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return len(s) > 0
}
