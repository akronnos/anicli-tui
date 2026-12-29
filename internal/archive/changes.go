package archive

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// Moving and deleting inside a container. Its files can't be changed where they
// are, so what is done to it is written down in one more part of it, which has
// no files: a changeList. Reading the container goes by it (withParts). The room
// of what was deleted is only freed by joining (join.go), and until then each
// change can be undone.
//
// Earlier versions of aniCLI take such a part for an empty one, and show the
// container as it was before.

const (
	changesPrefix = "ANICLI-CHG-V1:"
	anyChanges    = "ANICLI-CHG-" // of a newer version too
)

// changeList is what was done to a container.
type changeList struct {
	Has   []string     `json:"h,omitempty"` // the lists whose steps it has, by their salts: they don't count any more
	Steps []changeStep `json:"s"`
}

// changeStep is what was done at once.
type changeStep struct {
	At    int64    `json:"t"`
	Files []change `json:"f"`
}

// change is where a file or folder is shown. It goes by what it is and not by
// where it was shown before, so it holds wherever the container's files are.
type change struct {
	In   string `json:"i"`           // the file of the container that it is in, by its salt
	Path string `json:"p"`           // its path in there
	To   string `json:"n,omitempty"` // "" if it was deleted
}

// maxChanges bounds a list, for tests to change.
var maxChanges int = crypto.MaxArchiveIndexPAXLen

// encode writes l down. When it gets too long, only the last step can be undone.
func (l changeList) encode() (string, error) {
	for {
		raw, err := json.Marshal(l)
		if err != nil {
			return "", err
		}
		var packed bytes.Buffer
		w, _ := gzip.NewWriterLevel(&packed, gzip.BestCompression)
		if _, err := w.Write(raw); err != nil {
			return "", err
		}
		if err := w.Close(); err != nil {
			return "", err
		}
		out := changesPrefix + base64.StdEncoding.EncodeToString(packed.Bytes())
		n := len(l.Steps)
		switch {
		case len(out) <= maxChanges:
			return out, nil
		case n < 3:
			return "", i18n.Error("so many changes don't fit in its list: join it first")
		}
		l.Steps = []changeStep{asOne(l.Steps[:n-1]), l.Steps[n-1]}
	}
}

// asOne is steps in a single one.
func asOne(steps []changeStep) changeStep {
	one, at := changeStep{At: steps[len(steps)-1].At}, make(map[change]int)
	for _, s := range steps {
		for _, c := range s.Files {
			key := change{In: c.In, Path: entryKey(c.Path)}
			if i, ok := at[key]; ok {
				one.Files[i].To = c.To
				continue
			}
			at[key] = len(one.Files)
			one.Files = append(one.Files, c)
		}
	}
	return one
}

// readChanges returns the list that the decrypted file r of a container is, or
// nil if it isn't one.
func readChanges(r io.Reader) (*changeList, error) {
	hdr, err := tar.NewReader(r).Next()
	if err != nil || hdr.Typeflag != tar.TypeXGlobalHeader || !strings.HasPrefix(hdr.PAXRecords[crypto.ArchiveIndexPAXKey], anyChanges) {
		return nil, nil // what else is wrong with it was told already
	}
	unknown := i18n.Error("it has changes that this version of aniCLI can't read")
	text, ok := strings.CutPrefix(hdr.PAXRecords[crypto.ArchiveIndexPAXKey], changesPrefix)
	if !ok {
		return nil, unknown
	}
	gz, err := gzip.NewReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(text)))
	if err != nil {
		return nil, unknown
	}
	const most = 32 << 20
	var l changeList
	if err := json.NewDecoder(io.LimitReader(gz, most)).Decode(&l); err != nil {
		return nil, unknown
	}
	return &l, nil
}

