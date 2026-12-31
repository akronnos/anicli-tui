// Package mux merges the video, audio and subtitles of different files, from
// any source anicli reads, into one Matroska file per episode without
// re-encoding, but for the audio of a source cut differently from the video.
package mux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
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
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/traffic"
	"anicli-tui/internal/transfer"
)

// TrackSource says where the audio or subtitle tracks come from.
type TrackSource struct {
	Targets []string // empty: the video's own tracks. An episode gets tracks from each of its Sources
	Langs   []string // only these languages, the first one as default; empty: all
	Keep    bool     // also keep the video's own tracks, after those of Targets

	KeepLangs []string // with Keep, only these of the video's own; empty: all
	Default   string   // language that comes first and plays by default; empty: the first of Langs

	// Optional lets an episode go on, with a note, when Targets lack what is
	// asked of them, as long as it gets something from the other source.
	Optional bool

	// Delays play the tracks later (earlier when negative): one for each of
	// Sources(Targets), or a single one for all of them.
	Delays []time.Duration
}

// delay returns how much later the tracks of the nth source play.
func (t TrackSource) delay(src int) time.Duration {
	switch {
	case src < 1 || len(t.Delays) == 0:
		return 0
	case len(t.Delays) == 1:
		return t.Delays[0]
	}
	return t.Delays[min(src, len(t.Delays))-1]
}

// check validates the delays of a role ("audio", "subtitle").
func (t TrackSource) check(role string) error {
	if n := len(Sources(t.Targets)); len(t.Delays) > 1 && len(t.Delays) != n {
		return i18n.Errorf("%d delays for %d source(s) of %s: give one, or one per source", len(t.Delays), n, role)
	}
	return nil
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

	// Tag takes the place of the release's group in the names of the merged
	// files: they are not that group's. Empty: the group just goes.
	Tag string

	Catalog       []catalog.Entry // names anime folders and finds covers
	IncludeCovers bool
	IncludeOST    bool   // of the anime, from Anitsu (ost.go)
	OSTFormat     string // see transfer.PlanExtrasOptions

	// Sync measures, by comparing their audio with the video's, how much
	// later each episode's other sources must play, for the roles given no
	// Delays.
	Sync bool

	Matches []Match // made by hand; those of files that aren't there are left out

	Older Older // for uploads with archive.IfExistsUpgrade; without it, only the sources count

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

	videos      []*file
	audio, subs role
	matches     []Match           // made by hand (byhand.go)
	folders     map[string]string // that each anime goes to, by its name in the files: see withItsShow
	deband      map[string]bool   // the torrents, by hash, that SeaDex says so of

	opts     Options
	tmpDir   string
	sessions []*player.Session
	origins  []*origin
	common   string // folder the videos share in Anitsu's tree, for its letter bucket
	labels   [2][]string
	choice   Choice
	ost      ost
	old      outdated     // of the container it goes to (upgrade.go)
	replaced []Replaced   // once it was sent
	reads    atomic.Int32 // Anitsu/World Cloud files an episode reads side by side
	merging  atomic.Bool  // begun, as a transfer: its sources stand back for players
	begun    atomic.Bool  // merging: what is read from now on is read whole
}

// Job is the merge of one episode.
type Job struct {
	// Rel is the slash path of the merged file, from the anime folder on.
	// Before Analyze it is that of the video; from then on it is named after
	// what the file will have, with crcMark for its checksum.
	Rel string
	Err error // why it can't be merged (set by Analyze)

	former [formerNames]string // the other paths that an earlier merge may have given it
	pair   pair
	reading
	spec    transfer.MuxSpec
	tracks  []foundTrack // the output's, in order
	notes   []string
	remarks []string
	lacks   []lack
	cut     string // why no single delay puts a source in step

	languages int // how many the audio has
}

// reading is what was read of a job's sources.
type reading struct {
	info   map[*file]inspect.VideoInfo // what probing found
	read   error                       // why they can't be merged
	lost   *file                       // the one that couldn't be read, if that is why
	synced map[*file]measured          // what comparing each source's audio with the video's found
}

func (j *Job) note(n string) {
	if n != "" && !slices.Contains(j.notes, n) {
		j.notes = append(j.notes, n)
	}
}

