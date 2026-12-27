package catalog

import (
	"cmp"
	"slices"
	"strings"
	"sync"

	"anicli-tui/internal/i18n"
)

// genreNames are the genres, themes and audiences of MyAnimeList, which the
// feed names in English.
var genreNames = []i18n.Text{
	"Action", "Adventure", "Avant Garde", "Award Winning", "Boys Love", "Comedy", "Drama", "Fantasy", "Girls Love",
	"Gourmet", "Horror", "Mystery", "Romance", "Sci-Fi", "Slice of Life", "Sports", "Supernatural", "Suspense", "Ecchi",
	"Erotica", "Hentai", "Adult Cast", "Anthropomorphic", "CGDCT", "Childcare", "Combat Sports", "Crossdressing",
	"Delinquents", "Detective", "Educational", "Gag Humor", "Gore", "Harem", "High Stakes Game", "Historical", "Idols (Female)",
	"Idols (Male)", "Isekai", "Iyashikei", "Love Polygon", "Love Status Quo", "Magical Sex Shift", "Mahou Shoujo",
	"Martial Arts", "Mecha", "Medical", "Military", "Music", "Mythology", "Organized Crime", "Otaku Culture", "Parody",
	"Performing Arts", "Pets", "Psychological", "Racing", "Reincarnation", "Reverse Harem", "Samurai", "School", "Showbiz",
	"Space", "Strategy Game", "Super Power", "Survival", "Team Sports", "Time Travel", "Urban Fantasy", "Vampire",
	"Video Game", "Villainess", "Visual Arts", "Workplace", "Josei", "Kids", "Seinen", "Shoujo", "Shounen",
}

// A few anime come from another site, which has its own names, and many more
// of them ("Earth", "Present"): only those that are here count.
var genreAliases = map[string]string{
	"Science Fiction": "Sci-Fi", "Thriller": "Suspense", "Magical Girl": "Mahou Shoujo", "School Life": "School",
	"Slapstick": "Gag Humor", "Contemporary Fantasy": "Urban Fantasy",
}

// GenreLabel is what a genre is called in the language in use.
func GenreLabel(genre string) string { return i18n.T(i18n.Text(genre)) }

// GenreLabels lists the genres of e in the language in use.
func (e Entry) GenreLabels() []string {
	out := make([]string, len(e.Genres))
	for i, g := range e.Genres {
		out[i] = GenreLabel(g)
	}
	return out
}

var typeNames = map[string]i18n.Text{
	"TV": "TV", "Movie": "Movie", "OVA": "OVA", "ONA": "ONA (web)", "Special": "Special", "TV Special": "TV Special",
	"Music": "Clip", "CM": "Commercial", "PV": "Trailer",
}

// TypeLabel is what a type of anime is called in the language in use.
func TypeLabel(t string) string {
	if name, ok := typeNames[t]; ok {
		return i18n.T(name)
	}
	return t
}

// genresOf gathers the genres, themes and audiences of a Jikan record.
func genresOf(jikan map[string]any) []string {
	var out []string
	for _, field := range []string{"genres", "explicit_genres", "themes", "demographics"} {
		for _, g := range nestedNames(jikan, field) {
			if to, ok := genreAliases[g]; ok {
				g = to
			}
			// MyAnimeList adds a theme now and then: those are clean.
			if known := slices.Contains(genreNames, i18n.Text(g)); (known || field != "genres") && !slices.Contains(out, g) {
				out = append(out, g)
			}
		}
	}
	return out
}

// nestedNames gives the names in one of the lists of a Jikan record.
func nestedNames(jikan map[string]any, field string) []string {
	list, _ := jikan[field].([]any)
	var out []string
	for _, it := range list {
		m, _ := it.(map[string]any)
		name, _ := m["name"].(string)
		if name = strings.TrimSpace(name); name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

var genreByText = sync.OnceValue(func() map[string]string {
	by := make(map[string]string, 2*len(genreNames))
	for _, g := range genreNames {
		by[Normalize(i18n.In(i18n.Portuguese, g))] = i18n.In(i18n.English, g)
	}
	for alias, en := range genreAliases {
		by[Normalize(alias)] = en
	}
	for _, g := range genreNames {
		by[Normalize(i18n.In(i18n.English, g))] = i18n.In(i18n.English, g)
	}
	by["scifi"], by["cgdct"], by["iyashikei"] = "Sci-Fi", "CGDCT", "Iyashikei"
	return by
})

// ParseGenre finds a genre by its name, in any of the languages.
func ParseGenre(text string) (genre string, ok bool) {
	genre, ok = genreByText()[Normalize(text)]
	return genre, ok
}

// ParseType finds a type of anime by its name.
func ParseType(text string) (string, bool) {
	n := Normalize(text)
	for t, name := range typeNames {
		if n == Normalize(t) || n == Normalize(i18n.In(i18n.English, name)) {
			return t, true
		}
	}
	return "", false
}

// Borrow fills in what MyAnimeList says of the entries that came without it
// (World Cloud's), from the one of known with the same title. From that of
// another season, it takes only what both share.
func Borrow(entries, known []Entry) []Entry {
	if len(entries) == 0 || len(known) == 0 {
		return entries
	}
	byTitle := make(map[string]Entry, 2*len(known))
	for _, e := range known {
		if e.Type == "" && len(e.Genres) == 0 {
			continue
		}
		for _, t := range e.AllTitles() {
			k := Normalize(t)
			if _, dup := byTitle[k]; !dup && k != "" {
				byTitle[k] = e
			}
		}
	}
	find := func(e Entry, change func(string) string) (Entry, bool) {
		for _, t := range e.AllTitles() {
			if from, ok := byTitle[Normalize(change(t))]; ok {
				return from, true
			}
		}
		return Entry{}, false
	}
	entries = slices.Clone(entries)
	for i := range entries {
		e := &entries[i]
		if e.Type != "" || len(e.Genres) > 0 {
			continue
		}
		from, same := find(*e, func(s string) string { return s })
		if !same {
			var ok bool
			if from, ok = find(*e, StripSeasonMarkers); !ok {
				continue
			}
		}
		e.Type, e.Genres, e.Studios, e.About = from.Type, from.Genres, from.Studios, from.ID
		if same {
			e.Fame, e.Year, e.Score, e.Episodes = from.Fame, cmp.Or(e.Year, from.Year), cmp.Or(e.Score, from.Score), cmp.Or(e.Episodes, from.Episodes)
		}
	}
	return entries
}
