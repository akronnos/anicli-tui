package backup

import (
	"cmp"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/seasons"
)

// Item is an entry of the user's MyAnimeList against the backup.
type Item struct {
	mal.UserAnimeItem
	Have int
	Want int    // 0 when unknown
	In   *Group // where its episodes are; nil when they aren't

	// Unsure is set when they aren't, but the backup has something of that
	// anime which wasn't recognised, and may be it.
	Unsure bool
}

// Whole reports whether every episode is in the backup.
func (i Item) Whole() bool { return i.In != nil && i.Have >= i.Want }

// Name is the title of the entry.
func (i Item) Name() string { return i.Node.Title }

// Anime is one anime folder of the backup, or one that should be there.
type Anime struct {
	Name       string
	Folder     string // on Anitsu; "" when it isn't there
	Groups     []*Group
	Items      []Item // of the list, among those asked for
	Containers []Container
	Size       int64
	Score      int // the user's, the highest

	entry catalog.Entry
	taken map[*Group]bool // the groups that are some entry of the list
}

// Lacks are the entries of the list that aren't whole in the backup.
func (a Anime) Lacks() []Item {
	return slices.DeleteFunc(slices.Clone(a.Items), Item.Whole)
}

// Short are the seasons in the backup with episodes missing, other than
// those that Lacks tells of.
func (a Anime) Short() []*Group {
	var out []*Group
	for _, g := range a.Groups {
		if !a.taken[g] && g.short() {
			out = append(out, g)
		}
	}
	return out
}

// short reports whether episodes are missing. A film isn't short: AniList
// may count another with it (Memory Snow is "1 of 2 OVAs").
func (g *Group) short() bool {
	if len(g.Episodes) == 1 {
		if _, err := strconv.Atoi(g.Episodes[0]); err != nil {
			return false
		}
	}
	return len(g.Episodes) > 0 && len(g.Episodes) < g.Want
}

var reNumbered = regexp.MustCompile(`^[a-z]*\d+(?:\.\d+)?$`)

// named reports whether what is in g has titles and no numbers, as films and
// OVAs do.
func (g *Group) named() bool {
	return len(g.Episodes) > 0 && !slices.ContainsFunc(g.Episodes, reNumbered.MatchString)
}

// has reports whether k is one of those in g, by its title. AniList has
// together what are several on MyAnimeList: "Memory Snow" and "Hyouketsu no
// Kizuna" are one entry of two OVAs.
func (g *Group) has(k seasons.Known) bool {
	return slices.ContainsFunc(g.Episodes, func(title string) bool { return seasons.Among(g.Entry, title, []seasons.Known{k}) == 0 })
}

var reSpecial = regexp.MustCompile(`(?i)\b(?:especia(?:l|is)|specials?|ovas?|oads?|extras?|recap)\b`)

// Unknown are the folders that weren't recognised, which may be what Lacks
// tells of. Specials aren't among them.
func (a Anime) Unknown() []*Group {
	var out []*Group
	for _, g := range a.Groups {
		if g.Title == "" && !a.taken[g] && len(g.Episodes) > 0 && !reSpecial.MatchString(g.Folder) && !slices.ContainsFunc(g.hints, reSpecial.MatchString) {
			out = append(out, g)
		}
	}
	return out
}

// maybe reports whether a folder that wasn't recognised could be this entry:
// it has about as many episodes, and its name says no other year.
func (i Item) maybe(g *Group) bool {
	_, year := g.called()
	more := len(g.Episodes) - i.Want
	return (i.Want == 0 || -1 <= more && more <= 1) && sameTime(year, i.Node.StartSeason.Year)
}

// Copy is the same videos in several containers.
type Copy struct {
	Containers []Container
	Size       int64 // of the videos, once
	// Whole says the containers have nothing else.
	Whole bool
}

// Spare is the space that the copies take beyond one.
func (c Copy) Spare() int64 { return c.Size * int64(len(c.Containers)-1) }

