package mal

import (
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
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

	// Leading/trailing sequel, season, part, movie, OVA, special, and arc markers
	// stripped iteratively to find an anime's franchise root folder on Anitsu Cloud.
	reLeadingPrefixes  = regexp.MustCompile(`(?i)^\s*(?:shin\s+gekijouban|gekijouban|the\s+movie|movie|eiga|ova|oad|ona|specials?|spin-?off)\b\s*[-:–—,/!?\~]*\s*`)
	reTrailingSuffixes = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\s*[-:–—,/!?\~]*\s*\b(?:the\s+final\s+(?:season|chapters?|part)|final\s+(?:season|chapters?|part))\s*(?:part\s*[0-9ivx]+)?\s*$`),
		regexp.MustCompile(`(?i)\s*[-:–—,/!?\~]*\s*\b(?:[1-9](?:st|nd|rd|th)|1[0-9]th|first|second|third|fourth|fifth|sixth|seventh|eighth|ninth)\s+(?:season|cour|part|chapter|chapters)\s*$`),
		regexp.MustCompile(`(?i)\s*[-:–—,/!?\~]*\s*\b(?:season|cour|part|temporada|vol\.?|volume)\s+(?:[0-9]+|viii|vii|vi|iv|iii|ii|i|v)\s*$`),
		regexp.MustCompile(`(?i)\s*[-:–—,/!?\~]*\s*\b(?:[1-9](?:ª|a)\s+temporada|dai\s*[0-9]+-?ki|[0-9]+-?ki|ii-?ki|s[1-9]|s1[0-9])\s*$`),
		regexp.MustCompile(`(?i)\s*[-:–—,/!?\~]*\s*\b(?:the\s+movie|movie|gekijouban|eiga|film|filme|ova|oad|ona|specials?|sp|recap|picture\s+drama|mini\s+anime|short|shorts|omake|gaiden|side\s+story|spin-?off|after\s+story|another\s+story|prologue|epilogue|extra\s+edition|director'?s\s+cut|soushuuhen|tokubetsu-?hen|kanketsu-?hen|zoku-?hen|zoku|zenpen|kouhen|kessen|brotherhood|shippuuden|shippuden|kan)\b(?:\s*(?:[0-9]+|viii|vii|vi|iv|iii|ii|i|v))?\s*$`),
		regexp.MustCompile(`(?i)\s*[-:–—,/!?\~]*\s*\b(?:viii|vii|vi|iv|iii|ii|v|r2|kai|gou|sotsu)\s*$`),
	}
	reTrailingDigit = regexp.MustCompile(`\s+([02-9])\s*$`)
)

// MatchAgainstCatalog pairs each MAL list entry with its Anitsu catalog entry.
func MatchAgainstCatalog(items []UserAnimeItem, entries []catalog.Entry) []MatchedAnime {
	return MatchAgainstCatalogWithRelations(items, entries, nil)
}

