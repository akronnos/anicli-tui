package archive

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
)

// CheckOptions says how to check containers.
type CheckOptions struct {
	DeleteOptions
	Password string
	Second   string // the second place: what is there has to be as in the backup
	Again    bool   // also what was found whole before, and didn't change since
	// Since is when this check began, if it stopped and goes on now: what it read
	// since isn't read again, unless that was damaged and the user had it Tried
	// again after that.
	Since, Tried time.Time
	Tracker      *transfer.Tracker
	Aside        func() bool // others wait for this to end; may be nil
}

var toCheck = purpose{verb: "check##verb", order: "check##order", anywhere: true, harmless: true}

// Check reads targets, containers or folders of a remote or of this device, to
// their end: whether they open, every file in them is there, and nothing in them
// changed, as far as a service knows their MD5. Of videos, in containers or by
// themselves on this device, it also tells whether they were damaged before.
// What is damaged ends in a *Trouble. What was read of containers is remembered,
// so that a check of everything can be stopped.
func Check(ctx context.Context, targets []string, opts CheckOptions) error {
	if opts.Tracker == nil {
		opts.Tracker = transfer.NewTracker("", nil)
	}
	opts.Tracker.CountAs(transfer.WayChecked)
	c := &checker{CheckOptions: opts}
	err := c.run(ctx, targets)
	switch {
	case err == nil, errors.Is(err, ErrAside):
	case ctx.Err() != nil:
		err = ctx.Err()
		opts.Tracker.SetStage(transfer.StageCancelled, i18n.F("Cancelled: %s##neutral", cmp.Or(c.did(), i18n.T("nothing was checked"))))
	default:
		opts.Tracker.SetError(err)
	}
	return err
}

type checker struct {
	CheckOptions
	trouble                     Trouble
	whole, known, other, videos int
}

func (c *checker) did() string {
	var out []string
	if c.whole > 0 {
		out = append(out, i18n.F("%d whole file(s)", c.whole))
	}
	if c.videos > 0 {
		out = append(out, i18n.F("%d video(s) without damage", c.videos))
	}
	if c.known > 0 {
		out = append(out, i18n.F("%d checked before", c.known))
	}
	if c.other > 0 {
		out = append(out, i18n.F("%d can't be opened with this password", c.other))
	}
	return strings.Join(out, "; ")
}

func (c *checker) damaged(f RemoteEntry, defect string) {
	c.trouble.Damaged = append(c.trouble.Damaged, fmt.Sprintf("%s (%s)", f.Name, defect))
	c.Tracker.Warn(fmt.Sprintf("%s: %s", f.Name, defect))
}

// bad tells of videos in the container e that were damaged before they came
// there, unless they aren't shown in it any more.
func (c *checker) bad(ctx context.Context, e RemoteEntry, videos []BadVideo) {
	for _, v := range stillIn(ctx, e, videos, PeekOptions{Password: c.Password, RcloneBin: c.RcloneBin, RcloneFlags: c.RcloneFlags, Once: true}) {
		c.trouble.Videos = append(c.trouble.Videos, e.Name+" · "+v.String())
		c.Tracker.Warn(v.String())
	}
}

// loose returns the videos among targets, or in those that are folders of this
// device, and what is left to look for containers in. What is at the second
// place besides the copies isn't aniCLI's.
func loose(targets []string, second string) (videos []RemoteEntry, rest []string) {
	add := func(p string, st os.FileInfo) {
		if transfer.IsVideoFile(p) {
			videos = append(videos, RemoteEntry{Name: filepath.Base(p), RemotePath: p, Size: st.Size(), ModTime: st.ModTime()})
		}
	}
	for _, target := range targets {
		if IsRcloneRemotePath(target) {
			rest = append(rest, target)
			continue
		}
		if whole, err := filepath.Abs(target); err == nil { // "./Show" is listed as "Show"
			target = whole
		}
		if second != "" && within(second, target) {
			rest = append(rest, target)
			continue
		}
		if real, err := filepath.EvalSymlinks(target); err == nil { // as Termux has for the phone's folders
			target = real
		}
		st, err := os.Stat(target)
		if err == nil && !st.IsDir() && transfer.IsVideoFile(target) {
			add(target, st)
			continue
		}
		rest = append(rest, target)
		if err != nil || !st.IsDir() {
			continue
		}
		_ = filepath.WalkDir(target, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				if st, err := d.Info(); err == nil {
					add(p, st)
				}
			}
			return nil
		})
	}
	return videos, rest
}

