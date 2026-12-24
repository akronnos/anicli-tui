package catalog

import (
	"cmp"
	"slices"
	"strings"
	"sync"
)

// genreNames are the genres, themes and audiences of MyAnimeList, with their
// names in Portuguese. The feed has them in English.
var genreNames = map[string]string{
	"Action": "Ação", "Adventure": "Aventura", "Avant Garde": "Experimental", "Award Winning": "Premiado",
	"Boys Love": "Boys Love", "Comedy": "Comédia", "Drama": "Drama", "Fantasy": "Fantasia", "Girls Love": "Girls Love",
	"Gourmet": "Gastronomia", "Horror": "Terror", "Mystery": "Mistério", "Romance": "Romance", "Sci-Fi": "Ficção científica",
	"Slice of Life": "Slice of Life", "Sports": "Esportes", "Supernatural": "Sobrenatural", "Suspense": "Suspense",
	"Ecchi": "Ecchi", "Erotica": "Erótico", "Hentai": "Hentai",

	"Adult Cast": "Elenco adulto", "Anthropomorphic": "Antropomórfico", "CGDCT": "Garotas fofas (CGDCT)",
	"Childcare": "Cuidar de crianças", "Combat Sports": "Esportes de combate", "Crossdressing": "Crossdressing",
	"Delinquents": "Delinquentes", "Detective": "Detetive", "Educational": "Educativo", "Gag Humor": "Humor pastelão",
	"Gore": "Gore", "Harem": "Harém", "High Stakes Game": "Jogo de alto risco", "Historical": "Histórico",
	"Idols (Female)": "Idols (mulheres)", "Idols (Male)": "Idols (homens)", "Isekai": "Isekai", "Iyashikei": "Iyashikei (relaxante)",
	"Love Polygon": "Triângulo amoroso", "Love Status Quo": "Romance que não avança", "Magical Sex Shift": "Troca de sexo",
	"Mahou Shoujo": "Garota mágica", "Martial Arts": "Artes marciais", "Mecha": "Mecha", "Medical": "Medicina",
	"Military": "Militar", "Music": "Música", "Mythology": "Mitologia", "Organized Crime": "Crime organizado",
	"Otaku Culture": "Cultura otaku", "Parody": "Paródia", "Performing Arts": "Artes cênicas", "Pets": "Animais de estimação",
	"Psychological": "Psicológico", "Racing": "Corrida", "Reincarnation": "Reencarnação", "Reverse Harem": "Harém reverso",
	"Samurai": "Samurai", "School": "Escola", "Showbiz": "Showbiz", "Space": "Espaço", "Strategy Game": "Jogo de estratégia",
	"Super Power": "Superpoderes", "Survival": "Sobrevivência", "Team Sports": "Esportes em equipe", "Time Travel": "Viagem no tempo",
	"Urban Fantasy": "Fantasia urbana", "Vampire": "Vampiros", "Video Game": "Videogame", "Villainess": "Vilã",
	"Visual Arts": "Artes visuais", "Workplace": "Trabalho",

	"Josei": "Josei", "Kids": "Infantil", "Seinen": "Seinen", "Shoujo": "Shoujo", "Shounen": "Shounen",
}

// A few anime come from another site, which has its own names, and many more
// of them ("Earth", "Present"): only those that are here count.
var genreAliases = map[string]string{
	"Science Fiction": "Sci-Fi", "Thriller": "Suspense", "Magical Girl": "Mahou Shoujo", "School Life": "School",
	"Slapstick": "Gag Humor", "Contemporary Fantasy": "Urban Fantasy",
}

// GenreLabel is what a genre is called in Portuguese.
func GenreLabel(genre string) string {
	if pt, ok := genreNames[genre]; ok {
		return pt
	}
	return genre
}

// GenreLabels lists the genres of e in Portuguese.
func (e Entry) GenreLabels() []string {
	out := make([]string, len(e.Genres))
	for i, g := range e.Genres {
		out[i] = GenreLabel(g)
	}
	return out
}

var typeNames = map[string]string{
	"TV": "TV", "Movie": "Filme", "OVA": "OVA", "ONA": "ONA (web)", "Special": "Especial", "TV Special": "Especial de TV",
	"Music": "Clipe", "CM": "Comercial", "PV": "Trailer",
}

// TypeLabel is what a type of anime is called in Portuguese.
func TypeLabel(t string) string {
	if pt, ok := typeNames[t]; ok {
		return pt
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
			if _, known := genreNames[g]; (known || field != "genres") && !slices.Contains(out, g) {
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
	for en, pt := range genreNames {
		by[Normalize(pt)] = en
	}
	for alias, en := range genreAliases {
		by[Normalize(alias)] = en
	}
	for en := range genreNames {
		by[Normalize(en)] = en
	}
	by["scifi"], by["cgdct"], by["iyashikei"] = "Sci-Fi", "CGDCT", "Iyashikei"
	return by
})

// ParseGenre finds a genre by its name, in Portuguese or English.
func ParseGenre(text string) (genre string, ok bool) {
	genre, ok = genreByText()[Normalize(text)]
	return genre, ok
}

// ParseType finds a type of anime by its name, in Portuguese or English.
func ParseType(text string) (string, bool) {
	n := Normalize(text)
	for en, pt := range typeNames {
		if n == Normalize(en) || n == Normalize(pt) || n+"web" == Normalize(pt) {
			return en, true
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