// Report is the state of the backup.
type Report struct {
	Missing []Anime // on the list, and not in the backup at all
	Partial []Anime // in the backup, with something missing
	Whole   []Anime
	Copies  []Copy
	// Versions are seasons in more than one release.
	Versions []Versions
	Unread   []Container
	Size     int64
	Warning  string

	items   map[int64]Item
	scores  map[string]int // the best that the user gave to something of an anime, by its folder
	folders map[string]*Anime
	ids     map[int64]*Anime // by the catalog's ID
	titles  map[string][]titled
	inv     *Inventory
}

// Report compares the backup with the user's list, of which want tells the
// statuses to go by ("completed").
func (inv *Inventory) Report(matched []mal.MatchedAnime, want func(status string) bool) *Report {
	r := &Report{Warning: inv.Warning, items: make(map[int64]Item), scores: make(map[string]int), folders: make(map[string]*Anime), ids: make(map[int64]*Anime), titles: make(map[string][]titled), inv: inv}
	taken := inv.assign(matched, r.items)

	by := inv.byTarget()
	for _, c := range inv.Containers {
		r.Size += c.Size
		if !c.Read {
			r.Unread = append(r.Unread, c)
		}
	}
	all := make(map[string]*Anime)
	var order []*Anime
	get := func(key string) *Anime {
		a := all[key]
		if a == nil {
			a = &Anime{taken: taken}
			all[key] = a
			order = append(order, a)
		}
		return a
	}
	for _, g := range inv.Groups {
		a := get(strings.ToLower(g.Anime))
		if a.Name == "" {
			a.Name, a.Folder, a.entry = path.Base(g.Anime), g.Entry.Folder(), g.Entry
		}
		a.Groups = append(a.Groups, g)
		a.Size += g.Size
		for _, t := range g.Containers {
			if !slices.ContainsFunc(a.Containers, func(c Container) bool { return c.Target == t }) {
				a.Containers = append(a.Containers, by[t])
			}
		}
	}
	for _, m := range matched {
		it := r.items[m.Item.Node.ID]
		key := strings.ToLower(m.AnitsuFolder())
		if it.In != nil {
			key = strings.ToLower(it.In.Anime)
		} else if key == "" {
			key = "mal\x00" + m.Item.Node.Title
		}
		r.scores[key] = max(r.scores[key], m.Item.ListStatus.Score)
		if want != nil && !want(m.Item.ListStatus.Status) {
			continue
		}
		a := get(key)
		if a.Name == "" {
			a.Name = m.Item.Node.Title
			if m.AnitsuEntry != nil {
				a.Name, a.Folder, a.entry = m.AnitsuEntry.Name, m.AnitsuEntry.Folder(), *m.AnitsuEntry
			}
		}
		a.Items = append(a.Items, it)
		a.Score = max(a.Score, m.Item.ListStatus.Score)
	}
	for _, a := range order {
		slices.SortStableFunc(a.Items, byDate)
		there := slices.ContainsFunc(a.Groups, func(g *Group) bool { return len(g.Episodes) > 0 })
		switch {
		case !there && len(a.Items) > 0:
			r.Missing = append(r.Missing, *a)
		case len(a.Lacks()) > 0 || len(a.Short()) > 0:
			r.Partial = append(r.Partial, *a)
		default:
			r.Whole = append(r.Whole, *a)
		}
		if a.Folder != "" && len(a.Groups) > 0 {
			r.folders[strings.ToLower(strings.Trim(a.Folder, "/"))] = a
			if a.entry.MALID > 0 {
				r.ids[a.entry.MALID] = a
			}
			r.name(a.entry.AllTitles(), yearOf(a.entry), a.mark())
		}
	}
	for _, m := range matched {
		id := m.Item.Node.ID
		if a, it := all[strings.ToLower(m.AnitsuFolder())], r.items[id]; a != nil && it.In == nil {
			it.Unsure = slices.ContainsFunc(a.Unknown(), it.maybe)
			r.items[id] = it
		}
		if k := r.Item(id); k != None {
			r.name(titles(m.Item.Node), m.Item.Node.StartSeason.Year, k)
		}
	}
	name := func(a, b Anime) int { return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) }
	slices.SortStableFunc(r.Missing, func(a, b Anime) int { return cmp.Or(cmp.Compare(b.Score, a.Score), name(a, b)) })
	slices.SortStableFunc(r.Partial, name)
	slices.SortStableFunc(r.Whole, name)
	r.Copies, r.Versions = copies(inv.Containers), inv.versions()
	return r
}