// wrapChanges returns the encrypted file that a list, written down as text, goes
// in.
func wrapChanges(text, password string) ([]byte, error) {
	var plain, out bytes.Buffer
	tw := tar.NewWriter(&plain)
	if err := tw.WriteHeader(&tar.Header{
		Typeflag:   tar.TypeXGlobalHeader,
		Format:     tar.FormatPAX,
		PAXRecords: map[string]string{crypto.ArchiveIndexPAXKey: text},
	}); err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	ew, err := crypto.NewEncryptWriter(&out, password)
	if err != nil {
		return nil, err
	}
	if _, err := ew.Write(plain.Bytes()); err != nil {
		return nil, err
	}
	if err := ew.Close(); err != nil { // which writes the end of it
		return nil, err
	}
	return out.Bytes(), nil
}

func (idx *ArchiveIndex) salt() string { return hex.EncodeToString(idx.KeyMat.Salt) }

// each are the files of the container.
func (idx *ArchiveIndex) each() []*ArchiveIndex { return append([]*ArchiveIndex{idx}, idx.Parts...) }

// raw are the entries of the file part of the container as they are in there.
func (idx *ArchiveIndex) raw(part int) []crypto.TarEntryMeta {
	if part == 0 && idx.own != nil {
		return idx.own
	}
	return idx.file(part).Entries
}

// steps are the changes that count, the oldest first.
func (idx *ArchiveIndex) steps() (out []changeStep) {
	replaced := make(map[string]bool)
	for _, f := range idx.each() {
		if f.changes != nil {
			for _, salt := range f.changes.Has {
				replaced[salt] = true
			}
		}
	}
	for _, f := range idx.each() {
		if f.changes != nil && !replaced[f.salt()] {
			out = append(out, f.changes.Steps...)
		}
	}
	return out
}

// Changes is how many changes of the container can be undone.
func (idx *ArchiveIndex) Changes() int {
	if idx == nil {
		return 0
	}
	return len(idx.steps())
}

// Unused is what the files of the container have and it doesn't show: what was
// deleted or replaced. Joining frees that.
func (idx *ArchiveIndex) Unused() (n int64) {
	for part := range idx.each() {
		for _, e := range idx.raw(part) {
			if !e.IsDir {
				n += e.Size
			}
		}
	}
	return max(0, n-idx.TotalBytes)
}

// stored is a file or folder in one of the container's files.
type stored struct {
	crypto.TarEntryMeta        // as it is in there
	in                  string // that file, by its salt
	now                 string // where it is shown, "" if it was deleted
}

func (s stored) id() change { return change{In: s.in, Path: entryKey(s.Path)} }

// stored are all that the container's files have, in their order, where steps
// put them.
func (idx *ArchiveIndex) stored(steps []changeStep) (out []stored) {
	to := make(map[change]string)
	for _, s := range steps {
		for _, c := range s.Files {
			to[change{In: c.In, Path: entryKey(c.Path)}] = c.To
		}
	}
	for part, f := range idx.each() {
		salt := f.salt()
		for _, e := range idx.raw(part) {
			e.Part = part
			s := stored{e, salt, e.Path}
			if now, ok := to[s.id()]; ok {
				s.now = now
			}
			out = append(out, s)
		}
	}
	return out
}

// visible are those of all that the container shows: the newest file at each
// path.
func visible(all []stored) (out []int) {
	at := make(map[string]int)
	for i, s := range all {
		if s.now == "" {
			continue
		}
		key := entryKey(s.now)
		if n, dup := at[key]; !dup {
			at[key] = len(out)
			out = append(out, i)
		} else if !s.IsDir {
			out[n] = i
		}
	}
	return out
}

// entry is s as the container shows it.
func (s stored) entry() crypto.TarEntryMeta {
	e := s.TarEntryMeta
	if s.now == e.Path {
		return e
	}
	was := cmp.Or(e.Was, e.Path)
	if e.Path, e.Was = s.now, was; entryKey(was) == entryKey(s.now) {
		e.Was = ""
	}
	return e
}

