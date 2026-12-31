package player

import (
	"context"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/anacrolix/torrent"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// ResolveOptions configures how targets become playable items.
type ResolveOptions struct {
	Client     *anitsu.Client                   // Anitsu Cloud / World Cloud targets
	Password   string                           // .tar.enc containers
	IndexCache map[string]*archive.ArchiveIndex // cached peek indexes by archive target (read-only)
	// KnownSizes holds sizes the caller already listed (Anitsu/rclone files,
	// archives), keyed by target; media files found here skip their probe.
	KnownSizes      map[string]int64
	RcloneBin       string
	RcloneFlags     []string
	NyaaBaseURL     string
	TempDir         string // parent for the torrent stage dir
	FallbackTempDir string
	Tracker         *transfer.Tracker // receives torrent metadata stage messages
	OnStatus        func(string)
	// OnIndex reports archive indexes peeked (or re-peeked) while resolving,
	// so callers can refresh their cache.
	OnIndex func(archiveTarget string, idx *archive.ArchiveIndex)

	// Pick selects which of a source's files (by name or path) become items,
	// as indexes. Nil picks what a player plays: the videos, or the audio
	// tracks where there are none.
	Pick func(names []string) []int
	// OpenAnitsu, when set, replaces how Anitsu/World Cloud files are read.
	OpenAnitsu func(remotePath string, size int64) func(ctx context.Context, off int64) (io.ReadCloser, error)

	TorrentPeers      []torrent.PeerInfo // direct peers (tests)
	DisableTorrentNet bool               // no DHT/trackers (tests)
	HeadersOnly       bool               // the files are only looked at: torrents fetch just what is read
	Browsed           bool               // apps browse the files, and play some of them: see nyaa.PlaybackOptions
	Whole             func() bool        // whether torrents fetch the rest of what is read: see nyaa.PlaybackOptions
	Checked           bool               // torrents give only what was checked: see nyaa.PlaybackOptions
	ListOnly          bool               // only which files there are: torrents aren't joined, and their files can't be read
}

func (o ResolveOptions) status(s string) {
	if o.OnStatus != nil {
		o.OnStatus(s)
	}
}

func (o ResolveOptions) pick(names []string) []int {
	if o.Pick != nil {
		return o.Pick(names)
	}
	return pickMedia(names)
}

// picks reports whether a file named name, on its own, becomes an item.
func (o ResolveOptions) picks(name string) bool { return len(o.pick([]string{name})) > 0 }

type targetKind int

const (
	kindSkip    targetKind = iota
	kindNyaa               // nyaa:<src>[|<file>], tosho:<id>[|<file>], magnets, Nyaa/AnimeTosho URLs
	kindArchive            // encrypted .tar.enc container (whole or remote:<arch>|<entry>)
	kindLocal              // local file or folder
	kindRclone             // plain file or folder on an rclone remote
	kindAnitsu             // Anitsu Cloud / World Cloud path
)

type classified struct {
	kind  targetKind
	src   string // local path, rclone path, archive target or Anitsu path
	inner string // file selector inside an archive or torrent ("" = everything)
	label string
}

// sourcePart drops a " => dest" placement override (irrelevant for playback).
func sourcePart(raw string) string {
	s := strings.TrimSpace(raw)
	for i := len(s) - 4; i >= 0; i-- {
		if (s[i] == ' ' || s[i] == '\t') && s[i+1] == '=' && s[i+2] == '>' && (s[i+3] == ' ' || s[i+3] == '\t') {
			return strings.TrimSpace(s[:i])
		}
	}
	return s
}

func absLocal(p string) string {
	p = paths.ExpandLocalPath(p)
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

func classify(raw string) classified {
	src := sourcePart(raw)
	if src == "" || strings.HasPrefix(src, "#") {
		return classified{kind: kindSkip}
	}
	_, label, _ := paths.FormatTargetDisplay(src)
	pt := paths.ParseTarget(src)
	c := classified{label: label}
	switch pt.Kind {
	case paths.TargetDir:
		c.kind = kindSkip
	case paths.TargetNyaa:
		c.kind, c.src, c.inner = kindNyaa, strings.TrimSpace(pt.NyaaSource), strings.Trim(pt.InnerPath, "/")
	case paths.TargetRemotePartial:
		c.kind, c.src, c.inner = kindArchive, pt.RemoteArchive, strings.Trim(pt.InnerPath, "/")
	case paths.TargetLocal:
		c.kind, c.src = kindLocal, absLocal(pt.LocalPath)
	default:
		switch {
		case paths.IsWorldsubTarget(src):
			c.kind, c.src = kindAnitsu, pt.AnitsuPath
		case isExistingLocal(src):
			c.kind, c.src = kindLocal, absLocal(src)
		case archive.IsRcloneRemotePath(src):
			c.kind, c.src = kindRclone, src
		default:
			c.kind, c.src = kindAnitsu, pt.AnitsuPath
		}
	}
	if (c.kind == kindLocal || c.kind == kindRclone) && archive.IsArchiveName(c.src) {
		c.kind = kindArchive
	}
	return c
}

// Needs is what resolving a set of targets requires.
type Needs struct {
	Anitsu   []string // Anitsu/World Cloud paths (need an Anitsu client)
	Password bool     // some target is (inside) an encrypted .tar.enc container
	Torrent  bool     // some target is a Nyaa torrent
}

// NeedsFor reports, without any I/O beyond local stats, what Resolve will
// need for targets, so callers ask for a login or password only when needed.
func NeedsFor(targets []string) Needs {
	var n Needs
	for _, t := range targets {
		switch c := classify(t); c.kind {
		case kindAnitsu:
			n.Anitsu = append(n.Anitsu, c.src)
		case kindArchive:
			n.Password = true
		case kindNyaa:
			n.Torrent = true
		}
	}
	return n
}

// SharedSource returns the same key for targets inside one torrent or one
// .tar.enc container, which Resolve opens once when it gets them together. It
// is "" for targets that stand alone.
func SharedSource(target string) string {
	switch c := classify(target); c.kind {
	case kindNyaa:
		return "torrent\x00" + c.src
	case kindArchive:
		return "archive\x00" + c.src
	}
	return ""
}

// Selects reports whether target asks for it, an item Resolve returned for
// several targets with the same SharedSource.
func Selects(target string, it Item) bool {
	c := classify(target)
	if c.inner == "" {
		return true
	}
	switch c.kind {
	case kindNyaa:
		meta := nyaa.TorrentMeta{Files: []nyaa.FileEntry{{Path: it.Path, DisplayPath: it.Rel}}}
		return len(nyaa.SelectMetaFiles(meta, []string{c.inner})) > 0
	case kindArchive:
		return len(archive.FilterEntries([]crypto.TarEntryMeta{{Path: it.Path, Was: it.Was}}, []string{c.inner})) > 0
	}
	return true
}

// Resolve turns targets (Anitsu/World Cloud paths, local:/plain local paths,
// rclone paths, remote:<arch>|<entry>, nyaa:<src>|<file>) into a Library of
// playable items, in target order. Folders expand to their videos (natural
// order) or, when they hold no video, to their audio tracks.
//
// ctx must outlive the returned Library: torrent sessions and rclone serve
// processes opened here stay alive until Library.Close.
func Resolve(ctx context.Context, targets []string, opts ResolveOptions) (*Library, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(opts.KnownSizes) > 0 {
		known := make(map[string]int64, len(opts.KnownSizes)*2)
		for k, v := range opts.KnownSizes {
			known[k] = v
			if c := classify(k); c.src != "" {
				known[c.src] = v
			}
		}
		opts.KnownSizes = known
	}
	lib := &Library{}
	seen := make(map[string]bool)
	add := func(items []Item) {
		for _, it := range items {
			if seen[it.Origin] {
				continue
			}
			seen[it.Origin] = true
			lib.Items = append(lib.Items, it)
		}
	}
	var firstErr error
	fail := func(label string, err error) {
		if firstErr == nil {
			firstErr = err
		}
		lib.Warnings = append(lib.Warnings, label+": "+err.Error())
	}

	nyaaDone := false
	archDone := make(map[string]bool)
	for _, raw := range targets {
		if err := ctx.Err(); err != nil {
			lib.Close()
			return nil, err
		}
		c := classify(raw)
		var (
			items []Item
			err   error
		)
		switch c.kind {
		case kindSkip:
			continue
		case kindNyaa:
			if nyaaDone {
				continue
			}
			nyaaDone = true
			items, err = resolveNyaa(ctx, lib, targets, opts)
		case kindArchive:
			if archDone[c.src] {
				continue
			}
			archDone[c.src] = true
			items, err = resolveArchive(ctx, lib, c.src, archiveSelectors(targets, c.src), opts)
		case kindLocal:
			items, err = resolveLocal(ctx, c.src, opts)
		case kindRclone:
			items, err = resolveRclone(ctx, lib, c.src, opts)
		default:
			items, err = resolveAnitsu(ctx, c.src, opts)
		}
		if err != nil {
			if ctx.Err() != nil {
				lib.Close()
				return nil, ctx.Err()
			}
			fail(c.label, err)
			continue
		}
		if len(items) == 0 {
			fail(c.label, i18n.Error("no video or audio found"))
			continue
		}
		add(items)
	}
	if len(lib.Items) == 0 {
		lib.Close()
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, i18n.Error("no video or audio found in the selected targets")
	}
	return lib, nil
}

func isExistingLocal(raw string) bool {
	p := paths.ExpandLocalPath(raw)
	if !filepath.IsAbs(p) && !strings.HasPrefix(p, ".") {
		return false // bare names are Anitsu paths ("Animes/…")
	}
	_, err := os.Stat(p)
	return err == nil
}

// archiveSelectors collects every entry selector requested for arch; nil
// means the whole container.
func archiveSelectors(targets []string, arch string) []string {
	var sels []string
	for _, t := range targets {
		c := classify(t)
		if c.kind != kindArchive || c.src != arch {
			continue
		}
		if c.inner == "" {
			return nil
		}
		sels = append(sels, c.inner)
	}
	return sels
}

// ordered returns the indexes of the picked names sorted naturally by name.
func (o ResolveOptions) ordered(names []string) []int {
	idx := o.pick(names)
	sort.SliceStable(idx, func(a, b int) bool {
		return paths.NaturalCompare(names[idx[a]], names[idx[b]]) < 0
	})
	return idx
}

func resolveAnitsu(ctx context.Context, target string, opts ResolveOptions) ([]Item, error) {
	if opts.Client == nil {
		return nil, i18n.Error("not signed in to Anitsu (run `anicli login`, or use the World Cloud mode)")
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return nil, i18n.Error("empty path")
	}
	var files []anitsu.RemoteFile
	if size := opts.KnownSizes[target]; size > 0 && opts.picks(target) {
		files = []anitsu.RemoteFile{{RemotePath: target, Size: size}} // already listed: no probe
	} else {
		opts.status(i18n.F("Mapping %s...", lastSegment(target)))
		var err error
		if files, err = opts.Client.ResolveTargets(ctx, []string{target}, nil); err != nil {
			return nil, err
		}
	}
	names := make([]string, len(files))
	for i, f := range files {
		names[i] = f.RemotePath
	}
	idx := opts.ordered(names)
	picked := make([]string, len(idx))
	for i, j := range idx {
		picked[i] = names[j]
	}
	titles := relTitles(picked)
	open := opts.OpenAnitsu
	if open == nil {
		open = func(remotePath string, _ int64) func(context.Context, int64) (io.ReadCloser, error) {
			return anitsuOpener(opts.Client, remotePath)
		}
	}
	near := cloudNear(opts.Client)
	items := make([]Item, 0, len(idx))
	for i, j := range idx {
		rf := files[j]
		badge := "[Anitsu]"
		if paths.IsWorldsubTarget(rf.RemotePath) || opts.Client.IsPublicOnly() {
			badge = "[World]"
		}
		it := CloudFile(rf.RemotePath, rf.Size)
		it.Title, it.Badge, it.Rel = titles[i], badge, relTo(target, rf.RemotePath)
		it.OpenAt = open(rf.RemotePath, rf.Size)
		it.inAlbum(path.Dir(it.Path), "", near)
		items = append(items, it)
	}
	return items, nil
}

// anitsuOpener streams remotePath from byte off with one open-ended Range
// request (cookie and session refresh stay inside the process), over the
// player's HTTP/2 connection so seeks and track switches resume fast.
func anitsuOpener(c *anitsu.Client, remotePath string) func(context.Context, int64) (io.ReadCloser, error) {
	return func(ctx context.Context, off int64) (io.ReadCloser, error) {
		return c.OpenPlaybackFrom(ctx, remotePath, off)
	}
}

func resolveLocal(ctx context.Context, p string, opts ResolveOptions) ([]Item, error) {
	st, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		if !opts.picks(p) {
			return nil, i18n.Errorf("%s isn't a video or audio file", filepath.Base(p))
		}
		return []Item{localItem(p, filepath.Base(p), st.Size(), filepath.Base(p))}, nil
	}
	opts.status(i18n.F("Mapping %s...", filepath.Base(p)))
	var (
		files []string
		sizes = make(map[string]int64)
	)
	werr := filepath.WalkDir(p, func(cur string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if cur != p && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if opts.Pick == nil && !IsMedia(d.Name()) {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil || !info.Mode().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(p, cur)
		rel = filepath.ToSlash(rel)
		files = append(files, rel)
		sizes[rel] = info.Size()
		return nil
	})
	if werr != nil {
		return nil, werr
	}
	idx := opts.ordered(files)
	picked := make([]string, len(idx))
	for i, j := range idx {
		picked[i] = files[j]
	}
	titles := relTitles(picked) // same compact titles as the other sources
	items := make([]Item, 0, len(idx))
	for i, rel := range picked {
		items = append(items, localItem(filepath.Join(p, filepath.FromSlash(rel)), rel, sizes[rel], titles[i]))
	}
	return items, nil
}

func localItem(p, rel string, size int64, title string) Item {
	it := LocalFile(p, size)
	it.Title, it.Badge, it.Rel = title, "[Local]", rel
	it.OpenSeeker = func(context.Context) (io.ReadSeekCloser, error) {
		return os.Open(p)
	}
	it.inAlbum(path.Dir(it.Path), "", localNear)
	return it
}

func resolveArchive(ctx context.Context, lib *Library, arch string, selectors []string, opts ResolveOptions) ([]Item, error) {
	if opts.Password == "" {
		return nil, i18n.Error("the .tar.enc container's password is needed (ANICLI_PASSWORD, default_password or --ask-password)")
	}
	archName := lastSegment(arch)
	opts.status(i18n.F("Opening container %s...", archName))
	var cached *archive.ArchiveIndex
	if opts.IndexCache != nil {
		cached = opts.IndexCache[arch]
	}
	pb, err := archive.OpenPlayback(ctx, arch, archive.PlaybackOptions{
		Password:    opts.Password,
		Index:       cached,
		KnownSize:   opts.KnownSizes[arch],
		RcloneBin:   opts.RcloneBin,
		RcloneFlags: opts.RcloneFlags,
	})
	if err != nil {
		return nil, err
	}
	lib.AddCloser(func() { _ = pb.Close() })
	lib.Warnings = append(lib.Warnings, pb.Index.Warnings...) // parts left out
	if opts.OnIndex != nil && pb.Index != cached {
		opts.OnIndex(arch, pb.Index)
	}
	entries := pb.Entries(selectors...)
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Path
	}
	idx := opts.ordered(names)
	picked := make([]string, len(idx))
	for i, j := range idx {
		picked[i] = names[j]
	}
	titles := relTitles(picked)
	var all []inside
	for _, e := range pb.Entries() {
		all = append(all, inside{e.Path, e.Size, func(ctx context.Context) (io.ReadCloser, error) { return pb.OpenEntryAt(ctx, e, 0) }})
	}
	near, over := nearInside(all), overContainer(pb.Index.Target)
	items := make([]Item, 0, len(idx))
	for i, j := range idx {
		e := entries[j]
		it := ContainerFile(pb.Index.Target, e.Path, e.Size) // where it is now
		it.Title, it.Badge, it.Rel, it.Was = titles[i], "[Rem]", e.Path, e.Was
		it.OpenAt = func(ctx context.Context, off int64) (io.ReadCloser, error) {
			return pb.OpenEntryAt(ctx, e, off)
		}
		it.inAlbum(path.Dir(strings.Trim(it.Path, "/")), over, near)
		items = append(items, it)
	}
	return items, nil
}

func resolveRclone(ctx context.Context, lib *Library, target string, opts ResolveOptions) ([]Item, error) {
	var st archive.RemoteEntry
	if size := opts.KnownSizes[target]; size > 0 && opts.picks(target) {
		st = archive.RemoteEntry{Name: lastSegment(target), RemotePath: target, Size: size} // already listed
	} else {
		opts.status(i18n.F("Asking for %s...", lastSegment(target)))
		var err error
		if st, err = archive.StatRemotePath(ctx, opts.RcloneBin, opts.RcloneFlags, target); err != nil {
			return nil, err
		}
	}
	entries := []archive.RemoteEntry{st}
	if st.IsDir {
		listed, lerr := archive.ListRemote(ctx, archive.ListOptions{
			RemoteDir:   target,
			Recursive:   true,
			IncludeAll:  true,
			RcloneBin:   opts.RcloneBin,
			RcloneFlags: opts.RcloneFlags,
		})
		warning, lerr := archive.Partial(lerr)
		if lerr != nil {
			return nil, lerr
		}
		if warning != "" {
			opts.status("⚠ " + warning)
		}
		entries = entries[:0]
		for _, e := range listed {
			if !e.IsDir {
				entries = append(entries, e)
			}
		}
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.RemotePath
		if st.IsDir { // as if all were on the same remote, so they sort together
			names[i] = transfer.JoinRclonePath(target, e.RelPath)
		}
	}
	idx := opts.ordered(names)
	picked := make([]string, len(idx))
	for i, j := range idx {
		picked[i] = names[j]
	}
	titles := relTitles(picked)
	items := make([]Item, 0, len(idx))
	for i, j := range idx {
		e := entries[j]
		rel := lastSegment(e.RemotePath)
		if st.IsDir { // on other remotes, the path doesn't start with target
			rel = e.RelPath
		}
		ls := &lazySource{target: e.RemotePath, size: e.Size, opts: opts}
		lib.AddCloser(ls.close)
		it := RemoteFile(e.RemotePath, e.Size)
		it.Name = nonEmpty(e.Name, it.Name)
		it.Title, it.Badge, it.Rel = titles[i], "[rclone]", rel
		it.OpenAt = ls.openAt
		p := archive.PathOnRemote(e.RemotePath)
		it.inAlbum(path.Dir(p), "", remoteNear(strings.TrimSuffix(e.RemotePath, p), opts))
		items = append(items, it)
	}
	return items, nil
}

// lazySource opens an rclone stream source on the first request and keeps
// it (and the rclone that serves it) for later seeks. A failed open
// is retried on the next request.
type lazySource struct {
	target string
	size   int64
	opts   ResolveOptions

	mu     sync.Mutex
	src    *archive.RemoteSource
	closed bool
}

func (l *lazySource) get(ctx context.Context) (*archive.RemoteSource, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, i18n.Error("session closed")
	}
	if l.src != nil {
		return l.src, nil
	}
	src, err := archive.OpenRemoteStreamSource(ctx, l.target, l.opts.RcloneBin, l.opts.RcloneFlags, l.size)
	if err != nil {
		return nil, err
	}
	l.src = src
	return src, nil
}

