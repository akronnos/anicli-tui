package transfer

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"image"
	_ "image/jpeg" // to tell the shape of pictures
	_ "image/png"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/seasons"
)

// Many albums of the cloud come without a cover, and players show nothing for
// them. A folder of songs that has no picture, nor its songs, gets one: that of
// its album, when it is close by or Apple's store has it, else its anime's. The
// latter is marked as a stopgap: when only covers are asked for, that of the
// album is looked for again, from where a transfer had no time to go on.

// musicFile is a file that is, or will be, where a plan goes.
type musicFile struct {
	rel    string // where it is there
	remote string // on the cloud, when it comes from there
	local  string // on this device, when it comes from it or is there already
	size   int64
	open   func(ctx context.Context, most int64) (io.ReadCloser, error) // from wherever else
}

// read gets the beginning of the file, or nothing when that has to wait.
func (f musicFile) read(ctx context.Context, client *anitsu.Client, most int64) []byte {
	if f.size > 0 {
		most = min(most, f.size)
	}
	var r io.ReadCloser
	switch {
	case f.open != nil:
		file, err := f.open(ctx, most)
		if err != nil {
			return nil
		}
		r = file
	case f.local != "":
		file, err := os.Open(f.local)
		if err != nil {
			return nil
		}
		r = file
	case f.remote != "" && client != nil:
		resp, err := client.OpenDownload(ctx, f.remote, 0, most-1)
		if err != nil {
			return nil
		}
		r = resp.Body
	default:
		return nil
	}
	defer r.Close()
	data, _ := io.ReadAll(io.LimitReader(r, most))
	return data
}

// planFiles are the files of a plan, and those that opts says are there, or
// will be.
func planFiles(plan paths.Plan, opts PlanExtrasOptions) []musicFile {
	out := make([]musicFile, 0, len(plan.Items)+len(opts.ItemPaths))
	seen := make(map[string]bool, len(plan.Items))
	add := func(f musicFile) {
		if k := strings.ToLower(f.rel); !seen[k] {
			out, seen[k] = append(out, f), true
		}
	}
	for _, it := range slices.Concat(plan.Items, opts.Others) {
		if it.IsDir {
			continue
		}
		f := musicFile{rel: it.RelPath, local: it.LocalPath, size: it.Size}
		if it.LocalPath == "" && it.OpenStream == nil && !it.IsCover {
			f.remote = it.RemotePath
		}
		add(f)
	}
	looked := make(map[string]bool)
	for _, p := range opts.ItemPaths {
		if p == "" || strings.HasSuffix(p, "/") {
			continue
		}
		if opts.Dest == "" {
			add(musicFile{rel: p})
			continue
		}
		f := musicFile{rel: p, local: paths.LocalPath(opts.Dest, p)}
		if _, err := os.Stat(f.local); err != nil {
			continue
		}
		add(f)
		if dir := path.Dir(p); isSong(p) && !looked[dir] { // it may have got a cover since
			looked[dir] = true
			for _, name := range picturesIn(filepath.Dir(f.local)) {
				add(musicFile{rel: dir + "/" + name, local: filepath.Join(filepath.Dir(f.local), name)})
			}
		}
	}
	return out
}

func isSong(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".mp3", ".flac", ".m4a", ".aac", ".ogg", ".opus", ".wav", ".wma", ".ape", ".tak", ".tta", ".wv", ".alac", ".aiff":
		return true
	}
	return false
}

func isPicture(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".webp", ".gif", ".bmp":
		return true
	}
	return false
}

// picturesIn are the names of the pictures in a folder of this device.
func picturesIn(dir string) (names []string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !e.IsDir() && isPicture(e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names
}

// songsCovered tells if a folder of this device has songs and a picture, which
// players show for them whatever its name.
func songsCovered(dir string) bool {
	entries, _ := os.ReadDir(dir)
	return slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return isSong(e.Name()) }) &&
		slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return isPicture(e.Name()) })
}

