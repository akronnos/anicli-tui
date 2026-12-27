package archive

import (
	"cmp"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"time"

	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// What is added to a container goes in files of their own next to it
// (parts.go). Join makes one file of them all again, without the copies that
// newer ones replaced. All of it has to come here and go back for that. The
// new file is sent under another name, checked, and only then takes the place
// of the others: at any moment what is there is the whole container, or
// becomes it again when the join goes on.

// JoinOptions says how to join the files of a container. Its Forever is about
// those that it is made of now.
type JoinOptions struct {
	DeleteOptions
	Password       string
	To             string // one of BackupRemotes; empty leaves it on the one that it is on
	DriveChunkSize string
	Tracker        *transfer.Tracker
}

// joining is what the name of the new file ends in while it is sent, so that
// nothing takes it for a container.
const joining = ".juntando"

const swapWait = 10 * time.Minute // the longest that putting it in its place may take

// joinRetry is between the tries of a step: some services take a moment to
// show what is new.
var joinRetry = 2 * time.Second

// FindJoins looks up the containers of targets with their parts, wherever in
// the backup they are by now.
func FindJoins(ctx context.Context, targets []string, opts DeleteOptions) []Found {
	return find(ctx, targets, opts, toJoin, false)
}

// Joined tells what joining the files of d takes, or why they can't be. No
// files means that it is a single one already. Less has to go when some have
// copies that newer ones replaced, which only their indexes tell.
func (d Found) Joined() (g Going, err error) {
	files, err := d.toJoin()
	if err != nil || len(files) == 1 && files[0].Name == d.container() {
		return g, err
	}
	for _, f := range files {
		g.Files++
		if len(files) > 1 {
			g.Bytes += f.Size
		}
		if r := remoteOf(f.RemotePath); len(files) > 1 && !slices.Contains(g.From, r) {
			g.From = append(g.From, r)
		}
	}
	g.Room = g.Bytes
	return g, nil
}

// container is the name of the container that d is, or is what is left of.
func (d Found) container() string {
	name, _ := paths.SplitContainerPart(d.Entry.Name)
	return name
}

func (d Found) toJoin() ([]RemoteEntry, error) {
	if d.Err != nil {
		return nil, d.Err
	}
	if !d.Entry.IsArchive {
		return nil, i18n.Errorf("%s isn't a .tar.enc container", d.Entry.Name)
	}
	files := d.Files()
	for i, f := range files {
		if slices.ContainsFunc(files[:i], func(o RemoteEntry) bool { return o.RemotePath == f.RemotePath }) {
			return nil, i18n.Errorf("there are two files called %s in the same folder: rename or delete one of them first, on the service's website", f.Name)
		}
	}
	return files, nil
}

// wholeOf returns entries[at]. If that is a part of a container that is gone,
// it stands for all the parts that are left.
func wholeOf(entries []RemoteEntry, at int) RemoteEntry {
	container, n := paths.SplitContainerPart(entries[at].RelPath)
	if n < 2 {
		return entries[at]
	}
	var left []RemoteEntry
	for _, e := range entries {
		if c, n := paths.SplitContainerPart(e.RelPath); n > 1 && c == container && e.IsArchive {
			left = append(left, e)
		}
	}
	slices.SortStableFunc(left, func(a, b RemoteEntry) int { return partNumber(a) - partNumber(b) })
	left[0].Parts = left[1:]
	return left[0]
}

// Join makes one file of the container target and its parts.
func Join(ctx context.Context, target string, opts JoinOptions) error {
	if opts.Tracker == nil {
		opts.Tracker = transfer.NewTracker(path.Base(target), nil)
	}
	opts.Tracker.CountAs(transfer.WayMoved)
	j := joiner{JoinOptions: opts}
	err := j.join(ctx, strings.TrimSpace(target))
	if j.changed {
		RefreshRemoteListings(context.WithoutCancel(ctx))
	}
	switch {
	case err == nil:
	case ctx.Err() != nil && !j.changed:
		err = ctx.Err()
		opts.Tracker.SetStage(transfer.StageCancelled, i18n.T("Cancelled: the container stayed as it was"))
	default:
		opts.Tracker.SetError(err)
	}
	return err
}

type joiner struct {
	JoinOptions
	name    string        // of the container
	dest    string        // where the new file goes
	old     []RemoteEntry // the files that it replaces, the container itself first
	stay    []RemoteEntry // its parts that don't open
	last    int           // the highest number of any
	changed bool          // the container isn't as it was
}

func (j *joiner) join(ctx context.Context, target string) error {
	t := j.Tracker
	if j.Password == "" {
		return crypto.ErrEmptyPassword
	}
	t.SetStage(transfer.StageScanning, i18n.F("Looking for %s in the backup…", path.Base(target)))
	look := func() (Found, []RemoteEntry, error) {
		d := find(ctx, []string{target}, j.DeleteOptions, toJoin, true)[0]
		if ctx.Err() != nil {
			return d, nil, ctx.Err()
		}
		files, err := d.toJoin()
		return d, files, err
	}
	d, _, err := look()
	if err != nil {
		return err
	}
	for place, name := range d.locks() {
		unlock, err := lockContainer(ctx, place, func() {
			t.SetStage(transfer.StageScanning, i18n.F("Waiting for another transfer of %s to end…", name))
		})
		if err != nil {
			return err
		}
		defer unlock()
	}
	d, files, err := look() // an upload may have ended since
	if err != nil {
		return err
	}
	for _, f := range d.unfinished { // it takes room, and nothing else would delete it
		if err := j.deleteTemp(ctx, f.RemotePath); err != nil {
			return err
		}
	}
	dir, _ := SplitRemoteParent(d.Entry.RemotePath)
	j.name, j.old = d.container(), files
	j.dest = transfer.JoinRclonePath(dir, j.name)
	for _, f := range files {
		j.last = max(j.last, partNumber(f))
	}
	if j.To = strings.TrimSpace(j.To); j.To != "" {
		at := slices.IndexFunc(BackupRemotes(), func(r string) bool { return trimSlash(r) == trimSlash(j.To) })
		if at < 0 {
			return i18n.Errorf("%s isn't one of the backup's remotes", j.To)
		}
		_, rel, ok := BackupRemoteOf(j.dest)
		if !ok {
			return i18n.Errorf("%s isn't on any of the backup's remotes", target)
		}
		j.To = BackupRemotes()[at]
		j.dest = onRemote(j.To, rel)
	}
	if len(files) == 1 {
		if files[0].Name == j.name {
			t.SetStage(transfer.StageDone, i18n.F("%s is a single file already", j.name))
			return nil
		}
		return j.replace(ctx, files[0].RemotePath, files[0].Size) // the rest went, and it kept the name of a part
	}

	c, err := openContainer(ctx, d.Entry.RemotePath, containerOptions{
		PeekOptions: PeekOptions{
			Password:    j.Password,
			RcloneBin:   j.RcloneBin,
			RcloneFlags: j.RcloneFlags,
			KnownSize:   d.Entry.Size,
			OnEntry: func(count int, _ crypto.TarEntryMeta) {
				t.SetActivity(i18n.F("Reading index: %d file(s)…", count))
			},
		},
		OnPeek: func() { t.SetStage(transfer.StageScanning, i18n.F("Reading the index of %s…", j.name)) },
		listed: func() ([]RemoteEntry, error) { return d.Entry.Parts, nil },
	})
	t.SetActivity("")
	if err != nil {
		return err
	}
	defer c.Close()
	if err := j.leaveOut(c.Index); err != nil {
		return err
	}
	if whole := c.Index.whole(); whole != nil && (j.To == "" || remoteOf(whole.Target) == j.To) {
		return j.replace(ctx, whole.Target, whole.CipherSize)
	}
	return j.send(ctx, c, func() error {
		now, _, err := look()
		switch {
		case err != nil:
			return err
		case !d.same(now):
			return i18n.Errorf("%s changed while it was being joined, so it stayed as it was: try again", j.name)
		}
		return nil
	})
}

// leaveOut leaves alone the parts that don't open, and refuses what the new
// file would lack something of.
func (j *joiner) leaveOut(idx *ArchiveIndex) error {
	all := j.old
	j.old = nil
	for i, f := range all {
		if i == 0 || slices.ContainsFunc(idx.Parts, func(p *ArchiveIndex) bool { return p.Target == f.RemotePath }) {
			j.old = append(j.old, f)
			continue
		}
		j.stay = append(j.stay, f)
		j.Tracker.Warn(i18n.F("%s stays as it is: it is incomplete or has another password", f.Name))
	}
	if len(j.old) == 1 {
		return i18n.Errorf("there is nothing to join: the parts of %s are incomplete or have another password", j.name)
	}
	// The list of files is at the start of each, so one that was cut short
	// may still open.
	for _, e := range idx.Entries {
		if f := idx.file(e.Part); e.DataOffset+e.Size > f.PlainSize {
			return i18n.Errorf("%s is incomplete: the end of %s is missing", f.Name, e.Path)
		}
	}
	return nil
}

// isFree tells why the new file can't go to dest, if something stays there.
func (j *joiner) isFree(dest string) error {
	if slices.ContainsFunc(j.stay, func(f RemoteEntry) bool { return f.RemotePath == dest }) {
		return i18n.Errorf("on %s there already is a %s that can't be opened with this password", remoteOf(dest), j.name)
	}
	return nil
}

// whole returns the file of a container that has the newest copy of everything
// in it, if one does.
func (idx *ArchiveIndex) whole() *ArchiveIndex {
	part, folders := -1, map[string]bool{}
	for _, e := range idx.Entries {
		if e.IsDir {
			continue
		}
		if part >= 0 && e.Part != part {
			return nil
		}
		part = e.Part
		for d := path.Dir(entryKey(e.Path)); d != "."; d = path.Dir(d) {
			folders[d] = true
		}
	}
	part = max(part, 0)
	for _, e := range idx.file(part).Entries {
		if e.IsDir && (part > 0 || e.Part == 0) { // the first has the entries of all
			folders[entryKey(e.Path)] = true
		}
	}
	for _, e := range idx.Entries {
		if e.IsDir && !folders[entryKey(e.Path)] {
			return nil
		}
	}
	return idx.file(part)
}

// send makes the new file and puts it in the place of the others. still tells
// whether they are what they were.
func (j *joiner) send(ctx context.Context, c *container, still func() error) error {
	if err := j.isFree(j.dest); err != nil {
		return err
	}
	entries := c.Index.Entries // by path, each once
	files := c.sequence(entries, j.Tracker)
	defer files.Close()
	plan := paths.Plan{Items: make([]paths.PlannedItem, len(entries))}
	for i, e := range entries {
		plan.Items[i] = paths.PlannedItem{RelPath: e.Path, PreserveRelPath: true, Size: e.Size, IsDir: e.IsDir, ModTime: e.ModTime}
		if !e.IsDir {
			plan.Items[i].OpenStream = func(ctx context.Context) (io.ReadCloser, error) { return files.open(ctx, i) }
		}
	}
	tarSize, err := transfer.ComputeExactTarSize(plan.Items, time.Now().UTC().Truncate(time.Second))
	if err != nil {
		return err
	}
	size := crypto.EncryptedSize(tarSize)
	if err := hasRoom(ctx, j.dest, size, j.DeleteOptions); err != nil {
		return err
	}

	dir, _ := SplitRemoteParent(j.dest)
	sent, temp := md5.New(), j.dest+joining
	_, err = transfer.StreamToRemote(ctx, nil, plan, transfer.StreamOptions{
		RemoteDir:      dir,
		Target:         temp,
		Password:       j.Password,
		DriveChunkSize: cmp.Or(strings.TrimSpace(j.DriveChunkSize), "64M"),
		RcloneBin:      j.RcloneBin,
		RcloneFlags:    j.RcloneFlags,
		Tracker:        j.Tracker,
		Saying:         i18n.F("Joining %d files of %s", len(j.old), j.name),
		Copy: func() io.Writer {
			sent.Reset()
			return sent
		},
		Then: func(transfer.StreamResult) error {
			j.Tracker.SetActivity(i18n.T("Checking the new file…"))
			defer j.Tracker.ClearActivity("")
			if err := j.check(ctx, temp, size, hex.EncodeToString(sent.Sum(nil)), entries); err != nil {
				return i18n.Errorf("the new file didn't arrive as it should, so %s stayed as it was: %w", j.name, err)
			}
			if err := still(); err != nil {
				return err
			}
			// This takes a moment, and is better not left halfway.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), swapWait)
			defer cancel()
			// As the newest of its parts it already counts for everything.
			part := transfer.JoinRclonePath(dir, paths.ContainerPartName(j.name, j.last+1))
			if err := j.rename(ctx, temp, part); err != nil {
				return err
			}
			j.changed = true
			return j.replace(ctx, part, size)
		},
	})
	if err != nil && !j.changed {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if j.deleteTemp(clean, temp) != nil {
			j.Tracker.Warn(i18n.F("%s stayed there: joining again deletes it", temp))
		}
	}
	return err
}

func (j *joiner) deleteTemp(ctx context.Context, temp string) error {
	if err := j.rclone(ctx, "--drive-use-trash=false", "deletefile", temp); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

// check makes sure that what was sent is there, whole, and opens.
func (j *joiner) check(ctx context.Context, target string, size int64, sum string, entries []crypto.TarEntryMeta) error {
	there, err := j.statSent(ctx, target)
	switch {
	case err != nil:
		return err
	case there.Size != size:
		return i18n.Errorf("it has %s and not %s", transfer.FormatBytes(there.Size), transfer.FormatBytes(size))
	case there.Hashes.MD5 != "" && !strings.EqualFold(there.Hashes.MD5, sum):
		return i18n.Error("its content is another (MD5)")
	}
	idx, err := peekFile(ctx, target, PeekOptions{Password: j.Password, RcloneBin: j.RcloneBin, RcloneFlags: j.RcloneFlags, KnownSize: size, Once: true})
	if err != nil {
		return err
	}
	if !complete(idx) || !slices.EqualFunc(idx.Entries, entries, func(a, b crypto.TarEntryMeta) bool {
		return a.Path == b.Path && a.Size == b.Size && a.IsDir == b.IsDir
	}) {
		return i18n.Error("its list of files is another")
	}
	return nil
}

// statSent looks at what was just sent.
func (opts DeleteOptions) statSent(ctx context.Context, target string) (it rcloneLSJSONItem, err error) {
	for try := range 3 {
		if try > 0 {
			select {
			case <-time.After(joinRetry):
			case <-ctx.Done():
				return it, ctx.Err()
			}
		}
		if it, err = lsjsonStat(ctx, opts.RcloneBin, opts.RcloneFlags, target, withMD5...); err == nil {
			break
		}
	}
	return it, err
}

// replace leaves only the file at whole, which has everything, under the name
// of the container.
func (j *joiner) replace(ctx context.Context, whole string, size int64) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), swapWait)
	defer cancel()
	dir, _ := SplitRemoteParent(whole)
	dest := transfer.JoinRclonePath(dir, j.name)
	if err := j.isFree(dest); err != nil {
		return err
	}
	j.changed = true

	var trashed []string
	drop := func(files []RemoteEntry) error {
		errs := make([]error, len(files))
		atOnce(len(files), func(i int) {
			if err := j.rclone(ctx, fmt.Sprintf("--drive-use-trash=%t", !j.Forever), "deletefile", files[i].RemotePath); err != nil && !isNotFound(err) {
				errs[i] = i18n.Errorf("%s has a file with everything already, but %s wasn't deleted: try again (%w)", j.name, files[i].Name, err)
			}
		})
		for _, f := range files {
			if r := remoteOf(f.RemotePath); !j.Forever && !slices.Contains(trashed, r) && HasTrash(ctx, r, j.RcloneBin, j.RcloneFlags) {
				trashed = append(trashed, r)
			}
		}
		return errors.Join(errs...)
	}
	old := slices.DeleteFunc(slices.Clone(j.old), func(f RemoteEntry) bool { return f.RemotePath == whole })
	// The container goes last: until then its name leads to all of it.
	parts := slices.DeleteFunc(slices.Clone(old), func(f RemoteEntry) bool { return f.Name == j.name })
	if err := drop(parts); err != nil {
		return err
	}
	if err := drop(slices.DeleteFunc(slices.Clone(old), func(f RemoteEntry) bool { return f.Name != j.name })); err != nil {
		return err
	}
	if whole != dest {
		if err := j.rename(ctx, whole, dest); err != nil {
			return i18n.Errorf("everything of %s is in %s, which couldn't get its name: try again (%w)", j.name, path.Base(whole), err)
		}
	}
	done := i18n.F("%s is now a single file, of %s", j.name, transfer.FormatBytes(size))
	if r, _, ok := BackupRemoteOf(dest); ok && len(BackupRemotes()) > 1 {
		done += i18n.F(", on %s", r)
	}
	if len(trashed) > 0 {
		done += i18n.F("; the old ones are in the trash of %s", strings.Join(trashed, i18n.T(" and ##of")))
	}
	j.Tracker.SetStage(transfer.StageDone, done)
	return nil
}

