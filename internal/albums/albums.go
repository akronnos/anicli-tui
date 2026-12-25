// Package albums finds the covers of the singles and soundtracks of an anime.
// Apple's index of its store, which needs no account, has most of what was
// ever sold, and lists all that is of an anime by its Japanese name.
package albums

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"anicli-tui/internal/catalog"

	"golang.org/x/text/unicode/norm"
	"golang.org/x/time/rate"
)

const apple = "https://itunes.apple.com/search"

// APIURL is Apple's index, replaced in tests.
var APIURL = apple

// Album is what is known of one.
type Album struct {
	Names       []string // what its songs and its folder call it
	Artist      string
	Songs       []int // how many it has: on this disc, and on all of them
	Year, Month int   // when it was sold; 0 when unknown
}

var (
	reDated   = regexp.MustCompile(`^\s*(\d{4})(?:[.\-](\d{2}))?(?:[.\-]\d{2})?\s+-\s+`)      // "2017.08.23 - Show TV OP - Song"
	reNumbers = regexp.MustCompile(`[(\[]\s*(?:[A-Z]{2,5}[A-Z\d]*-?\d[\w~-]*|NA)\s*[)\]].*$`) // "(POCS-1615) mp3"
	reArtist  = regexp.MustCompile(`\[([^\[\]]*\pL[^\[\]]*)\]\s*$`)                           // "Song [Singer]"
	reNothing = regexp.MustCompile(`(?i)^(?:unknown (?:artist|album|title)|不明な.*|v\.\s?a\.?|\?+)$`)
)

// New is the album that a folder's name and the tags of its songs tell of.
func New(folder string, t Tags, songs ...int) Album {
	a := Album{Artist: t.Artist, Songs: songs, Year: t.Year}
	folder = strings.ReplaceAll(folder, "_", " ")
	if m := reDated.FindStringSubmatch(folder); m != nil {
		a.Year, _ = strconv.Atoi(m[1])
		a.Month, _ = strconv.Atoi(m[2])
		folder = folder[len(m[0]):]
	}
	folder = strings.TrimSpace(reNumbers.ReplaceAllString(folder, ""))
	if m := reArtist.FindStringSubmatchIndex(folder); m != nil {
		if a.Artist == "" {
			a.Artist = folder[m[2]:m[3]]
		}
		folder = strings.TrimSpace(folder[:m[0]])
	}
	if reNothing.MatchString(a.Artist) {
		a.Artist = ""
	}
	for _, n := range []string{t.Album, folder} {
		if n != "" && !reNothing.MatchString(n) {
			a.Names = append(a.Names, n)
		}
	}
	return a
}

// how some albums were looked for, which tells something about them.
type how int

const (
	byAnime how = iota
	byArtist
	byTitle
)

// Find gives the addresses of the covers of some albums of an anime, "" for
// those that aren't known for sure. names are the anime's. It asks as long as
// ctx lets it: for what is of the anime, and then for each of the others.
func Find(ctx context.Context, names []string, some []Album) []string {
	covers, left := make([]string, len(some)), make([]bool, len(some))
	before, learned, now := loadCache(), make(map[string]remembered), time.Now().Unix()
	for i, a := range some {
		r, ok := before[a.key(names, "")]
		covers[i], left[i] = r.Cover, !ok
	}
	answers := make(map[string][]result)  // by term
	inVain := make(map[string]remembered) // the terms that didn't tell of an album
	look := func(term string, by how, which func(int) bool) bool {
		var of []int
		for i := range some {
			if left[i] && which(i) {
				of = append(of, i)
			}
		}
		found, known := answers[term]
		if !known {
			if !slices.ContainsFunc(of, func(i int) bool { _, asked := before[some[i].key(names, term)]; return !asked }) {
				return true // by a search that ended before its time
			}
			var err error
			if found, err = search(ctx, term); err != nil {
				return false
			}
			answers[term] = found
		}
		for _, i := range of {
			if j := pick(some[i], names, found, by); j >= 0 {
				covers[i], left[i] = found[j].cover(), false
				learned[some[i].key(names, "")] = remembered{covers[i], now}
			} else {
				inVain[some[i].key(names, term)] = remembered{At: now}
			}
		}
		return true
	}
	if ask(names, some, left, look) {
		clear(inVain)
		for i, a := range some {
			if left[i] {
				learned[a.key(names, "")] = remembered{At: now}
			}
		}
	}
	maps.Copy(learned, inVain)
	saveCache(learned)
	return covers
}

