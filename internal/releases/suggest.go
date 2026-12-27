package releases

import (
	"cmp"
	"context"
	"path"
	"slices"
	"strings"
	"time"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/seasons"
)

// Suggestion is an anime that has ended and that the user doesn't have in BD,
// going by their backup.
type Suggestion struct {
	MAL   int64
	Name  string
	From  Source // what the backup has it from: Web, TV, DVD; Untold when it isn't there
	Have  int    // how many episodes it has like that
	BD    int    // and in BD, which are fewer
	Film  bool
	Ended time.Time // zero when it isn't known
	Score int       // the user's; 0 when they gave none

	when           string // Ended, as far as it is known: "09/2026", or "2026"
	names          []string
	episodes, year int
}

// newFor is how long after its end an anime that isn't in the backup is
// suggested: a BD comes out within a year or so. What is older and isn't
// there, the user knows, and the window of the backup lists it.
const newFor = 2 * 365 * 24 * time.Hour

// Suggest tells what the user may want to wait for, by how the backup is
// against their list: first what it has, but not in BD, and then what ended a
// short time ago and isn't there. In each, what the user rated best comes
// first. known is all that the list of releases knows (Store.All): what is in
// it was decided already. r is nil when the backup was never read.
func Suggest(r *backup.Report, known []Wait, now time.Time) []Suggestion {
	if r == nil {
		return nil
	}
	decided := make(map[int64]bool)
	for _, w := range known {
		decided[w.Anime.MAL] = true
	}
	var out []Suggestion
	add := func(s Suggestion, in *backup.Group) {
		if s.MAL == 0 || decided[s.MAL] {
			return
		}
		if in != nil {
			if s.From, s.Have, s.BD = made(in); s.BD >= s.Have {
				return
			}
		}
		out = append(out, s)
	}
	for _, it := range r.List() {
		n := it.Node
		if n.Airing != mal.AiringFinished || it.ListStatus.Status == mal.StatusDropped {
			continue
		}
		ended := n.Ended()
		if it.In == nil && (it.Unsure || !hasDiscs(n.MediaType) || now.Sub(ended) > newFor) {
			continue
		}
		s := Suggestion{when: monthOf(n.EndDate), MAL: n.ID, Name: n.Title, Film: n.MediaType == "movie", Ended: ended, Score: it.ListStatus.Score, episodes: n.NumEpisodes, year: n.StartSeason.Year}
		s.names = append([]string{n.Title, n.AlternativeTitles.En, n.AlternativeTitles.Ja}, n.AlternativeTitles.Synonyms...)
		add(s, it.In)
	}
	for _, g := range r.Others() {
		if g.Want == 0 || len(g.Episodes) < g.Want { // it may still be airing: the list would tell, but it isn't there
			continue
		}
		add(Suggestion{MAL: g.MALID, Name: g.Name(), names: []string{g.Name()}, episodes: g.Want, year: g.Year}, g)
	}
	slices.SortFunc(out, func(a, b Suggestion) int {
		return cmp.Or(cmp.Compare(min(1, b.Have), min(1, a.Have)), cmp.Compare(b.Score, a.Score), b.Ended.Compare(a.Ended), strings.Compare(a.Name, b.Name), cmp.Compare(a.MAL, b.MAL))
	})
	return out
}

// monthOf writes MyAnimeList's "2026-09-28" as "09/2026".
func monthOf(date string) string {
	if p := strings.Split(date, "-"); len(p) > 1 {
		return p[1] + "/" + p[0]
	}
	return date
}

// hasDiscs reports whether what MyAnimeList calls kind gets a BD of its own.
// Specials come with that of their season.
func hasDiscs(kind string) bool {
	return !slices.Contains([]string{"music", "pv", "cm", "special"}, kind)
}