// MatchAgainstCatalogWithRelations extends MatchAgainstCatalog by resolving any
// remaining unmatched sequels, specials, OVAs, or spin-offs through MAL's
// `related_anime` graph (up to 2 hops) when relation edges are provided.
func MatchAgainstCatalogWithRelations(
	items []UserAnimeItem,
	entries []catalog.Entry,
	relations map[int64][]RelatedAnime,
) []MatchedAnime {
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

	known := titleKeys(entries)
	for i := range entries {
		e := &entries[i]
		if e.MALID > 0 {
			if _, exists := byMALID[e.MALID]; !exists {
				byMALID[e.MALID] = e
			}
		}

		seenWordKey := make(map[string]struct{}, 6)
		for _, k := range known[i] {
			setPreferShorter(byExactNorm, k.norm, e)
			setPreferShorter(byExactFolded, k.folded, e)

			nlen := joinedWordLen(k.words)
			if (len(k.words) >= 2 && nlen >= 8) || (len(k.words) == 1 && nlen >= 6) {
				key := strings.Join(k.words, " ")
				if _, dup := seenWordKey[key]; !dup {
					seenWordKey[key] = struct{}{}
					wordIndex = append(wordIndex, wordEntry{
						entry:       e,
						normWords:   k.words,
						foldedWords: k.foldedWords,
						normLen:     nlen,
						foldedLen:   joinedWordLen(k.foldedWords),
					})
				}
			}

			for _, b := range k.bases {
				setPreferShorter(byDerivedNorm, b[0], e)
				setPreferShorter(byDerivedFolded, b[1], e)
			}
		}
	}

	prefixLookup := func(rawCandidate string, malWords, malFolded []string) *catalog.Entry {
		var best *catalog.Entry
		bestLen := 0
		malNormLen := joinedWordLen(malWords)
		malFoldLen := joinedWordLen(malFolded)

		for _, we := range wordIndex {
			// Case A: Catalog folder is a word-boundary prefix of MAL title
			// (e.g. "Sword Art Online" -> "Sword Art Online Alicization",
			//  "One Piece" -> "One Piece Film: Red",
			//  "Overlord" -> "Overlord IV" / "Overlord: Sei Oukoku-hen").
			if len(we.normWords) < len(malWords) && hasWordPrefix(malWords, we.normWords) {
				safe := (len(we.normWords) >= 2 && we.normLen >= 8) ||
					(len(we.normWords) == 1 && we.normLen >= 6 && isSafeSingleWordContinuation(rawCandidate, malWords[0], malWords[1:]))
				if safe && we.normLen > bestLen {
					best = we.entry
					bestLen = we.normLen
				}
				continue
			}
			if len(we.foldedWords) < len(malFolded) && hasWordPrefix(malFolded, we.foldedWords) {
				safe := (len(we.foldedWords) >= 2 && we.foldedLen >= 8) ||
					(len(we.foldedWords) == 1 && we.foldedLen >= 6 && isSafeSingleWordContinuation(rawCandidate, malFolded[0], malFolded[1:]))
				if safe && we.foldedLen > bestLen {
					best = we.entry
					bestLen = we.foldedLen
				}
				continue
			}
			// Case B: MAL title is a word-boundary prefix of catalog folder
			// (strict: requires >= 2 words & >= 10 chars so "Monster" never false-matches "Monster Musume").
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
	}

	out := make([]MatchedAnime, len(items))
	matchedByMALID := make(map[int64]*catalog.Entry, len(items))
	for i, it := range items {
		match, kind := matchSingleMALItem(it, byMALID, byExactNorm, byExactFolded, byDerivedNorm, byDerivedFolded, prefixLookup)
		out[i] = MatchedAnime{
			Item:        it,
			AnitsuEntry: match,
			MatchKind:   kind,
		}
		if match != nil && it.Node.ID > 0 {
			matchedByMALID[it.Node.ID] = match
		}
	}

	if len(relations) > 0 {
		for i := range out {
			if out[i].AnitsuEntry != nil || out[i].Item.Node.ID <= 0 {
				continue
			}
			if relEntry := resolveViaRelations(out[i].Item.Node.ID, relations, byMALID, matchedByMALID, byExactNorm, byExactFolded, byDerivedNorm, byDerivedFolded, prefixLookup); relEntry != nil {
				out[i].AnitsuEntry = relEntry
				out[i].MatchKind = MatchFranchise
			}
		}
	}
	return out
}

// titleKey is what a title can be found by.
type titleKey struct {
	norm, folded       string
	words, foldedWords []string
	bases              [][2]string // of its franchise, the same two ways
}

// titleKeys works out the keys of every title of the entries, on all cores:
// a whole catalog takes a while, and the TUI waits for it.
func titleKeys(entries []catalog.Entry) [][]titleKey {
	out := make([][]titleKey, len(entries))
	keysOf := func(e *catalog.Entry) (keys []titleKey) {
		for _, raw := range e.AllTitles() {
			for _, v := range extractTitleVariants(raw) {
				words := splitNormWords(v)
				folded := foldWords(words)
				k := titleKey{norm: catalog.Normalize(v), folded: strings.Join(folded, ""), words: words, foldedWords: folded}
				for _, b := range extractFranchiseBases(v) {
					k.bases = append(k.bases, [2]string{catalog.Normalize(b), foldRomaji(b)})
				}
				keys = append(keys, k)
			}
		}
		return keys
	}
	const step = 64
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(entries)/step+1) {
		wg.Go(func() {
			for {
				to := int(next.Add(step))
				for i := to - step; i < min(to, len(entries)); i++ {
					out[i] = keysOf(&entries[i])
				}
				if to >= len(entries) {
					return
				}
			}
		})
	}
	wg.Wait()
	return out
}