// Edit is something to do inside a container: first what is deleted, then what
// is moved, one after the other. What is there is said by its path, a folder's
// stands for all that is in it, and * and ? for anything in the names of files.
type Edit struct {
	Delete []string
	Move   []MoveTo
	Undo   bool // takes back what was done last, and nothing else
}

// MoveTo gives From the path To. If To ends in "/", or From stands for several
// files, or a file is moved to where a folder is, it goes into the folder To
// under the name it has. A folder that goes to where another is becomes one with
// it.
type MoveTo struct{ From, To string }

// Edited is what an Edit does.
type Edited struct {
	Index   *ArchiveIndex         // the container after it; nil before it was done
	Deleted []Moved               // as they were said: files, and folders with all that is in them
	Moved   []Moved               // after undoing, whatever was moved back
	Gone    []crypto.TarEntryMeta // the files that are deleted
	Back    []crypto.TarEntryMeta // those that come back, by undoing
	Paths   map[string]string     // where the files that were moved are now, by where they were

	steps []changeStep
	undo  bool
}

// Says tells what was done to the container called name.
func (done *Edited) Says(name string) string {
	moved, gone := len(done.Paths), len(done.Gone)
	switch {
	case done.undo:
		return i18n.F("the last change of %s was undone", name)
	case moved > 0 && gone > 0:
		return i18n.F("%d file(s) moved and %d deleted in %s", moved, gone, name)
	case moved > 0:
		return i18n.F("%d file(s) moved in %s", moved, name)
	case gone > 0:
		return i18n.F("%d file(s) deleted in %s", gone, name)
	}
	return i18n.F("%s was changed", name) // only its folders
}

// movedBack puts together the files that go from one folder to another, if all
// that there are in the folder do.
func movedBack(from map[string]string, files []string) (out []Moved) {
	at, all := make(map[[2]string]int), make(map[[2]string]bool)
	whole := func(a, b string) bool {
		is, known := all[[2]string{a, b}]
		if !known {
			is = !slices.ContainsFunc(files, func(f string) bool {
				rest, in := strings.CutPrefix(f, a+"/")
				return in && from[f] != b+"/"+rest
			})
			all[[2]string{a, b}] = is
		}
		return is
	}
	for _, p := range slices.SortedFunc(maps.Keys(from), paths.NaturalCompare) {
		a, b, dir := p, from[p], false
		for path.Base(a) == path.Base(b) {
			up, to := path.Dir(a), path.Dir(b)
			if up == "." || to == "." || strings.HasPrefix(up+"/", to+"/") || strings.HasPrefix(to+"/", up+"/") || !whole(up, to) {
				break // it was put into that folder, or taken out of it, or others stay there
			}
			a, b, dir = up, to, true
		}
		i, ok := at[[2]string{a, b}]
		if !ok {
			i = len(out)
			at[[2]string{a, b}] = i
			out = append(out, Moved{From: a, To: b, Dir: dir})
		}
		out[i].Files++
	}
	return out
}

// Moved is a file or a folder that was moved, or deleted without a To.
type Moved struct {
	From, To string
	Dir      bool
	Files    int
	Bytes    int64
}

// Sum is what ms have together.
func Sum(ms []Moved) (files int, bytes int64) {
	for _, m := range ms {
		files += m.Files
		bytes += m.Bytes
	}
	return files, bytes
}

// layout is what a container shows, while it is changed.
type layout []*item

type item struct {
	path string // "" once it is deleted
	was  string
	size int64
	dir  bool
}

func (it *item) under(dir string) bool {
	return it.path != "" && strings.HasPrefix(entryKey(it.path), entryKey(dir)+"/")
}

func (it *item) is(p string) bool { return it.path != "" && entryKey(it.path) == entryKey(p) }

