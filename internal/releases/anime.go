package releases

import (
	"slices"
	"strings"
	"time"

	"anicli-tui/internal/seasons"
)

// Anime is a season, or a film.
type Anime struct {
	MAL      int64    `json:"mal,omitempty"`
	AniList  int64    `json:"anilist,omitempty"`
	AniDB    int64    `json:"anidb,omitempty"`  // 0: not known yet
	Names    []string `json:"names"`            // its titles, the main ones first
	First    []string `json:"first,omitempty"`  // those of the first season, unless it is that one
	Others   []string `json:"others,omitempty"` // those of its other seasons and films
	Part     int      `json:"part,omitempty"`   // which part of its season it is, 0 when that has only one
	Before   int      `json:"before,omitempty"` // how many episodes the parts before it have
	Whole    []string `json:"whole,omitempty"`  // what the first of them is called, as the whole season may be
	Season   int      `json:"season,omitempty"` // which one it is, by its titles or by how many came before
	TVDB     int      `json:"tvdb,omitempty"`   // and by TheTVDB; 0: not known
	Film     bool     `json:"film,omitempty"`
	Episodes int      `json:"episodes,omitempty"`
	Year     int      `json:"year,omitempty"`
	Month    int      `json:"month,omitempty"`
}

// maxOthers is how many titles of relatives are kept: some anime have
// dozens of them.
const maxOthers = 90

// Of describes an anime, as it is told from its relatives.
func Of(a seasons.Anime, family []seasons.Anime) Anime {
	out := Anime{MAL: a.MALID, AniList: a.AniList, Names: a.Titles(), Film: a.Film(), Episodes: a.Episodes, Year: a.Year, Month: a.Month}
	family = slices.DeleteFunc(slices.Clone(family), func(f seasons.Anime) bool {
		return f.MALID == a.MALID && a.MALID != 0 || f.AniList == a.AniList && a.AniList != 0
	})
	slices.SortStableFunc(family, func(x, y seasons.Anime) int {
		if x.Before(y) {
			return -1
		}
		if y.Before(x) {
			return 1
		}
		return 0
	})
	earlier := 0
	for _, f := range family {
		if !f.Series() || !f.Before(a) {
			continue
		}
		if p := Read(f.Title).parts; (len(p) == 0 || p[0] == 1) && !slices.ContainsFunc(family, func(g seasons.Anime) bool {
			return g.Series() && partOf(f.Title, g.Title) && !out.isRoot(g.Title)
		}) {
			earlier++ // a season in parts is a single one
		}
		if out.First == nil {
			out.First = f.Titles()
		}
	}
	for _, f := range family {
		for _, t := range []string{f.Title, f.English, f.Native} {
			if t != "" && !slices.Contains(out.Others, t) && len(out.Others) < maxOthers {
				out.Others = append(out.Others, t)
			}
		}
	}
	out.findPart(a, family)
	if !out.Film {
		out.Season = numberOf(out.Names, 2)
		if out.Season == 0 && earlier > 0 {
			out.Season = numberOf(out.Names, len(out.Names))
		}
		if out.Season == 0 {
			out.Season = earlier + 1
			if out.Part > 1 && earlier > 0 { // its first part was counted
				out.Season = earlier
			}
		}
	}
	return out
}

// findPart finds out which part of its season an anime is. A title may say
// so: "Dr. STONE: SCIENCE FUTURE Part 3". Else the others of the family tell,
// which come in the order in which they came out: a later part has the first
// one's title, maybe with a name of its own after it: "BLEACH: Sennen
// Kessen-hen - Ketsubetsu-tan".
func (out *Anime) findPart(a seasons.Anime, family []seasons.Anime) {
	for _, title := range out.Names {
		if p := Read(title).parts; len(p) > 0 && out.Part == 0 {
			out.Part = p[0]
		}
	}
	first := slices.IndexFunc(family, func(f seasons.Anime) bool {
		return !out.Film && f.Series() && f.Before(a) && (out.Part > 1 && sameSeason(a.Title, f.Title) || (out.Part > 1 || a.Series()) && partOf(a.Title, f.Title) && !out.isRoot(f.Title))
	})
	if first < 0 {
		if out.Part == 0 && slices.ContainsFunc(family, func(f seasons.Anime) bool {
			p := Read(f.Title).parts
			return a.Before(f) && (len(p) > 0 && p[0] > 1 && f.Film() == out.Film && sameSeason(a.Title, f.Title) || a.Series() && f.Series() && partOf(f.Title, a.Title) && !out.isRoot(a.Title))
		}) {
			out.Part = 1
		}
		return
	}
	n, head := 1, family[first]
	for _, f := range family[first:] {
		if f.Series() && f.Before(a) && (sameSeason(f.Title, head.Title) || partOf(f.Title, head.Title)) {
			out.Before += f.Episodes
			n++
		}
	}
	if out.Part == 0 {
		out.Part = n
	}
	if !out.isRoot(head.Title) {
		out.Whole = slices.DeleteFunc([]string{head.Title, head.English, head.Native}, func(t string) bool { return t == "" })
	}
}

// isRoot reports whether a title is just what the anime is called, and no
// name of a season.
func (a *Anime) isRoot(title string) bool {
	return a.First == nil || slices.ContainsFunc(a.First, func(first string) bool { return sameSeason(first, title) })
}

// sameSeason reports whether two titles are the same but for the part.
func sameSeason(x, y string) bool {
	a, b := Read(x), Read(y)
	return len(a.names) > 0 && slices.Equal(a.seasons, b.seasons) && slices.Equal(a.words(), b.words())
}

// partOf reports whether a title is that of a season, which has a subtitle,
// with another one after it.
func partOf(title, season string) bool {
	rest, ok := strings.CutPrefix(title, season)
	at := reSubtitle.FindStringIndex(rest)
	return ok && at != nil && at[0] <= 1 && reSubtitle.MatchString(season)
}

// ended is the day before which a season can't have ended: its episodes come
// out one a week. It is the zero time for what may have come out at once.
func (a *Anime) ended() time.Time {
	if a.Episodes < 10 || a.Year == 0 || a.Month == 0 {
		return time.Time{}
	}
	return time.Date(a.Year, time.Month(a.Month), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, 7*(a.Episodes-1))
}

// season is which one it is, 0 when it has no number. TheTVDB's counts when
// its main titles have none: torrents go by that.
func (a *Anime) season() int {
	if a.Film {
		return 0
	}
	if a.TVDB > 0 && numberOf(a.Names, 2) == 0 {
		return a.TVDB
	}
	return a.Season
}

// numberOf is the season that one of the first n names says it is.
func numberOf(names []string, n int) int {
	for _, t := range names[:min(n, len(names))] {
		if s := Read(t).seasons; len(s) == 1 {
			return s[0]
		}
	}
	return 0
}
