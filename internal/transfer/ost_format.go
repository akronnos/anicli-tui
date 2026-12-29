package transfer

import (
	"math"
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
// in the other format, and stays if it isn't found. Of two MP3 versions, one
// goes if the other has all of its songs.

var (
	// reVersion is a folder with an album, or a disc of one, in some format or
	// ripped by somebody else, by catalog.Normalize of its name.
	reVersion = regexp.MustCompile(`^(?:(?:mp3|flac)(?:\d{2,4}(?:k|kbps|bits?)?|v0|vbr|cbr)?|wav|alac|aac|ogg|opus|lossless|lossy|hires|vers?(?:ao|ion)?\d{1,3})$`)
	// reFormatTag says the format in the name of an album.
	reFormatTag = regexp.MustCompile(`(?i)\s*[\[(](?:[^\])]*[^\])\pL\d])?(?:mp3|flac|lossless|lossy|hi-?res)(?:[^\])\pL][^\])]*)?[\])]`)
	reTrack     = regexp.MustCompile(`^(?:(\d{1,2})[-.])?(\d{1,3})(?:\s*[-._)]+\s*|\s+)(\S.*)$`)
	// reShort and reNoVoice say in a title that it isn't the song as it was sung.
	reShort   = regexp.MustCompile(`(?i)\b(?:tv|anime|movie|game|short)[\s._-]*(?:animation|on[\s._-]air)?[\s._-]*(?:size|edit|cut|mix|ver)`)
	reNoVoice = regexp.MustCompile(`(?i)\b(?:inst(?:rumental)?|karaoke|(?:off|without|no)[\s._-]*vocals?|vocals?[\s._-]*off)\b|カラオケ`)
	// reAboutSongs is a file that says something of the songs next to it.
	reAboutSongs = regexp.MustCompile(`(?i)\.(?:txt|cue|log|m3u8?|nfo|sfv|md5|ffp|accurip)$`)
)

// track is a song by the name of its file.
type track struct {
	file       int // among those that are looked at
	dir        string
	disc, no   int // 0: the name doesn't say
	title      string
	isShort    bool // the title says so, of these two
	isNoVoice  bool
	size       int64
	isLossless bool
	isMP3      bool
}

func trackOf(i int, f anitsu.RemoteFile) track {
	dir, name := path.Split(f.RemotePath)
	ext := path.Ext(name)
	t := track{file: i, dir: path.Clean(dir), size: f.Size, isLossless: isLossless(name), isMP3: strings.EqualFold(ext, ".mp3")}
	name = strings.TrimSpace(strings.TrimSuffix(name, ext))
	if m := reTrack.FindStringSubmatch(name); m != nil {
		t.disc, _ = strconv.Atoi(m[1])
		t.no, _ = strconv.Atoi(m[2])
		name = m[3]
	}
	t.title, t.isShort, t.isNoVoice = catalog.Normalize(name), reShort.MatchString(name), reNoVoice.MatchString(name)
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

// sameTake is false if one is the TV size of a song, say, and the other isn't.
// Editions of an album may have these where others have the instrumentals.
func (t track) sameTake(o track) bool { return t.isShort == o.isShort && t.isNoVoice == o.isNoVoice }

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
// as well, or in a better MP3 version, and what only they needed. out are those.
// With config.OSTFLAC, any lossless format will do, and with config.OSTMP3 any
// other.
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
		var mp3s, lossless []track
		for _, t := range slices.Concat(a.wanted, a.others) {
			if t.isLossless {
				lossless = append(lossless, t)
			} else if t.isMP3 && !twice[t.file] {
				mp3s = append(mp3s, t)
			}
		}
		for _, t := range worseMP3s(mp3s, lossless) {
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

// byDir are the folders of tracks, in their order, and what is in each.
func byDir(tracks []track) (dirs []string, in map[string][]track) {
	in = make(map[string][]track)
	for _, t := range tracks {
		if in[t.dir] == nil {
			dirs = append(dirs, t.dir)
		}
		in[t.dir] = append(in[t.dir], t)
	}
	return dirs, in
}

// worseMP3s are the songs of the MP3 versions of an album that aren't needed, as
// another one has them all: that with fewer songs, or else the smaller files. An
// album isn't put together from two versions, so if each has a song that the
// other lacks, both stay. lossless are the album's songs in such a format.
func worseMP3s(tracks, lossless []track) (worse []track) {
	dirs, in := byDir(tracks)
	losslessDirs, losslessIn := byDir(lossless)
	slices.Sort(dirs) // "MP3" before the "Versão 02" in it
	for i, v := range dirs {
		for _, w := range dirs[i+1:] {
			if in[v] == nil || in[w] == nil {
				continue
			}
			goes, stays := v, w
			if len(in[v]) > len(in[w]) {
				goes, stays = w, v
			}
			size, other, ok := sameSongs(in[goes], in[stays])
			for _, l := range losslessDirs {
				if !ok {
					size, other, ok = sameSongs(titledLike(in[goes], losslessIn[l]), titledLike(in[stays], losslessIn[l]))
				}
			}
			if !ok {
				continue
			}
			// Pictures inside the songs make up to a twentieth.
			if len(in[v]) == len(in[w]) && other <= size+size/20 {
				goes = w
			}
			worse = append(worse, in[goes]...)
			delete(in, goes) // one always stays
		}
	}
	return worse
}

// sameSongs tells if all the songs of a, an MP3 version of an album, are in b,
// another one, and what size these have in each. They are told by title, or else
// by number if as many are left in both.
// "04 - Song (Instrumental)" and "04 - Song (TV size)" aren't the same, which
// only their sizes tell: those of one version are larger by about as much for
// each song. On the cloud that differed by up to 1.35 times between the songs of
// an album, and by 2.5 or more when some weren't the same.
func sameSongs(a, b []track) (sizeA, sizeB int64, ok bool) {
	pairs, rest, left := byTitle(a, b)
	if len(rest) > 0 {
		numbered := byNumber(rest, left)
		if numbered == nil {
			return 0, 0, false
		}
		pairs = append(pairs, numbered...)
	}
	// A picture inside each song of one version is a lot for a short one.
	more, less := int64(math.MaxInt64), int64(math.MaxInt64)
	for _, p := range pairs {
		if p[0].size <= 0 || p[1].size <= 0 {
			return 0, 0, false
		}
		sizeA += p[0].size
		sizeB += p[1].size
		more, less = min(more, p[0].size-p[1].size), min(less, p[1].size-p[0].size)
	}
	more, less = max(more, 0), max(less, 0)
	low, high := math.Inf(1), 0.0
	for _, p := range pairs {
		part := float64(p[0].size-more) / float64(p[1].size-less)
		low, high = min(low, part), max(high, part)
	}
	return sizeA, sizeB, high <= 1.7*low
}

// titledLike gives songs the titles that they have in lossless, a version of the
// same album, if all of them are found there. Two MP3 versions may have neither
// titles nor numbers in common, and each still be like that one: one in the
// titles, and the other in the numbers.
func titledLike(songs, lossless []track) []track {
	pairs, rest, left := byTitle(songs, lossless)
	if len(rest) > 0 {
		numbered := sameTracks(rest, left)
		if numbered == nil {
			return songs
		}
		pairs = append(pairs, numbered...)
	}
	titled := make([]track, len(pairs))
	for i, p := range pairs {
		titled[i] = p[0]
		titled[i].title = p[1].title
	}
	return titled
}

// byTitle are the songs of a with those of b that have the same titles, one for
// each, and what is left of both.
func byTitle(a, b []track) (pairs [][2]track, restA, restB []track) {
	restB = slices.Clone(b)
	for _, t := range a {
		i := slices.IndexFunc(restB, func(o track) bool { return t.title != "" && o.title == t.title && o.sameDisc(t) })
		if i < 0 {
			restA = append(restA, t)
			continue
		}
		pairs = append(pairs, [2]track{t, restB[i]})
		restB = slices.Delete(restB, i, i+1)
	}
	return pairs, restA, restB
}

// alsoIn are those of others, songs of one album, that are among wanted, which
// is the same album in another format.
func alsoIn(wanted, others []track) (same []track) {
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
			return sameTracks(rest, slices.DeleteFunc(slices.Clone(wantedIn[w]), func(t track) bool { return titled(t, otherIn[dir]) })) != nil
		}) {
			same = append(same, rest...)
		}
	}
	return same
}

