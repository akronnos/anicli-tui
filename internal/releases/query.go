package releases

import (
	"regexp"
	"slices"
	"strings"
)

// How releases of what is waited for are searched for by name. Both sites
// take "|" for "or" and round brackets, and find words by how they begin.

var (
	reNumbered = regexp.MustCompile(`(?i)\s(?:\d{1,2}(?:st|nd|rd|th)\s+season|season\s*\d+|part\s*\d+|cour\s*\d+|ii|iii|iv|v|vi|vii)\b`)
	rePlural   = regexp.MustCompile(`['’]s\b`)
	reWord     = regexp.MustCompile(`[0-9A-Za-zÀ-ÿ]+`)

	smallWords = map[string]bool{"no": true, "wa": true, "ni": true, "ga": true, "wo": true, "o": true, "e": true, "de": true, "ka": true, "kara": true, "x": true,
		"the": true, "of": true, "to": true, "a": true, "an": true, "and": true, "season": true, "part": true, "cour": true, "movie": true, "film": true, "mahou": true, "shoujo": true}
)

// searchWords are the first words of a title that say which anime it is, as
// few as will do: releases shorten the long ones, each in its own way.
func searchWords(title string) (out []string) {
	if at := reNumbered.FindStringIndex(title); at != nil && at[0] > 0 {
		title = title[:at[0]]
	}
	all := reWord.FindAllString(strings.ToLower(rePlural.ReplaceAllString(title, "")), -1)
	words := slices.DeleteFunc(slices.Clone(all), func(w string) bool { return smallWords[w] })
	if len(words) == 0 {
		words = all
	}
	long := 0
	for _, w := range words {
		out = append(out, w)
		if len(w) >= 3 {
			long++
		}
		if long == 2 || len(out) == 3 {
			break
		}
	}
	return out
}

// searchWords leaves out what a season is called besides the anime's name:
// "Dr. STONE: SCIENCE FUTURE" may be "Dr. Stone S4".
func (a *Anime) searchWords(title string) []string {
	words := searchWords(title)
	for _, first := range a.First {
		if name := searchWords(first); !a.Film && len(joined(name)) >= 5 && hasAll(words, name) {
			return name
		}
	}
	return words
}

// query is what to ask a site for, by the anime's two main titles, with one
// of the words in tags, if any.
func (a *Anime) query(tags ...string) string {
	var names []string
	for _, t := range a.Names[:min(2, len(a.Names))] {
		words := a.searchWords(t)
		if s := strings.Join(words, " "); len(strings.Join(words, "")) >= 5 && !slices.Contains(names, s) {
			names = append(names, s)
		}
	}
	q := ""
	switch len(names) {
	case 0: // too short to be looked for word by word: "K-ON!"
		if len(a.Names) > 0 {
			q = `"` + strings.TrimRight(strings.ReplaceAll(a.Names[0], `"`, ""), "!?. ") + `"`
		}
	case 1:
		q = names[0]
	default:
		q = "((" + strings.Join(names, ")|(") + "))"
	}
	if len(tags) > 0 {
		q += " (" + strings.Join(tags, "|") + ")"
	}
	return strings.TrimSpace(q)
}
