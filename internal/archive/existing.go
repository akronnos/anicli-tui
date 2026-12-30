package archive

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/filelock"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/once"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// IfExists is what an upload does when its container is already on the remote.
type IfExists string

const (
	// IfExistsAdd uploads only what the container lacks, as a new part of it.
	// Nothing on the remote is touched. It is the default.
	IfExistsAdd IfExists = "add"
	// IfExistsReplace uploads everything over the container.
	IfExistsReplace IfExists = "replace"
	// IfExistsSkip uploads nothing.
	IfExistsSkip IfExists = "skip"
	// IfExistsUpgrade is IfExistsAdd, and then what is new takes the place of
	// the older versions of it that the container has. It is the default of
	// merges, and only for them: they know which those are (Upgrade). To Upload
	// it is IfExistsAdd.
	IfExistsUpgrade IfExists = "upgrade"
)

// ParseIfExists reads an IfExists, of a merge or of another upload; empty is
// the default.
func ParseIfExists(s string, merge bool) (IfExists, error) {
	switch v := IfExists(s); {
	case s == "" && merge:
		return IfExistsUpgrade, nil
	case s == "":
		return IfExistsAdd, nil
	case v == IfExistsAdd, v == IfExistsReplace, v == IfExistsSkip, v == IfExistsUpgrade && merge:
		return v, nil
	case v == IfExistsUpgrade:
		return "", i18n.Error("upgrade is only for merges (mux stream)")
	case merge:
		return "", i18n.Errorf("%q isn't upgrade, add, replace or skip", s)
	}
	return "", i18n.Errorf("%q isn't add, replace or skip", s)
}

// FindExisting returns the container plan would go to, with its parts, if it
// is already on the remote, or on another of the backup's, in its place or
// where earlier versions put it. Not being able to look is an error: it must
// not pass for "not there".
//
// Parts may be there without it, as when what replaced it arrived damaged. They
// are the container then, at the RemotePath of the first: they would hide what
// a new one has. Upload gives that one the name of the container.
func FindExisting(ctx context.Context, plan paths.Plan, opts transfer.StreamOptions) (*RemoteEntry, error) {
	candidates := transfer.ContainerCandidates(opts, plan)
	type listing struct {
		entries []RemoteEntry
		err     error
	}
	listings := make(map[string]chan listing)
	for _, c := range candidates {
		dir, _ := SplitRemoteParent(c)
		if listings[dir] != nil {
			continue
		}
		ch := make(chan listing, 1)
		listings[dir] = ch
		go func() {
			entries, err := once.Do(ctx, "existing "+dir, isNotFound, func() ([]RemoteEntry, error) {
				return ListRemote(ctx, ListOptions{RemoteDir: dir, RcloneBin: opts.RcloneBin, RcloneFlags: opts.RcloneFlags, Fresh: true})
			})
			ch <- listing{entries, err}
		}()
	}
	found := make(map[string]RemoteEntry)
	for dir, ch := range listings {
		l := <-ch
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if p := (*PartialError)(nil); errors.As(l.err, &p) {
			return nil, i18n.Errorf("couldn't see what is there already: %w (if you don't use that remote any more, take it off the backup: `anicli remotes rm %s`)", p, p.Remotes[0])
		}
		if l.err != nil && !isNotFound(l.err) {
			return nil, i18n.Errorf("couldn't see what is already in %s: %w", dir, l.err)
		}
		for _, e := range l.entries {
			if e.IsDir {
				continue
			}
			found[e.RemotePath] = e
			for _, part := range e.Parts {
				found[part.RemotePath] = e
			}
		}
	}
	for _, c := range candidates {
		for _, p := range onEachRemote(c) {
			if e, ok := found[p]; ok {
				return &e, nil
			}
		}
	}
	for _, c := range candidates {
		var left []RemoteEntry
		for _, e := range found {
			dir, name := SplitRemoteParent(e.RemotePath)
			if whole, n := paths.SplitContainerPart(name); n > 1 && slices.Contains(onEachRemote(c), transfer.JoinRclonePath(dir, whole)) {
				left = append(left, e)
			}
		}
		if len(left) > 0 {
			slices.SortFunc(left, func(a, b RemoteEntry) int {
				return cmp.Or(partNumber(a)-partNumber(b), strings.Compare(a.RemotePath, b.RemotePath))
			})
			first := left[0]
			_, first.Name = SplitRemoteParent(c)
			first.Parts = left[1:]
			return &first, nil
		}
	}
	return nil, nil
}

