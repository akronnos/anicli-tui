package mal

import (
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"anicli-tui/internal/catalog"
)

const (
	MatchNone      = ""
	MatchMALID     = "mal_id"
	MatchTitle     = "title"
	MatchFranchise = "franchise"
)

var (
	reBracketBlock = regexp.MustCompile(`[\(\[][^\)\]]+[\)\]]`)

	// Trailing sequel/season/part/media markers stripped iteratively to find
	// an anime's franchise root folder on Anitsu Cloud.
	reTrailingSuffixes = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\s*[-:–—,/!?\~]*\s*\b(?:the\s+final\s+(?:season|chapters?|part)|final\s+(?:season|chapters?|part))\s*$`),
		regexp.MustCompile(`(?i)\s*[-:–—,/!?\~]*\s*\b(?:[1-9](?:st|nd|rd|th)|1[0-9]th|first|second|third|fourth|fifth|sixth|seventh|eighth|ninth)\s+(?:season|cour|part|chapter|chapters)\s*$`),
		regexp.MustCompile(`(?i)\s*[-:–—,/!?\~]*\s*\b(?:season|cour|part|temporada|vol\.?|volume)\s+(?:[0-9]+|viii|vii|vi|iv|iii|ii|i|v)\s*$`),
		regexp.MustCompile(`(?i)\s*[-:–—,/!?\~]*\s*\b(?:[1-9](?:ª|a)\s+temporada|dai\s*[0-9]+-?ki|[0-9]+-?ki|ii-?ki|s[1-9]|s1[0-9])\s*$`),
		regexp.MustCompile(`(?i)\s*[-:–—,/!?\~]*\s*\b(?:the\s+movie|movie|gekijouban|film|filme|ova|oad|ona|specials|special|recap|picture\s+drama|mini\s+anime|short|prologue|epilogue|extra\s+edition|director'?s\s+cut)\s*$`),
		regexp.MustCompile(`(?i)\s*[-:–—,/!?\~]*\s*\b(?:viii|vii|vi|iv|iii|ii|v|r2)\s*$`),
	}
	reTrailingDigit = regexp.MustCompile(`\s+([02-9])\s*$`)
)

