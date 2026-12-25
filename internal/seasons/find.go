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

// About tells it from others with its name: "Série · 10/2024 · 16 ep.".
func (a Anime) About() string {
	out := []string{cmp.Or(map[string]string{"TV": "Série", "TV_SHORT": "Série curta", "MOVIE": "Filme", "SPECIAL": "Especial"}[a.Format], a.Format, "Anime")}
	switch {
	case a.Year == 0:
		out = append(out, "sem data")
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
		out = append(out, "não estreou")
	case "RELEASING":
		out = append(out, "no ar")
	}
	return strings.Join(out, " · ")
}

func (m media) anime() Anime {
	return Anime{AniList: m.ID, MALID: m.IDMal, Title: cmp.Or(m.Title.Romaji, m.Title.English), English: m.Title.English, Native: m.Title.Native, Names: m.Synonyms,
		Format: m.Format, Status: m.Status, Episodes: m.Episodes, Year: m.StartDate.Year, Month: m.StartDate.Month, Image: m.CoverImage.Large}
}

const searchQuery = `query($text:String){Page(perPage:25){media(search:$text,type:ANIME,sort:SEARCH_MATCH){...m}}} ` + mediaFields

// Search finds anime by name, the best match first.
func Search(ctx context.Context, name string) ([]Anime, error) {
	if name = strings.TrimSpace(name); name == "" {
		return nil, errors.New("falta o nome")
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

// Family is an anime and all that is related to it (seasons, films, OVAs),
// itself first, and when AniList told so. It is empty for one that AniList
// doesn't know. What was learned before is returned along with an error.
func Family(ctx context.Context, malID int64) ([]Anime, time.Time, error) {
	if malID <= 0 {
		return nil, time.Time{}, nil
	}
	known := loadCache()[malID]
	var err error
	if known.expired() {
		var learned map[int64]family
		if learned, err = families(ctx, []int64{malID}, false); err == nil {
			saveCache(learned)
			known = learned[malID]
		} else if f := learned[malID]; len(f.Members) > len(known.Members) {
			known = f
		}
	}
	out := make([]Anime, 0, len(known.Members))
	for _, m := range known.Members {
		out = append(out, m.anime())
	}
	return out, time.Unix(known.At, 0).UTC(), err
}