// Place is where the container belongs, which it isn't if only parts of it are
// left.
func (e RemoteEntry) Place() string {
	dir, name := SplitRemoteParent(e.RemotePath)
	if name == e.Name {
		return e.RemotePath
	}
	return transfer.JoinRclonePath(dir, e.Name)
}

// isNotFound reports whether err is rclone saying that a folder or file does
// not exist, which it does with exit codes of their own.
func isNotFound(err error) bool {
	var ee *exec.ExitError
	return errors.Is(err, errRemoteNotFound) || errors.As(err, &ee) && (ee.ExitCode() == 3 || ee.ExitCode() == 4)
}

// Comparison is how the files of an upload compare with those of the
// container that is already there.
type Comparison struct {
	Container RemoteEntry
	Index     *ArchiveIndex
	Missing   []paths.PlannedItem // what the container lacks, or has in another size
	Changed   int                 // how many of Missing it has in another size
	Present   int                 // files it already has
	Lost      []string            // files only it has, which a replacement would drop
	Covers    int                 // covers it lacks, when that is all: they wait for something to go with
}

// New is the number of files the container lacks.
func (c *Comparison) New() int { return len(c.Missing) - c.Changed }

// Compare reads container and compares it with plan.
func Compare(ctx context.Context, plan paths.Plan, container RemoteEntry, opts transfer.StreamOptions) (*Comparison, error) {
	idx, err := once.Do(ctx, "index "+container.RemotePath+" "+opts.Password, nil, func() (*ArchiveIndex, error) {
		return peekWithParts(ctx, container.RemotePath, PeekOptions{
			Password:    opts.Password,
			RcloneBin:   opts.RcloneBin,
			RcloneFlags: opts.RcloneFlags,
			KnownSize:   container.Size,
		}, func() (RemoteEntry, error) { return container, nil })
	})
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, crypto.ErrInvalidPadding), errors.Is(err, crypto.ErrInvalidHeader):
		return nil, i18n.Errorf("%s is already on the remote and can't be opened with this password, or is incomplete: use its password, another container name, or replace it", container.Name)
	case err != nil:
		return nil, i18n.Errorf("read %s, which is already on the remote: %w", container.Name, err)
	}
	return compare(plan, container, idx, opts.Reencode.Enabled), nil
}

func compare(plan paths.Plan, container RemoteEntry, idx *ArchiveIndex, reencode bool) *Comparison {
	c := &Comparison{Container: container, Index: idx}
	files := make(map[string]int64)
	came := make(map[string]int64) // those that were moved in there, by the path they came with
	dirs := make(map[string]bool)
	for _, e := range idx.Entries {
		note := func(p string, in map[string]int64) {
			key := entryKey(p)
			if e.IsDir {
				dirs[key] = true
			} else {
				in[key] = e.Size
			}
			for d := path.Dir(key); d != "." && !dirs[d]; d = path.Dir(d) {
				dirs[d] = true
			}
		}
		if note(e.Path, files); e.Was != "" {
			note(e.Was, came)
		}
	}
	plan.Items = paths.Settled(plan.Items, func(p string) bool {
		for _, key := range []string{entryKey(p), entryKey(transfer.ReencodeOutputRelPath(p))} {
			_, there := files[key]
			_, moved := came[key]
			if there || moved {
				return true
			}
		}
		return false
	})
	sent := make(map[string]bool)
	for _, it := range plan.Items {
		key := entryKey(it.RelPath)
		sent[key] = true
		if it.IsDir {
			if !dirs[key] {
				c.Missing = append(c.Missing, it)
			}
			continue
		}
		size, there := files[key]
		sizeMatters := it.Size > 0 && !it.IsCover
		if !there {
			if size, there = came[key]; there && sizeMatters && size != it.Size { // another file: the one that was moved stays
				there = false
			}
		}
		if reencode && transfer.IsVideoFile(it.RelPath) {
			// Only the name tells: the size will be another once encoded.
			encoded := entryKey(transfer.ReencodeOutputRelPath(it.RelPath))
			sent[encoded] = true
			_, encodedThere := files[encoded]
			_, cameEncoded := came[encoded]
			there, sizeMatters = there || encodedThere || cameEncoded, false
		}
		switch {
		case !there:
			c.Missing = append(c.Missing, it)
		case sizeMatters && size != it.Size:
			c.Missing = append(c.Missing, it)
			c.Changed++
		default:
			c.Present++
		}
	}
	for _, e := range idx.Entries {
		if !e.IsDir && !sent[entryKey(e.Path)] && !(e.Was != "" && sent[entryKey(e.Was)]) {
			c.Lost = append(c.Lost, e.Path)
		}
	}
	if !slices.ContainsFunc(c.Missing, func(it paths.PlannedItem) bool { return !it.IsCover }) { // they would make a part
		c.Covers, c.Missing = len(c.Missing), nil
	}
	return c
}

