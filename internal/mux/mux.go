// Package mux merges the video, audio and subtitles of different files, from
// any source anicli reads, into one Matroska file per episode without
// re-encoding.
package mux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

// TrackSource says where the audio or subtitle tracks come from.
type TrackSource struct {
	Targets []string      // empty: the video's own tracks
	Langs   []string      // only these languages, the first one as default; empty: all
	Delay   time.Duration // play the tracks of Targets later (earlier when negative)
	Keep    bool          // also keep the video's own tracks, after those of Targets
}

// Options configures a merge.
type Options struct {
	Video []string // targets the video comes from; they also name the output
	Audio TrackSource
	Subs  TrackSource

	Resolve     player.ResolveOptions // how targets are opened
	FFmpegBin   string
	Threads     int // connections for Anitsu/World Cloud files, shared by an episode's sources
	ChunkSizeMB int
	RAMBufferMB int

	Catalog       []catalog.Entry // names anime folders and finds covers
	IncludeCovers bool

	OnStatus func(string)
}

func (o Options) status(s string) {
	if o.OnStatus != nil {
		o.OnStatus(s)
	}
}

// Plan is what a merge will do. Close it when done.
type Plan struct {
	Jobs     []*Job
	Unpaired []Unpaired
	Warnings []string // targets that could not be read while others could

	opts     Options
	tmpDir   string
	sessions []*player.Session
	common   string // folder the videos share in Anitsu's tree, for its letter bucket
}

// Job is the merge of one episode.
type Job struct {
	Rel string // slash path of the merged file, from the anime folder on
	Err error  // why it can't be merged (set by Analyze)

	pair   pair
	spec   transfer.MuxSpec
	video  inspect.VideoInfo
	tracks []trackLine
	notes  []string
}

type trackLine struct {
	track
	kind transfer.MuxTrackKind
	from *file
}

func (j *Job) note(n string) {
	if n != "" {
		j.notes = append(j.notes, n)
	}
}

// Notes lists what deserves a look before trusting the result.
func (j *Job) Notes() []string { return j.notes }

// files returns the distinct sources of the job.
func (j *Job) files() []*file {
	out := []*file{j.pair.video}
	if j.pair.audio != nil {
		out = append(out, j.pair.audio)
	}
	return append(out, j.pair.subs...)
}

// Size is how many bytes the job's sources hold, all of which it reads.
func (j *Job) Size() int64 {
	var n int64
	seen := make(map[*file]bool)
	for _, f := range j.files() {
		if !seen[f] {
			seen[f] = true
			n += f.item.Size
		}
	}
	return n
}

// Prepare finds the files behind the targets and pairs them by episode.
func Prepare(ctx context.Context, opts Options) (_ *Plan, err error) {
	if len(opts.Video) == 0 {
		return nil, errors.New("informe de onde vem o vídeo (--video)")
	}
	if len(opts.Audio.Targets) == 0 && len(opts.Subs.Targets) == 0 {
		return nil, errors.New("informe de onde vem o áudio (--audio) e/ou a legenda (--subs)")
	}
	if _, err := transfer.ResolveFFmpeg(opts.FFmpegBin); err != nil {
		return nil, err
	}
	p := &Plan{opts: opts}
	defer func() {
		if err != nil {
			p.Close()
		}
	}()
	if p.tmpDir, _, err = transfer.CreateReencodeTempDir(p.tempOptions(), "anicli-mux-"); err != nil {
		return nil, fmt.Errorf("criar pasta temporária: %w", err)
	}

	res := p.resolveOptions()
	// Files picked one by one inside a torrent or container, and roles that
	// share it, use one session: a second one would start its own torrent
	// client.
	shared := make(map[string][]string)
	for _, raw := range slices.Concat(opts.Video, opts.Audio.Targets, opts.Subs.Targets) {
		if key := player.SharedSource(raw); key != "" {
			shared[key] = append(shared[key], raw)
		}
	}
	opened := make(map[string][]*file) // a source used twice is opened once
	open := func(targets []string, role, wants string, keep func(name string) bool) ([]*file, error) {
		var out []*file
		for _, raw := range targets {
			src, _, _ := paths.TargetSourceOnly(raw)
			key, group := player.SharedSource(raw), []string{raw}
			if key == "" {
				key = src
			} else {
				group = shared[key]
			}
			files, ok := opened[key]
			if !ok {
				if files, err = p.open(ctx, group, res); err != nil {
					return nil, fmt.Errorf("%s (%s): %w", role, src, err)
				}
				opened[key] = files
			}
			found := false
			for _, f := range files {
				if keep(f.name()) && (len(group) == 1 || player.Selects(raw, f.item)) {
					found = true
					if !slices.Contains(out, f) {
						out = append(out, f)
					}
				}
			}
			if !found {
				return nil, fmt.Errorf("fonte de %s: não há %s em %s", role, wants, src)
			}
		}
		return out, nil
	}

	var videos []*file
	for _, raw := range opts.Video {
		files, err := open([]string{raw}, "vídeo", "nenhum vídeo", player.IsVideo)
		if err != nil {
			return nil, err
		}
		files = slices.DeleteFunc(files, func(f *file) bool { return slices.Contains(videos, f) })
		p.place(files, paths.ParseTarget(raw))
		videos = append(videos, files...)
	}
	audio, err := open(opts.Audio.Targets, "áudio", "vídeo nem áudio", func(n string) bool { return player.IsVideo(n) || player.IsAudio(n) })
	if err != nil {
		return nil, err
	}
	audio = videosFirst(audio)
	subs, err := open(opts.Subs.Targets, "legenda", "legenda nem vídeo", func(n string) bool { return player.IsVideo(n) || isSubtitleName(n) })
	if err != nil {
		return nil, err
	}

	pairs, unpaired := pairFiles(videos, role{"áudio", audio}, role{"legenda", subs})
	p.Unpaired = unpaired
	taken := make(map[string]bool)
	for _, pr := range pairs {
		j := &Job{pair: pr, Rel: uniqueRel(pr.video.rel, taken), notes: pr.notes}
		for _, f := range j.files() {
			f.uses++
		}
		p.Jobs = append(p.Jobs, j)
	}
	return p, nil
}

