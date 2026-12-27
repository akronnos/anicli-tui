package transfer

import (
	"bytes"
	"context"
	"image"
	"io"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"weak"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
)

// A song that is played over the network has its cover put inside
// (albums.WithCover). It is looked for as it is for an album that is downloaded,
// but in the folder itself first, and while someone waits.

// SongAt is where a song that is played is.
type SongAt struct {
	Dir   string // its folder, as List takes it
	Over  string // the folders over those that List knows, as a path: a container's
	Cloud bool   // Dir is a path of the cloud
	Mixed bool   // what is there may be of anything, not only of anime
	List  func(ctx context.Context, dir string) ([]NearFile, error)
}

// NearFile is a file or a folder around it.
type NearFile struct {
	Name string
	Dir  bool
	Size int64
	Open func(ctx context.Context, most int64) (io.ReadCloser, error) // its first bytes: most, or more
}

// folder is the path of a folder with all that is over it, "." if that is
// nothing: then its name tells nothing either.
func (at SongAt) folder(dir string) string {
	return path.Clean(strings.Trim(path.Join(at.Over, dir), "/"))
}

// look lists a folder: its songs and pictures, whether it has videos, and the
// folders in it.
func (at SongAt) look(ctx context.Context, dir string) (songs, pictures []musicFile, videos bool, folders []string, err error) {
	found, err := at.List(ctx, dir)
	for _, f := range found {
		m := musicFile{rel: at.folder(dir) + "/" + f.Name, size: f.Size, open: f.Open}
		if at.Cloud {
			m.remote = strings.TrimRight(dir, "/") + "/" + f.Name
		}
		switch {
		case f.Dir:
			folders = append(folders, f.Name)
		case isSong(f.Name):
			songs = append(songs, m)
		case isPicture(f.Name):
			pictures = append(pictures, m)
		case IsVideoFile(f.Name):
			videos = true
		}
	}
	slices.SortFunc(pictures, func(a, b musicFile) int { return paths.NaturalCompare(a.rel, b.rel) })
	return songs, pictures, videos, folders, err
}

// firstFront is the first of some pictures that can be a front, and other the
// first of another shape. missed tells if one couldn't be read, or not to its end.
func firstFront(ctx context.Context, pictures []musicFile, most int64) (pic, other []byte, missed bool) {
	for _, f := range pictures {
		if f.size > most {
			continue
		}
		data := f.read(ctx, nil, most)
		if len(data) == 0 || int64(len(data)) < f.size {
			missed = true
		} else if isFront(data) {
			return data, nil, false
		} else if c, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil && other == nil && min(c.Width, c.Height) >= 90 {
			other = data
		}
	}
	return nil, other, missed
}

// around is what a look into the folder of an album, and close by, tells.
type around struct {
	pic    []byte   // its own cover
	missed bool     // there may be one all the same: something couldn't be read
	songs  *songDir // nil if there are none, or only the sound of videos
	discs  []string // beside this one, when it is one
	first  string   // of its parts, if all songs are in these
	said   []byte   // a picture that says it is its cover, and hasn't the shape of one
}

// IsAlbumPart tells if a folder is a part of an album by its name: a disc, a
// format.
func IsAlbumPart(name string) bool { return rePart.MatchString(name) }

var errMissed = i18n.Error("couldn't read the album's pictures")

// OwnCover is the cover that came with an album: a picture in its folder, or
// close by, or that of its first disc if its songs are in these. It is nil if
// there is none. One in its folder that says it is the cover may have any shape:
// a photo of the box, say. A player gets the store's instead of these.
func OwnCover(ctx context.Context, at SongAt) ([]byte, error) {
	a, err := at.around(ctx)
	if a.pic == nil && a.said != nil {
		return a.said, nil
	}
	if err == nil && a.pic == nil && !a.missed && a.first != "" {
		at.Dir = path.Join(at.Dir, a.first)
		a, err = at.around(ctx)
	}
	if err == nil && a.pic == nil {
		if err = ctx.Err(); err == nil && a.missed {
			err = errMissed
		}
	}
	return a.pic, err
}

// SongCovers finds the covers of songs that are played.
type SongCovers struct {
	mu   sync.Mutex
	book weak.Pointer[songBook] // has all the catalog, so it goes once it isn't used
}

// Find looks for the cover of a song that has none inside, and tells got what it
// finds: that of its anime, perhaps, before that of its album. sure is false if
// there may be a better one later.
func (c *SongCovers) Find(ctx context.Context, at SongAt, got func(cover []byte)) (sure bool, err error) {
	a, err := at.around(ctx)
	switch {
	case err != nil:
		return false, err
	case a.pic != nil:
		got(a.pic)
		return true, nil
	case a.songs == nil:
		return !a.missed, ctx.Err()
	}
	return c.ofAlbum(ctx, at, a.songs, a.discs, got)
}

