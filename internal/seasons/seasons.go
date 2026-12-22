// Package seasons finds what each season folder of an anime is. The catalog
// knows one anime per folder, so "Re-Zero/[2024] … 3rd Season" would show the
// first season's cover and episode count. AniList's public API tells them
// apart: every folder of an anime goes in one request, and answers are kept
// on disk. Only titles are sent.
package seasons

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/paths"
)

// APIURL is AniList's endpoint; tests point it at a local server.
var APIURL = "https://graphql.anilist.co"

const (
	foundTTL   = 14 * 24 * time.Hour // an airing season's episode count is filled in later
	missingTTL = 7 * 24 * time.Hour
	batchSize  = 12 // folders asked about in one request
)

// Season is what AniList says of one season.
type Season struct {
	Title    string `json:"title,omitempty"`
	Image    string `json:"image,omitempty"`
	Episodes int    `json:"episodes,omitempty"` // 0 when unknown
	Year     int    `json:"year,omitempty"`
}

// Folder is the folder of path right under the anime's own, the one a season
// has, or "" when path is not inside one.
func Folder(anime catalog.Entry, path string) string {
	root, segs := paths.SplitRemote(anime.Folder()), paths.SplitRemote(path)
	if len(root) == 0 || len(segs) <= len(root) || !strings.EqualFold(strings.Join(root, "/"), strings.Join(segs[:len(root)], "/")) {
		return ""
	}
	return segs[len(root)]
}

// IsAnime reports whether a folder under the anime's is the catalog's own
// entry (its first season, or a release of it: "[BD 1080p]"), so what the
// catalog says is true of it.
func IsAnime(anime catalog.Entry, folder string) bool {
	name, year := clean(folder)
	return name == "" && year == 0 || isAnime(anime, name, year)
}

func isAnime(anime catalog.Entry, name string, year int) bool {
	if own := anime.Year; year > 0 && own != nil && (int64(year) < *own-1 || int64(year) > *own+1) {
		return false // a remake under the same name
	}
	t := parse(name)
	for _, own := range anime.AllTitles() {
		if o := parse(own); o.key() == t.key() || t.base == "" && t.marked && t.season == o.season && t.part == o.part {
			return true
		}
	}
	return false
}

// Asks reports whether folder looks like a season other than the catalog's
// own entry, so that Lookup would ask about it.
func Asks(anime catalog.Entry, folder string) bool {
	_, _, ok := query(anime, folder)
	return ok
}

// Named takes from the names of an item, its own first and then those of the
// folders above, the one that says it is a later season, or "" when none
// does. Unlike a folder of an anime, any of them may be about anything, so
// only a written season counts.
func Named(names []string) string {
	for _, n := range names {
		if reFile.MatchString(n) { // episodes don't count, their folder does
			continue
		}
		name, _ := clean(reContainer.ReplaceAllString(n, ""))
		if t := parse(name); t.season > 1 || t.part > 1 {
			return name
		}
		return ""
	}
	return ""
}

// query is what to search for to know what a folder is. Folders of extras,
// of releases ("[BD]") and the anime's own season aren't asked about.
func query(anime catalog.Entry, folder string) (title string, year int, ok bool) {
	name, year := clean(folder)
	t := parse(name)
	switch {
	case isAnime(anime, name, year), t.base == "" && !t.marked:
		return "", 0, false
	case t.base == "": // "Season 2"
		title = anime.Name + " " + ordinal(t.season) + " Season"
		if t.part > 1 {
			title += " Part " + strconv.Itoa(t.part)
		}
		return title, year, true
	}
	if year == 0 && !sharesWord(t.words, anime) {
		return "", 0, false
	}
	return reShortSeason.ReplaceAllStringFunc(name, func(s string) string { // "S2" is not found
		n, _ := strconv.Atoi(strings.TrimLeft(s, " Ss"))
		if n < 1 {
			return s
		}
		return " " + ordinal(n) + " Season"
	}), year, true
}

var (
	reFile        = regexp.MustCompile(`(?i)\.(?:mkv|mp4|avi|webm|m4v|mov|ts|m2ts|wmv|ass|srt)$`)
	reContainer   = regexp.MustCompile(`(?i)(?:\.part\d+)?\.tar\.enc$`)
	reShortSeason = regexp.MustCompile(`(?i)\sS\d{1,2}\b`)

	reYear     = regexp.MustCompile(`^\s*[\[(](\d{4})(?:\.\d+)?[\])]`)
	reBrackets = regexp.MustCompile(`\[[^\]]*\]`)
	reTagged   = regexp.MustCompile(`(?i)\([^)]*(?:\d{3,4}p|\bBD\b|\bDVD\b|blu-?ray|\bWEB\b|HEVC|x26[45]|\bTV\b)[^)]*\)`)
)

