package backup

import (
	"cmp"
	"context"
	"path"
	"slices"
	"strconv"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/transfer"
)

// OlderAmong is Older as a merge asks for it.
func OlderAmong(entries []catalog.Entry) func(ctx context.Context, idx *archive.ArchiveIndex, made []string) (old [][]crypto.TarEntryMeta, warning string) {
	return func(ctx context.Context, idx *archive.ArchiveIndex, made []string) ([][]crypto.TarEntryMeta, string) {
		return Older(ctx, idx, made, entries)
	}
}

// Older finds what the container of idx has of the episodes and films made,
// which are paths that are about to be added to it: for each of them, the files
// that are another version of the same. What isn't sure to be the same is left
// out, and so are openings, specials and such. warning says why some of it may
// not have been recognised.
func Older(ctx context.Context, idx *archive.ArchiveIndex, made []string, entries []catalog.Entry) (old [][]crypto.TarEntryMeta, warning string) {
	const anew = "\x00made"
	old = make([][]crypto.TarEntryMeta, len(made))
	there, coming := make(map[string]crypto.TarEntryMeta), make(map[string][]int)
	has := Container{Target: idx.Target, Name: idx.Name, Read: true}
	for _, e := range idx.Entries {
		if !e.IsDir && transfer.IsVideoFile(e.Path) {
			there[e.Path] = e
			has.Files = append(has.Files, File{Path: e.Path, Size: e.Size})
		}
	}
	comes := Container{Target: anew, Name: idx.Name, Read: true}
	for i, p := range made {
		if coming[p] == nil {
			comes.Files = append(comes.Files, File{Path: p})
		}
		coming[p] = append(coming[p], i)
	}
	if len(has.Files) == 0 || len(comes.Files) == 0 {
		return old, ""
	}
	inv := Identify(ctx, []Container{has, comes}, entries, false)
	for _, g := range inv.Groups {
		var a, b *Share
		for _, s := range g.Shares {
			if s.Container == anew {
				a = s
			} else {
				b = s
			}
		}
		if a == nil || b == nil {
			continue
		}
		for n, of := range sameEpisodes(a.files, b.files, g.Want) {
			for _, i := range coming[a.files[n].Path] {
				for _, m := range of {
					old[i] = append(old[i], there[b.files[m].Path])
				}
			}
		}
	}
	return old, inv.Warning
}

// sameEpisodes tells which of the files b, by their place, are the same episode
// as each of a. Both are of one season or film, which has want episodes, 0 if
// that isn't known.
func sameEpisodes(a, b []File, want int) [][]int {
	out := make([][]int, len(a))
	if want == 1 && len(a) == 1 && len(b) == 1 { // the film, whatever each calls it
		out[0] = []int{0}
		return out
	}
	x, y := numberOfEach(a), numberOfEach(b)
	if on, from := numberedOn(x, want), numberedOn(y, want); on != from {
		// One goes on from the season before. The other does too, or begins again.
		other, by := y, on
		if on == 0 {
			other, by = x, from
		}
		switch again, goesOn := counts(other, by, want); {
		case again == goesOn: // a lone 13 of 24 may be of either kind
			return out
		case again:
			x, y = less(x, on), less(y, from)
		}
	}
	// Shorts that begin again with 1 may be among the episodes: "Show - Kitchen
	// Talk - 01". They are called something else, but so may be the episodes of
	// another release.
	mine, theirs := titlesOf(a), titlesOf(b)
	main, other := mostOf(mine), mostOf(theirs)
	for i := range x {
		if !reNumbered.MatchString(x[i]) {
			for j := range y {
				if sameName(x[i], y[j]) {
					out[i] = append(out[i], j)
				}
			}
			continue
		}
		called := mine[i]
		if called == main && !slices.Contains(theirs, called) {
			called = other
		}
		for j := range y {
			if x[i] == y[j] && theirs[j] == called {
				out[i] = append(out[i], j)
			}
		}
	}
	return out
}

func titlesOf(files []File) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = catalog.Normalize(titleOf(path.Base(f.Path)))
	}
	return out
}

// mostOf is the string that most of in are.
func mostOf(in []string) (most string) {
	n := make(map[string]int)
	for _, s := range in {
		if n[s]++; n[s] > n[most] {
			most = s
		}
	}
	return most
}

func sameName(a, b string) bool {
	return cmp.Or(catalog.Normalize(a), a) == cmp.Or(catalog.Normalize(b), b)
}

// numberedOn is how many episodes came before those of a season that goes on
// from the one before, such as 12 for 13 to 24. Only a whole season tells: a
// single episode 13 may be of a longer one.
func numberedOn(nums []string, want int) int {
	first, last := 0, 0
	for _, s := range nums {
		n, err := strconv.Atoi(s)
		if err != nil {
			return 0
		}
		if first == 0 || n < first {
			first = n
		}
		last = max(last, n)
	}
	if want == 0 || first < 2 || last-first+1 != want || len(unique(nums)) != want {
		return 0
	}
	return first - 1
}

// counts tells how nums number a season of want episodes, when another release
// also counts the on episodes before it: again from 1, or going on too.
func counts(nums []string, on, want int) (again, goesOn bool) {
	for _, s := range nums {
		n, err := strconv.Atoi(s)
		if err != nil {
			return false, false
		}
		again = again || n <= on
		goesOn = goesOn || n > want
	}
	return again, goesOn
}

func less(nums []string, by int) []string {
	if by == 0 {
		return nums
	}
	out := make([]string, len(nums))
	for i, s := range nums {
		n, _ := strconv.Atoi(s)
		out[i] = strconv.Itoa(n - by)
	}
	return out
}
