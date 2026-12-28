package compare

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/tosho"
)

var (
	reBracketed = regexp.MustCompile(`\[[^\]]*\]|\([^)]*\)|\{[^}]*\}|【[^】]*】`)
	reEpisodeNo = regexp.MustCompile(`\s+-\s+\d{1,4}(?:v\d)?(?:\s.*)?$`)
	reTags      = regexp.MustCompile(`(?i)(?:^|\s)(?:2160p|1080p|720p|480p|4k|bd|bdrip|blu-?ray|web-?dl|web-?rip|web|hevc|x26[45]|h\.?26[45]|avc|av1|aac|flac|opus|ac3|dual[- ]audio|multi[- ]?subs?|batch|complete|10-?bit|8-?bit)(?:\s|$)`)
	// "S2", "Season 2", "2nd Season": kept in a title, but a folder named
	// only that is a season of the anime above it.
	reSeasonFolder = regexp.MustCompile(`(?i)^(?:s\d{1,2}|season\s*\d{1,2}|temporada\s*\d{1,2}|\d{1,2}(?:st|nd|rd|th)\s+season)$`)
	reSpaces       = regexp.MustCompile(`\s+`)
	// In the name of a folder a hyphen may stand for what can't be in one:
	// "Fate-stay night" is "Fate/stay night". Nyaa only finds "Fate-stay" where it
	// is written like that, and "Fate stay" however it is.
	reHyphens = regexp.MustCompile(`[\p{L}\p{N}]+(?:-[\p{L}\p{N}]+)+`)
)

// Query cleans a release's or folder's name into a search: no group, no
// tags, no episode number.
func Query(name string) string {
	s := strings.TrimSpace(name)
	if player.IsVideo(s) {
		s = strings.TrimSuffix(s, path.Ext(s))
	}
	s = strings.ReplaceAll(s, "_", " ")
	if !strings.Contains(s, " ") {
		s = strings.ReplaceAll(s, ".", " ") // Scene.Style.Names
	}
	s = reBracketed.ReplaceAllString(s, " ")
	s = reEpisodeNo.ReplaceAllString(s, "")
	for prev := ""; prev != s; { // tags next to each other share a space
		prev, s = s, reTags.ReplaceAllString(s, " ")
	}
	s = reHyphens.ReplaceAllStringFunc(s, func(word string) string {
		// All that has words with such beginnings would be found for the parts of
		// "D-Frag" and "Yu-Gi-Oh". Those of "01-12" are episodes.
		short, long := len(word), 0
		for part := range strings.SplitSeq(word, "-") {
			n := len([]rune(part))
			short, long = min(short, n), max(long, n)
		}
		if short < 2 || long < 4 {
			return word
		}
		return strings.ReplaceAll(word, "-", " ")
	})
	return strings.Trim(reSpaces.ReplaceAllString(s, " "), " -–")
}

// Found is a release a search turned up.
type Found struct {
	Target  string    `json:"target"`
	Title   string    `json:"title"`
	Site    string    `json:"site"` // "Nyaa" or "AnimeTosho"
	Size    int64     `json:"size"`
	Seeders int       `json:"seeders"`
	Date    time.Time `json:"date"`
	SeaDex  bool      `json:"seadex,omitempty"` // marked a best release on SeaDex
	// Loose is 0 for a complete release; for one episode, how many episodes
	// of the same release were found, this one standing for them.
	Loose int `json:"loose_episodes,omitempty"`
}

// SearchOptions says where to search.
type SearchOptions struct {
	NyaaBaseURL string
	ToshoURL    string
	HTTPClient  *http.Client
	Limit       int // the most releases returned; 0 means 20
}

// Search looks for query on Nyaa and AnimeTosho at once, the best releases
// first (see merge). A site that fails is a warning while the other answers.
func Search(ctx context.Context, query string, opts SearchOptions) (found []Found, warnings []string, err error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil, i18n.Error("empty search")
	}
	var (
		wg               sync.WaitGroup
		ny               nyaa.SearchResult
		to               tosho.SearchResult
		nyaaErr, toshErr error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		ny, nyaaErr = nyaa.Search(ctx, nyaa.SearchOptions{Query: query, BaseURL: opts.NyaaBaseURL, HTTPClient: opts.HTTPClient})
	}()
	go func() {
		defer wg.Done()
		to, toshErr = tosho.Search(ctx, tosho.SearchOptions{Query: query, Sort: "seeders", FeedURL: opts.ToshoURL, HTTPClient: opts.HTTPClient})
	}()
	wg.Wait()
	if nyaaErr != nil && toshErr != nil {
		return nil, nil, errors.Join(nyaaErr, toshErr)
	}
	if nyaaErr != nil {
		warnings = append(warnings, "Nyaa: "+nyaaErr.Error())
	}
	if toshErr != nil {
		warnings = append(warnings, "AnimeTosho: "+toshErr.Error())
	}

	return merge(ny.Items, to.Items, cmp.Or(opts.Limit, 20)), warnings, nil
}