// Plan tells what e does to the container, without doing it.
func (idx *ArchiveIndex) Plan(e Edit) (*Edited, error) {
	steps := idx.steps()
	before := idx.stored(steps)
	done := &Edited{}
	if e.Undo {
		if len(steps) == 0 {
			return nil, i18n.Errorf("there is nothing to undo in %s", idx.Name)
		}
		done.steps, done.undo = steps[:len(steps)-1], true
		if err := done.compare(before, idx.stored(done.steps)); err != nil {
			return nil, err
		}
		var files []string
		for _, n := range visible(before) {
			if s := before[n]; !s.IsDir {
				files = append(files, s.now)
			}
		}
		done.Moved = movedBack(done.Paths, files)
		return done, nil
	}

	seen := visible(before)
	all, at, first := make(layout, len(seen)), make(map[string]*item), make(map[int]bool)
	for i, n := range seen {
		s := before[n]
		all[i] = &item{path: s.now, was: s.now, size: s.Size, dir: s.IsDir}
		at[entryKey(s.now)], first[n] = all[i], true
	}
	for _, p := range e.Delete {
		units, _, err := all.find(p)
		if err != nil {
			return nil, err
		}
		for _, u := range units {
			done.Deleted = append(done.Deleted, u.about(""))
			for _, it := range u.items {
				it.path = ""
			}
		}
	}
	if !slices.ContainsFunc(all, func(it *item) bool { return !it.dir && it.path != "" }) {
		return nil, i18n.Errorf("nothing would be left in %s: delete the container itself", idx.Name)
	}
	for _, m := range e.Move {
		moved, err := all.move(m)
		if err != nil {
			return nil, err
		}
		done.Moved = append(done.Moved, moved...)
	}

	step := changeStep{At: time.Now().Unix()}
	after := slices.Clone(before)
	for n := range after {
		s := &after[n]
		if s.now == "" {
			continue
		}
		it := at[entryKey(s.now)]
		if it.path == it.was {
			continue
		}
		s.now = it.path
		if !first[n] && !(it.dir && s.IsDir) { // an older copy, which would be seen again
			s.now = ""
		}
		step.Files = append(step.Files, change{In: s.in, Path: s.Path, To: s.now})
	}
	if len(step.Files) == 0 {
		return nil, i18n.Error("it is like that already: nothing changes")
	}
	done.steps = append(slices.Clone(steps), step)
	if err := done.compare(before, after); err != nil {
		return nil, err
	}
	return done, nil
}

// compare notes what is another in after, and refuses what would hide something.
func (done *Edited) compare(before, after []stored) error {
	files := func(all []stored) map[change]crypto.TarEntryMeta {
		out := make(map[change]crypto.TarEntryMeta)
		for _, n := range visible(all) {
			if !all[n].IsDir {
				out[all[n].id()] = all[n].entry()
			}
		}
		return out
	}
	was, is := files(before), files(after)
	done.Paths = make(map[string]string)
	var hidden []string
	for i, s := range before {
		e, seen := was[s.id()]
		now, still := is[s.id()]
		switch {
		case s.IsDir, !seen && !still:
		case !seen:
			done.Back = append(done.Back, now)
		case still && now.Path != e.Path:
			done.Paths[e.Path] = now.Path
		case still:
		case after[i].now == "":
			done.Gone = append(done.Gone, e)
		default:
			hidden = append(hidden, e.Path)
		}
	}
	byPath := func(a, b crypto.TarEntryMeta) int { return paths.NaturalCompare(a.Path, b.Path) }
	slices.SortStableFunc(done.Gone, byPath)
	slices.SortStableFunc(done.Back, byPath)
	if len(hidden) > 0 {
		return i18n.Errorf("%s would be hidden by a newer file that has the path it had: move that one first", hidden[0])
	}
	return nil
}

// unit is what is deleted or moved as one: a file, or a folder with all that is
// in it.
type unit struct {
	path  string
	dir   bool
	items []*item
}