var (
	// reDatedAlbum is how the cloud names albums: "2021.06.02 - 86 OP1 (AICL-4066)".
	reDatedAlbum = regexp.MustCompile(`^\d{4}\.\d{2}\.\d{2} - `)
	// reMusic is said by folders of music.
	reMusic = regexp.MustCompile(`(?i)(?:^|[^\pL])(?:osts?|sound ?tracks?|m[uú]sicas?|music|cds?|singles?|albums?|songs?|bgm)(?:\d*[^\pL]|\d*$)|^\d{4}\.\d{2}\.\d{2} - `)
	// reShelf is a folder of music that isn't an album's by its name.
	reShelf = regexp.MustCompile(`(?i)^(?:osts?|sound ?tracks?|m[uú]sicas?|music|cds?|singles?|albums?|songs?|bgm)$`)
	// rePart is a folder that is only a part of an album: a disc, a format,
	// another edition or copy of it.
	rePart = regexp.MustCompile(`(?i)^(?:(?:cd|dis[ck]|dvd|vers(?:ão|ao|ion)|ver|side|lado)[\s._-]*\w{1,3}|(?:mp3|flac|wav|alac|aac|ogg|opus|lossless|lossy|hi-?res)(?:[\s._-].*)?|\S{0,6}盤)$`)
	reDisc = regexp.MustCompile(`(?i)^(?:cd|dis[ck]|dvd|side|lado)[\s._-]*\w{1,3}$`)
	reScan = regexp.MustCompile(`(?i)^(?:scans?|bk|booklets?|art(?:works?)?|covers?|jackets?|capas?|imagens|images?)$`)
	// reFront is a picture that says it is the front. A scan that doesn't is
	// often two pages wide, or the back.
	reFront    = regexp.MustCompile(`(?i)(?:^|[^\pL])(?:cover|folder|front|frente|capa)(?:[^\pL]|$)`)
	reNotFront = regexp.MustCompile(`(?i)back|inner|inside|spine|dis[ck]|dvd|\bcd\b|\bobi\b|tray|small|verso`)
	// reSeason is how the names of albums say which season they are of.
	reSeason = regexp.MustCompile(`(?i)(?:^|[^\pL\d])(?:(\d)(?:st|nd|rd|th) season|season (\d)|tv ?(\d)|s(\d))(?:[^\pL\d]|$)`)
	// reOSTFile is a file among songs, not a folder.
	reOSTFile = regexp.MustCompile(`(?i)\.(?:mp3|flac|m4a|aac|ogg|opus|wav|wma|ape|tak|tta|wv|alac|aiff|jpe?g|png|webp|gif|bmp|txt|cue|log|m3u8?|pdf|nfo|sfv|md5|zip|rar|7z|mkv|mp4)$`)
	// reAlong is what comes along in a folder: "Show (+ Another Show)".
	reAlong = regexp.MustCompile(`\s*\(\+[^)]*\)`)
)

// isMusic tells songs from other sound: beside a video it may be a dub.
func isMusic(f musicFile) bool {
	switch strings.ToLower(path.Ext(f.rel)) {
	case ".mp3", ".flac":
		return true
	}
	return isUnderOSTRootPath(f.remote) || slices.ContainsFunc(strings.Split(path.Dir(f.rel), "/"), func(seg string) bool {
		return reMusic.MatchString(strings.ReplaceAll(seg, "_", " "))
	})
}

// songDir is a folder of songs that has no picture.
type songDir struct {
	dir   string
	root  string // the album's folder: dir, or the one that dir is a part of
	songs []musicFile
	near  []musicFile // pictures close by that say they are the front, the closest first

	tags   albums.Tags
	of     *songAnime
	season string // folder of a season of it, when the album is of one
	cover  []byte
}