// sameTracks are a and b, songs of one album in two formats whose titles say
// nothing, by twos, or nil if they aren't the same: as many, with the same numbers, and with sizes that
// make sense. An MP3 took a tenth to four fifths of its FLAC on the cloud, and
// those of one album not three times more for one song than for another.
func sameTracks(a, b []track) (pairs [][2]track) {
	pairs = byNumber(a, b)
	low, high := 1.0, 0.0
	for _, p := range pairs {
		small, large := p[0].size, p[1].size
		if p[0].isLossless {
			small, large = large, small
		}
		if small <= 0 || small >= large {
			return nil
		}
		part := float64(small) / float64(large)
		low, high = min(low, part), max(high, part)
	}
	if high > 3*low {
		return nil
	}
	return pairs
}

// byNumber are the songs of a with those of b that have the same numbers, or nil
// if that isn't one for each, or not the same by what their titles say.
func byNumber(a, b []track) (pairs [][2]track) {
	if len(a) != len(b) {
		return nil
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
		return nil
	}
	for _, t := range a {
		o, ok := numbered[key(t)]
		if !ok || t.no == 0 || !t.sameDisc(o) || !t.sameTake(o) {
			return nil
		}
		delete(numbered, key(t))
		pairs = append(pairs, [2]track{t, o})
	}
	return pairs
}