// about tells of u that it goes to to.
func (u unit) about(to string) Moved {
	m := Moved{From: u.path, To: to, Dir: u.dir}
	for _, it := range u.items {
		if !it.dir {
			m.Files++
			m.Bytes += it.size
		}
	}
	return m
}

// find returns what p stands for; several tells that it may be more than one.
func (l layout) find(p string) (units []unit, several bool, err error) {
	p = strings.Trim(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/"), "/")
	if p == "" {
		return nil, false, i18n.Error("empty path")
	}
	for _, it := range l {
		if it.is(p) && !it.dir {
			return []unit{{path: it.path, items: []*item{it}}}, false, nil
		}
	}
	u := unit{dir: true}
	for _, it := range l {
		if it.under(p) || it.is(p) {
			u.items = append(u.items, it)
			if u.path == "" { // as it is written there
				u.path = strings.Join(strings.Split(it.path, "/")[:strings.Count(p, "/")+1], "/")
			}
		}
	}
	if len(u.items) > 0 {
		return []unit{u}, false, nil
	}
	if strings.ContainsAny(p, "*?") {
		pattern := entryKey(p)
		for _, it := range l {
			if key := entryKey(it.path); it.path != "" && !it.dir && (matchWildcard(pattern, key) || matchWildcard(pattern, path.Base(key))) {
				units = append(units, unit{path: it.path, items: []*item{it}})
			}
		}
	}
	if len(units) == 0 {
		return nil, true, i18n.Errorf("%s isn't in the container", p)
	}
	return units, true, nil
}

func (l layout) hasFolder(p string) bool {
	return slices.ContainsFunc(l, func(it *item) bool { return it.under(p) || it.dir && it.is(p) })
}

func (l layout) move(m MoveTo) (out []Moved, err error) {
	units, several, err := l.find(m.From)
	if err != nil {
		return nil, err
	}
	to := strings.TrimSpace(strings.ReplaceAll(m.To, "\\", "/"))
	into := several || strings.HasSuffix(to, "/")
	for _, u := range units {
		dest := l.clean(to, u)
		if into || !u.dir && l.hasFolder(dest) {
			dest = strings.TrimPrefix(dest+"/"+path.Base(u.path), "/")
		}
		if dest == "" {
			return nil, i18n.Errorf("where to move %s?", u.path)
		}
		if dest == u.path {
			continue
		}
		if err := l.put(u, dest); err != nil {
			return nil, err
		}
		out = append(out, u.about(dest))
	}
	return out, nil
}

// clean is the path to as it can be given to u: folders that are there keep the
// name they have, whatever it is, and the others get one that any device takes.
func (l layout) clean(to string, u unit) string {
	out := ""
	for _, name := range strings.Split(to, "/") {
		if name = strings.TrimSpace(name); name == "" || name == "." || name == ".." {
			continue
		}
		p := strings.TrimPrefix(out+"/"+name, "/")
		there := ""
		for _, it := range l {
			segs := strings.Split(it.path, "/")
			n := strings.Count(p, "/") + 1
			if len(segs) < n || !it.under(p) && !it.is(p) {
				continue
			}
			if at := strings.Join(segs[:n], "/"); at == p || !slices.Contains(u.items, it) && (it.under(p) || it.dir) {
				there = at
				if at == p {
					break
				}
			}
		}
		if there == "" {
			there = strings.TrimPrefix(out+"/"+paths.SafeName(name), "/")
		}
		out = there
	}
	return out
}

// put moves u to dest, unless something is in the way.
func (l layout) put(u unit, dest string) error {
	if entryKey(dest) != entryKey(u.path) && strings.HasPrefix(entryKey(dest), entryKey(u.path)+"/") && u.dir {
		return i18n.Errorf("%s can't go into itself", u.path)
	}
	others := make(map[string]*item)
	for _, it := range l {
		if it.path != "" && !slices.Contains(u.items, it) {
			others[entryKey(it.path)] = it
		}
	}
	moved := make(map[string]bool) // the files
	to, depth := make([]string, len(u.items)), strings.Count(u.path, "/")+1
	for i, it := range u.items {
		to[i] = strings.Join(append([]string{dest}, strings.Split(it.path, "/")[depth:]...), "/")
		key := entryKey(to[i])
		if o := others[key]; o != nil && !(o.dir && it.dir) {
			return i18n.Errorf("there already is %s", o.path)
		}
		if !it.dir {
			moved[key] = true
		}
		for d := path.Dir(key); d != "."; d = path.Dir(d) {
			if o := others[d]; o != nil && !o.dir {
				return i18n.Errorf("%s is a file, not a folder", o.path)
			}
		}
	}
	for key, o := range others {
		for d := path.Dir(key); d != "."; d = path.Dir(d) {
			if moved[d] {
				return i18n.Errorf("there already is a folder %s", strings.Join(strings.Split(o.path, "/")[:strings.Count(d, "/")+1], "/"))
			}
		}
	}
	for i, it := range u.items {
		it.path = to[i]
	}
	return nil
}

// EditOptions says how to reach a container that is changed. Its Forever isn't
// about what is deleted in there, which nothing but a join does away with.
type EditOptions struct {
	DeleteOptions
	Password string
}

// EditContainer does e to the container idx was read from, if it is still what
// it was then.
func EditContainer(ctx context.Context, idx *ArchiveIndex, e Edit, opts EditOptions) (*Edited, error) {
	done, err := idx.planEdit(e, opts)
	if err != nil {
		return nil, err
	}
	unlock, err := Found{Entry: RemoteEntry{Name: idx.Name, RemotePath: idx.Target, IsArchive: true}}.lockNow()
	if err != nil {
		return nil, err
	}
	defer unlock()
	return idx.edit(ctx, done, opts)
}

// planEdit is Plan for a container that is about to be changed.
func (idx *ArchiveIndex) planEdit(e Edit, opts EditOptions) (*Edited, error) {
	if whole, n := paths.SplitContainerPart(idx.Name); n > 1 {
		return nil, i18n.Errorf("%s is only a part of %s: join that first", idx.Name, whole)
	}
	if len(idx.Warnings) > 0 { // what is in there might be shown again, or take the place of something
		return nil, i18n.Errorf("%s can't be changed without seeing all of it: %s", idx.Name, idx.Warnings[0])
	}
	done, err := idx.Plan(e)
	if err != nil {
		return nil, err
	}
	km, err := crypto.ParseOpenSSLHeader(append([]byte(crypto.OpenSSLHeaderMagic), idx.KeyMat.Salt...), opts.Password)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(km.Key, idx.KeyMat.Key) {
		return nil, i18n.Errorf("%s has another password", idx.Name)
	}
	return done, nil
}

// edit does what was planned to the container, which is locked.
func (idx *ArchiveIndex) edit(ctx context.Context, done *Edited, opts EditOptions) (*Edited, error) {
	now := find(ctx, []string{idx.Target}, opts.DeleteOptions, toChange, true)[0]
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case now.Err != nil:
		return nil, now.Err
	case !idx.isOf(now):
		return nil, i18n.Errorf("%s changed since it was opened, so nothing was done: open it again", idx.Name)
	}

	files := slices.Clone(idx.partFiles)
	parts := slices.Clone(idx.Parts)
	list := changeList{Steps: done.steps}
	var old []string // the lists that this one takes the place of
	for _, f := range idx.each() {
		if f.changes != nil {
			list.Has = append(append(list.Has, f.salt()), f.changes.Has...)
			if f != idx { // the others have to have a container to be parts of
				old = append(old, f.Target)
			}
		}
	}
	defer RefreshRemoteListings(context.WithoutCancel(ctx))
	if len(done.steps) > 0 || idx.changes != nil {
		f, made, err := idx.sendChanges(ctx, list, opts)
		if err != nil {
			return nil, err
		}
		files, parts = append(files, f), append(parts, made)
	}
	// Nothing is in them that the new one doesn't have, but for what was undone.
	drop := context.WithoutCancel(ctx)
	for _, target := range old {
		if err := opts.rclone(drop, "--drive-use-trash=false", "deletefile", target); err != nil && !isNotFound(err) {
			if len(done.steps) == 0 {
				return nil, err
			}
			continue // it doesn't count, and goes with the next one
		}
		files = slices.DeleteFunc(files, func(f RemoteEntry) bool { return f.RemotePath == target })
		parts = slices.DeleteFunc(parts, func(p *ArchiveIndex) bool { return p.Target == target })
	}
	done.Index = idx.with(parts)
	done.Index.partFiles = files
	return done, nil
}