// songDirs finds, among files, the folders of songs that have no picture.
func songDirs(files []musicFile) (out []*songDir) {
	songs, pictures, videos := make(map[string][]musicFile), make(map[string][]musicFile), make(map[string]bool)
	for _, f := range files {
		switch dir, name := path.Dir(f.rel), path.Base(f.rel); {
		case dir == ".":
		case isSong(name):
			songs[dir] = append(songs[dir], f)
		case isPicture(name):
			pictures[dir] = append(pictures[dir], f)
		case IsVideoFile(name):
			videos[dir] = true
		}
	}
	for _, dir := range slices.Sorted(maps.Keys(songs)) {
		some := songs[dir]
		if len(pictures[dir]) > 0 || videos[dir] || !slices.ContainsFunc(some, isMusic) {
			continue
		}
		slices.SortFunc(some, func(a, b musicFile) int { return paths.NaturalCompare(a.rel, b.rel) })
		d := &songDir{dir: dir, root: dir, songs: some}
		for rePart.MatchString(path.Base(d.root)) && path.Dir(d.root) != "." {
			d.root = path.Dir(d.root)
		}
		away := make(map[string]int)
		for p := range pictures {
			if far, ok := d.distance(p); ok {
				away[p] = far
			}
		}
		for _, p := range slices.SortedFunc(maps.Keys(away), func(a, b string) int {
			return cmp.Or(cmp.Compare(away[a], away[b]), cmp.Compare(a, b))
		}) {
			for _, f := range pictures[p] {
				if name := path.Base(f.rel); reFront.MatchString(name) && !reNotFront.MatchString(name) {
					d.near = append(d.near, f)
				}
			}
		}
		out = append(out, d)
	}
	return out
}

// distance tells how far a folder of pictures is, if it is of the same album.
func (d *songDir) distance(pictures string) (far int, ok bool) {
	if pictures != d.root && !strings.HasPrefix(pictures, d.root+"/") {
		return 0, false
	}
	at := d.root
	for _, seg := range strings.FieldsFunc(strings.TrimPrefix(pictures, d.root), func(r rune) bool { return r == '/' }) {
		at += "/" + seg
		switch {
		case reScan.MatchString(seg):
			far++
		case !rePart.MatchString(seg):
			return 0, false // another album
		case d.dir == at || strings.HasPrefix(d.dir, at+"/"):
			far++
		default:
			far += 10 // another part's: perhaps of another edition
		}
	}
	return far, true
}

// readTags reads what the songs say of their album. Those of a folder that
// isn't an album's by its name may be of several.
func (d *songDir) readTags(ctx context.Context, client *anitsu.Client) {
	d.tags = albums.ReadTags(d.songs[0].read(ctx, client, albums.HeadSize))
	name := strings.ReplaceAll(path.Base(d.root), "_", " ")
	if len(d.songs) == 1 || reMusic.MatchString(name) && !reShelf.MatchString(name) {
		return
	}
	last := albums.ReadTags(d.songs[len(d.songs)-1].read(ctx, client, albums.HeadSize))
	if catalog.Normalize(last.Album) != catalog.Normalize(d.tags.Album) {
		d.tags = albums.Tags{Picture: d.tags.Picture && last.Picture}
	}
}

// songAnime is an anime that albums are of. What the catalog doesn't have has
// only a name.
type songAnime struct {
	entry catalog.Entry
	names []string
}

// songBook tells which anime albums are of.
type songBook struct {
	entries []catalog.Entry
	at      []animeAt // the folders of the anime where the plan goes
	named   map[string]int
	liked   map[string]*catalog.Entry // nil: none
	known   map[string]*songAnime
	strict  bool // a name that is only close to that of an anime isn't it, nor is "Singles"
}

// entry finds the anime with exactly that name.
func (b *songBook) entry(name string) (catalog.Entry, bool) {
	if catalog.IsShared(name) || b.strict && reShelf.MatchString(name) {
		return catalog.Entry{}, false
	}
	if b.named == nil {
		b.named = make(map[string]int, len(b.entries)*4)
		for i, e := range b.entries {
			for _, t := range e.AllTitles() {
				k := catalog.Normalize(t)
				if j, taken := b.named[k]; k != "" && (!taken || b.entries[j].Image == "" && e.Image != "") {
					b.named[k] = i
				}
			}
		}
	}
	i, ok := b.named[catalog.Normalize(name)]
	if !ok {
		return catalog.Entry{}, false
	}
	return b.entries[i], true
}

