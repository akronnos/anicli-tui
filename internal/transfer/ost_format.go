package transfer

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
)

// The cloud has many albums twice: "Album/01 - Song.flac" and, in a folder
// "MP3" there, "01 - Song.mp3", sometimes with a second "Versão 02" in it. That
// folder isn't always a copy: next to the FLACs of a radio show it has other
// episodes, and one that the album has only as MP3. So each song is looked for
// in the other format, and stays if it isn't found.

var (
	// reVersion is a folder with an album, or a disc of one, in some format or
	// ripped by somebody else, by catalog.Normalize of its name.
	reVersion = regexp.MustCompile(`^(?:(?:mp3|flac)(?:\d{2,4}(?:k|kbps|bits?)?|v0|vbr|cbr)?|wav|alac|aac|ogg|opus|lossless|lossy|hires|vers?(?:ao|ion)?\d{1,3})$`)
	// reFormatTag says the format in the name of an album.
	reFormatTag = regexp.MustCompile(`(?i)\s*[\[(](?:[^\])]*[^\])\pL\d])?(?:mp3|flac|lossless|lossy|hi-?res)(?:[^\])\pL][^\])]*)?[\])]`)
	reTrack     = regexp.MustCompile(`^(?:(\d{1,2})[-.])?(\d{1,3})(?:\s*[-._)]+\s*|\s+)(\S.*)$`)
	// reAboutSongs is a file that says something of the songs next to it.
	reAboutSongs = regexp.MustCompile(`(?i)\.(?:txt|cue|log|m3u8?|nfo|sfv|md5|ffp|accurip)$`)
)

// track is a song by the name of its file.
type track struct {
	file       int // among those that are looked at
	dir        string
	disc, no   int // 0: the name doesn't say
	title      string
	size       int64
	isLossless bool
}

func trackOf(i int, f anitsu.RemoteFile) track {
	dir, name := path.Split(f.RemotePath)
	ext := path.Ext(name)
	t := track{file: i, dir: path.Clean(dir), size: f.Size, isLossless: isLossless(name)}
	name = strings.TrimSpace(strings.TrimSuffix(name, ext))
	if m := reTrack.FindStringSubmatch(name); m != nil {
		t.disc, _ = strconv.Atoi(m[1])
		t.no, _ = strconv.Atoi(m[2])
		name = m[3]
	}
	t.title = catalog.Normalize(name)
	return t
}

func isLossless(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".flac", ".wav", ".ape", ".tak", ".tta", ".wv", ".alac", ".aiff":
		return true
	}
	return false
}

// sameDisc is false if both say of which they are, and it isn't the same.
func (t track) sameDisc(o track) bool { return t.disc == 0 || o.disc == 0 || t.disc == o.disc }

// albumOf is the folder of an album, or of a disc of it, that dir has some
// version of.
func albumOf(dir string) string {
	segs := slices.DeleteFunc(strings.Split(dir, "/"), func(s string) bool { return reVersion.MatchString(catalog.Normalize(s)) })
	for i, s := range segs {
		segs[i] = strings.TrimSpace(reFormatTag.ReplaceAllString(s, ""))
	}
	return strings.ToLower(strings.Join(segs, "/"))
}

