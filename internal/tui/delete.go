package tui

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

// deleteState is the window that asks before deleting (x): in the Remote and
// Local tabs, and for what the backup has more than once.
type deleteState struct {
	seq     int
	ret     ModalKind          // the window to go back to
	stop    context.CancelFunc // of the looking up
	found   *deleteFound       // nil while it is looked up
	forever bool               // past the trash
	yes     bool               // the button in focus
	total   int                // being deleted; 0 before the answer
	done    *atomic.Int32      // of them
	over    bool               // it was done, and something wasn't deleted
}

// removeAll deletes on this device. Tests keep it to their own folders.
var removeAll = os.RemoveAll

// deleteFound is what was asked to be deleted, with what comes with it.
type deleteFound struct {
	local bool
	keep  []string // what must not go from this device
	items []deleteItem
	trash bool     // a trash keeps it for a while, unless told otherwise
	mixed bool     // but not all of it
	doubt []string // containers with a copy that can't be counted on
	opts  archive.DeleteOptions
}

type deleteItem struct {
	name, where, what string
	size              int64
	lines             []string // what is lost with it; see backup.Fate.Lines
	loses             bool
	err               error // why it can't go, or didn't
	gone              bool

	remote archive.Found
	path   string // on this device
}

type msgDeleteFound struct {
	seq   int
	found *deleteFound
}

type msgDeleted struct {
	seq     int
	found   *deleteFound
	errs    []error // of each item
	forever bool
}

// --- Asking ---

// openDelete shows the window while look finds what there is to delete.
func (m *Model) openDelete(look func(ctx context.Context) *deleteFound) tea.Cmd {
	d := &m.del
	if d.stop != nil {
		d.stop()
	}
	ctx, stop := context.WithCancel(m.ctx)
	*d = deleteState{seq: d.seq + 1, ret: m.modal, stop: stop}
	m.modal, m.modalScroll = ModalDelete, 0
	seq := d.seq
	return func() tea.Msg {
		defer stop()
		return msgDeleteFound{seq, look(ctx)}
	}
}

func (m *Model) handleDeleteFound(msg msgDeleteFound) {
	if d := &m.del; msg.seq == d.seq { // the user may be asked about something else over it
		d.found = msg.found
	}
}

// deleteFromRemote asks about the marked containers, or else what is under
// the cursor.
func (m *Model) deleteFromRemote() tea.Cmd {
	return m.deleteRemote(m.remoteTargets())
}

func (m *Model) deleteRemote(targets []string) tea.Cmd {
	if len(targets) == 0 {
		return nil
	}
	opts := queue.DeleteOptions(m.settings, false)
	inv, open := m.backup.inv, m.openInLibrary()
	if inv == nil {
		inv = &backup.Inventory{}
	}
	return m.openDelete(func(ctx context.Context) *deleteFound {
		f := &deleteFound{opts: opts}
		var gone []archive.RemoteEntry
		for _, d := range archive.FindDeletions(ctx, targets, opts) {
			it := deleteItem{name: d.Entry.Name, where: whereOf(d), size: d.Size(), err: d.Err, remote: d}
			if it.err == nil {
				if it.err, it.lines = m.useOf(open, inRemote(d)); it.err == nil {
					gone = append(gone, d.Containers()...)
				}
			}
			f.items = append(f.items, it)
		}
		fates, doubt := inv.Fates(gone, lookRemote(ctx, opts))
		f.doubt = doubt
		for i := range f.items {
			if it := &f.items[i]; it.err == nil {
				n := len(it.remote.Containers())
				it.tellRemote(fates[:n])
				fates = fates[n:]
			}
		}
		f.trash, f.mixed = trashOf(ctx, f.items, opts)
		return f
	})
}