// rename never puts a file over another.
func (opts DeleteOptions) rename(ctx context.Context, from, to string) (err error) {
	for try := range 3 {
		if try > 0 {
			select {
			case <-time.After(joinRetry):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if err = opts.rclone(ctx, "--immutable", "moveto", from, to); err == nil {
			return nil
		}
		// It may have been done, and the answer got lost.
		if _, ferr := statRemotePath(ctx, opts.RcloneBin, opts.RcloneFlags, from); isNotFound(ferr) {
			if _, terr := opts.statSent(ctx, to); terr == nil {
				return nil
			}
		}
	}
	if strings.Contains(err.Error(), "immutable file modified") {
		return i18n.Errorf("there already is another %s", path.Base(to))
	}
	return err
}

// sequence reads entries of a container one after the other, those that follow
// each other in a file with a single request.
type sequence struct {
	c       *container
	tracker *transfer.Tracker
	entries []crypto.TarEntryMeta
	until   []int64          // where the stretch that each is in ends
	now     map[int]*stretch // what is being read of each file
}

type stretch struct {
	io.ReadCloser
	at, end int64
}

func (s *stretch) Read(p []byte) (int, error) {
	n, err := s.ReadCloser.Read(p)
	s.at += int64(n)
	return n, err
}

func (c *container) sequence(entries []crypto.TarEntryMeta, tracker *transfer.Tracker) *sequence {
	q := &sequence{c: c, tracker: tracker, entries: entries, until: make([]int64, len(entries)), now: map[int]*stretch{}}
	next := map[int]int{} // in each file, the entry that comes after this one
	for i, e := range slices.Backward(entries) {
		if e.IsDir || e.Size == 0 {
			continue
		}
		q.until[i] = e.DataOffset + e.Size
		if n, ok := next[e.Part]; ok {
			if gap := entries[n].DataOffset - q.until[i]; gap >= 0 && gap <= coalesceGapMax {
				q.until[i] = q.until[n]
			}
		}
		next[e.Part] = i
	}
	return q
}

// open returns entry i, once the one before is done with.
func (q *sequence) open(ctx context.Context, i int) (io.ReadCloser, error) {
	e := q.entries[i]
	if e.Size == 0 {
		return io.NopCloser(strings.NewReader("")), nil
	}
	s := q.now[e.Part]
	if s != nil && s.end == q.until[i] && s.at <= e.DataOffset {
		if _, err := io.CopyN(io.Discard, s, e.DataOffset-s.at); err != nil {
			return nil, err
		}
	} else {
		if s != nil {
			_ = s.Close()
			delete(q.now, e.Part)
		}
		src, err := q.c.source(ctx, e.Part)
		if err != nil {
			return nil, err
		}
		rc, err := openArchiveEntryReader(ctx, src, q.c.Index.file(e.Part).KeyMat, e.DataOffset, q.until[i]-e.DataOffset, q.tracker)
		if err != nil {
			return nil, err
		}
		s = &stretch{ReadCloser: rc, at: e.DataOffset, end: q.until[i]}
		q.now[e.Part] = s
	}
	return io.NopCloser(io.LimitReader(s, e.Size)), nil
}

func (q *sequence) Close() {
	for _, s := range q.now {
		_ = s.Close()
	}
}