// inOneFormat leaves out the songs of an OST that are there in the other format
// as well, and what only they needed. out are those. With config.OSTFLAC, any
// lossless format will do, and with config.OSTMP3 any other.
func inOneFormat(files []anitsu.RemoteFile, format string) (left, out []anitsu.RemoteFile) {
	if format != config.OSTFLAC && format != config.OSTMP3 {
		return files, nil
	}
	type album struct{ wanted, others []track }
	albums := make(map[string]*album)
	for i, f := range files {
		if !isSong(f.RemotePath) {
			continue
		}
		t := trackOf(i, f)
		at := albumOf(t.dir)
		if albums[at] == nil {
			albums[at] = &album{}
		}
		if t.isLossless == (format == config.OSTFLAC) {
			albums[at].wanted = append(albums[at].wanted, t)
		} else {
			albums[at].others = append(albums[at].others, t)
		}
	}
	twice := make(map[int]bool)
	for _, a := range albums {
		for _, t := range alsoIn(a.wanted, a.others) {
			twice[t.file] = true
		}
	}
	if len(twice) == 0 {
		return files, nil
	}

	// A folder without any of its songs doesn't need their texts, nor a picture
	// that the album has elsewhere.
	songs, empty := make(map[string]bool), make(map[string]bool)
	for i, f := range files {
		if dir := path.Dir(f.RemotePath); !isSong(f.RemotePath) {
			continue
		} else if twice[i] {
			empty[dir] = true
		} else {
			songs[dir] = true
		}
	}
	for dir := range songs {
		delete(empty, dir)
	}
	picture := func(f anitsu.RemoteFile) string {
		dir, name := path.Split(f.RemotePath)
		segs := slices.DeleteFunc(strings.Split(path.Clean(dir), "/"), reScan.MatchString)
		return albumOf(strings.Join(segs, "/")) + "/" + strings.ToLower(name)
	}
	pictures := make(map[string]bool)
	for _, f := range files {
		if isPicture(f.RemotePath) && !empty[path.Dir(f.RemotePath)] {
			pictures[picture(f)] = true
		}
	}
	for i, f := range files {
		if twice[i] || empty[path.Dir(f.RemotePath)] && (reAboutSongs.MatchString(f.RemotePath) || isPicture(f.RemotePath) && pictures[picture(f)]) {
			out = append(out, f)
		} else {
			left = append(left, f)
		}
	}
	return left, out
}

// alsoIn are those of others, songs of one album, that are among wanted, which
// is the same album in another format.
func alsoIn(wanted, others []track) (same []track) {
	byDir := func(tracks []track) (dirs []string, in map[string][]track) {
		in = make(map[string][]track)
		for _, t := range tracks {
			if in[t.dir] == nil {
				dirs = append(dirs, t.dir)
			}
			in[t.dir] = append(in[t.dir], t)
		}
		return dirs, in
	}
	wantedDirs, wantedIn := byDir(wanted)
	otherDirs, otherIn := byDir(others)
	titled := func(t track, among []track) bool {
		return t.title != "" && slices.ContainsFunc(among, func(w track) bool { return w.title == t.title && w.sameDisc(t) })
	}
	for _, dir := range otherDirs {
		var rest []track
		for _, t := range otherIn[dir] {
			// One that the album has in no other format is still there twice.
			if titled(t, wanted) || wantedIn[dir] == nil && slices.ContainsFunc(wantedDirs, func(w string) bool { return titled(t, otherIn[w]) }) {
				same = append(same, t)
			} else {
				rest = append(rest, t)
			}
		}
		// The titles of the others may be translated, or typed differently.
		if slices.ContainsFunc(wantedDirs, func(w string) bool {
			return sameTracks(rest, slices.DeleteFunc(slices.Clone(wantedIn[w]), func(t track) bool { return titled(t, otherIn[dir]) }))
		}) {
			same = append(same, rest...)
		}
	}
	return same
}

// sameTracks tells if a and b, songs of one album in two formats whose titles
// say nothing, are the same: as many, with the same numbers, and with sizes that
// make sense. An MP3 took a tenth to four fifths of its FLAC on the cloud, and
// those of one album not three times more for one song than for another.
func sameTracks(a, b []track) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	discs := !slices.ContainsFunc(slices.Concat(a, b), func(t track) bool { return t.disc == 0 })
	numbered := make(map[[2]int]track, len(b))
	key := func(t track) [2]int {
		if discs {
			return [2]int{t.disc, t.no}
		}
		return [2]int{0, t.no}
	}
	for _, t := range b {
		numbered[key(t)] = t
	}
	if len(numbered) != len(b) {
		return false
	}
	low, high := 1.0, 0.0
	for _, t := range a {
		o, ok := numbered[key(t)]
		if !ok || t.no == 0 || !t.sameDisc(o) {
			return false
		}
		delete(numbered, key(t))
		small, large := t.size, o.size
		if t.isLossless {
			small, large = large, small
		}
		if small <= 0 || small >= large {
			return false
		}
		part := float64(small) / float64(large)
		low, high = min(low, part), max(high, part)
	}
	return high <= 3*low
}
