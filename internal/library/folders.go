package library

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/lists"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
)

// How long a listing is good for: new episodes are rare in the clouds, and
// the backup is where the user's own uploads show up.
const (
	cloudTTL  = 10 * time.Minute
	remoteTTL = time.Minute
	localTTL  = 5 * time.Second
)

// What describes a torrent may be slow to come, or gone. A list is shown
// without the torrents that take longer than torrentWait, which is less than
// apps wait for a list, and one that failed is asked for again later.
var (
	torrentWait  = 8 * time.Second
	torrentRetry = time.Minute
)

const containerExt = ".tar.enc"

// continuing is an anime being watched, for the folder "Continue watching": its
// folder there shows its episodes from where to go on.
type continuing struct {
	Anime string    // its name
	Dir   string    // target of the folder its episodes are in
	From  string    // the file in Dir to start from
	After bool      // start after From instead: it was watched
	At    time.Time // when it was played last
}

// The folder that lists the anime being watched, and how many and how long.
const (
	continueFolder i18n.Text = "Continue watching"
	continueMax              = 40
	continueFor              = 90 * 24 * time.Hour
)

// beingWatched lists what goes in "Continue watching", without what this
// device doesn't have.
func (s *Server) beingWatched() []continuing {
	if s.opts.Watch == nil {
		return nil
	}
	var out []continuing
	for _, c := range s.opts.Watch.Continuing() {
		if len(out) == continueMax || time.Since(c.Last.At) > continueFor {
			break
		}
		if c.Last.Dir == "" || c.Away {
			continue
		}
		out = append(out, continuing{Anime: c.Anime, Dir: c.Last.Dir, From: c.Last.Name(), After: c.Next(), At: c.Last.At})
	}
	return out
}

// ours is a folder that the library itself names. It also opens with the name
// that it has in the other language, as apps keep the address of what was open.
func ours(name i18n.Text, e *entry) child {
	c := child{entry: e, real: i18n.T(name)}
	for _, lang := range i18n.Langs {
		if other := i18n.In(lang, name); other != c.real {
			c.also = other
		}
	}
	return c
}

