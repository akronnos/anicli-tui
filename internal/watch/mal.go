package watch

import (
	"cmp"
	"slices"
	"strings"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/mal"
)

// Candidate is a MAL entry that an anime's folder may hold episodes of:
// one of its seasons.
type Candidate struct {
	Node   mal.AnimeNode
	Status mal.ListStatus // zero when it isn't in the user's list
	InList bool
	After  int64 // the entry it is the sequel of, when only that is known of when it came
}

// Candidates finds the MAL entries that the anime folder anime may hold
// episodes of: those of the user's list matched to its folder, the
// catalog's own entry, and its sequels as MAL relates them.
func Candidates(anime string, matched []mal.MatchedAnime, entries []catalog.Entry, relations map[int64][]mal.RelatedAnime) []Candidate {
	var folder *catalog.Entry
	for i := range entries {
		if fold(entries[i].Name) == fold(anime) {
			folder = &entries[i]
			break
		}
	}
	if folder == nil {
		return nil
	}
	var out []Candidate
	have := make(map[int64]bool)
	for _, m := range matched {
		if m.AnitsuEntry != nil && strings.EqualFold(m.AnitsuEntry.Folder(), folder.Folder()) && !have[m.Item.Node.ID] {
			have[m.Item.Node.ID] = true
			out = append(out, Candidate{Node: m.Item.Node, Status: m.Item.ListStatus, InList: true})
		}
	}
	if folder.MALID > 0 && !have[folder.MALID] {
		have[folder.MALID] = true
		node := mal.AnimeNode{ID: folder.MALID, Title: folder.Title}
		if folder.Episodes != nil {
			node.NumEpisodes = int(*folder.Episodes)
		}
		if folder.Year != nil {
			node.StartSeason.Year = int(*folder.Year)
		}
		out = append(out, Candidate{Node: node})
	}
	// Sequels missing from the list, in their order, after the entry.
	id := folder.MALID
	for range 8 {
		next := int64(0)
		for _, r := range relations[id] {
			if r.RelationType == "sequel" {
				next = r.MALID
				if !have[next] {
					have[next] = true
					out = append(out, Candidate{Node: mal.AnimeNode{ID: next, Title: r.Title}, After: id})
				}
				break
			}
		}
		if next == 0 {
			break
		}
		id = next
	}
	return out
}

// Proposal is an update to the user's MAL list for the episodes watched.
type Proposal struct {
	Node   mal.AnimeNode
	InList bool
	From   int    // episodes watched, as MAL has it
	To     int    // and as it would be
	Status string // what the entry becomes
	Anime  string
	// Covers tells the episodes this proposal accounts for.
	Covers func(Episode) bool
}

// Propose works out what to tell MAL of the watched episodes eps, all of
// the same anime, among the cands of its folder. Episodes that fit none, or
// that MAL already counts, give nothing.
func Propose(eps []Episode, cands []Candidate) []Proposal {
	seasons := seasonsOf(cands)
	type found struct {
		c   Candidate
		top int
		eps map[string]bool
	}
	by := make(map[int64]*found)
	var order []int64
	for _, e := range eps {
		n, ok := e.Num()
		if !ok || n <= 0 {
			continue
		}
		c, rel, ok := place(seasons, e.Season, n)
		if !ok {
			continue
		}
		f := by[c.Node.ID]
		if f == nil {
			f = &found{c: c, eps: make(map[string]bool)}
			by[c.Node.ID] = f
			order = append(order, c.Node.ID)
		}
		f.top = max(f.top, rel)
		f.eps[e.key()] = true
	}
	var out []Proposal
	for _, id := range order {
		f := by[id]
		from := f.c.Status.NumEpisodesWatched
		if f.c.Status.Status == mal.StatusCompleted || f.top <= from {
			continue
		}
		status := mal.StatusWatching
		if total := f.c.Node.NumEpisodes; total > 0 && f.top >= total {
			status = mal.StatusCompleted
		}
		keys := f.eps
		out = append(out, Proposal{
			Node:   f.c.Node,
			InList: f.c.InList,
			From:   from,
			To:     f.top,
			Status: status,
			Anime:  eps[0].Anime,
			Covers: func(e Episode) bool { return keys[e.key()] },
		})
	}
	return out
}

// Accounted tells the episodes of eps that MAL already counts, so there is
// nothing to propose for them.
func Accounted(eps []Episode, cands []Candidate) func(Episode) bool {
	seasons := seasonsOf(cands)
	return func(e Episode) bool {
		n, ok := e.Num()
		if !ok {
			return false
		}
		c, rel, ok := place(seasons, e.Season, n)
		return ok && (c.Status.Status == mal.StatusCompleted || rel <= c.Status.NumEpisodesWatched)
	}
}

// seasonsOf orders the series among cands (movies and OVAs aside) by when
// they began: the seasons, as folders and file names number them.
func seasonsOf(cands []Candidate) []Candidate {
	var dated, related []Candidate
	for _, c := range cands {
		switch c.Node.MediaType {
		case "", "tv", "ona":
			if c.Node.StartSeason.Year > 0 || c.After == 0 {
				dated = append(dated, c)
			} else {
				related = append(related, c)
			}
		}
	}
	order := map[string]int{"winter": 0, "spring": 1, "summer": 2, "fall": 3}
	year := func(c Candidate) int {
		if c.Node.StartSeason.Year == 0 {
			return 1 << 30 // unknown: last
		}
		return c.Node.StartSeason.Year
	}
	slices.SortStableFunc(dated, func(a, b Candidate) int {
		return cmp.Or(cmp.Compare(year(a), year(b)), cmp.Compare(order[a.Node.StartSeason.Season], order[b.Node.StartSeason.Season]))
	})
	// A sequel MAL relates goes right after the season it follows.
	out := dated
	for _, c := range related {
		at := slices.IndexFunc(out, func(o Candidate) bool { return o.Node.ID == c.After })
		if at < 0 {
			out = append(out, c)
		} else {
			out = slices.Insert(out, at+1, c)
		}
	}
	return out
}

// place finds the season episode n of season (0 = not stated) belongs to,
// and its number there: numbering may go on from one season to the next.
func place(seasons []Candidate, season, n int) (Candidate, int, bool) {
	start := 0
	if season > 0 {
		start = season - 1
		if start >= len(seasons) {
			return Candidate{}, 0, false
		}
		if total := seasons[start].Node.NumEpisodes; total == 0 || n <= total {
			return seasons[start], n, true
		}
		// "S2/26.mkv": counted from the first season.
		for _, c := range seasons[:start] {
			n -= c.Node.NumEpisodes
		}
		if n <= 0 {
			return Candidate{}, 0, false
		}
	}
	for _, c := range seasons[start:] {
		total := c.Node.NumEpisodes
		if total == 0 || n <= total {
			return c, n, true
		}
		if season > 0 {
			return Candidate{}, 0, false
		}
		n -= total
	}
	return Candidate{}, 0, false
}
