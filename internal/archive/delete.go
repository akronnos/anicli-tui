package archive

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// TrashDays is how long Google Drive keeps what is in its trash.
const TrashDays = 30

// DeleteOptions says how to delete from a remote.
type DeleteOptions struct {
	RcloneBin   string
	RcloneFlags []string
	Forever     bool     // past the trash of a remote that has one (HasTrash)
	Keep        []string // what can't go, besides the folder of the backup
}

// Found is something on a remote with all that goes with it, as it was when it
// was looked up to be deleted or moved.
type Found struct {
	Entry  RemoteEntry   // a container has its parts
	Inside []RemoteEntry // everything in a folder, on every remote of the backup
	Err    error         // why it can't go

	unfinished []RemoteEntry // what a join of it that was killed left there
}

// Folders are where a folder is: the same one may be on several remotes.
func (d Found) Folders() []string {
	if !d.Entry.IsDir {
		return nil
	}
	return append([]string{d.Entry.RemotePath}, d.Entry.Twins...)
}

// Containers are the containers that go, each with its parts.
func (d Found) Containers() (out []RemoteEntry) {
	for _, e := range append([]RemoteEntry{d.Entry}, d.Inside...) {
		if e.IsArchive {
			out = append(out, e)
		}
	}
	return out
}

// Files are all the files that go.
func (d Found) Files() (out []RemoteEntry) {
	for _, e := range append([]RemoteEntry{d.Entry}, d.Inside...) {
		if !e.IsDir {
			out = append(append(out, e), e.Parts...)
		}
	}
	return out
}

// Has reports whether something on a remote goes too.
func (d Found) Has(target string) bool {
	return slices.ContainsFunc(d.Files(), func(f RemoteEntry) bool { return f.RemotePath == target }) ||
		slices.ContainsFunc(d.Folders(), func(dir string) bool {
			return target == dir || strings.HasPrefix(target, strings.TrimSuffix(dir, "/")+"/")
		})
}

// Size is the space they take.
func (d Found) Size() (n int64) {
	for _, f := range d.Files() {
		n += f.Size
	}
	return n
}

// signOf changes whenever a file does.
func signOf(f RemoteEntry) string {
	return fmt.Sprintf("%s|%d|%d", f.RemotePath, f.Size, f.ModTime.Unix())
}

func (d Found) same(o Found) bool {
	files := func(d Found) []string {
		var out []string
		for _, f := range d.Files() {
			out = append(out, signOf(f))
		}
		slices.Sort(out)
		return out
	}
	return d.Entry.IsDir == o.Entry.IsDir && slices.Equal(d.Folders(), o.Folders()) && slices.Equal(files(d), files(o))
}

// ErrChanged says that something isn't what it was when it was looked up.
var ErrChanged = i18n.Error("it changed after you opened this window, so nothing was deleted: look at it again")

// FindDeletions looks up what goes with each of targets.
func FindDeletions(ctx context.Context, targets []string, opts DeleteOptions) []Found {
	return findDeletions(ctx, targets, opts, false)
}

// findDeletions with fresh doesn't trust the listing daemon's memory.
func findDeletions(ctx context.Context, targets []string, opts DeleteOptions, fresh bool) []Found {
	return find(ctx, targets, opts, toDelete, fresh)
}

// purpose is what something is looked up for.
type purpose struct {
	verb, order i18n.Text // as the errors say it
	anywhere    bool      // it may be on another of the backup's remotes by now
	left        bool      // what is left of a container stands for it
	harmless    bool      // whatever is in a folder may stay in it
}

var (
	toDelete = purpose{verb: "delete##verb", order: "delete##order"}
	toMove   = purpose{verb: "move##verb", order: "move##order", anywhere: true}
	toJoin   = purpose{verb: "join##verb", order: "join##order", anywhere: true, left: true}
	toChange = purpose{verb: "change##verb", order: "change##order"}
)