// whereOf names every folder that something goes from: the same one, or the
// parts of a container, may be on several remotes.
func whereOf(d archive.Found) string {
	all := d.Folders()
	if !d.Entry.IsDir {
		for _, f := range d.Files() {
			all = append(all, f.RemotePath)
		}
	}
	var dirs []string
	for _, p := range all {
		if dir, _ := archive.SplitRemoteParent(p); !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	return strings.Join(dirs, i18n.T(" and "))
}

// lookRemote tells how containers are now.
func lookRemote(ctx context.Context, opts archive.DeleteOptions) backup.Look {
	return func(targets []string) map[string]archive.RemoteEntry {
		out := make(map[string]archive.RemoteEntry, len(targets))
		for i, d := range archive.FindDeletions(ctx, targets, opts) {
			if d.Err == nil {
				out[targets[i]] = d.Entry
			}
		}
		return out
	}
}

func (it *deleteItem) tellRemote(fates []backup.Fate) {
	d := it.remote
	it.what = whatIn(d)
	for i, c := range d.Containers() {
		lines := fates[i].Lines()
		if _, _, ok := archive.BackupRemoteOf(c.RemotePath); !ok {
			lines = []string{i18n.T("It is outside the backup, so I don't know what is in it.")}
		}
		it.loses = it.loses || fates[i].Loses()
		if d.Entry.IsDir {
			it.lines = append(it.lines, glyphArchive+" "+c.Name+" · "+transfer.FormatBytes(c.TotalSize()))
			for _, l := range lines {
				it.lines = append(it.lines, "  "+l)
			}
			continue
		}
		it.lines = append(it.lines, lines...)
	}
}

// whatIn says in how many parts a container is, or what a folder has.
func whatIn(d archive.Found) string {
	files := d.Files()
	if !d.Entry.IsDir {
		if len(files) > 1 {
			return i18n.F("in %d parts", len(files))
		}
		return ""
	}
	containers := d.Containers()
	inside := make([]string, 0, 2)
	others := len(files)
	for _, c := range containers {
		others -= 1 + len(c.Parts)
	}
	switch n := len(containers); {
	case n == 1:
		inside = append(inside, i18n.T("1 container"))
	case n > 1:
		inside = append(inside, i18n.F("%d containers", n))
	}
	switch {
	case others == 1:
		inside = append(inside, i18n.T("1 other file"))
	case others > 1:
		inside = append(inside, i18n.F("%d other files", others))
	}
	return nonEmptyStr(strings.Join(inside, i18n.T(" and ")), i18n.T("empty folder"))
}

// trashOf tells whether some of the items go to a trash, and some don't.
func trashOf(ctx context.Context, items []deleteItem, opts archive.DeleteOptions) (trash, mixed bool) {
	asked := make(map[string]bool)
	no := false
	for _, it := range items {
		if it.err != nil {
			continue
		}
		targets := it.remote.Folders()
		for _, f := range it.remote.Files() {
			targets = append(targets, f.RemotePath)
		}
		for _, t := range targets {
			name, _, _ := strings.Cut(strings.TrimPrefix(t, ":"), ":")
			if asked[name] {
				continue
			}
			asked[name] = true
			if archive.HasTrash(ctx, t, opts.RcloneBin, opts.RcloneFlags) {
				trash = true
			} else {
				no = true
			}
		}
	}
	return trash, trash && no
}

// inRemote tells of a target whether it goes with d. The player and the
// library name a container as rclone does, without "remote:".
func inRemote(d archive.Found) func(paths.ParsedTarget) bool {
	return func(t paths.ParsedTarget) bool {
		return t.Kind == paths.TargetRemotePartial && d.Has(t.RemoteArchive) || t.Kind == paths.TargetAnitsu && d.Has(t.Raw)
	}
}

// inLocal is inRemote for something on this device.
func inLocal(p string) func(paths.ParsedTarget) bool {
	return func(t paths.ParsedTarget) bool {
		return t.Kind == paths.TargetLocal && (within(p, t.LocalPath) || within(t.LocalPath, p))
	}
}

func (m *Model) openInLibrary() []string {
	if m.library.srv == nil {
		return nil
	}
	return m.library.srv.Open()
}

// useOf finds what needs something that has contains. With a transfer or the
// player at it, it can't go. Of the rest, open in the library included, notes
// tell.
func (m *Model) useOf(open []string, has func(paths.ParsedTarget) bool) (busy error, notes []string) {
	is := func(t string) bool { return has(paths.ParseTarget(t)) }
	m.jobsMu.Lock()
	defer m.jobsMu.Unlock()
	for _, j := range m.jobs {
		if j.Done {
			continue
		}
		uses := j.uses
		if j.saved != nil {
			uses = slices.Concat(uses, j.saved.Targets)
			if j.Running && j.saved.DestDir != "" {
				for _, f := range j.Tracker.Snapshot().Files { // what it is writing
					uses = append(uses, paths.FormatLocalTarget(filepath.Join(j.saved.DestDir, filepath.FromSlash(f.Name))))
				}
			}
		}
		switch {
		case !slices.ContainsFunc(uses, is):
		case j.idle():
			notes = append(notes, i18n.F("! The transfer queue still needs this: %s", j.Label))
		default:
			return i18n.Errorf("it is in use: %s", j.Label), nil
		}
	}
	if slices.ContainsFunc(open, is) {
		notes = append(notes, i18n.T("! The library opened this a moment ago: someone may be watching."))
	}
	return nil, notes
}

// --- On this device ---

func (m *Model) deleteFromLocal() tea.Cmd {
	var files []string
	for _, t := range m.selectedList() {
		if pt := paths.ParseTarget(t); pt.Kind == paths.TargetLocal {
			files = append(files, filepath.Clean(pt.LocalPath))
		}
	}
	if len(files) == 0 && m.localCur < len(m.localVis) {
		files = append(files, m.localVis[m.localCur].Path)
	}
	// What is in a marked folder goes with it.
	files = slices.DeleteFunc(slices.Clone(files), func(p string) bool {
		return slices.ContainsFunc(files, func(o string) bool { return o != p && within(o, p) })
	})
	if len(files) == 0 {
		return nil
	}
	keep := localKeep(m.settings.DownloadDir)
	downloads := paths.ExpandLocalPath(m.settings.DownloadDir)
	inv, entries, remotes, open := m.backup.inv, m.backupEntries(), len(m.settings.Remotes()) > 0, m.openInLibrary()
	opts := archive.DeleteOptions{RcloneBin: m.settings.RcloneBin, RcloneFlags: slices.Clone(m.settings.RcloneFlags)}
	return m.openDelete(func(ctx context.Context) *deleteFound {
		f := &deleteFound{local: true, keep: keep}
		var loose []backup.Container
		var gone []archive.RemoteEntry
		for _, p := range files {
			it, videos := lookLocal(ctx, p, keep)
			if it.err == nil {
				var notes []string
				it.err, notes = m.useOf(open, inLocal(p))
				it.lines = append(it.lines, notes...)
				if downloads != "" && !within(filepath.Clean(downloads), p) {
					it.lines = append(it.lines, i18n.T("! It is outside the downloads folder."))
				}
			}
			if it.err == nil && len(videos) > 0 {
				for i := range videos {
					videos[i].Path = underAnime(videos[i].Path, downloads)
				}
				e := archive.RemoteEntry{Name: it.name, RemotePath: p, Size: it.size}
				gone, loose = append(gone, e), append(loose, backup.Loose(e, videos))
			}
			f.items = append(f.items, it)
		}
		if len(loose) == 0 || !remotes {
			return f
		}
		var fates []backup.Fate
		if inv != nil {
			ask, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			all := backup.Identify(ask, slices.Concat(inv.Containers, loose), entries(), false)
			fates, f.doubt = all.Fates(gone, lookRemote(ctx, opts))
		}
		for i := range f.items {
			it := &f.items[i]
			at := slices.IndexFunc(gone, func(e archive.RemoteEntry) bool { return e.RemotePath == it.path })
			switch {
			case at < 0:
			case inv == nil:
				it.lines = append(it.lines, i18n.T("? I haven't read the backup yet (D reads it), so I don't know whether this is in it."))
			default:
				it.loses = fates[at].Loses()
				it.lines = append(append(it.lines, i18n.T("Compared with the backup:")), fates[at].Lines()...)
			}
		}
		return f
	})
}

func within(dir, p string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
}

// underAnime is a file's path as a container would have it, from the folder
// of its anime on.
func underAnime(file, downloads string) string {
	if downloads != "" && within(downloads, file) {
		return strings.Trim(filepath.ToSlash(strings.TrimPrefix(file, downloads)), "/")
	}
	segs := strings.Split(filepath.ToSlash(file), "/")
	return strings.Join(segs[max(0, len(segs)-4):], "/")
}

// localKeep is what can't be deleted, nor what it is in.
func localKeep(downloads string) []string {
	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()
	exe, _ := os.Executable()
	var out []string
	for _, p := range []string{home, paths.ExpandLocalPath(downloads), config.ConfigDir(), config.DataDir(), config.CacheDir(), cwd, exe, os.Getenv("PREFIX")} {
		if p == "" || !filepath.IsAbs(p) {
			continue
		}
		out = append(out, filepath.Clean(p))
		if real, err := filepath.EvalSymlinks(p); err == nil && real != filepath.Clean(p) {
			out = append(out, real)
		}
	}
	return out
}

// mayDelete refuses what must not go: a whole disk, what is in keep, and
// what has it inside.
func mayDelete(p string, keep []string) (fs.FileInfo, error) {
	up := filepath.Dir(p)
	if !filepath.IsAbs(p) || filepath.Clean(p) != p || up == p {
		return nil, i18n.Error("it isn't a folder that can be deleted")
	}
	if slices.ContainsFunc(keep, func(k string) bool { return within(p, k) }) {
		return nil, i18n.Error("aniCLI needs this folder, or something in it: delete what is in it, not the folder")
	}
	info, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, i18n.Error("it isn't there any more")
	} else if err != nil {
		return nil, err
	}
	if parent, err := os.Stat(up); err == nil && info.Mode()&fs.ModeSymlink == 0 {
		mine, _ := deviceOf(info)
		if d, ok := deviceOf(parent); ok && d != mine {
			return nil, i18n.Error("it is a mounted disk, not a folder")
		}
	}
	return info, nil
}

