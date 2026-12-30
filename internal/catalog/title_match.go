package catalog

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"anicli-tui/internal/paths"
)

var reShared = regexp.MustCompile(`(?i)^(?:downloads?|animes?|anitsu|v[ií]deos?|home|music|pictures|others?|library|android|mangas?|complete|specials?|extras?|sps?|openings?|endings?)$`)

// IsShared tells if a folder is, by its name, one of many anime, or of what
// any of them has. Some titles begin with these: "Down Load…", "Special A",
// "Extra Olympia Kyklos".
func IsShared(name string) bool { return reShared.MatchString(strings.TrimSpace(name)) }

// Undotted is paths.Undotted.
func Undotted(name string) string { return paths.Undotted(name) }

// ExtractCleanAnimeName normalizes an archive name (e.g. "No_Game_No_Life.tar.enc"),
// folder name, or video filename into a clean anime title suitable for catalog
// matching and OST lookups: see paths.CleanTitle.
func ExtractCleanAnimeName(raw string) string { return paths.CleanTitle(raw) }

// MatchByTitle finds a high-confidence catalog entry for an anime title, folder
// name, or `.tar.enc` container name (preferring entries with cover artwork on ties).
func MatchByTitle(titleOrFilename string, entries []Entry) (Entry, bool) {
	return MatchVideos(titleOrFilename, nil, entries)
}

// MatchVideos is MatchByTitle for what has files, which tell a film from a
// series of the same title.
func MatchVideos(titleOrFilename string, files []string, entries []Entry) (Entry, bool) {
	if len(entries) == 0 {
		return Entry{}, false
	}
	var queries []string
	if t := strings.TrimSpace(titleOrFilename); t != "" {
		queries = append(queries, t)
	}
	cleaned := ExtractCleanAnimeName(titleOrFilename)
	if IsShared(titleOrFilename) || IsShared(cleaned) {
		return Entry{}, false
	}
	if cleaned != "" && !strings.EqualFold(cleaned, strings.TrimSpace(titleOrFilename)) {
		queries = append(queries, cleaned)
	}

	var best Entry
	bestScore := 0
	l := lengthOf(files)
	var reordered Entry // what has all the words of a query, in another order
	anyOrder := false
	for qIdx, rawQ := range queries {
		qn := Normalize(rawQ)
		if len(qn) < 2 {
			continue
		}
		words := titleWords(rawQ)
		for _, e := range entries {
			for _, field := range e.AllTitles() {
				fn := Normalize(field)
				if fn == "" {
					continue
				}
				if len(fn) == len(qn) && len(words) >= minReordered && fn != qn && slices.Equal(titleWords(field), words) &&
					(!anyOrder || likelier(e, reordered, l)) {
					reordered, anyOrder = e, true
				}
				score := 0
				switch {
				case fn == qn:
					score = 1000
				case len(qn) >= 5 && len(fn) >= 5 && strings.HasPrefix(qn, fn):
					score = 800 - minTitleDiff(100, len(qn)-len(fn))
				case len(qn) >= 5 && len(fn) >= 5 && strings.HasPrefix(fn, qn):
					score = 760 - minTitleDiff(100, len(fn)-len(qn))
				}
				if score > 0 && qIdx > 0 {
					score-- // slight preference for direct match over cleaned match
				}
				if score == 0 || score < bestScore {
					continue
				}
				if score > bestScore || likelier(e, best, l) {
					best, bestScore = e, score
				}
			}
		}
		if bestScore >= 900 {
			break
		}
	}
	if bestScore < 700 && anyOrder {
		best, bestScore = reordered, 700
	}
	if bestScore < 700 {
		return Entry{}, false
	}
	return best.orNamesake(titleOrFilename, l, entries), true
}

// MatchByHints returns the first confident catalog match across hints (e.g.
// extracted archive folder name first, archive `.tar.enc` filename fallback).
func MatchByHints(hints []string, entries []Entry) (Entry, bool) {
	return MatchVideosByHints(hints, nil, entries)
}

// MatchVideosByHints is MatchByHints for what has files, as in MatchVideos.
func MatchVideosByHints(hints, files []string, entries []Entry) (Entry, bool) {
	for _, h := range hints {
		if strings.TrimSpace(h) == "" {
			continue
		}
		if e, ok := MatchVideos(h, files, entries); ok {
			return e, true
		}
	}
	return Entry{}, false
}

func minTitleDiff(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// minReordered is how many words tell an anime whatever their order.
const minReordered = 3

// titleWords are the words of a title, sorted: a release may call "Higurashi: When
// They Cry" "When They Cry Higurashi".
func titleWords(title string) []string {
	words := strings.FieldsFunc(title, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) && r != '\'' && r != '’'
	})
	for i, w := range words {
		words[i] = Normalize(w)
	}
	slices.Sort(words)
	return words
}