// Lacks are those of files that idx doesn't have, or has in another size.
func (idx *ArchiveIndex) Lacks(files []paths.PlannedItem) []paths.PlannedItem {
	return compare(paths.Plan{Items: files}, RemoteEntry{}, idx, false).Missing
}

// Upload streams plan to the remote as transfer.StreamToRemote does, minding
// a container that is already there.
func Upload(ctx context.Context, client *anitsu.Client, plan paths.Plan, opts transfer.StreamOptions, ifExists IfExists) (transfer.StreamResult, error) {
	return upload(ctx, client, plan, opts, ifExists, nil)
}

// upload is Upload, or Upgrade when there are older versions.
func upload(ctx context.Context, client *anitsu.Client, plan paths.Plan, opts transfer.StreamOptions, ifExists IfExists, older []crypto.TarEntryMeta) (transfer.StreamResult, error) {
	started := time.Now()
	name, target := transfer.ResolveRemoteTarget(opts, plan)
	if opts.Tracker == nil {
		opts.Tracker = transfer.NewTracker(name, nil)
	}
	tracker := opts.Tracker
	fail := func(err error) (transfer.StreamResult, error) {
		if errors.Is(err, context.Canceled) {
			tracker.SetStage(transfer.StageCancelled, i18n.T("Stream cancelled"))
		} else {
			tracker.SetError(err)
		}
		return transfer.StreamResult{}, err
	}
	if len(plan.Items) == 0 {
		return fail(i18n.Error("no file to stream"))
	}
	if err := opts.Check(); err != nil {
		return fail(err)
	}

	unlock, err := lockContainer(ctx, target, func() {
		tracker.SetStage(transfer.StageScanning, i18n.F("Waiting for another upload to %s to end…", name))
	})
	if err != nil {
		return fail(err)
	}
	defer unlock()

	tracker.SetStage(transfer.StageScanning, i18n.F("Looking for %s on the remote…", name))
	container, err := FindExisting(ctx, plan, opts)
	if err != nil {
		return fail(err)
	}
	if container != nil && container.Place() != container.RemotePath {
		part := path.Base(container.RemotePath)
		if err := runRcloneSimple(ctx, opts.RcloneBin, opts.RcloneFlags, "moveto", "--immutable", container.RemotePath, container.Place()); err != nil {
			return fail(i18n.Errorf("%s was left without %s, and one couldn't be put in the other's place: %w", part, container.Name, err))
		}
		container.RemotePath = container.Place()
		tracker.Warn(i18n.F("%s wasn't there any more: %s took its place", container.Name, part))
	}
	if container != nil {
		ifExists = afterOthers(opts.Batch, container.RemotePath, ifExists)
	}
	target, replaces := UploadTarget(plan, container, ifExists, opts)
	on, ok := driveOf(ctx, target, opts.RcloneBin, opts.RcloneFlags)
	opts.TellsMD5 = ok && !on.wrapped
	opts.KeepsCut = !opts.TellsMD5 // Google Drive drops it
	// checkRoom refuses what doesn't fit. How large re-encoded videos get is
	// only known on the way: from then on, transfer does that.
	checkRoom := func() error {
		temp := ""
		if opts.Reencode.Enabled {
			temp = opts.Reencode.TempRemote
		}
		opts.Fits = FitsRemotes(ctx, target, replaces, temp, opts)
		if why := opts.Fits(transfer.LoadOf(plan.Items, opts.Reencode)); why != "" {
			return errors.New(i18n.F("it doesn't fit %s", why))
		}
		return nil
	}
	if container == nil {
		if opts.OnNew != nil {
			opts.OnNew(plan, opts)
		}
		if err := checkRoom(); err != nil {
			return fail(err)
		}
		res, err := transfer.StreamToRemote(ctx, client, plan, opts)
		if err == nil {
			tellOthers(opts.Batch, res.RemoteTarget)
		}
		return res, err
	}
	opts.Target = target

	switch ifExists {
	case IfExistsSkip:
		return SkipUpload(*container, tracker), nil

	case IfExistsReplace:
		if err := checkRoom(); err != nil {
			return fail(err)
		}
		res, err := transfer.StreamToRemote(ctx, client, plan, opts)
		if err != nil {
			return res, err
		}
		tellOthers(opts.Batch, opts.Target)
		for _, part := range append([]RemoteEntry{*container}, container.Parts...) {
			if part.RemotePath == opts.Target {
				continue
			}
			if err := runRcloneSimple(ctx, opts.RcloneBin, opts.RcloneFlags, "deletefile", part.RemotePath); err != nil && !isNotFound(err) {
				return fail(i18n.Errorf("%s was replaced, but %s wasn't deleted and its files still count: %w", container.Name, part.RemotePath, err))
			}
		}
		return res, nil
	}

	tracker.SetStage(transfer.StageScanning, i18n.F("Comparing with %s…", container.Name))
	c, err := Compare(ctx, plan, *container, opts)
	if err != nil {
		return fail(err)
	}
	tracker.Warn(c.Index.Warnings...)
	older = without(older, plan.Items)
	if len(c.Missing) == 0 {
		msg := i18n.F("Nothing to send: %s already has the %d file(s)", container.Name, c.Present)
		if c.Covers > 0 {
			msg += i18n.F(", and %d new cover(s) go once there is something else to send", c.Covers)
		}
		res := transfer.StreamResult{
			RemoteTarget:  container.RemotePath,
			ContainerName: container.Name,
			AddedTo:       container.RemotePath,
			FilesPresent:  c.Present,
			CoversLeft:    c.Covers,
			Skipped:       true,
		}
		takeOut(ctx, *container, older, opts, &res)
		res.Duration = time.Since(started)
		tracker.SetStage(transfer.StageDone, msg+saysTakenOut(res))
		return res, nil
	}
	plan.Items = c.Missing
	if err := checkRoom(); err != nil {
		return fail(err)
	}
	res, err := transfer.StreamToRemote(ctx, client, plan, opts)
	if err != nil {
		return res, err
	}
	res.AddedTo, res.FilesPresent = container.RemotePath, c.Present
	takeOut(ctx, *container, older, opts, &res)
	res.Duration = time.Since(started)
	ReportAdded(res, tracker)
	return res, nil
}

