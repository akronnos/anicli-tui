package archive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// The backup may be spread over several remotes, for the space of all of
// them: the default one and those added to it (config.Settings.Remotes),
// each with the same folders ("Letra F", ...). ListRemote lists a folder on
// all of them as one, so everything that reads the backup sees what each has
// of it, and a container together with parts that are elsewhere. Paths stay
// real ones: that of an entry tells which remote it is on.

var backupRemotes atomic.Pointer[[]string]

// SetBackupRemotes sets the remotes the backup is on, the default one first.
func SetBackupRemotes(remotes []string) {
	if slices.Equal(remotes, BackupRemotes()) {
		return
	}
	remotes = slices.Clone(remotes)
	backupRemotes.Store(&remotes)
}

// BackupRemotes returns the remotes the backup is on. Not to be changed.
func BackupRemotes() []string {
	if p := backupRemotes.Load(); p != nil {
		return *p
	}
	return nil
}

// BackupRemoteOf splits a path of the backup into its remote and what is
// below it. ok is false for any other path.
func BackupRemoteOf(p string) (remote, rel string, ok bool) {
	p = trimSlash(strings.TrimSpace(p))
	for _, r := range BackupRemotes() {
		root := trimSlash(r)
		if len(root) < len(remote) {
			continue // a remote inside another: the closest one counts
		}
		if p == root {
			remote, rel, ok = r, "", true
		} else if below, in := strings.CutPrefix(p, transfer.JoinRclonePath(root, "")); in {
			remote, rel, ok = r, below, true
		}
	}
	return remote, rel, ok
}

// trimSlash drops a final slash, unless it is the whole path.
func trimSlash(p string) string {
	if len(p) > 1 && strings.HasSuffix(p, "/") && !strings.HasSuffix(p, ":/") {
		return strings.TrimRight(p, "/")
	}
	return p
}

// onEachRemote returns where p is, or would be, on each remote of the
// backup, in their order; just p if it isn't in the backup.
func onEachRemote(p string) []string {
	remotes := BackupRemotes()
	if len(remotes) < 2 {
		return []string{p}
	}
	_, rel, ok := BackupRemoteOf(p)
	if !ok {
		return []string{p}
	}
	out := make([]string, len(remotes))
	for i, r := range remotes {
		out[i] = onRemote(r, rel)
	}
	return out
}

func onRemote(remote, rel string) string {
	if rel == "" {
		return remote
	}
	return transfer.JoinRclonePath(remote, rel)
}