// video reads a video of this device to its end.
func (c *checker) video(ctx context.Context, f RemoteEntry, row string) (v transfer.VideoLook, err error) {
	file, err := os.Open(f.RemotePath)
	if err != nil {
		return v, err
	}
	defer file.Close()
	in := &failing{r: ctxReader{ctx, io.TeeReader(file, &rowProgress{t: c.Tracker, name: row, size: f.Size})}}
	v = transfer.LookThrough(in)
	return v, in.err
}

// ctxReader ends with ctx.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (r ctxReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func (c *checker) run(ctx context.Context, targets []string) error {
	t := c.Tracker
	videos, targets := loose(targets, cleanPlace(c.Second))
	if c.Password == "" && len(targets) > 0 {
		return i18n.Error("without the containers' password nothing can be checked")
	}
	t.SetStage(transfer.StageScanning, i18n.T("Looking for what to check…"))
	if second := cleanPlace(c.Second); second != "" && slices.ContainsFunc(targets, func(t string) bool { return within(second, t) }) {
		if _, err := LookAtSecond(ctx, second, false, c.DeleteOptions); err != nil { // a disk that isn't there has nothing to check
			return err
		}
	}
	var files []RemoteEntry
	before, of := CheckedFiles(), make(map[string]RemoteEntry) // the containers of files, by their paths
	for _, d := range find(ctx, targets, c.DeleteOptions, toCheck, false) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.Err != nil {
			c.trouble.Failed = append(c.trouble.Failed, fmt.Errorf("%s: %w", d.Entry.Name, d.Err))
			continue
		}
		for _, e := range ContainersOf(d) {
			var videos []BadVideo // told before
			for _, f := range filesOf(e) {
				if _, seen := of[f.RemotePath]; seen {
					continue
				}
				of[f.RemotePath] = e
				was, ok := before(f)
				ok = ok && (was.Looked || was.Defect != "")
				done := ok && !c.Since.IsZero() && was.At.After(c.Since)
				switch {
				case done && was.Defect != "" && was.At.After(c.Tried):
					c.damaged(f, was.Defect)
				case ok && was.Defect == "" && (done || !c.Again):
					c.known++
					videos = append(videos, was.Videos...)
				default:
					files = append(files, f)
				}
			}
			c.bad(ctx, e, videos)
		}
	}
	slices.SortStableFunc(files, func(a, b RemoteEntry) int { // so that all have their turn, even if this never gets to the end
		x, _ := before(a)
		y, _ := before(b)
		return x.At.Compare(y.At)
	})
	files = append(videos, files...)
	folders := make(map[string][]looked) // of the videos
	names, sizes, total := make([]string, len(files)), make([]int64, len(files)), int64(0)
	rows := make(map[string]bool)
	for i, f := range files {
		if names[i], sizes[i] = f.Name, f.Size; rows[f.Name] {
			names[i] = f.RemotePath
		}
		rows[names[i]] = true
		total += f.Size
	}
	t.ResetTransferPhase(names, sizes, total)
	failed := 0 // in a row
	for i, f := range files {
		if i > 0 && c.Aside != nil && c.Aside() {
			return ErrAside
		}
		what := i18n.F("Checking %s", f.Name)
		if len(files) > 1 {
			what = i18n.F("Checking %d of %d: %s", i+1, len(files), f.Name)
		}
		t.SetStage(transfer.StageRunning, what)
		var found Finding
		var err error
		if i < len(videos) {
			var v transfer.VideoLook
			if v, err = c.video(ctx, f, names[i]); err == nil {
				dir := filepath.Dir(f.RemotePath)
				folders[dir] = append(folders[dir], looked{f.RemotePath, f.Size, v})
				switch wrong := v.Wrong(); {
				case !v.Known:
					t.UpdateFile(names[i], f.Size, f.Size, "skipped", i18n.T("only MKV and WebM can be looked through"))
				case wrong != "":
					t.UpdateFile(names[i], -1, 0, "error", wrong)
				default:
					t.UpdateFile(names[i], f.Size, f.Size, "ok", "")
				}
				failed = 0
				t.IncDoneFiles()
				if v.Known {
					c.videos++
				}
				continue
			}
		} else {
			found, err = c.file(ctx, f, names[i])
		}
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			t.UpdateFile(names[i], -1, 0, "error", err.Error())
			c.trouble.Failed = append(c.trouble.Failed, fmt.Errorf("%s: %w", f.Name, err))
			if failed++; failed == 3 { // the next ones would too
				c.trouble.Did = strings.Join(nonEmpty(c.did(), i18n.F("it stopped there, with %d left to check", len(files)-i-1)), "; ")
				return &c.trouble
			}
			continue
		case found.Defect != "":
			t.UpdateFile(names[i], -1, 0, "error", found.Defect)
			c.damaged(f, found.Defect)
		case !found.Opens:
			t.UpdateFile(names[i], f.Size, f.Size, "skipped", i18n.T("can't be opened with this password"))
			c.other++
		default:
			t.UpdateFile(names[i], f.Size, f.Size, "ok", "")
			c.whole++
			c.bad(ctx, of[f.RemotePath], found.Videos)
		}
		failed = 0
		t.IncDoneFiles()
		if err := noteChecked(f, found); err != nil {
			t.Warn(err.Error())
		}
	}
	for _, v := range badVideos(folders) {
		c.trouble.Videos = append(c.trouble.Videos, v.String())
		t.Warn(v.String())
		c.videos--
	}
	if c.trouble.any() {
		c.trouble.Did = c.did()
		return &c.trouble
	}
	t.SetStage(transfer.StageDone, cmp.Or(c.did(), i18n.T("nothing to check")))
	return nil
}

