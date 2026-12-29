package mux

import (
	"slices"
	"strconv"
	"strings"
)

// Releases number the seasons of an anime in three ways: each from 1 on, going
// on from the season before (the second begins with 13), or going on without
// telling the season, or as if all were the first. numbering is what it takes to
// match the videos with the files of a role, whichever way each of them does it.
type numbering struct{ videos, files count }

// count is how one side numbers its episodes.
type count struct {
	spans
	shift map[int]int // what to add to the numbers of a season for them to go on from the one before
}

// spans has the first and the last regular episode of each season, 0 being the
// files that state none. Episode 0 is of no use here: it may be in any of them.
type spans map[int]span

type span struct{ first, last int }

// telling are the files that say how a release numbers its seasons: openings and
// specials may state one where the episodes don't.
func telling(files []*file) []*file {
	regular := slices.DeleteFunc(slices.Clone(files), func(f *file) bool { return f.key.kind != "" || f.key.ep == "" })
	if len(regular) == 0 {
		return files
	}
	return regular
}

// markFirstSeason gives season 1 to the files that state none, when the
// others next to them are all from season 2 on: releases rarely number the
// first season.
func markFirstSeason(files []*file) {
	lowest, unstated := 0, false
	for _, f := range telling(files) {
		switch s := f.key.season; {
		case f.isnt > 0: // it may be of any other
		case s == 0:
			unstated = true
		case lowest == 0 || s < lowest:
			lowest = s
		}
	}
	if !unstated || lowest < 2 {
		return
	}
	for _, f := range files {
		if f.key.season == 0 && f.isnt == 0 {
			f.key.season = 1
		}
	}
}

// seasons counts the distinct seasons files state.
func seasons(files []*file) int { return spansOf(files).stated() }

func spansOf(files []*file) spans {
	out := make(spans)
	for _, f := range telling(files) {
		sp := out[f.key.season]
		if n := whole(f.key.ep); n > 0 && f.key.kind == "" {
			if sp.first == 0 || n < sp.first {
				sp.first = n
			}
			sp.last = max(sp.last, n)
		}
		out[f.key.season] = sp
	}
	return out
}

func (s spans) stated() int {
	n := len(s)
	if _, ok := s[0]; ok {
		n--
	}
	return n
}

func (s spans) order() []int {
	var in []int
	for season := range s {
		in = append(in, season)
	}
	slices.Sort(in)
	return in
}

// countOn reports whether each season goes on from the ones before it, so that
// the number of an episode is enough to tell it.
func (c count) countOn() bool {
	last := 0
	for _, season := range c.order() {
		sp, by := c.spans[season], c.shift[season]
		if sp.first == 0 {
			continue
		}
		if sp.first+by <= last {
			return false
		}
		last = sp.last + by
	}
	return true
}

func compareNumbers(videos, files []*file) numbering {
	v, f := count{spansOf(videos), make(map[int]int)}, count{spansOf(files), make(map[int]int)}
	for season := range f.spans {
		if season < 2 {
			continue
		}
		f.shift[season] = startOf(season, v.spans, f.spans)
		v.shift[season] = startOf(season, f.spans, v.spans)
	}
	f.joinTo(v)
	v.joinTo(f)
	return numbering{v, f}
}

// joinTo makes the seasons of c, which begin again with 1, go on from one
// another when o has as many episodes in one go.
func (c count) joinTo(o count) {
	in := c.order()
	if len(o.spans) != 1 || len(in) < 2 || in[len(in)-1] != len(in) || c.countOn() {
		return
	}
	total := 0
	for _, season := range in {
		if c.spans[season].first != 1 {
			return
		}
		total += c.spans[season].last
	}
	// It may have only one of the seasons. In very short ones, that the totals
	// agree may be by chance.
	if total != o.spans[0].last+o.spans[1].last || total < 10 {
		return
	}
	before := 0
	for _, season := range in {
		c.shift[season] = before
		before += c.spans[season].last
	}
}

// last is the last episode of a season. The first one often isn't stated.
func (s spans) last(season int) int {
	if _, ok := s[season]; !ok && season == 1 {
		return s[0].last
	}
	return s[season].last
}

// startOf is how many episodes came before a season for on, which goes on
// counting where from begins again; 0 if they don't differ so, or nothing says
// how many they were.
func startOf(season int, on, from spans) int {
	a, b := on[season], from[season]
	if a.first == 0 || b.first == 0 || b.first >= a.first {
		return 0
	}
	if on.last(season-1) == a.first-1 {
		return a.first - 1
	}
	before := 0
	for s := 1; s < season; s++ {
		if from.last(s) == 0 {
			before = 0
			break
		}
		before += from.last(s)
	}
	switch {
	case before > 0 && before < a.first:
		return before
	case b.first == 1 && a.last-a.first == b.last-b.first: // as long, and all of it
		return a.first - 1
	}
	return 0
}

// ep is the number of f counted from the first season, if that is needed to
// find its episode on the other side.
func (c count) ep(f *file) string {
	by := c.shift[f.key.season]
	if by == 0 || f.key.kind != "" || whole(f.key.ep) == 0 {
		return f.key.ep
	}
	_, half, ok := strings.Cut(f.key.ep, ".")
	if ok {
		half = "." + half
	}
	return strconv.Itoa(whole(f.key.ep)+by) + half
}

// sameSeason reports whether the video v and f, a file of the role, can be of
// one season. When one of them states none, or has all as the first, they can as
// long as the other side only has one season to choose from, or seasons that go
// on counting from one another.
func (n numbering) sameSeason(v, f *file) bool {
	switch a, b := v.key.season, f.key.season; {
	case a == b:
		return true
	case a == 0:
		// Next to files that state none either, those of a later season are of another.
		_, unstated := n.files.spans[0]
		return n.files.stated() <= 1 && !(unstated && b > 1) || n.files.countOn()
	case b == 0 && a > 1 && len(n.files.spans) > 1 && n.files.countOn():
		return false // those that state none are the season before
	case b == 0:
		return n.videos.stated() <= 1 || n.videos.countOn()
	case v.key.kind != "" || f.key.kind != "": // each season has its own openings
		return false
	case a == 1 && len(n.videos.spans) == 1:
		return len(n.files.spans) > 1 && n.files.countOn()
	case b == 1 && len(n.files.spans) == 1:
		return len(n.videos.spans) > 1 && n.videos.countOn()
	}
	return false
}

// whole is the number of a regular episode, without the half of one in between.
func whole(ep string) int {
	num, _, _ := strings.Cut(ep, ".")
	n, _ := strconv.Atoi(num)
	return n
}