func (l *lazySource) openAt(ctx context.Context, off int64) (io.ReadCloser, error) {
	if off >= l.size {
		return io.NopCloser(strings.NewReader("")), nil
	}
	src, err := l.get(ctx)
	if err != nil {
		return nil, err
	}
	return src.OpenRangeStream(ctx, off, l.size-off, nil)
}

func (l *lazySource) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	if l.src != nil {
		_ = l.src.Close()
		l.src = nil
	}
}

func resolveNyaa(ctx context.Context, lib *Library, targets []string, opts ResolveOptions) ([]Item, error) {
	var parsed []paths.ParsedTarget
	for _, t := range targets {
		if pt := paths.ParseTarget(t); pt.Kind == paths.TargetNyaa && pt.NyaaSource != "" {
			parsed = append(parsed, pt)
		}
	}
	groups := nyaa.GroupTargets(parsed)
	if opts.ListOnly {
		return listNyaa(ctx, groups, opts)
	}
	play := (opts.Pick == nil || opts.Browsed) && !opts.HeadersOnly // merges see for themselves what fits
	opts.status(i18n.F("Connecting to the swarm (%d torrent(s))...", len(groups)))
	pb, err := nyaa.OpenPlayback(ctx, groups, nyaa.PlaybackOptions{
		BaseURL:         opts.NyaaBaseURL,
		TempDir:         opts.TempDir,
		FallbackTempDir: opts.FallbackTempDir,
		ExtraPeers:      opts.TorrentPeers,
		DisableNet:      opts.DisableTorrentNet,
		Tracker:         opts.Tracker,
		HeadersOnly:     opts.HeadersOnly,
		MustFit:         play,
		Browsed:         opts.Browsed,
		Whole:           opts.Whole,
		Checked:         opts.Checked,
	})
	if err != nil {
		return nil, err
	}

	// Keep torrent order; inside each torrent, natural path order.
	var items []Item
	var files []*nyaa.PlaybackFile
	for start := 0; start < len(pb.Files); {
		end := start + 1
		for end < len(pb.Files) && pb.Files[end].Source == pb.Files[start].Source {
			end++
		}
		group := pb.Files[start:end]
		names, all := make([]string, len(group)), make([]inside, len(group))
		for i, f := range group {
			names[i] = f.Path
			all[i] = inside{f.Path, f.Size, f.Look}
		}
		near := nearInside(all)
		idx := opts.ordered(names)
		picked := make([]string, len(idx))
		for i, j := range idx {
			picked[i] = names[j]
		}
		titles := relTitles(picked)
		for i, j := range idx {
			f := group[j]
			files = append(files, f)
			it := TorrentFile(f.Source, f.Title, f.Path, f.Size)
			it.Origin = paths.FormatNyaaTarget(f.Source, f.DisplayPath)
			it.Title, it.Badge, it.Rel, it.Hash = titles[i], paths.TorrentSourceBadge(f.Source), f.DisplayPath, f.Hash
			it.Discard, it.OnDisk, it.OpenSeeker, it.look = f.Discard, f.BytesCompleted, f.Open, f.Look
			it.inAlbum(path.Dir(it.Path), "", near)
			items = append(items, it)
		}
		start = end
	}
	if play {
		warning, err := pb.CheckRoom(files)
		if err != nil {
			pb.Close()
			return nil, err
		}
		if warning != "" {
			lib.Warnings = append(lib.Warnings, warning)
		}
	}
	lib.AddCloser(pb.Close)
	lib.AddStatus(pb.Status)
	lib.AddTrouble(pb.Trouble)
	return items, nil
}

