package mux

import (
	"context"
	"path"
	"regexp"
	"slices"
	"strings"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// What is merged gets names that earlier merges didn't give (see formerNaming), and
// a container keeps those that it has. Here all of its merged files are given the ones
// that they would get today. They are known by the tag that they have in the place of
// a release's group: nothing else tells them from the files of others, whose names are
// theirs to give.

// Renamed is a merged file, or a folder of them, that gets another name.
type Renamed struct {
	Path   string // where it is
	To     string // its new name, alone
	Folder bool
}

// RightNames is what has to be renamed in a container.
type RightNames struct {
	List  []Renamed // a folder is before what is in it, which may be with other files
	Taken []string  // what stays as it is, as its new name is that of something else there
	Files int       // how many of List are merged files
}

// group stands for the tag, as a group that is found wherever the tag may be.
const group = "x"

// reWrittenCount is what merges put before the group of a name with dots or spaces.
var reWrittenCount = regexp.MustCompile(`[ ._]\[?(?:Dual|Multi)-Audio\]?$`)

// unmerged is name, a merged file's or a folder's, with group in the place of tag. It is
// "" if tag isn't there.
func unmerged(name, tag string, folder bool) string {
	if bare, noted := paths.Unnoted(name); noted && folder {
		if bare = unmerged(bare, tag, folder); bare != "" {
			return paths.Note(bare)
		}
		return ""
	}
	if tag = cleanTag(tag); tag == "" || !strings.Contains(name, strings.Fields(tag)[0]) {
		return ""
	}
	stem, ext := name, ""
	if !folder {
		if stem = strings.TrimSuffix(name, ".mkv"); stem == name {
			return "" // merges are all .mkv
		}
		ext = ".mkv"
	}
	is := func(name string, want groupKind) bool {
		_, _, kind := findGroup(withCRC(name, crcMark))
		return kind == want
	}
	if rest, ok := strings.CutPrefix(stem, "["+tag+"]"); ok {
		if in := "[" + group + "]" + rest; is(in, groupLead) {
			return in + ext
		}
	}
	if before := strings.TrimRight(strings.TrimSuffix(stem, crcOf(stem)), " ._"); strings.HasSuffix(before, "["+tag+"]") {
		if in := strings.TrimSuffix(before, tag+"]") + group + "]" + stem[len(before):]; is(in, groupTrail) {
			return in + ext
		}
	}
	for _, sep := range []string{" ", ".", "_"} {
		if before, ok := strings.CutSuffix(stem, "-"+strings.ReplaceAll(tag, " ", sep)); ok {
			if in := reWrittenCount.ReplaceAllString(before, "") + "-" + group; is(in, groupScene) {
				return in + ext
			}
		}
	}
	return ""
}

// dubbed is has with what came from other files than the video marked as such, for name,
// which doesn't tell yet. The file doesn't say either: it is taken to be what is in another
// language than the audio that the name tells of.
func dubbed(name string, has []sound) []sound {
	var own []string
	for _, t := range toldSounds(name) {
		if at := slices.IndexFunc(has, t.sound.like); at >= 0 {
			own = append(own, has[at].langs...)
		}
	}
	out := slices.Clone(has)
	for i := range out {
		out[i].added = slices.ContainsFunc(out[i].langs, func(l string) bool { return !slices.Contains(own, l) })
	}
	return out
}

// rightName is the name that a merge gives today to what is called name, a merged file or
// a folder of them, which is in the folders above and has the audio in. It is name itself
// for anything else.
func rightName(name string, above []string, tag string, in audio, folder bool) string {
	was := unmerged(name, tag, folder)
	if was == "" {
		return name
	}
	in.sounds = dubbed(was, in.sounds)
	now := naming{}.of(was, above, tag, in, folder)
	return strings.Replace(now, crcMark, crcOf(name), 1) // the file is the same
}

// mergedIn is merged for the container idx, and says why if there are none.
func mergedIn(idx *archive.ArchiveIndex, tag string) ([]crypto.TarEntryMeta, error) {
	if cleanTag(tag) == "" {
		return nil, i18n.Error("merged files are known by your tag, and there is none (mux_tag)")
	}
	files := merged(idx.Entries, tag)
	if len(files) == 0 {
		return nil, i18n.Errorf("nothing in %s has your tag: [%s]", idx.Name, cleanTag(tag))
	}
	return files, nil
}

// merged finds the merged files among entries.
func merged(entries []crypto.TarEntryMeta, tag string) (out []crypto.TarEntryMeta) {
	for _, e := range entries {
		if !e.IsDir && unmerged(path.Base(e.Path), tag, false) != "" {
			out = append(out, e)
		}
	}
	return out
}

// Merged is how many files of a container were merged with tag, and how many of them have
// a name in the way of others, with dots: that these are to be put right shows without
// reading anything. If there are none, err says why.
func Merged(idx *archive.ArchiveIndex, tag string) (files, dotted int, err error) {
	found, err := mergedIn(idx, tag)
	for _, e := range found {
		dir, name := path.Split(e.Path)
		files++
		was := unmerged(name, tag, false)
		if bracketed(was, strings.Split(strings.Trim(dir, "/"), "/"), false) != was {
			dotted++
		}
	}
	return files, dotted, err
}

// FindRightNames reads what audio the merged files of the container idx have, and tells
// what to rename for all of them to be called as merges are today.
func FindRightNames(ctx context.Context, idx *archive.ArchiveIndex, tag string, opts archive.RemoteInspectOptions) (*RightNames, error) {
	files, err := mergedIn(idx, tag)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range files {
		names = append(names, e.Path)
	}
	has := make(map[string]audio)
	var failed error
	opts.Index = idx
	whole := func(info inspect.VideoInfo) bool { return len(info.Video) > 0 && info.Missing == 0 }
	err = archive.Headers(ctx, idx.Target, names, opts, whole,
		func(name string, info inspect.VideoInfo, err error) {
			if err == nil && !whole(info) {
				err = i18n.Error("it doesn't say which tracks it has")
			}
			if err != nil {
				if failed == nil {
					failed = i18n.Errorf("read %s: %w", path.Base(name), err)
				}
				return
			}
			var tracks []foundTrack
			for _, t := range audioTracks(info) {
				tracks = append(tracks, foundTrack{track: t, kind: transfer.MuxAudio})
			}
			has[name] = audioOf(tracks, nil)
		})
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case err != nil:
		return nil, err
	case failed != nil:
		return nil, failed
	}
	return rightNames(idx.Entries, tag, has), nil
}