// made is what the backup has a season from when that isn't a BD, in how many
// episodes, and how many it has in BD: each of the container with the most.
func made(g *backup.Group) (from Source, have, bd int) {
	for _, s := range g.Shares {
		n := make(map[Source]int)
		for _, f := range s.Files() {
			n[sourceOf(f.Path)]++
		}
		bd = max(bd, n[BD])
		for _, src := range []Source{Web, TV, DVD, Cam} {
			if n[src] > have {
				from, have = src, n[src]
			}
		}
	}
	return from, have, bd
}

// onlyWeb are groups that take episodes from the web and nowhere else, and
// don't say so in their names. Read takes the "raws" off Erai-raws.
var onlyWeb = []string{"subsplease", "erai", "horriblesubs"}

// sourceOf is what a video of the backup was made from, by its name or, when
// that doesn't say, by those of the folders it is in, the closest first.
func sourceOf(file string) Source {
	web := false
	for p := strings.Trim(file, "/"); p != "" && p != "."; p = path.Dir(p) {
		t := Read(path.Base(p))
		if t.Source != Untold {
			return t.Source
		}
		web = web || slices.Contains(onlyWeb, strings.ToLower(t.Group()))
	}
	if web {
		return Web
	}
	return Untold
}

// Why says why it is suggested: "only in WEB, 12 ep. · score 9".
func (s Suggestion) Why() string {
	var out []string
	switch from := strings.ToUpper(string(s.From)); {
	case s.From != Untold && s.BD > 0:
		out = append(out, i18n.F("%d ep. in %s and %d in BD", s.Have, from, s.BD))
	case s.From != Untold && s.Have == 1:
		out = append(out, i18n.F("only in %s", from))
	case s.From != Untold:
		out = append(out, i18n.F("only in %s, %d ep.", from, s.Have))
	case s.Film:
		out = append(out, i18n.F("premiered in %s", s.when))
	default:
		out = append(out, i18n.F("ended in %s", s.when))
	}
	if s.Score > 0 {
		out = append(out, i18n.F("score %d", s.Score))
	}
	return strings.Join(out, " · ")
}

// anime is what there is to go by without AniList.
func (s Suggestion) anime() Anime {
	a := Anime{MAL: s.MAL, Film: s.Film, Episodes: s.episodes, Year: s.year}
	for _, n := range s.names {
		if n = strings.TrimSpace(n); n != "" && !slices.Contains(a.Names, n) {
			a.Names = append(a.Names, n)
		}
	}
	return a
}

// AddSuggested waits for those anime. AniList is asked about all of them at
// once; what it couldn't tell about isn't added, and comes with an error.
func (s *Store) AddSuggested(ctx context.Context, some []Suggestion) (added []Wait, err error) {
	ids := make([]int64, len(some))
	for i, sg := range some {
		ids[i] = sg.MAL
	}
	found, failed := seasons.Families(ctx, ids)
	for _, sg := range some {
		w := Wait{Anime: sg.anime()}
		if kin := found[sg.MAL]; len(kin.Members) > 0 {
			w.Anime, w.AnimeAt, w.Image = Of(kin.Members[0], kin.Members), kin.At, kin.Members[0].Image
		} else if failed != nil {
			continue
		}
		w, isNew, err := s.Add(w)
		if err != nil {
			return added, err
		}
		if isNew {
			added = append(added, w)
		}
	}
	return added, failed
}

// Refuse records that the user doesn't want to wait for those anime, so that
// they aren't suggested again, here or on the other devices.
func (s *Store) Refuse(some []Suggestion) error {
	return s.update(func(l *stored) error {
		for _, sg := range some {
			w := Wait{Anime: sg.anime(), State: Gone, At: s.now(), Added: s.now()}
			w.ID = idOf(w.Anime)
			if !slices.ContainsFunc(l.Waits, func(o Wait) bool { return o.Anime.MAL == sg.MAL }) {
				l.Waits = append(l.Waits, w)
			}
		}
		return nil
	})
}