// anime is the one that a folder in dir is of.
func (b *songBook) anime(folder, dir string) *songAnime {
	folder = reAlong.ReplaceAllString(folder, "")
	e, ok := b.entry(folder)
	for _, a := range b.at {
		if !ok && a.entry.Image != "" && strings.HasPrefix(strings.ToLower(dir)+"/", strings.ToLower(a.dir)+"/") {
			e, ok = a.entry, true
		}
	}
	if !ok {
		e, _ = b.like(folder)
	}
	return b.once(e, folder)
}

// like finds the anime with that name, or else the one whose name is closest.
func (b *songBook) like(name string) (catalog.Entry, bool) {
	if e, ok := b.entry(name); ok || b.strict {
		return e, ok
	}
	e, known := b.liked[name]
	if !known { // it takes a while
		if like, ok := catalog.MatchByTitle(name, b.entries); ok {
			e = &like
		}
		if b.liked == nil {
			b.liked = make(map[string]*catalog.Entry)
		}
		b.liked[name] = e
	}
	if e == nil {
		return catalog.Entry{}, false
	}
	return *e, true
}

// is tells if there is an anime with exactly that name.
func (b *songBook) is(name string) bool {
	_, ok := b.entry(name)
	return ok
}

// once gives the same songAnime for the albums of one anime.
func (b *songBook) once(e catalog.Entry, folder string) *songAnime {
	key := e.Folder() + "|" + e.Title
	if key == "|" {
		key = "?" + strings.ToLower(folder)
	}
	if b.known == nil {
		b.known = make(map[string]*songAnime)
	}
	if b.known[key] == nil {
		b.known[key] = &songAnime{e, append(e.AllTitles(), folder)}
	}
	return b.known[key]
}

// OSTFolders are the folders of a path of the cloud's OSTs, from that of the
// anime on. There are none for the ones that hold many anime.
func OSTFolders(remote string) []string {
	if !IsOST(remote) {
		return nil
	}
	segs := paths.SplitRemote(remote)
	if reOSTFile.MatchString(segs[len(segs)-1]) {
		segs = segs[:len(segs)-1]
	}
	i := paths.InferAnimeRootIndex(segs)
	// "OSTs/Animes/K" is a letter, "OSTs/Animes/K/K" an anime.
	if last := i == len(segs)-1; i < 1 || last && paths.IsBucketFolderName(segs[i]) && len(segs) < 4 {
		return nil
	}
	return segs[i:]
}

// OverOST tells how many of some folders, from the innermost on, are of an
// OST: all that is in the one that aniCLI puts them in, or an album beside the
// episodes, and its parts. The next one is the anime's, or its season's. isAnime
// tells the names of these, as "White Album" is no album.
func OverOST(folders []string, isAnime func(string) bool) (n int) {
	if i := slices.IndexFunc(folders, func(f string) bool { return strings.EqualFold(f, "OST") }); i >= 0 {
		return i + 1
	}
	if len(folders) > 1 && reShelf.MatchString(folders[1]) && !isAnime(folders[0]) { // "Singles/Blue Sky"
		n = 2
	}
	for n < len(folders) && isMusicFolder(folders[n]) && (reShelf.MatchString(folders[n]) || !isAnime(folders[n])) {
		n++
	}
	return n
}

// OSTAnime finds which anime an OST is of, among those that named knows, by the
// last of its folders that is called like one: "Show (+ Another)/Another". at is
// that folder, or -1. There is an anime called "Singles", which is seldom meant.
func OSTAnime(folders []string, named func(string) (catalog.Entry, bool)) (e catalog.Entry, at int) {
	for i, f := range slices.Backward(folders) {
		if e, ok := named(f); ok && !reShelf.MatchString(f) {
			return e, i
		}
	}
	return catalog.Entry{}, -1
}

// isMusicFolder tells if a folder is of an album, or a part of one, or where
// they are kept.
func isMusicFolder(name string) bool {
	return reMusic.MatchString(strings.ReplaceAll(name, "_", " ")) || rePart.MatchString(name) || reScan.MatchString(name)
}