// removeLocal deletes it, if it still may be and is what was shown.
func (it deleteItem) removeLocal(ctx context.Context, keep []string) error {
	now, _ := lookLocal(ctx, it.path, keep)
	if now.err != nil {
		return now.err
	}
	if now.size != it.size || now.what != it.what {
		return archive.ErrChanged
	}
	err := removeAll(it.path)
	if err == nil {
		return nil
	}
	if pe := (*fs.PathError)(nil); errors.As(err, &pe) && errors.Is(err, fs.ErrPermission) {
		err = errors.New(i18n.F("no permission to delete %s", filepath.Base(pe.Path)))
	}
	if left, _ := lookLocal(ctx, it.path, keep); left.size != it.size || left.what != it.what {
		err = i18n.Errorf("%w; a part was deleted", err)
	}
	return err
}

// lookLocal finds what goes with a file or a folder, and its videos.
func lookLocal(ctx context.Context, p string, keep []string) (it deleteItem, videos []backup.File) {
	it = deleteItem{name: filepath.Base(p), where: filepath.Dir(p), path: p}
	info, err := mayDelete(p, keep)
	if err != nil {
		it.err = err
		return it, nil
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		it.what = i18n.T("link: what it points to stays")
		return it, nil
	}
	dev, _ := deviceOf(info)
	files, writing := 0, ""
	err = filepath.WalkDir(p, func(file string, e fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		fi, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) { // gone meanwhile
			return nil
		} else if err != nil {
			return err
		}
		if d, ok := deviceOf(fi); ok && d != dev {
			return i18n.Errorf("another disk is mounted inside: %s", file)
		}
		if e.IsDir() {
			return nil
		}
		files++
		if !fi.Mode().IsRegular() {
			return nil
		}
		it.size += fi.Size()
		if transfer.IsVideoFile(file) {
			videos = append(videos, backup.File{Path: file, Size: fi.Size()})
		}
		if strings.HasSuffix(file, ".part") && time.Since(fi.ModTime()) < time.Minute {
			writing = e.Name()
		}
		return nil
	})
	if err != nil {
		it.err = err
		return it, nil
	}
	switch {
	case !info.IsDir():
	case files == 0:
		it.what = i18n.T("empty folder")
	case files == 1:
		it.what = i18n.T("folder with 1 file")
	default:
		it.what = i18n.F("folder with %d files", files)
	}
	if writing != "" {
		it.lines = append(it.lines, i18n.F("! %s changed less than a minute ago: it may be downloading now.", writing))
	}
	return it, videos
}