// MatchAgainstCatalog pairs each MAL list entry with its Anitsu catalog entry:
//  1. Exact MAL ID match (`mal_id`)
//  2. Exact normalized or Romaji-folded title match across all MAL & catalog
//     title variants (`title`), stripping release/year noise tags and handling
//     dual-title folders and Unicode variants (e.g. `×` vs `x`, `&` vs `and`).
//  3. Franchise / season / sequel / OVA / movie matching (`franchise`) so
//     multi-season entries (e.g. "Re:Zero 3rd Season", "86 Part 2",
//     "Sword Art Online: Alicization") match their parent Anitsu folder.
//  4. Safe word-boundary prefix matching (`franchise`) guarded by >= 2 words
//     and >= 10 normalized characters to prevent unrelated false positives.
func MatchAgainstCatalog(items []UserAnimeItem, entries []catalog.Entry) []MatchedAnime {
	byMALID := make(map[int64]*catalog.Entry, len(entries))
	byExactNorm := make(map[string]*catalog.Entry, len(entries)*3)
	byExactFolded := make(map[string]*catalog.Entry, len(entries)*3)
	byDerivedNorm := make(map[string]*catalog.Entry, len(entries)*2)
	byDerivedFolded := make(map[string]*catalog.Entry, len(entries)*2)

	type wordEntry struct {
		entry       *catalog.Entry
		normWords   []string
		foldedWords []string
		normLen     int
		foldedLen   int
	}
	wordIndex := make([]wordEntry, 0, len(entries)*2)

	setPreferShorter := func(m map[string]*catalog.Entry, key string, e *catalog.Entry) {
		if key == "" {
			return
		}
		cur, exists := m[key]
		if !exists {
			m[key] = e
			return
		}
		// Prefer entries with Jikan metadata / shorter canonical title (usually Season 1 root folder).
		curScore := entryRootPriority(cur)
		newScore := entryRootPriority(e)
		if newScore > curScore {
			m[key] = e
		}
	}

	for i := range entries {
		e := &entries[i]
		if e.MALID > 0 {
			if _, exists := byMALID[e.MALID]; !exists {
				byMALID[e.MALID] = e
			}
		}

		seenWordKey := make(map[string]struct{}, 6)
		for _, rawTitle := range e.AllTitles() {
			for _, variant := range extractTitleVariants(rawTitle) {
				if nk := catalog.Normalize(variant); nk != "" {
					setPreferShorter(byExactNorm, nk, e)
				}
				if fk := foldRomaji(variant); fk != "" {
					setPreferShorter(byExactFolded, fk, e)
				}

				nw := splitNormWords(variant)
				if len(nw) >= 2 {
					nlen := joinedWordLen(nw)
					if nlen >= 10 {
						fw := foldWords(nw)
						key := strings.Join(nw, " ")
						if _, dup := seenWordKey[key]; !dup {
							seenWordKey[key] = struct{}{}
							wordIndex = append(wordIndex, wordEntry{
								entry:       e,
								normWords:   nw,
								foldedWords: fw,
								normLen:     nlen,
								foldedLen:   joinedWordLen(fw),
							})
						}
					}
				}

				for _, base := range extractFranchiseBases(variant) {
					if bk := catalog.Normalize(base); bk != "" {
						setPreferShorter(byDerivedNorm, bk, e)
					}
					if bf := foldRomaji(base); bf != "" {
						setPreferShorter(byDerivedFolded, bf, e)
					}
				}
			}
		}
	}

	out := make([]MatchedAnime, len(items))
	for i, it := range items {
		match, kind := matchSingleMALItem(it, byMALID, byExactNorm, byExactFolded, byDerivedNorm, byDerivedFolded, func(malWords, malFolded []string) *catalog.Entry {
			var best *catalog.Entry
			bestLen := 0
			malNormLen := joinedWordLen(malWords)
			malFoldLen := joinedWordLen(malFolded)

			for _, we := range wordIndex {
				// Case A: Catalog folder is a word-boundary prefix of MAL title
				// (e.g. "Sword Art Online" -> "Sword Art Online Alicization",
				//  "Yahari Ore no Seishun..." -> "... Zoku").
				if len(we.normWords) < len(malWords) && we.normLen >= 10 && hasWordPrefix(malWords, we.normWords) {
					if we.normLen > bestLen {
						best = we.entry
						bestLen = we.normLen
					}
					continue
				}
				if len(we.foldedWords) < len(malFolded) && we.foldedLen >= 10 && hasWordPrefix(malFolded, we.foldedWords) {
					if we.foldedLen > bestLen {
						best = we.entry
						bestLen = we.foldedLen
					}
					continue
				}
				// Case B: MAL title is a word-boundary prefix of catalog folder
				// (e.g. MAL "Tensei shitara Slime Datta Ken" vs Anitsu "Tensei shitara Slime Datta Ken Complete").
				if len(malWords) >= 2 && malNormLen >= 10 && len(malWords) < len(we.normWords) && hasWordPrefix(we.normWords, malWords) {
					if malNormLen > bestLen {
						best = we.entry
						bestLen = malNormLen
					}
					continue
				}
				if len(malFolded) >= 2 && malFoldLen >= 10 && len(malFolded) < len(we.foldedWords) && hasWordPrefix(we.foldedWords, malFolded) {
					if malFoldLen > bestLen {
						best = we.entry
						bestLen = malFoldLen
					}
				}
			}
			return best
		})
		out[i] = MatchedAnime{
			Item:        it,
			AnitsuEntry: match,
			MatchKind:   kind,
		}
	}
	return out
}