func (j *Job) remark(n string) {
	if n != "" && !slices.Contains(j.remarks, n) {
		j.remarks = append(j.remarks, n)
	}
}

// Notes lists what deserves a look before trusting the result. What would be
// said of nearly every merge isn't among it, or nobody would read the rest: that
// goes into Remarks and Plan.Lacks.
func (j *Job) Notes() []string { return j.notes }

// Remarks tells how the merge gets by, where nothing is wrong with that.
func (j *Job) Remarks() []string { return j.remarks }

// files returns the distinct sources of the job.
func (j *Job) files() []*file {
	out := []*file{j.pair.video}
	for _, f := range slices.Concat(j.pair.audio, j.pair.subs) {
		if !slices.Contains(out, f.file) {
			out = append(out, f.file)
		}
	}
	return out
}

// reads returns the sources the merge reads: all of them, except those none
// of whose tracks were chosen.
func (j *Job) reads() []*file {
	if j.Err != nil || len(j.spec.Inputs) == 0 {
		return j.files()
	}
	return slices.DeleteFunc(j.files(), func(f *file) bool {
		return f != j.pair.video && !slices.ContainsFunc(j.tracks, func(t foundTrack) bool { return t.from == f })
	})
}

// TempDir is where the episodes of an upload wait, and torrents are fetched.
func (p *Plan) TempDir() string { return p.tmpDir }

// Size is how many bytes the merge reads.
func (j *Job) Size() int64 {
	var n int64
	for _, f := range j.reads() {
		n += f.item.Size
	}
	return n
}

// Prepare finds the files behind the targets and pairs them by episode.
func Prepare(ctx context.Context, opts Options) (_ *Plan, err error) {
	if len(opts.Video) == 0 {
		return nil, i18n.Error("say where the video comes from (--video)")
	}
	if len(opts.Audio.Targets) == 0 && len(opts.Subs.Targets) == 0 {
		return nil, i18n.Error("say where the audio (--audio) and/or the subtitles (--subs) come from")
	}
	if err := errors.Join(opts.Audio.check(i18n.T("audio")), opts.Subs.check(i18n.T("subtitle"))); err != nil {
		return nil, err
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
		return nil, i18n.Errorf("create temporary folder: %w", err)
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
	// open returns the files of targets that a role can use. Those of an optional
	// one may have none, and nothing tells why.
	open := func(targets []string, role, wants string, optional bool, keep func(name string) bool) (out []*file, nothing []string, err error) {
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
					return nil, nil, fmt.Errorf("%s (%s): %w", role, src, err)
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
				err := i18n.Errorf("source of %s: there is no %s in %s", role, wants, src)
				if !optional {
					return nil, nil, err
				}
				nothing = append(nothing, err.Error())
			}
		}
		return out, nothing, nil
	}

	var videos []*file
	for _, raw := range opts.Video {
		files, _, err := open([]string{raw}, i18n.T("video"), i18n.T("no video"), false, player.IsVideo)
		if err != nil {
			return nil, err
		}
		files = slices.DeleteFunc(files, func(f *file) bool { return slices.Contains(videos, f) })
		p.askSeaDex(ctx, files)
		p.place(files, paths.ParseTarget(raw))
		videos = append(videos, files...)
	}
	var none []string
	sources := func(kind transfer.MuxTrackKind, src TrackSource, wants string, keep func(string) bool) (role, error) {
		r := role{name: kindName(kind), optional: src.Optional}
		var nothing []string
		for _, group := range Sources(src.Targets) {
			files, none, err := open(group, r.name, wants, src.Optional, keep)
			if err != nil {
				return r, err
			}
			nothing = append(nothing, none...)
			if kind == transfer.MuxAudio {
				files = videosFirst(files)
			}
			label := sourceLabel(group, files)
			r.sources = append(r.sources, source{label, files})
			p.labels[kind] = append(p.labels[kind], label)
		}
		if len(r.files()) > 0 {
			p.Warnings = append(p.Warnings, nothing...)
		} else { // which Lacks tells, if there is something of the other kind
			none = append(none, nothing...)
		}
		return r, nil
	}
	audio, err := sources(transfer.MuxAudio, opts.Audio, i18n.T("video or audio"), func(n string) bool { return player.IsVideo(n) || player.IsAudio(n) })
	if err != nil {
		return nil, err
	}
	subs, err := sources(transfer.MuxSubtitle, opts.Subs, i18n.T("subtitles or video"), func(n string) bool { return player.IsVideo(n) || isSubtitleName(n) })
	if err != nil {
		return nil, err
	}

	if len(audio.files())+len(subs.files()) == 0 {
		return nil, errors.New(strings.Join(none, "; "))
	}

	p.videos, p.audio, p.subs = videos, audio, subs
	p.SetMatches(opts.Matches)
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
// as the source gives them. What a merge reads stays in a file, so it is what
// the torrent says it should be.
func (p *Plan) resolveOptions() player.ResolveOptions {
	res := p.opts.Resolve
	res.OnStatus = p.opts.OnStatus
	res.Whole, res.Checked = p.begun.Load, true
	res.Pick = func(names []string) []int {
		var out []int
		for i, n := range names {
			if player.IsMedia(n) || isSubtitleName(n) {
				out = append(out, i)
			}
		}
		return out
	}
	res.OpenAnitsu = func(remotePath string, size int64) func(context.Context, int64) (io.ReadCloser, error) {
		return func(ctx context.Context, off int64) (io.ReadCloser, error) {
			threads, chunk, ram := p.opts.cloudBudget(int(p.reads.Load()))
			o := &transfer.RemoteOpener{Client: res.Client, RemotePath: remotePath, Size: size, Threads: threads, ChunkBytes: chunk, RAMBytes: ram}
			return o.Open(ctx, off)
		}
	}
	return res
}