// ask looks for the albums that are left. It stops, and returns false, when
// look fails. The same may be looked for twice, which asks nobody again.
func ask(names []string, some []Album, left []bool, look func(term string, by how, which func(int) bool) bool) bool {
	for _, term := range terms(names) {
		if !look(term, byAnime, func(int) bool { return true }) {
			return false
		}
	}
	for _, ofCharacters := range []bool{false, true} { // which are seldom sold
		// All of the artist's come first, as titles may be in Japanese there.
		for _, way := range []struct {
			by   how
			term func(a Album, title string) string
		}{
			{byArtist, func(a Album, _ string) string {
				if strings.ContainsAny(a.artist(), "&,;/、・×") {
					return "" // several of them
				}
				return a.artist()
			}},
			{byTitle, func(a Album, title string) string { return title + " " + a.artist() }},
			{byTitle, func(_ Album, title string) string { return title }},
		} {
			for i, a := range some {
				title := a.title(names)
				term := strings.TrimSpace(way.term(a, title))
				if !left[i] || (kindsOf(a.Names...)&(character|drama) != 0) != ofCharacters || term == "" || way.by == byTitle && title == "" {
					continue
				}
				if !look(term, way.by, func(j int) bool { return j == i || way.by == byArtist && some[j].Artist == a.Artist }) {
					return false
				}
			}
		}
	}
	return true
}

// terms are what to look for to be told of all that is of an anime.
func terms(names []string) (out []string) {
	add := func(japanese bool) {
		for _, n := range names {
			if japaneseText(n) == japanese {
				if n = strings.TrimSpace(reAside.ReplaceAllString(n, " ")); n != "" && !slices.Contains(out, n) {
					out = append(out, n)
					return
				}
			}
		}
	}
	add(true)
	add(false)
	return out
}

// title is what the album is called, without what says which anime it is of,
// or "" when it has no name of its own.
func (a Album) title(names []string) string {
	for _, n := range a.Names {
		for _, p := range slices.Backward(pieces(unquoted(n))) {
			if f := fold(p); tells(f) && !isName(f, names) {
				return p
			}
		}
	}
	return ""
}

// artist is who to look for, or "" when it is nobody in particular.
func (a Album) artist() string {
	if len(artistWords(a.Artist)) == 0 {
		return ""
	}
	return strings.TrimSpace(reAside.ReplaceAllString(a.Artist, " "))
}

var (
	// reAside is what comes in brackets in a name: "×××HOLiC（ホリック）".
	reAside = regexp.MustCompile(`[(（\[][^)）\]]*[)）\]]`)
	reSplit = regexp.MustCompile(`[「」『』【】〈〉《》<>"“”()（）\[\]/／|~～〜]|\s[-–—]\s|_-_`)
	// reImitation is said by what isn't the album, but played after it.
	reImitation = regexp.MustCompile(`(?i)カバー|オルゴール|ピアノ|演奏|カラオケ|リアル・インスト|ガイド|アニソン魂|karaoke|\borgel\b|music box|\bpiano\b|\bcovers?\b|tribute|\blo-?fi\b|\(from:? |\[from |"from |in the style of|first take|[(\[](?:[^)\]]*\s)?(?:live|remix(?:es)?|instrumental|acoustic)(?:\s[^)\]]*)?[)\]]`)
	reNumber    = regexp.MustCompile(`(?i)(?:vol(?:ume)?|soundtracks?|サウンド・?トラック|\bost|\bpart|album|アルバム)[\s.\-]*(\d{1,2}|[ivx]{1,4})(?:[^\pL\d]|$)`)
)