// isOf reports whether idx was read from just the files of d.
func (idx *ArchiveIndex) isOf(d Found) bool {
	list := func(files []RemoteEntry) (out []string) {
		for _, f := range files {
			out = append(out, signOf(RemoteEntry{RemotePath: f.RemotePath, Size: f.Size}))
		}
		slices.Sort(out)
		return out
	}
	mine := append([]RemoteEntry{{RemotePath: idx.Target, Size: idx.CipherSize}}, idx.partFiles...)
	return slices.Equal(list(mine), list(d.Files()))
}

// with is the container of idx with parts for its parts.
func (idx *ArchiveIndex) with(parts []*ArchiveIndex) *ArchiveIndex {
	base := *idx
	base.Entries, base.own, base.Parts = idx.raw(0), nil, nil
	out := *withParts(&base, parts)
	out.count()
	return &out
}

// sendChanges puts l next to the files of the container. That may be on another
// of the backup's remotes, if its own takes nothing any more.
func (idx *ArchiveIndex) sendChanges(ctx context.Context, l changeList, opts EditOptions) (f RemoteEntry, made *ArchiveIndex, err error) {
	bin, err := resolveRcloneBin(opts.RcloneBin)
	if err != nil {
		return f, nil, err
	}
	text, err := l.encode()
	if err != nil {
		return f, nil, err
	}
	data, err := wrapChanges(text, opts.Password)
	if err != nil {
		return f, nil, err
	}
	it := RemoteEntry{Name: idx.Name, RemotePath: idx.Target, Parts: idx.partFiles}
	name := paths.ContainerPartName(idx.Name, it.nextPart())
	first := additionDir(it, transfer.StreamOptions{})
	var target string
	for i, dir := range append([]string{first}, onEachRemote(first)...) {
		if i > 0 && dir == first {
			continue
		}
		to := transfer.JoinRclonePath(dir, name)
		full := hasRoom(ctx, to, int64(len(data)), opts.DeleteOptions)
		if full == nil {
			target, err = to, nil
			break
		}
		err = cmp.Or(err, full)
	}
	if err != nil {
		return f, nil, err
	}
	on, ok := driveOf(ctx, target, opts.RcloneBin, opts.RcloneFlags)
	to := transfer.Rcat{Bin: bin, Flags: opts.RcloneFlags, Target: target, Size: int64(len(data)), TellsMD5: ok && !on.wrapped}
	to.KeepsCut = !to.TellsMD5
	if _, err := to.Send(ctx, func(rcat func(io.Reader) error) error { return rcat(bytes.NewReader(data)) }); err != nil {
		return f, nil, err
	}
	dec, err := crypto.NewRandomAccessDecryptor(bytes.NewReader(data), int64(len(data)), opts.Password)
	if err != nil {
		return f, nil, err
	}
	// Its date is the service's to say.
	f = RemoteEntry{Name: name, RelPath: name, RemotePath: target, Size: int64(len(data)), IsArchive: true}
	return f, &ArchiveIndex{
		Target: target, Name: name, CipherSize: f.Size, PlainSize: dec.PlainSize(), KeyMat: dec.KeyMaterial(), changes: &l,
	}, nil
}
