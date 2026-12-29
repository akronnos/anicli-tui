package mux

import (
	"path"
	"slices"
	"strings"
)

// The release of a later season often says only its title, "Dr. STONE - Stone Wars
// - 01", and not that it is the second. When the other side has several seasons,
// they tell: by their own titles, or by how many episodes each of them has. That
// may be wrong, as when it is a season that the other side doesn't have, so
// Analyze goes by the audio to keep it.

// seasonGuess is the season that the files of a release were given so.
type seasonGuess struct{ season int }

// leastByCount is how many episodes a season needs to be told by that: in very
// short ones, it may agree by chance.
const leastByCount = 5

// tellSeasons gives a season to the releases of in that state none, where by, the
// files of the other side, tell which it is. It reports whether any got one.
func tellSeasons(in, by []*file) bool {
	known := spansOf(by)
	shows := make(map[string]map[int]bool) // the seasons that by has under each title
	unstated := make(map[string]bool)
	for _, f := range telling(by) {
		if f.key.season == 0 {
			unstated[f.show] = true
		}
	}
	// Next to later ones, the season that isn't stated is the first.
	first := known[1] == (span{}) && len(unstated) == 1
	if first {
		known[1] = known[0]
	}
	delete(known, 0)
	if len(known) < 2 {
		return false
	}
	for _, f := range telling(by) {
		season := f.key.season
		if season == 0 && first {
			season = 1
		}
		if shows[f.show] == nil {
			shows[f.show] = make(map[int]bool)
		}
		if season > 0 {
			shows[f.show][season] = true
		}
	}

	type release struct{ dir, show string }
	of := func(f *file) release { return release{path.Dir(f.item.Path), f.show} }
	var order []release
	spans, plain, isnt := make(map[release]span), make(map[string]bool), make(map[release]int)
	for show, seasons := range shows {
		plain[show] = len(seasons) > 0
	}
	for _, f := range in {
		n := whole(f.key.ep)
		switch {
		case f.key.kind != "" || n == 0:
		case f.key.season > 0:
			if f.guess == nil {
				plain[f.show] = true
			}
		case f.show != "":
			r := of(f)
			sp, seen := spans[r]
			if !seen {
				order = append(order, r)
				sp.first = n
			}
			spans[r] = span{min(sp.first, n), max(sp.last, n)}
			isnt[r] = f.isnt
		}
	}

	told := false
	for _, r := range order {
		sp := spans[r]
		season := 0
		if named := shows[r.show]; len(named) == 1 {
			for s := range named { // the title is that of a single season
				if sp.first >= known[s].first && sp.last <= known[s].last {
					season = s
				}
			}
		}
		if season == 0 && sp.last-sp.first+1 >= leastByCount {
			var as []int
			for s, k := range known {
				if sp.asLong(k) {
					as = append(as, s)
				}
			}
			switch {
			case plain[r.show]: // others would say that they are a later one
				if slices.Contains(as, 1) {
					season = 1
				}
			case len(as) == 1:
				season = as[0]
			}
		}
		if season == 0 || season == isnt[r] {
			continue
		}
		told = true
		guess := &seasonGuess{season}
		for _, f := range in { // its openings too
			if dir := of(f).dir; f.key.season == 0 && f.show == r.show && (dir == r.dir || r.dir == "." || strings.HasPrefix(dir, r.dir+"/")) {
				f.key.season, f.guess = season, guess
			}
		}
	}
	if told && first {
		markFirstSeason(by)
	}
	return told
}

// asLong reports whether two releases may have the same season whole, whichever
// way they number it.
func (s span) asLong(o span) bool {
	return s.last-s.first == o.last-o.first && (s.first == o.first || s.first > o.last || o.first > s.last)
}

// guessedSeason is the guess that a video and a file go together by, nil when
// their names say the same of them.
func guessedSeason(v, f *file) *seasonGuess {
	switch {
	case v.show == f.show:
		return nil
	case v.guess != nil:
		return v.guess
	}
	return f.guess
}

// notSo takes back a guess that the audio told to be wrong.
func (g *seasonGuess) notSo(files []*file) {
	for _, f := range files {
		if f.guess == g {
			f.key.season, f.guess, f.isnt = 0, nil, g.season
		}
	}
}

// SeasonsBy is n with the seasons of the files that state none, where from, the
// files of another source, tells them. told is false when it adds nothing.
func (n Names) SeasonsBy(from Names) (_ Names, told bool) {
	n, from = slices.Clone(n), slices.Clone(from)
	told = tellSeasons(n.files(), from.files())
	return n, told
}

func (n Names) files() []*file {
	out := make([]*file, len(n))
	for i := range n {
		out[i] = &n[i]
	}
	return out
}
