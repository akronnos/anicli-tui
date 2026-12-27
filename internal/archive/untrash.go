package archive

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
)

// trashed is something in a trash, folders too, as Google Drive tells it.
type trashed struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	In      []string  `json:"parents"`
	Size    int64     `json:"size,string"`
	ModTime time.Time `json:"modifiedTime"`
	Itself  bool      `json:"explicitlyTrashed"` // and not with the folder it is in
}

// trashNow is all that is in a trash, by ID.
type trashNow map[string]trashed

// now asks Google what is in the trash of the whole account, or shared drive,
// that t is of. A listing doesn't tell what was deleted with its folder.
func (t Trash) now(ctx context.Context, opts DeleteOptions) (trashNow, error) {
	spec, _, _ := splitRcloneRemoteSpec(t.Root)
	out, err := askGoogle(ctx, opts, "backend", "query", spec, "trashed=true")
	if err != nil {
		if strings.Contains(err.Error(), "command not found") {
			err = i18n.Error("this rclone is too old to touch a single thing in the trash: update it (rclone selfupdate)")
		}
		return nil, err
	}
	var all []trashed
	if err := json.Unmarshal(out, &all); err != nil {
		return nil, i18n.Errorf("make out what is in the trash: %w", err)
	}
	now := make(trashNow, len(all))
	for _, x := range all {
		now[x.ID] = x
	}
	return now, nil
}

// askGoogle runs a command of rclone's, and says why it failed.
func askGoogle(ctx context.Context, opts DeleteOptions, args ...string) ([]byte, error) {
	bin, err := resolveRcloneBin(opts.RcloneBin)
	if err != nil {
		return nil, err
	}
	out, err := childproc.Output(exec.CommandContext(ctx, bin, append(args, filterReadFlags(opts.RcloneFlags)...)...))
	if err == nil || ctx.Err() != nil {
		return out, ctx.Err()
	}
	if says := (*exec.ExitError)(nil); errors.As(err, &says) {
		return nil, errors.New(googleSays(string(says.Stderr)))
	}
	return nil, err
}

var (
	reGoogle     = regexp.MustCompile(`googleapi: (?:Error \d+: )?([^\n"]+)`)
	reGoogleCode = regexp.MustCompile(`, [a-zA-Z]+$`) // after what is there to be read
)

// googleSays finds in what rclone logged why Google refused something. The
// last line may only say that it did.
func googleSays(log string) string {
	m := reGoogle.FindStringSubmatch(log)
	if m == nil {
		return "rclone: " + lastReason(log)
	}
	says := reGoogleCode.ReplaceAllString(strings.TrimSpace(m[1]), "")
	return i18n.F("Google answered: %s", strings.TrimRight(says, "."))
}

// up lists something of the trash and the folders it is in that are there too,
// from the inside out. at is the first folder that isn't.
func (now trashNow) up(id string) (chain []trashed, at string) {
	for {
		x, in := now[id]
		if !in || slices.ContainsFunc(chain, func(c trashed) bool { return c.ID == id }) {
			return chain, id
		}
		if chain = append(chain, x); len(x.In) == 0 {
			return chain, ""
		}
		id = x.In[0]
	}
}

// folder is the one with that ID on the drive that t is of, as rclone names
// it. By path it could be another: Google Drive lets two have the same.
func (t Trash) folder(id string) string {
	spec, _, _ := splitRcloneRemoteSpec(t.Root)
	return strings.TrimSuffix(spec, ":") + ",root_folder_id=" + id + ":"
}

// errNotInTrash says that what was chosen in a trash is gone from it.
var errNotInTrash = i18n.Error("it isn't in the trash any more")

// Untrash is what it takes to bring files of a trash back to where they were.
type Untrash struct {
	Files []RemoteEntry
	Errs  []error       // why each of them can't come back
	Dirs  []string      // folders that come back, for having been deleted with what is in them
	Along []RemoteEntry // what else is in those

	trash Trash
	needs [][]string                 // by file, the IDs that have to leave the trash
	from  map[string]map[string]bool // those of all, by the folder that has them
}

// Can is how many of the files can come back.
func (u *Untrash) Can() (n int) {
	for _, err := range u.Errs {
		if err == nil {
			n++
		}
	}
	return n
}