func matchSingleMALItem(
	it UserAnimeItem,
	byMALID map[int64]*catalog.Entry,
	byExactNorm, byExactFolded map[string]*catalog.Entry,
	byDerivedNorm, byDerivedFolded map[string]*catalog.Entry,
	prefixLookup func(normWords, foldedWords []string) *catalog.Entry,
) (*catalog.Entry, string) {
	// Tier 1: Exact MAL ID match
	if it.Node.ID > 0 {
		if e := byMALID[it.Node.ID]; e != nil {
			return e, MatchMALID
		}
	}

	rawCandidates := make([]string, 0, 3+len(it.Node.AlternativeTitles.Synonyms))
	rawCandidates = append(rawCandidates, it.Node.Title, it.Node.AlternativeTitles.En, it.Node.AlternativeTitles.Ja)
	rawCandidates = append(rawCandidates, it.Node.AlternativeTitles.Synonyms...)

	var variants []string
	seenVar := make(map[string]struct{}, 8)
	for _, raw := range rawCandidates {
		for _, v := range extractTitleVariants(raw) {
			if _, dup := seenVar[v]; !dup {
				seenVar[v] = struct{}{}
				variants = append(variants, v)
			}
		}
	}

	// Tier 2a: Exact normalized title match
	for _, v := range variants {
		if nk := catalog.Normalize(v); nk != "" {
			if e := byExactNorm[nk]; e != nil {
				return e, MatchTitle
			}
		}
	}

	// Tier 2b: Exact Romaji/punctuation-folded title match (e.g. "ou"~"o", "wo"~"o", "&"~"and")
	for _, v := range variants {
		if fk := foldRomaji(v); fk != "" {
			if e := byExactFolded[fk]; e != nil {
				return e, MatchTitle
			}
		}
	}

	// Tier 3: Franchise / season / sequel / subtitle base matching.
	// Prefer exact catalog folder titles over derived catalog bases so
	// "Sword Art Online: Alicization" prefers "Sword Art Online" over a spin-off.
	var bases []string
	seenBase := make(map[string]struct{}, 8)
	for _, v := range variants {
		for _, b := range extractFranchiseBases(v) {
			if _, dup := seenBase[b]; !dup {
				seenBase[b] = struct{}{}
				bases = append(bases, b)
			}
		}
	}
	for _, b := range bases {
		if bk := catalog.Normalize(b); bk != "" {
			if e := byExactNorm[bk]; e != nil {
				return e, MatchFranchise
			}
		}
	}
	for _, b := range bases {
		if bf := foldRomaji(b); bf != "" {
			if e := byExactFolded[bf]; e != nil {
				return e, MatchFranchise
			}
		}
	}
	for _, b := range bases {
		if bk := catalog.Normalize(b); bk != "" {
			if e := byDerivedNorm[bk]; e != nil {
				return e, MatchFranchise
			}
		}
	}
	for _, b := range bases {
		if bf := foldRomaji(b); bf != "" {
			if e := byDerivedFolded[bf]; e != nil {
				return e, MatchFranchise
			}
		}
	}

	// Tier 4: Safe word-boundary prefix match (>= 2 words and >= 10 normalized chars)
	for _, v := range variants {
		nw := splitNormWords(v)
		if len(nw) < 2 {
			continue
		}
		if e := prefixLookup(nw, foldWords(nw)); e != nil {
			return e, MatchFranchise
		}
	}

	return nil, MatchNone
}

func entryRootPriority(e *catalog.Entry) int {
	if e == nil {
		return -1_000_000
	}
	score := 0
	if e.MALID > 0 {
		score += 500
	}
	// Shorter canonical folder/title names tend to be the main franchise root.
	titleLen := len(catalog.Normalize(e.Name))
	if titleLen == 0 {
		titleLen = len(catalog.Normalize(e.Title))
	}
	score -= titleLen
	return score
}

