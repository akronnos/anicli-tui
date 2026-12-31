package archive

import (
	"archive/tar"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/filelock"
	"anicli-tui/internal/host"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// The second copy. Containers of the backup may be copied to a second place: a
// disk, or a folder at another service. It has the same folders as the backup,
// and the same files in them, so it opens like the backup does. What goes there
// is looked into on the way (through.go): that a container is damaged is better
// known while there is another copy of what is in it.
//
// Nothing is deleted there because the backup doesn't have it any more. A file
// that changed only takes the place of the old one if it, with the others of
// its container, has all that the old ones have.

// SecondOptions says how to copy containers to the second place.
type SecondOptions struct {
	DeleteOptions         // Forever is about what others take the place of there
	To             string // the second place: a folder of a remote, or of this device
	Password       string // to look into what is copied; without it, that isn't done
	Replace        bool   // also what has more there than in the backup
	Through        bool   // what Google would copy by itself passes by here, to be looked into
	Anew           bool   // that nothing is there any more is right
	DriveChunkSize string
	Tracker        *transfer.Tracker
	Aside          func() bool // others wait for this to end; may be nil
}

// TooLarge says why a disk doesn't take some files.
const TooLarge i18n.Text = "the disk takes no files over 4 GiB (it must be FAT32; with exFAT or NTFS it would)"

// ErrAside says that a transfer of many containers stopped to let others go
// first. It goes on from there when it is run again.
var ErrAside = i18n.Error("let the other transfers go first")

// Trouble is what didn't go well with some of many containers. The others are
// done.
type Trouble struct {
	Did     string   // what is done
	Damaged []string // what was read of the backup, or of what was checked
	Videos  []string // damaged ones in containers that are whole
	NoRoom  []string
	Large   []string // too large for the disk's file system
	Stayed  []string // as they were at the second place
	More    bool     // which has more of some of them than the backup: Replace is about those
	Failed  []error

	where string // the damaged ones are
}

func (t *Trouble) any() bool {
	return len(t.Damaged)+len(t.Videos)+len(t.NoRoom)+len(t.Large)+len(t.Stayed)+len(t.Failed) > 0
}

func (t *Trouble) Error() string {
	var out []string
	say := func(what string, names []string) {
		if n := len(names); n > 0 {
			if n > 4 {
				names = append(slices.Clone(names[:3]), i18n.F("%d more", n-3))
			}
			out = append(out, what+strings.Join(names, ", "))
		}
	}
	say(i18n.F("damaged%s: ", t.where), t.Damaged)
	say(i18n.T("damaged episodes: "), t.Videos)
	say(i18n.T("no room for: "), t.NoRoom)
	say(i18n.T(TooLarge)+": ", t.Large)
	say(i18n.T("stayed as it was in the second copy: "), t.Stayed)
	failed := make([]string, len(t.Failed))
	for i, err := range t.Failed {
		failed[i] = err.Error()
	}
	say(i18n.T("failed: "), failed)
	if t.Did != "" {
		out = append(out, t.Did)
	}
	return strings.Join(out, " · ")
}

// Unwrap lets others tell whether what failed may work later.
func (t *Trouble) Unwrap() []error { return t.Failed }

// SecondPlace is what was at the second place when it was last looked at.
type SecondPlace struct {
	Root    string
	At      time.Time
	files   map[string]placed // by their path below Root, each part by itself
	checked func(RemoteEntry) (Checked, bool)
}

// placed is a file at the second place.
type placed struct {
	RemoteEntry
	of time.Time // the date of the file that it is a copy of, which some services don't keep; zero if unknown
}

// is reports whether p is a copy of f, as far as dates and sizes tell.
func (p placed) is(f RemoteEntry) bool {
	return sameFile(f, p.RemoteEntry) || p.Size == f.Size && !p.of.IsZero() && p.of.Unix() == f.ModTime.Unix()
}

// Files counts the containers there, and says how much they take.
func (p *SecondPlace) Files() (containers int, bytes int64) {
	for rel, f := range p.files {
		if _, n := paths.SplitContainerPart(rel); f.IsArchive {
			bytes += f.Size
			if n <= 1 {
				containers++
			}
		}
	}
	return containers, bytes
}

// Lacks returns the files of e, a container of the backup with its parts, that
// the second place doesn't have, or has in another size, or damaged.
func (p *SecondPlace) Lacks(e RemoteEntry) (out []RemoteEntry) {
	for _, f := range filesOf(e) {
		_, rel, ok := BackupRemoteOf(f.RemotePath)
		if there, is := p.files[rel]; !ok || !is || there.Size != f.Size || p.spoiled(f, there) {
			out = append(out, f)
		}
	}
	return out
}

// spoiled reports whether there, the copy of f, was damaged on its way or on its
// disk, as far as a check told. In that case nothing of it has to be kept.
func (p *SecondPlace) spoiled(f RemoteEntry, there placed) bool {
	copied, _ := p.checked(there.RemoteEntry)
	original, _ := p.checked(f)
	return copied.Defect != "" && original.Defect == ""
}

// Of returns the files that the second place has of the container e.
func (p *SecondPlace) Of(e RemoteEntry) (out []RemoteEntry) {
	files := filesOf(e)
	for _, f := range files {
		_, rel, _ := BackupRemoteOf(f.RemotePath)
		if there, ok := p.files[rel]; ok {
			out = append(out, there.RemoteEntry)
		}
	}
	for _, f := range p.others(files) {
		out = append(out, f.RemoteEntry)
	}
	return out
}

// filesOf are a container and its parts.
func filesOf(e RemoteEntry) []RemoteEntry { return append([]RemoteEntry{e}, e.Parts...) }

// others returns the files that a container has at the second place besides
// files, which it has in the backup.
func (p *SecondPlace) others(files []RemoteEntry) (out []placed) {
	_, rel, _ := BackupRemoteOf(files[0].RemotePath)
	container, _ := paths.SplitContainerPart(rel)
	for there, f := range p.files {
		c, _ := paths.SplitContainerPart(there)
		if c == container && f.IsArchive && !slices.ContainsFunc(files, func(f RemoteEntry) bool {
			_, rel, _ := BackupRemoteOf(f.RemotePath)
			return rel == there
		}) {
			out = append(out, f)
		}
	}
	slices.SortFunc(out, func(a, b placed) int { return cmp.Compare(partNumber(a.RemoteEntry), partNumber(b.RemoteEntry)) })
	return out
}

// What was seen of the places is kept, as a disk or a service takes a while to
// tell, and may not be there. There are several once --to is used.

const placesKept = 5

func secondFile() string { return filepath.Join(config.DataDir(), "second.json") }

var secondMu sync.Mutex

func loadPlaces() (all []keptSecond) {
	if raw, err := os.ReadFile(secondFile()); err != nil || json.Unmarshal(raw, &all) != nil {
		return nil
	}
	return all
}

type keptSecond struct {
	Root  string       `json:"root"`
	At    time.Time    `json:"at"`
	Files []keptPlaced `json:"files"`
}

type keptPlaced struct {
	Path string `json:"p"`
	Size int64  `json:"s"`
	Mod  int64  `json:"m,omitempty"` // 0 until it was listed
	Of   int64  `json:"o,omitempty"`
}

// KnownSecond is the second place as it was when it was last looked at: nil if
// it never was.
func KnownSecond(root string) *SecondPlace {
	secondMu.Lock()
	defer secondMu.Unlock()
	root = cleanPlace(root)
	all := loadPlaces()
	at := slices.IndexFunc(all, func(k keptSecond) bool { return k.Root == root && root != "" })
	if at < 0 {
		return nil
	}
	k := all[at]
	p := &SecondPlace{Root: k.Root, At: k.At, files: make(map[string]placed, len(k.Files)), checked: CheckedFiles()}
	for _, f := range k.Files {
		p.put(f.Path, f.Size, f.Mod, f.Of)
	}
	return p
}

// put notes a file, with its date there and that of what it is a copy of, which
// are 0 if unknown.
func (p *SecondPlace) put(rel string, size, mod, of int64) {
	when := func(unix int64) (t time.Time) {
		if unix != 0 {
			t = time.Unix(unix, 0)
		}
		return t
	}
	p.files[rel] = placed{RemoteEntry{
		Name: path.Base(rel), RelPath: rel, RemotePath: transfer.JoinRclonePath(p.Root, rel),
		Size: size, ModTime: when(mod), IsArchive: IsArchiveName(rel),
	}, when(of)}
}

func (p *SecondPlace) save() {
	secondMu.Lock()
	defer secondMu.Unlock()
	unix := func(t time.Time) int64 {
		if t.IsZero() {
			return 0
		}
		return t.Unix()
	}
	k := keptSecond{Root: p.Root, At: p.At}
	for _, rel := range slices.Sorted(maps.Keys(p.files)) {
		f := p.files[rel]
		k.Files = append(k.Files, keptPlaced{rel, f.Size, unix(f.ModTime), unix(f.of)})
	}
	if err := os.MkdirAll(config.DataDir(), 0o700); err != nil {
		return
	}
	defer holdFile(secondFile())()
	all := slices.DeleteFunc(loadPlaces(), func(o keptSecond) bool { return o.Root == k.Root })
	all = append(all, k)
	slices.SortFunc(all, func(a, b keptSecond) int { return b.At.Compare(a.At) })
	if raw, err := json.Marshal(all[:min(len(all), placesKept)]); err == nil {
		_ = config.WriteFileSecure(secondFile(), raw)
	}
}

// holdFile keeps other aniCLIs from writing a file of theirs and ours until
// release is called.
func holdFile(name string) (release func()) {
	for range 50 { // another one is at it for a moment
		if lk, held, err := filelock.Try(name + ".lock"); err != nil || held {
			return lk.Release
		}
		time.Sleep(20 * time.Millisecond)
	}
	return func() {}
}

func cleanPlace(root string) string { return trimSlash(strings.TrimSpace(root)) }

// SecondGoneError says that the second place, a folder of this device, has
// nothing any more of what was there.
type SecondGoneError struct {
	Root       string
	Containers int
}

func (e *SecondGoneError) Error() string {
	return i18n.F("in %s there were %d container(s) of the second copy, and now there is none: is the disk connected?", e.Root, e.Containers)
}

// LookAtSecond lists what is at the second place root, and remembers it. A disk
// that isn't there is an error, as something else would be filled instead: a
// *SecondGoneError if something was there, unless that is right (anew).
func LookAtSecond(ctx context.Context, root string, anew bool, opts DeleteOptions) (*SecondPlace, error) {
	root = cleanPlace(root)
	local := !IsRcloneRemotePath(root)
	known := KnownSecond(root)
	if known == nil {
		known = &SecondPlace{}
	}
	if local {
		if err := attached(root); err != nil {
			return nil, err
		}
	}
	p := &SecondPlace{Root: root, At: time.Now(), files: make(map[string]placed), checked: CheckedFiles()}
	entries, err := ListRemote(ctx, ListOptions{RemoteDir: root, Recursive: true, IncludeAll: true, Alone: true, Fresh: true, RcloneBin: opts.RcloneBin, RcloneFlags: opts.RcloneFlags})
	if err != nil && !isNotFound(err) {
		if err = i18n.Errorf("see what is in %s: %w", root, err); local && !transfer.SameDisk(root, filepath.Dir(root)) {
			err = i18n.Errorf("use a folder of the disk just for the second copy, such as %s, as not everything on it can be read: %w", filepath.Join(root, "Anime"), err)
		}
		return nil, err
	}
	for _, e := range entries {
		for _, f := range filesOf(e) {
			if f.IsDir || IsOwnFile(f.RelPath) && !strings.HasSuffix(f.RelPath, partSuffix) {
				continue
			}
			mod, of := int64(0), int64(0)
			if !f.ModTime.IsZero() {
				mod = f.ModTime.Unix()
			}
			if k, ok := known.files[f.RelPath]; ok && k.Size == f.Size && !k.of.IsZero() && (k.ModTime.IsZero() || k.ModTime.Unix() == mod) {
				of = k.of.Unix()
			}
			p.put(f.RelPath, f.Size, mod, of)
		}
	}
	had, _ := known.Files()
	if n, _ := p.Files(); local && !anew && n == 0 && had > 0 {
		return nil, &SecondGoneError{root, had}
	}
	p.save()
	return p, nil
}

// attached tells why the folder root of this device can't be the second place
// now.
func attached(root string) error {
	if drive, ok := windowsDrive(root); ok && transfer.SameDisk(root, "/") {
		return i18n.Errorf("Windows' drive %s: doesn't show in Linux: with the disk connected, run `sudo mkdir -p /mnt/%s && sudo mount -t drvfs %s: /mnt/%s`",
			strings.ToUpper(drive), drive, strings.ToUpper(drive), drive)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := os.Stat(filepath.Dir(root)); err != nil {
		return i18n.Errorf("the folder %s doesn't exist: connect the disk, or create the folder", filepath.Dir(root))
	}
	return nil // it is made once something goes there
}

// SecondNote tells what is odd about a second place at root: that the disk
// meant may not be there. It is "" if nothing is.
func SecondNote(root string) string {
	root = cleanPlace(root)
	if root == "" || IsRcloneRemotePath(root) || runtime.GOOS != "linux" && runtime.GOOS != "android" || !transfer.SameDisk(root, config.DataDir()) {
		return ""
	}
	return i18n.F("%s is on the same disk as the system: if it was meant to be an external disk, that isn't mounted there", root)
}

// windowsDrive tells which drive of Windows p is on, under WSL.
func windowsDrive(p string) (letter string, ok bool) {
	rest, in := strings.CutPrefix(p, "/mnt/")
	letter, _, _ = strings.Cut(rest, "/")
	return letter, in && len(letter) == 1 && letter[0] >= 'a' && letter[0] <= 'z' && host.WSL()
}

// CopyToSecond has the second place have targets, containers or folders of the
// backup, as the backup does, one after the other. What is there already is
// skipped. What isn't as it should be ends in a *Trouble, after the others.
func CopyToSecond(ctx context.Context, targets []string, opts SecondOptions) error {
	if opts.Tracker == nil {
		opts.Tracker = transfer.NewTracker(opts.To, nil)
	}
	opts.Tracker.CountAs(transfer.WayMoved)
	s := &seconder{SecondOptions: opts, through: map[string]string{}, rows: map[string]string{}}
	s.trouble.where = i18n.T(" already in the backup")
	err := s.run(ctx, targets)
	if s.changed {
		RefreshRemoteListings(context.WithoutCancel(ctx))
	}
	switch {
	case err == nil, errors.Is(err, ErrAside):
	case ctx.Err() != nil:
		err = ctx.Err()
		opts.Tracker.SetStage(transfer.StageCancelled, i18n.F("Cancelled: %s##neutral", cmp.Or(s.did(), i18n.T("nothing was copied"))))
	default:
		opts.Tracker.SetError(err)
	}
	return err
}

type seconder struct {
	SecondOptions
	local   bool
	place   *SecondPlace
	through map[string]string // accounts that Google didn't copy from by itself, and why
	rows    map[string]string // what the files are listed under, by where they are
	trouble Trouble
	changed bool

	copied, had int   // containers
	bytes       int64 // copied
	unseen      int   // files that nobody looked into
}

var toCopy = purpose{verb: "copy##verb", order: "copy##order", anywhere: true, harmless: true}

// ContainersOf are the containers in d, without what aniCLI keeps for itself.
func ContainersOf(d Found) []RemoteEntry {
	return slices.DeleteFunc(d.Containers(), func(e RemoteEntry) bool { return IsOwnFile(e.RelPath) })
}

// FindCopies looks up what copying each of targets to the second place is about.
func FindCopies(ctx context.Context, targets []string, opts DeleteOptions) []Found {
	return find(ctx, targets, opts, toCopy, false)
}

func (s *seconder) run(ctx context.Context, targets []string) error {
	t := s.Tracker
	s.To = cleanPlace(s.To)
	if s.To == "" {
		return i18n.Error("where the second copy goes is missing: `anicli config set second_copy /mnt/d/Anime`, or other:folder")
	}
	if _, _, in := BackupRemoteOf(s.To); in {
		return i18n.Errorf("%s is part of the backup itself: the second copy has to be somewhere else", s.To)
	}
	s.local = !IsRcloneRemotePath(s.To)
	unlock, err := lockContainer(ctx, s.To, func() {
		t.SetStage(transfer.StageScanning, i18n.F("Waiting for another copy to %s to end…", s.To))
	})
	if err != nil {
		return err
	}
	defer unlock()
	t.SetStage(transfer.StageScanning, i18n.F("Looking at what is already in %s…", s.To))
	if s.place, err = LookAtSecond(ctx, s.To, s.Anew, s.DeleteOptions); err != nil {
		return err
	}
	s.tidy(ctx)
	if note := SecondNote(s.To); note != "" {
		t.Warn(note)
	}

	t.SetStage(transfer.StageScanning, i18n.T("Looking in the backup for what to copy…"))
	var todo []RemoteEntry
	seen := make(map[string]bool)
	for _, d := range find(ctx, targets, s.DeleteOptions, toCopy, false) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.Err != nil {
			s.trouble.Failed = append(s.trouble.Failed, fmt.Errorf("%s: %w", d.Entry.Name, d.Err))
			continue
		}
		for _, c := range ContainersOf(d) {
			if seen[c.RemotePath] {
				continue
			}
			seen[c.RemotePath] = true
			if s.asInBackup(c) {
				s.had++
				for _, f := range filesOf(c) { // which was said when it was copied, and is still so
					if was, _ := s.place.checked(f); was.Defect != "" {
						s.damaged(f, was.Defect)
					}
				}
				continue
			}
			todo = append(todo, c)
		}
	}
	var names []string
	var sizes []int64
	total := int64(0)
	for _, c := range todo {
		for _, f := range s.place.Lacks(c) {
			names, sizes = append(names, s.row(f)), append(sizes, f.Size)
			total += f.Size
		}
	}
	t.ResetTransferPhase(names, sizes, total)
	failed := 0 // in a row
	for i, c := range todo {
		if i > 0 && s.Aside != nil && s.Aside() {
			return ErrAside
		}
		t.SetStage(transfer.StageRunning, s.saying(i, len(todo), c))
		err := s.container(ctx, c)
		switch {
		case err == nil:
			failed = 0
		case ctx.Err() != nil, errors.Is(err, ErrAside):
			return err
		case errors.Is(err, errTooLarge): // the next one may be smaller
			s.trouble.Large = append(s.trouble.Large, fmt.Sprintf("%s (%s)", c.Name, transfer.FormatBytes(c.TotalSize())))
		default:
			s.fail(c, err)
			failed++
		}
		if failed == 3 { // the next ones would too
			s.trouble.Did = strings.Join(nonEmpty(s.did(), i18n.F("it stopped there, with %d left to copy", len(todo)-i-1)), "; ")
			return &s.trouble
		}
	}
	if s.trouble.any() {
		s.trouble.Did = s.did()
		return &s.trouble
	}
	t.SetStage(transfer.StageDone, cmp.Or(s.did(), i18n.T("nothing to copy")))
	return nil
}

func (s *seconder) damaged(f RemoteEntry, defect string) {
	s.trouble.Damaged = append(s.trouble.Damaged, fmt.Sprintf("%s (%s)", f.Name, defect))
	s.Tracker.Warn(i18n.F("%s is damaged in the backup already: %s", f.Name, defect))
}

func (s *seconder) fail(c RemoteEntry, err error) {
	s.trouble.Failed = append(s.trouble.Failed, fmt.Errorf("%s: %w", c.Name, err))
	s.Tracker.Warn(fmt.Sprintf("%s: %v", c.Name, err))
}

// row is what f is listed under: its name, or more of its path if another file
// has the same.
func (s *seconder) row(f RemoteEntry) string {
	if row, ok := s.rows[f.RemotePath]; ok {
		return row
	}
	row := f.Name
	if slices.Contains(slices.Collect(maps.Values(s.rows)), row) {
		row = f.RemotePath
	}
	s.rows[f.RemotePath] = row
	return row
}

// passes shows that files aren't copied, and why.
func (s *seconder) passes(files []RemoteEntry, why string) {
	for _, f := range files {
		s.Tracker.UpdateFile(s.row(f), -1, 0, "skipped", why)
	}
}

func nonEmpty(all ...string) []string {
	return slices.DeleteFunc(all, func(s string) bool { return s == "" })
}

func (s *seconder) saying(i, n int, c RemoteEntry) string {
	what := i18n.F("Copying %s", c.Name)
	if n > 1 {
		what = i18n.F("Copying %d of %d: %s", i+1, n, c.Name)
	}
	return i18n.F("%s to %s", what, s.To)
}

// did says what was done so far.
func (s *seconder) did() string {
	var out []string
	if s.copied > 0 {
		out = append(out, i18n.F("%d container(s) copied to %s (%s)", s.copied, s.To, transfer.FormatBytes(s.bytes)))
	}
	if s.had > 0 {
		out = append(out, i18n.F("%d already there", s.had))
	}
	if s.unseen > 0 {
		out = append(out, i18n.F("%d file(s) not looked into", s.unseen))
	}
	return strings.Join(out, "; ")
}

// asInBackup reports whether the second place has c just as the backup does.
// Services that don't keep dates need a closer look (same).
func (s *seconder) asInBackup(c RemoteEntry) bool {
	files := filesOf(c)
	return len(s.place.others(files)) == 0 && !slices.ContainsFunc(files, func(f RemoteEntry) bool {
		_, rel, _ := BackupRemoteOf(f.RemotePath)
		there, ok := s.place.files[rel]
		return !ok || !there.is(f) || s.place.spoiled(f, there)
	})
}

// going is a file on its way to the second place.
type going struct {
	RemoteEntry
	rel   string  // where it is there, below the root
	old   bool    // another one is there
	bad   bool    // which is a copy of it that a check found damaged
	to    string  // where it is copied to: its place, unless it has to wait for the others of its container
	found Finding // what was seen on the way
}

// container has the second place have c as the backup does by now. Files that
// take the place of others only do once all are there and whole.
func (s *seconder) container(ctx context.Context, c RemoteEntry) error {
	t := s.Tracker
	for place, name := range (Found{Entry: c}).locks() {
		unlock, err := lockContainer(ctx, place, func() {
			t.SetActivity(i18n.F("Waiting for another transfer of %s to end…", name))
		})
		t.SetActivity("")
		if err != nil {
			return err
		}
		defer unlock()
	}
	d := find(ctx, []string{c.RemotePath}, s.DeleteOptions, toCopy, true)[0] // an upload may have ended since
	if err := cmp.Or(ctx.Err(), d.Err); err != nil {
		return err
	}
	c = d.Entry
	files := filesOf(c)
	var todo []*going
	need, replaces := int64(0), false
	for i, f := range files {
		_, rel, ok := BackupRemoteOf(f.RemotePath)
		if !ok {
			s.fail(c, i18n.Errorf("%s isn't on any of the backup's remotes", f.RemotePath))
			return nil
		}
		if slices.ContainsFunc(files[:i], func(o RemoteEntry) bool { _, r, _ := BackupRemoteOf(o.RemotePath); return r == rel }) {
			s.fail(c, i18n.Error("there are two files with that name in the backup, and the second copy can only have one: join them first (J in the Remote tab, or `anicli remote join`)"))
			return nil
		}
		g := &going{RemoteEntry: f, rel: rel}
		if there, ok := s.place.files[rel]; ok {
			same, begun, err := s.same(ctx, f, there)
			if err != nil {
				return err
			}
			if same {
				continue
			}
			g.old, g.bad = true, begun && s.place.spoiled(f, there)
			replaces = replaces || !begun
		}
		todo = append(todo, g)
		need += f.Size
	}
	stale := s.place.others(files)
	if len(todo)+len(stale) == 0 {
		s.had++
		return nil
	}
	stays := func(name, why string, files ...RemoteEntry) {
		s.trouble.Stayed = append(s.trouble.Stayed, name+" ("+why+")")
		s.passes(files, why)
	}
	if replaces = replaces || len(stale) > 0; replaces {
		known := false
		for _, g := range todo {
			if was, _ := s.place.checked(g.RemoteEntry); was.Defect != "" {
				s.damaged(g.RemoteEntry, was.Defect)
				known = true
			}
		}
		if known {
			stays(c.Name, i18n.T(isDamaged), files...)
			return nil
		}
		if !s.Replace {
			more, err := s.more(ctx, c, stale)
			if errors.Is(err, errBroken) {
				var why string
				if why, err = s.look(ctx, files); why != "" {
					stays(c.Name, why, files...)
					return nil
				}
			}
			if err != nil {
				return err
			}
			if more != "" {
				s.trouble.More = true
				stays(c.Name, more, files...)
				return nil
			}
		}
	}
	if !s.fits(ctx, todo, need) {
		s.trouble.NoRoom = append(s.trouble.NoRoom, fmt.Sprintf("%s (%s)", c.Name, transfer.FormatBytes(need)))
		s.passes(files, i18n.T("doesn't fit"))
		return nil
	}

	whole := true
	for _, g := range todo {
		if err := s.file(ctx, g); err != nil {
			if ctx.Err() == nil && !errors.Is(err, ErrAside) {
				t.UpdateFile(s.row(g.RemoteEntry), -1, 0, "error", err.Error())
			}
			return err
		}
		whole = whole && g.found.Defect == ""
	}
	if replaces && !whole { // what is there may be better, and nothing else is
		for _, g := range todo {
			if err := s.remove(ctx, g.to); err != nil {
				return err
			}
		}
		stays(c.Name, i18n.T(isDamaged), files...)
		return nil
	}
	settled := false
	for _, g := range todo {
		if g.bad && g.found.Defect != "" { // both are damaged, so the one there may be better
			if err := s.remove(ctx, g.to); err != nil {
				return err
			}
			stays(g.Name, i18n.T(isDamaged), g.RemoteEntry)
			continue
		}
		if err := s.settle(ctx, g); err != nil {
			return err
		}
		settled = true
	}
	for _, f := range stale { // what is in them came with the others
		if err := s.remove(ctx, f.RemotePath); err != nil {
			return i18n.Errorf("the second copy doesn't need %s any more, and it couldn't be deleted: %w", f.Name, err)
		}
		delete(s.place.files, f.RelPath)
		s.place.save()
	}
	if settled {
		s.copied++
	}
	return nil
}

// at is where rel is at the second place.
func (s *seconder) at(rel string) string { return transfer.JoinRclonePath(s.To, rel) }

func some(names []string) string {
	if n := len(names); n > 3 {
		return strings.Join(names[:2], ", ") + i18n.F(" and %d more", n-2)
	}
	return strings.Join(names, ", ")
}

// same reports whether there, at the second place, is f. Its date is set to
// that of f then, for it to be known at once the next time. begun says that it
// was to be f, but was cut short or damaged.
func (s *seconder) same(ctx context.Context, f RemoteEntry, there placed) (same, begun bool, err error) {
	spoiled := s.place.spoiled(f, there)
	switch {
	case there.is(f):
		return !spoiled, spoiled, nil
	case there.Size > f.Size:
		return false, false, nil
	case there.Size < serveProbeBytes: // not even its salt is there
		return false, true, nil
	}
	like, err := s.sameEnds(ctx, f.RemotePath, there.RemotePath, f.Size, there.Size)
	if err != nil || !like || there.Size < f.Size || spoiled {
		return false, like, err
	}
	s.has(ctx, there.RelPath, f)
	return true, false, nil
}

// has gives a copy of f that is at the second place its date, and notes it.
func (s *seconder) has(ctx context.Context, rel string, f RemoteEntry) {
	of := int64(0)
	if !f.ModTime.IsZero() {
		of = f.ModTime.Unix()
	}
	s.place.put(rel, f.Size, s.date(ctx, s.at(rel), f.ModTime), of)
	s.place.save()
}

// date sets the date of a file there, and returns the one that it has now: 0 if
// that isn't known, as not every service can.
func (s *seconder) date(ctx context.Context, target string, mod time.Time) int64 {
	if s.local {
		if !mod.IsZero() {
			_ = os.Chtimes(target, mod, mod)
		}
		if st, err := os.Stat(target); err == nil {
			return st.ModTime().Unix()
		}
		return 0
	}
	if mod.IsZero() || runRcloneSimple(ctx, s.RcloneBin, s.RcloneFlags, "touch", "--no-create", "--timestamp", mod.UTC().Format("2006-01-02T15:04:05.999999999"), target) != nil {
		return 0
	}
	return mod.Unix()
}

// errBroken is that of a container of the backup that isn't whole, going by its
// index, or that has another password.
var errBroken = i18n.Error("its index in the backup is incomplete, or it has another password")

const isDamaged, isLocked i18n.Text = "the backup's is damaged", "the backup's can't be opened with this password"

// look reads files of such a container to their end, and tells why they are
// better not copied over what is there.
func (s *seconder) look(ctx context.Context, files []RemoteEntry) (why string, err error) {
	c := &checker{CheckOptions: CheckOptions{DeleteOptions: s.DeleteOptions, Password: s.Password, Tracker: s.Tracker}}
	for _, f := range files {
		if was, ok := s.place.checked(f); ok && was.Defect == "" {
			continue
		}
		if ok, err := opensWith(ctx, f, s.Password, s.DeleteOptions); err != nil {
			return "", err
		} else if !ok {
			why = cmp.Or(why, i18n.T(isLocked))
			continue
		}
		found, err := c.file(ctx, f, s.row(f))
		if err != nil {
			return "", err
		}
		if err := noteChecked(f, found); err != nil {
			s.Tracker.Warn(err.Error())
		}
		if found.Defect != "" {
			s.damaged(f, found.Defect)
			why = i18n.T(isDamaged)
		}
	}
	if why == "" {
		return "", errBroken
	}
	return why, nil
}

// more tells what a container has at the second place and not in the backup any
// more, where it is c: "" if that is nothing. stale are the files of it that
// only the second place has.
func (s *seconder) more(ctx context.Context, c RemoteEntry, stale []placed) (string, error) {
	if s.Password == "" {
		return i18n.T("without the password there is no telling whether it has more"), nil
	}
	looking := i18n.T("Looking whether the second copy has more than the backup…")
	s.Tracker.SetActivity(looking)
	defer s.Tracker.ClearActivity(looking)
	peek := func(files []RemoteEntry) (*ArchiveIndex, error) {
		return peekWithParts(ctx, files[0].RemotePath, PeekOptions{Password: s.Password, RcloneBin: s.RcloneBin, RcloneFlags: s.RcloneFlags, KnownSize: files[0].Size, Once: true},
			func() (RemoteEntry, error) { return RemoteEntry{Parts: files[1:]}, nil })
	}
	broken := func(err error) bool {
		return slices.ContainsFunc([]error{crypto.ErrInvalidPadding, crypto.ErrInvalidHeader, tar.ErrHeader, io.ErrUnexpectedEOF}, func(e error) bool { return errors.Is(err, e) })
	}
	now, err := peek(filesOf(c))
	switch {
	case broken(err) || err == nil && (len(now.Warnings) > 0 || !complete(now)):
		return "", errBroken
	case err != nil:
		return "", i18n.Errorf("read its index in the backup, to know whether the second copy has more: %w", err)
	}
	size, ours := make(map[string]int64), make(map[string]bool)
	for _, e := range now.Entries {
		if e.Was != "" {
			size[entryKey(e.Was)] = e.Size
		}
	}
	for _, e := range now.Entries {
		size[entryKey(e.Path)] = e.Size
	}
	for _, f := range now.each() {
		ours[f.salt()] = true
	}
	var theirs []RemoteEntry
	for _, f := range stale {
		theirs = append(theirs, f.RemoteEntry)
	}
	for _, f := range filesOf(c) {
		_, rel, _ := BackupRemoteOf(f.RemotePath)
		if there, ok := s.place.files[rel]; ok {
			theirs = append(theirs, there.RemoteEntry)
		}
	}
	slices.SortStableFunc(theirs, func(a, b RemoteEntry) int { return cmp.Compare(partNumber(a), partNumber(b)) })
	before, err := peek(theirs)
	switch {
	case broken(err):
		return i18n.T("the one there is incomplete or has another password"), nil
	case err != nil:
		return "", i18n.Errorf("read its index in the second copy: %w", err)
	case len(before.Warnings) > 0:
		return i18n.F("there, %s", before.Warnings[0]), nil
	}
	var only, other []string
	for _, e := range before.Entries {
		name := path.Base(e.Path)
		n, ok := size[entryKey(e.Path)]
		if !ok && e.Was != "" {
			n, ok = size[entryKey(e.Was)]
		}
		switch {
		case e.IsDir || ok && n == e.Size || strings.HasPrefix(name, "cover."):
		case ours[before.file(e.Part).salt()]: // it was moved or deleted in the same file since
		case ok:
			other = append(other, name)
		default:
			only = append(only, name)
		}
	}
	var has []string
	if len(only) > 0 {
		has = append(has, i18n.F("only it has %s", some(only)))
	}
	if len(other) > 0 {
		has = append(has, i18n.F("it has another version of %s", some(other)))
	}
	return strings.Join(has, i18n.T(", and ")), nil
}

// fits reports whether need bytes fit at the second place, of which some may
// be there from an earlier try.
func (s *seconder) fits(ctx context.Context, files []*going, need int64) bool {
	if s.local {
		for _, g := range files {
			if st, err := os.Stat(s.partOf(g)); err == nil {
				need -= min(st.Size(), g.Size)
			}
		}
		if transfer.RoomAt(s.To).Fits(need) {
			return true
		}
		for _, g := range files { // which take room for nothing
			_ = os.Remove(s.partOf(g))
		}
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, spaceWait)
	defer cancel()
	space, err := RemoteSpace(ctx, s.To, s.RcloneBin, s.RcloneFlags)
	return err != nil || space.Free < 0 || space.Free >= need // one that doesn't tell is trusted
}

const copying = ".copiando" // what the name of a file ends in on a remote until it takes the place of another

// file copies g to where it waits for its place, and looks into it on the way.
func (s *seconder) file(ctx context.Context, g *going) error {
	if !s.Tracker.WaitIfPaused(ctx.Done()) {
		return ctx.Err()
	}
	send := s.send
	switch g.to = s.at(g.rel); {
	case s.local:
		g.to, send = s.partOf(g), s.write
	case g.old:
		g.to += copying
	}
	told := "" // the MD5 that the service has of it
	if md5Known(ctx, g.RemotePath, s.RcloneBin, s.RcloneFlags) {
		if it, err := lsjsonStat(ctx, s.RcloneBin, s.RcloneFlags, g.RemotePath, withMD5...); err == nil {
			told = it.Hashes.MD5
		}
	}
	for again := false; ; again = true {
		if err := send(ctx, g); err != nil {
			return err
		}
		if told == "" || g.found.MD5 == "" || strings.EqualFold(told, g.found.MD5) {
			break
		}
		if err := s.remove(ctx, g.to); err != nil {
			return i18n.Errorf("it came damaged, and %s couldn't be deleted: %w", g.to, err)
		}
		if again {
			return i18n.Error("what came isn't what the service says it has (MD5), twice in a row: try later")
		}
		s.Tracker.Warn(i18n.F("%s came damaged, so it had to come again", g.Name))
	}
	s.bytes += g.Size
	if g.found.Defect != "" {
		g.found.MD5 = "" // which isn't what it should be
	}
	if err := noteChecked(g.RemoteEntry, g.found); err != nil {
		s.Tracker.Warn(err.Error())
	}
	if g.found.Defect != "" {
		s.damaged(g.RemoteEntry, g.found.Defect)
	} else if !g.found.Opens {
		s.unseen++
	}
	for _, v := range g.found.Videos { // which is as it is in the backup: that it is copied is right
		s.Tracker.Warn(v.String())
	}
	row := s.row(g.RemoteEntry)
	s.Tracker.UpdateFile(row, g.Size, g.Size, "ok", "")
	s.Tracker.IncDoneFiles()
	return nil
}

// settle puts g in its place, with its date.
func (s *seconder) settle(ctx context.Context, g *going) error {
	// This takes a moment, and is better not left halfway.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), swapWait)
	defer cancel()
	dest := s.at(g.rel)
	if s.local {
		if err := os.Rename(g.to, dest); err != nil {
			return err
		}
		if d, err := os.Open(filepath.Dir(dest)); err == nil {
			_ = d.Sync()
			_ = d.Close()
		}
	} else {
		s.changed = true
		if g.to != dest {
			if err := s.remove(ctx, dest); err != nil {
				return i18n.Errorf("delete the old one from the second copy: %w", err)
			}
			if err := s.rename(ctx, g.to, dest); err != nil {
				return i18n.Errorf("the new one is whole in %s, but didn't get its name: %w", path.Base(g.to), err)
			}
		}
	}
	s.has(ctx, g.rel, g.RemoteEntry)
	there := s.place.files[g.rel].RemoteEntry
	if there.ModTime.IsZero() { // nobody could tell it from another one later
		g.found = Finding{}
	}
	if err := noteOther(there, g.found); err != nil {
		s.Tracker.Warn(err.Error())
	}
	return nil
}

// tidy sees to what copies that were killed left at the second place: a file
// whose old one is gone already takes its place, as it was whole by then. Others
// are only in the way after a while.
func (s *seconder) tidy(ctx context.Context) {
	for _, rel := range slices.Sorted(maps.Keys(s.place.files)) {
		f := s.place.files[rel]
		old := time.Since(f.ModTime) > oldLeft
		if s.local {
			if old && strings.HasPrefix(f.Name, partPrefix) && strings.HasSuffix(f.Name, partSuffix) && s.remove(ctx, f.RemotePath) == nil {
				delete(s.place.files, rel)
			}
			continue
		}
		final, is := strings.CutSuffix(rel, copying)
		if !is || !IsArchiveName(final) {
			continue
		}
		if _, there := s.place.files[final]; !there && s.rename(ctx, f.RemotePath, s.at(final)) == nil {
			s.place.put(final, f.Size, 0, 0)
			delete(s.place.files, rel)
			s.changed = true
		} else if there && old && s.remove(ctx, f.RemotePath) == nil {
			delete(s.place.files, rel)
			s.changed = true
		}
	}
}

const oldLeft = 14 * 24 * time.Hour

// remove deletes a file at the second place, unless it is gone.
func (s *seconder) remove(ctx context.Context, target string) error {
	if s.local {
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := s.rclone(ctx, fmt.Sprintf("--drive-use-trash=%t", !s.Forever), "deletefile", target); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

// send copies g to a remote.
func (s *seconder) send(ctx context.Context, g *going) error {
	if _, left := s.place.files[g.rel+copying]; left && g.old {
		if err := s.remove(ctx, g.to); err != nil {
			return err
		}
	}
	from := account(g.RemotePath)
	look := g.bad && s.Password != "" // the original may be what is damaged
	if s.through[from] == "" && !s.Through && !look && GoogleMayCopy(ctx, g.RemotePath, g.to, s.RcloneBin, s.RcloneFlags) {
		if err := s.direct(ctx, g); err == nil || ctx.Err() != nil {
			return cmp.Or(ctx.Err(), err)
		}
		s.through[from] = i18n.T("Passing through here: Google didn't copy it directly")
	}
	s.Tracker.SetActivity(s.through[from])
	src, err := OpenRemoteStreamSource(ctx, g.RemotePath, s.RcloneBin, s.RcloneFlags, g.Size)
	if err != nil {
		return err
	}
	defer src.Close()
	bin, err := resolveRcloneBin(s.RcloneBin)
	if err != nil {
		return err
	}
	on, isDrive := driveOf(ctx, g.to, s.RcloneBin, s.RcloneFlags)
	rcat := transfer.Rcat{
		Bin: bin, Flags: s.RcloneFlags, DriveChunkSize: cmp.Or(strings.TrimSpace(s.DriveChunkSize), "64M"),
		Target: g.to, Name: g.Name, Size: g.Size, Tracker: s.Tracker,
		KeepsCut: !isDrive || on.wrapped, // Google Drive drops it
	}
	_, err = rcat.Send(ctx, func(rcat func(io.Reader) error) error {
		stream, err := src.OpenRangeStream(ctx, 0, g.Size, s.Tracker)
		if err != nil {
			return err
		}
		defer stream.Close()
		in := lookInto(s.Password)
		defer func() { g.found = in.finish() }()
		return rcat(io.TeeReader(stream, io.MultiWriter(in, &rowProgress{t: s.Tracker, name: s.row(g.RemoteEntry), size: g.Size})))
	})
	return err
}

// rowProgress shows how much of a file passed by.
type rowProgress struct {
	t       *transfer.Tracker
	name    string
	n, size int64
}

func (r *rowProgress) Write(p []byte) (int, error) {
	r.n += int64(len(p))
	r.t.SetFileBytes(r.name, r.n, r.size)
	return len(p), nil
}

// direct has Google copy g from one account to the other by itself. Nobody
// looks into it then, but Google tells whether the copy is the same.
func (s *seconder) direct(ctx context.Context, g *going) error {
	doing := i18n.T("Google is copying it directly, without passing through here")
	s.Tracker.SetActivity(doing)
	defer s.Tracker.ClearActivity(doing)
	m := mover{MoveOptions: MoveOptions{DeleteOptions: s.DeleteOptions, To: s.To, DriveChunkSize: s.DriveChunkSize, Tracker: s.Tracker}}
	f := moving{RemoteEntry: g.RemoteEntry, to: g.to}
	f.RelPath = s.row(g.RemoteEntry)
	if _, err := m.run(ctx, f, false, "copyto", "--server-side-across-configs"); err != nil {
		return err
	}
	there, err := m.stat(ctx, g.to, withMD5...)
	if err == nil && there.Size != g.Size {
		err = i18n.Errorf("the copy has %s and not %s", transfer.FormatBytes(there.Size), transfer.FormatBytes(g.Size))
	}
	g.found = Finding{MD5: there.MD5}
	return err
}

var md5Tellers sync.Map // by remote, with the flags -> bool

// md5Known reports whether the service that has target knows the MD5 of its
// files. Others would read all of a file to tell.
func md5Known(ctx context.Context, target, rcloneBin string, rcloneFlags []string) bool {
	spec, _, isRemote := splitRcloneRemoteSpec(target)
	if !isRemote {
		return false
	}
	flags := filterReadFlags(rcloneFlags)
	key := spec + "\x00" + strings.Join(flags, "\x00")
	if known, ok := md5Tellers.Load(key); ok {
		return known.(bool)
	}
	bin, err := resolveRcloneBin(rcloneBin)
	if err != nil {
		return false
	}
	out, err := childproc.Output(exec.CommandContext(ctx, bin, slices.Concat([]string{"backend", "features"}, flags, []string{spec})...))
	var is struct {
		Hashes   []string
		Features struct{ SlowHash bool }
	}
	if err != nil || json.Unmarshal(out, &is) != nil {
		return false
	}
	known := slices.Contains(is.Hashes, "md5") && !is.Features.SlowHash
	md5Tellers.Store(key, known)
	return known
}