// AlbumSeason is the season of an anime that an album is of, when it isn't the
// one that the catalog has: the last folder over it that is one, or else what
// the names of these, and its own, say.
func AlbumSeason(e catalog.Entry, folders []string, names ...string) string {
	for _, f := range slices.Backward(folders) {
		if !isMusicFolder(f) && seasons.Asks(e, f) {
			return f
		}
	}
	for _, f := range slices.Concat(folders, names) {
		if m := reSeason.FindStringSubmatch(strings.ReplaceAll(f, "_", " ")); m != nil {
			if n := cmp.Or(m[1:]...); n > "1" {
				return "Season " + n
			}
		}
	}
	return ""
}

// place finds the anime of d, and its season.
func (b *songBook) place(d *songDir) {
	var above []string // the folders over the album's where it goes
	if over := path.Dir(d.root); over != "." {
		above = slices.DeleteFunc(paths.SplitRemote(over), reShelf.MatchString)
	}
	known := func(folders []string) bool {
		if len(folders) == 0 {
			return false
		}
		_, ok := b.entry(folders[0])
		return ok
	}
	folders := above                                             // from that of the anime
	if remote := d.songs[0].remote; isUnderOSTRootPath(remote) { // which says it better
		parts := strings.Count(strings.TrimPrefix(d.dir, d.root), "/")
		over := paths.SplitRemote(path.Dir(remote))
		folders = OSTFolders(strings.Join(over[:max(0, len(over)-parts-1)], "/"))
	} else if i := paths.InferAnimeRootIndex(above); i > 0 && !known(above) {
		folders = above[i:]
	}
	if len(folders) == 0 || paths.IsBucketFolderName(folders[0]) && !known(folders) { // "Letra R", "Season 1"
		folders = []string{path.Base(d.root)}
	}
	if e, i := OSTAnime(folders, b.entry); i > 0 {
		d.of = b.once(e, folders[i])
	} else {
		d.of = b.anime(folders[0], d.dir)
	}
	d.season = AlbumSeason(d.of.entry, slices.Concat(above, folders), path.Base(d.root), d.tags.Album)
}

const stopgapText = "aniCLI: anime's cover"

// stopgap is the comment that a JPEG has inside when it is an anime's cover that
// an album got for want of its own.
var stopgap = append([]byte{0xff, 0xfe, 0, byte(len(stopgapText) + 2)}, stopgapText...)

// commentAt is where a JPEG has its comment, or would have it: after what it
// has to begin with. It is -1 for anything else.
func commentAt(data []byte) int {
	if !bytes.HasPrefix(data, []byte("\xff\xd8\xff")) {
		return -1
	}
	at := 2
	for at+4 <= len(data) && data[at] == 0xff && data[at+1]&0xf0 == 0xe0 {
		at += 2 + int(binary.BigEndian.Uint16(data[at+2:]))
	}
	if at > len(data) {
		return -1
	}
	return at
}

func asStopgap(cover []byte) []byte {
	if at := commentAt(cover); at > 0 {
		return slices.Concat(cover[:at], stopgap, cover[at:])
	}
	return cover
}

func isStopgap(head []byte) bool {
	at := commentAt(head)
	return at > 0 && bytes.HasPrefix(head[at:], stopgap)
}

