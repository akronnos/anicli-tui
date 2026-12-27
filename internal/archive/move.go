package archive

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/traffic"
	"anicli-tui/internal/transfer"
)

// MoveOptions says how to move something to another remote of the backup.
// Its Forever is about the originals.
type MoveOptions struct {
	DeleteOptions
	To             string // one of BackupRemotes
	DriveChunkSize string
	Tracker        *transfer.Tracker
}

// FindMoves looks up what goes with each of targets, wherever in the backup
// it is by now.
func FindMoves(ctx context.Context, targets []string, opts DeleteOptions) []Found {
	return find(ctx, targets, opts, toMove, false)
}

// Going is what it takes to move something to a remote.
type Going struct {
	Files int      // that aren't there, or whose original still has to go
	Bytes int64    // of those that aren't there
	Room  int64    // that they need there: none on the account they are on
	From  []string // the remotes that originals are deleted from
}

// To tells what moving d to a remote of the backup takes, or why it can't be.
func (d Found) To(remote string) (g Going, err error) {
	files, _, err := d.to(remote)
	for _, f := range files {
		g.Files++
		if !f.copied && f.like == "" {
			g.Bytes += f.Size
			if f.inPlace() {
				continue
			}
			g.Room += f.Size
		}
		if r := remoteOf(f.RemotePath); !slices.Contains(g.From, r) {
			g.From = append(g.From, r)
		}
	}
	return g, err
}

// to returns the files of d that go when it is moved to remote, and those that
// can't: the documents of Google, which are only in the account they are from.
func (d Found) to(remote string) (out []moving, docs []RemoteEntry, err error) {
	files := d.Files()
	at := make(map[string]RemoteEntry, len(files))
	for _, f := range files {
		at[f.RemotePath] = f
	}
	for _, f := range files {
		r, rel, ok := BackupRemoteOf(f.RemotePath)
		if !ok || r == remote || IsOwnFile(rel) {
			continue
		}
		if f.Size < 0 {
			docs = append(docs, f)
			continue
		}
		mv := moving{RemoteEntry: f, to: onRemote(remote, rel)}
		switch other, taken := at[mv.to]; {
		case !taken:
			at[mv.to] = f // it goes there before the others
		case sameFile(other, f):
			mv.copied = true
		case other.Size == f.Size:
			mv.like = other.RemotePath
		default:
			return nil, nil, errTwo(f, remote)
		}
		out = append(out, mv)
	}
	return out, docs, nil
}

// Move moves target, a container with its parts, a folder or another file, to
// the same place on opts.To. Each file is copied there, checked, and only then
// deleted from where it was: whatever is read meanwhile is all there, and a
// move that stopped goes on from where it was.
func Move(ctx context.Context, target string, opts MoveOptions) error {
	if opts.Tracker == nil {
		opts.Tracker = transfer.NewTracker(target, nil)
	}
	m := mover{MoveOptions: opts}
	err := m.move(ctx, strings.TrimSpace(target))
	if m.moved > 0 {
		RefreshRemoteListings(context.WithoutCancel(ctx))
	}
	switch {
	case err == nil:
	case ctx.Err() != nil:
		err = ctx.Err()
		msg := i18n.T("Cancelled: nothing was moved")
		if m.moved > 0 {
			msg = i18n.F("Cancelled: %d file(s) already on %s, the rest where it was", m.moved, opts.To)
		}
		opts.Tracker.SetStage(transfer.StageCancelled, msg)
	default:
		opts.Tracker.SetError(err)
	}
	return err
}

func errTwo(f RemoteEntry, remote string) error {
	return i18n.Errorf("there are two files %s in the backup, and on %s only one can have that name: rename or delete one of them first, on the service's website or with rclone", f.Name, remote)
}

type mover struct {
	MoveOptions
	moved   int
	through map[string]string // accounts Google didn't copy from by itself, and why
	trashed []string
}

// moving is a file on its way to another remote.
type moving struct {
	RemoteEntry
	to     string // its place there
	copied bool   // it is there already: a move stopped before the original was deleted
	like   string // another file for that place, of the same size: a copy too, if some service doesn't keep the date
}