// List is the user's whole list, in no order, whatever statuses the report
// goes by.
func (r *Report) List() []Item { return slices.Collect(maps.Values(r.items)) }

// Others are the seasons and films in the backup that aren't on the list.
func (r *Report) Others() []*Group {
	listed := make(map[*Group]bool)
	for _, it := range r.items {
		listed[it.In] = true
	}
	return slices.DeleteFunc(slices.Clone(r.inv.Groups), func(g *Group) bool { return listed[g] || len(g.Episodes) == 0 })
}

func byDate(a, b Item) int {
	order := map[string]int{"winter": 0, "spring": 1, "summer": 2, "fall": 3}
	x, y := a.Node.StartSeason, b.Node.StartSeason
	return cmp.Or(cmp.Compare(x.Year, y.Year), cmp.Compare(order[x.Season], order[y.Season]))
}

func yearOf(e catalog.Entry) int {
	if e.Year == nil {
		return 0
	}
	return int(*e.Year)
}

func isSeries(n mal.AnimeNode) bool {
	return n.MediaType == "" || n.MediaType == "tv" || n.MediaType == "ona"
}

func known(n mal.AnimeNode) seasons.Known {
	return seasons.Known{Titles: titles(n), Year: n.StartSeason.Year, Series: isSeries(n)}
}