// Remotes returns the remotes that e has files on, that of e itself first.
// It is empty outside the backup.
func (e RemoteEntry) Remotes() []string {
	var out []string
	for _, f := range append([]RemoteEntry{e}, e.Parts...) {
		if r, _, ok := BackupRemoteOf(f.RemotePath); ok && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

// PartialError is a listing without what some of the backup's remotes have.
// It comes with the entries of the others, which are enough to look around
// but not to decide what to send.
type PartialError struct {
	Remotes []string // the ones missing
	Err     error    // why, for the first
}

func (e *PartialError) Error() string {
	return fmt.Sprintf("%s não respondeu: %v", strings.Join(e.Remotes, ", "), e.Err)
}

func (e *PartialError) Unwrap() error { return e.Err }

// Partial tells a listing that some remote is missing from apart from one
// that failed: it returns what to warn of, or else the error.
func Partial(err error) (warning string, failed error) {
	var p *PartialError
	if errors.As(err, &p) {
		return p.Error(), nil
	}
	return "", err
}

var (
	// slowRemoteWait is how long a listing waits for the remotes still
	// missing once another has answered, and slowRemoteAgain the same for a
	// remote that was too slow, or failed, in the last slowRemoteMemory.
	slowRemoteWait   = 10 * time.Second
	slowRemoteAgain  = 1500 * time.Millisecond
	slowRemoteMemory = 2 * time.Minute

	slowRemotes sync.Map // remote -> time.Time
)

var errSlowRemote = errors.New("demorou demais")

// listTogether lists dirs, one folder on each remote, at once. A folder that
// isn't on some of them is not an error; everything is waited for if patient.
func listTogether(ctx context.Context, dirs []string, patient bool, list func(context.Context, string) ([]rcloneLSJSONItem, error)) ([][]rcloneLSJSONItem, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type answer struct {
		i     int
		items []rcloneLSJSONItem
		err   error
	}
	answers := make(chan answer, len(dirs))
	for i, dir := range dirs {
		go func() {
			items, err := list(ctx, dir)
			answers <- answer{i, items, err}
		}()
	}
	var (
		out     = make([][]rcloneLSJSONItem, len(dirs))
		errs    = make([]error, len(dirs))
		waiting = make(map[int]bool)
		late    <-chan time.Time
		found   bool
	)
	for i := range dirs {
		waiting[i] = true
		errs[i] = errSlowRemote
	}
	for len(waiting) > 0 {
		select {
		case a := <-answers:
			delete(waiting, a.i)
			out[a.i], errs[a.i] = a.items, a.err
			found = found || a.err == nil
		case <-late:
			clear(waiting)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if found && !patient && late == nil && len(waiting) > 0 {
			wait := slowRemoteAgain
			for i := range waiting {
				if at, ok := slowRemotes.Load(remoteOf(dirs[i])); !ok || time.Since(at.(time.Time)) > slowRemoteMemory {
					wait = slowRemoteWait
				}
			}
			t := time.NewTimer(wait)
			defer t.Stop()
			late = t.C
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var partial PartialError
	for i, err := range errs {
		switch {
		case err == nil || isNotFound(err):
			slowRemotes.Delete(remoteOf(dirs[i]))
			continue
		case partial.Err == nil:
			partial.Err = err
		}
		slowRemotes.Store(remoteOf(dirs[i]), time.Now())
		partial.Remotes = append(partial.Remotes, remoteOf(dirs[i]))
	}
	switch {
	case !found && partial.Err != nil:
		return nil, partial.Err
	case !found:
		return nil, errs[0]
	case partial.Err != nil:
		return out, &partial
	}
	return out, nil
}

func remoteOf(p string) string {
	if r, _, ok := BackupRemoteOf(p); ok {
		return r
	}
	return p
}

// Space is how much room a remote has, in bytes. What it doesn't tell is -1.
// What is in the trash is part of what is used. One over its limit, which
// happens when a paid plan ends, uses more than its total and has none free.
type Space struct{ Free, Total, Used, Trashed int64 }

// Over reports whether more is there than the remote has room for.
func (s Space) Over() bool { return s.Total > 0 && s.Used > s.Total }

func (s Space) String() string {
	trash := ""
	if s.Trashed >= 1<<30 { // enough to be worth emptying
		trash = " · " + transfer.FormatBytes(s.Trashed) + " na lixeira"
	}
	switch {
	case s.Over():
		return fmt.Sprintf("acima do limite, não aceita envios: %s em uso de %s%s", transfer.FormatBytes(s.Used), transfer.FormatBytes(s.Total), trash)
	case s.Free < 0:
		return "espaço livre desconhecido"
	case s.Total > 0:
		return transfer.FormatBytes(s.Free) + " livres de " + transfer.FormatBytes(s.Total) + trash
	}
	return transfer.FormatBytes(s.Free) + " livres" + trash
}

// RemoteSpace asks a remote for its room. Not every one can tell.
func RemoteSpace(ctx context.Context, remote, rcloneBin string, rcloneFlags []string) (Space, error) {
	s := Space{-1, -1, -1, -1}
	bin, err := resolveRcloneBin(rcloneBin)
	if err != nil {
		return s, err
	}
	args := append([]string{"about", "--json"}, filterReadFlags(rcloneFlags)...)
	out, err := childproc.Output(exec.CommandContext(ctx, bin, append(args, remote)...))
	if err != nil {
		return s, fmt.Errorf("rclone about: %w", err)
	}
	var about struct{ Free, Total, Used, Trashed *int64 }
	if err := json.Unmarshal(out, &about); err != nil {
		return s, fmt.Errorf("rclone about: %w", err)
	}
	for to, from := range map[*int64]*int64{&s.Free: about.Free, &s.Total: about.Total, &s.Used: about.Used, &s.Trashed: about.Trashed} {
		if from != nil {
			*to = max(0, *from)
		}
	}
	return s, nil
}

// spaceWait bounds the question of how much room there is, which an upload
// can do without.
const spaceWait = 20 * time.Second

// checkSpace refuses an upload that doesn't fit the remote it goes to, when
// the backup has others to send it to. Remotes that don't tell are trusted.
func checkSpace(ctx context.Context, target string, plan paths.Plan, opts transfer.StreamOptions) error {
	remotes := BackupRemotes()
	dest, _, ok := BackupRemoteOf(target)
	if !ok || len(remotes) < 2 {
		return nil
	}
	var need int64
	for _, it := range plan.Items {
		need += max(0, it.Size)
	}
	if opts.Reencode.Enabled { // what it will take is only known once encoded
		need = 1
	}
	ctx, cancel := context.WithTimeout(ctx, spaceWait)
	defer cancel()
	s, err := RemoteSpace(ctx, dest, opts.RcloneBin, opts.RcloneFlags)
	if err != nil || s.Free < 0 || s.Free >= need {
		return nil
	}
	others := make([]string, len(remotes))
	var wg sync.WaitGroup
	for i, r := range remotes {
		if r == dest {
			continue
		}
		wg.Go(func() {
			if s, err := RemoteSpace(ctx, r, opts.RcloneBin, opts.RcloneFlags); err == nil && s.Free >= need {
				others[i] = fmt.Sprintf("%s (%s livres)", r, transfer.FormatBytes(s.Free))
			}
		})
	}
	wg.Wait()
	others = slices.DeleteFunc(others, func(s string) bool { return s == "" })
	hint := "nenhum dos outros remotos tem espaço"
	if len(others) > 0 {
		hint = "escolha outro remoto para este envio: " + strings.Join(others, ", ")
	}
	why := fmt.Sprintf("o envio tem %s e há %s livres", transfer.FormatBytes(need), transfer.FormatBytes(s.Free))
	switch {
	case s.Over():
		why = fmt.Sprintf("ele está acima do limite (%s em uso de %s) e não aceita envios", transfer.FormatBytes(s.Used), transfer.FormatBytes(s.Total))
	case opts.Reencode.Enabled:
		why = "não há espaço livre"
	}
	return fmt.Errorf("não cabe em %s: %s; %s", dest, why, hint)
}

// additionDir is the folder that the next part of container goes to: on the
// remote chosen for the upload, or else where files were last added to it.
func additionDir(container RemoteEntry, opts transfer.StreamOptions) string {
	last := container
	if n := len(container.Parts); n > 0 {
		last = container.Parts[n-1]
	}
	dir, _ := SplitRemoteParent(last.RemotePath)
	return moveToChosen(dir, opts)
}

// moveToChosen returns the place of p on the remote chosen for the upload,
// if one was.
func moveToChosen(p string, opts transfer.StreamOptions) string {
	if !opts.RemoteChosen {
		return p
	}
	chosen, _, ok := BackupRemoteOf(opts.RemoteDir)
	_, rel, in := BackupRemoteOf(p)
	if !ok || !in {
		return p
	}
	return onRemote(chosen, rel)
}
