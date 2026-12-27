package nyaa

import (
	"crypto/sha1"
	"encoding/hex"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"

	"anicli-tui/internal/paths"
)

// maxSafeNameRunes is where paths.SafeName cuts a name.
const maxSafeNameRunes = 150

// torrentLayout gives every file of a torrent the path it takes on disk, in
// the stage dir and under the anime folder: each path element goes through
// paths.SafeName. SafeName can turn two different names into one (it cuts
// names at 150 characters and replaces characters Windows refuses). anacrolix
// then refuses the whole torrent, and placement would let one file replace
// the other. So a file whose path collides with an earlier file's gets a
// short hash of its original path added to its name. Names that never
// collided stay as they were.
type torrentLayout struct {
	files map[string][]string // layoutKey -> safe segments, the torrent name first
}

// layoutKey identifies a file of a torrent by its place in the torrent and
// its original path. anacrolix passes copies of its FileInfo values, so a
// pointer would not do.
func layoutKey(offset, length int64, bestPath []string) string {
	return strconv.FormatInt(offset, 10) + ":" + strconv.FormatInt(length, 10) + "\x00" + strings.Join(bestPath, "\x00")
}

// safeParts splits one torrent path element on both separators, as
// FormatBundleRelPath always did, and makes each part a safe name. raw holds
// the original parts, aligned with safe.
func safeParts(elem string) (safe, raw []string) {
	for _, p := range strings.Split(strings.ReplaceAll(elem, "\\", "/"), "/") {
		if p == "" || p == "." || p == ".." {
			continue
		}
		safe = append(safe, paths.SafeName(p))
		raw = append(raw, p)
	}
	return safe, raw
}

func newTorrentLayout(info *metainfo.Info) *torrentLayout {
	l := &torrentLayout{files: make(map[string][]string)}
	var rootSafe, rootRaw []string
	if name := info.BestName(); name != "" && name != metainfo.NoName {
		rootSafe, rootRaw = safeParts(name)
	}

	// Claims mirror anacrolix's own check (storage.checkTorrentFilePaths): a
	// file claims its path and its .part path, and its folders claim theirs.
	// Keys are lower case, so names that differ only in case don't overwrite
	// each other on case-insensitive disks either.
	type claim struct {
		dir     bool
		padding int64 // length of a BEP 47 padding file, -1 for other files
	}
	claims := make(map[string]claim)
	key := func(segs []string) string { return strings.ToLower(strings.Join(segs, "/")) }
	sharesPath := func(prev claim, padding int64) bool {
		return !prev.dir && padding >= 0 && prev.padding == padding
	}

	for fi := range info.UpvertedFilesIter() {
		segs := append([]string(nil), rootSafe...)
		raws := append([]string(nil), rootRaw...)
		for _, elem := range fi.BestPath() {
			s, r := safeParts(elem)
			segs = append(segs, s...)
			raws = append(raws, r...)
		}
		if len(segs) == 0 {
			segs, raws = []string{"torrent.data"}, []string{"torrent.data"}
		}
		padding := int64(-1)
		if strings.ContainsRune(fi.Attr, 'p') {
			padding = fi.Length
		}

		// A folder whose name a file already took: rename the folder. The
		// hash comes from the original folder path, so every file of that
		// folder lands in the same renamed folder.
		for k := 1; k < len(segs); k++ {
			for attempt := 0; ; attempt++ {
				prev, ok := claims[key(segs[:k])]
				if !ok || prev.dir {
					break
				}
				segs[k-1] = hashedName(paths.SafeName(raws[k-1]), strings.Join(raws[:k], "/"), attempt)
			}
		}
		// A file whose path, or .part path, another file or folder already
		// took: rename the file.
		full := strings.Join(raws, "/")
		for attempt := 0; ; attempt++ {
			k := key(segs)
			prev, ok := claims[k]
			if ok && sharesPath(prev, padding) {
				break
			}
			_, partTaken := claims[k+".part"]
			if !ok && !partTaken {
				break
			}
			last := len(segs) - 1
			segs[last] = hashedName(paths.SafeName(raws[last]), full, attempt)
		}

		k := key(segs)
		claims[k] = claim{padding: padding}
		claims[k+".part"] = claim{padding: padding}
		for d := 1; d < len(segs); d++ {
			if _, ok := claims[key(segs[:d])]; !ok {
				claims[key(segs[:d])] = claim{dir: true, padding: -1}
			}
		}
		l.files[layoutKey(fi.TorrentOffset, fi.Length, fi.BestPath())] = segs
	}
	return l
}