// countReads updates what cloudBudget shares the memory among.
func (p *Plan) countReads() {
	most := 0
	for _, j := range p.Jobs {
		n := 0
		for _, f := range j.reads() {
			if f.item.Source == player.SourceAnitsu {
				n++
			}
		}
		most = max(most, n)
	}
	p.reads.Store(int32(most))
}

// cloudBudget is what each Anitsu/World Cloud source may use to read one
// file: every configured connection, as a download has for each file, in
// blocks as large as the memory budget holds. Each block costs the server's
// response time (about a second), so small ones waste most of the
// connection. The files an episode reads side by side share the memory.
func (o Options) cloudBudget(files int) (threads int, chunk, ram int64) {
	threads = max(2, o.Threads)
	ram = int64(max(16, o.RAMBufferMB)) << 20 / int64(max(1, files))
	chunk = min(int64(max(1, o.ChunkSizeMB))<<20, max(1<<20, ram/int64(threads)))
	return threads, chunk, ram
}

// A merge starts by reading again what the probe has just read: a file's
// first 5 to 10 MiB (embedded fonts, then ffmpeg's own look at the streams)
// and the index at its end, one slow request each. Keeping them in memory
// saves about three seconds per episode from the cloud. The budget holds a
// season, and is less than what playing keeps (player.DefaultCacheBytes);
// from the fourth source on they share what three take.
const (
	headerBytes      = 12 << 20
	headerCacheBytes = 128 << 20
)

func (o Options) headerCache() int64 {
	n := len(Sources(o.Video)) + len(Sources(o.Audio.Targets)) + len(Sources(o.Subs.Targets))
	return headerCacheBytes * 3 / int64(max(3, n))
}