// root lists what there is to watch from.
func (s *Server) root(context.Context) ([]child, error) {
	from := s.opts.Sources()
	var out []child
	if len(s.beingWatched()) > 0 {
		out = append(out, ours(continueFolder, s.intern("continue", func() *entry { return s.folder(0, s.continuing) })))
	}
	if from.Client != nil {
		if !from.Client.IsPublicOnly() {
			out = append(out, child{entry: s.cloudDir(""), real: "Anitsu"})
		}
		out = append(out, child{entry: s.cloudDir(worldCloud), real: "World Cloud"})
	}
	if from.RemoteDir != "" {
		out = append(out, child{entry: s.remoteDir(from.RemoteDir), real: "Backup"})
	}
	if saved, err := lists.ListSaved(); err == nil && len(saved) > 0 {
		out = append(out, ours("Lists##folder", s.intern("lists", func() *entry { return s.folder(0, s.savedLists) })))
	}
	if from.LocalDir != "" {
		if fi, err := os.Stat(from.LocalDir); err == nil && fi.IsDir() {
			c := ours("Downloads##folder", s.localDir(from.LocalDir))
			c.mod = fi.ModTime()
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *Server) cloudDir(p string) *entry {
	return s.intern("cloud\x00"+p, func() *entry {
		return s.folder(cloudTTL, func(ctx context.Context) ([]child, error) {
			l, err := s.listCloud(ctx, p)
			if err != nil {
				return nil, err
			}
			out := make([]child, 0, len(l.Files))
			for _, f := range l.Files {
				target := strings.TrimPrefix(strings.TrimRight(p, "/")+"/"+f.Name, "/")
				c := child{real: f.Name, mod: parseTime(f.Modified)}
				if f.IsDirectory {
					c.entry = s.cloudDir(target)
				} else {
					c.entry = s.sourceFile(target, f.Size)
				}
				out = append(out, c)
			}
			return out, nil
		})
	})
}

const worldCloud = paths.WorldsubTargetPrefix + "/0:"

func (s *Server) listCloud(ctx context.Context, p string) (*anitsu.DirectoryListing, error) {
	client := s.opts.Sources().Client
	if client == nil {
		return nil, i18n.Error("not signed in to Anitsu")
	}
	if p == worldCloud {
		known, err := catalog.LoadOrFetchWorldsub(ctx, false, nil)
		if err != nil {
			return nil, err
		}
		return catalog.WorldsubListing(known, p), nil
	}
	l, err := client.List(ctx, p)
	if err != nil && ctx.Err() == nil && paths.IsWorldsubTarget(p) {
		if known, ok := catalog.LoadWorldsubCache(0); ok {
			if v := catalog.WorldsubListing(known, p); len(v.Files) > 0 {
				return v, nil
			}
		}
	}
	return l, err
}

func (s *Server) remoteDir(dir string) *entry {
	return s.intern("remote\x00"+dir, func() *entry {
		return s.folder(remoteTTL, func(ctx context.Context) ([]child, error) {
			from := s.opts.Sources()
			found, err := archive.ListRemote(ctx, archive.ListOptions{
				RemoteDir: dir, IncludeAll: true, RcloneBin: from.RcloneBin, RcloneFlags: from.RcloneFlags,
			})
			warning, err := archive.Partial(err)
			if err != nil {
				return nil, err
			}
			if warning != "" {
				_ = s.note(errors.New(warning))
			}
			out := make([]child, 0, len(found))
			for _, e := range found {
				c := child{real: e.Name, mod: e.ModTime}
				switch {
				case e.IsDir:
					c.entry = s.remoteDir(e.RemotePath)
				case e.IsArchive:
					for _, p := range e.Parts {
						if p.ModTime.After(c.mod) {
							c.mod = p.ModTime
						}
					}
					c.name = containerName(e.Name)
					c.entry = s.container(e.RemotePath, e.Size, len(e.Parts), e.TotalSize(), c.mod)
				default:
					c.entry = s.sourceFile(e.RemotePath, e.Size)
				}
				out = append(out, c)
			}
			return out, nil
		})
	})
}

func (s *Server) localDir(dir string) *entry {
	return s.intern("local\x00"+dir, func() *entry {
		return s.folder(localTTL, func(context.Context) ([]child, error) {
			found, err := os.ReadDir(dir)
			if err != nil {
				return nil, err
			}
			there := make(map[string]fs.FileInfo, len(found))
			for _, d := range found {
				if fi, err := os.Stat(filepath.Join(dir, d.Name())); err == nil { // follows links
					there[d.Name()] = fi
				}
			}
			out := make([]child, 0, len(found))
			for _, d := range found {
				fi := there[d.Name()]
				if fi == nil || !fi.IsDir() && !fi.Mode().IsRegular() {
					continue
				}
				if base, n := paths.SplitContainerPart(d.Name()); n > 1 && there[base] != nil {
					continue // read with the container it belongs to
				}
				out = append(out, s.localChild(filepath.Join(dir, d.Name()), fi))
			}
			return out, nil
		})
	})
}

func (s *Server) localChild(p string, fi fs.FileInfo) child {
	c := child{real: filepath.Base(p), mod: fi.ModTime()}
	switch {
	case fi.IsDir():
		c.entry = s.localDir(p)
	case archive.IsArchiveName(p):
		c.name = containerName(c.real)
		c.entry = s.container(p, fi.Size(), 0, fi.Size(), c.mod)
	default:
		c.entry = s.sourceFile("local:"+p, fi.Size())
	}
	return c
}

// containerName shows a container as the folder it is here.
func containerName(name string) string {
	if n := len(name) - len(containerExt); n > 0 && strings.EqualFold(name[n:], containerExt) {
		return name[:n]
	}
	return name
}

// container is a .tar.enc as a folder. One that was replaced or added to is
// another entry.
func (s *Server) container(target string, size int64, parts int, total int64, mod time.Time) *entry {
	key := fmt.Sprintf("%s\x00%d\x00%d\x00%d", target, parts, total, mod.Unix())
	return s.intern("container\x00"+key, func() *entry {
		src := s.source(target, size)
		inside := s.folder(-1, func(ctx context.Context) ([]child, error) {
			tree, err := src.tree(ctx, mod)
			if err != nil {
				return nil, err
			}
			return tree.kids, nil
		})
		e := s.folder(-1, func(ctx context.Context) ([]child, error) {
			kids, err := inside.children(ctx, false)
			// The anime's folder says again what the container's name does.
			// A lone season stays: another may join it.
			if err == nil && len(kids) == 1 && kids[0].dir {
				return kids[0].children(ctx, false)
			}
			return kids, err
		})
		e.inside = inside
		return e
	})
}

// torrent is a folder that only has what is in the torrent: its file, or the
// folder of its files. Listing it doesn't join the torrent, opening a file
// does.
func (s *Server) torrent(target string) *entry {
	return s.intern("torrent\x00"+target, func() *entry {
		src := s.source(target, 0)
		src.torrent = true
		turns := s.askSite
		if strings.Contains(target, "magnet:") {
			turns = s.askSwarm
		}
		var failed error // of the last listing: there is one at a time
		var at time.Time
		e := s.folder(-1, func(ctx context.Context) ([]child, error) {
			if failed != nil && time.Since(at) < torrentRetry {
				return nil, failed
			}
			select {
			case turns <- struct{}{}:
				defer func() { <-turns }()
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			lib, err := src.resolve(ctx, true)
			if err != nil {
				failed, at = s.note(err), time.Now()
				return nil, err
			}
			defer lib.Close()
			return src.folders(lib.Items, time.Time{}).kids, nil
		})
		e.wait = torrentWait
		return e
	})
}

// continuing lists a folder for each anime being watched. The episodes of a
// torrent are all there are, so one watched to its end isn't gone on with.
func (s *Server) continuing(ctx context.Context) ([]child, error) {
	being := s.beingWatched()
	out := make([]child, len(being))
	var wg sync.WaitGroup
	for i, c := range being {
		key := "continue\x00" + c.Dir + "\x00" + c.From + "\x00" + strconv.FormatBool(c.After)
		out[i] = child{real: c.Anime, mod: c.At, entry: s.intern(key, func() *entry {
			return s.folder(0, func(ctx context.Context) ([]child, error) { return s.goingOn(ctx, c) })
		})}
		if kind, _, _, _ := player.Locate(c.Dir); kind == player.SourceTorrent && c.After {
			wg.Go(func() {
				if next, err := out[i].children(ctx, false); err == nil && len(next) == 0 {
					out[i].entry = nil
				}
			})
		}
	}
	wg.Wait()
	return slices.DeleteFunc(out, func(c child) bool { return c.entry == nil }), nil
}

// goingOn lists the files of c's folder from the one to go on with: what
// apps play next and before is what comes next and before there.
func (s *Server) goingOn(ctx context.Context, c continuing) ([]child, error) {
	dir, err := s.target(ctx, c.Dir)
	if err != nil {
		return nil, err
	}
	if !dir.dir { // a torrent of one file
		if c.After {
			return nil, nil
		}
		return []child{dir}, nil
	}
	kids, err := dir.children(ctx, false)
	if err != nil {
		return nil, err
	}
	// "ep02.pt-BR.ass" goes with "ep02.mkv".
	stem := strings.TrimSuffix(c.From, path.Ext(c.From)) + "."
	var out []child
	for _, k := range kids {
		if k.dir {
			continue
		}
		n := paths.NaturalCompare(k.real, c.From)
		if strings.HasPrefix(k.real, stem) {
			n = 0
		}
		if n > 0 || n == 0 && !c.After {
			out = append(out, k)
		}
	}
	return out, nil
}

func (s *Server) savedLists(context.Context) ([]child, error) {
	saved, err := lists.ListSaved()
	if err != nil {
		return nil, err
	}
	out := make([]child, 0, len(saved))
	for _, l := range saved {
		out = append(out, child{real: l.Name, mod: l.Modified, entry: s.intern("list\x00"+l.Path, func() *entry {
			return s.folder(0, func(ctx context.Context) ([]child, error) {
				targets, err := lists.Load(l.Path)
				if err != nil {
					return nil, err
				}
				return s.targets(ctx, targets), nil
			})
		})})
	}
	return out, nil
}

// targets finds what the lines of a list point to, in their order. What is
// gone is left out. A torrent that takes long is there the next time.
func (s *Server) targets(ctx context.Context, targets []string) []child {
	found := make([]child, len(targets))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i, t := range targets {
		wg.Go(func() {
			// Torrents take turns by themselves, and so don't hold up the rest.
			if kind, _, _, _ := player.Locate(t); kind != player.SourceTorrent {
				slots <- struct{}{}
				defer func() { <-slots }()
			}
			if c, err := s.target(ctx, t); err == nil {
				found[i] = c
			}
		})
	}
	wg.Wait()
	out := found[:0]
	for _, c := range found {
		if c.entry != nil {
			out = append(out, c)
		}
	}
	return out
}

func (s *Server) target(ctx context.Context, target string) (child, error) {
	kind, src, inner, ok := player.Locate(target)
	if !ok {
		return child{}, fs.ErrNotExist
	}
	switch kind {
	case player.SourceAnitsu:
		src = strings.Trim(src, "/")
		if name := path.Base(src); isFileName(name) {
			dir := path.Dir(src)
			if dir == "." {
				dir = ""
			}
			return s.cloudDir(dir).findReal(ctx, name) // its size is there
		} else {
			return child{entry: s.cloudDir(src), real: name}, nil
		}
	case player.SourceLocal, player.SourceRclone, player.SourceArchive:
		var c child
		if fi, err := os.Stat(src); err == nil {
			c = s.localChild(src, fi)
		} else if kind == player.SourceLocal {
			return child{}, err
		} else {
			parent, name := archive.SplitRemoteParent(src)
			if name == "" {
				return child{entry: s.remoteDir(src), real: strings.TrimRight(src, ":/")}, nil
			}
			if c, err = s.remoteDir(parent).findReal(ctx, name); err != nil {
				return child{}, err
			}
		}
		if inner == "" || c.inside == nil {
			return c, nil
		}
		return c.inside.within(ctx, inner)
	case player.SourceTorrent:
		top, err := s.torrent(paths.FormatNyaaTarget(src, "")).children(ctx, false)
		switch {
		case err != nil:
			return child{}, err
		case len(top) != 1:
			return child{}, fs.ErrNotExist
		case inner == "" || !top[0].dir && top[0].real == inner:
			return top[0], nil
		}
		return top[0].within(ctx, inner)
	}
	return child{}, fs.ErrNotExist
}

// within finds what is at the path p inside the folder e.
func (e *entry) within(ctx context.Context, p string) (c child, err error) {
	for _, seg := range strings.Split(strings.Trim(p, "/"), "/") {
		if !e.dir {
			return child{}, fs.ErrNotExist
		}
		if c, err = e.findReal(ctx, seg); err != nil {
			return child{}, err
		}
		e = c.entry
	}
	return c, nil
}

// isFileName tells the files of a list from its folders, whose names may
// have dots too.
func isFileName(name string) bool {
	if player.IsMedia(name) {
		return true
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".ass", ".ssa", ".srt", ".vtt", ".sup", ".idx", ".sub", ".jpg", ".jpeg", ".png", ".webp",
		".zip", ".rar", ".7z", ".cbz", ".cbr", ".pdf", ".epub", ".txt", ".nfo":
		return true
	}
	return false
}

func parseTime(s string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, strings.TrimSpace(s)); err == nil {
			return t
		}
	}
	return time.Time{}
}
