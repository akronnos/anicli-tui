package compare

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/releases"
	"anicli-tui/internal/seadex"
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
	SeaDex  bool      `json:"seadex,omitempty"` // it is on SeaDex
	// Says is what SeaDex says of it, known only of what it has for the seasons
	// that are compared, and For the season, when they are several.
	Says *seadex.Says `json:"seadex_says,omitempty"`
	For  string       `json:"for,omitempty"`
	// Loose is 0 for a complete release; for one episode, how many episodes
	// of the same release were found, this one standing for them.
	Loose int `json:"loose_episodes,omitempty"`

	elsewhere bool // of other seasons, or of another anime
	hash      string
}

// Unknown is in place of the seeders when no site told them.
const Unknown = -1

// SearchOptions says where to search.
type SearchOptions struct {
	NyaaBaseURL string
	ToshoURL    string
	HTTPClient  *http.Client
	Limit       int // the most releases returned; 0 means 20

	// Seasons are those that the releases are for: the ones that say to have only
	// others come last. What the query says itself goes before.
	Seasons []int
}

// SeasonsOf are the seasons that a target is of, or the title given (a torrent's),
// going by its name: none when it doesn't tell.
func SeasonsOf(target, title string) []int {
	if title != "" {
		return releases.Read(title).Seasons()
	}
	p := paths.ParseTarget(target)
	name := cmp.Or(p.AnitsuPath, p.LocalPath, p.InnerPath)
	if p.Kind == paths.TargetRemotePartial && name == "" {
		name = strings.TrimSuffix(strings.TrimSuffix(p.RemoteArchive, ".enc"), ".tar")
	}
	segs := strings.Split(strings.Trim(strings.ReplaceAll(name, "\\", "/"), "/"), "/")
	for i := len(segs) - 1; i >= max(0, len(segs)-3); i-- {
		if of := releases.Read(segs[i]).Seasons(); len(of) > 0 {
			return of
		}
	}
	return nil
}

// bySeason asks for the releases that say which seasons they have. Those of an
// anime that is airing take all of the first page of an ordinary search. Nyaa
// finds whole words, and nothing for a phrase among several.
func bySeason(query string, seasons []int) string {
	var words []string
	for _, s := range seasons[:min(len(seasons), 4)] {
		words = append(words, fmt.Sprintf("s%02d", s), fmt.Sprintf("s%d", s))
	}
	return query + " (" + strings.Join(append(words, "season", "seasons"), "|") + ")"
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

		named nyaa.SearchResult
	)
	seasons := releases.Read(query).Seasons()
	if len(seasons) == 0 && len(opts.Seasons) > 0 {
		seasons = opts.Seasons
		wg.Go(func() { // when it fails, there is what the other one finds
			named, _ = nyaa.Search(ctx, nyaa.SearchOptions{Query: bySeason(query, seasons), BaseURL: opts.NyaaBaseURL, HTTPClient: opts.HTTPClient})
		})
	}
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

	elsewhere := func(title string) bool { return !about(query, title) || onlyOthers(title, seasons) }
	return merge(slices.Concat(ny.Items, named.Items), to.Items, elsewhere, cmp.Or(opts.Limit, 20)), warnings, nil
}

// about reports whether a title has some word of the query: AnimeTosho also finds
// what is only written a little like it.
func about(query, title string) bool {
	title = catalog.Normalize(title)
	long := false
	for w := range strings.FieldsSeq(query) {
		if w = catalog.Normalize(w); len([]rune(w)) >= 3 {
			if long = true; strings.Contains(title, w) {
				return true
			}
		}
	}
	return !long
}

// onlyOthers reports whether a title says which seasons it has, and it is none of
// these.
func onlyOthers(title string, seasons []int) bool {
	of := releases.Read(title).Seasons()
	return len(seasons) > 0 && len(of) > 0 && !slices.ContainsFunc(of, func(s int) bool { return slices.Contains(seasons, s) })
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
	name := bare
	if !player.IsVideo(name) {
		name += ".mkv" // or what follows the dot of "Dr. Stone" would be taken for one
	}
	if _, num, kind := mux.ParseEpisode(name); num == "" || kind != "" || reBatch.MatchString(bare) || hasRange(bare) {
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
// the most seeded, but those that elsewhere tells of, if not nil, come last.
func merge(ny []nyaa.TorrentItem, to []tosho.Item, elsewhere func(title string) bool, limit int) []Found {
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
		f.hash = hash
		all = append(all, f)
	}
	for _, it := range ny {
		add(Found{Target: it.Target(), Title: it.Title, Site: "Nyaa", Size: it.SizeBytes, Seeders: it.Seeders, Date: it.Date}, it.InfoHash)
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
	for i, f := range out {
		out[i].elsewhere = elsewhere != nil && elsewhere(f.Title)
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
		return cmp.Or(first(!a.elsewhere, !b.elsewhere), first(a.SeaDex, b.SeaDex), first(a.Loose == 0, b.Loose == 0))
	})
	return out[:min(len(out), limit)]
}