// open resolves targets, one or several of the same source, into their files
// and starts serving them to ffmpeg.
func (p *Plan) open(ctx context.Context, targets []string, res player.ResolveOptions) ([]*file, error) {
	ctx = traffic.TransferWhile(ctx, p.merging.Load)
	lib, err := player.Resolve(ctx, targets, res)
	if err != nil {
		return nil, err
	}
	from, came := new(origin), make([]atomic.Int64, len(lib.Items))
	for i := range lib.Items {
		it := &lib.Items[i]
		if open := it.OpenAt; open != nil && it.Source != player.SourceAnitsu {
			it.OpenAt = func(ctx context.Context, off int64) (io.ReadCloser, error) {
				return transfer.OpenWithIdleTimeout(ctx, func(ctx context.Context) (io.ReadCloser, error) { return open(ctx, off) })
			}
		}
		from.count(it, &came[i])
	}
	p.Warnings = append(p.Warnings, lib.Warnings...)
	sess, err := player.Serve(ctx, lib, player.ServeOptions{CacheBytes: p.opts.headerCache(), CacheHeadBytes: headerBytes, NoPlayer: true})
	if err != nil {
		return nil, err
	}
	p.sessions = append(p.sessions, sess)
	from.sess = sess
	p.origins = append(p.origins, from)

	files := make([]*file, 0, len(lib.Items))
	names := make([]string, 0, len(lib.Items))
	for _, it := range lib.Items {
		names = append(names, it.Path)
	}
	own := ownOutputs(names, p.opts.Tag)
	for i, it := range lib.Items {
		if own[it.Path] {
			continue // merged by an earlier run into the source's own folder
		}
		f := &file{item: it, src: sess.ItemURL(i), from: from, came: &came[i]}
		if it.Source == player.SourceLocal {
			f.src = filepath.FromSlash(it.Path)
		}
		f.describe()
		f.probe = p.prober(f)
		files = append(files, f)
	}
	return files, nil
}

// prober returns a function that probes f until it could be read.
func (p *Plan) prober(f *file) func(context.Context) (inspect.VideoInfo, error) {
	var (
		mu   sync.Mutex
		done bool
		info inspect.VideoInfo
	)
	return func(ctx context.Context) (inspect.VideoInfo, error) {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return info, nil
		}
		if err := f.from.gaveUp(); err != nil {
			return info, err
		}
		in, stop := f.within(ctx)
		defer stop()
		var err error
		if isSubtitleName(f.name()) {
			if f.src, err = stageSubtitle(in, f.item, p.tmpDir, int(lastSub.Add(1))); err != nil && in.Err() != nil {
				err = context.Cause(in)
			}
		}
		if err == nil {
			info, err = transfer.ProbeMedia(in, f.src, p.opts.FFmpegBin, readMost)
		}
		if err != nil && ctx.Err() == nil {
			err = f.from.explain(err)
		}
		done = err == nil
		return info, err
	}
}

// lastSub numbers the staged subtitle files.
var lastSub atomic.Int64

// reEpisodeOnly matches a cleaned title that names no anime ("ep01", "05").
var reEpisodeOnly = regexp.MustCompile(`(?i)^(?:s\d+ ?)?(?:eps?|e|episode|epis[oó]dio)?[ ._-]*\d+(?:\.5)?(?:v\d)?$`)

// askSeaDex learns which torrents that files are in better go with the player's
// deband filter, for the names of their folders.
func (p *Plan) askSeaDex(ctx context.Context, files []*file) {
	var hashes []string
	for _, f := range files {
		if h := f.item.Hash; h != "" && !slices.Contains(hashes, h) {
			hashes = append(hashes, h)
		}
	}
	if len(hashes) == 0 {
		return
	}
	deband, warning := nyaa.ToDeband(ctx, hashes)
	if warning != "" && !slices.Contains(p.Warnings, warning) {
		p.Warnings = append(p.Warnings, warning)
	}
	if p.deband == nil {
		p.deband = make(map[string]bool)
	}
	maps.Copy(p.deband, deband)
}

// place decides where the merged file of each video goes: where a download
// of target would put the video, as .mkv.
func (p *Plan) place(files []*file, target paths.ParsedTarget) {
	var anitsu map[string]string
	torrents := make(map[string]string) // the folder of the anime of each release
	for _, f := range files {
		it := f.item
		dest := target.DestOverride
		if dest != "" {
			f.keep = strings.Count(paths.CleanDestOverride(dest), "/") + 1
		}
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
			f.keep = 1 // uploads mirror the site's folder
		case player.SourceTorrent:
			if dest != "" {
				rel = paths.RebaseRelPathWithOverride(it.Rel, target.InnerPath, dest)
				break
			}
			root, ok := torrents[it.Release]
			if !ok {
				var names []string
				for _, o := range files {
					if o.item.Release == it.Release {
						names = append(names, o.item.Path)
					}
				}
				var known *catalog.Entry
				root, known = nyaa.ResolveAnimeRoot(it.Release, "", names, p.opts.Catalog)
				if known == nil { // it is the name of the release, and the OVA has one of its own
					root = p.withItsShow(f, root)
				}
				p.keepFolder(f, root)
				torrents[it.Release] = root
			}
			rel = nyaa.FormatBundleRelPath(root, it.Path)
			if p.deband[it.Hash] {
				f.bare = asMKV(rel)
				rel = nyaa.NotedRelPath(root, it.Path)
			}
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
				rel = p.withItsShow(f, animeFolder(folder, it.Name)) + "/" + it.Name
			}
			root, _, _ := strings.Cut(rel, "/")
			p.keepFolder(f, root)
		}
		f.rel = asMKV(rel)
	}
}

