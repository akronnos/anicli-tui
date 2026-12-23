package mux

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

// DownloadOptions configures Plan.Download.
type DownloadOptions struct {
	DestDir string
	Force   bool // overwrite earlier results (never a source)
	Tracker *transfer.Tracker
}

// Failure is an episode that could not be merged.
type Failure struct {
	Name  string
	Err   error
	Known bool // Analyze had already found it
}

// Result says what Download did.
type Result struct {
	Files   []string // merged files written
	Skipped []string // files that were already there
	Failed  []Failure
	Bytes   int64 // size of Files
}

// Download merges every job into DestDir, one at a time. An episode that
// fails does not stop the others: it is listed in Result.Failed. The error is
// for what stops them all, like a full disk.
func (p *Plan) Download(ctx context.Context, opts DownloadOptions) (Result, error) {
	var res Result
	tracker := trackerOr(opts.Tracker, "Mux")
	jobs := p.start(tracker, len(p.Jobs))
	for _, j := range p.Jobs {
		if j.Err != nil {
			res.Failed = append(res.Failed, Failure{Name: j.Rel, Err: j.Err, Known: true})
			p.release(j)
		}
	}
	for i, j := range jobs {
		if err := waitTurn(ctx, tracker); err != nil {
			return res, stop(tracker, err)
		}
		dst, earlier := j.destination(opts.DestDir)
		if earlier != "" && !opts.Force {
			res.Skipped = append(res.Skipped, earlier)
			p.finish(j, tracker, "pulado", "")
			tracker.RenameFile(j.Rel, path.Join(path.Dir(j.Rel), filepath.Base(earlier)))
			continue
		}
		if room := transfer.RoomAt(opts.DestDir); !room.Fits(j.pair.video.item.Size) {
			left, _, _ := sizes(jobs[i:])
			err := &transfer.NoRoomError{Dir: opts.DestDir, Need: left, Room: room, Begun: len(res.Files) > 0}
			res.Failed = append(res.Failed, Failure{Name: j.Rel, Err: err})
			p.finish(j, tracker, "erro", err.Error())
			return res, stop(tracker, err)
		}
		part := dst + ".part"
		err := p.merge(ctx, j, part, tracker)
		if err == nil {
			dst, err = seal(ctx, dst, part, tracker)
		}
		if err == nil {
			err = os.Rename(part, dst)
		}
		if err == nil && earlier != "" && earlier != dst { // under another checksum
			_ = os.Remove(earlier)
		}
		if err != nil {
			_ = os.Remove(part)
			if ctx.Err() != nil {
				return res, stop(tracker, ctx.Err())
			}
			res.Failed = append(res.Failed, Failure{Name: j.Rel, Err: err})
			p.finish(j, tracker, "erro", err.Error())
			if transfer.IsNoSpaceError(err) {
				return res, stop(tracker, err)
			}
			continue
		}
		if st, serr := os.Stat(dst); serr == nil {
			res.Bytes += st.Size()
		}
		res.Files = append(res.Files, dst)
		p.finish(j, tracker, "ok", "")
		tracker.RenameFile(j.Rel, path.Join(path.Dir(j.Rel), filepath.Base(dst)))
	}
	p.saveCovers(ctx, opts.DestDir)
	done := fmt.Sprintf("%d episódio(s) mesclado(s)", len(res.Files))
	if n := len(res.Skipped); n > 0 {
		done += fmt.Sprintf(", %d já existia(m)", n)
	}
	tracker.SetStage(transfer.StageDone, done)
	return res, nil
}

// Destination returns where the job's file goes inside dir, and whether an
// earlier result is there. A source is never the destination, nor is a file
// the size of the source video, which is a plain download of it: the merged
// file then goes next to it, as "name [mux].mkv".
func (j *Job) Destination(dir string) (dst string, exists bool) {
	dst, earlier := j.destination(dir)
	return cmp.Or(earlier, dst), earlier != ""
}

