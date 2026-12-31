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
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/traffic"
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
	Songs   int   // files of the OST that are there
	OSTErr  error // why there aren't more
}

// Download merges every job into DestDir, one at a time. An episode that
// fails does not stop the others: it is listed in Result.Failed. The error is
// for what stops them all, like a full disk.
func (p *Plan) Download(ctx context.Context, opts DownloadOptions) (Result, error) {
	var res Result
	tracker := trackerOr(opts.Tracker, "Mux")
	p.settle(func(rel string) bool { return len(writtenAs(paths.LocalPath(opts.DestDir, rel))) > 0 })
	p.FindOST(ctx, tracker.SetActivity)
	jobs := p.start(tracker, p.songsOf(p.Jobs))
	var there []*Job
	for _, j := range p.Jobs {
		if j.Err != nil {
			res.Failed = append(res.Failed, Failure{Name: j.Rel, Err: j.Err, Known: true})
			p.release(j)
		}
	}
	batch := p.downloadBatch(opts)
	noRoom := func() error {
		need, _ := batch.Need()
		return &transfer.NoRoomError{Dir: opts.DestDir, Need: need, Room: transfer.RoomAt(opts.DestDir), Begun: len(res.Files) > 0}
	}
	for _, j := range jobs {
		if err := waitTurn(ctx, tracker); err != nil {
			return res, stop(tracker, err)
		}
		dst, earlier := j.destination(opts.DestDir)
		if earlier != "" && !opts.Force {
			there = append(there, j)
			res.Skipped = append(res.Skipped, earlier)
			p.finish(j, tracker, "skipped", "")
			tracker.RenameFile(j.Rel, path.Join(path.Dir(j.Rel), filepath.Base(earlier)))
			continue
		}
		part := dst + ".part"
		batch.Next().There = j.onDisk
		var err error
		if !transfer.RoomAt(opts.DestDir).Fits(batch.Expect()) {
			err = noRoom()
		} else {
			warning, _ := batch.Check() // the first ones are of use without the rest
			tracker.Caution(warning)
			err = p.merge(ctx, j, part, tracker)
		}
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
			if full := (*transfer.NoRoomError)(nil); errors.As(err, &full) {
				err = noRoom()
			}
			res.Failed = append(res.Failed, Failure{Name: j.Rel, Err: err})
			p.finish(j, tracker, "error", err.Error())
			if transfer.IsNoSpaceError(err) {
				return res, stop(tracker, err)
			}
			batch.Leave()
			continue
		}
		size, _ := fileSize(dst)
		batch.Made(size)
		res.Bytes += size
		there = append(there, j)
		res.Files = append(res.Files, dst)
		p.finish(j, tracker, "ok", "")
		tracker.RenameFile(j.Rel, path.Join(path.Dir(j.Rel), filepath.Base(dst)))
	}
	if res.Songs, res.OSTErr = p.saveOST(ctx, opts.DestDir, there, tracker); ctx.Err() != nil {
		return res, stop(tracker, ctx.Err())
	} else if res.OSTErr != nil {
		tracker.Warn(i18n.F("Not all of the OST came: %s", res.OSTErr))
	}
	p.saveCovers(ctx, opts.DestDir)
	done := i18n.F("%d episode(s) merged", len(res.Files))
	if n := len(res.Skipped); n > 0 {
		done += i18n.F(", %d already there", n)
	}
	if res.Songs > 0 {
		done += i18n.F(", with %d file(s) of the OST", res.Songs)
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
	for i, rel := range j.names() {
		d, e := j.destinationAt(dir, rel)
		if e != "" {
			return d, e
		}
		if i == 0 {
			dst = d
		}
	}
	return dst, ""
}