// videosFirst drops bare audio files when there are videos: next to
// episodes, those are the soundtrack.
func videosFirst(files []*file) []*file {
	var vids []*file
	for _, f := range files {
		if player.IsVideo(f.name()) {
			vids = append(vids, f)
		}
	}
	if len(vids) > 0 {
		return vids
	}
	return files
}

func (p *Plan) tempOptions() transfer.ReencodeOptions {
	return transfer.ReencodeOptions{TempDir: p.opts.Resolve.TempDir, FallbackTempDir: p.opts.Resolve.FallbackTempDir}
}

// resolveOptions adapts the caller's options to reading whole files as fast
// as the source gives them.
func (p *Plan) resolveOptions() player.ResolveOptions {
	res := p.opts.Resolve
	res.OnStatus = p.opts.OnStatus
	res.Pick = func(names []string) []int {
		var out []int
		for i, n := range names {
			if player.IsMedia(n) || isSubtitleName(n) {
				out = append(out, i)
			}
		}
		return out
	}
	threads, chunk, ram := p.opts.cloudBudget()
	res.OpenAnitsu = func(remotePath string, size int64) func(context.Context, int64) (io.ReadCloser, error) {
		o := &transfer.RemoteOpener{Client: res.Client, RemotePath: remotePath, Size: size, Threads: threads, ChunkBytes: chunk, RAMBytes: ram}
		return o.Open
	}
	return res
}

// cloudBudget is what each Anitsu/World Cloud source may use to read one
// file: every configured connection, as a download has for each file, in
// blocks as large as the memory budget holds. Each block costs the server's
// response time (about a second), so small ones waste most of the
// connection. An episode's sources are read side by side and share the
// memory; local files and torrents need none of it.
func (o Options) cloudBudget() (threads int, chunk, ram int64) {
	sources := make(map[string]bool)
	for _, targets := range [][]string{o.Video, o.Audio.Targets, o.Subs.Targets} {
		if cloud := player.NeedsFor(targets).Anitsu; len(cloud) > 0 {
			sources[strings.Join(cloud, "\x00")] = true // the same one twice is read once
		}
	}
	threads = max(2, o.Threads)
	ram = int64(max(16, o.RAMBufferMB)) << 20 / int64(max(1, len(sources)))
	chunk = min(int64(max(1, o.ChunkSizeMB))<<20, max(1<<20, ram/int64(threads)))
	return threads, chunk, ram
}

// A merge starts by reading again what the probe has just read: a file's
// first 5 to 10 MiB (embedded fonts, then ffmpeg's own look at the streams)
// and the index at its end, one slow request each. Keeping them in memory
// saves about three seconds per episode from the cloud. The budget holds a
// season, and is less than what playing keeps (player.DefaultCacheBytes).
const (
	headerBytes      = 12 << 20
	headerCacheBytes = 128 << 20
)

