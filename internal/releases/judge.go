package releases

import (
	"regexp"
	"slices"
	"strings"
	"time"
)

// Fit is how much of what is waited for a release has.
type Fit int

const (
	None Fit = iota // it is about something else
	Some            // a volume, an episode, half of the season
	All
)

// judge tells whether releases are of one anime, by their titles.
type judge struct {
	anime   *Anime
	own     map[string]bool // its names, that no other season or film has
	roots   []string        // what all seasons are called: "mushokutensei"
	telling []telling       // the words of its titles that only it has
	rivals  [][]string      // the subtitles of its relatives
	number  int             // which season it is, 0 when it has no number
	part    int             // of a season that comes in parts
	film    int             // "Movie 4"
	before  int             // how many episodes the parts of its season before it have
	whole   map[string]bool // what its season is called, which is what the first part is called, too
	partIsS bool            // some may call "S2" what is part 2
	first   bool            // the first season, or the only one
	strict  bool            // others have its name, and only the number tells them apart
}

type telling struct {
	words  []string
	main   bool // of a main title, and not of what it is called in some other language
	shared bool // the whole season has them, too
}

// claim is what a title says to be. The later ones say more.
type claim int

const (
	another claim = iota
	first         // it has the name of the first part, which the season may be called by, too
	season        // it is of the season
	itself        // it is of this very part, or there is only one
)

func joined(words []string) string { return strings.Join(words, "") }

func newJudge(a *Anime) *judge {
	j := &judge{anime: a, own: make(map[string]bool), whole: make(map[string]bool), number: a.season(), part: a.Part, before: a.Before, rivals: a.subtitles()}
	if j.before == 0 && j.part > 1 {
		j.before = (j.part - 1) * a.Episodes
	}
	others, otherWords, twins, numbers := make(map[string]bool), make(map[string]bool), make(map[string]bool), make(map[int]bool)
	addRoot := func(name string) {
		words := wordsOf(name)
		if b := joined(words); b != "" && !slices.Contains(j.roots, b) {
			j.roots = append(j.roots, b)
		}
	}
	for _, title := range a.Whole {
		if t := Read(title); len(t.seasons) == 0 {
			j.whole[joined(t.words())] = true
		}
	}
	after := a.after()
	for _, o := range a.Others {
		t := Read(o)
		words := t.words()
		if after(t) {
			continue
		}
		for _, w := range words {
			otherWords[w] = true
		}
		for _, n := range t.seasons {
			numbers[n] = true
		}
		if len(t.seasons)+len(t.parts) == 0 {
			others[joined(words)] = true
		} else if len(t.names) > 0 {
			twins[joined(words)] = true
			addRoot(t.names[0])
		}
	}
	firsts := a.First
	if firsts == nil {
		firsts = a.Names
	}
	for _, first := range firsts {
		t := Read(first)
		name := strings.Join(t.names, " ")
		addRoot(name)
		if a.First != nil && len(t.seasons)+len(t.parts) == 0 {
			others[joined(wordsOf(name))] = true
			for _, w := range wordsOf(name) {
				otherWords[w] = true
			}
		}
	}
	for i, title := range a.Names {
		t := Read(title)
		if len(t.names) == 0 {
			continue
		}
		if a.Film && j.film == 0 && t.films.count() == 1 {
			j.film = t.films.from
		}
		whole := strings.Join(t.names, " ")
		words := wordsOf(whole)
		if i < 2 && (len(t.seasons) > 0 || twins[joined(words)]) {
			j.strict = true
		}
		if len(t.seasons) > 0 {
			addRoot(t.names[0])
			if i < 2 && len(t.names) > 1 {
				addRoot(whole) // "Mushoku Tensei III: Isekai Ittara Honki Dasu"
			}
			if len(t.names) == 1 {
				continue // the number is all that tells it
			}
		}
		if b := joined(words); !others[b] {
			j.own[b] = true
		}
		var only []string
		for _, w := range words {
			if !otherWords[w] && !ofKind[w] && !slices.Contains(only, w) {
				only = append(only, w)
			}
		}
		if slices.ContainsFunc(only, func(w string) bool { return len([]rune(w)) >= 4 }) {
			shared := slices.ContainsFunc(a.Whole, func(title string) bool { return hasAll(Read(title).words(), only) })
			j.telling = append(j.telling, telling{only, i < 2, shared})
		}
	}
	j.first = !a.Film && j.number <= 1 && j.part <= 1
	j.partIsS = j.part > 1 && j.number <= 1 && !numbers[j.part]
	return j
}