func (m *mover) move(ctx context.Context, target string) error {
	t, name := m.Tracker, path.Base(target)
	at := slices.IndexFunc(BackupRemotes(), func(r string) bool { return trimSlash(r) == trimSlash(strings.TrimSpace(m.To)) })
	if at < 0 {
		return i18n.Errorf("%s isn't one of the backup's remotes", m.To)
	}
	m.To = BackupRemotes()[at]
	if _, _, ok := BackupRemoteOf(target); !ok {
		return i18n.Errorf("%s isn't on any of the backup's remotes", target)
	}

	t.SetStage(transfer.StageScanning, i18n.F("Looking for %s in the backup…", name))
	look := func() (Found, error) {
		d := find(ctx, []string{target}, m.DeleteOptions, toMove, true)[0]
		return d, cmp.Or(ctx.Err(), d.Err)
	}
	d, err := look()
	if err != nil {
		return err
	}
	for place, c := range d.locks() {
		unlock, err := lockContainer(ctx, place, func() {
			t.SetStage(transfer.StageScanning, i18n.F("Waiting for another transfer of %s to end…", c))
		})
		if err != nil {
			return err
		}
		defer unlock()
	}
	if d, err = look(); err != nil { // an upload may have ended since
		return err
	}
	files, docs, err := d.to(m.To)
	if err != nil {
		return err
	}
	for _, f := range docs {
		t.Warn(i18n.F("%s stayed: it is a Google document, which only exists in its account", f.RelPath))
	}
	names, sizes, total := make([]string, len(files)), make([]int64, len(files)), int64(0)
	for i := range files {
		f := &files[i]
		if f.like != "" {
			if f.copied, err = m.sameEnds(ctx, f.RemotePath, f.like, f.Size, f.Size); err != nil {
				return err
			} else if !f.copied {
				return errTwo(f.RemoteEntry, m.To)
			}
		}
		names[i], sizes[i] = f.RelPath, f.Size
		if !f.copied {
			total += f.Size
		}
	}
	g, _ := d.To(m.To)
	if err := hasRoom(ctx, m.To, g.Room, m.DeleteOptions); err != nil {
		return err
	}
	t.ResetTransferPhase(names, sizes, total)
	t.SetStage(transfer.StageMoving, i18n.F("Moving %s to %s", d.Entry.Name, m.To))
	m.through = map[string]string{}
	for _, f := range files {
		if err := m.file(ctx, f); err != nil {
			if ctx.Err() == nil {
				t.UpdateFile(f.RelPath, -1, 0, "error", err.Error())
			}
			return err
		}
		m.moved++
		t.UpdateFile(f.RelPath, f.Size, f.Size, "ok", "")
		t.IncDoneFiles()
	}
	for _, dir := range d.Folders() {
		if remoteOf(dir) == m.To {
			continue
		}
		// To the trash, always: for good, Google would take what is in the
		// trash and was in the folder with it.
		if err := m.rclone(ctx, "--drive-use-trash=true", "rmdirs", dir); err != nil && !isNotFound(err) {
			t.Warn(i18n.F("the empty folder %s stayed: %v", dir, err))
		}
	}
	done := i18n.F("%s is already on %s", d.Entry.Name, m.To)
	if len(files) > 0 {
		done = i18n.F("%d file(s) moved to %s", len(files), m.To)
	}
	if len(m.trashed) > 0 {
		done += i18n.F("; the originals are in the trash of %s", strings.Join(m.trashed, i18n.T(" and ##of")))
	}
	t.SetStage(transfer.StageDone, done)
	return nil
}

// sameFile reports whether b is a, or a copy of it: rclone keeps the date.
func sameFile(a, b RemoteEntry) bool {
	return a.Size == b.Size && !a.ModTime.IsZero() && a.ModTime.Sub(b.ModTime).Abs() < 2*time.Second
}