// open resolves targets, one or several of the same source, into their files
// and starts serving them to ffmpeg.
func (p *Plan) open(ctx context.Context, targets []string, res player.ResolveOptions) ([]*file, error) {
	lib, err := player.Resolve(ctx, targets, res)
	if err != nil {
		return nil, err
	}
	for i := range lib.Items {
		it := &lib.Items[i]
		if open := it.OpenAt; open != nil && it.Source != player.SourceAnitsu {
			it.OpenAt = func(ctx context.Context, off int64) (io.ReadCloser, error) {
				return transfer.OpenWithIdleTimeout(ctx, func(ctx context.Context) (io.ReadCloser, error) { return open(ctx, off) })
			}
		}
	}
	p.Warnings = append(p.Warnings, lib.Warnings...)
	sess, err := player.Serve(ctx, lib, player.ServeOptions{CacheBytes: headerCacheBytes, CacheHeadBytes: headerBytes})
	if err != nil {
		return nil, err
	}
	p.sessions = append(p.sessions, sess)

	files := make([]*file, 0, len(lib.Items))
	names := make(map[string]bool, len(lib.Items))
	for _, it := range lib.Items {
		names[it.Path] = true
	}
	for i, it := range lib.Items {
		if m := reOwnOutput.FindStringIndex(it.Path); m != nil && names[it.Path[:m[0]]+".mkv"] {
			continue // merged by an earlier run into the source's own folder
		}
		f := &file{item: it, src: sess.ItemURL(i)}
		if it.Source == player.SourceLocal {
			f.src = filepath.FromSlash(it.Path)
		}
		f.describe()
		f.probe = p.prober(f)
		files = append(files, f)
	}
	return files, nil
}

// reOwnOutput matches the end of the names Job.Destination gives to files
// that would otherwise replace a source.
var reOwnOutput = regexp.MustCompile(` \[mux(?: \d+)?\]\.mkv$`)

// probeTimeout is long enough for a torrent to find peers and fetch a
// file's header.
const probeTimeout = 3 * time.Minute

// prober returns a function that probes f, once.
func (p *Plan) prober(f *file) func(context.Context) (inspect.VideoInfo, error) {
	var (
		mu   sync.Mutex
		done bool
		info inspect.VideoInfo
		err  error
	)
	return func(ctx context.Context) (inspect.VideoInfo, error) {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return info, err
		}
		if isSubtitleName(f.name()) {
			f.src, err = stageSubtitle(ctx, f.item, p.tmpDir, int(lastSub.Add(1)))
		}
		if err == nil {
			info, err = transfer.ProbeMedia(ctx, f.src, p.opts.FFmpegBin, probeTimeout)
		}
		done = ctx.Err() == nil
		return info, err
	}
}

// lastSub numbers the staged subtitle files.
var lastSub atomic.Int64

// reEpisodeOnly matches a cleaned title that names no anime ("ep01", "05").
var reEpisodeOnly = regexp.MustCompile(`(?i)^(?:s\d+ ?)?(?:eps?|e|episode|epis[oó]dio)?[ ._-]*\d+(?:\.5)?(?:v\d)?$`)

// place decides where the merged file of each video goes: where a download
// of target would put the video, as .mkv.
func (p *Plan) place(files []*file, target paths.ParsedTarget) {
	var anitsu map[string]string
	for _, f := range files {
		it := f.item
		dest := target.DestOverride
		var rel string
		switch it.Source {
		case player.SourceAnitsu:
			if dest != "" {
				rel = paths.RebaseRelPathWithOverride(it.Path, target.AnitsuPath, dest)
				break
			}
			if anitsu == nil {
				anitsu = p.placeAnitsu(files)
			}
			rel = anitsu[it.Path]
		case player.SourceTorrent:
			if dest != "" {
				rel = paths.RebaseRelPathWithOverride(it.Rel, target.InnerPath, dest)
				break
			}
			root, _ := nyaa.ResolveAnimeRoot(it.Release, "", p.opts.Catalog)
			rel = nyaa.FormatBundleRelPath(root, it.Path)
		case player.SourceArchive:
			if dest != "" {
				rel = paths.RebaseRelPathWithOverride(it.Path, target.InnerPath, dest)
				break
			}
			rel = it.Path
			if !strings.Contains(rel, "/") {
				rel = animeFolder("", it.Name) + "/" + rel
			}
		default: // local and plain rclone files
			if dest != "" {
				selector := ""
				if it.Rel == it.Name {
					selector = it.Rel // may be a single file renamed by dest
				}
				rel = paths.RebaseRelPathWithOverride(it.Rel, selector, dest)
				break
			}
			full := it.Path
			if _, after, ok := strings.Cut(full, ":"); ok && it.Source == player.SourceRclone {
				full = after
			}
			folder := strings.Trim(strings.TrimSuffix(full, it.Rel), "/")
			if isFolderTarget(it, target) {
				rel = folderRel(folder, it.Rel)
			} else {
				rel = animeFolder(folder, it.Name) + "/" + it.Name
			}
		}
		rel = strings.TrimSuffix(rel, path.Ext(rel)) + ".mkv"
		segs := strings.Split(strings.Trim(rel, "/"), "/")
		for i := range segs {
			segs[i] = paths.SafeName(segs[i])
		}
		f.rel = strings.Join(segs, "/")
	}
}