// extractTitleVariants returns cleaned title candidates from a raw MAL title or
// Anitsu folder name: original, noise-tag-stripped, parenthetical alt titles,
// and dual-title splits ("A / B" or "A | B").
func extractTitleVariants(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	seen := make(map[string]struct{}, 6)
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

	add(raw)

	// Extract parenthetical/bracketed segments: strip noise tags like "(2019)",
	// "(TV)", "[BD 1080p]", "[Dublado]", while keeping meaningful parenthetical
	// alternate titles like "Sousou no Frieren (Frieren: Beyond Journey's End)".
	var extraAlts []string
	cleaned := reBracketBlock.ReplaceAllStringFunc(raw, func(match string) string {
		inner := strings.TrimSpace(match[1 : len(match)-1])
		if inner == "" {
			return " "
		}
		if isNoiseBracketTag(inner) {
			return " "
		}
		// Only strip/extract non-noise parens if there is substantial title text outside.
		if match[0] == '(' && len(catalog.Normalize(inner)) >= 4 {
			extraAlts = append(extraAlts, inner)
			return " "
		}
		return match
	})
	cleaned = collapseSpaces(cleaned)
	if catalog.Normalize(cleaned) != "" {
		add(cleaned)
	}
	for _, alt := range extraAlts {
		add(alt)
	}

	// Split dual-title folders separated by " / " or " | " (not tight "Fate/Zero").
	for _, base := range append([]string(nil), out...) {
		for _, sep := range []string{" / ", " | "} {
			if strings.Contains(base, sep) {
				for _, part := range strings.Split(base, sep) {
					if len(catalog.Normalize(part)) >= 4 {
						add(part)
					}
				}
			}
		}
	}

	return out
}

func isNoiseBracketTag(inner string) bool {
	s := strings.TrimSpace(inner)
	if s == "" {
		return true
	}
	// Pure 4-digit year e.g. (2016), (2019), (1998)
	if len(s) == 4 && (strings.HasPrefix(s, "19") || strings.HasPrefix(s, "20")) {
		allDigits := true
		for _, r := range s {
			if r < '0' || r > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return true
		}
	}
	// Check if every word in the tag is a known release/media noise keyword.
	words := splitNormWords(s)
	if len(words) == 0 {
		return true
	}
	for _, w := range words {
		switch w {
		case "tv", "ova", "oad", "ona", "movie", "film", "filme", "special", "specials",
			"bd", "bdrip", "bluray", "dvd", "dvdrip", "web", "webrip", "webdl", "hdtv",
			"1080p", "720p", "480p", "2160p", "4k", "hevc", "x265", "x264", "av1", "10bit", "8bit", "flac", "aac",
			"dub", "dublado", "dublados", "leg", "legendado", "legendados", "dual", "dualaudio", "multi",
			"sub", "ptbr", "pt", "br", "eng", "jpn", "raw",
			"uncensored", "remastered", "remaster", "completo", "complete", "batch", "anime", "animes":
			continue
		default:
			// Also allow year tokens inside tags like "BD 2020"
			if len(w) == 4 && (strings.HasPrefix(w, "19") || strings.HasPrefix(w, "20")) {
				continue
			}
			return false
		}
	}
	return true
}