func (j *Job) destinationAt(dir, rel string) (dst, earlier string) {
	plain := paths.LocalPath(dir, rel)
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

// saveCovers puts the cover of each anime next to its episodes, and those that
// the albums of its OST lack next to the songs.
func (p *Plan) saveCovers(ctx context.Context, dir string) {
	if !p.opts.IncludeCovers || ctx.Err() != nil {
		return
	}
	for _, it := range p.withCovers(ctx, p.layout(), p.songsOf(p.Jobs), dir).Items {
		dst := paths.LocalPath(dir, it.RelPath)
		if !it.IsCover || transfer.HasCover(filepath.Dir(dst)) {
			continue
		}
		_ = os.WriteFile(dst, it.CoverData, 0o644) // fails where nothing was merged: there is no folder
	}
}

// withCovers adds the covers to plan, also those of songs, which are in dir or,
// if that is "", in plan.
func (p *Plan) withCovers(ctx context.Context, plan paths.Plan, songs []paths.PlannedItem, dir string) paths.Plan {
	if !p.opts.IncludeCovers {
		return plan
	}
	opts := transfer.PlanExtrasOptions{Client: p.opts.Resolve.Client, Catalog: p.opts.Catalog, IncludeCovers: true}
	if dir != "" {
		opts.Dest = dir
		for _, it := range songs {
			opts.ItemPaths = append(opts.ItemPaths, it.RelPath)
		}
	}
	return transfer.AttachExtrasForRoots(ctx, plan, p.roots(), nil, opts)
}

// roots are the folders of the anime that are merged.
func (p *Plan) roots() (roots []string) {
	for _, j := range p.Jobs {
		if root, _, ok := strings.Cut(j.Rel, "/"); ok {
			roots = append(roots, root)
		}
	}
	return roots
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
		return plan
	}
	for _, j := range p.Jobs { // a container may be called after the folder as it was
		for _, rel := range j.names()[1:] {
			if root, _, _ := strings.Cut(rel, "/"); root != plan.CommonDirName && !slices.Contains(plan.FormerDirNames, root) {
				plan.FormerDirNames = append(plan.FormerDirNames, root)
			}
		}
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

// FindHomes finds the containers that Stream could upload to instead, when there
// is none by the name that it goes by: there the episodes take the place of the
// old ones. Those that the episodes are made from come first; of may be nil.
func (p *Plan) FindHomes(ctx context.Context, opts transfer.StreamOptions, of archive.HomesOf) []archive.Home {
	var from []string
	for _, j := range p.Jobs {
		for _, f := range j.files() {
			if f.item.Source != player.SourceArchive {
				continue
			}
			in := paths.ParseTarget(f.item.Origin).RemoteArchive
			if _, _, ok := archive.BackupRemoteOf(in); ok && !slices.Contains(from, in) {
				from = append(from, in)
			}
		}
	}
	return archive.FindHomes(ctx, p.layout(), opts, of, from, nil)
}

// CompareUploaded reads container, which FindUploaded returned.
func (p *Plan) CompareUploaded(ctx context.Context, container archive.RemoteEntry, opts transfer.StreamOptions) (*archive.Comparison, error) {
	plan := p.layout()
	plan.Items = append(plan.Items, p.songsOf(p.Jobs)...)
	return archive.Compare(ctx, plan, container, opts)
}

// batch is what merging jobs takes: in TempDir for an upload, or else in dest,
// where they stay. Torrents are fetched to TempDir before they can be read.
func (p *Plan) batch(jobs []*Job, dest string) *transfer.Batch {
	dir := cmp.Or(dest, p.tmpDir)
	oneDisk := dest == "" || transfer.SameDisk(dir, p.tmpDir)
	todo := make([]transfer.Making, len(jobs))
	for i, j := range jobs {
		todo[i].Of = j.pair.video.item.Size
		for _, f := range j.reads() {
			if oneDisk && f.item.Source == player.SourceTorrent {
				todo[i].Beside += f.item.Size
			}
		}
	}
	b := transfer.NewBatch(dir, todo)
	b.Merge, b.Final = true, dest != ""
	return b
}

// onDisk is how much of the job's torrents is there by now.
func (j *Job) onDisk() (n int64) {
	for _, f := range j.reads() {
		if f.item.OnDisk != nil {
			n += f.item.OnDisk()
		}
	}
	return n
}

// CheckSpace compares room, what fits in TempDir, with what merging every
// episode before the upload takes. The error is for a disk that clearly can't
// hold them, the warning for one that might not. Episodes that uploaded, the
// container they are to be added to, has already don't count. remotes, if any,
// is how much room those have.
func (p *Plan) CheckSpace(room transfer.Room, tempRemote string, uploaded *archive.ArchiveIndex, remotes *archive.UploadRoom) (warning string, err error) {
	b := p.uploadBatch(uploaded, tempRemote != "")
	if remotes != nil {
		b.Fits = remotes.Short
	}
	return b.CheckIn(room)
}

func (p *Plan) uploadBatch(uploaded *archive.ArchiveIndex, onRemote bool) *transfer.Batch {
	jobs := p.Jobs
	if uploaded != nil {
		jobs = slices.DeleteFunc(slices.Clone(jobs), func(j *Job) bool { return j.UploadedAs(uploaded) != "" })
	}
	b := p.batch(jobs, "")
	b.Moved = onRemote
	b.AsIs = bytesOf(p.SongsToSend(uploaded))
	return b
}

// UploadBytes is about how much Stream has to send, of what uploaded lacks.
func (p *Plan) UploadBytes(uploaded *archive.ArchiveIndex) int64 {
	b := p.uploadBatch(uploaded, false)
	_, made := b.Need()
	return made + b.AsIs
}

// AskRoom asks the remotes that Stream uses for their room, as ask does.
// container is what is there of the upload, or nil.
func (p *Plan) AskRoom(ctx context.Context, container *archive.RemoteEntry, opts StreamOptions, ask func(ctx context.Context, remote string) (archive.Space, error)) *archive.UploadRoom {
	target, replaces := archive.UploadTarget(p.layout(), container, opts.IfExists, opts.StreamOptions)
	return archive.AskUploadRoom(ctx, target, replaces, opts.TempRemote, ask)
}

// CheckDownload does the same for the episodes that Download has still to
// merge, and the OST that comes after them. room is what fits in its DestDir.
func (p *Plan) CheckDownload(room transfer.Room, opts DownloadOptions) (warning string, err error) {
	if warning, err = p.downloadBatch(opts).CheckIn(room); warning != "" || err != nil {
		return warning, err
	}
	if need := p.DownloadBytes(opts); !room.Fits(need) {
		return i18n.F("the OST may not fit whole: with it, about %s go to %s, and %s", transfer.FormatBytes(need), opts.DestDir, room), nil
	}
	return "", nil
}

// DownloadBytes is about how much Download has still to write.
func (p *Plan) DownloadBytes(opts DownloadOptions) int64 {
	most, _ := p.downloadBatch(opts).Need()
	return most + bytesOf(p.SongsToSave(opts.DestDir))
}

func (p *Plan) downloadBatch(opts DownloadOptions) *transfer.Batch {
	return p.batch(slices.DeleteFunc(slices.Clone(p.Jobs), func(j *Job) bool {
		_, earlier := j.destination(opts.DestDir)
		return j.Err != nil || earlier != "" && !opts.Force
	}), opts.DestDir)
}

// StreamOptions configures Plan.Stream.
type StreamOptions struct {
	transfer.StreamOptions
	IfExists   archive.IfExists // archive.IfExistsUpgrade is only for merges
	TempRemote string           // rclone folder for the merged episodes until the upload
}

// Stream merges the jobs and uploads them as one encrypted container. The
// upload has to state its exact size first, so all episodes are merged before
// it starts: in the temporary folder, or one by one into TempRemote when set.
// Any episode that fails stops everything before the upload. Episodes that a
// container on the remote already has are not merged again to be added to it.
// With archive.IfExistsUpgrade they then take the place of their older versions
// in there (upgrade.go).
func (p *Plan) Stream(ctx context.Context, opts StreamOptions) (transfer.StreamResult, error) {
	started := time.Now()
	tracker := trackerOr(opts.Tracker, "Mux")
	tracker.CountAs(transfer.WaySent)
	opts.Tracker = tracker
	fail := func(err error) (transfer.StreamResult, error) {
		return transfer.StreamResult{}, stop(tracker, err)
	}
	if err := opts.Check(); err != nil {
		return fail(err)
	}
	if len(p.Jobs) == 0 {
		return fail(i18n.Error("no episode to merge"))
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
	var older []crypto.TarEntryMeta
	var old map[*Job][]crypto.TarEntryMeta
	made := make(map[*Job]crypto.TarEntryMeta)
	switch {
	case container == nil:
		if opts.OnNew != nil {
			opts.OnNew(p.layout(), opts.StreamOptions)
			opts.OnNew = nil // or it would be told again once all is merged
		}
	case opts.IfExists == archive.IfExistsSkip:
		return archive.SkipUpload(*container, tracker), nil
	case opts.IfExists != archive.IfExistsReplace:
		c, err := p.CompareUploaded(ctx, *container, opts.StreamOptions)
		if err != nil {
			return fail(err)
		}
		uploaded = c.Index
		p.settle(func(rel string) bool {
			return slices.ContainsFunc(uploaded.Entries, func(e crypto.TarEntryMeta) bool { return !e.IsDir && isResult(e.Path, rel) })
		})
		if opts.IfExists == archive.IfExistsUpgrade {
			var warning string
			old, warning = p.Outdated(ctx, uploaded)
			older = p.giveWay(old)
			if warning != "" {
				tracker.Warn(warning)
			}
		}
	}

	scratch, err := transfer.NewRcloneScratchSession(opts.TempRemote, opts.RcloneBin, opts.RcloneFlags, opts.DriveChunkSize, tracker)
	if err != nil {
		return fail(err)
	}
	defer scratch.Cleanup()

	p.FindOST(ctx, tracker.SetActivity)
	if err := p.missingOST(); err != nil {
		transfer.WarnOfOST(tracker)(err)
	}
	plan := p.layout()
	target, replaces := archive.UploadTarget(plan, container, opts.IfExists, opts.StreamOptions)
	batch := p.uploadBatch(uploaded, scratch != nil)
	batch.Fits = archive.FitsRemotes(ctx, target, replaces, opts.TempRemote, opts.StreamOptions)
	items := plan.Items[:0]
	present := 0
	jobs := p.start(tracker, nil)
	for i, j := range jobs {
		if err := waitTurn(ctx, tracker); err != nil {
			return fail(err)
		}
		if uploaded != nil {
			if earlier := j.UploadedAs(uploaded); earlier != "" {
				present++
				p.finish(j, tracker, "skipped", "")
				tracker.RenameFile(j.Rel, earlier)
				for _, e := range uploaded.Entries {
					if e.Path == earlier {
						made[j] = e
					}
				}
				continue
			}
		}
		batch.Next().There = j.onDisk
		if err := batch.Watch(tracker); err != nil {
			return fail(i18n.Errorf("%w (nothing was sent)", err))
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
				err = i18n.Errorf("%s: %w (nothing was sent)", j.Rel, err)
			}
			return fail(err)
		}
		p.finish(j, tracker, "ok", "")
		tracker.RenameFile(j.Rel, rel)
		items = append(items, it)
		made[j] = crypto.TarEntryMeta{Path: rel, Size: it.Size}
		batch.Made(it.Size)
	}
	tracker.Caution("")
	plan.Items = items
	done := func() {
		if opts.IfExists == archive.IfExistsUpgrade {
			p.noteReplaced(made, old)
		}
	}
	if len(items) == 0 && len(p.SongsToSend(uploaded)) == 0 {
		res := transfer.StreamResult{
			RemoteTarget:  container.RemotePath,
			ContainerName: container.Name,
			AddedTo:       container.RemotePath,
			FilesPresent:  present,
			Skipped:       true,
		}
		taken := archive.TakeOut(ctx, *container, older, opts.StreamOptions, &res)
		res.Duration = time.Since(started)
		tracker.SetStage(transfer.StageDone, i18n.F("Nothing to send: %s already has the %d episode(s)", container.Name, present)+taken)
		done()
		return res, nil
	}
	if container != nil {
		opts.Target = container.Place() // the episodes left may suggest another
	}
	plan.Items = append(plan.Items, p.songsOf(p.Jobs)...)
	plan = p.withCovers(ctx, plan, nil, "")
	paths.SortPlanned(plan.Items)
	var res transfer.StreamResult
	if opts.IfExists == archive.IfExistsUpgrade {
		res, err = archive.Upgrade(ctx, p.opts.Resolve.Client, plan, opts.StreamOptions, older)
	} else {
		res, err = archive.Upload(ctx, p.opts.Resolve.Client, plan, opts.StreamOptions, opts.IfExists)
	}
	res.Duration = time.Since(started)
	if err == nil {
		done()
	}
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

// start shows the jobs that can run in tracker, and the songs that come after
// them, and returns the jobs.
func (p *Plan) start(tracker *transfer.Tracker, songs []paths.PlannedItem) []*Job {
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
	for _, it := range songs {
		names, sizes = append(names, it.RelPath), append(sizes, it.Size)
	}
	tracker.InitFiles(names, sizes)
	tracker.SetStage(transfer.StageRunning, i18n.F("Merging %d of %d episode(s)...", len(jobs), len(p.Jobs)))
	return jobs
}

// merge runs the merge of j into dst, once more if a source broke off: what
// already dropped a connection for good is often back a moment later.
func (p *Plan) merge(ctx context.Context, j *Job, dst string, tracker *transfer.Tracker) error {
	p.merging.Store(traffic.IsTransfer(ctx))
	p.begun.Store(true)
	size := j.Size()
	var counted int64
	count := tracker.AddBytes
	if j.pair.video.item.Source == player.SourceLocal {
		count = tracker.AddLocal
	}
	progress := func(frac float64) {
		if done := int64(frac * float64(size)); done > counted {
			count(done - counted)
			counted = done
			tracker.UpdateFile(j.Rel, done, size, "running", "")
		}
	}
	tracker.UpdateFile(j.Rel, 0, size, "running", "")
	err := transfer.MuxFile(ctx, p.opts.FFmpegBin, j.spec, dst, tracker, j.Rel, progress)
	if errors.Is(err, transfer.ErrMergeSource) && ctx.Err() == nil {
		tracker.SetActivity(i18n.F("A source failed; trying again: %s", j.pair.video.name()))
		err = transfer.MuxFile(ctx, p.opts.FFmpegBin, j.spec, dst, tracker, j.Rel, progress)
	}
	if err == nil {
		count(size - counted)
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
	if status == "skipped" {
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
		tracker.SetStage(transfer.StageCancelled, i18n.T("Merge cancelled"))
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
		parts = append(parts, strings.TrimSpace(i18n.F("video %s %s", v.Codec, resolution(v))))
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
			s += i18n.T(" (of the video)")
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