func (p *Plan) placeAnitsu(files []*file) map[string]string {
	items := make([]paths.PlannedItem, 0, len(files))
	remote := make([]string, 0, len(files))
	for _, f := range files {
		items = append(items, paths.PlannedItem{RemotePath: f.item.Path})
		remote = append(remote, f.item.Path)
	}
	var known []string
	for folder := range catalog.MatchFolders(p.opts.Catalog, remote) {
		known = append(known, folder)
	}
	plan := paths.BuildPlanWithFolders(items, known)
	if p.common == "" {
		p.common = plan.CommonDirPath
	}
	out := make(map[string]string, len(files))
	for _, it := range plan.Items {
		out[it.RemotePath] = it.RelPath
	}
	return out
}

// isFolderTarget reports whether a local or rclone item was found inside the
// folder target names, rather than being the target itself.
func isFolderTarget(it player.Item, target paths.ParsedTarget) bool {
	named := target.LocalPath
	if target.Kind != paths.TargetLocal {
		named = target.AnitsuPath
	}
	return path.Base(strings.TrimRight(filepath.ToSlash(named), "/")) != it.Name || it.Rel != it.Name
}

// folderRel places rel, a file found inside folder: below the folder's own
// name, plus its parent's when the folder is only a season of the anime. A
// folder that groups animes ("Animes", "Letra F") is left out.
func folderRel(folder, rel string) string {
	base, parent := path.Base(folder), path.Base(path.Dir(folder))
	hasParent := parent != "." && parent != "/" && !paths.IsBucketFolderName(parent)
	switch {
	case base == "." || base == "/":
		return animeFolder("", path.Base(rel)) + "/" + rel
	case isSeasonFolder(base):
		if hasParent {
			return parent + "/" + base + "/" + rel
		}
	case paths.IsBucketFolderName(base):
		if strings.Contains(rel, "/") {
			return rel
		}
		if title := animeTitle(rel); title != "" {
			return title + "/" + rel
		}
	}
	return base + "/" + rel
}

func isSeasonFolder(name string) bool {
	rest := reSeasonMark.ReplaceAllString(reBrackets.ReplaceAllString(name, " "), " ")
	return strings.Trim(rest, " -._") == "" && reSeasonMark.MatchString(name)
}

// animeTitle is the anime's title in a file name, or "" when the name only
// gives the episode.
func animeTitle(name string) string {
	title := nyaa.ExtractCleanAnimeTitle(name)
	if reEpisodeOnly.MatchString(title) {
		return ""
	}
	return title
}

// animeFolder names the anime folder for a single file: the title in its
// name, or else the folder it is in.
func animeFolder(folder, name string) string {
	if title := animeTitle(name); title != "" {
		return title
	}
	if base := path.Base(folder); folder != "" && base != "." && base != "/" {
		if parent := path.Base(path.Dir(folder)); isSeasonFolder(base) && parent != "." && parent != "/" {
			return parent + "/" + base
		}
		return base
	}
	return "Mux"
}

func uniqueRel(rel string, taken map[string]bool) string {
	stem := strings.TrimSuffix(rel, ".mkv")
	for n := 2; taken[strings.ToLower(rel)]; n++ {
		rel = fmt.Sprintf("%s (%d).mkv", stem, n)
	}
	taken[strings.ToLower(rel)] = true
	return rel
}

// analyzeParallel is how many episodes Analyze probes at once.
const analyzeParallel = 3

// Analyze reads the headers of every source and chooses the tracks. Jobs
// that can't be merged get their Err set.
func (p *Plan) Analyze(ctx context.Context) error {
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		done int
		sem  = make(chan struct{}, analyzeParallel)
	)
	p.opts.status(fmt.Sprintf("Lendo as faixas de %d episódio(s)...", len(p.Jobs)))
	for _, j := range p.Jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			j.Err = j.analyze(ctx, p.opts)
			mu.Lock()
			done++
			p.opts.status(fmt.Sprintf("Lendo as faixas: %d/%d episódio(s)...", done, len(p.Jobs)))
			mu.Unlock()
		}()
	}
	wg.Wait()
	return ctx.Err()
}

// Close releases every source and deletes the temporary files.
func (p *Plan) Close() {
	for _, s := range p.sessions {
		s.Close()
	}
	p.sessions = nil
	if p.tmpDir != "" {
		_ = os.RemoveAll(p.tmpDir)
	}
}

// release lets go of the sources only j still needed.
func (p *Plan) release(j *Job) {
	for _, f := range j.files() {
		if f.uses--; f.uses == 0 && f.item.Discard != nil {
			f.item.Discard()
		}
	}
}