// destination is Destination with both paths: the one to write, which may
// have crcMark in it, and that of the earlier result, if any.
func (j *Job) destination(dir string) (dst, earlier string) {
	plain := paths.LocalPath(dir, j.Rel)
	dst = plain
	for n := 1; ; n++ {
		there := writtenAs(dst)
		if !slices.ContainsFunc(there, j.isSource) {
			if len(there) > 0 {
				earlier = there[0]
			}
			return dst, earlier
		}
		dst = strings.TrimSuffix(plain, ".mkv") + " [mux].mkv"
		if n > 1 {
			dst = strings.TrimSuffix(plain, ".mkv") + fmt.Sprintf(" [mux %d].mkv", n)
		}
	}
}

func (j *Job) isSource(dst string) bool {
	st, err := os.Stat(dst)
	if err != nil {
		return false
	}
	if st.Size() == j.pair.video.item.Size {
		return true
	}
	for _, f := range j.files() {
		if f.item.Source != player.SourceLocal {
			continue
		}
		if src, err := os.Stat(filepath.FromSlash(f.item.Path)); err == nil && os.SameFile(src, st) {
			return true
		}
	}
	return false
}

// saveCovers puts the cover of each anime next to its episodes.
func (p *Plan) saveCovers(ctx context.Context, dir string) {
	if !p.opts.IncludeCovers || ctx.Err() != nil {
		return
	}
	for _, it := range p.withCovers(ctx, paths.Plan{}).Items {
		dst := paths.LocalPath(dir, it.RelPath)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		if _, err := os.Stat(filepath.Dir(dst)); err != nil {
			continue // nothing was merged there
		}
		_ = os.WriteFile(dst, it.CoverData, 0o644)
	}
}

func (p *Plan) withCovers(ctx context.Context, plan paths.Plan) paths.Plan {
	if !p.opts.IncludeCovers {
		return plan
	}
	var roots []string
	for _, j := range p.Jobs {
		if root, _, ok := strings.Cut(j.Rel, "/"); ok {
			roots = append(roots, root)
		}
	}
	return transfer.AttachExtrasForRoots(ctx, plan, roots, nil, transfer.PlanExtrasOptions{
		Catalog:       p.opts.Catalog,
		IncludeCovers: true,
	})
}

// layout is the upload plan of the jobs, without contents yet.
func (p *Plan) layout() paths.Plan {
	plan := paths.Plan{CommonDirPath: p.common}
	for i, j := range p.Jobs {
		root, _, _ := strings.Cut(j.Rel, "/")
		if i == 0 {
			plan.CommonDirName = root
		} else if !strings.EqualFold(root, plan.CommonDirName) {
			plan.CommonDirName = ""
		}
		plan.Items = append(plan.Items, paths.PlannedItem{RemotePath: j.Rel, RelPath: j.Rel})
	}
	if plan.CommonDirName == "" {
		plan.CommonDirPath = ""
	}
	return plan
}

// UploadTarget is the container Stream would create on the remote.
func (p *Plan) UploadTarget(opts transfer.StreamOptions) string {
	_, target := transfer.ResolveRemoteTarget(opts, p.layout())
	return target
}

// FindUploaded returns the container Stream would upload to, if it is
// already on the remote.
func (p *Plan) FindUploaded(ctx context.Context, opts transfer.StreamOptions) (*archive.RemoteEntry, error) {
	return archive.FindExisting(ctx, p.layout(), opts)
}

// CompareUploaded reads container, which FindUploaded returned.
func (p *Plan) CompareUploaded(ctx context.Context, container archive.RemoteEntry, opts transfer.StreamOptions) (*archive.Comparison, error) {
	return archive.Compare(ctx, p.layout(), container, opts)
}

// UploadedAs returns the path of an earlier result of the job in a
// container, or "".
func (j *Job) UploadedAs(idx *archive.ArchiveIndex) string {
	want := strings.ToLower(path.Dir(j.Rel))
	for _, e := range idx.Entries {
		if !e.IsDir && strings.ToLower(path.Dir(e.Path)) == want && sealedAs(path.Base(j.Rel), path.Base(e.Path)) {
			return e.Path
		}
	}
	return ""
}