// --- Deleting ---

func (m *Model) handleDeleteKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	d := &m.del
	key := msg.String()
	if m.scrollModal(key) {
		return m, nil
	}
	leave := func() {
		d.stop()
		m.modal, m.modalScroll = d.ret, 0
	}
	asking := d.found != nil && d.total == 0 && !d.over && d.found.can() > 0
	switch key {
	case "esc", "q", "n", "N":
		if d.total > 0 {
			m.setToast(i18n.T("Still deleting; aniCLI tells you when it is done"), false)
		}
		leave()
	case "enter", " ":
		switch {
		case asking && d.yes:
			return m, m.startDelete()
		case d.found != nil && d.total == 0:
			leave()
		}
	case "y", "Y", "s", "S":
		if asking && i18n.Yes(key) {
			return m, m.startDelete()
		}
	case "left", "right", "tab", "shift+tab", "h", "l":
		d.yes = asking && !d.yes
	case "t", "T":
		if asking && d.found.trash {
			d.forever = !d.forever
		}
	}
	return m, nil
}

// scrollModal moves what a window that asks has to say, if key does that.
func (m *Model) scrollModal(key string) bool {
	switch key {
	case "up", "k":
		m.modalScroll--
	case "down", "j":
		m.modalScroll++
	case "pgup", "ctrl+b":
		m.modalScroll -= 8
	case "pgdown", "ctrl+f":
		m.modalScroll += 8
	case "home", "g":
		m.modalScroll = 0
	case "end", "G":
		m.modalScroll = 1 << 20
	default:
		return false
	}
	m.modalScroll = max(0, m.modalScroll) // drawing it knows how far it goes
	return true
}

