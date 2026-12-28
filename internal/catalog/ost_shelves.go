package catalog

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"anicli-tui/internal/paths"
)

// A shelf is a folder of the cloud's OSTs with several anime, each in a folder
// of its own, and named after one of them: "Fate Stay Night (+ Zero + Prototype)"
// has "Fate-Stay Night", "Fate-Zero" and others that the name doesn't tell.

var (
	reShelf   = regexp.MustCompile(`\(\+\s*([^)]*)\)`)
	reYearTag = regexp.MustCompile(`[\[(](?:19|20)\d\d(?:\.\d+)?[\])]`)
	unbracket = strings.NewReplacer("[", " ", "]", " ")
)

// IsOSTShelf tells a shelf by its name.
func IsOSTShelf(name string) bool { return reShelf.MatchString(name) }

// ShelvesFor are the shelves of ostIndex to look for an anime on, once found has
// what MatchOSTEntries knows of it by the titles. The index doesn't have what is
// on them: that would be a request for each, and the cloud makes who asks too
// much wait. Those called like the anime come first; the others only matter when
// nothing was found, if one of their names begins with a word of the titles or
// of the folder where the cloud has the anime ("Fate (Franquia)").
func ShelvesFor(ostIndex, found []Entry, titles []string, entry *Entry) (shelves []Entry) {
	for _, e := range found {
		if IsOSTShelf(e.Name) {
			shelves = append(shelves, e)
		}
	}
	if len(found) > 0 {
		return shelves
	}
	words := make(map[string]bool)
	if entry != nil {
		titles = append(slices.Clone(titles), path.Base(entry.Path))
	}
	for _, t := range titles {
		for _, w := range ostNormWords(t) {
			words[w] = true
		}
	}
	for _, e := range ostIndex {
		if !IsOSTShelf(e.Name) {
			continue
		}
		names := append(namedAfter(e.Name), ostNormWords(StripOSTSuffixes(e.Name)))
		if slices.ContainsFunc(names, func(name []string) bool { return len(name) > 0 && len(name[0]) > 1 && words[name[0]] }) {
			shelves = append(shelves, e)
		}
	}
	return shelves
}

// OSTSource is a folder of the cloud with songs of an anime.
type OSTSource struct {
	Entry
	// Takes tells which of the folders in it are of that anime. It is nil when
	// all of it is.
	Takes func(dir string) bool
	Loose bool // the files that are in no folder of it too
}

// OffShelves takes from the shelves in found only what is of the anime: the one
// that is to be in folder, which may be entry. MatchOSTEntries gave what is in
// found, from the folders of ShelvesFor too.
func OffShelves(found []Entry, folder string, entry *Entry, cat []Entry) []OSTSource {
	var (
		out    []OSTSource
		order  []string
		whole  = make(map[string]Entry)   // the shelves that go by the name of the anime
		inside = make(map[string][]Entry) // the folders that do
	)
	for _, e := range found {
		shelf := strings.Trim(e.Path, "/")
		switch {
		case IsOSTShelf(e.Name):
			shelf = strings.Trim(e.Folder(), "/")
			whole[shelf] = e
		case IsOSTShelf(path.Base(shelf)):
			inside[shelf] = append(inside[shelf], e)
		default:
			out = append(out, OSTSource{Entry: e})
			continue
		}
		if !slices.Contains(order, shelf) {
			order = append(order, shelf)
		}
	}
	if len(order) == 0 {
		return out
	}

	own := ownTitles(folder, entry)
	others := titlesOfOthers(entry, cat)
	isOwn := func(name string) bool {
		return slices.ContainsFunc(titleKeys(name), func(k string) bool { return own[k] })
	}
	of := func(name string) bool { return isOwn(name) || !others[titleKey(name)] }

	for _, shelf := range order {
		mine := slices.DeleteFunc(slices.Clone(inside[shelf]), func(e Entry) bool { return !of(e.Name) })
		if len(mine) == 0 { // two anime of one title, and a single folder for both
			mine = inside[shelf]
		}
		if e, ok := whole[shelf]; ok && (isOwn(StripOSTSuffixes(e.Name)) || len(mine) == 0) {
			also := namedAfter(e.Name)
			out = append(out, OSTSource{Entry: e, Loose: true, Takes: func(dir string) bool {
				return isOwn(dir) || of(dir) && !slices.ContainsFunc(also, func(name []string) bool { return hasWords(ostNormWords(dir), name) })
			}})
			continue
		}
		switch len(mine) {
		case 0:
		case 1:
			out = append(out, OSTSource{Entry: mine[0]})
		default: // of several seasons: they stay apart, as on the shelf
			parent, name := path.Split(shelf)
			out = append(out, OSTSource{Entry: Entry{Name: name, Path: strings.Trim(parent, "/"), Title: name}, Takes: func(dir string) bool {
				return slices.ContainsFunc(mine, func(e Entry) bool { return strings.EqualFold(e.Name, dir) })
			}})
		}
	}
	return out
}

// titleKey is a title to be compared, whatever year it is tagged with. What is
// in brackets counts: "Fate/stay night [Unlimited Blade Works]" is another one.
func titleKey(s string) string { return Normalize(reYearTag.ReplaceAllString(s, " ")) }

// titleKeys are titleKey and the same without what tells the season.
func titleKeys(s string) []string {
	return []string{titleKey(s), Normalize(StripSeasonMarkers(unbracket.Replace(reYearTag.ReplaceAllString(s, " "))))}
}

// ownTitles are what the anime is called itself. The other titles of the
// catalog may be those of the whole series.
func ownTitles(folder string, entry *Entry) map[string]bool {
	own := make(map[string]bool)
	names := []string{path.Base(folder)}
	if entry != nil {
		names = append(names, entry.Name, entry.Title)
	}
	for _, n := range names {
		for _, k := range titleKeys(n) {
			if len(k) > 1 {
				own[k] = true
			}
		}
	}
	return own
}

// titlesOfOthers are the titles of the other anime of the catalog. World Cloud
// is left out, as there each season is one.
func titlesOfOthers(entry *Entry, cat []Entry) map[string]bool {
	others := make(map[string]bool, 2*len(cat))
	for _, e := range cat {
		if paths.IsWorldsubTarget(e.Folder()) || entry != nil && e.Folder() == entry.Folder() {
			continue
		}
		others[titleKey(e.Name)] = true
		others[titleKey(e.Title)] = true
	}
	delete(others, "")
	return others
}

// namedAfter are the words of each of the others in the name of a shelf.
func namedAfter(shelf string) (names [][]string) {
	for _, m := range reShelf.FindAllStringSubmatch(shelf, -1) {
		for _, name := range strings.Split(m[1], " + ") {
			if words := ostNormWords(name); len(words) > 0 {
				names = append(names, words)
			}
		}
	}
	return names
}

func hasWords(in, words []string) bool {
	for i := range in {
		if ostWordPrefix(in[i:], words) {
			return true
		}
	}
	return false
}