// ostCovers are the covers for the folders of songs among files that have no
// picture. left are how many of them go without one, as it wasn't found, or
// not in time.
func ostCovers(ctx context.Context, files []musicFile, at []animeAt, opts PlanExtrasOptions) (out []paths.PlannedItem, left int) {
	stopgaps, searched := make(map[string]bool), false // by folder; and if there is nowhere else to look
	if opts.onlyCovers {
		files = slices.DeleteFunc(slices.Clone(files), func(f musicFile) bool {
			if !isPicture(f.rel) || f.local == "" || !isStopgap(f.read(ctx, nil, 256<<10)) {
				return false
			}
			stopgaps[path.Dir(f.rel)] = true
			return true
		})
	}
	dirs := songDirs(files)
	if len(dirs) == 0 || ctx.Err() != nil {
		return nil, len(dirs)
	}
	if opts.OnStatus != nil {
		opts.OnStatus(i18n.T("Looking for covers for the OST..."))
	}
	missing := func() []*songDir {
		return slices.DeleteFunc(slices.Clone(dirs), func(d *songDir) bool {
			return d.cover != nil || d.tags.Picture || searched && stopgaps[d.dir]
		})
	}
	each := func(limit time.Duration, do func(context.Context, *songDir)) {
		ctx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		var wg sync.WaitGroup
		sem := make(chan struct{}, 4)
		for _, d := range missing() {
			sem <- struct{}{}
			wg.Go(func() {
				defer func() { <-sem }()
				if ctx.Err() == nil {
					do(ctx, d)
				}
			})
		}
		wg.Wait()
	}

	var fetched sync.Map // the parts of an album have the same one close by
	each(30*time.Second, func(ctx context.Context, d *songDir) {
		for _, f := range d.near {
			if f.size > nearMost {
				continue
			}
			get, _ := fetched.LoadOrStore(f.rel, sync.OnceValue(func() []byte { return f.read(ctx, opts.Client, nearMost) }))
			data := get.(func() []byte)()
			if stopgaps[d.dir] && coverNameOf(data) != "cover.jpg" {
				continue // it would be there besides it
			}
			if isFront(data) {
				d.cover = data
				return
			}
		}
	})
	each(20*time.Second, func(ctx context.Context, d *songDir) { d.readTags(ctx, opts.Client) })

	book := songBook{entries: opts.Catalog, at: at}
	for _, d := range missing() {
		book.place(d)
	}
	sold := storeCovers(ctx, dirs, missing(), opts)
	each(30*time.Second, func(ctx context.Context, d *songDir) {
		if u := sold[d]; u != "" {
			d.cover, _ = catalog.FetchImageURL(ctx, u)
		}
	})
	searched = true
	anime := animeCovers(ctx, missing())
	each(30*time.Second, func(ctx context.Context, d *songDir) {
		if u := strings.TrimSpace(anime[d]); u != "" {
			data, _, _ := catalog.FetchCoverURL(ctx, u, true)
			d.cover = asStopgap(data)
		}
	})

	for _, d := range dirs {
		if len(d.cover) > 0 {
			p := paths.JoinRemote(d.dir, coverNameOf(d.cover))
			out = append(out, paths.PlannedItem{RemotePath: p, RelPath: p, Size: int64(len(d.cover)), IsCover: true, CoverData: d.cover})
		} else if !d.tags.Picture && !stopgaps[d.dir] {
			left++
		}
	}
	return out, left
}

// storeCovers are the addresses of the covers that Apple's store has for some
// of the folders in all. It takes few questions a minute, so that large
// collections aren't asked about whole while a transfer waits. What it said is
// remembered, and the next time goes on from there.
func storeCovers(ctx context.Context, all, some []*songDir, opts PlanExtrasOptions) map[*songDir]string {
	ofAnime, inAll := 45*time.Second, 3*time.Minute
	if opts.onlyCovers {
		ofAnime, inAll = 3*time.Minute, time.Hour
	}
	ctx, cancel := context.WithTimeout(ctx, inAll)
	defer cancel()
	songs := make(map[string]int) // on all the discs of an album
	for _, d := range all {
		if reDisc.MatchString(path.Base(d.dir)) {
			songs[path.Dir(d.dir)] += len(d.songs)
		}
	}
	of := make(map[*songAnime][]*songDir)
	var order []*songAnime
	for _, d := range some {
		if d.of.entry.Name+d.of.entry.Title == "" && !isUnderOSTRootPath(d.songs[0].remote) {
			continue // a folder of this device that may be of anything, and nobody else's business
		}
		if of[d.of] == nil {
			order = append(order, d.of)
		}
		of[d.of] = append(of[d.of], d)
	}
	out := make(map[*songDir]string)
	for n, a := range order {
		if n > 0 && opts.OnStatus != nil {
			opts.OnStatus(i18n.F("Looking for covers for the OST... (%d/%d)", n+1, len(order)))
		}
		asked := make([]albums.Album, len(of[a]))
		for i, d := range of[a] {
			asked[i] = albums.New(path.Base(d.root), d.tags, len(d.songs), songs[path.Dir(d.dir)])
		}
		ctx, cancel := context.WithTimeout(ctx, ofAnime)
		for i, u := range albums.Find(ctx, a.names, asked) {
			out[of[a][i]] = u
		}
		cancel()
	}
	return out
}

