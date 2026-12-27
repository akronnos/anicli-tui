package releases

import (
	"context"
	"slices"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/seadex"
)

// What SeaDex gets for a season that the backup has is told once, if it is
// clearly better than what is there (upgrades.go). What was there when the
// season was first looked at isn't news, nor what the user was shown.

const (
	// BetterEvery is how often it is worth looking. SeaDex itself is asked
	// less often (seaDexLasts): for the backup of a whole life, a couple of
	// releases a year are news.
	BetterEvery = checkEvery
	// BetterAgain is when to look again after it failed.
	BetterAgain = retryAfter
)

// offering is what SeaDex has for a season, good or not.
type offering struct {
	mal    int64
	keys   []string // of the releases that anyone can have
	unsure bool     // some may be better, which only a file of the backup can tell
}

// openKeys names the releases of e that anyone can have.
func openKeys(e seadex.Entry) (out []string) {
	for _, r := range e.Releases {
		if key := torrentID(r.Target()); key != "" {
			out = append(out, key)
		}
	}
	return out
}

// know records that releases of a season aren't news, and that it was looked
// at, which counts without any too.
func (l *stored) know(id int64, keys ...string) {
	if l.Better == nil {
		l.Better = make(map[int64][]string)
	}
	l.Better[id] = append(l.Better[id], keys...)
}

// MarkNew marks in u the releases that are news, and puts the seasons that
// have one first. What is waited for is left to the search for that, and what
// the user doesn't want to wait for isn't told of either.
func (s *Store) MarkNew(u *Upgrades) error {
	_, err := s.sift(u)
	return err
}

// sift is MarkNew. open are the seasons with a new release whose verdict takes
// a look into the backup.
func (s *Store) sift(u *Upgrades) (open map[int64]bool, err error) {
	better := make(map[int64]*Upgrade, len(u.List))
	for i := range u.List {
		better[u.List[i].Group.MALID] = &u.List[i]
	}
	open = make(map[int64]bool)
	err = s.update(func(l *stored) error {
		quiet := make(map[int64]bool)
		for _, w := range l.Waits {
			quiet[w.Anime.MAL] = w.State != Got
		}
		for _, o := range u.all {
			known, looked := l.Better[o.mal]
			if !looked {
				l.know(o.mal, o.keys...)
				known = l.Better[o.mal]
			}
			offers := make(map[string]*Better)
			if up := better[o.mal]; up != nil {
				for i := range up.To {
					b := &up.To[i]
					b.New = false
					offers[torrentID(b.Target)] = b
				}
			}
			for _, key := range o.keys {
				switch b := offers[key]; {
				case slices.Contains(known, key):
				case b != nil:
					b.New = !quiet[o.mal]
				case o.unsure:
					open[o.mal] = open[o.mal] || !quiet[o.mal]
				default: // it won't become news when the backup changes
					l.know(o.mal, key)
				}
			}
		}
		return nil
	})
	u.PutFirst(func(b Better) bool { return b.New })
	return open, err
}

// PutFirst puts the releases that some says yes to before the others, and the
// seasons that have one before the others.
func (u *Upgrades) PutFirst(some func(Better) bool) {
	first := func(a, b bool) int {
		switch {
		case a == b:
			return 0
		case a:
			return -1
		}
		return 1
	}
	for _, up := range u.List {
		slices.SortStableFunc(up.To, func(a, b Better) int { return first(some(a), some(b)) })
	}
	slices.SortStableFunc(u.List, func(a, b Upgrade) int {
		return first(slices.ContainsFunc(a.To, some), slices.ContainsFunc(b.To, some))
	})
}

// New reports whether one of the better releases is news.
func (u Upgrade) New() bool {
	return slices.ContainsFunc(u.To, func(b Better) bool { return b.New })
}

// News are the seasons that have a better release that is news. MarkNew tells
// which.
func (u *Upgrades) News() []Upgrade {
	return slices.DeleteFunc(slices.Clone(u.List), func(up Upgrade) bool { return !up.New() })
}

// SawBetter records that the user was shown what u lists.
func (s *Store) SawBetter(u *Upgrades) error {
	return s.update(func(l *stored) error {
		for _, up := range u.List {
			for _, b := range up.To {
				l.know(up.Group.MALID, torrentID(b.Target))
			}
		}
		return nil
	})
}

// CheckBetter looks whether SeaDex has something new for the backup. found is
// as FindUpgrades gives it, marked, and news are those that nobody told of
// yet. A file of the backup is only read when a new release depends on it, and
// not without the containers' password. With an error, what is known is still
// told.
func (s *Store) CheckBetter(ctx context.Context, r *backup.Report, opts LookOptions) (found *Upgrades, news []Upgrade, err error) {
	upgradesMu.Lock()
	had := loadNumbered()
	upgradesMu.Unlock()
	found, err = FindUpgrades(ctx, r, false)
	if found == nil {
		return nil, nil, err
	}
	open, failed := s.sift(found)
	if failed != nil {
		return found, nil, failed
	}
	if len(open) > 0 && opts.Password != "" {
		opts.only = open
		// What can't be read goes by its name, and is tried again next time.
		found, _ = LookInside(ctx, r, found, opts)
		if err := s.MarkNew(found); err != nil {
			return found, nil, err
		}
	}
	news = slices.DeleteFunc(found.News(), func(up Upgrade) bool {
		before := openKeys(had[up.Group.MALID].SeaDex)
		return !slices.ContainsFunc(up.To, func(b Better) bool { return b.New && !slices.Contains(before, torrentID(b.Target)) })
	})
	return found, news, err
}
