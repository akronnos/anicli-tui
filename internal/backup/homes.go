package backup

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// An upload makes a new container when none goes by its name, even if the backup
// has the anime in one that is called something else, such as "TNK.tar.enc".

// HomesAmong tells which containers have the anime of an upload, as
// archive.FindHomes asks for it. known and entries are asked when that is first
// needed, and only once.
func HomesAmong(known func() []Container, entries func() []catalog.Entry) archive.HomesOf {
	sorted := sync.OnceValue(func() *homes { return sortHomes(known(), entries) })
	return func(name string, files []string) []string { return sorted().of(name, files) }
}

// homes is the backup sorted by which anime each container has.
type homes struct {
	entries []catalog.Entry
	by      map[string]catalog.Entry
	cs      []Container
	anime   [][]string // of each of cs
}

func sortHomes(cs []Container, entries func() []catalog.Entry) *homes {
	h := &homes{cs: slices.DeleteFunc(slices.Clone(cs), func(c Container) bool { return len(c.Files) == 0 })}
	if len(h.cs) == 0 {
		return h
	}
	h.entries = withoutSeasons(entries())
	h.by = byName(h.entries)
	for _, c := range h.cs {
		h.anime = append(h.anime, h.animeOf(c))
	}
	return h
}

// withoutSeasons leaves out those of the World Cloud, which has a folder for each
// season: it would be an anime of its own.
func withoutSeasons(entries []catalog.Entry) []catalog.Entry {
	return slices.DeleteFunc(slices.Clone(entries), func(e catalog.Entry) bool { return paths.IsWorldsubTarget(e.Folder()) })
}

// reListed matches the number that the World Cloud gives the folders of one
// anime: "2. Sousou no Frieren 2nd Season".
var reListed = regexp.MustCompile(`^\d{1,2}\. ?`)

// reNoName matches what names of folders come to that say nothing of the anime.
var reNoName = regexp.MustCompile(`^(?:season|temporada|part|parte|cour|disc|disco|vol|volume|s|filmes?|movies?|ovas?|bd|dvd|tv|web)?\d*$`)

// animeOf are the anime that c has episodes or films of. What can't be told is "".
func (h *homes) animeOf(c Container) (out []string) {
	for _, g := range sortOut(c, h.by, h.entries) {
		if len(g.Episodes) == 0 {
			continue
		}
		e, name := g.Entry, reListed.ReplaceAllString(g.Anime, "")
		if e.Folder() == "" && name != g.Anime {
			e, _ = catalog.MatchVideos(name, nil, h.entries)
		}
		key := strings.ToLower(e.Folder())
		if key == "" { // not in the catalog
			if key = catalog.Normalize(name); catalog.IsShared(name) || reNoName.MatchString(key) {
				key = ""
			}
		}
		if !slices.Contains(out, key) {
			out = append(out, key)
		}
	}
	return out
}

// of are the containers that have the anime of files, which would go to a new one
// called name. First come those with the same season or film, and then those with
// nothing else. An upload of several anime belongs to none.
func (h *homes) of(name string, files []string) []string {
	const anew = "\x00new"
	comes := Container{Target: anew, Name: name, Read: true}
	for _, f := range files {
		if transfer.IsVideoFile(f) {
			comes.Files = append(comes.Files, File{Path: f})
		}
	}
	if len(h.cs) == 0 || len(comes.Files) == 0 {
		return nil
	}
	anime := h.animeOf(comes)
	if len(anime) != 1 || anime[0] == "" {
		return nil
	}
	type home struct {
		Container
		others int
		same   bool // the season
	}
	var found []*home
	cs := []Container{comes}
	for i, c := range h.cs {
		if slices.Contains(h.anime[i], anime[0]) {
			found = append(found, &home{Container: c, others: len(h.anime[i]) - 1})
			cs = append(cs, c)
		}
	}
	if len(found) > 1 {
		for _, g := range Identify(context.Background(), cs, h.entries, true).Groups {
			if len(g.Episodes) == 0 || !slices.Contains(g.Containers, anew) {
				continue
			}
			for _, f := range found {
				f.same = f.same || slices.Contains(g.Containers, f.Target)
			}
		}
	}
	not := func(b bool) int {
		if b {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(found, func(a, b *home) int {
		return cmp.Or(not(a.same)-not(b.same), cmp.Compare(a.others, b.others), cmp.Compare(len(b.Files), len(a.Files)), cmp.Compare(a.Target, b.Target))
	})
	out := make([]string, len(found))
	for i, f := range found {
		out[i] = f.Target
	}
	return out
}