func find(ctx context.Context, targets []string, opts DeleteOptions, to purpose, fresh bool) []Found {
	list := func(dir string, inside bool) ([]RemoteEntry, error) {
		entries, err := ListRemote(ctx, ListOptions{RemoteDir: dir, Recursive: inside, IncludeAll: true, RcloneBin: opts.RcloneBin, RcloneFlags: opts.RcloneFlags, Fresh: fresh})
		if p := (*PartialError)(nil); errors.As(err, &p) { // it may have parts of a container
			return nil, i18n.Errorf("can't %s without seeing all the remotes of the backup: %w", i18n.T(to.verb), p)
		}
		return entries, err
	}
	type listing struct {
		once    sync.Once
		entries []RemoteEntry
		err     error
	}
	parents := make(map[string]*listing)
	for _, t := range targets {
		dir, _ := SplitRemoteParent(t)
		if parents[dir] == nil {
			parents[dir] = &listing{}
		}
	}
	out := make([]Found, len(targets))
	atOnce(len(targets), func(i int) {
		dir, name := SplitRemoteParent(targets[i])
		d := &out[i]
		d.Entry = RemoteEntry{Name: name, RemotePath: targets[i]}
		if name == "" {
			if d.Err = protectedError(to.order); to.harmless {
				d.Entry.Name, d.Entry.IsDir = targets[i], true
				d.Inside, d.Err = list(targets[i], true)
			}
			return
		}
		l := parents[dir]
		l.once.Do(func() { l.entries, l.err = list(dir, false) })
		if l.err != nil && !isNotFound(l.err) {
			d.Err = l.err
			return
		}
		places := []string{targets[i]}
		if to.anywhere {
			places = append(places, onEachRemote(targets[i])...)
		}
		is := func(p string) bool { return slices.Contains(places, p) }
		at := slices.IndexFunc(l.entries, func(e RemoteEntry) bool {
			return is(e.RemotePath) || slices.ContainsFunc(e.Twins, is) || slices.ContainsFunc(e.Parts, func(p RemoteEntry) bool { return is(p.RemotePath) })
		})
		if at < 0 && to.left {
			at = slices.IndexFunc(l.entries, func(e RemoteEntry) bool {
				in, _ := SplitRemoteParent(e.RemotePath)
				container, _ := paths.SplitContainerPart(e.Name)
				return e.IsArchive && is(transfer.JoinRclonePath(in, container))
			})
		}
		if at < 0 {
			d.Err = i18n.Errorf("%s isn't there any more", name)
			return
		}
		d.Entry = l.entries[at]
		if to.left {
			d.Entry = wholeOf(l.entries, at)
			for _, e := range l.entries {
				if e.Name == d.container()+joining {
					d.unfinished = append(d.unfinished, e)
				}
			}
		}
		if !to.harmless && opts.protects(*d) {
			d.Err = protectedError(to.order)
		} else if d.Entry.IsDir {
			d.Inside, d.Err = list(d.Entry.RemotePath, true)
		}
	})
	return out
}

// protectedError says that a folder must stay.
type protectedError i18n.Text

func (order protectedError) Error() string {
	return i18n.F("it is the folder of the backup, or something that aniCLI needs is in it: %s what is in it, not the folder", i18n.T(i18n.Text(order)))
}

// protects reports whether a folder has inside it what can't go.
func (opts DeleteOptions) protects(d Found) bool {
	plain := func(p string) string { // "gdrive:/x/" is "gdrive:x"
		spec, rest, _ := splitRcloneRemoteSpec(strings.TrimSpace(p))
		return spec + "/" + strings.Trim(rest, "/")
	}
	for _, dir := range d.Folders() {
		dir = plain(dir)
		for _, keep := range append(slices.Clone(opts.Keep), BackupRemotes()...) {
			if keep = strings.TrimSpace(keep); keep != "" && (plain(keep) == dir || strings.HasPrefix(plain(keep), strings.TrimSuffix(dir, "/")+"/")) {
				return true
			}
		}
	}
	return false
}

// DeleteRemote deletes ds, a few at a time, and tells done how each went, one
// call at a time. It looks them up again first, and leaves alone what isn't
// as it was. What is on Google Drive goes to its trash, unless opts.Forever.
func DeleteRemote(ctx context.Context, ds []Found, opts DeleteOptions, done func(i int, err error)) {
	targets := make([]string, len(ds))
	for i, d := range ds {
		targets[i] = d.Entry.RemotePath
	}
	now := findDeletions(ctx, targets, opts, true)
	var mu sync.Mutex
	atOnce(len(ds), func(i int) {
		err := cmp.Or(ctx.Err(), ds[i].Err, now[i].Err)
		switch {
		case err != nil:
		case !ds[i].same(now[i]):
			err = ErrChanged
		default:
			err = remove(ctx, now[i], opts)
		}
		mu.Lock()
		defer mu.Unlock()
		done(i, err)
	})
}

func remove(ctx context.Context, d Found, opts DeleteOptions) error {
	unlock, err := d.lockNow()
	if err != nil {
		return err
	}
	defer unlock()
	partly := func(err error) error {
		if err != nil && len(d.Files()) > 1 {
			return i18n.Errorf("%w; a part of it may have been deleted", err)
		}
		return err
	}
	flags := append(slices.Clone(opts.RcloneFlags), "--drive-use-trash="+strconv.FormatBool(!opts.Forever)) // the last one counts
	run := func(command string, targets []string) error {
		errs := make([]error, len(targets))
		atOnce(len(targets), func(i int) {
			if err := runRcloneSimple(ctx, opts.RcloneBin, flags, command, targets[i]); err != nil && !isNotFound(err) {
				errs[i] = err
			}
		})
		return errors.Join(errs...)
	}
	if d.Entry.IsDir {
		return partly(run("purge", d.Folders()))
	}
	// The container goes last: if some part doesn't go, what is left opens.
	parts := make([]string, len(d.Entry.Parts))
	for i, p := range d.Entry.Parts {
		parts[i] = p.RemotePath
	}
	if err := run("deletefile", parts); err != nil {
		return partly(err)
	}
	return partly(run("deletefile", []string{d.Entry.RemotePath}))
}

