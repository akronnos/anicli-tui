package backup

import (
	"cmp"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
)

// An upload may make a container for each anime. Several of its targets can be of
// the same one: seasons, episodes, or what two sources have of it.

// Batch is what goes to a container of its own.
type Batch struct {
	Targets   []string
	Anime     string // that they are of, or "" if nothing tells
	Container string // what to call it, if they would give it another name
	Name      string // what it gets called, or "" if only a look at them tells
}

// Apart sorts the targets of an upload by the anime that they are of, in the order
// in which each comes first. title gives what the torrent of a target is called, or
// "" if nobody knows.
//
// What says nothing of its anime, as a folder called "Extras", goes with the others
// if they are all of one, or else by itself.
func Apart(targets []string, entries func() []catalog.Entry, title func(target string) string) []Batch {
	if len(targets) == 0 {
		return []Batch{{}}
	}
	s := newSorter(targets, entries(), title)
	all := make([]whose, len(targets))
	only, several := "", false // which anime there is, if it is one
	for i, t := range targets {
		if all[i] = s.of(t); !all[i].mute {
			several = several || only != "" && only != all[i].key
			only = all[i].key
		}
	}
	at := make(map[string]int)
	var out [][]int
	for i, w := range all {
		key := w.key
		if w.mute && only != "" && !several {
			key = only
		}
		n, there := at[key]
		if !there {
			n = len(out)
			at[key], out = n, append(out, nil)
		}
		out[n] = append(out[n], i)
	}
	batches := make([]Batch, len(out))
	for n, of := range out {
		b := &batches[n]
		var ws []whose
		for _, i := range of {
			b.Targets, ws = append(b.Targets, targets[i]), append(ws, all[i])
			if b.Anime == "" && !all[i].mute {
				b.Anime = all[i].name
			}
		}
		plan, ok := s.named(b.Targets, ws)
		if !ok {
			name := strings.NewReplacer("/", " ", `\`, " ").Replace(cmp.Or(b.Anime, ws[0].name)) // no folders
			b.Container = strings.Join(strings.Fields(name), "_")                                // as paths.Plan calls it
		}
		if ok && plan.CommonDirName == "" {
			continue
		}
		b.Name = strings.TrimSuffix(paths.ContainerFilename(b.Container, plan.DefaultContainerName()), ".tar.enc")
	}
	return batches
}

// whose tells which anime a target is of.
type whose struct {
	key   string // the same for all that are of it
	name  string // what it is called, or "" if nobody knows
	known bool   // the catalog has it
	mute  bool   // nothing tells: key stands for the target, or for the container it is in, called name
	own   string // the folder that a container is called after for it, but not of what is local
	at    string // where a cloud has that folder: two that are called the same have no name in common
}

type sorter struct {
	entries []catalog.Entry
	by      map[string]catalog.Entry
	folders []string         // of the catalog, that the targets are in
	guessed map[string]whose // by the name that was looked for: it takes long
	title   func(string) string
	home    string
}

func newSorter(targets []string, entries []catalog.Entry, title func(string) string) *sorter {
	s := &sorter{guessed: make(map[string]whose), title: title}
	var cloud []string
	for _, t := range targets {
		if pt := paths.ParseTarget(t); pt.Kind == paths.TargetAnitsu {
			cloud = append(cloud, pt.AnitsuPath)
		}
	}
	for f := range catalog.MatchFolders(entries, cloud) {
		s.folders = append(s.folders, f)
	}
	s.entries = withoutSeasons(entries)
	s.by = byName(s.entries)
	s.home, _ = os.UserHomeDir()
	return s
}

// says reports whether a name is that of an anime at all.
func says(name string) bool {
	n := catalog.Normalize(reTags.ReplaceAllString(name, " "))
	return strings.TrimSpace(name) != "" && !catalog.IsShared(name) && !paths.IsBucketFolderName(name) &&
		!reExtraDir.MatchString(strings.TrimSpace(name)) && (n == "" || !reNoName.MatchString(n))
}

func ofEntry(e catalog.Entry) whose {
	return whose{key: catalog.Normalize(e.Name), name: e.Name, known: true}
}

// folder is the anime that has a folder of that name in the catalog.
func (s *sorter) folder(name string) (whose, bool) {
	if !says(name) {
		return whose{}, false
	}
	for _, n := range []string{name, catalog.ExtractCleanAnimeName(reListed.ReplaceAllString(name, ""))} {
		if e, ok := s.by[catalog.Normalize(n)]; ok {
			return ofEntry(e), true
		}
	}
	return whose{}, false
}

// itself is an anime that is called name, whatever the catalog has.
func itself(name string) whose {
	key := catalog.Normalize(name)
	if key == "" { // not in Latin letters
		key = strings.ToLower(name)
	}
	return whose{key: key, name: name}
}

// guess is the anime that the name of a folder, file or torrent is about.
func (s *sorter) guess(name string) whose {
	if w, ok := s.folder(name); ok {
		return w
	}
	clean := cmp.Or(catalog.ExtractCleanAnimeName(reListed.ReplaceAllString(name, "")), name)
	w, done := s.guessed[clean]
	if !done {
		if e, ok := catalog.MatchVideos(clean, nil, s.entries); ok {
			w = ofEntry(e)
		} else {
			w = itself(clean)
		}
		s.guessed[clean] = w
	}
	return w
}

// of tells of which anime a target is.
func (s *sorter) of(target string) whose {
	pt := paths.ParseTarget(target)
	_, rel, isFile := paths.TargetContainerPath(target)
	var dirs []string // in the container
	if isFile {
		rel = path.Dir(rel)
	}
	if rel != "" && rel != "." {
		dirs = strings.Split(rel, "/")
	}
	switch {
	case pt.Kind == paths.TargetDir, pt.DestOverride != "": // the user says where it goes
		if len(dirs) == 0 {
			return s.file(target, path.Base(pt.DestOverride))
		}
		w, ok := s.folder(dirs[0])
		if !ok {
			w = itself(dirs[0])
			w.mute = !says(dirs[0])
		}
		w.own = dirs[0]
		return w
	case pt.Kind == paths.TargetAnitsu:
		at := strings.Trim(pt.AnitsuPath, "/")
		if !isFile {
			at += "/x"
		}
		plan := paths.BuildPlanWithFolders([]paths.PlannedItem{{RemotePath: at}}, s.folders)
		name := plan.CommonDirName
		if name == "" {
			return s.file(target, path.Base(at))
		}
		w, ok := s.folder(name)
		switch {
		case ok:
		case paths.IsWorldsubTarget(target): // which calls them in its own way
			w = s.guess(name)
		default:
			w = itself(name)
		}
		w.own, w.at = name, plan.CommonDirPath
		return w
	case pt.Kind == paths.TargetNyaa:
		title := s.title(target)
		if title == "" {
			return whose{key: "\x00" + pt.NyaaSource}
		}
		w := s.guess(title)
		if w.own = w.name; !w.known {
			w.own = nyaa.ExtractCleanAnimeTitle(title)
		}
		return w
	case pt.Kind == paths.TargetRemotePartial:
		if pt.InnerPath == "" {
			dirs = nil // it was only its name
		}
		return s.inContainer(pt.RemoteArchive, dirs)
	}
	return s.onDisk(target, pt.LocalPath, isFile)
}

// file goes by the name of a file alone.
func (s *sorter) file(target, name string) whose {
	if !says(titleOf(name)) {
		return whose{key: "\x00" + target, mute: true}
	}
	return s.guess(name)
}

// inContainer goes by the folders of what is chosen of a container, and then by
// the name of the container.
func (s *sorter) inContainer(target string, dirs []string) (w whose) {
	defer func() { w.own = path.Join(dirs[:min(len(dirs), 1)]...) }()
	for _, d := range dirs {
		if w, ok := s.folder(d); ok {
			return w
		}
	}
	if len(dirs) > 0 && says(dirs[0]) {
		return s.guess(dirs[0])
	}
	name := strings.TrimSuffix(path.Base(target), ".tar.enc")
	w = s.guess(name)
	if !w.known && len(dirs) > 0 { // "Extras" of who knows what
		return whose{key: "\x00" + target, name: name, mute: true}
	}
	return w
}

// upTo is how many folders above a file or folder may be that of its anime.
const upTo = 3

// onDisk goes by the folders that it is in, as far as they are the user's.
func (s *sorter) onDisk(target, at string, isFile bool) whose {
	names := s.above(at)
	file := ""
	if isFile && len(names) > 0 {
		file, names = names[0], names[1:]
	}
	names = names[:min(len(names), upTo+1)]
	for _, n := range names {
		if w, ok := s.folder(n); ok {
			return w
		}
	}
	if file != "" && says(titleOf(file)) {
		if w := s.guess(file); w.known {
			return w
		}
	}
	for _, n := range names {
		if says(n) {
			return s.guess(n)
		}
		if catalog.IsShared(n) && !reExtraDir.MatchString(n) { // "Videos": what that is in is of no anime
			break
		}
	}
	return s.file(target, file)
}

// above are the names of what is at a path of the disk and of the folders that it
// is in, up to the user's own.
func (s *sorter) above(at string) (names []string) {
	at = filepath.Clean(at)
	if rel, err := filepath.Rel(s.home, at); s.home != "" && err == nil && filepath.IsLocal(rel) {
		at = rel
	}
	segs := strings.Split(filepath.ToSlash(at), "/")
	slices.Reverse(segs)
	return slices.DeleteFunc(segs, func(d string) bool { return d == "" || d == "." })
}

// named reports whether the container of targets gets the name of their anime by
// itself, as archive.StreamMixed calls it: after the folder of plan, if it can be
// told which.
func (s *sorter) named(targets []string, ws []whose) (plan paths.Plan, ok bool) {
	if len(ws) == 1 && ws[0].name == "" {
		return plan, true // there is none to give it
	}
	for _, w := range ws {
		own, at := plan.CommonDirName, plan.CommonDirPath
		if w.mute || w.own != "" && (!says(w.own) || own != "" && !strings.EqualFold(own, w.own)) || w.at != "" && at != "" && at != w.at {
			return plan, false
		}
		plan.CommonDirName, plan.CommonDirPath = cmp.Or(own, w.own), cmp.Or(at, w.at)
	}
	if plan.CommonDirName != "" {
		return plan, s.suits(plan, ws[0])
	}
	at := "" // on the disk: the one that is there, or the folder that they share
	for i, t := range targets {
		pt := paths.ParseTarget(t)
		switch p := pt.LocalPath; {
		case p == "" || pt.DestOverride != "":
			return plan, len(targets) == 1 && pt.DestOverride == ""
		case len(targets) == 1:
			at = p
		case i == 0:
			at = filepath.Dir(p)
		default:
			at = common(at, filepath.Dir(p))
		}
	}
	name := filepath.Base(at)
	plan.CommonDirName = name
	return plan, says(name) && says(titleOf(name)) && s.guess(name).key == ws[0].key && s.suits(plan, ws[0])
}

// suits reports whether the name that plan gives a container is right for it. That
// of a release isn't always what the anime is called here, and may change from one
// to the next. The user's own folders and those of the clouds keep theirs.
func (s *sorter) suits(plan paths.Plan, w whose) bool {
	return !w.known || !plan.OfRelease() || strings.EqualFold(plan.ContainerTitle(), w.name)
}

// common is the folder that two others are in.
func common(a, b string) string {
	for a != b {
		if len(a) < len(b) {
			a, b = b, a
		}
		a = filepath.Dir(a)
	}
	return a
}