// CheckSpace compares room, what fits in TempDir, with what merging every
// episode before the upload takes. The error is for a disk that clearly can't
// hold them, the warning for one that might not. Episodes that uploaded, the
// container they are to be added to, has already don't count.
func (p *Plan) CheckSpace(room transfer.Room, tempRemote string, uploaded *archive.ArchiveIndex) (warning string, err error) {
	jobs := p.Jobs
	if uploaded != nil {
		jobs = slices.DeleteFunc(slices.Clone(jobs), func(j *Job) bool { return j.UploadedAs(uploaded) != "" })
	}
	return checkTemp(jobs, room, p.tmpDir, tempRemote != "")
}

func checkTemp(jobs []*Job, room transfer.Room, dir string, onRemote bool) (warning string, err error) {
	need, largest, torrents := sizes(jobs)
	hint := "; temp_remote (--temp-remote) guarda os episódios prontos no remoto, e temp_dir (--temp-dir) muda de disco"
	if onRemote {
		need = largest
		hint = "; temp_dir (--temp-dir) muda de disco"
	}
	return checkSpace(need+torrents, room, "temporários em "+dir, hint)
}

// CheckDownload does the same for the episodes that Download has still to
// merge. room is what fits in its DestDir.
func (p *Plan) CheckDownload(room transfer.Room, opts DownloadOptions) (warning string, err error) {
	return checkSpace(p.DownloadBytes(opts), room, "em "+opts.DestDir, "")
}

// DownloadBytes is about how much Download has still to write.
func (p *Plan) DownloadBytes(opts DownloadOptions) int64 {
	need, _, torrents := sizes(slices.DeleteFunc(slices.Clone(p.Jobs), func(j *Job) bool {
		_, earlier := j.destination(opts.DestDir)
		return j.Err != nil || earlier != "" && !opts.Force
	}))
	return need + torrents
}

// sizes tells about how large the merged episodes get, all of them and the
// largest, and what the torrents of one take: a torrent is fetched to disk
// before it can be read.
func sizes(jobs []*Job) (all, largest, torrents int64) {
	for _, j := range jobs {
		size := j.pair.video.item.Size
		all += size
		largest = max(largest, size)
		var staged int64
		for _, f := range j.reads() {
			if f.item.Source == player.SourceTorrent {
				staged += f.item.Size
			}
		}
		torrents = max(torrents, staged)
	}
	return all, largest, torrents
}

func checkSpace(need int64, room transfer.Room, where, hint string) (warning string, err error) {
	msg := fmt.Sprintf("a mesclagem pede cerca de %s %s e %s%s", transfer.FormatBytes(need), where, room, hint)
	switch {
	case !room.Fits(need / 2): // dropped audio tracks can shrink an episode, not this much
		return "", errors.New("não cabe: " + msg)
	case !room.Fits(need + need/20):
		return "talvez não caiba: " + msg, nil
	}
	return "", nil
}

// StreamOptions configures Plan.Stream.
type StreamOptions struct {
	transfer.StreamOptions
	IfExists   archive.IfExists
	TempRemote string // rclone folder for the merged episodes until the upload
}