// can is how many of the items can be deleted.
func (f *deleteFound) can() (n int) {
	for _, it := range f.items {
		if it.err == nil && !it.gone {
			n++
		}
	}
	return n
}

func (m *Model) startDelete() tea.Cmd {
	d := &m.del
	f, seq, ctx, forever := d.found, d.seq, m.ctx, d.forever
	done := new(atomic.Int32)
	d.total, d.done = f.can(), done
	m.deleting++
	return func() tea.Msg {
		out := msgDeleted{seq: seq, found: f, forever: forever, errs: make([]error, len(f.items))}
		var which []int
		for i, it := range f.items {
			if out.errs[i] = it.err; it.err == nil {
				which = append(which, i)
			}
		}
		f.remove(ctx, which, forever, func(i int, err error) {
			out.errs[i] = err
			done.Add(1)
		})
		var gone []string
		for _, i := range which {
			if out.errs[i] == nil {
				gone = append(gone, f.items[i].containers()...)
			}
		}
		if len(gone) > 0 {
			backup.Forget(gone)
		}
		return out
	}
}

func (f *deleteFound) remove(ctx context.Context, which []int, forever bool, done func(i int, err error)) {
	if f.local {
		for _, i := range which {
			done(i, f.items[i].removeLocal(ctx, f.keep))
		}
		return
	}
	opts := f.opts
	opts.Forever = forever
	ds := make([]archive.Found, len(which))
	for at, i := range which {
		ds[at] = f.items[i].remote
	}
	archive.DeleteRemote(ctx, ds, opts, func(at int, err error) { done(which[at], err) })
}

// containers are those of the backup that go with an item.
func (it deleteItem) containers() (out []string) {
	for _, c := range it.remote.Containers() {
		out = append(out, c.RemotePath)
	}
	return out
}

func (m *Model) handleDeleted(msg msgDeleted) tea.Cmd {
	m.deleting--
	f := msg.found
	var gone []deleteItem
	var failed []string
	for i := range f.items {
		it := &f.items[i]
		if it.err = msg.errs[i]; it.err == nil {
			it.gone = true
			gone = append(gone, *it)
		} else {
			failed = append(failed, it.name+": "+it.err.Error())
		}
	}
	var cmd tea.Cmd
	if f.local {
		m.localDeleted(gone)
	} else {
		cmd = m.remoteDeleted(gone, len(failed) > 0)
	}

	text := deletedText(gone, f, msg.forever)
	d := &m.del
	here := msg.seq == d.seq && m.modal == ModalDelete
	if msg.seq == d.seq {
		d.total = 0
	}
	switch {
	case len(failed) == 0:
		if here {
			m.modal, m.modalScroll = d.ret, 0
		}
		m.setToast(text, false)
	case here:
		d.over, d.yes, m.modalScroll = true, false, 0
	case len(failed) == 1:
		m.setToast(i18n.F("Not deleted: %s", failed[0]), true)
	default:
		m.setToast(i18n.F("%d weren't deleted. %s", len(failed), failed[0]), true)
	}
	return cmd
}