func asMKV(rel string) string {
	rel = strings.TrimSuffix(rel, path.Ext(rel)) + ".mkv"
	segs := strings.Split(strings.Trim(rel, "/"), "/")
	for i := range segs {
		segs[i] = paths.SafeName(segs[i])
	}
	return strings.Join(segs, "/")
}

// withItsShow is the folder that the files of the same anime from an earlier
// source go to, or else root.
func (p *Plan) withItsShow(f *file, root string) string {
	if before := p.folders[f.show]; before != "" {
		return before
	}
	return root
}

func (p *Plan) keepFolder(f *file, root string) {
	if f.show == "" || p.folders[f.show] != "" {
		return
	}
	if p.folders == nil {
		p.folders = make(map[string]string)
	}
	p.folders[f.show] = root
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

// SetStatus changes who is told of what the plan is doing.
func (p *Plan) SetStatus(tell func(string)) { p.opts.OnStatus = tell }

// Analyze reads the headers of every source that wasn't read yet and chooses
// the tracks. Jobs that can't be merged get their Err set.
func (p *Plan) Analyze(ctx context.Context) error {
	return p.check(ctx, slices.DeleteFunc(slices.Clone(p.Jobs), (*Job).Checked))
}

// ReadAgain is Analyze for the jobs of which something couldn't be read (see
// Missed). Those that it doesn't get to stay as they are.
func (p *Plan) ReadAgain(ctx context.Context) error {
	return p.check(ctx, slices.DeleteFunc(slices.Clone(p.Jobs), func(j *Job) bool { return !j.Missed() }))
}

func (p *Plan) check(ctx context.Context, jobs []*Job) error {
	for _, o := range p.origins {
		o.silent.Store(nil)
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		done int
		sem  = make(chan struct{}, analyzeParallel)
	)
	what := i18n.T("Reading the tracks")
	if p.opts.Sync {
		what = i18n.T("Reading the tracks and measuring the sync")
	}
	p.opts.status(i18n.F("%s of %d episode(s)...", what, len(jobs)))
	for _, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			j.readSources(ctx, p.opts)
			mu.Lock()
			done++
			p.opts.status(i18n.F("%s: %d/%d episode(s)...", what, done, len(jobs)))
			mu.Unlock()
		}()
	}
	wg.Wait()
	p.tryAgain(ctx, jobs)
	if ctx.Err() == nil && p.dropUnlike() {
		return p.Analyze(ctx) // an episode may have something else left to read
	}
	p.build()
	return ctx.Err()
}

// readSources reads what a merge has to know of the job's sources. If ctx ends
// meanwhile, all is as it was.
func (j *Job) readSources(ctx context.Context, opts Options) {
	before := j.reading
	j.probe(ctx)
	if j.read == nil {
		j.measure(ctx, opts)
	}
	if ctx.Err() != nil {
		j.reading = before
	}
}

// tryAgain reads those of jobs once more that may go better now, one by one: what
// a torrent sends goes to a single episode then. If one fails again, so would the
// rest.
func (p *Plan) tryAgain(ctx context.Context, jobs []*Job) {
	jobs = slices.DeleteFunc(slices.Clone(jobs), func(j *Job) bool { return !j.mayPass() })
	for i, j := range jobs {
		if ctx.Err() != nil {
			return
		}
		if j.lost != nil && j.lost.from.gaveUp() != nil {
			continue
		}
		p.opts.status(i18n.F("Reading again what couldn't be read: %d/%d episode(s)...", i+1, len(jobs)))
		if j.readSources(ctx, p.opts); j.mayPass() {
			return
		}
	}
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