const (
	soundtrack = 1 << iota
	opening
	ending
	character
	drama
)

// kinds of albums, in that order: those of one kind aren't of another.
var kinds = []*regexp.Regexp{
	regexp.MustCompile(`(?i)sound\s*tracks?|\bosts?\b|\bbgm\b|サウンド\s*・?\s*トラック|サントラ|音楽集`),
	regexp.MustCompile(`(?i)\bop\d*\b|opening|オープニング`),
	regexp.MustCompile(`(?i)\bed\d*\b|ending|エンディング`),
	regexp.MustCompile(`(?i)chara(?:cter)?\s*songs?|キャラクター\s*・?\s*ソング|キャラソン`),
	regexp.MustCompile(`(?i)drama|ドラマ`),
}

func kindsOf(names ...string) (out int) {
	for i, re := range kinds {
		if slices.ContainsFunc(names, func(n string) bool { return re.MatchString(strings.ReplaceAll(n, "_", " ")) }) {
			out |= 1 << i
		}
	}
	return out
}

// pieces splits a title at its quotes, brackets and dashes: what an opening is
// called is one of them in `TVアニメ「Show」OPテーマ「Song」 - EP`.
func pieces(title string) (out []string) {
	for _, p := range reSplit.Split(title, -1) {
		if p = strings.TrimSpace(strings.ReplaceAll(p, "_", " ")); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// unquoted leaves out the quotes that a title may have in it: `Don't say "lazy"`.
func unquoted(title string) string {
	return strings.NewReplacer(`"`, "", "“", "", "”", "").Replace(title)
}

func fold(s string) string { return catalog.Normalize(s) }

// rePlain is a piece of a title that any album may have.
var rePlain = regexp.MustCompile(`^(?:(?:soundtrack|ost|vol)(?:i{1,3}|iv|vi{0,3}|ix|x)$|(?:tv|tva|ova|movie|anime|the|complete|best|vocal|mini|full|first|limited|normal|special|cd|dvd|disc|disk|mp3|flac|op|ed|in|insert|opening|ending|theme|themes|song|songs|single|singles|ep|album|albums|collection|original|sound|soundtrack|soundtracks|ost|track|tracks|music|character|drama|edition|ver|version|vol|part|na)\d*|\d+)+$`)

// tells reports whether a piece of a title tells an album from others.
func tells(folded string) bool {
	return utf8.RuneCountInString(folded) >= 2 && !rePlain.MatchString(folded) && !slices.ContainsFunc(kinds, func(re *regexp.Regexp) bool { return re.FindString(folded) == folded })
}

func isName(folded string, names []string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return fold(n) == folded })
}

// own are the pieces of an album's names that tell it from others: not "Show
// Original Soundtrack 2", as those of one anime are alike.
func (a Album) own(names []string) (out []string) {
	for _, n := range a.Names {
		for _, p := range slices.Concat(pieces(n), pieces(unquoted(n))) {
			f := fold(p)
			rest := f
			for _, name := range names {
				rest = strings.Replace(rest, cmp.Or(fold(name), "\x00"), "", 1)
			}
			if tells(f) && tells(rest) {
				out = append(out, f)
			}
		}
	}
	return out
}

// says reports whether a title is one of own, or has it: "OP&ED My Soul, Your
// Beats!". Short ones may be a part of any other.
func says(title string, own []string) bool {
	return slices.ContainsFunc(slices.Concat(pieces(title), pieces(unquoted(title))), func(p string) bool {
		return slices.ContainsFunc(own, func(o string) bool {
			return fold(p) == o || utf8.RuneCountInString(o) >= cmp.Or(map[bool]int{true: 5}[japaneseText(o)], 10) && within(o, p)
		})
	})
}