// extractFranchiseBases derives franchise root title candidates from a sequel,
// season, part, movie, OVA, or subtitled anime title.
func extractFranchiseBases(title string) []string {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil
	}
	origNorm := catalog.Normalize(title)

	seen := make(map[string]struct{}, 8)
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(strings.TrimRight(s, ":-–—,/!?.~ "))
		if s == "" {
			return
		}
		ns := catalog.Normalize(s)
		if ns == "" || ns == origNorm {
			return
		}
		if _, dup := seen[ns]; dup {
			return
		}
		seen[ns] = struct{}{}
		out = append(out, s)
	}

	// 1. Strip trailing season/part/cour/movie/OVA/roman/digit suffixes iteratively.
	stripped := stripTrailingSeasonMarkers(title)
	if stripped != "" && stripped != title {
		add(stripped)
	}

	// 2. Split on subtitle delimiters (": ", " - ", " — ", " – ", "? ", "! ", "~ ")
	//    keeping only sufficiently specific left-hand franchise roots (len >= 6).
	for _, src := range []string{title, stripped} {
		if src == "" {
			continue
		}
		for _, delim := range []string{": ", " - ", " — ", " – ", "? ", "! ", "~ "} {
			idx := 0
			for {
				pos := strings.Index(src[idx:], delim)
				if pos < 0 {
					break
				}
				splitAt := idx + pos
				left := strings.TrimSpace(src[:splitAt])
				right := strings.TrimSpace(src[splitAt+len(delim):])
				if len(catalog.Normalize(left)) >= 6 {
					add(left)
					if leftStripped := stripTrailingSeasonMarkers(left); leftStripped != "" && leftStripped != left {
						if len(catalog.Normalize(leftStripped)) >= 5 {
							add(leftStripped)
							// Also reconstruct Season 1 title when a Roman numeral / season
							// sat right before the colon:
							// "Mushoku Tensei II: Isekai Ittara Honki Dasu" ->
							// "Mushoku Tensei: Isekai Ittara Honki Dasu"
							if right != "" {
								add(leftStripped + delim + right)
							}
						}
					}
				}
				idx = splitAt + len(delim)
			}
		}
	}

	// 3. Leading tight colon-compound token (e.g. "Re:Zero" from
	//    "Re:Zero kara Hajimeru Isekai Seikatsu") when >= 6 normalized chars.
	if fields := strings.Fields(title); len(fields) >= 2 {
		first := fields[0]
		if strings.ContainsRune(first, ':') && !strings.HasSuffix(first, ":") && len(catalog.Normalize(first)) >= 6 {
			add(first)
		}
	}

	return out
}

func stripTrailingSeasonMarkers(s string) string {
	cur := strings.TrimSpace(s)
	for iter := 0; iter < 5; iter++ {
		prev := cur
		for idx, re := range reTrailingSuffixes {
			minLen := 2
			if idx == len(reTrailingSuffixes)-1 {
				// Bare Roman numeral / R2 needs a longer base to avoid false stripping.
				minLen = 4
			}
			next := strings.TrimSpace(re.ReplaceAllString(cur, ""))
			if next != cur && len(catalog.Normalize(next)) >= minLen {
				cur = strings.TrimSpace(strings.TrimRight(next, ":-–—,/!?.~ "))
			}
		}
		// Trailing bare small season digit ("KonoSuba ... wo! 2", "Steins;Gate 0", "Log Horizon 2")
		if loc := reTrailingDigit.FindStringIndex(cur); loc != nil {
			cand := strings.TrimSpace(cur[:loc[0]])
			candNorm := catalog.Normalize(cand)
			if len(splitNormWords(cand)) >= 2 || len(candNorm) >= 6 {
				cur = strings.TrimSpace(strings.TrimRight(cand, ":-–—,/!?.~ "))
			}
		}
		if cur == prev {
			break
		}
	}
	return cur
}

func splitNormWords(s string) []string {
	// Replace '&' with " and " and '×' with 'x' before word tokenization.
	s = strings.ReplaceAll(s, "&", " and ")
	decomposed := norm.NFKD.String(strings.ToLower(s))

	var words []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			words = append(words, cur.String())
			cur.Reset()
		}
	}
	for _, r := range decomposed {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		if r == '×' {
			cur.WriteByte('x')
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return words
}

func foldWords(words []string) []string {
	out := make([]string, len(words))
	for i, w := range words {
		if w == "wo" {
			out[i] = "o"
			continue
		}
		fw := strings.ReplaceAll(w, "ou", "o")
		fw = strings.ReplaceAll(fw, "uu", "u")
		out[i] = fw
	}
	return out
}

func foldRomaji(s string) string {
	words := foldWords(splitNormWords(s))
	if len(words) == 0 {
		return ""
	}
	return strings.Join(words, "")
}

func joinedWordLen(words []string) int {
	n := 0
	for _, w := range words {
		n += len(w)
	}
	return n
}

func hasWordPrefix(full, prefix []string) bool {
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

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