func resolveViaRelations(
	startID int64,
	relations map[int64][]RelatedAnime,
	byMALID, matchedByMALID map[int64]*catalog.Entry,
	byExactNorm, byExactFolded map[string]*catalog.Entry,
	byDerivedNorm, byDerivedFolded map[string]*catalog.Entry,
	prefixLookup func(rawCandidate string, normWords, foldedWords []string) *catalog.Entry,
) *catalog.Entry {
	type qNode struct {
		id    int64
		depth int
	}
	visited := map[int64]bool{startID: true}
	queue := []qNode{{id: startID, depth: 0}}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur.depth >= 2 {
			continue
		}
		rels := relations[cur.id]
		for _, r := range rels {
			if r.MALID <= 0 || !isFranchiseRelationType(r.RelationType) {
				continue
			}
			if e := byMALID[r.MALID]; e != nil {
				return e
			}
			if e := matchedByMALID[r.MALID]; e != nil {
				return e
			}
			if r.Title != "" {
				syn := UserAnimeItem{Node: AnimeNode{ID: 0, Title: r.Title}}
				if e, _ := matchSingleMALItem(syn, nil, byExactNorm, byExactFolded, byDerivedNorm, byDerivedFolded, prefixLookup); e != nil {
					return e
				}
			}
			if !visited[r.MALID] {
				visited[r.MALID] = true
				queue = append(queue, qNode{id: r.MALID, depth: cur.depth + 1})
			}
		}
	}
	return nil
}

func isFranchiseRelationType(rt string) bool {
	switch strings.ToLower(strings.TrimSpace(rt)) {
	case "parent_story", "prequel", "full_story", "sequel", "side_story",
		"alternative_version", "alternative_setting", "summary", "spin_off":
		return true
	default:
		return false
	}
}

