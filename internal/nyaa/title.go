package nyaa

import (
	"path/filepath"
	"regexp"
	"strings"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/paths"
)

var (
	reLeadingTag   = regexp.MustCompile(`^\s*(?:\[[^\]]+\]|\([^\)]+\))\s*`)
	reTrailingTag  = regexp.MustCompile(`\s*(?:\[[^\]]*\]|\([^\)]*\))\s*$`)
	reCRC32Bracket = regexp.MustCompile(`(?i)\[[0-9a-f]{8}\]`)
	reSeasonEpEnd  = regexp.MustCompile(`(?i)(?:\s+-\s*(?:ep(?:isode)?\.?\s*)?\d+(?:\s*[-~]\s*\d+)?(?:v\d+)?(?:\s+(?:end|final))?|\s+(?:s\d{1,2}e\d{1,3}(?:\s*[-~]\s*e?\d{1,3})?|ep(?:isode)?\.?\s*\d+(?:\s*[-~]\s*\d+)?|\d{1,3}\s*[-~]\s*\d{1,3}|batch|complete(?:\s+series)?))\s*$`)
	reTechSuffix   = regexp.MustCompile(`(?i)\s+(?:2160p|1080p|720p|480p|4k|bdrip|bd-?rip|bluray|blu-ray|web-?dl|webrip|hdtv|dvdrip|hevc|x265|h\.?265|x264|h\.?264|av1|10-?bit|8-?bit|dual[-\s]*audio|multi[-\s]*(?:sub|audio)|flac|aac|opus|ac3|dts)\b.*$`)
	reBracketTech  = regexp.MustCompile(`(?i)1080p|720p|480p|2160p|4k|hevc|x265|x264|av1|10-?bit|8-?bit|bd|bluray|web|dual|multi|flac|opus|aac|batch|complete|season|hi10|raw|sub|dub|remux|v\d+$|^\d{1,3}[-~]\d{1,3}$|^[0-9a-f]{8}$|^\d{4}$`)
	videoExts      = map[string]bool{
		".mkv": true, ".mp4": true, ".avi": true, ".webm": true,
		".mov": true, ".m4v": true, ".ts": true, ".torrent": true,
	}
)

// ExtractCleanAnimeTitle derives a clean anime directory name from a Nyaa release
// or torrent filename (e.g. "[SubsPlease] Dandadan - 05 (1080p) [A1B2C3D4].mkv" -> "Dandadan").
func ExtractCleanAnimeTitle(torrentName string) string {
	s := strings.TrimSpace(torrentName)
	if s == "" {
		return ""
	}
	if ext := strings.ToLower(filepath.Ext(s)); videoExts[ext] {
		s = strings.TrimSuffix(s, filepath.Ext(s))
	}
	s = reCRC32Bracket.ReplaceAllString(s, " ")

	if !strings.ContainsRune(s, ' ') && strings.Count(s, "_") >= 2 {
		s = strings.ReplaceAll(s, "_", " ")
	}

	// Strip leading release group tags like "[SubsPlease]" or "(Hi10)".
	for {
		next := reLeadingTag.ReplaceAllString(s, "")
		if next == s || strings.TrimSpace(next) == "" {
			break
		}
		s = next
	}

	// Iteratively peel trailing metadata brackets/parens BEFORE bare tech suffixes
	// so `reTechSuffix` never truncates mid-bracket and leaves an unmatched `(`/ `[`.
	for i := 0; i < 8; i++ {
		prev := s
		for {
			m := reTrailingTag.FindString(s)
			if m == "" {
				break
			}
			trimmedTag := strings.TrimSpace(m)
			inner := trimmedTag
			if len(inner) >= 2 {
				inner = inner[1 : len(inner)-1]
			}
			// Keep genuine title parentheticals unless they look like release/year/batch metadata.
			if reBracketTech.MatchString(inner) || strings.HasPrefix(trimmedTag, "[") {
				cand := strings.TrimSpace(strings.TrimSuffix(s, m))
				if cand == "" {
					break
				}
				s = cand
				continue
			}
			break
		}
		s = reTechSuffix.ReplaceAllString(s, "")
		s = reSeasonEpEnd.ReplaceAllString(s, "")
		s = strings.TrimRight(s, " -._")
		if s == prev {
			break
		}
	}

	s = strings.Join(strings.Fields(s), " ")
	safe := paths.SafeName(s)
	if safe != "" {
		return safe
	}
	return paths.SafeName(strings.TrimSpace(torrentName))
}