// Stream merges the jobs and uploads them as one encrypted container. The
// upload has to state its exact size first, so all episodes are merged before
// it starts: in the temporary folder, or one by one into TempRemote when set.
// Any episode that fails stops everything before the upload. Episodes that a
// container on the remote already has are not merged again to be added to it.
func (p *Plan) Stream(ctx context.Context, opts StreamOptions) (transfer.StreamResult, error) {
	started := time.Now()
	tracker := trackerOr(opts.Tracker, "Mux")
	opts.Tracker = tracker
	fail := func(err error) (transfer.StreamResult, error) {
		return transfer.StreamResult{}, stop(tracker, err)
	}
	if err := opts.Check(); err != nil {
		return fail(err)
	}
	if len(p.Jobs) == 0 {
		return fail(errors.New("nenhum episódio para mesclar"))
	}
	for _, j := range p.Jobs {
		if j.Err != nil {
			return fail(fmt.Errorf("%s: %w", j.Rel, j.Err))
		}
	}

	// Looked up now, hours before the upload looks again.
	container, err := p.FindUploaded(ctx, opts.StreamOptions)
	if err != nil {
		return fail(err)
	}
	var uploaded *archive.ArchiveIndex
	switch {
	case container == nil:
	case opts.IfExists == archive.IfExistsSkip:
		return archive.SkipUpload(*container, tracker), nil
	case opts.IfExists != archive.IfExistsReplace:
		c, err := p.CompareUploaded(ctx, *container, opts.StreamOptions)
		if err != nil {
			return fail(err)
		}
		uploaded = c.Index
	}

	scratch, err := transfer.NewRcloneScratchSession(opts.TempRemote, opts.RcloneBin, opts.RcloneFlags, opts.DriveChunkSize, tracker)
	if err != nil {
		return fail(err)
	}
	defer scratch.Cleanup()

	plan := p.layout()
	items := plan.Items[:0]
	present := 0
	jobs := p.start(tracker, len(p.Jobs))
	for i, j := range jobs {
		if err := waitTurn(ctx, tracker); err != nil {
			return fail(err)
		}
		if uploaded != nil {
			if earlier := j.UploadedAs(uploaded); earlier != "" {
				present++
				p.finish(j, tracker, "pulado", "")
				tracker.RenameFile(j.Rel, earlier)
				continue
			}
		}
		out := filepath.Join(p.tmpDir, fmt.Sprintf("mux-%d.mkv", i))
		var it paths.PlannedItem
		err := p.merge(ctx, j, out, tracker)
		rel := j.Rel
		if err == nil {
			rel, err = seal(ctx, rel, out, tracker)
		}
		if err == nil {
			it.RemotePath, it.RelPath, it.LocalPath = rel, rel, out
			it.Size, err = fileSize(out)
		}
		if err == nil && scratch != nil {
			var open func(context.Context) (io.ReadCloser, error)
			it.Size, open, err = scratch.StageEncodedFile(ctx, out, fmt.Sprintf("mux-%d.mkv", i), rel)
			it.LocalPath, it.OpenStream = "", open
		}
		if err != nil {
			if ctx.Err() != nil {
				err = ctx.Err()
			} else {
				err = fmt.Errorf("%s: %w (nada foi enviado)", j.Rel, err)
			}
			return fail(err)
		}
		p.finish(j, tracker, "ok", "")
		tracker.RenameFile(j.Rel, rel)
		items = append(items, it)
	}
	plan.Items = items
	if len(items) == 0 {
		tracker.SetStage(transfer.StageDone, fmt.Sprintf("Nada a enviar: %s já tem os %d episódio(s)", container.Name, present))
		return transfer.StreamResult{
			RemoteTarget:  container.RemotePath,
			ContainerName: container.Name,
			AddedTo:       container.RemotePath,
			FilesPresent:  present,
			Skipped:       true,
			Duration:      time.Since(started),
		}, nil
	}
	if container != nil {
		opts.Target = container.RemotePath // the episodes left may suggest another
	}
	plan = p.withCovers(ctx, plan)
	paths.SortPlanned(plan.Items)
	res, err := archive.Upload(ctx, nil, plan, opts.StreamOptions, opts.IfExists)
	res.Duration = time.Since(started)
	if present > 0 && err == nil {
		res.FilesPresent += present
		archive.ReportAdded(res, tracker)
	}
	return res, err
}

