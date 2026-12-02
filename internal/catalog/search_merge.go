package catalog

import (
	"strings"
)

// ServerHit mirrors anitsu.SearchResult without creating an import cycle.
type ServerHit struct {
	Name string
	Path string
	Kind string
}

// UnifiedHit is a deduplicated search result combining local catalog metadata
// and Anitsu Cloud `/api/search` hits (exact/matching first, approximate last).
type UnifiedHit struct {
	MALID    int64
	Name     string
	Path     string
	Kind     string // e.g. "anime", "manga", "filme", etc.
	Year     *int64
	Score    *float64
	Episodes *int64
	Approx   bool // true for fuzzy server hits that did not pass Matches()
}

// MergeSearch combines ranked local catalog hits with Anitsu server search
// results, preserving AniGUI's exact-before-approximate behavior while removing
// duplicates across sources.
func MergeSearch(query string, localHits []Entry, serverHits []ServerHit) []UnifiedHit {
	if strings.TrimSpace(query) == "" {
		return nil
	}

	// Index local catalog hits by normalized lowercase folder path so we can
	// enrich matched server hits with year/score/episodes metadata.
	localByPath := make(map[string]Entry, len(localHits))
	for _, e := range localHits {
		k := normFolderKey(e.Folder())
		if k != "" {
			localByPath[k] = e
		}
	}

	seen := make(map[string]struct{}, len(localHits)+len(serverHits))
	var exact []UnifiedHit
	var approx []UnifiedHit

	// 1. Ranked local catalog matches first (accent/punctuation-insensitive,
	//    best ranking for anime titles like "re:zero").
	for _, e := range localHits {
		p := strings.Trim(e.Folder(), "/")
		k := normFolderKey(p)
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		title := e.Title
		if strings.TrimSpace(title) == "" {
			title = e.Name
		}
		exact = append(exact, UnifiedHit{
			MALID:    e.MALID,
			Name:     title,
			Path:     p,
			Kind:     "anime",
			Year:     e.Year,
			Score:    e.Score,
			Episodes: e.Episodes,
			Approx:   false,
		})
	}

	// 2. Server hits: matched non-duplicate folders (e.g. Mangás, Filmes, OVAs,
	//    recent uploads not yet in Jikan cache) go into exact; remaining fuzzy
	//    server hits go into approx.
	for _, r := range serverHits {
		p := strings.Trim(r.Path, "/")
		k := normFolderKey(p)
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		kind := strings.TrimSpace(r.Kind)
		if kind == "" {
			kind = "pasta"
		}
		hit := UnifiedHit{
			Name: strings.TrimSpace(r.Name),
			Path: p,
			Kind: kind,
		}
		if hit.Name == "" {
			hit.Name = p
		}
		if e, ok := localByPath[k]; ok {
			hit.MALID = e.MALID
			hit.Year = e.Year
			hit.Score = e.Score
			hit.Episodes = e.Episodes
		}
		if Matches(r.Name, query) || Matches(r.Path, query) {
			exact = append(exact, hit)
		} else {
			hit.Approx = true
			approx = append(approx, hit)
		}
	}

	return append(exact, approx...)
}

func normFolderKey(p string) string {
	return strings.ToLower(strings.Trim(strings.TrimSpace(p), "/"))
}