// file reads f to its end.
func (c *checker) file(ctx context.Context, f RemoteEntry, row string) (found Finding, err error) {
	src, err := OpenRemoteStreamSource(ctx, f.RemotePath, c.RcloneBin, c.RcloneFlags, f.Size)
	if err != nil {
		return found, err
	}
	defer src.Close()
	stream, err := src.OpenRangeStream(ctx, 0, f.Size, c.Tracker)
	if err != nil {
		return found, err
	}
	defer stream.Close()
	if local, err := os.Open(f.RemotePath); err == nil { // it is about the disk, not about what is in memory
		transfer.DropCache(local, 0, 0)
		_ = local.Close()
	}
	in := lookInto(c.Password)
	defer in.finish()
	n, err := copyUntil(ctx, io.MultiWriter(in, &rowProgress{t: c.Tracker, name: row, size: f.Size}), stream)
	if err == nil && n < f.Size {
		err = i18n.Errorf("only %s of %s came", transfer.FormatBytes(n), transfer.FormatBytes(f.Size))
	}
	if err != nil {
		return found, err
	}
	found = in.finish()
	told, otherwise := c.told(ctx, f)
	same := told == "" || strings.EqualFold(told, found.MD5)
	switch {
	case !same && otherwise == "":
		return found, i18n.Error("what came isn't what the service says it has (MD5): check it again")
	case found.Defect != "":
		found.MD5 = "" // which isn't what it should be
	case !same:
		found.Defect, found.MD5 = otherwise, told
	}
	return found, nil
}

// told is the MD5 that f should have, and what is wrong if it has another one.
// The service that has it may know it, which leaves only the way here to be
// wrong (""), or the one that has the original of a second copy. Else it is what
// it was when it was read before, as its date didn't change since.
func (c *checker) told(ctx context.Context, f RemoteEntry) (sum, otherwise string) {
	ask := func(target string) string {
		if !md5Known(ctx, target, c.RcloneBin, c.RcloneFlags) {
			return ""
		}
		if it, err := lsjsonStat(ctx, c.RcloneBin, c.RcloneFlags, target, withMD5...); err == nil && it.Size == f.Size {
			return it.Hashes.MD5
		}
		return ""
	}
	if sum := ask(f.RemotePath); sum != "" {
		return sum, ""
	}
	if second := cleanPlace(c.Second); second != "" && within(second, f.RemotePath) {
		for _, r := range BackupRemotes() {
			if sum := ask(onRemote(r, strings.TrimPrefix(f.RemotePath, transfer.JoinRclonePath(second, "")))); sum != "" {
				return sum, i18n.T("it isn't the same as the backup's any more (MD5): copy it again")
			}
		}
	}
	was, _ := CheckedFiles()(f)
	return was.MD5, i18n.T("its content changed since the last time, and its date didn't (MD5)")
}

// within reports whether target is the folder root, or in it.
func within(root, target string) bool {
	return target == root || strings.HasPrefix(target, transfer.JoinRclonePath(root, ""))
}