// listNyaa gives the files of torrents, from what describes them.
func listNyaa(ctx context.Context, groups []nyaa.GroupedTarget, opts ResolveOptions) ([]Item, error) {
	var items []Item
	for _, g := range groups {
		meta, err := nyaa.FetchTorrentMeta(ctx, g.Source, nyaa.MetaOptions{BaseURL: opts.NyaaBaseURL})
		if err != nil {
			return nil, err
		}
		files := nyaa.SelectMetaFiles(meta, g.SelectPaths)
		names := make([]string, len(files))
		for i, f := range files {
			names[i] = f.Path
		}
		for _, j := range opts.ordered(names) {
			f := files[j]
			it := TorrentFile(g.Source, meta.Title, f.Path, f.Size)
			it.Origin = paths.FormatNyaaTarget(g.Source, f.DisplayPath)
			it.Title, it.Badge, it.Rel, it.Hash = f.DisplayPath, paths.TorrentSourceBadge(g.Source), f.DisplayPath, strings.ToLower(meta.InfoHash)
			items = append(items, it)
		}
	}
	return items, nil
}

// relTo returns p relative to the folder base, or its name when p is not
// inside base (base was the file itself).
func relTo(base, p string) string {
	if rel, ok := strings.CutPrefix(p, strings.TrimRight(base, "/")+"/"); ok && rel != "" {
		return rel
	}
	return lastSegment(p)
}

func lastSegment(p string) string {
	p = strings.TrimRight(strings.ReplaceAll(p, "\\", "/"), "/")
	if p == "" {
		return ""
	}
	return path.Base(p)
}

func nonEmpty(s, fb string) string {
	if strings.TrimSpace(s) == "" {
		return fb
	}
	return s
}