// within reports whether some whole words of a title are what is folded: "Vol.
// I" isn't in "Vol. IV". Japanese has none, so that only a number tells.
func within(folded, title string) bool {
	if japaneseText(folded) {
		_, after, ok := strings.Cut(fold(title), folded)
		return ok && (after == "" || after[0] < '0' || after[0] > '9')
	}
	words := strings.FieldsFunc(title, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	for i := range words {
		some := ""
		for _, w := range words[i:] {
			if some += fold(w); len(some) >= len(folded) {
				break
			}
		}
		if some == folded {
			return true
		}
	}
	return false
}

// far is what is said of months and years that aren't known.
const far = 1 << 10

// apart tells how many months and years are between the album and what the
// store has.
func (a Album) apart(r result) (months, years int) {
	y, m := r.when()
	if a.Year == 0 || y == 0 {
		return far, far
	}
	years = max(a.Year-y, y-a.Year)
	if a.Month == 0 {
		return far, years
	}
	months = (a.Year*12 + a.Month) - (y*12 + m)
	return max(months, -months), years
}

// pick is which of the found albums is this one, or -1. Taking none is better
// than the cover of another.
func pick(a Album, names []string, found []result, by how) int {
	own, kind, number := a.own(names), kindsOf(a.Names...), numberOf(a.Names...)
	imitates := slices.ContainsFunc(a.Names, reImitation.MatchString)
	best, score, tie := -1, 0, false
	for i, r := range found {
		if r.Artwork == "" || !imitates && (reImitation.MatchString(r.Title) || r.Genre == "Karaoke") {
			continue
		}
		k, n := kindsOf(r.Title), numberOf(r.Title)
		if kind != 0 && k != 0 && kind&k == 0 || number > 0 && n > 0 && number != n {
			continue
		}
		titled := says(r.Title, own)
		whole := titled && slices.ContainsFunc(a.Names, func(n string) bool { return fold(n) == fold(r.Title) })
		ofAnime, songs, same := mentions(r.Title, names), slices.Contains(a.Songs, r.Songs), kind&k != 0
		artist := sameArtist(a.Artist, r.Artist)
		months, years := a.apart(r)
		soon := months <= 1 || months == far && years == 0 // as far as it is known

		points := 0
		switch {
		case titled && artist > 0,
			titled && artist == 0 && ofAnime && (songs || whole || soon && r.Songs > 1), // whole: sold again, years later
			titled && artist == 0 && by == byArtist && years <= 1,
			titled && artist == 0 && by == byTitle && songs && soon,
			titled && artist < 0 && ofAnime && songs && r.Songs > 1 && years <= 1: // the label's name
			points = 20
		case titled && artist < 0 || !ofAnime && artist <= 0 && !(artist == 0 && by == byArtist):
			continue
		// The title may be in Japanese, or be of the regular edition.
		case songs && months <= 1,
			songs && soon && (same || artist > 0 || by == byArtist),
			ofAnime && songs && r.Songs >= 10 && same && number == n && (number > 0 || years <= 1),
			artist > 0 && months == 0,
			ofAnime && months <= 1 && kind&k&(soundtrack|opening|ending) != 0 && number == n:
			points = 10
		default:
			continue
		}
		for _, sign := range []struct {
			so   bool
			adds int
		}{{ofAnime, 2}, {artist > 0, 2}, {songs, 3}, {months == 0, 2}, {years <= 1, 2}, {years == 0, 1}, {same, 1}, {number > 0 && number == n, 1}} {
			if sign.so {
				points += sign.adds
			}
		}
		switch {
		case points > score:
			best, score, tie = i, points, false
		case points == score && fold(found[best].Title) != fold(r.Title):
			tie = true
		}
	}
	if tie && score < 20 {
		return -1 // it could be any of them
	}
	return best
}

// mentions reports whether a title says one of the anime's names. Short ones
// may be a part of anything.
func mentions(title string, names []string) bool {
	title = fold(title)
	return slices.ContainsFunc(names, func(n string) bool {
		n = fold(reAside.ReplaceAllString(n, " "))
		return utf8.RuneCountInString(n) >= cmp.Or(map[bool]int{true: 3}[japaneseText(n)], 5) && strings.Contains(title, n)
	})
}

// numberOf is the one that a soundtrack has in a series of them, or 0.
func numberOf(names ...string) int {
	for _, n := range names {
		if m := reNumber.FindStringSubmatch(norm.NFKC.String(strings.ReplaceAll(n, "_", " "))); m != nil {
			if i := slices.Index([]string{"", "i", "ii", "iii", "iv", "v", "vi", "vii", "viii", "ix", "x"}, strings.ToLower(m[1])); i > 0 {
				return i
			}
			i, _ := strconv.Atoi(m[1])
			return i
		}
	}
	return 0
}

// sameArtist is 1 when both names are of one artist, whichever comes first,
// -1 when they are not, and 0 when that can't be told: one is in Japanese.
func sameArtist(a, b string) int {
	x, y := artistWords(a), artistWords(b)
	if len(x) == 0 || len(y) == 0 {
		return 0
	}
	if japaneseText(a) != japaneseText(b) {
		return 0
	}
	if japaneseText(a) {
		if s, t := strings.Join(x, ""), strings.Join(y, ""); strings.Contains(s, t) || strings.Contains(t, s) {
			return 1
		}
		return -1
	}
	if len(x) > len(y) {
		x, y = y, x
	}
	for _, w := range x {
		if !slices.Contains(y, w) {
			return -1
		}
	}
	if len(x) == 1 && len(y) > 1 {
		return 0 // half a name
	}
	return 1
}

// artistWords are the words of a name, as long vowels are written the short
// way: "Ryouko" is "Ryoko". It has none for "various".
func artistWords(s string) (out []string) {
	for _, w := range strings.FieldsFunc(reAside.ReplaceAllString(s, " "), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if w = fold(w); w != "" && !slices.Contains([]string{"feat", "ft", "with", "starring", "cv", "and", "va", "various", "artists", "artist", "unknown"}, w) {
			out = append(out, strings.NewReplacer("ou", "o", "oo", "o", "uu", "u", "oh", "o").Replace(w))
		}
	}
	return out
}

func japaneseText(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana) })
}