// sameEnds reports whether two files, a of size bytes and b, start and end the
// same up to upTo, which for containers only copies do.
func (opts DeleteOptions) sameEnds(ctx context.Context, a, b string, size, upTo int64) (bool, error) {
	var ends [2][]byte
	for i, target := range []string{a, b} {
		src, err := OpenRemoteSource(ctx, target, opts.RcloneBin, opts.RcloneFlags, []int64{size, upTo}[i])
		if err != nil {
			return false, err
		}
		defer src.Close()
		n := min(upTo, serveProbeBytes)
		ends[i] = make([]byte, 2*n)
		for part, off := range []int64{0, upTo - n} {
			buf := ends[i][int64(part)*n:][:n]
			if got, err := src.ReadAtContext(ctx, buf, off); got < len(buf) {
				return false, i18n.Errorf("compare the two %s: %w", path.Base(a), cmp.Or(err, io.ErrUnexpectedEOF))
			}
		}
	}
	return bytes.Equal(ends[0], ends[1]), nil
}

// inPlace reports whether f stays on the same remote of rclone, which can then
// just change its folder.
func (f moving) inPlace() bool { return account(f.RemotePath) == account(f.to) }

// account is what rclone calls the remote that target is on.
func account(target string) string {
	spec, _, _ := splitRcloneRemoteSpec(target)
	return strings.TrimSuffix(spec, ":")
}

// hasRoom refuses what doesn't fit on the remote that target is on. Remotes
// that don't tell are trusted.
func hasRoom(ctx context.Context, target string, need int64, opts DeleteOptions) error {
	if need == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, spaceWait)
	defer cancel()
	to := remoteOf(target)
	s, err := RemoteSpace(ctx, to, opts.RcloneBin, opts.RcloneFlags)
	switch {
	case err != nil || s.Free < 0 || s.Free >= need:
		return nil
	case s.Over():
		return i18n.Errorf("it doesn't fit on %s: it is over its limit (%s in use of %s) and takes no uploads", to, transfer.FormatBytes(s.Used), transfer.FormatBytes(s.Total))
	}
	return i18n.Errorf("it doesn't fit on %s: it takes %s, and there are %s free", to, transfer.FormatBytes(need), transfer.FormatBytes(s.Free))
}

func (m *mover) file(ctx context.Context, f moving) error {
	if !m.Tracker.WaitIfPaused(ctx.Done()) {
		return ctx.Err()
	}
	if !f.copied {
		if err := m.copy(ctx, f); err != nil {
			return err
		}
	}
	var (
		wg         sync.WaitGroup
		there, now RemoteEntry
		terr, nerr error
		args       []string
	)
	if f.copied { // rclone compared the others
		args = withMD5
	}
	wg.Go(func() { there, terr = m.stat(ctx, f.to, args...) })
	wg.Go(func() { now, nerr = statRemotePath(ctx, m.RcloneBin, m.RcloneFlags, f.RemotePath, args...) })
	wg.Wait()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case terr != nil:
		return i18n.Errorf("couldn't check the copy of %s on %s, so the original stayed: %w", f.Name, m.To, terr)
	case there.Size != f.Size:
		return i18n.Errorf("the copy of %s on %s has %s and not %s, so the original stayed", f.Name, m.To, transfer.FormatBytes(there.Size), transfer.FormatBytes(f.Size))
	case isNotFound(nerr): // gone from there, as after a move in place
		if !f.copied && !f.inPlace() {
			m.Tracker.Warn(i18n.F("%s left %s while it was being copied: if it was renamed, there are two now", f.RelPath, remoteOf(f.RemotePath)))
		}
		return nil
	case nerr != nil:
		return i18n.Errorf("%s was copied to %s, but the original couldn't be checked and stayed: %w", f.Name, m.To, nerr)
	case !sameFile(now, f.RemoteEntry):
		// The old one would be read instead of what replaced it.
		if err := m.rclone(ctx, "--drive-use-trash=true", "deletefile", f.to); err != nil {
			return i18n.Errorf("%s changed while it was being copied to %s, and the copy, which is the old one, wasn't deleted: %w", f.Name, m.To, err)
		}
		return i18n.Errorf("%s changed while it was being copied to %s: try again", f.Name, m.To)
	case there.MD5 != "" && now.MD5 != "" && !strings.EqualFold(there.MD5, now.MD5):
		return i18n.Errorf("%s of %s and the one of %s have the same size, but different contents (MD5): one of them must be damaged. Nothing was deleted: see which one opens well and delete the other, on the service's website or with rclone", f.Name, remoteOf(f.RemotePath), m.To)
	}
	if err := m.rclone(ctx, fmt.Sprintf("--drive-use-trash=%t", !m.Forever), "deletefile", f.RemotePath); err != nil && !isNotFound(err) {
		return i18n.Errorf("%s is already on %s, but the original wasn't deleted from %s: %w", f.Name, m.To, remoteOf(f.RemotePath), err)
	}
	if from := remoteOf(f.RemotePath); !m.Forever && !slices.Contains(m.trashed, from) && HasTrash(ctx, from, m.RcloneBin, m.RcloneFlags) {
		m.trashed = append(m.trashed, from)
	}
	return nil
}