// animeCovers are the addresses of the covers of the anime that some folders
// are of, or of its season.
func animeCovers(ctx context.Context, some []*songDir) map[*songDir]string {
	out := make(map[*songDir]string)
	var ask []seasons.Of
	var asked []*songDir
	for _, d := range some {
		if out[d] = d.of.entry.Image; d.season != "" {
			ask, asked = append(ask, seasons.Of{Anime: d.of.entry, Folder: d.season}), append(asked, d)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	found, _ := seasons.LookupAll(ctx, ask, false) // what is known comes along with an error
	for i, d := range asked {
		if found[i].Image != "" {
			out[d] = found[i].Image
		}
	}
	return out
}

// nearMost is the largest picture taken as it is: scans may have tens of MiB.
const nearMost = 6 << 20

// isFront reports whether data is a picture about as wide as it is high: a
// scan of two pages isn't the front.
func isFront(data []byte) bool {
	c, _, err := image.DecodeConfig(bytes.NewReader(data))
	return err == nil && c.Width >= 90 && 3*c.Width <= 4*c.Height && 3*c.Height <= 5*c.Width
}

// coverNameOf is what to save a picture as, by what it is.
func coverNameOf(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte("\x89PNG")):
		return "cover.png"
	case len(data) > 12 && string(data[8:12]) == "WEBP":
		return "cover.webp"
	}
	return "cover.jpg"
}

// attachOSTCovers adds to plan the covers that the OSTs in it, or in the
// folders of within, lack.
func attachOSTCovers(ctx context.Context, plan paths.Plan, at []animeAt, within []string, opts PlanExtrasOptions) paths.Plan {
	if !opts.IncludeCovers {
		return plan
	}
	files := planFiles(plan, opts)
	if within != nil {
		files = slices.DeleteFunc(files, func(f musicFile) bool {
			return !slices.ContainsFunc(within, func(dir string) bool {
				return strings.HasPrefix(strings.ToLower(f.rel), strings.ToLower(dir)+"/")
			})
		})
	}
	if covers, _ := ostCovers(ctx, files, at, opts); len(covers) > 0 {
		plan.Items = append(plan.Items, covers...)
		paths.SortPlanned(plan.Items)
	}
	return plan
}

// songsUnder are the songs and pictures in a folder of this device.
func songsUnder(dir string) (out []musicFile) {
	_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() && (isSong(p) || isPicture(p) || IsVideoFile(p)) {
			out = append(out, musicFile{local: p})
		}
		return nil
	})
	return out
}

// foldersUp are the names of a folder of this device and of those over it.
func foldersUp(dir string) (names []string) {
	for ; filepath.Dir(dir) != dir; dir = filepath.Dir(dir) {
		names = append(names, filepath.Base(dir))
	}
	return names
}

// ofOST tells if what is at p, on this device, is of an OST, and not the
// folder of an anime.
func (b *songBook) ofOST(p string) bool {
	if isSong(p) {
		p = filepath.Dir(p)
	}
	return OverOST(foldersUp(p), b.is) > 0
}