// locks are where an upload to a container of d locks it, each once and with
// its name: where it is, and where it would be created now. A part whose
// container is gone stands for it.
func (d Found) locks() iter.Seq2[string, string] {
	return func(yield func(place, name string) bool) {
		seen := make(map[string]bool)
		for _, c := range d.Containers() {
			dir, _ := SplitRemoteParent(c.RemotePath)
			c.Name, _ = paths.SplitContainerPart(c.Name)
			c.RemotePath = transfer.JoinRclonePath(dir, c.Name)
			places := []string{c.RemotePath}
			if bucket := paths.AnitsuBucketForName(c.Name); path.Base(path.Dir(c.RemotePath)) != bucket {
				places = append(places, besideBucket(c, bucket))
			}
			for _, p := range places {
				if key := onEachRemote(p)[0]; !seen[key] { // the same on every remote
					seen[key] = true
					if !yield(p, c.Name) {
						return
					}
				}
			}
		}
	}
}

// lockNow locks the containers of d, or says which one is busy.
func (d Found) lockNow() (unlock func(), err error) {
	var held []func()
	unlock = func() {
		for _, free := range held {
			free()
		}
	}
	for place, name := range d.locks() {
		free, ok := tryLockContainer(place)
		if !ok {
			unlock()
			return nil, i18n.Errorf("%s is being sent or moved now", name)
		}
		held = append(held, free)
	}
	return unlock, nil
}

// besideBucket is where a container that isn't in the folder of its letter
// would be if it were.
func besideBucket(c RemoteEntry, bucket string) string {
	root, _ := SplitRemoteParent(c.RemotePath)
	if r, _, ok := BackupRemoteOf(c.RemotePath); ok {
		root = r
	}
	return transfer.JoinRclonePath(transfer.JoinRclonePath(root, bucket), c.Name)
}

const deletesAtOnce = 4

// atOnce runs f for 0 to n-1, a few at a time.
func atOnce(n int, f func(i int)) {
	slots := make(chan struct{}, deletesAtOnce)
	var wg sync.WaitGroup
	for i := range n {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			f(i)
		})
	}
	wg.Wait()
}

var remoteConfigs sync.Map // name of a remote, with the flags -> remoteConfig

// remoteConfig is what matters here of a remote's configuration.
type remoteConfig struct {
	kind   string
	over   string // the remote that it is over
	shared bool   // it is a shared drive
}

// HasTrash reports whether what is deleted from target can be brought back
// for a while: whether it is on Google Drive, maybe under another remote that
// encrypts it or renames it. Other services have their own rules, which
// rclone can't be told to go by.
func HasTrash(ctx context.Context, target, rcloneBin string, rcloneFlags []string) bool {
	_, ok := driveOf(ctx, target, rcloneBin, rcloneFlags)
	return ok
}

// onDrive is where on Google Drive something is.
type onDrive struct {
	target  string
	shared  bool // in a shared drive, which isn't of an account
	crypt   bool // under names that rclone encrypted
	wrapped bool // under a remote that changes what is stored
}

// driveOf finds where on Google Drive target is: itself, or what the remote
// it is on is over.
func driveOf(ctx context.Context, target, rcloneBin string, rcloneFlags []string) (at onDrive, ok bool) {
	for range 5 { // a remote may be over itself
		spec, _, isRemote := splitRcloneRemoteSpec(target)
		if !isRemote || strings.Contains(spec, "use_trash=false") {
			return at, false
		}
		name, _, _ := strings.Cut(strings.Trim(spec, ":"), ",")
		c := remoteConfig{kind: name}
		if !strings.HasPrefix(spec, ":") {
			c = configOf(ctx, name, rcloneBin, rcloneFlags)
		}
		switch c.kind {
		case "drive":
			at.target = target
			at.shared = c.shared || strings.Contains(spec, "team_drive") || hasRcloneFlagPrefix(rcloneFlags, "--drive-team-drive")
			return at, true
		case "crypt", "alias", "chunker", "compress", "hasher", "cache":
			if strings.HasPrefix(spec, ":") {
				return at, false
			}
			target, at.crypt, at.wrapped = c.over, at.crypt || c.kind == "crypt", at.wrapped || c.kind != "alias"
		default:
			return at, false
		}
	}
	return at, false
}

func configOf(ctx context.Context, name, rcloneBin string, rcloneFlags []string) (c remoteConfig) {
	flags := filterReadFlags(rcloneFlags)
	key := name + "\x00" + strings.Join(flags, "\x00")
	if known, ok := remoteConfigs.Load(key); ok {
		return known.(remoteConfig)
	}
	bin, err := resolveRcloneBin(rcloneBin)
	if err != nil {
		return c
	}
	// Without the passwords and tokens, which nobody asked for.
	out, err := childproc.Output(exec.CommandContext(ctx, bin, append([]string{"config", "redacted", name}, flags...)...))
	if err != nil {
		return c
	}
	for line := range strings.Lines(string(out)) {
		k, v, _ := strings.Cut(line, "=")
		switch v = strings.TrimSpace(v); strings.TrimSpace(k) {
		case "type":
			c.kind = v
		case "remote":
			c.over = v
		case "team_drive":
			c.shared = v != "" // it is said to be there, not what it is
		}
	}
	remoteConfigs.Store(key, c)
	return c
}