var (
	reCRC      = regexp.MustCompile(`(?i)[\[(][0-9a-f]{8}[\])]`)
	reBatch    = regexp.MustCompile(`(?i)\b(?:batch|complete)\b`)
	reRange    = regexp.MustCompile(`\b(\d{1,4})(\s*[-~–]\s*)(\d{1,4})\b`)
	reLooseNum = regexp.MustCompile(`(?i)(\bs\d{1,2}e|\s-\s+|\bep?\.?\s?)\d{1,4}(?:\.5)?(?:v\d)?\b`)
)

// loose reports whether a release is one episode, going by its title, and
// what the other episodes of the same release share.
func loose(title string) (key string, single bool) {
	bare := reCRC.ReplaceAllString(title, "")
	if _, num, kind := mux.ParseEpisode(bare); num == "" || kind != "" || reBatch.MatchString(bare) || hasRange(bare) {
		return "", false
	}
	key = reLooseNum.ReplaceAllString(bare, "$1#")
	return strings.ToLower(reSpaces.ReplaceAllString(key, " ")), key != bare
}

// hasRange reports whether a title has a range of episodes: "01-12",
// "13 ~ 24", "01 - 12". A number of the name before the episode's is not
// one: "Mob Psycho 100 - 05", "Kage 2 - 10".
func hasRange(title string) bool {
	for _, m := range reRange.FindAllStringSubmatch(title, -1) {
		from, _ := strconv.Atoi(m[1])
		to, _ := strconv.Atoi(m[3])
		if from < to && (m[2] != " - " || from <= 1 || m[1][0] == '0') {
			return true
		}
	}
	return false
}

// merge joins what the two sites found. A release on both is listed once,
// and so are the loose episodes of one release: the most seeded stands for
// them, of those about as big as most, as the first and the last are often twice
// as long. The best come first: marked on SeaDex, then complete releases, then
// the most seeded.
func merge(ny []nyaa.TorrentItem, to []tosho.Item, limit int) []Found {
	var all []Found
	byHash := make(map[string]int)
	add := func(f Found, hash string) {
		hash = strings.ToLower(strings.TrimSpace(hash))
		if i, ok := byHash[hash]; ok && hash != "" {
			all[i].SeaDex = all[i].SeaDex || f.SeaDex
			all[i].Seeders = max(all[i].Seeders, f.Seeders)
			return
		}
		if hash != "" {
			byHash[hash] = len(all)
		}
		all = append(all, f)
	}
	for _, it := range ny {
		add(Found{Target: NyaaTarget(it), Title: it.Title, Site: "Nyaa", Size: it.SizeBytes, Seeders: it.Seeders, Date: it.Date}, it.InfoHash)
	}
	for _, it := range to {
		add(Found{Target: paths.FormatToshoTarget(it.Source(), ""), Title: it.Title, Site: "AnimeTosho", Size: it.SizeBytes, Seeders: it.Seeders, Date: it.Date, SeaDex: it.SeaDex}, it.InfoHash)
	}

	keys, episodes := make(map[string]int), make(map[string][]Found)
	var out []Found
	slices.SortStableFunc(all, func(a, b Found) int { return cmp.Compare(b.Seeders, a.Seeders) })
	for _, f := range all {
		if key, single := loose(f.Title); single {
			episodes[key] = append(episodes[key], f)
			if i, ok := keys[key]; ok {
				out[i].Loose++
				out[i].SeaDex = out[i].SeaDex || f.SeaDex
				continue
			}
			keys[key] = len(out)
			f.Loose = 1
		}
		out = append(out, f)
	}
	for key, i := range keys {
		eps := episodes[key]
		if len(eps) < 3 { // which of two is the odd one, nothing tells
			continue
		}
		sizes := make([]int64, len(eps))
		for j, f := range eps {
			sizes[j] = f.Size
		}
		f := eps[slices.IndexFunc(sizes, usual(sizes))]
		f.SeaDex, f.Loose = out[i].SeaDex, out[i].Loose
		out[i] = f
	}
	first := func(yes, other bool) int {
		switch {
		case yes == other:
			return 0
		case yes:
			return -1
		}
		return 1
	}
	slices.SortStableFunc(out, func(a, b Found) int {
		return cmp.Or(first(a.SeaDex, b.SeaDex), first(a.Loose == 0, b.Loose == 0))
	})
	return out[:min(len(out), limit)]
}

// NyaaTarget is how anicli names a Nyaa release.
func NyaaTarget(it nyaa.TorrentItem) string {
	src := cmp.Or(strings.TrimSpace(it.ViewURL), strings.TrimSpace(it.Magnet), strings.TrimSpace(it.TorrentURL), strings.TrimSpace(it.InfoHash))
	return paths.FormatNyaaTarget(src, "")
}