// clean takes the year and the release tags off a folder's name.
func clean(folder string) (name string, year int) {
	if m := reYear.FindStringSubmatch(folder); m != nil {
		year, _ = strconv.Atoi(m[1])
	}
	name = reBrackets.ReplaceAllString(folder, " ")
	name = reYear.ReplaceAllString(name, " ")
	name = reTagged.ReplaceAllString(name, " ")
	return strings.Trim(strings.Join(strings.Fields(strings.ReplaceAll(name, "_", " ")), " "), " -–"), year
}

// title is a name split into what it is called and which season it is.
type title struct {
	base         string // letters and digits only
	words        []string
	season, part int
	marked       bool // the season or part was written
}

func (t title) key() string { return fmt.Sprintf("%s|%d|%d", t.base, t.season, t.part) }

var (
	reOrdinal = regexp.MustCompile(`^(\d{1,2})(?:st|nd|rd|th|a|o)$`)
	reShort   = regexp.MustCompile(`^s(\d{1,2})$`)
	romans    = map[string]int{"ii": 2, "iii": 3, "iv": 4, "v": 5, "vi": 6}
)

func parse(name string) title {
	t := title{season: 1, part: 1}
	words := wordsOf(name)
	number := func(i int) int {
		if i < 0 || i >= len(words) {
			return 0
		}
		n, err := strconv.Atoi(words[i])
		if err != nil || n < 1 || n > 30 {
			return 0
		}
		return n
	}
	mark := func(to *int, n int) { *to, t.marked = n, true }
	for i := 0; i < len(words); i++ {
		w := words[i]
		next := ""
		if i+1 < len(words) {
			next = words[i+1]
		}
		isSeason := func(s string) bool { return s == "season" || s == "temporada" }
		switch m := reOrdinal.FindStringSubmatch(w); {
		case m != nil && isSeason(next):
			n, _ := strconv.Atoi(m[1])
			mark(&t.season, n)
			i++
		case number(i) > 0 && next == "temporada":
			mark(&t.season, number(i))
			i++
		case isSeason(w) && number(i+1) > 0:
			mark(&t.season, number(i+1))
			i++
		case (w == "part" || w == "parte" || w == "cour") && number(i+1) > 0:
			mark(&t.part, number(i+1))
			i++
		case reShort.MatchString(w):
			n, _ := strconv.Atoi(w[1:])
			mark(&t.season, max(1, n))
		case i > 0 && i == len(words)-1 && romans[w] > 0:
			mark(&t.season, romans[w])
		case i > 0 && i == len(words)-1 && number(i) > 1 && number(i) < 10:
			mark(&t.season, number(i))
		default:
			t.words = append(t.words, w)
		}
	}
	t.base = strings.Join(t.words, "")
	return t
}

func wordsOf(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(" -–:._/()[]~,!?\"“”", r) }) {
		if w := catalog.Normalize(f); w != "" {
			out = append(out, w)
		}
	}
	return out
}

func sharesWord(words []string, anime catalog.Entry) bool {
	own := make(map[string]bool)
	for _, n := range anime.AllTitles() {
		for _, w := range wordsOf(n) {
			own[w] = true
		}
	}
	for _, w := range words {
		if len([]rune(w)) >= 4 && own[w] {
			return true
		}
	}
	return false
}

func ordinal(n int) string {
	switch n {
	case 1:
		return "1st"
	case 2:
		return "2nd"
	case 3:
		return "3rd"
	}
	return strconv.Itoa(n) + "th"
}

// media is one anime of an AniList answer.
type media struct {
	Format    string `json:"format"`
	Episodes  int    `json:"episodes"`
	StartDate struct {
		Year int `json:"year"`
	} `json:"startDate"`
	Title struct {
		Romaji  string `json:"romaji"`
		English string `json:"english"`
	} `json:"title"`
	Synonyms   []string `json:"synonyms"`
	CoverImage struct {
		Large string `json:"large"`
	} `json:"coverImage"`
}