func (at SongAt) around(ctx context.Context) (a around, err error) {
	songs, pictures, videos, folders, err := at.look(ctx, at.Dir)
	if err != nil {
		return a, err
	}
	names := strings.Split(at.folder(at.Dir), "/")
	if videos && !slices.ContainsFunc(names, isMusicFolder) {
		return a, nil
	}
	if len(songs) == 0 {
		slices.SortFunc(folders, paths.NaturalCompare)
		if i := slices.IndexFunc(folders, IsAlbumPart); i >= 0 {
			a.first = folders[i]
		}
	}
	// Players show any picture that is beside a song, so whoever put it there
	// means it. Many are the pages of a booklet: only the first ones are tried.
	said, others := []musicFile{}, []musicFile{}
	for _, f := range pictures {
		switch name := path.Base(f.rel); {
		case reNotFront.MatchString(name):
		case reFront.MatchString(name):
			said = append(said, f)
		default:
			others = append(others, f)
		}
	}
	if a.pic, a.said, a.missed = firstFront(ctx, said[:min(3, len(said))], 16<<20); a.pic != nil {
		return a, nil
	}
	pic, _, missed := firstFront(ctx, others[:min(2, len(others))], 16<<20)
	if a.pic, a.missed = pic, pic == nil && (a.missed || missed); pic != nil {
		return a, nil
	}

	var near []musicFile
	scans := func(dir string, folders []string) {
		for _, f := range folders {
			if reScan.MatchString(f) {
				_, pictures, _, _, err := at.look(ctx, path.Join(dir, f))
				near, a.missed = append(near, pictures...), a.missed || err != nil
			}
		}
	}
	scans(at.Dir, folders)
	for dir := at.Dir; rePart.MatchString(path.Base(dir)); {
		disc := reDisc.MatchString(path.Base(dir))
		if dir = path.Dir(dir); dir == "." || dir == "/" {
			break
		}
		_, pictures, _, folders, err := at.look(ctx, dir)
		if err != nil {
			a.missed = true
			break
		}
		near = append(near, pictures...)
		scans(dir, folders)
		for _, f := range folders {
			if disc && len(a.discs) < 12 && reDisc.MatchString(f) && f != path.Base(at.Dir) {
				a.discs = append(a.discs, path.Join(dir, f))
			}
		}
	}
	if dirs := songDirs(slices.Concat(songs, near)); len(dirs) > 0 {
		a.songs = dirs[0]
		pic, _, missed := firstFront(ctx, a.songs.near, nearMost)
		a.pic, a.missed = pic, a.missed || missed
	}
	return a, nil
}

// ofAlbum looks for the cover that Apple's store has, and for the anime's in
// the meantime: the store may have many questions to answer first.
func (c *SongCovers) ofAlbum(ctx context.Context, at SongAt, d *songDir, discs []string, got func([]byte)) (sure bool, err error) {
	d.readTags(ctx, nil)
	if err := ctx.Err(); err != nil {
		return false, err
	}
	c.place(at, d)
	all := []*songDir{d}
	for _, dir := range discs {
		if songs, _, _, _, err := at.look(ctx, dir); err == nil {
			all = append(all, &songDir{dir: path.Join(path.Dir(d.dir), path.Base(dir)), songs: songs})
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	wg.Go(func() {
		u := strings.TrimSpace(animeCovers(ctx, []*songDir{d})[d])
		if u == "" {
			return
		}
		data, _, _ := catalog.FetchCoverURL(ctx, u, true)
		mu.Lock()
		defer mu.Unlock()
		if len(data) > 0 && !sure {
			got(data)
		}
	})
	if u := storeCovers(ctx, all, []*songDir{d}, PlanExtrasOptions{})[d]; u != "" {
		if data, err := catalog.FetchImageURL(ctx, u); err == nil {
			mu.Lock()
			sure = true
			got(data)
			mu.Unlock()
			cancel()
		}
	}
	wg.Wait()
	return sure, nil
}

// place finds the anime of d, whose folder has all that is over it before.
func (c *SongCovers) place(at SongAt, d *songDir) {
	c.mu.Lock()
	defer c.mu.Unlock()
	book := c.book.Value()
	if book == nil {
		entries, _ := catalog.LoadCache(0)
		book = &songBook{entries: entries}
		c.book = weak.Make(book)
	}
	// Where there may be anything, only what is called like an anime is taken for
	// one, unless aniCLI's folder for its songs is there.
	names := strings.Split(d.dir, "/")
	book.strict = at.Mixed && !slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, "OST") })
	over := ""
	if folders := OSTFolders(at.Dir); at.Cloud && len(folders) > 0 {
		over = "/" + strings.Join(names[:len(names)-len(folders)], "/")
	} else {
		over = filepath.ToSlash(book.overAnime(filepath.FromSlash("/" + d.dir)))
	}
	cut := func(p string) string {
		return strings.TrimPrefix(strings.TrimPrefix("/"+p, strings.TrimRight(over, "/")), "/")
	}
	d.dir, d.root = cut(d.dir), cut(d.root)
	if book.place(d); at.Mixed || d.of.entry.Name+d.of.entry.Title != "" {
		return
	}
	// The folders over it may be called like releases: "[Group] Show [BD]/CDs".
	slices.Reverse(names)
	names = names[OverOST(names, book.is):]
	if i := slices.IndexFunc(names, paths.IsBucketFolderName); i >= 0 {
		names = names[:i] // where the anime are
	}
	for _, name := range names {
		if e, ok := book.like(name); ok {
			slices.Reverse(names)
			d.of, d.season = book.once(e, name), AlbumSeason(e, names, path.Base(d.root), d.tags.Album)
			return
		}
	}
}

// SongCoverTime is how long a search for the cover of a song goes on.
const SongCoverTime = time.Minute
