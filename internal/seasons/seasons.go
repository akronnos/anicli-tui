// Package seasons finds what each season folder of an anime is. The catalog
// knows one anime per folder, so "Re-Zero/[2024] … 3rd Season" would show the
// first season's cover and episode count. AniList's public API has every
// season, film and OVA related to an anime, which is what the folders are
// told apart by. Answers are kept on disk. Only the anime's MyAnimeList ID is
// sent, or the name that Search looks for.
package seasons

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
)

// APIURL is AniList's endpoint; tests point it at a local server.
var APIURL = "https://graphql.anilist.co"

const (
	foundTTL   = 14 * 24 * time.Hour // an airing season's episode count is filled in later
	missingTTL = 7 * 24 * time.Hour
)

// Season is what AniList says of one season.
type Season struct {
	Title    string `json:"title,omitempty"`
	Image    string `json:"image,omitempty"`
	Episodes int    `json:"episodes,omitempty"` // 0 when unknown
	Year     int    `json:"year,omitempty"`
	MALID    int64  `json:"mal_id,omitempty"`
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

// IsRelease reports whether a folder's name only tells of a release
// ("[Group] [BD 1080p]"), and nothing of which season it is.
func IsRelease(folder string) bool {
	name, year := clean(folder)
	return name == "" && year == 0
}

func isAnime(anime catalog.Entry, name string, year int) bool {
	if own := anime.Year; year > 0 && own != nil && (int64(year) < *own-1 || int64(year) > *own+1) {
		return false // a remake under the same name
	}
	t := parse(name)
	if t.marked && t.part == 1 {
		// The catalog's entry may be the second season, as Gochuumon's is.
		other := false
		for _, own := range anime.AllTitles() {
			if o := parse(own); o.marked && (t.base == "" || o.base == t.base) {
				if o.season == t.season {
					return true
				}
				other = true
			}
		}
		if other {
			return false
		}
	}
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
	if year == 0 && !sharesWord(t.words, anime) && !isNameOf(anime, t.base) {
		return "", 0, false
	}
	if m := reLeadSeason.FindStringSubmatch(name); m != nil { // "Season 02 Show": titles have it last
		n, _ := strconv.Atoi(m[1])
		return m[2] + " " + ordinal(max(1, n)) + " Season", year, true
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
	reLeadSeason  = regexp.MustCompile(`(?i)^(?:season|temporada)\s+(\d{1,2})\s+(.+)$`)

	reIndex     = regexp.MustCompile(`^\s*\d{1,2}\.\s+`)                         // "02. Show"
	reTagSeason = regexp.MustCompile(`(?i)\[((?:season|temporada)\s*\d{1,2})\]`) // "[Season 02] Show"
	reAlong     = regexp.MustCompile(`\s\+\s.*$`)                                // "Show + Especial"
	reParenYear = regexp.MustCompile(`\(((?:19|20)\d{2})\)`)                     // "Show (2018)"
	reYear      = regexp.MustCompile(`^\s*[\[(](\d{4})(?:\.\d+)?[\])]`)
	reBrackets  = regexp.MustCompile(`\[[^\]]*\]`)
	reTagged    = regexp.MustCompile(`(?i)\([^)]*(?:\d{3,4}p|\bBD\b|\bDVD\b|blu-?ray|\bWEB\b|HEVC|x26[45]|\bTV\b)[^)]*\)`)
)

// Title is what a folder's name says it is of, and the year, 0 when it has
// none: "3. Show 2nd Season (2018) [BD]" gives "Show 2nd Season".
func Title(folder string) (name string, year int) { return clean(folder) }

// clean takes the year, the release tags and what comes along ("+ Especial")
// off a folder's name.
func clean(folder string) (name string, year int) {
	folder = catalog.Undotted(folder)
	if m := reYear.FindStringSubmatch(folder); m != nil {
		year, _ = strconv.Atoi(m[1])
	} else if m := reParenYear.FindStringSubmatch(folder); m != nil {
		year, _ = strconv.Atoi(m[1])
	}
	name = reIndex.ReplaceAllString(folder, "")
	name = reTagSeason.ReplaceAllString(name, " $1 ")
	name = reBrackets.ReplaceAllString(name, " ")
	name = reYear.ReplaceAllString(name, " ")
	name = reTagged.ReplaceAllString(name, " ")
	name = reParenYear.ReplaceAllString(name, " ")
	name = reAlong.ReplaceAllString(name, "")
	return strings.Trim(strings.Join(strings.Fields(strings.ReplaceAll(name, "_", " ")), " "), " -–"), year
}

// title is a name split into what it is called and which season it is.
type title struct {
	base         string // letters and digits only
	words        []string
	season, part int
	marked       bool   // the season or part was written
	before       string // what base has before that
}

func (t title) key() string { return fmt.Sprintf("%s|%d|%d", t.base, t.season, t.part) }

var (
	reOrdinal = regexp.MustCompile(`^(\d{1,2})(?:st|nd|rd|th|a|o)$`)
	reShort   = regexp.MustCompile(`^s(\d{1,2})$`)
	romans    = map[string]int{"ii": 2, "iii": 3, "iv": 4, "v": 5, "vi": 6}
)

func parse(name string) title {
	t := title{season: 1, part: 1}
	words := wordsOf(reParenYear.ReplaceAllString(name, " "))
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
	mark := func(to *int, n int) {
		if !t.marked {
			t.before = strings.Join(t.words, "")
		}
		*to, t.marked = n, true
	}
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
		case m != nil && i > 0 && i == len(words)-1: // "Show 2nd"
			n, _ := strconv.Atoi(m[1])
			mark(&t.season, max(1, n))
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
		case i > 0 && i == len(words)-1 && number(i) > 1 && number(i) < 10 && !kindWords[words[i-1]]: // "Movie 3" isn't a season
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

// isNameOf reports whether base is one of the anime's names, however they are
// divided into words: "You-jitsu" is "Youjitsu".
func isNameOf(anime catalog.Entry, base string) bool {
	return base != "" && slices.ContainsFunc(anime.AllTitles(), func(t string) bool { return parse(t).base == base })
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
	ID        int64  `json:"id,omitempty"`
	IDMal     int64  `json:"idMal"`
	Type      string `json:"type,omitempty"`
	Format    string `json:"format"`
	Status    string `json:"status,omitempty"`
	Episodes  int    `json:"episodes"`
	Duration  int    `json:"duration,omitempty"`
	StartDate struct {
		Year  int `json:"year"`
		Month int `json:"month"`
	} `json:"startDate"`
	Title struct {
		Romaji  string `json:"romaji"`
		English string `json:"english"`
		Native  string `json:"native,omitempty"`
	} `json:"title"`
	Synonyms   []string `json:"synonyms"`
	CoverImage struct {
		Large string `json:"large"`
	} `json:"coverImage"`
	Relations *relations `json:"relations,omitempty"`
}

type relations struct {
	Edges []struct {
		RelationType string `json:"relationType"`
		Node         media  `json:"node"`
	} `json:"edges"`
}

// pick is the anime a name and year are about, among those found, or -1. A
// title has to be the same, or hold every word of the name and be of the same
// year; the season has to agree either way. Taking none is better than
// another season's cover.
func pick(anime catalog.Entry, name string, year int, found []media) int {
	want := parse(name)
	// What tells it from the rest of its family: "Show OVA Tomoyo-hen" is
	// "Show: Tomoyo-hen", while "Show OVA" could be any.
	own := make(map[string]bool)
	for _, t := range anime.AllTitles() {
		for _, w := range parse(t).words {
			own[w] = true
		}
	}
	telling := slices.DeleteFunc(slices.Clone(want.words), func(w string) bool { return kindWords[w] || own[w] })
	if !slices.ContainsFunc(telling, func(w string) bool { return len([]rune(w)) >= 4 }) {
		telling = nil
	}
	best, bestScore, told := -1, 0, 0
	for i, m := range found {
		got := m.StartDate.Year
		if year > 0 && got > 0 && (got < year-1 || got > year+1) {
			continue
		}
		score := 0
		for _, t := range m.titles() {
			p := parse(t)
			if t == "" {
				continue
			}
			if p.season != want.season || p.part != want.part {
				// "Show Gou [Season 4]" is just "Show Gou": the number is the
				// folder's, for a season that has a name of its own.
				if want.marked && !p.marked && p.base == want.base && (year == 0 || year == got) && !isNameOf(anime, p.base) {
					score = max(score, 90)
				}
				// Some call "2nd Season" what others call "Part 2".
				if p.base == want.base && p.season == want.part && p.part == want.season && year == got {
					score = max(score, 95)
				}
				continue
			}
			switch {
			case p.base == want.base:
				score = max(score, 100)
			case year > 0 && year == got && holds(p.words, want.words):
				score = max(score, 50-(len(p.words)-len(want.words)))
			case (year == 0 || year == got) && holds(p.words, telling):
				score = max(score, 1)
			}
		}
		if score == 1 {
			told++
		}
		if score > 0 && year == got {
			score += 10
		}
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	if bestScore <= 11 && told > 1 {
		best = -1 // it could be any of them
	}
	if want.marked && want.part == 1 && (want.base == "" || isNameOf(anime, want.base)) && (best < 0 || want.season == 1) {
		if at := numbered(anime, want.season, year, found); best < 0 && at >= 0 {
			return at
		}
		if at := nth(anime, want.season, year, found); at >= 0 {
			return at
		}
	}
	return best
}

// numbered is the series whose title has the number right after the anime's
// name, whatever it says next ("Show 4th Season: Second Year"). It gives -1
// when there is none, or more than one.
func numbered(anime catalog.Entry, season, year int, found []media) int {
	at := -1
	for i, m := range found {
		if got := m.StartDate.Year; m.Format != "TV" || year > 0 && got > 0 && (got < year-1 || got > year+1) {
			continue
		}
		if slices.ContainsFunc(m.titles(), func(t string) bool {
			p := parse(t)
			return p.marked && p.season == season && p.part == 1 && isNameOf(anime, p.before)
		}) {
			if at >= 0 {
				return -1
			}
			at = i
		}
	}
	return at
}

// nth is the season of that number of an anime whose seasons aren't numbered
// in their titles ("K-On!", "K-On!!"): the series by when they came out. It
// gives -1 when titles do have numbers.
func nth(anime catalog.Entry, season, year int, found []media) int {
	var series []int
	for i, m := range found {
		if m.Format != "TV" || m.StartDate.Year == 0 {
			continue
		}
		if p := parse(m.Title.Romaji); p.season > 1 || p.part > 1 {
			return -1
		}
		if slices.ContainsFunc(m.titles(), func(t string) bool {
			p := parse(t)
			return slices.ContainsFunc(anime.AllTitles(), func(own string) bool {
				o := parse(own).base
				return len(o) > 2 && strings.HasPrefix(p.base, o)
			})
		}) {
			series = append(series, i)
		}
	}
	slices.SortStableFunc(series, func(a, b int) int {
		x, y := found[a].StartDate, found[b].StartDate
		return cmp.Or(cmp.Compare(x.Year, y.Year), cmp.Compare(x.Month, y.Month))
	})
	if len(series) < season {
		return -1
	}
	if got := found[series[season-1]].StartDate.Year; year > 0 && got != year {
		return -1
	}
	return series[season-1]
}

func (m media) titles() []string {
	return append([]string{m.Title.Romaji, m.Title.English}, m.Synonyms...)
}

func (m media) season() Season {
	return Season{Title: m.Title.Romaji, Image: m.CoverImage.Large, Episodes: m.Episodes, Year: m.StartDate.Year, MALID: m.IDMal}
}

// Known is an anime that a folder may turn out to be, such as an entry of
// the user's MyAnimeList.
type Known struct {
	Titles []string
	Year   int
	Month  int
	Series bool // not a film or an OVA
}

// Among is which of known a folder under the anime's is, or -1. It asks
// nobody, and doesn't tell the catalog's own entry (IsAnime does).
func Among(anime catalog.Entry, folder string, known []Known) int {
	name, year, ok := query(anime, folder)
	if !ok {
		return -1
	}
	found := make([]media, len(known))
	for i, k := range known {
		m := &found[i]
		m.StartDate.Year, m.StartDate.Month = k.Year, k.Month
		if k.Series {
			m.Format = "TV"
		}
		if len(k.Titles) > 0 {
			m.Title.Romaji, m.Synonyms = k.Titles[0], k.Titles[1:]
		}
	}
	return pick(anime, name, year, found)
}

var kindWords = map[string]bool{"ova": true, "oad": true, "ona": true, "movie": true, "film": true, "filme": true, "special": true, "especial": true, "gekijouban": true}

// Stated is the season number a folder's name has, 0 when it has none.
func Stated(folder string) int {
	name, _ := clean(folder)
	if t := parse(name); t.marked {
		return t.season
	}
	return 0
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

// Lookup says what the folders under an anime's are, by folder name. Those
// that are not seasons, or that AniList doesn't know, are left out. What is
// known from before is returned along with an error.
func Lookup(ctx context.Context, anime catalog.Entry, folders []string) (map[string]Season, error) {
	of := make([]Of, len(folders))
	for i, f := range folders {
		of[i] = Of{anime, f}
	}
	found, err := LookupAll(ctx, of, false)
	out := make(map[string]Season)
	for i, f := range folders {
		if found[i].Title != "" {
			out[f] = found[i]
		}
	}
	return out, err
}

// Of is a folder under an anime's.
type Of struct {
	Anime  catalog.Entry
	Folder string
}

// LookupAll is Lookup for the folders of several anime, in as few requests.
// What isn't known has no Title. AniList takes only so many requests a
// minute: with wait, more are made when it says so.
func LookupAll(ctx context.Context, folders []Of, wait bool) ([]Season, error) {
	out := make([]Season, len(folders))
	known := loadCache()
	var ask []int64
	for _, f := range folders {
		id := f.Anime.MALID
		if _, _, ok := query(f.Anime, f.Folder); ok && id > 0 && known[id].expired() && !slices.Contains(ask, id) {
			ask = append(ask, id)
		}
	}
	var err error
	if len(ask) > 0 {
		var learned map[int64]family
		learned, err = families(ctx, ask, wait)
		if err == nil {
			saveCache(learned)
		}
		for id, f := range learned {
			if len(f.Members) > 0 || err == nil {
				known[id] = f
			}
		}
	}
	for i, f := range folders {
		name, year, ok := query(f.Anime, f.Folder)
		if !ok {
			continue
		}
		members := known[f.Anime.MALID].Members
		if at := pick(f.Anime, name, year, members); at >= 0 {
			out[i] = members[at].season()
		}
	}
	return out, err
}

const (
	askAtOnce = 50  // anime in one request, as many as AniList gives in a page
	maxFamily = 120 // of one anime
	maxRounds = 6
)

// kin are the relations that lead to other seasons, films and OVAs, and not
// to whatever shares a character.
var kin = map[string]bool{"SEQUEL": true, "PREQUEL": true, "SIDE_STORY": true, "PARENT": true, "ALTERNATIVE": true, "SPIN_OFF": true, "SUMMARY": true, "COMPILATION": true, "CONTAINS": true}

// families finds everything related to each of the anime ids, by their MAL
// IDs. AniList counts what is looked up, not how much comes with it, so all
// go together and bring the relations of their relations. With an error, it
// returns what it had found until then.
func families(ctx context.Context, ids []int64, wait bool) (map[int64]family, error) {
	info := make(map[int64]media)
	links := make(map[int64][]int64)
	learn := func(m media) {
		if _, dup := info[m.IDMal]; !dup {
			bare := m
			bare.Relations = nil
			info[m.IDMal] = bare
		}
		if m.Relations == nil || links[m.IDMal] != nil {
			return
		}
		to := []int64{}
		for _, e := range m.Relations.Edges {
			if e.Node.Type == "ANIME" && e.Node.IDMal > 0 && kin[e.RelationType] {
				to = append(to, e.Node.IDMal)
			}
		}
		links[m.IDMal] = to
	}
	// reach is an anime and what it leads to, nearest first.
	reach := func(id int64) []int64 {
		out := []int64{id}
		seen := map[int64]bool{id: true}
		for i := 0; i < len(out); i++ {
			for _, to := range links[out[i]] {
				if !seen[to] && len(out) < maxFamily {
					seen[to] = true
					out = append(out, to)
				}
			}
		}
		return out
	}

	asked := make(map[int64]bool)
	todo := slices.Clone(ids)
	var err error
	for round := 0; round < maxRounds && len(todo) > 0 && err == nil; round++ {
		for len(todo) > 0 && err == nil {
			batch := todo[:min(len(todo), askAtOnce)]
			todo = todo[len(batch):]
			var found []media
			if found, err = patiently(ctx, wait, func() ([]media, error) { return fetch(ctx, batch) }); err != nil {
				break
			}
			for _, id := range batch {
				asked[id] = true
			}
			for _, m := range found {
				learn(m)
				if m.Relations != nil {
					for _, e := range m.Relations.Edges {
						if e.Node.Type == "ANIME" && e.Node.IDMal > 0 && kin[e.RelationType] {
							learn(e.Node)
							if e.Node.Relations != nil {
								for _, f := range e.Node.Relations.Edges {
									if f.Node.Type == "ANIME" && f.Node.IDMal > 0 && kin[f.RelationType] {
										learn(f.Node)
									}
								}
							}
						}
					}
				}
			}
		}
		todo = nil
		for _, id := range ids {
			for _, r := range reach(id) {
				if links[r] == nil && !asked[r] && !slices.Contains(todo, r) {
					todo = append(todo, r)
				}
			}
		}
	}
	out := make(map[int64]family, len(ids))
	for _, id := range ids {
		f := family{At: time.Now().Unix(), V: cacheVersion}
		for _, r := range reach(id) {
			if m, ok := info[r]; ok {
				f.Members = append(f.Members, m)
			}
		}
		out[id] = f
	}
	return out, err
}

var client = &http.Client{Timeout: 15 * time.Second}

// errBusy is AniList's answer to too many requests.
type errBusy struct{ after time.Duration }

func (errBusy) Error() string { return i18n.T("AniList: too many requests for now") }

// patiently does ask and, with wait, again when AniList has had too many
// requests.
func patiently(ctx context.Context, wait bool, ask func() ([]media, error)) ([]media, error) {
	for try := 0; ; try++ {
		found, err := ask()
		var busy errBusy
		if !wait || try == 3 || !errors.As(err, &busy) {
			return found, err
		}
		select {
		case <-time.After(busy.after):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

const relationsQuery = `query($ids:[Int]){Page(perPage:50){media(idMal_in:$ids,type:ANIME){...m relations{edges{relationType node{type ...m relations{edges{relationType node{type ...m}}}}}}}}} ` +
	mediaFields

const mediaFields = `fragment m on Media{id idMal format status episodes startDate{year month} title{romaji english native} synonyms coverImage{large}}`

// fetch gets the anime of the MAL IDs with their relations, two steps away.
func fetch(ctx context.Context, ids []int64) ([]media, error) {
	return getPage(ctx, relationsQuery, map[string]any{"ids": ids})
}

// getPage gets a page of anime.
func getPage(ctx context.Context, query string, variables map[string]any) ([]media, error) {
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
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
		if asked := (*url.Error)(nil); errors.As(err, &asked) {
			err = asked.Err // the address says nothing
		}
		return nil, fmt.Errorf("AniList: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("AniList: %w", err)
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		after, err := strconv.Atoi(resp.Header.Get("Retry-After"))
		if err != nil {
			after = 30
		}
		return nil, errBusy{time.Duration(min(max(after, 0), 65)) * time.Second}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("AniList: HTTP %d", resp.StatusCode)
	}
	var answer struct {
		Data struct {
			Page *struct {
				Media []media `json:"media"`
			} `json:"Page"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, fmt.Errorf("AniList: %w", err)
	}
	if answer.Data.Page == nil {
		return nil, i18n.Error("AniList: incomplete answer")
	}
	return answer.Data.Page.Media, nil
}

// --- Cache ---

// family is an anime with all that is related to it. Without members,
// AniList doesn't know it.
type family struct {
	Members []media `json:"members,omitempty"`
	At      int64   `json:"at"`
	V       int     `json:"v,omitempty"`
}

const cacheVersion = 4

func (f family) expired() bool {
	if f.V != cacheVersion {
		return true
	}
	ttl := foundTTL
	if len(f.Members) == 0 {
		ttl = missingTTL
	}
	return time.Since(time.Unix(f.At, 0)) > ttl
}

var cacheMu sync.Mutex

func cachePath() string { return filepath.Join(config.CacheDir(), "seasons.json") }

func loadCache() map[int64]family {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	return readCache()
}

func readCache() map[int64]family {
	out := make(map[int64]family)
	if raw, err := os.ReadFile(cachePath()); err == nil {
		if json.Unmarshal(raw, &out) != nil {
			return make(map[int64]family)
		}
	}
	return out
}

// saveCache adds what was learned; not being able to only costs asking again.
func saveCache(learned map[int64]family) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	all := readCache()
	for k, f := range all {
		if f.expired() {
			delete(all, k)
		}
	}
	for k, f := range learned {
		all[k] = f
	}
	if raw, err := json.Marshal(all); err == nil {
		_ = config.WriteFileSecure(cachePath(), raw)
	}
}
