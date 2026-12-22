package archive

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"

	"anicli-tui/internal/childproc"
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

// Deletion is something to delete from a remote with all that goes with it,
// as it was when it was looked up.
type Deletion struct {
	Entry  RemoteEntry   // a container has its parts
	Inside []RemoteEntry // everything in a folder, on every remote of the backup
	Err    error         // why it can't be deleted
}

// Folders are where a folder is: the same one may be on several remotes.
func (d Deletion) Folders() []string {
	if !d.Entry.IsDir {
		return nil
	}
	return append([]string{d.Entry.RemotePath}, d.Entry.Twins...)
}

// Containers are the containers that go, each with its parts.
func (d Deletion) Containers() (out []RemoteEntry) {
	for _, e := range append([]RemoteEntry{d.Entry}, d.Inside...) {
		if e.IsArchive {
			out = append(out, e)
		}
	}
	return out
}

// Files are all the files that go.
func (d Deletion) Files() (out []RemoteEntry) {
	for _, e := range append([]RemoteEntry{d.Entry}, d.Inside...) {
		if !e.IsDir {
			out = append(append(out, e), e.Parts...)
		}
	}
	return out
}

// Has reports whether something on a remote goes too.
func (d Deletion) Has(target string) bool {
	return slices.ContainsFunc(d.Files(), func(f RemoteEntry) bool { return f.RemotePath == target }) ||
		slices.ContainsFunc(d.Folders(), func(dir string) bool {
			return target == dir || strings.HasPrefix(target, strings.TrimSuffix(dir, "/")+"/")
		})
}

// Size is the space they take.
func (d Deletion) Size() (n int64) {
	for _, f := range d.Files() {
		n += f.Size
	}
	return n
}

func (d Deletion) same(o Deletion) bool {
	files := func(d Deletion) []string {
		var out []string
		for _, f := range d.Files() {
			out = append(out, fmt.Sprintf("%s|%d|%d", f.RemotePath, f.Size, f.ModTime.Unix()))
		}
		slices.Sort(out)
		return out
	}
	return d.Entry.IsDir == o.Entry.IsDir && slices.Equal(d.Folders(), o.Folders()) && slices.Equal(files(d), files(o))
}

// ErrChanged says that something isn't what it was when it was looked up.
var ErrChanged = errors.New("mudou depois que você abriu esta janela, então nada foi apagado: confira de novo")

// FindDeletions looks up what goes with each of targets.
func FindDeletions(ctx context.Context, targets []string, opts DeleteOptions) []Deletion {
	return findDeletions(ctx, targets, opts, false)
}

