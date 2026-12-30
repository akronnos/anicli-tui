package compare

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/releases"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seasons"
)

// SeaDex is what SeaDex recommends for the seasons that are compared. A search by
// name misses some of it: the best release of a season may go by another title.
// Without any, it is nil.
type SeaDex struct {
	found []Found  // in the order in which they go
	Notes []string // what needs an account
	marks []mark
}

// mark tells a release by its files, wherever they are.
type mark struct {
	says  seadex.Says
	files map[string]int64 // sizes, by name
}

// mostSeasons are asked about at once: a folder may have the whole of a long
// franchise, and a list of all that is for none of them.
const mostSeasons = 8

// AskSeaDex finds which seasons sources are of, by the names of their files, and
// asks SeaDex about them.
func AskSeaDex(ctx context.Context, sources []Source, entries []catalog.Entry) (*SeaDex, error) {
	var ids []int64
	names := make(map[int64]string)
	add := func(id int64, name string) {
		if names[id] == "" && len(ids) < mostSeasons {
			ids = append(ids, id)
			names[id] = name
		}
	}
	groups := slices.DeleteFunc(backup.Identify(ctx, containersOf(sources), entries, false).Groups, func(g *backup.Group) bool { return g.MALID <= 0 || len(g.Episodes) == 0 })
	shared := namesakes(ctx, groups)
	for _, g := range groups {
		for _, a := range shared[g] {
			add(a.MALID, fmt.Sprintf("%s (%d)", a.Title, a.Year))
		}
		if len(shared[g]) == 0 {
			add(g.MALID, g.Name())
		}
	}
	if len(ids) == 0 || ctx.Err() != nil {
		return nil, ctx.Err()
	}
	picks, err := releases.Picks(ctx, ids)
	out := &SeaDex{}
	for _, id := range ids {
		var closed []string
		open := false // the best, or one of them
		for _, b := range picks[id] {
			m := mark{b.Says, make(map[string]int64)}
			for _, f := range b.Files {
				m.files[strings.ToLower(path.Base(f.Name))] = f.Size
			}
			out.marks = append(out.marks, m)
			if b.Target == "" {
				if b.Best {
					closed = append(closed, b.Label())
				}
				continue
			}
			open = open || b.Best
			says := b.Says
			f := Found{Target: b.Target, Title: b.Name(names[id]), Site: "Nyaa", Size: b.Total, Seeders: Unknown, SeaDex: true, Says: &says, hash: b.Hash}
			if len(ids) > 1 {
				f.For = names[id]
			}
			if at := slices.IndexFunc(out.found, func(o Found) bool { return o.same(f) }); at >= 0 {
				out.found[at].For += " + " + names[id]
				continue
			}
			out.found = append(out.found, f)
		}
		if !open && len(closed) > 0 {
			out.Notes = append(out.Notes, i18n.F("What SeaDex has as the best for %s needs an account: %s", names[id], strings.Join(closed, ", ")))
		}
	}
	return out, err
}

// namesakes are, for the groups whose name is that of several seasons, all that
// they may be, the first season first: "K-ON!" and "K-ON!!" are the same in the
// name of a folder, and the catalog has the number of only one of them, which may
// be the second. A year or a season in the folder's name tells.
func namesakes(ctx context.Context, groups []*backup.Group) map[*backup.Group][]seasons.Anime {
	var ids []int64
	for _, g := range groups {
		ids = append(ids, g.MALID)
	}
	kin, _ := seasons.Families(ctx, ids) // without AniList, it is what the catalog says
	out := make(map[*backup.Group][]seasons.Anime)
	for _, g := range groups {
		family := kin[g.MALID].Members
		if len(family) == 0 || !family[0].Series() {
			continue
		}
		name := catalog.Normalize(family[0].Title)
		same := slices.DeleteFunc(slices.Clone(family), func(a seasons.Anime) bool {
			return !a.Series() || a.MALID <= 0 || a.Year == 0 || catalog.Normalize(a.Title) != name
		})
		if len(same) < 2 {
			continue
		}
		slices.SortStableFunc(same, func(a, b seasons.Anime) int {
			switch {
			case a.Before(b):
				return -1
			case b.Before(a):
				return 1
			}
			return 0
		})
		_, year := seasons.Title(g.Folder)
		if at := slices.IndexFunc(same, func(a seasons.Anime) bool { return a.Year == year }); at >= 0 {
			same = same[at : at+1]
		} else if n := seasons.Stated(g.Folder); n > 0 && n <= len(same) {
			same = same[n-1 : n]
		}
		out[g] = same
	}
	return out
}