// pick is the anime a name and year are about. A title has to be the same,
// or hold every word of the name and be of the same year; the season has to
// agree either way. Taking none is better than another season's cover.
func pick(name string, year int, found []media) (Season, bool) {
	want := parse(name)
	best, bestScore := -1, 0
	for i, m := range found {
		got := m.StartDate.Year
		if year > 0 && got > 0 && (got < year-1 || got > year+1) {
			continue
		}
		score := 0
		for _, t := range append([]string{m.Title.Romaji, m.Title.English}, m.Synonyms...) {
			p := parse(t)
			if t == "" || p.season != want.season || p.part != want.part {
				continue
			}
			switch {
			case p.base == want.base:
				score = max(score, 100)
			case year > 0 && year == got && holds(p.words, want.words):
				score = max(score, 50-(len(p.words)-len(want.words)))
			}
		}
		if score > 0 && year == got {
			score += 10
		}
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	if best < 0 {
		return Season{}, false
	}
	m := found[best]
	return Season{Title: m.Title.Romaji, Image: m.CoverImage.Large, Episodes: m.Episodes, Year: m.StartDate.Year}, true
}

func holds(words, all []string) bool {
	in := make(map[string]bool, len(words))
	for _, w := range words {
		in[w] = true
	}
	for _, w := range all {
		if !in[w] {
			return false
		}
	}
	return len(all) > 0
}

// --- Asking ---

type asked struct {
	folder, title string
	year          int
}

func (a asked) key() string { return strings.ToLower(a.title) + "|" + strconv.Itoa(a.year) }

// Lookup says what the folders under an anime's are, by folder name. Those
// that are not seasons, or that AniList doesn't know, are left out. What is
// known from before is returned along with an error.
func Lookup(ctx context.Context, anime catalog.Entry, folders []string) (map[string]Season, error) {
	out := make(map[string]Season)
	known := loadCache()
	var ask []asked
	seen := make(map[string]bool)
	for _, f := range folders {
		t, y, ok := query(anime, f)
		if !ok || seen[f] {
			continue
		}
		seen[f] = true
		a := asked{folder: f, title: t, year: y}
		if c, ok := known[a.key()]; ok && !c.expired() {
			if c.Title != "" {
				out[f] = c.Season
			}
			continue
		}
		ask = append(ask, a)
	}
	for len(ask) > 0 {
		batch := ask[:min(len(ask), batchSize)]
		ask = ask[len(batch):]
		answers, err := fetch(ctx, batch)
		if err != nil {
			return out, err
		}
		learned := make(map[string]cached, len(batch))
		for i, a := range batch {
			s, ok := pick(a.title, a.year, answers[i])
			if ok {
				out[a.folder] = s
			}
			learned[a.key()] = cached{Season: s, At: time.Now().Unix()}
		}
		saveCache(learned)
	}
	return out, nil
}

var client = &http.Client{Timeout: 15 * time.Second}

// fetch searches for every title in one request.
func fetch(ctx context.Context, batch []asked) ([][]media, error) {
	var params, fields strings.Builder
	vars := make(map[string]string, len(batch))
	for i, a := range batch {
		fmt.Fprintf(&params, "$s%d:String ", i)
		fmt.Fprintf(&fields, "s%d:Page(perPage:8){media(search:$s%d,type:ANIME){...m}} ", i, i)
		vars[fmt.Sprintf("s%d", i)] = a.title
	}
	body, err := json.Marshal(map[string]any{
		"query":     "query(" + params.String() + "){" + fields.String() + "} fragment m on Media{format episodes startDate{year} title{romaji english} synonyms coverImage{large}}",
		"variables": vars,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, APIURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("AniList: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("AniList: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("AniList: HTTP %d", resp.StatusCode)
	}
	var answer struct {
		Data map[string]*struct {
			Media []media `json:"media"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, fmt.Errorf("AniList: %w", err)
	}
	out := make([][]media, len(batch))
	for i := range batch {
		page := answer.Data[fmt.Sprintf("s%d", i)]
		if page == nil {
			return nil, errors.New("AniList: resposta incompleta")
		}
		out[i] = page.Media
	}
	return out, nil
}

// --- Cache ---

// cached is an answer; without a title, AniList knows none.
type cached struct {
	Season
	At int64 `json:"at"`
}

func (c cached) expired() bool {
	ttl := foundTTL
	if c.Title == "" {
		ttl = missingTTL
	}
	return time.Since(time.Unix(c.At, 0)) > ttl
}

var cacheMu sync.Mutex

func cachePath() string { return filepath.Join(config.CacheDir(), "seasons.json") }

func loadCache() map[string]cached {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	return readCache()
}

func readCache() map[string]cached {
	out := make(map[string]cached)
	if raw, err := os.ReadFile(cachePath()); err == nil {
		if json.Unmarshal(raw, &out) != nil {
			return make(map[string]cached)
		}
	}
	return out
}

// saveCache adds what was learned; not being able to only costs asking again.
func saveCache(learned map[string]cached) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	all := readCache()
	for k, c := range all {
		if c.expired() {
			delete(all, k)
		}
	}
	for k, c := range learned {
		all[k] = c
	}
	if raw, err := json.Marshal(all); err == nil {
		_ = config.WriteFileSecure(cachePath(), raw)
	}
}