// FindUntrash looks up how to bring files of t back. Nothing may be in the
// place of any.
func (t Trash) FindUntrash(ctx context.Context, files []RemoteEntry, opts DeleteOptions) (*Untrash, error) {
	now, err := t.now(ctx, opts)
	if err != nil {
		return nil, err
	}
	u := &Untrash{trash: t, Files: files, Errs: make([]error, len(files)), needs: make([][]string, len(files)), from: make(map[string]map[string]bool)}
	type place struct{ id, at, rel string } // of the outermost thing that has to leave the trash
	places := make([]place, len(files))
	for i, f := range files {
		chain, at := now.up(f.ID)
		segs := strings.Split(f.RelPath, "/")
		if len(chain) == 0 || at == "" || len(chain) > len(segs) {
			u.Errs[i] = errNotInTrash
			continue
		}
		for _, x := range chain {
			if x.Itself {
				u.needs[i] = append(u.needs[i], x.ID)
			}
		}
		places[i] = place{chain[len(chain)-1].ID, at, strings.Join(segs[:len(segs)-len(chain)+1], "/")}
	}
	taken := make([]error, len(files))
	atOnce(len(files), func(i int) {
		if u.Errs[i] == nil {
			taken[i] = t.takes(ctx, places[i].rel, files[i], opts)
		}
	})
	for i, p := range places {
		if u.Errs[i] = cmp.Or(u.Errs[i], taken[i]); u.Errs[i] != nil {
			continue
		}
		if slices.ContainsFunc(places[:i], func(o place) bool { return o.rel == p.rel && o.id != p.id }) {
			u.Errs[i] = i18n.Errorf("there is more than one %s in the trash, and only one can come back: choose which", path.Base(p.rel))
			places[i] = place{}
			continue
		}
		if u.from[p.at] == nil {
			u.from[p.at] = make(map[string]bool)
		}
		for _, id := range u.needs[i] {
			u.from[p.at][id] = true
		}
		if p.rel != files[i].RelPath && !slices.Contains(u.Dirs, p.rel) {
			u.Dirs = append(u.Dirs, p.rel)
		}
	}
	u.Along = u.along(now)
	return u, nil
}

// takes says what is in the place of f, whose outermost folder of the trash,
// or f itself, was at rel.
func (t Trash) takes(ctx context.Context, rel string, f RemoteEntry, opts DeleteOptions) error {
	_, err := lsjsonStat(ctx, opts.RcloneBin, opts.RcloneFlags, transfer.JoinRclonePath(t.Root, rel))
	switch {
	case err != nil && isNotFound(err):
		return nil
	case err != nil:
		return err
	case rel == f.RelPath:
		return i18n.Errorf("there already is another %s in its place: delete or move that one first", f.Name)
	}
	return i18n.Errorf("the folder it was in, %s, is in the trash too, and there already is another in its place: you can restore it on the website, drive.google.com, and join the two there", rel)
}

// along is what comes back for being in a folder that does.
func (u *Untrash) along(now trashNow) (out []RemoteEntry) {
	back := make(map[string]bool)
	for _, ids := range u.from {
		for id := range ids {
			back[id] = true
		}
	}
	for _, f := range u.trash.Files {
		if slices.ContainsFunc(u.Files, func(c RemoteEntry) bool { return c.ID == f.ID }) {
			continue
		}
		chain, _ := now.up(f.ID)
		if len(chain) > 0 && !slices.ContainsFunc(chain, func(x trashed) bool { return x.Itself && !back[x.ID] }) {
			out = append(out, f)
		}
	}
	return out
}

// Run brings back the files that can, and says of each why it didn't.
func (u *Untrash) Run(ctx context.Context, opts DeleteOptions) []error {
	errs := slices.Clone(u.Errs)
	var going Found
	for i, f := range u.Files {
		if errs[i] == nil {
			going.Inside = append(going.Inside, f)
		}
	}
	fail := func(err error) []error {
		for i := range errs {
			errs[i] = cmp.Or(errs[i], err)
		}
		return errs
	}
	unlock, err := going.lockNow()
	if err != nil {
		return fail(err)
	}
	defer unlock()
	var why error
	for at, ids := range u.from {
		if err := u.trash.untrash(ctx, at, ids, opts); err != nil {
			why = err
		}
	}
	now, err := u.trash.now(context.WithoutCancel(ctx), opts) // whatever rclone says, this is how it went
	if err != nil {
		return fail(cmp.Or(why, err))
	}
	for i, ids := range u.needs {
		if errs[i] == nil && slices.ContainsFunc(ids, func(id string) bool { return now[id].Itself }) {
			errs[i] = cmp.Or(ctx.Err(), why, i18n.Error("Google didn't allow the restore"))
		}
	}
	return errs
}

var reAsked = regexp.MustCompile(`: restoring \\?"([^"\\]+)\\?"`)