func (opts DeleteOptions) rclone(ctx context.Context, flag string, args ...string) error {
	return runRcloneSimple(ctx, opts.RcloneBin, append(slices.Clone(opts.RcloneFlags), flag), args...) // the last one counts
}

// stat looks at what was just copied, which some services take a moment to
// show.
func (m *mover) stat(ctx context.Context, target string, args ...string) (e RemoteEntry, err error) {
	for try := range 3 {
		if try > 0 {
			select {
			case <-time.After(2 * time.Second):
			case <-ctx.Done():
				return e, ctx.Err()
			}
		}
		if e, err = statRemotePath(ctx, m.RcloneBin, m.RcloneFlags, target, args...); !isNotFound(err) {
			break
		}
	}
	return e, err
}

// copy puts f on the other remote, or moves it there if it is the same one of
// rclone.
func (m *mover) copy(ctx context.Context, f moving) error {
	if f.inPlace() {
		return m.transfer(ctx, f, "moveto", fmt.Sprintf("--drive-use-trash=%t", !m.Forever))
	}
	from := account(f.RemotePath)
	if m.through[from] == "" && GoogleMayCopy(ctx, f.RemotePath, f.to, m.RcloneBin, m.RcloneFlags) {
		m.Tracker.SetActivity(i18n.T("Google is copying from one account to the other, without passing through here"))
		reason, err := m.run(ctx, f, false, "copyto", "--server-side-across-configs")
		m.Tracker.ClearActivity("")
		if err == nil || ctx.Err() != nil {
			return err
		}
		if strings.Contains(reason, "notFound") { // which is no failure: hardly any account sees the other
			reason = i18n.F("%s can't see the backup folder of %s", account(f.to), from)
		} else {
			reason = i18n.F("Google didn't copy it directly (%s)", reason)
		}
		m.through[from] = i18n.F("Passing through here: %s", reason)
	}
	m.Tracker.SetActivity(m.through[from])
	return m.transfer(ctx, f, "copyto", "--server-side-across-configs=false")
}

// GoogleMayCopy reports whether both are on Google Drive, which copies from
// one account to the other by itself if the second sees the files of the first.
// Under a remote that encrypts, the copy would only open with the password of
// the original's.
func GoogleMayCopy(ctx context.Context, from, to, rcloneBin string, rcloneFlags []string) bool {
	a, okA := driveOf(ctx, from, rcloneBin, rcloneFlags)
	b, okB := driveOf(ctx, to, rcloneBin, rcloneFlags)
	return okA && okB && !a.wrapped && !b.wrapped
}