func deletedText(gone []deleteItem, f *deleteFound, forever bool) string {
	if len(gone) == 0 {
		return ""
	}
	size := int64(0)
	for _, it := range gone {
		size += it.size
	}
	what, went, off := gone[0].name, i18n.T("went to Google Drive's trash"), i18n.T("deleted##one")
	if len(gone) > 1 {
		what, went, off = nItens(len(gone)), i18n.T("went to Google Drive's trash##many"), i18n.T("deleted##many")
	}
	switch {
	case f.mixed && !forever: // of some, the space isn't free yet
		return what + " " + off
	case f.trash && !forever:
		return what + " " + went
	}
	return what + " " + off + " · " + i18n.F("%s freed", transfer.FormatBytes(size))
}

// remoteDeleted takes what was deleted off the screen, without waiting for
// the remote to be listed again. If something failed, a part of it may be
// gone, so the remote is asked.
func (m *Model) remoteDeleted(gone []deleteItem, failed bool) tea.Cmd {
	var targets, containers []string
	for _, it := range gone {
		targets = append(targets, it.remote.Entry.RemotePath)
		containers = append(containers, it.containers()...)
	}
	for t := range m.selected {
		if pt := paths.ParseTarget(t); pt.Kind == paths.TargetRemotePartial && slices.Contains(containers, pt.RemoteArchive) {
			delete(m.selected, t)
		}
	}
	for _, c := range containers {
		delete(m.peekCache, c)
		delete(m.backup.marked, c)
	}
	m.remoteLists.forget()
	m.remoteEntries = slices.DeleteFunc(slices.Clone(m.remoteEntries), func(e archive.RemoteEntry) bool { return slices.Contains(targets, e.RemotePath) })
	m.filterRemoteEntries()

	if b := &m.backup; b.inv != nil {
		b.gone = append(b.gone, containers...)
		b.inv = b.inv.Drop(containers)
		b.version++
		m.refreshBackup()
	}
	if failed {
		m.uploadsDone.Add(1) // has the backup read again
	}
	if m.remoteLoaded && (failed || m.remoteLoading) && m.remoteFilter == "" {
		name := ""
		if m.remoteCur < len(m.remoteVis) {
			name = m.remoteVis[m.remoteCur].Name
		}
		return m.openRemoteDir(m.remoteDir, name, true)
	}
	return nil
}

func (m *Model) localDeleted(gone []deleteItem) {
	is := func(p string) bool {
		return slices.ContainsFunc(gone, func(it deleteItem) bool { return within(it.path, p) })
	}
	for t := range m.selected {
		if pt := paths.ParseTarget(t); pt.Kind == paths.TargetLocal && is(filepath.Clean(pt.LocalPath)) {
			delete(m.selected, t)
		}
	}
	if !m.localLoaded {
		return
	}
	// The cursor goes to what comes after, or else before.
	focus := ""
	for i, e := range m.localVis {
		if is(e.Path) {
			continue
		}
		focus = e.Name
		if i >= m.localCur {
			break
		}
	}
	dir := m.localDir
	for is(dir) {
		dir = filepath.Dir(dir)
	}
	m.loadLocalDir(dir, focus)
}

// --- Drawing ---

// fateStyle is for a line that says what goes, by the sign it starts with.
func fateStyle(line string) lipgloss.Style {
	switch t := strings.TrimSpace(line); {
	case strings.HasPrefix(t, "✗"):
		return styleRed
	case strings.HasPrefix(t, "!"), strings.HasPrefix(t, "?"):
		return styleAmber
	case strings.HasPrefix(t, "✓"):
		return styleGreen
	case strings.HasPrefix(t, glyphArchive):
		return styleRowNormal
	}
	return styleMuted
}

