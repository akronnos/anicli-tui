// Package compare reads one episode of each of several releases of an anime
// and lines up what they offer: video, audio and subtitle languages, how many
// episodes and how big, and inspect's quality score. Any source anicli reads
// works, torrents included: only the pieces the header needs are fetched.
package compare

import (
	"context"
	"errors"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

// Source is what one release offers, read from one of its episodes.
type Source struct {
	Target   string            `json:"target"`
	Label    string            `json:"label"`    // the torrent's title, or the folder's or file's name
	Badge    string            `json:"badge"`    // [Anitsu] [Nyaa] [Local]…
	Episodes int               `json:"episodes"` // videos that are regular episodes
	Videos   int               `json:"videos"`   // every video, openings and OVAs too
	Size     int64             `json:"size"`     // of every video
	Sample   string            `json:"sample"`   // the episode read
	Info     inspect.VideoInfo `json:"info"`
	Err      string            `json:"error,omitempty"`
}

// PerEpisode is the average size of its videos.
func (s Source) PerEpisode() int64 {
	if s.Videos == 0 {
		return 0
	}
	return s.Size / int64(s.Videos)
}

// Count is how many episodes it has, or videos when none is numbered: films.
func (s Source) Count() int {
	if s.Episodes == 0 {
		return s.Videos
	}
	return s.Episodes
}

// Options says how to open and read the sources.
type Options struct {
	Resolve   player.ResolveOptions
	FFmpegBin string
}

// readTimeout is long enough for a torrent to find peers and fetch what a
// header needs.
const readTimeout = 3 * time.Minute

// Read opens target and reads one of its episodes: a regular one, so an
// opening or an OVA does not stand for the release, and one like the others
// (see typical). A failure is in Err.
func Read(ctx context.Context, target string, opts Options) Source {
	s := Source{Target: target}
	s.Badge, s.Label, _ = paths.FormatTargetDisplay(target)
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	fail := func(err error) Source {
		if errors.Is(err, context.DeadlineExceeded) {
			err = i18n.Error("it took too long (a torrent without peers?)")
		}
		s.Err = err.Error()
		return s
	}
	res := opts.Resolve
	res.HeadersOnly = true
	res.Pick = func(names []string) []int {
		var out []int
		for i, n := range names {
			if player.IsVideo(n) {
				out = append(out, i)
			}
		}
		return out
	}
	lib, err := player.Resolve(ctx, []string{target}, res)
	if err != nil {
		return fail(err)
	}
	var regular []int
	for i, it := range lib.Items {
		s.Videos++
		s.Size += it.Size
		if _, num, kind := mux.ParseEpisode(it.Path); num != "" && kind == "" {
			regular = append(regular, i)
		}
	}
	sample := 0
	if s.Episodes = len(regular); s.Episodes > 0 {
		sizes := make([]int64, len(regular))
		for i, at := range regular {
			sizes[i] = lib.Items[at].Size
		}
		sample = regular[typical(sizes)]
	}
	it := lib.Items[sample]
	if it.Release != "" {
		s.Label = it.Release
	}
	s.Badge = it.Badge
	s.Sample = it.Rel
	if s.Sample == "" {
		s.Sample = it.Name
	}

	src := filepath.FromSlash(it.Path)
	if it.Source != player.SourceLocal {
		sess, err := player.Serve(ctx, lib, player.ServeOptions{})
		if err != nil {
			lib.Close()
			return fail(err)
		}
		defer sess.Close()
		src = sess.ItemURL(sample)
	} else {
		defer lib.Close()
	}
	info, err := transfer.ProbeMedia(ctx, src, opts.FFmpegBin, readTimeout)
	if err != nil {
		return fail(err)
	}
	info.Target = s.Sample
	if info.FileSize <= 0 {
		info.FileSize = it.Size
	}
	s.Info = info
	return s
}

// typical is the episode that stands for the others, by their sizes: the one
// nearest to the middle of the release, among those that are about as big as most.
// Some last twice as long, and not only the first and the last: with its two
// seasons in one release, that of Unlimited Blade Works in the middle is one, and
// the release would pass for another edition.
func typical(sizes []int64) int {
	same := usual(sizes)
	middle := (len(sizes) - 1) / 2
	for off := range len(sizes) {
		for _, i := range []int{middle + off, middle - off} {
			if i >= 0 && i < len(sizes) && same(sizes[i]) {
				return i
			}
		}
	}
	return middle
}

// usual tells whether a size is about that of most of sizes. An episode twice as
// long is about 1.4 times as big at least, as much of it is still.
func usual(sizes []int64) func(int64) bool {
	median := slices.Sorted(slices.Values(sizes))[(len(sizes)-1)/2]
	return func(size int64) bool { return size >= median-median/4 && size <= median+median/4 }
}

// ReadAll reads every target, a few at a time, and calls done (when not nil)
// as each one is read. The result is in target order.
func ReadAll(ctx context.Context, targets []string, opts Options, done func(i int, s Source)) []Source {
	out := make([]Source, len(targets))
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		sem = make(chan struct{}, parallel)
	)
	for i, t := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			s := Read(ctx, t, opts)
			mu.Lock()
			out[i] = s
			mu.Unlock()
			if done != nil {
				done(i, s)
			}
		}()
	}
	wg.Wait()
	return out
}

// parallel is how many sources are read at once: each torrent starts its own
// client.
const parallel = 3

// Name is the anime a target is about, for a search: its folder's or file's
// name, or the title given (a torrent's), without tags. It is "" when nothing
// tells: a torrent known only by its number.
func Name(target, title string) string {
	if title != "" {
		return Query(title)
	}
	p := paths.ParseTarget(target)
	var raw string
	switch p.Kind {
	case paths.TargetNyaa:
		if p.InnerPath == "" {
			return ""
		}
		raw = p.InnerPath
	case paths.TargetLocal:
		raw = p.LocalPath
	case paths.TargetRemotePartial:
		// Containers are named after the anime.
		name := path.Base(strings.ReplaceAll(p.RemoteArchive, "\\", "/"))
		return Query(strings.TrimSuffix(strings.TrimSuffix(name, ".enc"), ".tar"))
	default:
		raw = target
	}
	raw = strings.Trim(strings.ReplaceAll(raw, "\\", "/"), "/")
	parts := strings.Split(raw, "/")
	// Seasons ("S2"), folders of only tags ("BD") and episodes belong to the
	// folder above; a file alone names itself.
	for i := len(parts) - 1; i >= 0; i-- {
		if (player.IsVideo(parts[i]) && i > 0) || isSeason(parts[i]) {
			continue
		}
		if q := Query(parts[i]); q != "" {
			return q
		}
	}
	return ""
}

func isSeason(name string) bool {
	return reSeasonFolder.MatchString(strings.TrimSpace(name))
}
