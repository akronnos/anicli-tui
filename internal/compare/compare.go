// Package compare reads one episode of each of several releases of an anime
// and lines up what they offer: video, audio and subtitle languages, how many
// episodes and how big, and inspect's quality score. Any source anicli reads
// works, torrents included: only the pieces the header needs are fetched.
package compare

import (
	"cmp"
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
	"anicli-tui/internal/seadex"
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
	Says     *seadex.Says      `json:"seadex,omitempty"` // what SeaDex says of the release its episodes are of

	// Of a target with several releases, which one this is.
	Release string   `json:"release,omitempty"`
	Seasons []string `json:"seasons,omitempty"` // those it has, when the target has others
	Targets []string `json:"targets,omitempty"` // what has it

	Releases []Release     `json:"-"` // what the target has, when all of it was asked for
	Files    []player.Item `json:"-"` // the names of its videos, which tell its episodes
	seasons  []int
	read     *parsed // what Files tell, once read
}

// parsed is what the names of the videos of a source tell, to a merge and here.
type parsed struct {
	names mux.Names
	clips []clip
}

func (s Source) parsed() parsed {
	if s.read != nil {
		return *s.read
	}
	out := parsed{mux.NamesOf(s.Files), make([]clip, len(s.Files))}
	for i, it := range s.Files {
		out.clips[i] = clipOf(filepath.ToSlash(it.Path), it.Size)
		out.clips[i].extra = clipOf(it.Rel, 0).extra // whatever the folders above it are called
	}
	return out
}

// From is what names the files of the source.
func (s Source) From() []string {
	if len(s.Targets) > 0 {
		return s.Targets
	}
	return []string{s.Target}
}

// ID tells a source from others: several may be of one target.
func (s Source) ID() string { return ID(s.Target, s.Targets) }

// ID is that of the source that has only parts of target, or all of it.
func ID(target string, parts []string) string {
	return strings.Join(append([]string{target}, parts...), "\n")
}

// Asks reports whether nothing was read, as the target has several releases
// and one has to be chosen.
func (s Source) Asks() bool { return s.Err == "" && !s.OK() && Several(s.Releases) }

// Stated are the seasons that the names of its episodes say, in order.
func (s Source) Stated() []int {
	var out []int
	clips := s.parsed().clips
	for _, i := range regular(clips) {
		if n := clips[i].season; n > 0 && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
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
	Choice    *Choice // what of the target to read; nil is all of it
	Split     bool    // with several releases, only say which: see Source.Asks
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
	from := []string{target}
	if c := opts.Choice; c != nil {
		s.Release, s.Seasons, s.seasons, s.Targets, from = c.Name, c.Seasons, c.seasons, c.Targets, c.Targets
	}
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
	lib, err := player.Resolve(ctx, from, res)
	if err != nil {
		return fail(err)
	}
	if opts.Choice == nil {
		s.Releases = releasesOf(target, cmp.Or(lib.Items[0].Release, s.Label), lib.Items)
		if opts.Split && Several(s.Releases) {
			s.Badge, s.Label = lib.Items[0].Badge, cmp.Or(lib.Items[0].Release, s.Label)
			lib.Close()
			return s
		}
	}
	for _, it := range lib.Items {
		s.Videos++
		s.Size += it.Size
		s.Files = append(s.Files, player.Item{Name: it.Name, Title: it.Title, Path: it.Path, Rel: it.Rel, Origin: it.Origin, Source: it.Source, Size: it.Size})
	}
	names := s.parsed()
	s.read = &names
	clips := names.clips
	sample := 0
	if eps := regular(clips); len(eps) > 0 {
		s.Episodes = len(eps)
		sizes := make([]int64, len(eps))
		for i, at := range eps {
			sizes[i] = clips[at].size
		}
		sample = eps[typical(sizes)]
	}
	it := lib.Items[sample]
	switch {
	case s.Release != "":
		s.Label = s.Release
	case it.Release != "":
		s.Label = it.Release
	}
	s.Badge = it.Badge
	s.Sample = it.Rel
	if s.Sample == "" {
		s.Sample = it.Name
	}

	src := filepath.FromSlash(it.Path)
	if it.Source != player.SourceLocal {
		sess, err := player.Serve(ctx, lib, player.ServeOptions{NoPlayer: true})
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
// as each one is read, with how many were and how many there are. The result is
// in target order. One with several releases gives a source for each.
func ReadAll(ctx context.Context, targets []string, opts Options, done func(read, all int, s Source)) []Source {
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		sem       = make(chan struct{}, parallel)
		out       = make([][]Source, len(targets))
		read, all = 0, len(targets)
	)
	tell := func(s Source) {
		if read++; done != nil {
			done(read, all, s)
		}
	}
	one := func(t string, o Options, then func(Source)) {
		wg.Go(func() {
			sem <- struct{}{}
			s := Read(ctx, t, o)
			<-sem
			mu.Lock()
			defer mu.Unlock()
			then(s)
		})
	}
	opts.Split = true
	for i, t := range targets {
		one(t, opts, func(s Source) {
			if !s.Asks() {
				out[i] = []Source{s}
				tell(s)
				return
			}
			choices := Join(s.Releases)
			out[i] = make([]Source, len(choices))
			all += len(choices) - 1
			for j, c := range choices {
				o := opts
				o.Choice = &c
				one(t, o, func(s Source) { out[i][j] = s; tell(s) })
			}
		})
	}
	wg.Wait()
	return slices.Concat(out...)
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
