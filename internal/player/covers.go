package player

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/transfer"
)

// Variables, so that tests don't have to wait.
var (
	// coverWait is how long the first song of an album that is played waits for
	// its cover. If that takes longer, the next ones have it.
	coverWait = 3 * time.Second
	// coverAgain is when a cover is looked for again if there may be a better
	// one, and coverAgainSoon if the search failed.
	coverAgain     = 10 * time.Minute
	coverAgainSoon = 30 * time.Second
)

// coversKept is of how many albums the cover is kept in memory.
const coversKept = 40

// CoverSongs has the songs that are served from now on carry the cover of their
// album inside, if they have none: over the network a player sees nothing of
// their folder. That makes each of those that albums.TakesCover tells longer,
// see Size. Covers are looked for until ctx ends.
func (s *Streams) CoverSongs(ctx context.Context) {
	s.covers = &covers{ctx: ctx, find: new(transfer.SongCovers).Find, known: make(map[string]*cover)}
}

// Size is how long the file called name is as it is served.
func (s *Streams) Size(name string, size int64) int64 {
	if s.covers != nil && albums.TakesCover(name) {
		size += albums.Room
	}
	return size
}

// Ahead looks for the cover of the album that it is of before any of its songs is
// played, so that the first one doesn't wait for it. That is for albums whose
// songs have none inside, going by this one. The search is given up if ctx ends
// before it does, unless a song of the album is played by then. To the rest of
// aniCLI it isn't as if someone played: nobody waits for this.
func (s *Streams) Ahead(ctx context.Context, key int, it Item) error {
	if s.covers == nil || it.song == nil || s.covers.has(it) {
		return nil
	}
	src, err := s.openSource(ctx, key, it)
	if err != nil {
		return err
	}
	none := false
	song := albums.WithCover(src, it.Size, func() []byte { none = true; return nil })
	defer song.Close()
	if _, err := song.Read(make([]byte, 1)); err != nil {
		return err
	}
	if none {
		s.covers.ahead(ctx, it)
	}
	return nil
}

// covers are those of the songs that were served, by album.
type covers struct {
	ctx  context.Context
	find func(context.Context, transfer.SongAt, func([]byte)) (sure bool, err error)

	mu    sync.Mutex
	known map[string]*cover
}

type cover struct {
	pic  atomic.Pointer[[]byte]
	done chan struct{} // closed when the search is over
	stop func()        // ends it before

	// Guarded by covers.mu.
	asked time.Time // when a player first asked for it (zero = none did); it doesn't change any more
	used  time.Time
	again time.Time // when to look for it again (zero = never)
}

// due tells if it is to be looked for again.
func (v *cover) due(now time.Time) bool { return !v.again.IsZero() && !now.Before(v.again) }

// of gives the cover for a song that has none, or nil.
func (c *covers) of(ctx context.Context, it Item) []byte {
	if it.song == nil {
		return nil
	}
	v := c.search(it, true)
	enough := time.NewTimer(time.Until(v.asked.Add(coverWait)))
	defer enough.Stop()
	select {
	case <-v.done:
	case <-enough.C:
	case <-ctx.Done():
	}
	if pic := v.pic.Load(); pic != nil {
		return *pic
	}
	return nil
}

// has tells if there is nothing to look for ahead: the cover of a song's album is
// known, or being looked for, or it is too soon to try again.
func (c *covers) has(it Item) bool {
	album := it.album()
	c.mu.Lock()
	defer c.mu.Unlock()
	v := c.known[album]
	return v != nil && (v.pic.Load() != nil || !v.due(time.Now()))
}

// ahead begins the search for the cover of a song that nobody plays yet.
func (c *covers) ahead(ctx context.Context, it Item) {
	v := c.search(it, false)
	context.AfterFunc(ctx, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		select {
		case <-v.done: // it is there for when the song is played
			return
		default:
		}
		if v.asked.IsZero() {
			maps.DeleteFunc(c.known, func(_ string, o *cover) bool { return o == v })
			v.stop()
		}
	})
}

// search is the search for the cover of a song's album, begun if nobody did.
// played says that a player asks for it.
func (c *covers) search(it Item, played bool) *cover {
	album, now := it.album(), time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	old := c.known[album]
	if old != nil && !old.due(now) {
		old.used = now
		if played && old.asked.IsZero() {
			old.asked = now
		}
		return old
	}
	ctx, cancel := context.WithTimeout(c.ctx, transfer.SongCoverTime)
	v := &cover{done: make(chan struct{}), stop: cancel, used: now}
	if played {
		v.asked = now
	}
	if old != nil {
		if pic := old.pic.Load(); pic != nil { // good enough until a better one comes
			v.pic.Store(pic)
			v.asked = now.Add(-coverWait)
		}
	}
	c.known[album] = v
	for len(c.known) > coversKept {
		var last string
		for k, o := range c.known {
			if last == "" || o.used.Before(c.known[last].used) {
				last = k
			}
		}
		delete(c.known, last)
	}
	go func() {
		defer close(v.done)
		defer cancel()
		sure, err := c.find(ctx, *it.song, func(pic []byte) {
			if pic = albums.Fit(pic); pic != nil {
				v.pic.Store(&pic)
			}
		})
		c.mu.Lock()
		defer c.mu.Unlock()
		if err != nil {
			v.again = time.Now().Add(coverAgainSoon)
		} else if !sure {
			v.again = time.Now().Add(coverAgain)
		}
	}()
	return v
}

