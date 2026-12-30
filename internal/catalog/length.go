package catalog

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"anicli-tui/internal/paths"
)

// A film and a series may have one title: "Fate/stay night: Unlimited Blade
// Works" is a film of 2010 and a series of 2014. What there is of it tells which.

// length is how many episodes some files are of.
type length int

const (
	anyLength length = iota // they don't tell
	single                  // a film
	several
)

var (
	videoExts  = []string{".mkv", ".mp4", ".avi", ".webm", ".mov", ".m4v", ".ts", ".m2ts"}
	reBesides  = regexp.MustCompile(`(?i)\b(?:nc ?(?:op|ed)?\d*|creditless|textless|menus?|trailers?|teasers?|pvs?|cms?|previews?|extras?|specials?|especia(?:l|is)|sps?|b[oô]nus|samples?|openings?|endings?|aberturas?|encerramentos?)\b`)
	reWordTag  = regexp.MustCompile(`\[[^\]]*[^\d\]][^\]]*\]|\([^)]*\)`)
	reStated   = regexp.MustCompile(`(?i)\bs\d{1,2} ?e(\d{1,4})|\b\d{1,2}x(\d{1,3})\b|\b(?:ep?|episode|epis[oó]dio) ?(\d{1,4})\b`)
	reAfter    = regexp.MustCompile(` - (\d{1,3})(?:v\d)?(?: |$)`)
	reFilm     = regexp.MustCompile(`(?i)\b(?:movies?|films?|filmes?|gekijou ?-?ban)\b|劇場版`)
	reAnywhere = regexp.MustCompile(`(?:^|[ \[#])(\d{1,3})(?:v\d)?(?:[ \]]|$)`)
)

// lengthOf goes by the numbers in the names of the videos in files, besides
// openings, trailers and the like.
func lengthOf(files []string) length {
	videos, numbers := 0, make(map[string]bool)
	for _, f := range files {
		ext := path.Ext(f)
		if !slices.Contains(videoExts, strings.ToLower(ext)) {
			continue
		}
		name := strings.ReplaceAll(strings.TrimSuffix(path.Base(f), ext), "_", " ")
		if !strings.Contains(name, " ") {
			name = strings.ReplaceAll(name, ".", " ")
		}
		name = reWordTag.ReplaceAllString(name, " ")
		if reBesides.MatchString(name) || reBesides.MatchString(path.Base(path.Dir(f))) {
			continue
		}
		videos++
		name = paths.ReleaseTech.ReplaceAllString(name, "")
		for _, re := range []*regexp.Regexp{reStated, reAfter, reAnywhere} {
			if m := re.FindStringSubmatch(name); m != nil {
				numbers[strings.TrimLeft(strings.Join(m[1:], ""), "0")] = true
				break
			}
		}
	}
	switch {
	case len(numbers) > 1:
		return several
	case videos > 0 && len(numbers) == 0:
		return single
	}
	return anyLength
}

// length is how long an anime of the catalog is. World Cloud's don't tell.
func (e Entry) length() length {
	switch {
	case e.Episodes != nil && *e.Episodes > 1, e.Episodes == nil && e.Type == "TV":
		return several
	case e.Episodes != nil && *e.Episodes == 1, e.Type == "Movie":
		return single
	}
	return anyLength
}

// likelier tells if of two anime with one title it is rather e than o, which
// comes before it in the catalog, when there are files as long as l. Where they
// don't tell, a film and a series go by which one more people know. Two series
// don't: the folder of the older one may have just the title for its name.
func likelier(e, o Entry, l length) bool {
	a, b := e.length(), o.length()
	switch {
	case l != anyLength && (a == l) != (b == l):
		return a == l
	case e.Image == "" || o.Image == "":
		return e.Image != "" && o.Image == ""
	}
	return a != b && a != anyLength && b != anyLength && e.Fame != 0 && o.Fame != 0 && e.Fame < o.Fame
}

// orNamesake is e, or the anime with one of its titles that is as long as l when
// e isn't: "Fate Stay Night UBW" is only a title of the film, but the series has
// others of the film's. What name says goes first.
func (e Entry) orNamesake(name string, l length, entries []Entry) Entry {
	if l == anyLength || e.length() == anyLength || e.length() == l || reFilm.MatchString(name) || Normalize(name) == Normalize(e.Name) {
		return e
	}
	titles := make(map[string]bool)
	for _, t := range e.AllTitles() {
		titles[Normalize(t)] = true
	}
	delete(titles, "")
	for _, o := range entries {
		if o.length() == l && slices.ContainsFunc(o.AllTitles(), func(t string) bool { return titles[Normalize(t)] }) {
			return o
		}
	}
	return e
}