func fileSize(p string) (int64, error) {
	st, err := os.Stat(p)
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

// start shows the jobs that can run in tracker, and returns them.
func (p *Plan) start(tracker *transfer.Tracker, total int) []*Job {
	var (
		jobs  []*Job
		names []string
		sizes []int64
	)
	for _, j := range p.Jobs {
		if j.Err == nil {
			jobs = append(jobs, j)
			names = append(names, j.Rel)
			sizes = append(sizes, j.Size())
		}
	}
	tracker.InitFiles(names, sizes)
	tracker.SetStage(transfer.StageRunning, fmt.Sprintf("Mesclando %d de %d episódio(s)...", len(jobs), total))
	return jobs
}

// merge runs the merge of j into dst, once more if a source broke off: what
// already dropped a connection for good is often back a moment later.
func (p *Plan) merge(ctx context.Context, j *Job, dst string, tracker *transfer.Tracker) error {
	size := j.Size()
	var counted int64
	progress := func(frac float64) {
		if done := int64(frac * float64(size)); done > counted {
			tracker.AddBytes(done - counted)
			counted = done
			tracker.UpdateFile(j.Rel, done, size, "baixando", "")
		}
	}
	tracker.UpdateFile(j.Rel, 0, size, "baixando", "")
	err := transfer.MuxFile(ctx, p.opts.FFmpegBin, j.spec, dst, tracker, j.Rel, progress)
	if errors.Is(err, transfer.ErrMergeSource) && ctx.Err() == nil {
		tracker.SetActivity("Uma fonte falhou; tentando de novo: " + j.pair.video.name())
		err = transfer.MuxFile(ctx, p.opts.FFmpegBin, j.spec, dst, tracker, j.Rel, progress)
	}
	if err == nil {
		tracker.AddBytes(size - counted)
	}
	if err != nil && ctx.Err() == nil {
		for _, s := range p.sessions {
			if why := s.Stats().Trouble; why != "" { // ffmpeg only knows that it can't read
				return fmt.Errorf("%w: %s", err, why)
			}
		}
	}
	return err
}

func (p *Plan) finish(j *Job, tracker *transfer.Tracker, status, errMsg string) {
	size := j.Size()
	if status == "pulado" {
		tracker.AddPresent(size)
	}
	tracker.UpdateFile(j.Rel, size, size, status, errMsg)
	tracker.IncDoneFiles()
	p.release(j)
}

func trackerOr(t *transfer.Tracker, title string) *transfer.Tracker {
	if t == nil {
		return transfer.NewTracker(title, nil)
	}
	return t
}

func waitTurn(ctx context.Context, tracker *transfer.Tracker) error {
	if !tracker.WaitIfPaused(ctx.Done()) || ctx.Err() != nil {
		return context.Canceled
	}
	return nil
}

func stop(tracker *transfer.Tracker, err error) error {
	if errors.Is(err, context.Canceled) {
		tracker.SetStage(transfer.StageCancelled, "Mesclagem cancelada")
	} else {
		tracker.SetError(err)
	}
	return err
}

// Pairs describes each job's sources, in job order.
func (p *Plan) Pairs() []PairInfo {
	out := make([]PairInfo, 0, len(p.Jobs))
	for _, j := range p.Jobs {
		info := PairInfo{Rel: j.Rel, Episode: j.pair.video.key.String(), Video: j.pair.video.item.Title}
		for _, f := range j.pair.audio {
			info.Audio = append(info.Audio, f.item.Title)
		}
		for _, f := range j.pair.subs {
			info.Subs = append(info.Subs, f.item.Title)
		}
		out = append(out, info)
	}
	return out
}

// PairInfo names the files one episode is merged from. Audio and Subs are
// empty where the video's own tracks are kept.
type PairInfo struct {
	Rel     string
	Episode string // "S01E05", or "" when the video's name gives none
	Video   string
	Audio   []string
	Subs    []string
}

// Tracks describes the job's output tracks, in short.
func (j *Job) Tracks() string {
	var parts []string
	if video := j.info[j.pair.video].Video; len(video) > 0 {
		v := video[0]
		parts = append(parts, strings.TrimSpace(fmt.Sprintf("vídeo %s %s", v.Codec, resolution(v))))
	}
	for i, t := range j.tracks {
		lang := t.lang
		if lang == "" {
			lang = "?"
		}
		s := kindName(t.kind) + " " + lang
		if t.title != "" && slices.ContainsFunc(j.tracks, func(o foundTrack) bool {
			return o.kind == t.kind && o.lang == t.lang && (o.from != t.from || o.index != t.index)
		}) {
			s += " “" + t.title + "”" // what tells them apart
		}
		s += " " + t.codec
		if t.from == j.pair.video {
			s += " (do vídeo)"
		}
		if i < len(j.spec.Tracks) && !t.synced { // measured delays: see Sync
			if d := j.spec.Inputs[j.spec.Tracks[i].Input].Delay; d != 0 {
				s += fmt.Sprintf(" %+d ms", d.Milliseconds())
			}
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " · ")
}

func resolution(v inspect.VideoStream) string {
	if v.Height <= 0 {
		return ""
	}
	return fmt.Sprintf("%dp", v.Height)
}