// rightNames is FindRightNames once the audio of the merged files is known, by their paths.
func rightNames(entries []crypto.TarEntryMeta, tag string, has map[string]audio) *RightNames {
	key := func(p string) string { return strings.ToLower(strings.Trim(p, "/")) }
	there := make(map[string]bool) // what there is, and what is given
	for _, e := range entries {
		for p := key(e.Path); p != "."; p = path.Dir(p) {
			there[p] = true
		}
	}
	r := &RightNames{}
	give := func(p, name string, folder bool) bool {
		to := path.Join(path.Dir(p), name)
		if to == p {
			return false
		}
		if key(to) != key(p) && there[key(to)] {
			r.Taken = append(r.Taken, p)
			return false
		}
		there[key(to)] = true
		r.List = append(r.List, Renamed{p, name, folder})
		return true
	}

	in := make(folders)
	files := merged(entries, tag)
	for _, e := range files {
		in.add(e.Path, has[e.Path])
	}
	dirs, stems := make(map[string]bool), make(map[string]string) // the paths of files, and their new names
	for _, e := range files {
		segs := strings.Split(e.Path, "/")
		last := len(segs) - 1
		for i, seg := range segs[:last] {
			if dir := strings.Join(segs[:i+1], "/"); !dirs[dir] {
				dirs[dir] = true
				give(dir, rightName(seg, segs[:i], tag, in[dir], true), true)
			}
		}
		stem := strings.TrimSuffix(e.Path, ".mkv")
		stems[stem] = ""
		if name := rightName(segs[last], segs[:last], tag, has[e.Path], false); give(e.Path, name, false) {
			r.Files++
			stems[stem] = strings.TrimSuffix(name, ".mkv")
		}
	}
	// What goes with an episode, such as its subtitles, has its name.
	for _, e := range entries {
		if e.IsDir || transfer.IsVideoFile(e.Path) {
			continue
		}
		for at := len(e.Path) - 1; at > 0 && e.Path[at] != '/'; at-- { // of 1 and 1.5, the longest
			if now, ok := stems[e.Path[:at]]; ok && e.Path[at] == '.' {
				if now != "" {
					give(e.Path, now+e.Path[at:], false)
				}
				break
			}
		}
	}
	slices.SortFunc(r.List, func(a, b Renamed) int { // the files of a folder right after it
		return paths.NaturalCompare(strings.ReplaceAll(a.Path, "/", "\x00"), strings.ReplaceAll(b.Path, "/", "\x00"))
	})
	return r
}

// WithoutCRC is a name without its checksum, which is another one in each file.
func WithoutCRC(name string) string { return withCRC(name, "") }

// Edit is what does it, as one change of the container. What is in a folder goes before
// the folder, which is still where it was then.
func (r *RightNames) Edit() (e archive.Edit) {
	for _, folder := range []bool{false, true} {
		for _, it := range slices.Backward(r.List) {
			if it.Folder == folder {
				e.Move = append(e.Move, archive.MoveTo{From: it.Path, To: path.Join(path.Dir(it.Path), it.To)})
			}
		}
	}
	return e
}
