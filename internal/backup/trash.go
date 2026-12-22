package backup

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
)

// TrashFates is what becomes of what the containers of a trash have once it
// is emptied.
type TrashFates struct {
	Fates []Fate   // of each one; see Fate.Pending
	Doubt []string // containers of the backup that couldn't be counted on; see Fates
	Read  int      // how many were read, or couldn't be
	Slow  string   // which one is taking long, and why
}

// Pending reports whether the container is still to be read.
func (f Fate) Pending() bool { return !f.Changed && !f.Container.Read && f.Container.Err == "" }

const parallelTrash = 4

// trashRead keeps what was read of a trash while the program runs, for when
// it is looked at again.
var trashRead sync.Map // signature -> []File

// Emptied reads the containers es of a trash and compares them with cs, those
// of the backup. None of the trash counts on another. sofar is told how it
// goes, one call at a time, going by the seasons already known; the end also
// asks AniList for the others. It is of no use once ctx is cancelled.
func Emptied(ctx context.Context, cs []Container, t archive.Trash, es []archive.RemoteEntry, entries []catalog.Entry, look Look, opts Options, sofar func(TrashFates)) (out TrashFates) {
	gone, loose := make([]archive.RemoteEntry, len(es)), make([]Container, len(es))
	order := make([]int, len(es))
	for i, e := range es {
		order[i], gone[i] = i, e
		gone[i].RemotePath = fmt.Sprintf("lixeira %d: %s", i, e.RemotePath) // the backup, or the trash, may have another at the same place
		loose[i] = Loose(gone[i], nil)
		loose[i].Read = false
	}
	// The slow ones are big: they would hold the others up.
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(es[a].Size, es[b].Size) })
	todo := make(chan int, len(es))
	for _, i := range order {
		todo <- i
	}
	close(todo)

	type step struct {
		i     int
		found int // files so far, of one that takes long; the rest is for when it is read
		files []File
		err   error
	}
	steps := make(chan step, len(es))
	var wg sync.WaitGroup
	for range min(parallelTrash, len(es)) {
		wg.Go(func() {
			for i := range todo {
				if ctx.Err() != nil {
					return
				}
				files, err := readTrashed(ctx, t, es[i], opts, func(n int) { steps <- step{i: i, found: n} })
				steps <- step{i: i, files: files, err: err}
			}
		})
	}
	go func() {
		wg.Wait()
		close(steps)
	}()

	seen, asked := make(map[string]archive.RemoteEntry), make(map[string]bool)
	once := func(targets []string) map[string]archive.RemoteEntry { // each is looked at once
		targets = slices.DeleteFunc(slices.Clone(targets), func(t string) bool { return asked[t] })
		for _, t := range targets {
			asked[t] = true
		}
		if len(targets) > 0 {
			maps.Copy(seen, look(targets))
		}
		return seen
	}
	judge := func(ctx context.Context, offline bool) {
		out.Fates, out.Doubt = Identify(ctx, slices.Concat(cs, loose), entries, offline).Fates(gone, once)
	}
	take := func(s step) (read bool) {
		c := &loose[s.i]
		if c.Found = s.found; s.found > 0 {
			return false
		}
		out.Read++
		if c.Files, c.Read = s.files, s.err == nil; s.err != nil {
			c.Err = s.err.Error()
		}
		return true
	}
	for s := range steps {
		read := take(s)
		for range len(steps) { // those that came meanwhile
			read = take(<-steps) || read
		}
		if ctx.Err() != nil || out.Read == len(es) {
			continue
		}
		if read {
			judge(ctx, true)
		}
		out.Slow = Slow(loose)
		sofar(out)
	}
	if ctx.Err() == nil {
		ask, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		judge(ask, false)
		out.Slow = ""
	}
	return out
}

func readTrashed(ctx context.Context, t archive.Trash, e archive.RemoteEntry, opts Options, onSlow func(found int)) ([]File, error) {
	key := signature(e)
	if files, ok := trashRead.Load(key); ok {
		return files.([]File), nil
	}
	opts.RcloneFlags = t.ReadFlags(e, opts.RcloneFlags)
	last := time.Now()
	files, err := read(ctx, e.RemotePath, e.Size, true, opts, func(found int) {
		if time.Since(last) >= tellSlow {
			last = time.Now()
			onSlow(found)
		}
	})
	if err == nil {
		trashRead.Store(key, files)
	}
	return files, err
}