// album is the same for the songs of a folder, and for no others. On this
// device it is another once something was put there, as a cover may have been.
func (it Item) album() string {
	key := fmt.Sprint(it.Source, " ", strings.TrimSuffix(it.Origin, path.Base(it.Path)))
	if it.Source == SourceLocal {
		if fi, err := os.Stat(it.song.Dir); err == nil {
			key += "\x00" + fi.ModTime().String()
		}
	}
	return key
}

// inAlbum tells an item that is a song where to look for its cover.
func (it *Item) inAlbum(dir, over string, list func(context.Context, string) ([]transfer.NearFile, error)) {
	if albums.TakesCover(it.Name) {
		it.song = &transfer.SongAt{
			Dir:   dir,
			Over:  over,
			Cloud: it.Source == SourceAnitsu,
			Mixed: it.Source == SourceLocal || it.Source == SourceRclone,
			List:  list,
		}
	}
}

// localNear lists a folder of this device.
func localNear(_ context.Context, dir string) (out []transfer.NearFile, err error) {
	entries, err := os.ReadDir(filepath.FromSlash(dir))
	for _, e := range entries {
		p := filepath.Join(filepath.FromSlash(dir), e.Name())
		fi, err := os.Stat(p) // follows links
		if err != nil {
			continue
		}
		out = append(out, transfer.NearFile{Name: e.Name(), Dir: fi.IsDir(), Size: fi.Size(), Open: func(context.Context, int64) (io.ReadCloser, error) {
			return os.Open(p)
		}})
	}
	return out, err
}

// cloudNear lists folders of the clouds.
func cloudNear(client *anitsu.Client) func(context.Context, string) ([]transfer.NearFile, error) {
	return func(ctx context.Context, dir string) (out []transfer.NearFile, err error) {
		l, err := client.List(ctx, dir)
		if err != nil {
			return nil, err
		}
		for _, f := range l.Files {
			p := strings.TrimRight(dir, "/") + "/" + f.Name
			out = append(out, transfer.NearFile{Name: f.Name, Dir: f.IsDirectory, Size: f.Size, Open: func(ctx context.Context, most int64) (io.ReadCloser, error) {
				resp, err := client.OpenDownload(ctx, p, 0, most-1)
				if err != nil {
					return nil, err
				}
				return resp.Body, nil
			}})
		}
		return out, nil
	}
}

// remoteNear lists folders of an rclone remote.
func remoteNear(remote string, opts ResolveOptions) func(context.Context, string) ([]transfer.NearFile, error) {
	return func(ctx context.Context, dir string) (out []transfer.NearFile, err error) {
		if dir == "." {
			dir = ""
		}
		found, err := archive.ListRemote(ctx, archive.ListOptions{RemoteDir: remote + dir, IncludeAll: true, RcloneBin: opts.RcloneBin, RcloneFlags: opts.RcloneFlags})
		if _, err = archive.Partial(err); err != nil {
			return nil, err
		}
		for _, e := range found {
			out = append(out, transfer.NearFile{Name: e.Name, Dir: e.IsDir, Size: e.Size, Open: func(ctx context.Context, most int64) (io.ReadCloser, error) {
				src := &lazySource{target: e.RemotePath, size: min(most, e.Size), opts: opts}
				r, err := src.openAt(ctx, 0)
				if err != nil {
					src.close()
					return nil, err
				}
				return closing{r, src.close}, nil
			}})
		}
		return out, nil
	}
}

// closing also closes what it reads from.
type closing struct {
	io.ReadCloser
	also func()
}

func (c closing) Close() error {
	defer c.also()
	return c.ReadCloser.Close()
}

// inside is a file of a container or of a torrent.
type inside struct {
	path string
	size int64
	open func(ctx context.Context) (io.ReadCloser, error)
}

// nearInside lists the folders that some files are in.
func nearInside(files []inside) func(context.Context, string) ([]transfer.NearFile, error) {
	return func(_ context.Context, dir string) (out []transfer.NearFile, err error) {
		for _, f := range files {
			rest := strings.Trim(f.path, "/")
			if dir != "." {
				in := false
				if rest, in = strings.CutPrefix(rest, dir+"/"); !in {
					continue
				}
			}
			name, _, deeper := strings.Cut(rest, "/")
			if deeper && slices.ContainsFunc(out, func(n transfer.NearFile) bool { return n.Dir && n.Name == name }) {
				continue
			}
			out = append(out, transfer.NearFile{Name: name, Dir: deeper, Size: f.size, Open: func(ctx context.Context, _ int64) (io.ReadCloser, error) {
				return f.open(ctx)
			}})
		}
		return out, nil
	}
}

// overContainer are the folders that what is in a container is in, its own
// included.
func overContainer(target string) string {
	p := archive.PathOnRemote(target)
	return strings.TrimSuffix(strings.TrimSuffix(p, path.Ext(p)), ".tar")
}