func matchSingleMALItem(
	it UserAnimeItem,
	byMALID map[int64]*catalog.Entry,
	byExactNorm, byExactFolded map[string]*catalog.Entry,
	byDerivedNorm, byDerivedFolded map[string]*catalog.Entry,
	prefixLookup func(rawCandidate string, normWords, foldedWords []string) *catalog.Entry,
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

	// Tier 4: Safe word-boundary prefix match across title variants and derived bases.
	if prefixLookup != nil {
		for _, cand := range append(append([]string(nil), variants...), bases...) {
			nw := splitNormWords(cand)
			if len(nw) < 2 {
				continue
			}
			if e := prefixLookup(cand, nw, foldWords(nw)); e != nil {
				return e, MatchFranchise
			}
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
		// Strip/extract non-noise parens or brackets when substantial title text exists outside
		// (handles "Fate/stay night [Unlimited Blade Works]" without stripping "[Oshi no Ko]").
		if len(catalog.Normalize(raw)) > len(catalog.Normalize(inner))+5 && len(catalog.Normalize(inner)) >= 4 {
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
		case "tv", "ova", "oad", "ona", "movie", "film", "filme", "special", "specials", "sp",
			"bd", "bdrip", "bluray", "dvd", "dvdrip", "web", "webrip", "webdl", "hdtv",
			"1080p", "720p", "480p", "2160p", "4k", "fhd", "hd", "uhd",
			"hevc", "x265", "x264", "h265", "h264", "av1", "vp9", "10bit", "8bit", "10", "8", "bit",
			"flac", "aac", "opus", "ddp", "ac3", "dts", "hdr", "sdr",
			"dub", "dublado", "dublados", "dubbed", "leg", "legendado", "legendados", "dual", "dualaudio", "multi",
			"sub", "subbed", "fansub", "ptbr", "pt", "br", "eng", "jpn", "raw",
			"s1", "s2", "s3", "s4", "ep", "eps", "episodio", "episodios", "temporada",
			"uncensored", "remastered", "remaster", "completo", "completa", "complete", "batch",
			"anime", "animes", "filmes", "movies", "ovas":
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

	// 1. Strip leading/trailing season, part, cour, movie, OVA, and arc markers iteratively.
	stripped := stripTrailingSeasonMarkers(title)
	if stripped != "" && stripped != title {
		add(stripped)
	}
	if leadStripped := stripLeadingMediaPrefixes(title); leadStripped != "" && leadStripped != title {
		add(leadStripped)
		if lsTrail := stripTrailingSeasonMarkers(leadStripped); lsTrail != "" && lsTrail != leadStripped {
			add(lsTrail)
		}
	}

	// 2. Split on subtitle delimiters (": ", " - ", " — ", " – ", "? ", "! ", "~ ")
	//    keeping sufficiently specific left-hand (and long unique right-hand) roots.
	for _, src := range []string{title, stripped, stripLeadingMediaPrefixes(title)} {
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
					if leftLead := stripLeadingMediaPrefixes(left); leftLead != "" && leftLead != left {
						add(leftLead)
						add(stripTrailingSeasonMarkers(leftLead))
					}
				}
				// Right-hand side when specific enough (e.g. "Demon Slayer: Kimetsu no Yaiba",
				// "Tensura Nikki: Tensei shitara Slime Datta Ken").
				if len(splitNormWords(right)) >= 2 && len(catalog.Normalize(right)) >= 12 {
					add(right)
					if rightStripped := stripTrailingSeasonMarkers(right); rightStripped != "" && rightStripped != right {
						if len(catalog.Normalize(rightStripped)) >= 8 {
							add(rightStripped)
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

func stripLeadingMediaPrefixes(s string) string {
	cur := strings.TrimSpace(s)
	for iter := 0; iter < 3; iter++ {
		next := strings.TrimSpace(reLeadingPrefixes.ReplaceAllString(cur, ""))
		if next == cur || len(catalog.Normalize(next)) < 5 {
			break
		}
		cur = next
	}
	return cur
}

func isSafeSingleWordContinuation(rawTitle, catalogWord string, restWords []string) bool {
	if len(restWords) == 0 {
		return false
	}
	nextWord := restWords[0]
	switch nextWord {
	case "season", "part", "cour", "ova", "oad", "ona", "movie", "film", "filme",
		"special", "specials", "sp", "vol", "volume", "chronicle", "memories", "recap",
		"gaiden", "omake", "zoku", "zokuhen", "kai", "shin", "gou", "sotsu", "pleiades",
		"shippuuden", "shippuden", "brotherhood", "arc", "hen", "0", "2", "3", "4", "5",
		"6", "7", "8", "9", "ii", "iii", "iv", "v", "vi", "r2", "s2", "s3", "s4",
		"2nd", "3rd", "4th":
		return true
	}
	if strings.HasSuffix(nextWord, "hen") && len(nextWord) > 3 {
		return true
	}
	lastWord := restWords[len(restWords)-1]
	switch lastWord {
	case "pleiades", "ova", "ovas", "special", "specials", "movie", "recap", "chronicle":
		return true
	}
	// Check if rawTitle places an explicit franchise delimiter right after catalogWord
	// (e.g. "Overlord: Sei Oukoku-hen", "Gintama': Enchousen", "Bleach: Thousand-Year...").
	lower := strings.ToLower(strings.TrimSpace(rawTitle))
	if idx := strings.Index(lower, catalogWord); idx >= 0 {
		after := strings.TrimSpace(lower[idx+len(catalogWord):])
		if len(after) > 0 {
			switch after[0] {
			case ':', ';', '-', '!', '?', '/', '\'', '.':
				return true
			}
		}
	}
	return false
}

// markerEnds are the last words of what reTrailingSuffixes match, other than
// numbers.
var markerEnds = func() map[string]bool {
	out := make(map[string]bool)
	for _, w := range strings.Fields(`season cour part chapter chapters temporada movie gekijouban eiga film filme ova oad ona
		special specials sp recap drama anime short shorts omake gaiden story off spinoff prologue epilogue edition cut
		soushuuhen tokubetsuhen kanketsuhen zokuhen hen zoku zenpen kouhen kessen brotherhood shippuuden shippuden kan
		r2 kai gou sotsu`) {
		out[w] = true
	}
	return out
}()

// endsInMarker is a quick look at whether reTrailingSuffixes or
// reTrailingDigit could match: the whole catalog goes through them, and most
// titles have nothing for them.
func endsInMarker(s string) bool {
	if strings.ContainsAny(s, "\u017f\u212a") { // letters that (?i) takes for s and k
		return true
	}
	at := len(s)
	for at > 0 && (s[at-1] >= '0' && s[at-1] <= '9' || s[at-1]|0x20 >= 'a' && s[at-1]|0x20 <= 'z') {
		at--
	}
	w := strings.ToLower(s[at:])
	switch {
	case w == "":
		return false
	case markerEnds[w], strings.Trim(w, "0123456789ivx") == "", strings.HasSuffix(w, "ki"), strings.Contains(w, "part"):
		return true
	}
	return w[0] == 's' && strings.Trim(w[1:], "0123456789") == ""
}

func stripTrailingSeasonMarkers(s string) string {
	cur := strings.TrimSpace(s)
	for iter := 0; iter < 5 && endsInMarker(cur); iter++ {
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