// MatchCatalogEntry finds a confident matching Anitsu catalog entry for a
// parsed anime title so covers, OSTs, and bucket folders align automatically.
func MatchCatalogEntry(cleanTitle string, entries []catalog.Entry) (catalog.Entry, bool) {
	if len(entries) == 0 {
		return catalog.Entry{}, false
	}
	qn := catalog.Normalize(cleanTitle)
	if len(qn) < 2 {
		return catalog.Entry{}, false
	}

	var best catalog.Entry
	bestScore := 0
	for _, e := range entries {
		for _, field := range e.AllTitles() {
			fn := catalog.Normalize(field)
			if fn == "" {
				continue
			}
			score := 0
			switch {
			case fn == qn:
				score = 1000
			case len(qn) >= 5 && len(fn) >= 5 && strings.HasPrefix(qn, fn):
				score = 800 - minInt(100, len(qn)-len(fn))
			case len(qn) >= 5 && len(fn) >= 5 && strings.HasPrefix(fn, qn):
				score = 760 - minInt(100, len(fn)-len(qn))
			}
			if score > bestScore {
				bestScore = score
				best = e
			}
		}
	}
	if bestScore >= 700 {
		return best, true
	}
	return catalog.Entry{}, false
}

// ResolveAnimeRoot returns the target anime folder name and optional matched
// catalog entry for a torrent title.
func ResolveAnimeRoot(torrentName, overrideRoot string, entries []catalog.Entry) (string, *catalog.Entry) {
	clean := ExtractCleanAnimeTitle(torrentName)
	var matched *catalog.Entry
	if clean != "" {
		if e, ok := MatchCatalogEntry(clean, entries); ok {
			copyE := e
			matched = &copyE
		}
	}
	if strings.TrimSpace(overrideRoot) != "" {
		if matched == nil {
			if e, ok := MatchCatalogEntry(overrideRoot, entries); ok {
				copyE := e
				matched = &copyE
			}
		}
		return paths.SafeName(overrideRoot), matched
	}
	if matched != nil {
		if name := paths.SafeName(matched.Name); name != "" {
			return name, matched
		}
		if title := paths.SafeName(matched.Title); title != "" {
			return title, matched
		}
	}
	if clean != "" {
		return clean, nil
	}
	return "Nyaa", nil
}

// FormatBundleRelPath nests a torrent file cleanly inside animeRoot while
// preserving multi-file release/season subfolders (and avoiding double nesting).
func FormatBundleRelPath(animeRoot, torrentFilePath string) string {
	root := paths.SafeName(animeRoot)
	rawParts := strings.Split(strings.Trim(strings.ReplaceAll(torrentFilePath, "\\", "/"), "/"), "/")
	safeParts := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		if p == "" || p == "." || p == ".." {
			continue
		}
		if sp := paths.SafeName(p); sp != "" {
			safeParts = append(safeParts, sp)
		}
	}
	if len(safeParts) == 0 {
		return root
	}
	if root == "" {
		return strings.Join(safeParts, "/")
	}
	// If the torrent's top directory already matches animeRoot (normalized), avoid Anime/Anime/...
	if len(safeParts) > 1 && catalog.Normalize(safeParts[0]) == catalog.Normalize(root) {
		safeParts[0] = root
		return strings.Join(safeParts, "/")
	}
	return root + "/" + strings.Join(safeParts, "/")
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