// ReportAdded has tracker say what an upload added to a container.
func ReportAdded(res transfer.StreamResult, tracker *transfer.Tracker) {
	msg := i18n.F("%d file(s) added to %s", res.FilesCount, path.Base(res.AddedTo))
	if to, _, ok := BackupRemoteOf(res.RemoteTarget); ok && remoteOf(res.AddedTo) != to {
		msg += i18n.F(", on %s", to)
	}
	if res.FilesPresent > 0 {
		msg += i18n.F("; %d already there", res.FilesPresent)
	}
	if res.SameMD5 {
		msg += i18n.T("; MD5 checked")
	}
	tracker.SetStage(transfer.StageDone, msg+saysTakenOut(res))
}

// SkipUpload ends an upload that container, already there, made unnecessary.
func SkipUpload(container RemoteEntry, tracker *transfer.Tracker) transfer.StreamResult {
	tracker.SetStage(transfer.StageDone, i18n.F("The container is already on the remote: %s (skipped)", container.Name))
	return transfer.StreamResult{RemoteTarget: container.RemotePath, ContainerName: container.Name, Skipped: true}
}

func (e RemoteEntry) nextPart() int {
	last := 1
	for _, p := range e.Parts {
		last = max(last, partNumber(p))
	}
	return last + 1
}