// after tells what is named after this season, and not another one: its
// specials, or a teaser of it. The words of its title are its own even so.
func (a *Anime) after() func(t Title) bool {
	if a.First == nil {
		return func(Title) bool { return false }
	}
	ofFirst := make(map[string]bool)
	for _, first := range a.First {
		for _, w := range wordsOf(strings.Join(Read(first).names, " ")) {
			ofFirst[w] = true
		}
	}
	var mains []Title
	for _, title := range a.Names[:min(2, len(a.Names))] {
		t := Read(title)
		if slices.ContainsFunc(t.words(), func(w string) bool { return !ofFirst[w] && !ofKind[w] }) {
			mains = append(mains, t)
		}
	}
	return func(t Title) bool {
		words := t.words()
		return slices.ContainsFunc(mains, func(main Title) bool {
			ours := main.words()
			switch {
			case !hasAll(words, ours):
				return false
			case len(t.seasons) > 0:
				return slices.Contains(t.seasons, a.season())
			}
			return len(main.seasons) == 0 || len(words) > len(ours) // else it is "Show: Road", and this one "Show III: Road"
		})
	}
}

var reSubtitle = regexp.MustCompile(`:\s|\s-\s|~`)

// subtitles are what tells its relatives, in words that aren't in any title
// of its own: "Suzu no Shizuku", a film of "Mushishi Zoku Shou".
func (a *Anime) subtitles() (out [][]string) {
	ours := make(map[string]bool)
	for _, title := range slices.Concat(a.Names, a.First) {
		for _, w := range wordsOf(title) {
			ours[w] = true
		}
	}
	for _, title := range a.Others {
		for _, name := range Read(title).names {
			for _, part := range append(reSubtitle.Split(name, -1), name) {
				words := slices.DeleteFunc(wordsOf(part), func(w string) bool { return ours[w] || ofKind[w] || smallWords[w] })
				if len([]rune(joined(words))) >= 6 && slices.ContainsFunc(words, func(w string) bool { return len([]rune(w)) >= 4 }) {
					out = append(out, words)
				}
			}
		}
	}
	return out
}

func hasAll(words, all []string) bool {
	return !slices.ContainsFunc(all, func(w string) bool { return !slices.Contains(words, w) })
}

// judge tells how much of the anime a release with that title has. files is
// how many it has, 0 when unknown. sure says that who lists it says that it
// is of this anime: then only what the title says against that counts.
func (j *judge) judge(t Title, files int, size int64, at time.Time, sure bool) Fit {
	if a := j.anime; a.Year > 0 && !at.IsZero() && at.Before(time.Date(a.Year, time.Month(max(1, a.Month)), 1, 0, 0, 0, 0, time.UTC)) {
		return None // from before it came out
	}
	is := j.about(&t, sure)
	if is > another && (sure || len(t.parts) > 0) {
		is = itself
	}
	if is == another || !sure && (is < itself || j.first) && j.elsewhere(t) { // names of the first season in other languages are those of all
		return None
	}
	fit := j.howMuch(t, files, size)
	if fit != None && !j.reaches(t, files, at, is) {
		if is == first {
			return None
		}
		return Some
	}
	return fit
}

// elsewhere reports whether the episodes that a title tells of are those of
// another part of the season, or of one that goes on counting.
func (j *judge) elsewhere(t Title) bool {
	n := j.anime.Episodes
	if n == 0 || t.episodes.none() {
		return false
	}
	return t.episodes.to <= j.before || t.episodes.from > j.before+n && (j.first || j.part > 0 || t.inSeason)
}

// reaches reports whether a release of the season goes as far as ours does:
// its first part comes out while the next one is still on.
func (j *judge) reaches(t Title, files int, at time.Time, is claim) bool {
	switch {
	case !t.episodes.none():
		return true // elsewhere has seen to that
	case files > 0:
		return is == itself || files > j.before
	case is == first:
		return false
	case at.IsZero() || !at.Before(j.anime.ended()):
		return true
	}
	return t.Source != BD && (is == itself || j.before == 0) // it may have been put on the web at once
}