// containersOf gives the files of sources as those of containers, which is what
// seasons are recognised in.
func containersOf(sources []Source) (out []backup.Container) {
	for _, s := range sources {
		c := backup.Container{Target: s.ID(), Name: s.Label, Read: true}
		for _, it := range s.Files {
			p := it.Name
			if path.Base(strings.ReplaceAll(s.From()[0], "\\", "/")) != it.Name { // else the folder it is in may be of anything
				p = placeOf(it)
			}
			c.Files = append(c.Files, backup.File{Path: p, Size: it.Size})
		}
		if len(c.Files) > 0 {
			out = append(out, c)
		}
	}
	return out
}

// placeOf is the path of a file without the folders that say nothing of the
// anime, such as those above a folder on the disk.
func placeOf(it player.Item) string {
	p := strings.Trim(strings.ReplaceAll(it.Path, "\\", "/"), "/")
	if it.Source != player.SourceLocal && it.Source != player.SourceRclone {
		return p
	}
	if it.Source == player.SourceRclone {
		_, p, _ = strings.Cut(p, ":")
	}
	dirs := strings.Split(strings.Trim(strings.TrimSuffix(p, it.Rel), "/"), "/")
	from := len(dirs) - 1
	for from > 0 && isSeason(dirs[from]) {
		from--
	}
	return path.Join(append(dirs[from:], it.Rel)...)
}

// same reports whether two are one torrent.
func (f Found) same(o Found) bool {
	return f.Target == o.Target || f.hash != "" && f.hash == o.hash
}

// First puts what SeaDex recommends before the rest of what a search found.
func (s *SeaDex) First(found []Found) []Found {
	if s == nil {
		return found
	}
	var out []Found
	for _, p := range s.found {
		if at := slices.IndexFunc(found, p.same); at >= 0 {
			f := found[at]
			f.SeaDex, f.Says, f.For, f.elsewhere = true, p.Says, p.For, false
			p = f
		}
		out = append(out, p)
	}
	for _, f := range found {
		if !slices.ContainsFunc(s.found, f.same) {
			out = append(out, f)
		}
	}
	return out
}

// LookUp reads the pages of the releases that a search didn't find, for their
// titles and seeders. Without an answer, the title is made of what SeaDex tells.
func (s *SeaDex) LookUp(ctx context.Context, found []Found, opts SearchOptions) {
	if s == nil {
		return
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 2)
	for i := range s.found {
		f := &s.found[i]
		if slices.ContainsFunc(found, f.same) {
			continue
		}
		source, _, _ := paths.TargetSourceOnly(f.Target)
		source = strings.TrimPrefix(source, "nyaa:")
		if !strings.Contains(source, "/view/") {
			continue
		}
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			// By the number, which is the same on a mirror.
			id := path.Base(source)
			if _, err := strconv.Atoi(id); err != nil {
				return
			}
			it, err := nyaa.Page(ctx, id, nyaa.MetaOptions{BaseURL: opts.NyaaBaseURL, HTTPClient: opts.HTTPClient})
			if err != nil {
				return
			}
			f.Title, f.Seeders, f.Date, f.Size = it.Title, it.Seeders, it.Date, cmp.Or(it.SizeBytes, f.Size)
			f.hash = cmp.Or(f.hash, it.InfoHash)
		})
	}
	wg.Wait()
}

// Mark notes on sources, which were read, what SeaDex says of the release that
// their episodes are of.
func (s *SeaDex) Mark(sources ...*Source) {
	if s == nil {
		return
	}
	for _, src := range sources {
		src.Says = nil
		if !src.OK() {
			continue
		}
		clips := src.parsed().clips
		most := 0
		eps := regular(clips)
		if len(eps) == 0 { // films
			for i := range clips {
				eps = append(eps, i)
			}
		}
		for _, m := range s.marks {
			n := 0
			for _, i := range eps {
				if size, ok := m.files[strings.ToLower(src.Files[i].Name)]; ok && size == src.Files[i].Size {
					n++
				}
			}
			if n > most {
				most, src.Says = n, &m.says
			}
		}
		if 2*most < len(eps) {
			src.Says = nil
		}
	}
}

// preferred is where the picture of a source goes among others by what SeaDex
// says: its best, then what it has for when that won't do, then the rest, which
// the score tells apart. What has flaws isn't put before others.
func (s Source) preferred() int {
	switch {
	case s.Says == nil || s.Says.Flawed():
		return 2
	case !s.Says.Best:
		return 1
	}
	return 0
}