// overAnime is the folder that has that of the anime that songs in dir are of.
// When no folder over them is called like one, their own has to tell.
func (b *songBook) overAnime(dir string) string {
	names := foldersUp(dir)
	n := OverOST(names, b.is)
	is := func(i int, find func(string) (catalog.Entry, bool)) bool {
		if i >= len(names) {
			return false
		}
		_, ok := find(reAlong.ReplaceAllString(names[i], ""))
		return ok
	}
	up := max(0, n-1) // the album's, or what holds it
	for up < len(names)-1 && rePart.MatchString(names[up]) {
		up++
	}
	switch {
	case is(n, b.entry):
		up = n
	case is(n+1, b.entry): // over a season's
		up = n + 1
	case n > 0 && reShelf.MatchString(names[n-1]):
		over := n
		for over < len(names) && paths.IsBucketFolderName(names[over]) {
			over++
		}
		if is(over, b.like) { // where aniCLI puts it, or else it has those of many
			up = over
		}
	}
	for range up + 1 {
		dir = filepath.Dir(dir)
	}
	return dir
}

// saveOSTCovers puts covers next to songs that have none: those of the cloud
// that targets have, where a download would put them, and those on this
// device, in folders that are targets and in the anime's folders in destDir.
// covered tells that there are songs, and that all of them have one now.
func saveOSTCovers(ctx context.Context, targets []string, at []animeAt, destDir string, opts PlanExtrasOptions) (saved int, covered bool, err error) {
	in := make(map[string][]musicFile) // by the folder that they are under
	book := songBook{entries: opts.Catalog}
	over := make(map[string]string)
	look := func(p string) {
		p, aerr := filepath.Abs(p)
		if aerr != nil {
			return
		}
		if isSong(p) {
			p = filepath.Dir(p)
		}
		for rePart.MatchString(filepath.Base(p)) { // its cover may be beside it
			p = filepath.Dir(p)
		}
		for _, f := range songsUnder(p) {
			dir := filepath.Dir(f.local)
			if over[dir] == "" {
				over[dir] = book.overAnime(dir)
			}
			if rel, rerr := filepath.Rel(over[dir], f.local); rerr == nil {
				f.rel = filepath.ToSlash(rel)
				in[over[dir]] = append(in[over[dir]], f)
			}
		}
	}
	dest, err := filepath.Abs(destDir)
	if err != nil {
		return 0, false, err
	}
	var ofCloud []string
	for _, t := range targets {
		pt := paths.ParseTarget(t)
		switch {
		case pt.Kind == paths.TargetLocal:
			look(pt.LocalPath)
		case pt.Kind == paths.TargetAnitsu && pt.DestOverride == "" && isUnderOSTRootPath(pt.AnitsuPath):
			ofCloud = append(ofCloud, pt.AnitsuPath)
		}
	}
	if len(ofCloud) > 0 && opts.Client != nil && !opts.Client.IsPublicOnly() {
		var files []anitsu.RemoteFile
		files, err = opts.Client.ResolveTargets(ctx, ofCloud, nil)
		in[dest] = append(in[dest], planFiles(BuildPlanWithCovers(ctx, files, nil, false, nil), PlanExtrasOptions{})...)
	}
	for _, a := range at {
		if first, _, _ := strings.Cut(a.dir, "/"); first != "" {
			look(paths.LocalPath(dest, first))
		}
	}
	songs, left := false, 0
	for _, dir := range slices.Sorted(maps.Keys(in)) {
		// What is of the cloud may be on this device already, and a target in another.
		files := slices.SortedStableFunc(slices.Values(in[dir]), func(a, b musicFile) int {
			return cmp.Or(strings.Compare(strings.ToLower(a.rel), strings.ToLower(b.rel)), strings.Compare(b.local, a.local))
		})
		files = slices.CompactFunc(files, func(a, b musicFile) bool { return strings.EqualFold(a.rel, b.rel) })
		covers, without := ostCovers(ctx, files, at, opts)
		for _, it := range covers {
			to := paths.LocalPath(dir, it.RelPath)
			if os.MkdirAll(filepath.Dir(to), 0o755) == nil && os.WriteFile(to, it.CoverData, 0o644) == nil {
				saved++
			} else {
				without++
			}
		}
		songs = songs || slices.ContainsFunc(files, func(f musicFile) bool { return isSong(f.rel) })
		left += without
	}
	return saved, songs && left == 0, err
}