// hashedName adds " ~" and 8 hex digits of a hash of origPath to a safe name,
// before its extension, keeping it within SafeName's length limit, so that
// SafeName leaves the result as it is.
func hashedName(safe, origPath string, attempt int) string {
	input := origPath
	if attempt > 0 {
		input += "#" + strconv.Itoa(attempt)
	}
	sum := sha1.Sum([]byte(input))
	tag := " ~" + hex.EncodeToString(sum[:4])
	ext := path.Ext(safe)
	if ext == safe || len([]rune(ext)) > 12 {
		ext = ""
	}
	stem := []rune(strings.TrimSuffix(safe, ext))
	if keep := maxSafeNameRunes - len([]rune(tag)) - len([]rune(ext)); len(stem) > keep {
		stem = stem[:max(keep, 0)]
	}
	return strings.TrimRight(string(stem), " .") + tag + ext
}

// segments returns the safe path of a torrent file, the torrent name first.
func (l *torrentLayout) segments(offset, length int64, bestPath []string) []string {
	if l != nil {
		if segs, ok := l.files[layoutKey(offset, length, bestPath)]; ok {
			return segs
		}
	}
	// Not a file of this torrent: fall back to plain safe names.
	var segs []string
	for _, elem := range bestPath {
		s, _ := safeParts(elem)
		segs = append(segs, s...)
	}
	return segs
}

// inTorrent is a file of a torrent, by what its path is made from: of an open
// one, or of one of which only the .torrent was read.
type inTorrent struct {
	path           string // with the torrent's name first
	offset, length int64
	best           []string
}

func fileOf(f *torrent.File) inTorrent {
	fi := f.FileInfo()
	return inTorrent{f.Path(), f.Offset(), f.Length(), fi.BestPath()}
}

// filesOf lists the files of info as an open torrent would.
func filesOf(info *metainfo.Info) []inTorrent {
	var out []inTorrent
	for fi := range info.UpvertedFilesIter() {
		best := fi.BestPath()
		out = append(out, inTorrent{strings.Join(append([]string{info.BestName()}, best...), "/"), fi.TorrentOffset, fi.Length, best})
	}
	return out
}

// fileSegments returns the safe path of f.
func (l *torrentLayout) fileSegments(f inTorrent) []string {
	return l.segments(f.offset, f.length, f.best)
}

// filePath returns the safe slash path of f, the torrent name first, as
// FormatBundleRelPath expects it.
func (l *torrentLayout) filePath(f inTorrent) string {
	return strings.Join(l.fileSegments(f), "/")
}

// renamedBase reports the plain safe name of f and the name it takes. They
// differ only for a file whose name had to be made unique.
func (l *torrentLayout) renamedBase(f inTorrent) (plain, unique string) {
	segs := l.fileSegments(f)
	if len(segs) == 0 {
		return "", ""
	}
	unique = segs[len(segs)-1]
	plain = unique
	raw := strings.Split(strings.ReplaceAll(f.path, "\\", "/"), "/")
	for i := len(raw) - 1; i >= 0; i-- {
		if p := raw[i]; p != "" && p != "." && p != ".." {
			plain = paths.SafeName(p)
			break
		}
	}
	return plain, unique
}

// layoutCache keeps one layout per torrent info for the life of a session:
// the storage asks for a path once per file.
type layoutCache struct {
	mu sync.Mutex
	m  map[*metainfo.Info]*torrentLayout
}

func (c *layoutCache) get(info *metainfo.Info) *torrentLayout {
	if info == nil {
		return nil
	}
	if c == nil {
		return newTorrentLayout(info)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if l, ok := c.m[info]; ok {
		return l
	}
	if c.m == nil {
		c.m = make(map[*metainfo.Info]*torrentLayout)
	}
	l := newTorrentLayout(info)
	c.m[info] = l
	return l
}