func titles(n mal.AnimeNode) []string {
	out := []string{strings.TrimSuffix(n.Title, " (TV)")}
	for _, t := range append([]string{n.AlternativeTitles.En}, n.AlternativeTitles.Synonyms...) {
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

// assign finds which group each entry of the list is, into items. It returns
// the groups that are some entry.
func (inv *Inventory) assign(matched []mal.MatchedAnime, items map[int64]Item) map[*Group]bool {
	taken := make(map[*Group]bool)
	ids := make(map[int64]*Group)
	for _, g := range inv.Groups {
		if g.MALID > 0 && len(g.Episodes) > 0 {
			ids[g.MALID] = g
		}
	}
	give := func(id int64, g *Group, have int) {
		it := items[id]
		if it.Want == 0 {
			it.Want = g.Want
		}
		it.In, it.Have = g, have
		items[id] = it
		taken[g] = true
	}
	folders := make(map[string][]mal.MatchedAnime) // the entries of an anime's folder
	for _, m := range matched {
		id := m.Item.Node.ID
		items[id] = Item{UserAnimeItem: m.Item, Want: m.Item.Node.NumEpisodes}
		if g := ids[id]; g != nil {
			if n := m.Item.Node.NumEpisodes; n == 0 || n >= g.Want || !g.named() {
				give(id, g, len(g.Episodes))
			} else if g.has(known(m.Item.Node)) {
				give(id, g, n)
			}
		}
		if m.AnitsuEntry != nil {
			k := strings.ToLower(m.AnitsuFolder())
			folders[k] = append(folders[k], m)
		}
	}
	// The list goes by Anitsu's folders. What was saved from elsewhere is
	// known by its title: the World Cloud has a folder for each season.
	named := make(map[string]mal.AnimeNode)
	for _, m := range matched {
		for _, t := range titles(m.Item.Node) {
			if t = catalog.Normalize(t); t != "" && named[t].ID == 0 && items[m.Item.Node.ID].In == nil {
				named[t] = m.Item.Node
			}
		}
	}
	groups := make(map[string][]*Group)
	for _, g := range inv.Groups {
		if f := g.Entry.Folder(); f != "" && len(g.Episodes) > 0 {
			groups[strings.ToLower(f)] = append(groups[strings.ToLower(f)], g)
		}
		if !g.own || taken[g] || len(g.Episodes) == 0 {
			continue
		}
		for _, t := range g.Entry.AllTitles() {
			if n := named[catalog.Normalize(t)]; n.ID > 0 && items[n.ID].In == nil && sameTime(g.Year, n.StartSeason.Year) {
				give(n.ID, g, len(g.Episodes))
				break
			}
		}
	}
	for f, ms := range folders {
		open := func() (out []mal.MatchedAnime) {
			for _, m := range ms {
				if items[m.Item.Node.ID].In == nil {
					out = append(out, m)
				}
			}
			return out
		}
		for _, g := range groups[f] {
			left := open()
			if g.Want > 1 && g.named() {
				for _, m := range left {
					if !isSeries(m.Item.Node) && g.has(known(m.Item.Node)) {
						give(m.Item.Node.ID, g, max(1, m.Item.Node.NumEpisodes))
					}
				}
			}
			if taken[g] {
				continue
			}
			if g.own {
				// The catalog may have it under another ID than the list.
				for _, m := range left {
					if seasons.IsAnime(g.Entry, titles(m.Item.Node)[0]) {
						give(m.Item.Node.ID, g, len(g.Episodes))
						break
					}
				}
				continue
			}
			if g.Title != "" || len(left) == 0 {
				continue
			}
			among := make([]seasons.Known, len(left))
			for i, m := range left {
				among[i] = known(m.Item.Node)
			}
			for _, h := range g.hints {
				if at := seasons.Among(g.Entry, h, among); at >= 0 {
					give(left[at].Item.Node.ID, g, len(g.Episodes))
					break
				}
			}
		}
		// Numbering may go on from one season to the next: "86 S01" has the
		// 23 episodes of two entries.
		var inOrder []Item
		for _, m := range ms {
			if isSeries(m.Item.Node) {
				inOrder = append(inOrder, items[m.Item.Node.ID])
			}
		}
		slices.SortStableFunc(inOrder, byDate)
		for i, it := range inOrder {
			if it.In == nil || it.Want == 0 {
				continue
			}
			rest := it.Have - it.Want
			for _, next := range inOrder[i+1:] {
				if next.In != nil || next.Want == 0 || next.Want > rest {
					break
				}
				give(next.Node.ID, it.In, next.Want)
				rest -= next.Want
			}
		}
	}
	return taken
}

// copies finds the videos that are in more than one container.
func copies(cs []Container) []Copy {
	in := make(map[video][]int)
	called := make(map[video]video) // by any name that a video is known by, the one in the others
	var order []video
	for i, c := range cs {
		for _, f := range c.Files {
			names := f.known()
			v := names[0]
			if at := slices.IndexFunc(names, func(n video) bool { _, ok := called[n]; return ok }); at >= 0 {
				v = called[names[at]]
			}
			for _, n := range names {
				called[n] = v
			}
			if at := in[v]; len(at) == 0 {
				order = append(order, v)
			} else if at[len(at)-1] == i {
				continue
			}
			in[v] = append(in[v], i)
		}
	}
	type same struct {
		at    []int
		size  int64
		count int
	}
	var sets []*same
	for _, v := range order {
		at := in[v]
		if len(at) < 2 {
			continue
		}
		i := slices.IndexFunc(sets, func(s *same) bool { return slices.Equal(s.at, at) })
		if i < 0 {
			i = len(sets)
			sets = append(sets, &same{at: at})
		}
		sets[i].size += v.size
		sets[i].count++
	}
	var out []Copy
	for _, s := range sets {
		c := Copy{Size: s.size, Whole: true}
		for _, i := range s.at {
			c.Containers = append(c.Containers, cs[i])
			c.Whole = c.Whole && len(cs[i].Files) == s.count
		}
		out = append(out, c)
	}
	slices.SortStableFunc(out, func(a, b Copy) int { return cmp.Compare(b.Spare(), a.Spare()) })
	return out
}

// Spare is the space that all copies take beyond one.
func (r *Report) Spare() (n int64) {
	for _, c := range r.Copies {
		n += c.Spare()
	}
	return n
}