// transfer has rclone copy or move f, and says why if it can't.
func (m *mover) transfer(ctx context.Context, f moving, command, flag string) error {
	reason, err := m.run(ctx, f, true, command, flag)
	switch {
	case err == nil || ctx.Err() != nil:
		return err
	case strings.Contains(reason, "User rate limit exceeded."): // as rclone tells it from that of requests
		return i18n.Errorf("Google only takes some 750 GiB of uploads a day in each account, and that of %s got there: go on tomorrow (%s)", m.To, reason)
	case strings.Contains(reason, "storageQuotaExceeded"):
		return i18n.Errorf("it doesn't fit on %s: %s", m.To, reason)
	case strings.Contains(reason, "immutable file modified"):
		return i18n.Errorf("there already is another %s on %s", f.Name, m.To)
	}
	return i18n.Errorf("copy %s to %s: %w (%s)", f.Name, m.To, err, reason)
}

// run has rclone do it and tells how far it is, and what rclone says if aloud.
// The reason is the last it said.
func (m *mover) run(ctx context.Context, f moving, aloud bool, command, flag string) (reason string, err error) {
	bin, err := resolveRcloneBin(m.RcloneBin)
	if err != nil {
		return "", err
	}
	flags := filterReadFlags(m.RcloneFlags)
	args := []string{
		command, f.RemotePath, f.to,
		"--immutable", // never over something else
		"--retries", "1", "--use-json-log", "--stats", "1s", "--stats-log-level", "NOTICE",
		"--drive-stop-on-upload-limit", "--drive-stop-on-download-limit",
	}
	for name, value := range map[string]string{"--drive-chunk-size": cmp.Or(strings.TrimSpace(m.DriveChunkSize), "64M"), "--buffer-size": "64M"} {
		if !hasRcloneFlagPrefix(flags, name) {
			args = append(args, name, value)
		}
	}
	cmd := exec.CommandContext(ctx, bin, append(append(args, flags...), flag)...)
	cmd.Cancel = func() error { // it cleans up what it leaves half done
		_ = childproc.Resume(cmd)
		if cmd.Process.Signal(os.Interrupt) != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 10 * time.Second
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return "", err
	}
	if err := childproc.Start(cmd); err != nil {
		return "", i18n.Errorf("couldn't start rclone: %w", err)
	}
	ended := make(chan struct{})
	go m.pauseWith(ctx, cmd, ended)
	reason = m.follow(f, aloud, stderr)
	err = cmd.Wait()
	close(ended)
	if err == nil {
		m.Tracker.SetFileBytes(f.RelPath, f.Size, f.Size)
		return "", nil
	}
	m.Tracker.SetFileBytes(f.RelPath, 0, f.Size)
	return reason, cmp.Or(ctx.Err(), err)
}

// follow reads what rclone logs until it ends: how far it is, and the rest,
// of which the last line is why it failed.
func (m *mover) follow(f moving, aloud bool, log io.Reader) (last string) {
	sc := bufio.NewScanner(log)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var line struct {
			Msg   string `json:"msg"`
			Stats *struct {
				Bytes int64 `json:"bytes"`
			} `json:"stats"`
		}
		switch err := json.Unmarshal(sc.Bytes(), &line); {
		case err != nil:
			last = strings.TrimSpace(sc.Text())
		case line.Stats != nil:
			m.Tracker.SetFileBytes(f.RelPath, min(line.Stats.Bytes, f.Size), f.Size)
		default:
			last = lastReason(line.Msg)
			if aloud {
				m.Tracker.SetNotice("rclone: " + last)
			}
		}
	}
	m.Tracker.ClearActivity("rclone: " + last)
	_, _ = io.Copy(io.Discard, log)
	return last
}

// pauseWith stops cmd while the transfer is paused, which rclone can't do, and
// when players need the network.
func (m *mover) pauseWith(ctx context.Context, cmd *exec.Cmd, ended <-chan struct{}) {
	cant := i18n.T("A pause here comes after the file that is on its way")
	defer m.Tracker.ClearActivity(cant)
	var turns traffic.Turns
	childproc.SuspendWhile(cmd, ended, func() bool {
		paused := m.Tracker.IsPaused()
		if paused && !childproc.CanSuspend {
			m.Tracker.SetActivity(cant)
		} else {
			m.Tracker.ClearActivity(cant)
		}
		return paused || turns.Stop(ctx)
	})
}