// lockContainer keeps other uploads of this computer to target out until
// unlock: two that look at the same time would both become the same part.
// onWait is called when another one is running.
func lockContainer(ctx context.Context, target string, onWait func()) (unlock func(), err error) {
	for waited := false; ; waited = true {
		if unlock, free := tryLockContainer(target); free {
			return unlock, nil
		}
		if !waited {
			onWait()
		}
		select {
		case <-time.After(500 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// tryLockContainer is lockContainer without the wait: free is false while
// something is sent to target.
func tryLockContainer(target string) (unlock func(), free bool) {
	dir := filepath.Join(config.CacheDir(), "uploads")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return func() {}, true // better an unguarded upload than none
	}
	sum := sha256.Sum256([]byte(onEachRemote(target)[0]))
	lk, held, err := filelock.Try(filepath.Join(dir, fmt.Sprintf("%x.lock", sum[:16])))
	switch {
	case err != nil:
		return func() {}, true
	case !held:
		return nil, false
	}
	return lk.Remove, true
}

// RenameRemote renames or moves a remote file or directory via `rclone
// moveto`. The parts of a container go with it, and so does the same folder
// on the backup's other remotes: what is on another remote than src stays
// there. Nothing that is there already is replaced.
func RenameRemote(ctx context.Context, srcTarget, dstTarget, rcloneBin string, rcloneFlags []string) error {
	src, dst := strings.TrimSpace(srcTarget), strings.TrimSpace(dstTarget)
	if src == "" || dst == "" {
		return i18n.Error("invalid source/destination path")
	}
	if IsArchiveName(src) {
		unlock, err := Found{Entry: RemoteEntry{Name: path.Base(src), RemotePath: src, IsArchive: true}}.lockNow()
		if err != nil {
			return err
		}
		defer unlock()
	}
	parts, err := ContainerParts(ctx, src, rcloneBin, rcloneFlags)
	if err != nil {
		return i18n.Errorf("couldn't see the parts of %s: %w", path.Base(src), err)
	}
	moves := [][2]string{{src, dst}}
	from, _, _ := BackupRemoteOf(src)
	_, dstRel, dstIn := BackupRemoteOf(dst)
	// there is dst on the remote that f is on, unless that is src's.
	there := func(f string) string {
		if r, _, ok := BackupRemoteOf(f); ok && dstIn && r != from {
			return onRemote(r, dstRel)
		}
		return dst
	}
	if len(parts) > 0 {
		for _, p := range parts {
			dir, name := SplitRemoteParent(there(p.RemotePath))
			partName := name
			if n := partNumber(p); n > 1 {
				partName = paths.ContainerPartName(name, n)
			}
			if container, _ := paths.SplitContainerPart(partName); container != name || !IsArchiveName(name) {
				return i18n.Errorf("%s has %d part(s): the new name has to end in .tar.enc", path.Base(src), len(parts)+1)
			}
			moves = append(moves, [2]string{p.RemotePath, transfer.JoinRclonePath(dir, partName)})
		}
	} else if others := onEachRemote(src); len(others) > 1 && !IsArchiveName(src) {
		folders, err := foldersAmong(ctx, others, rcloneBin, rcloneFlags)
		if err != nil {
			return err
		}
		if slices.Contains(folders, src) {
			for _, f := range folders {
				if f != src {
					moves = append(moves, [2]string{f, there(f)})
				}
			}
		}
	}
	moves = slices.DeleteFunc(moves, func(mv [2]string) bool { return mv[0] == mv[1] })
	for i, mv := range moves {
		if slices.ContainsFunc(moves[:i], func(o [2]string) bool { return o[1] == mv[1] }) {
			return i18n.Errorf("%s exists already", mv[1])
		}
	}
	if err := nothingThere(ctx, moves, rcloneBin, rcloneFlags); err != nil {
		return err
	}
	for i, mv := range moves {
		err := runRcloneSimple(ctx, rcloneBin, rcloneFlags, "moveto", "--immutable", mv[0], mv[1])
		if err == nil {
			continue
		}
		undo := context.WithoutCancel(ctx)
		for _, done := range slices.Backward(moves[:i]) {
			if uerr := runRcloneSimple(undo, rcloneBin, rcloneFlags, "moveto", done[1], done[0]); uerr != nil {
				return i18n.Errorf("%w; and %s kept its new name: %v", err, path.Base(done[1]), uerr)
			}
		}
		return err
	}
	return nil
}

// nothingThere is an error if one of moves, from a path to another, goes where
// something is already: rclone would put that in the trash, or delete it where
// there is none, and say nothing. Names that only differ in capitals count, as
// they are the same to some services.
func nothingThere(ctx context.Context, moves [][2]string, rcloneBin string, rcloneFlags []string) error {
	list := func(dir string, alone bool) ([]RemoteEntry, error) {
		return ListRemote(ctx, ListOptions{RemoteDir: dir, RcloneBin: rcloneBin, RcloneFlags: rcloneFlags, IncludeAll: true, Alone: alone, Fresh: true})
	}
	listed := make(map[string][]RemoteEntry)
	for _, mv := range moves {
		dir, name := SplitRemoteParent(mv[1])
		there, ok := listed[dir]
		if !ok {
			entries, err := list(dir, true)
			if err != nil && !isNotFound(err) {
				return i18n.Errorf("couldn't see what is already in %s: %w", dir, err)
			}
			for _, e := range entries {
				there = append(append(there, e), e.Parts...)
			}
			listed[dir] = there
		}
		for _, e := range there {
			_, taken := SplitRemoteParent(e.RemotePath)
			if !strings.EqualFold(taken, name) || e.RemotePath == mv[0] {
				continue
			}
			if whole, n := paths.SplitContainerPart(taken); len(moves) == 1 && !e.IsDir && n == 1 && IsArchiveName(mv[0]) && IsArchiveName(whole) {
				all, err := list(dir, false) // its parts may be on the other remotes
				if at := slices.IndexFunc(all, func(c RemoteEntry) bool { return c.Name == whole && !c.IsDir }); err == nil && at >= 0 {
					return i18n.Errorf("%s exists already: choose another name, or %s to add this one to it", taken, paths.ContainerPartName(whole, all[at].nextPart()))
				}
			}
			return i18n.Errorf("%s exists already: choose another name", taken)
		}
	}
	return nil
}

// IsRemoteNotFound reports whether err, from a listing, means that the folder
// doesn't exist.
func IsRemoteNotFound(err error) bool { return isNotFound(err) }

// foldersAmong returns those of targets that are folders.
func foldersAmong(ctx context.Context, targets []string, rcloneBin string, rcloneFlags []string) ([]string, error) {
	isDir, errs := make([]bool, len(targets)), make([]error, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Go(func() {
			st, err := statRemotePath(ctx, rcloneBin, rcloneFlags, t)
			isDir[i], errs[i] = st.IsDir, err
		})
	}
	wg.Wait()
	var out []string
	for i, t := range targets {
		if err := errs[i]; err != nil && !isNotFound(err) && !errors.Is(err, os.ErrNotExist) {
			return nil, i18n.Errorf("couldn't look at %s: %w", t, err)
		}
		if isDir[i] {
			out = append(out, t)
		}
	}
	return out, nil
}