// --- Asking ---

// result is one album of the store.
type result struct {
	Artist  string `json:"artistName"`
	Title   string `json:"collectionName"`
	Songs   int    `json:"trackCount"`
	Date    string `json:"releaseDate"`
	Genre   string `json:"primaryGenreName"`
	Artwork string `json:"artworkUrl100"`
}

func (r result) when() (year, month int) {
	t, err := time.Parse("2006-01", r.Date[:min(7, len(r.Date))])
	if err != nil {
		return 0, 0
	}
	return t.Year(), int(t.Month())
}

// cover is the address of its cover, large enough for any player.
func (r result) cover() string { return strings.Replace(r.Artwork, "/100x100bb.", "/600x600bb.", 1) }

var (
	client = &http.Client{Timeout: 15 * time.Second}
	// It takes about 20 requests a minute.
	pace = rate.NewLimiter(rate.Every(3500*time.Millisecond), 4)
)

// search asks for the albums of a term, with Go's default User-Agent: no client
// or user details.
func search(ctx context.Context, term string) ([]result, error) {
	if APIURL == apple {
		if err := pace.Wait(ctx); err != nil {
			return nil, err
		}
	}
	q := url.Values{"term": {term}, "entity": {"album"}, "country": {"JP"}, "lang": {"en_us"}, "limit": {"200"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, APIURL+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("iTunes: HTTP %d", resp.StatusCode)
	}
	var answer struct {
		Results []result `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&answer); err != nil {
		return nil, fmt.Errorf("iTunes: %w", err)
	}
	return answer.Results, nil
}
