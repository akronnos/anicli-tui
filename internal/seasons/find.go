package seasons

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"anicli-tui/internal/i18n"
)

// Anime is one anime of AniList by itself: a season, a film, an OVA.
type Anime struct {
	AniList  int64
	MALID    int64 // 0 when MyAnimeList doesn't have it yet
	Title    string
	English  string
	Native   string   // as it is written where it is from
	Names    []string // other ones, in any language
	Format   string   // TV, TV_SHORT, MOVIE, OVA, ONA, SPECIAL
	Status   string   // FINISHED, RELEASING, NOT_YET_RELEASED, CANCELLED
	Episodes int      // 0 when unknown
	Year     int      // of its first episode; 0 when unknown
	Month    int
	Image    string
	Minutes  int // of an episode; 0 when unknown, or when it wasn't asked for
}

// Titles are all its names, the main ones first.
func (a Anime) Titles() []string {
	out := make([]string, 0, 3+len(a.Names))
	for _, t := range append([]string{a.Title, a.English, a.Native}, a.Names...) {
		if t = strings.TrimSpace(t); t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

// Film reports whether it is one.
func (a Anime) Film() bool { return a.Format == "MOVIE" }

// Series reports whether it is one, and not a film or a special.
func (a Anime) Series() bool { return a.Format == "TV" || a.Format == "TV_SHORT" || a.Format == "ONA" }

// Before reports whether it came out before b: what has no date comes last.
func (a Anime) Before(b Anime) bool { return a.when() < b.when() }

func (a Anime) when() int {
	if a.Year == 0 {
		return 9999 * 12
	}
	return a.Year*12 + max(1, a.Month)
}

// About tells it from others with its name: "Series · 10/2024 · 16 ep.".
func (a Anime) About() string {
	out := []string{cmp.Or(map[string]string{"TV": i18n.T("Series"), "TV_SHORT": i18n.T("Short series"), "MOVIE": i18n.T("Movie"), "SPECIAL": i18n.T("Special")}[a.Format], a.Format, "Anime")}
	switch {
	case a.Year == 0:
		out = append(out, i18n.T("no date"))
	case a.Month == 0:
		out = append(out, strconv.Itoa(a.Year))
	default:
		out = append(out, fmt.Sprintf("%02d/%d", a.Month, a.Year))
	}
	if a.Episodes > 1 || a.Episodes == 1 && !a.Film() {
		out = append(out, fmt.Sprintf("%d ep.", a.Episodes))
	}
	switch a.Status {
	case "NOT_YET_RELEASED":
		out = append(out, i18n.T("not out yet"))
	case "RELEASING":
		out = append(out, i18n.T("airing"))
	}
	return strings.Join(out, " · ")
}

func (m media) anime() Anime {
	return Anime{AniList: m.ID, MALID: m.IDMal, Title: cmp.Or(m.Title.Romaji, m.Title.English), English: m.Title.English, Native: m.Title.Native, Names: m.Synonyms,
		Format: m.Format, Status: m.Status, Episodes: m.Episodes, Year: m.StartDate.Year, Month: m.StartDate.Month, Image: m.CoverImage.Large, Minutes: m.Duration}
}

const searchQuery = `query($text:String){Page(perPage:25){media(search:$text,type:ANIME,sort:SEARCH_MATCH){...m}}} ` + mediaFields

// Search finds anime by name, the best match first.
func Search(ctx context.Context, name string) ([]Anime, error) {
	if name = strings.TrimSpace(name); name == "" {
		return nil, i18n.Error("the name is missing")
	}
	var found []media
	for try := 0; ; try++ {
		var err error
		if found, err = getPage(ctx, searchQuery, map[string]any{"text": name}); err == nil {
			break
		}
		var busy errBusy
		if !errors.As(err, &busy) || busy.after > 10*time.Second || try == 2 {
			return nil, err
		}
		select {
		case <-time.After(busy.after):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	out := make([]Anime, 0, len(found))
	for _, m := range found {
		out = append(out, m.anime())
	}
	return out, nil
}

const numbersQuery = `query($ids:[Int]){Page(perPage:50){media(idMal_in:$ids,type:ANIME){...m duration}}} ` + mediaFields

// ByMAL finds anime by their MAL IDs, without what is related to them. Those
// that AniList doesn't have are left out. What was found before an error is
// returned along with it.
func ByMAL(ctx context.Context, malIDs []int64) (map[int64]Anime, error) {
	out := make(map[int64]Anime, len(malIDs))
	for ids := range slices.Chunk(malIDs, askAtOnce) {
		found, err := patiently(ctx, true, func() ([]media, error) { return getPage(ctx, numbersQuery, map[string]any{"ids": ids}) })
		if err != nil {
			return out, err
		}
		for _, m := range found {
			out[m.IDMal] = m.anime()
		}
	}
	return out, nil
}

// Family is an anime and all that is related to it (seasons, films, OVAs),
// itself first, and when AniList told so. It is empty for one that AniList
// doesn't know. What was learned before is returned along with an error.
func Family(ctx context.Context, malID int64) ([]Anime, time.Time, error) {
	if malID <= 0 {
		return nil, time.Time{}, nil
	}
	found, err := Families(ctx, []int64{malID})
	return found[malID].Members, found[malID].At, err
}

// Kin is what Family tells of an anime.
type Kin struct {
	Members []Anime
	At      time.Time
}

// Families is Family for several anime, by their MAL IDs, in about as many
// requests as for one: AniList takes few of them a minute.
func Families(ctx context.Context, malIDs []int64) (map[int64]Kin, error) {
	known := loadCache()
	ask := slices.DeleteFunc(slices.Clone(malIDs), func(id int64) bool { return id <= 0 || !known[id].expired() })
	var err error
	if len(ask) > 0 {
		var learned map[int64]family
		if learned, err = families(ctx, ask, false); err == nil {
			saveCache(learned)
		}
		for id, f := range learned {
			if err == nil || len(f.Members) > len(known[id].Members) {
				known[id] = f
			}
		}
	}
	out := make(map[int64]Kin, len(malIDs))
	for _, id := range malIDs {
		f := known[id]
		k := Kin{Members: make([]Anime, 0, len(f.Members)), At: time.Unix(f.At, 0).UTC()}
		for _, m := range f.Members {
			k.Members = append(k.Members, m.anime())
		}
		out[id] = k
	}
	return out, err
}