// about tells what a title is about.
func (j *judge) about(t *Title, sure bool) claim {
	numbered := len(t.seasons) > 0
	right := numbered && j.number > 0 && slices.Contains(t.seasons, j.number)
	switch {
	case j.part == 0:
	case len(t.parts) > 0 && !slices.Contains(t.parts, j.part):
		return another
	case len(t.parts) > 0 && !numbered && j.number <= 1, // "86 Part 2"
		len(t.parts) == 0 && j.partIsS && slices.Contains(t.seasons, j.part): // or "86 S2"
		right = true
	}
	wrong := numbered && j.number > 0 && !right
	names := t.names
	if t.group != "" && len(names) > 1 {
		names = names[1:]
	}
	if len(t.seasons) < 2 && !t.complete { // else it may have the relatives, too
		of := func(n string) bool {
			words := wordsOf(n)
			return slices.ContainsFunc(j.rivals, func(subtitle []string) bool { return hasAll(words, subtitle) })
		}
		if rest := slices.DeleteFunc(slices.Clone(names), of); len(rest) > 0 || len(names) == 0 {
			names = rest
		} else {
			return another
		}
	}
	said := make(map[string]bool)
	for _, n := range names {
		for _, w := range wordsOf(n) {
			said[w] = true
		}
	}
	if (t.film && !numbered || t.extras) && !j.anime.Film {
		return another
	}
	if j.film > 0 && !t.films.none() {
		if j.film < t.films.from || j.film > t.films.to {
			return another
		}
		if slices.ContainsFunc(names, j.isPartOfRoot) { // "Madoka Magica Movie 4"
			return itself
		}
	}
	is := another
	for _, tell := range j.telling {
		if (tell.main || !wrong || !j.strict) && !slices.ContainsFunc(tell.words, func(w string) bool { return !said[w] }) {
			if !tell.shared {
				return itself
			}
			is = season
		}
	}
	if is != another {
		return is
	}
	if !wrong || !j.strict {
		for _, n := range names {
			if j.isCalled(n, t, func(words []string) bool { return j.own[joined(words)] }) {
				return season
			}
		}
	}
	if j.anime.Film && (numbered || j.wrongYear(*t)) || wrong {
		return another
	}
	for _, n := range names {
		if (right || j.first && !numbered) && j.isCalled(n, t, func(words []string) bool { return j.isRoot(words, right) }) {
			return season
		}
		if j.isCalled(n, t, func(words []string) bool { return j.whole[joined(words)] }) {
			return first
		}
	}
	if sure {
		return itself
	}
	return another
}

// isCalled reports whether a name of a release passes is, by itself or as two
// in one: "The Eminence in Shadow - Kage no Jitsuryokusha ni Naritakute!". An
// episode's number may follow it: "K-On!! 07".
func (j *judge) isCalled(name string, t *Title, is func(words []string) bool) bool {
	words := wordsOf(name)
	if is(words) {
		return true
	}
	if last := len(words) - 1; last > 0 && t.episodes.none() {
		if n := number(words[last]); n > 0 && len(words[last]) <= 3 && is(words[:last]) {
			t.episodes = span{n, n}
			return true
		}
	}
	both := strings.Split(name, " - ")
	return len(both) > 1 && !slices.ContainsFunc(both, func(n string) bool { return !is(wordsOf(n)) })
}

// isPartOfRoot reports whether what a name has before "Movie" is what the
// seasons are called, or most of it.
func (j *judge) isPartOfRoot(name string) bool {
	at := reFilm.FindStringIndex(name)
	if at == nil {
		return false
	}
	base := joined(wordsOf(name[:at[0]]))
	return len([]rune(base)) >= 6 && slices.ContainsFunc(j.roots, func(root string) bool { return strings.Contains(root, base) })
}

// isRoot reports whether words are what the seasons are called. With a
// season's number next to them, the beginning of that is enough.
func (j *judge) isRoot(words []string, numbered bool) bool {
	base := joined(words)
	return slices.ContainsFunc(j.roots, func(root string) bool {
		return root == base || numbered && len(words) > 1 && len([]rune(base)) >= 6 && strings.HasPrefix(root, base)
	})
}

func (j *judge) wrongYear(t Title) bool {
	return j.anime.Year > 0 && len(t.years) > 0 && !slices.ContainsFunc(t.years, func(y int) bool { return y >= j.anime.Year-1 && y <= j.anime.Year+1 })
}

func (j *judge) howMuch(t Title, files int, size int64) Fit {
	episodes := j.anime.Episodes
	if j.anime.Film || episodes == 1 {
		return All
	}
	switch {
	case !t.volumes.none() && !t.complete:
		return Some
	case !t.episodes.none() && !t.complete && (episodes == 0 || t.episodes.count() < episodes):
		return Some
	case files > 0 && files < episodes:
		return Some
	case len(t.parts) > 0 && j.part == 0:
		return Some
	case size > 0 && size < int64(episodes)*(50<<20): // the opening, the extras…
		return Some
	}
	return All
}
