package watch

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
)

// What the user says of episodes, over what the players showed: that they
// were watched, maybe somewhere else, or that they weren't.

// Of tells which episodes items are, with what is known of each.
func (s *Store) Of(items ...player.Item) []Episode {
	s.reload()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Episode, len(items))
	for i, it := range items {
		e := s.identify(it)
		if known := s.eps[e.key()]; known != nil {
			here := e
			e = *known
			e.Target, e.Dir, e.Size = here.Target, here.Dir, cmp.Or(here.Size, e.Size)
		}
		out[i] = e
	}
	return out
}

// lookEvery is how often Watched sees whether another process wrote.
const lookEvery = 2 * time.Second

// Watched reports whether it, a file on a list, was watched. Every row that
// is drawn asks.
func (s *Store) Watched(it player.Item) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	now := s.now()
	due := now.Sub(s.looked) >= lookEvery
	if due {
		s.looked = now
	}
	s.mu.Unlock()
	if due {
		s.reload()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	anime, rel := s.place(it)
	e := s.eps[Episode{Anime: anime, Rel: rel}.key()]
	return e != nil && e.Watched
}

// Mark has eps taken as watched. "Continue watching" goes on from the furthest of
// them, unless a later one was already played.
func (s *Store) Mark(eps ...Episode) {
	s.reload()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for _, of := range byAnime(eps) {
		slices.SortFunc(of, func(a, b Episode) int { return further(b, a) }) // the furthest first
		known := s.told(of[0].Anime)
		last := newest(known)
		for _, e := range of {
			cur := s.eps[e.key()]
			if cur == nil {
				cur = &Episode{Anime: e.Anime, Rel: e.Rel, Season: e.Season, Number: e.Number, Kind: e.Kind}
				s.eps[cur.key()] = cur
			} else if cur.Watched {
				continue
			}
			if last == nil || further(*cur, *last) >= 0 {
				last, cur.At = cur, now
			} else if cur.At.IsZero() { // as if it was played right before the one that follows it
				next := last
				for _, o := range known {
					if further(*o, *cur) > 0 && further(*o, *next) < 0 {
						next = o
					}
				}
				cur.At = next.At.Add(-time.Millisecond)
			}
			known = append(known, cur)
			cur.Target, cur.Dir, cur.Size = e.Target, e.Dir, cmp.Or(e.Size, cur.Size)
			cur.Watched, cur.WatchedAt = true, past(now, cur.UnwatchedAt)
		}
	}
	s.dirty = true
	s.flushSoon(0)
}

// Unmark has eps taken as not watched. Those that were marked by hand are as
// they were before; those that were played to the end begin again. If
// "Continue watching" went on from one of them, it goes back to the first.
func (s *Store) Unmark(eps ...Episode) {
	s.reload()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for _, of := range byAnime(eps) {
		slices.SortFunc(of, further)
		last := newest(s.told(of[0].Anime))
		if last == nil {
			continue
		}
		at := last.At
		var first *Episode
		played, back := false, false
		for _, e := range of {
			cur := s.eps[e.key()]
			if cur == nil || !cur.Watched {
				continue
			}
			if first == nil {
				first = cur
				if last.next() && further(*cur, *last) < 0 { // what comes next is now this one
					played, back = true, true
					last.At, last.UnwatchedAt = time.Time{}, past(now, last.UnwatchedAt)
				}
			}
			played, back = played || cur.Seen > 0, back || cur == last
			cur.Watched, cur.UnwatchedAt, cur.MAL = false, past(now, cur.WatchedAt), ""
			if cur.Duration > 0 && cur.Position >= cur.Duration {
				cur.Position = 0
			}
			if !cur.begun() {
				cur.At = time.Time{} // nothing to tell of it
			}
		}
		if played && back {
			first.At = at
		}
	}
	s.dirty = true
	s.flushSoon(0)
}

// Back is the last episode of c that was watched: the one that wasn't, if
// "Continue watching" has to go back. There is none while one is in the middle.
func (s *Store) Back(c Continue) (Episode, bool) {
	switch {
	case c.Last.Watched:
		return c.Last, true
	case c.InTheMiddle():
		return Episode{}, false
	}
	var out Episode
	found := false
	for _, e := range s.Episodes() {
		if e.Watched && strings.EqualFold(e.Anime, c.Anime) && further(e, c.Last) < 0 && (!found || further(e, out) > 0) {
			out, found = e, true
		}
	}
	return out, found
}

// InTheMiddle reports whether what comes next is the rest of Last.
func (c Continue) InTheMiddle() bool { return c.Last.begun() }

// begun reports whether e was left in the middle.
func (e Episode) begun() bool {
	return !e.Watched && (e.Position > 0 || e.Seen > 0 && e.At.After(e.UnwatchedAt))
}

// next reports whether e is only what comes next: nothing of it was seen.
func (e Episode) next() bool { return !e.Watched && !e.begun() }

// told are the episodes of anime that there is something to tell of. Called
// with s.mu held.
func (s *Store) told(anime string) []*Episode {
	var out []*Episode
	for _, e := range s.eps {
		if !e.At.IsZero() && strings.EqualFold(e.Anime, anime) {
			out = append(out, e)
		}
	}
	return out
}

// newest is the one of eps that was played last, nil when there is none.
func newest(eps []*Episode) *Episode {
	var last *Episode
	for _, e := range eps {
		if last == nil || newestFirst(*e, *last) < 0 {
			last = e
		}
	}
	return last
}

// further compares how far into the anime two episodes of it are: by their
// season and number. Movies, OVAs and files without a number tell nothing,
// so those with one are further.
func further(a, b Episode) int {
	an, aok := a.Num()
	bn, bok := b.Num()
	switch {
	case aok && !bok:
		return 1
	case bok && !aok:
		return -1
	case !aok:
		return paths.NaturalCompare(a.Rel, b.Rel)
	}
	return cmp.Or(cmp.Compare(max(1, a.Season), max(1, b.Season)), cmp.Compare(an, bn), paths.NaturalCompare(a.Rel, b.Rel))
}

// byAnime splits eps by anime, in the order they come.
func byAnime(eps []Episode) [][]Episode {
	var out [][]Episode
	at := make(map[string]int)
	for _, e := range eps {
		k := strings.ToLower(e.Anime)
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k], out = i, append(out, nil)
		}
		out[i] = append(out[i], e)
	}
	return out
}

// past is now, or right after t when that is later: another device's clock
// may be ahead, and what is said last is what counts.
func past(now, t time.Time) time.Time {
	if now.After(t) {
		return now
	}
	return t.Add(time.Millisecond)
}