func (m *Model) viewDeleteModal(w, h, boxW, innerW int) string {
	d := &m.del
	f := d.found
	if f == nil {
		lines := []string{"", styleCyan.Render(m.spin()) + styleMuted.Render(i18n.T(" Looking at what is there and whether there is another copy…")), ""}
		return m.renderScrollableModal(w, h, boxW, i18n.T("Delete"), lines, i18n.T("Esc Back"), -1)
	}
	title := i18n.T("Delete from the remote?")
	if f.local {
		title = i18n.T("Delete from this device?")
	}

	var body []string
	add := func(st func(...string) string, text string) { body = append(body, st(text)) }
	can := f.can()
	if len(f.items) > 1 && !d.over {
		var size int64
		lose := 0
		for _, it := range f.items {
			if it.err == nil {
				size += it.size
			}
			if it.loses {
				lose++
			}
		}
		add(styleRowNormal.Render, nItens(can)+" · "+transfer.FormatBytes(size))
		switch {
		case lose == 1:
			add(styleRed.Render, glyphErr+" "+i18n.T("1 of them has episodes that are nowhere else"))
		case lose > 1:
			add(styleRed.Render, i18n.F("%s %d of them have episodes that are nowhere else", glyphErr, lose))
		}
		body = append(body, "")
	}
	for i, it := range f.items {
		if i > 0 {
			body = append(body, "")
		}
		head := it.name
		if it.err == nil && (it.size > 0 || it.what == "") {
			head += " · " + transfer.FormatBytes(it.size)
		}
		add(styleAccent.Render, head)
		where := it.where
		if it.what != "" {
			where += " · " + it.what
		}
		add(styleDim.Render, "  "+where)
		switch {
		case it.gone:
			add(styleGreen.Render, i18n.F("  %s Deleted", glyphOK))
			continue
		case it.err != nil && d.over:
			add(styleRed.Render, i18n.F("  %s Not deleted: %s", glyphErr, it.err))
			continue
		case it.err != nil:
			add(styleRed.Render, i18n.F("  %s Can't be deleted: %s", glyphErr, it.err))
			continue
		}
		for _, l := range it.lines {
			add(fateStyle(l).Render, "  "+l)
		}
	}
	if len(f.doubt) > 0 && !d.over {
		body = append(body, "")
		add(styleAmber.Render, i18n.F("! I didn't count on %s: it went or changed after the backup was read, or the remote didn't answer.", backup.ShortTargets(f.doubt)))
	}

	switch {
	case d.total > 0:
		return m.renderPinnedModal(w, h, boxW, title, body, []string{
			styleCyan.Render(m.spin()) + styleMuted.Render(i18n.F(" Deleting… %d of %d", d.done.Load(), d.total)),
		}, i18n.T("Esc Leave it deleting"))
	case d.over || can == 0:
		return m.renderPinnedModal(w, h, boxW, title, body, buttonRow([]button{{i18n.T("Enter · Back"), true, false, "esc"}}, innerW), i18n.T("Esc Back"))
	}
	var end []string
	yes, hint := i18n.T("Y · Delete"), i18n.T("←→ Choose · Esc")
	switch {
	case f.local:
		end = append(end, styleAmber.Render(i18n.T("There is no trash here: it can't be undone.")))
	case f.trash && d.forever:
		end = append(end, styleRed.Render(i18n.T("Deletes for good: frees the space at once and can't be undone. t sends it to the trash.")))
		yes, hint = i18n.T("Y · Delete for good"), i18n.T("t Trash · Esc")
	case f.trash:
		text := i18n.F("It goes to Google Drive's trash: you can get it back for %d days, but it takes up space until then. t deletes it for good.", archive.TrashDays)
		if f.mixed {
			text = i18n.F("What is on Google Drive goes to its trash, for %d days; the rest can't be undone. t deletes it all for good.", archive.TrashDays)
		}
		end = append(end, styleMuted.Render(text))
		yes, hint = i18n.T("Y · To the trash"), i18n.T("t For good · Esc")
	default:
		end = append(end, styleAmber.Render(i18n.T("This remote may have no trash: assume that it can't be undone.")))
	}
	end = append(append(end, ""), buttonRow([]button{{yes, d.yes, true, "y"}, {i18n.T("N · Back"), !d.yes, false, "n"}}, innerW)...)
	return m.renderPinnedModal(w, h, boxW, title, body, end, hint)
}