// findDeletions with fresh doesn't trust the listing daemon's memory.
func findDeletions(ctx context.Context, targets []string, opts DeleteOptions, fresh bool) []Deletion {
	list := func(dir string, inside bool) ([]RemoteEntry, error) {
		entries, err := ListRemote(ctx, ListOptions{RemoteDir: dir, Recursive: inside, IncludeAll: true, RcloneBin: opts.RcloneBin, RcloneFlags: opts.RcloneFlags, Fresh: fresh})
		if p := (*PartialError)(nil); errors.As(err, &p) { // it may have parts of a container
			return nil, fmt.Errorf("não dá para apagar sem ver todos os remotos do backup: %w", p)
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
	out := make([]Deletion, len(targets))
	atOnce(len(targets), func(i int) {
		dir, name := SplitRemoteParent(targets[i])
		d := &out[i]
		d.Entry = RemoteEntry{Name: name, RemotePath: targets[i]}
		if name == "" {
			d.Err = errProtected
			return
		}
		l := parents[dir]
		l.once.Do(func() { l.entries, l.err = list(dir, false) })
		if l.err != nil && !isNotFound(l.err) {
			d.Err = l.err
			return
		}
		at := slices.IndexFunc(l.entries, func(e RemoteEntry) bool {
			return e.RemotePath == targets[i] || slices.Contains(e.Twins, targets[i]) || slices.ContainsFunc(e.Parts, func(p RemoteEntry) bool { return p.RemotePath == targets[i] })
		})
		if at < 0 {
			d.Err = fmt.Errorf("%s não está mais lá", name)
			return
		}
		d.Entry = l.entries[at]
		if d.Err = opts.protect(*d); d.Err == nil && d.Entry.IsDir {
			d.Inside, d.Err = list(d.Entry.RemotePath, true)
		}
	})
	return out
}

var errProtected = errors.New("é a pasta do backup, ou algo de que o aniCLI precisa está dentro dela: apague o que há nela, e não ela")

// protect returns an error if a folder has inside it what can't go.
func (opts DeleteOptions) protect(d Deletion) error {
	plain := func(p string) string { // "gdrive:/x/" is "gdrive:x"
		spec, rest, _ := splitRcloneRemoteSpec(strings.TrimSpace(p))
		return spec + "/" + strings.Trim(rest, "/")
	}
	for _, dir := range d.Folders() {
		dir = plain(dir)
		for _, keep := range append(slices.Clone(opts.Keep), BackupRemotes()...) {
			if keep = strings.TrimSpace(keep); keep != "" && (plain(keep) == dir || strings.HasPrefix(plain(keep), strings.TrimSuffix(dir, "/")+"/")) {
				return errProtected
			}
		}
	}
	return nil
}

// DeleteRemote deletes ds, a few at a time, and tells done how each went, one
// call at a time. It looks them up again first, and leaves alone what isn't
// as it was. What is on Google Drive goes to its trash, unless opts.Forever.
func DeleteRemote(ctx context.Context, ds []Deletion, opts DeleteOptions, done func(i int, err error)) {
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

func remove(ctx context.Context, d Deletion, opts DeleteOptions) error {
	for _, c := range d.Containers() {
		unlock, free := tryLockContainer(c.RemotePath)
		if !free {
			return fmt.Errorf("há um envio para %s em andamento", c.Name)
		}
		defer unlock()
		// An upload locks the place where the container would be created now.
		if bucket := paths.AnitsuBucketForName(c.Name); path.Base(path.Dir(c.RemotePath)) != bucket {
			if unlock, free = tryLockContainer(besideBucket(c, bucket)); !free {
				return fmt.Errorf("há um envio para %s em andamento", c.Name)
			}
			defer unlock()
		}
	}
	partly := func(err error) error {
		if err != nil && len(d.Files()) > 1 {
			return fmt.Errorf("%w; uma parte pode ter sido apagada", err)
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

var remoteTypes sync.Map // name of a remote, with the flags -> [2]string: its type, and the remote it is over

// HasTrash reports whether what is deleted from target can be brought back
// for a while: whether it is on Google Drive, maybe under another remote that
// encrypts it or renames it. Other services have their own rules, which
// rclone can't be told to go by.
func HasTrash(ctx context.Context, target, rcloneBin string, rcloneFlags []string) bool {
	for range 5 { // a remote may be over itself
		spec, _, ok := splitRcloneRemoteSpec(target)
		if !ok || strings.Contains(spec, "use_trash=false") {
			return false
		}
		name, _, _ := strings.Cut(strings.Trim(spec, ":"), ",")
		kind := name
		if !strings.HasPrefix(spec, ":") {
			kind, target = remoteType(ctx, name, rcloneBin, rcloneFlags)
		}
		switch kind {
		case "drive":
			return true
		case "crypt", "alias", "chunker", "compress", "hasher", "cache":
			if strings.HasPrefix(spec, ":") {
				return false
			}
		default:
			return false
		}
	}
	return false
}

func remoteType(ctx context.Context, name, rcloneBin string, rcloneFlags []string) (kind, over string) {
	flags := filterReadFlags(rcloneFlags)
	key := name + "\x00" + strings.Join(flags, "\x00")
	if t, ok := remoteTypes.Load(key); ok {
		t := t.([2]string)
		return t[0], t[1]
	}
	bin, err := resolveRcloneBin(rcloneBin)
	if err != nil {
		return "", ""
	}
	// Without the passwords and tokens, which nobody asked for.
	out, err := childproc.Output(exec.CommandContext(ctx, bin, append([]string{"config", "redacted", name}, flags...)...))
	if err != nil {
		return "", ""
	}
	for line := range strings.Lines(string(out)) {
		switch k, v, _ := strings.Cut(line, "="); strings.TrimSpace(k) {
		case "type":
			kind = strings.TrimSpace(v)
		case "remote":
			over = strings.TrimSpace(v)
		}
	}
	remoteTypes.Store(key, [2]string{kind, over})
	return kind, over
}
