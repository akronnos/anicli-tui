package backup

import (
	"context"
	"path"
	"slices"
	"strings"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/seasons"
)

// Mark is how much of something is in the backup.
type Mark int

const (
	None Mark = iota
	Part
	Whole
)

// String is the mark for lists.
func (m Mark) String() string { return [...]string{"", "☁½", "☁"}[m] }

// Item tells how much of an entry of the user's list is in the backup.
func (r *Report) Item(id int64) Mark {
	it, ok := r.items[id]
	switch {
	case !ok || it.In == nil:
		return None
	case it.Whole():
		return Whole
	}
	return Part
}

// Anime tells how much of an anime is in the backup, by its folder on Anitsu
// or its ID, as far as the user's list and the seasons there tell.
func (r *Report) Anime(folder string, malID int64) Mark {
	a := r.folders[strings.ToLower(strings.Trim(folder, "/"))]
	if a == nil && malID > 0 {
		a = r.ids[malID]
	}
	return a.mark()
}

func (a *Anime) mark() Mark {
	switch {
	case a == nil || len(a.Groups) == 0:
		return None
	case len(a.Lacks()) > 0 || len(a.Short()) > 0:
		return Part
	}
	return Whole
}

// titled is something of the backup that goes by a title.
type titled struct {
	year int
	mark Mark
}

func (r *Report) name(titles []string, year int, k Mark) {
	seen := make(map[string]bool)
	for _, t := range titles {
		if t = catalog.Normalize(t); t != "" && !seen[t] {
			seen[t] = true
			r.titles[t] = append(r.titles[t], titled{year, k})
		}
	}
}

// Titled tells how much of what has a title is in the backup: an entry of
// the user's list, or an anime. It is for what has neither an ID nor a folder
// on Anitsu, such as what is in the World Cloud. The year, 0 when unknown,
// tells remakes apart.
func (r *Report) Titled(title string, year int) Mark {
	out := None
	for _, t := range r.titles[catalog.Normalize(title)] {
		if sameTime(year, t.year) && (out == None || t.mark < out) {
			out = t.mark
		}
	}
	return out
}

func sameTime(a, b int) bool { return a == 0 || b == 0 || a-b <= 1 && b-a <= 1 }

// Seasons tells which of the folders names, inside the anime's folder p, are
// in the backup. It asks nobody.
func (r *Report) Seasons(p string, names []string) map[string]Mark {
	a := r.folders[strings.ToLower(strings.Trim(p, "/"))]
	if a == nil {
		return nil
	}
	out := make(map[string]Mark)
	ids := identify(context.Background(), a.entry, names, true)
	for _, n := range names {
		for _, g := range a.Groups {
			same := g.Folder != "" && catalog.Normalize(g.Folder) == catalog.Normalize(n)
			switch {
			case len(g.Episodes) == 0, !same && (g.MALID == 0 || g.MALID != ids[n]):
				continue
			case !same && g.named() && len(g.Episodes) < g.Want && !a.isOf(n, g): // another of those AniList has together
				continue
			}
			if out[n] = Whole; g.short() && r.Item(g.MALID) != Whole {
				out[n] = Part
			}
		}
	}
	return out
}

// isOf reports whether the folder n is about one of those in g, which have
// titles and no numbers.
func (a *Anime) isOf(n string, g *Group) bool {
	title, year := seasons.Title(n)
	return g.has(seasons.Known{Titles: []string{title}, Year: year}) || slices.ContainsFunc(a.Items, func(it Item) bool {
		return it.In == g && seasons.Among(a.entry, n, []seasons.Known{known(it.Node)}) == 0
	})
}

// identify gives the MAL IDs of the folders inside an anime's.
func identify(ctx context.Context, anime catalog.Entry, names []string, offline bool) map[string]int64 {
	out := make(map[string]int64)
	of := make([]seasons.Of, 0, len(names))
	for _, n := range names {
		if seasons.IsAnime(anime, n) {
			out[n] = anime.MALID
		} else if seasons.Asks(anime, n) {
			of = append(of, seasons.Of{Anime: anime, Folder: n})
		}
	}
	if offline {
		c, cancel := context.WithCancel(ctx)
		cancel()
		ctx = c
	}
	found, _ := seasons.LookupAll(ctx, of, false)
	for i, s := range found {
		if s.MALID > 0 {
			out[of[i].Folder] = s.MALID
		}
	}
	return out
}

// Wanted finds the folders on Anitsu of what the backup lacks of a: dirs are
// the folders inside the anime's. The names of what has no folder of its own
// are in lost; an anime without season folders is all in its own.
func (a Anime) Wanted(ctx context.Context, dirs []string) (targets, lost []string) {
	if a.Folder == "" {
		for _, it := range a.Lacks() {
			lost = append(lost, it.Name())
		}
		return nil, lost
	}
	var named []string
	for _, d := range dirs {
		if !seasons.IsRelease(d) && (seasons.IsAnime(a.entry, d) || seasons.Asks(a.entry, d)) {
			named = append(named, d)
		}
	}
	lacks := a.Lacks()
	if len(named) == 0 {
		return []string{a.Folder}, nil
	}
	ids := identify(ctx, a.entry, named, false)
	add := func(d string) {
		t := path.Join(a.Folder, d)
		for _, have := range targets {
			if have == t {
				return
			}
		}
		targets = append(targets, t)
	}
	for _, it := range lacks {
		found := false
		for _, d := range named {
			own := ids[d] == a.entry.MALID && seasons.IsAnime(a.entry, titles(it.Node)[0])
			if ids[d] > 0 && (ids[d] == it.Node.ID || own) {
				add(d)
				found = true
			}
		}
		if !found {
			for _, d := range named {
				if seasons.Among(a.entry, d, []seasons.Known{known(it.Node)}) == 0 {
					add(d)
					found = true
				}
			}
		}
		if !found {
			lost = append(lost, it.Name())
		}
	}
	// Seasons that lack episodes.
	for _, g := range a.Short() {
		found := false
		for _, d := range named {
			if ids[d] > 0 && ids[d] == g.MALID || g.own && seasons.IsAnime(a.entry, d) {
				add(d)
				found = true
			}
		}
		if !found {
			lost = append(lost, g.Name())
		}
	}
	return targets, lost
}

// Home is the container that has this anime and nothing else, for what is
// missing to go to, or nil when there isn't exactly one.
func (r *Report) Home(a Anime) *Container {
	if len(a.Containers) != 1 || a.Containers[0].Away {
		return nil
	}
	c := a.Containers[0]
	for _, g := range r.inv.Groups {
		for _, t := range g.Containers {
			if t == c.Target && !strings.EqualFold(g.Anime, a.groupKey()) {
				return nil
			}
		}
	}
	return &c
}

func (a Anime) groupKey() string {
	if len(a.Groups) > 0 {
		return a.Groups[0].Anime
	}
	return a.Folder
}