// untrash takes what has these IDs out of the trash. rclone does it with all
// that it finds in a folder, but asks about each thing before, so all that has
// to be said is which. It looks in every folder inside too, whatever the
// answers: once they were given, there is nothing left to wait for.
func (t Trash) untrash(ctx context.Context, folder string, ids map[string]bool, opts DeleteOptions) error {
	bin, err := resolveRcloneBin(opts.RcloneBin)
	if err != nil {
		return err
	}
	args := []string{"backend", "untrash", t.folder(folder), "--interactive"}
	cmd := exec.CommandContext(ctx, bin, append(args, withoutLogFlags(filterReadFlags(opts.RcloneFlags))...)...)
	// Its log has the IDs, on the same pipe as the questions, so that each
	// comes before its own.
	cmd.Env = append(os.Environ(), "RCLONE_LOG_LEVEL=DEBUG", "RCLONE_VERBOSE=0", "RCLONE_QUIET=false", "RCLONE_LOG_FILE=",
		"RCLONE_USE_JSON_LOG=false", "RCLONE_LOG_FORMAT=date,time", "RCLONE_SYSLOG=false", "RCLONE_LOG_SYSTEMD=false")
	out, says, err := os.Pipe()
	if err != nil {
		return err
	}
	defer out.Close()
	cmd.Stdout, cmd.Stderr = says, says
	answer, err := cmd.StdinPipe()
	if err == nil {
		err = childproc.Start(cmd)
	}
	says.Close()
	if err != nil {
		return i18n.Errorf("couldn't start rclone: %w", err)
	}
	var log strings.Builder // when it goes wrong
	asked, left, over := "", len(ids), false
	sc := bufio.NewScanner(out)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
		about := reAsked.FindStringSubmatch(line)
		if over = left == 0 && (about != nil || strings.Contains(line, "finding trash to restore in directory")); over {
			_ = cmd.Process.Kill()
			break
		}
		switch {
		case about != nil:
			asked = about[1]
		case strings.HasPrefix(line, "rclone: restore "):
			reply := "n\n"
			if ids[asked] {
				reply = "y\n"
				left--
			}
			asked = ""
			_, _ = io.WriteString(answer, reply) // it ended if it can't take it, and says why
		case strings.Contains(line, "ERROR") || strings.Contains(line, "Failed to"):
			log.WriteString(line + "\n")
		}
	}
	_, _ = io.Copy(io.Discard, out)
	err = cmd.Wait()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case log.Len() > 0:
		return errors.New(googleSays(log.String()))
	case err != nil && !over:
		return fmt.Errorf("rclone backend untrash: %w", err)
	case left > 0:
		return i18n.Error("rclone didn't find in the trash all that had to come back")
	}
	return nil
}

// logFlags are those of rclone's that say what it logs, how and where, and
// whether they have a value.
var logFlags = map[string]bool{
	"-q": false, "--quiet": false, "--verbose": false, "--use-json-log": false, "--syslog": false, "--log-systemd": false, "--log-file-compress": false,
	"--log-level": true, "--log-file": true, "--log-format": true, "--syslog-facility": true, "--log-file-max-size": true, "--log-file-max-backups": true, "--log-file-max-age": true,
}

func withoutLogFlags(flags []string) (out []string) {
	for i := 0; i < len(flags); i++ {
		name, _, has := strings.Cut(flags[i], "=")
		valued, is := logFlags[name]
		switch {
		case !is && strings.Trim(name, "v") != "-": // -v, -vv
			out = append(out, flags[i])
		case valued && !has:
			i++
		}
	}
	return out
}

// Delete deletes files of t for good, and says of each why it didn't. The
// rest of the trash stays.
func (t Trash) Delete(ctx context.Context, files []RemoteEntry, opts DeleteOptions) []error {
	errs := make([]error, len(files))
	fail := func(err error) []error {
		for i := range errs {
			errs[i] = cmp.Or(errs[i], err)
		}
		return errs
	}
	now, err := t.now(ctx, opts)
	if err != nil {
		return fail(err)
	}
	chosen := func(id string) bool {
		return slices.ContainsFunc(files, func(f RemoteEntry) bool { return f.ID == id })
	}
	atOnce(len(files), func(i int) {
		f := files[i]
		x, in := now[f.ID]
		if !in || len(x.In) == 0 {
			errs[i] = errNotInTrash
			return
		}
		// rclone deletes by name, among what is in the trash: the size and the
		// date have to tell it from the others there.
		for _, o := range now {
			if o.ID != x.ID && o.Name == x.Name && o.Size == x.Size && slices.Equal(o.In, x.In) && o.ModTime.Sub(x.ModTime).Abs() <= 2*sameDate && !chosen(o.ID) {
				errs[i] = i18n.Errorf("there is another %s just like it in the trash, with the same size and date: choose both", f.Name)
				return
			}
		}
		size := strconv.FormatInt(x.Size, 10) + "B"
		_, errs[i] = askGoogle(ctx, opts, "delete", t.folder(x.In[0]),
			trashedOnly, "--drive-use-trash=false", "--max-depth", "1",
			"--include", "/"+escapeFilter.Replace(f.Name), "--min-size", size, "--max-size", size,
			"--max-age", x.ModTime.Add(-sameDate).UTC().Format(time.RFC3339), "--min-age", x.ModTime.Add(sameDate).UTC().Format(time.RFC3339))
	})
	if now, err = t.now(context.WithoutCancel(ctx), opts); err != nil {
		return fail(err)
	}
	for i, f := range files {
		if _, in := now[f.ID]; in && errs[i] == nil {
			errs[i] = cmp.Or(ctx.Err(), i18n.Error("Google didn't allow the deletion"))
		} else if !in && !errors.Is(errs[i], errNotInTrash) {
			errs[i] = nil
		}
	}
	return errs
}

// sameDate is how far two dates of one file may be from each other: they are
// told in whole seconds.
const sameDate = 2 * time.Second
