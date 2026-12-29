package archive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// Containers in parts. A file on a remote can't be appended to, so what is
// added to a backup goes in a file of its own next to it, "Show.part2.tar.enc"
// for "Show.tar.enc" (paths.ContainerPartName). Each file is a complete
// container; reading "Show.tar.enc" reads them all as one, where the newest
// copy of a file wins. The parts may be on any remote of the backup (see
// remotes.go), and a second "Show.tar.enc" on another one counts as a part. What
// is moved or deleted in there goes in a part too (changes.go).

// maxPartPeeks bounds the parts whose indexes are read at once.
const maxPartPeeks = 6

// TotalSize is the size of a listed file, with its parts.
func (e RemoteEntry) TotalSize() int64 {
	total := e.Size
	for _, p := range e.Parts {
		total += p.Size
	}
	return total
}

// groupParts moves every part in entries into the Parts of its container. A
// part whose container is not there stays on its own.
func groupParts(entries []RemoteEntry) []RemoteEntry {
	containers := make(map[string]int)
	for i, e := range entries {
		if _, dup := containers[e.RelPath]; e.IsArchive && !dup {
			containers[e.RelPath] = i
		}
	}
	isPart := make([]bool, len(entries))
	for i, e := range entries {
		container, n := paths.SplitContainerPart(e.RelPath)
		if at, ok := containers[container]; ok && at != i && e.IsArchive && (n > 1 || e.RelPath == container) {
			entries[at].Parts = append(entries[at].Parts, e)
			isPart[i] = true
		}
	}
	out := entries[:0]
	for i, e := range entries {
		if isPart[i] {
			continue
		}
		slices.SortStableFunc(e.Parts, func(a, b RemoteEntry) int { return partNumber(a) - partNumber(b) })
		out = append(out, e)
	}
	return out
}

func partNumber(e RemoteEntry) int {
	_, n := paths.SplitContainerPart(e.Name)
	return n
}

// ContainerParts lists the parts of the container target, in order. A part
// named on its own has none. With a *PartialError there may be others.
func ContainerParts(ctx context.Context, target, rcloneBin string, rcloneFlags []string) ([]RemoteEntry, error) {
	e, err := listContainer(ctx, target, rcloneBin, rcloneFlags)
	return e.Parts, err
}

// listContainer is the container target as its folder lists it, with the rest of
// its files as its parts. It is empty for a part named on its own, and for what
// isn't there. With a *PartialError there may be other parts.
func listContainer(ctx context.Context, target, rcloneBin string, rcloneFlags []string) (RemoteEntry, error) {
	parent, name := SplitRemoteParent(target)
	if _, n := paths.SplitContainerPart(name); n > 1 || !IsArchiveName(name) {
		return RemoteEntry{}, nil
	}
	var (
		entries []RemoteEntry
		err     error
	)
	if _, isLocal := isLocalRegularFile(target); isLocal && len(onEachRemote(parent)) == 1 {
		entries, err = listLocalContainers(parent)
	} else {
		entries, err = ListRemote(ctx, ListOptions{RemoteDir: parent, RcloneBin: rcloneBin, RcloneFlags: rcloneFlags})
	}
	for _, e := range entries {
		if e.Name != name || e.IsDir {
			continue
		}
		// target may be the one that was listed as a part of the other.
		if at := slices.IndexFunc(e.Parts, func(p RemoteEntry) bool { return p.RemotePath == target }); at >= 0 {
			it, rest := e.Parts[at], slices.Delete(slices.Clone(e.Parts), at, at+1)
			e.Parts = nil
			it.Parts = append([]RemoteEntry{e}, rest...)
			return it, err
		}
		return e, err
	}
	return RemoteEntry{}, err
}

func listLocalContainers(dir string) ([]RemoteEntry, error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var entries []RemoteEntry
	for _, f := range files {
		if f.IsDir() || !IsArchiveName(f.Name()) {
			continue
		}
		info, err := os.Stat(transfer.JoinRclonePath(dir, f.Name()))
		if err != nil {
			continue
		}
		entries = append(entries, RemoteEntry{
			Name:       f.Name(),
			RelPath:    f.Name(),
			RemotePath: transfer.JoinRclonePath(dir, f.Name()),
			Size:       info.Size(),
			ModTime:    info.ModTime(),
			IsArchive:  true,
		})
	}
	return groupParts(entries), nil
}

// partsLater is listContainer in the background, since the container can be
// opened meanwhile. The function it returns waits for the answer.
func partsLater(ctx context.Context, target, rcloneBin string, rcloneFlags []string) func() (RemoteEntry, error) {
	get := sync.OnceValues(func() (RemoteEntry, error) {
		return listContainer(ctx, target, rcloneBin, rcloneFlags)
	})
	go func() { _, _ = get() }()
	return get
}

// file returns the index of the file that holds the entries whose Part is part.
func (idx *ArchiveIndex) file(part int) *ArchiveIndex {
	if part == 0 {
		return idx
	}
	return idx.Parts[part-1]
}

// TotalCipherSize is the size of the container's files.
func (idx *ArchiveIndex) TotalCipherSize() int64 {
	total := idx.CipherSize
	for _, p := range idx.Parts {
		total += p.CipherSize
	}
	return total
}

// Describes reports whether idx, read earlier, still goes with the container
// as listed now.
func (idx *ArchiveIndex) Describes(e RemoteEntry) bool {
	return idx != nil && (e.Size <= 0 || idx.CipherSize == e.Size) && idx.hasParts(e.Parts)
}

// hasParts goes by the dates too, where they are known: lists of changes that
// come and go may have the same name and size.
func (idx *ArchiveIndex) hasParts(parts []RemoteEntry) bool {
	return slices.EqualFunc(idx.partFiles, parts, func(a, b RemoteEntry) bool {
		return a.RemotePath == b.RemotePath && a.Size == b.Size &&
			(a.ModTime.IsZero() || b.ModTime.IsZero() || a.ModTime.Unix() == b.ModTime.Unix())
	})
}

// withParts merges the index of a container with those of its parts, some of
// which may only have changes of the others (changes.go).
func withParts(base *ArchiveIndex, parts []*ArchiveIndex) *ArchiveIndex {
	if len(parts) == 0 {
		return base
	}
	merged := *base
	merged.Parts = parts
	if merged.own = base.raw(0); merged.own == nil {
		merged.own = []crypto.TarEntryMeta{}
	}
	all := merged.stored(merged.steps())
	merged.Entries, merged.altered = nil, make([]bool, len(parts)+1)
	for _, s := range all {
		if s.now != s.Path {
			merged.altered[s.Part] = true
		}
	}
	for _, i := range visible(all) {
		merged.Entries = append(merged.Entries, all[i].entry())
	}
	slices.SortStableFunc(merged.Entries, func(a, b crypto.TarEntryMeta) int {
		return paths.NaturalCompare(a.Path, b.Path)
	})
	merged.count()
	return &merged
}

// count sums what is in idx.
func (idx *ArchiveIndex) count() {
	idx.TotalFiles, idx.TotalBytes = 0, 0
	for _, e := range idx.Entries {
		if !e.IsDir {
			idx.TotalFiles++
			idx.TotalBytes += e.Size
		}
	}
}

// entryKey is the form in which paths inside containers are compared.
func entryKey(p string) string {
	return strings.ToLower(strings.Trim(strings.ReplaceAll(p, "\\", "/"), "/"))
}

// Peek lists all files and folders inside a remote (or local) .tar.enc archive
// via random-access AES-256-CBC tar header jumping, downloading only ~16 KiB
// per entry instead of the whole archive. Parts added to the container are
// listed with it.
func Peek(ctx context.Context, target string, opts PeekOptions) (*ArchiveIndex, error) {
	if opts.Alone {
		return peekFile(ctx, target, opts)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	return peekWithParts(ctx, target, opts, partsLater(ctx, target, opts.RcloneBin, opts.RcloneFlags))
}

// peekWithParts is Peek with the listing of the container and its parts, which
// may still be running.
func peekWithParts(ctx context.Context, target string, opts PeekOptions, listed func() (RemoteEntry, error)) (*ArchiveIndex, error) {
	idx, open, err := openWithParts(ctx, target, opts, listed)
	closeAll(open)
	return idx, err
}

func closeAll(open []*RemoteSource) {
	for _, src := range open {
		if src != nil {
			_ = src.Close()
		}
	}
}

// openWithParts is peekWithParts that leaves the files open, by entry Part. They
// are to be closed also after an error.
func openWithParts(ctx context.Context, target string, opts PeekOptions, listed func() (RemoteEntry, error)) (_ *ArchiveIndex, open []*RemoteSource, _ error) {
	started := time.Now()
	if onEntry := opts.OnEntry; onEntry != nil {
		var (
			mu    sync.Mutex
			count int
		)
		opts.OnEntry = func(_ int, e crypto.TarEntryMeta) {
			mu.Lock()
			defer mu.Unlock()
			count++
			onEntry(count, e)
		}
	}
	base, src, err := openFileOf(ctx, target, opts)
	if err != nil {
		return nil, nil, err
	}
	open = append(open, src)
	now, err := listed()
	if ctx.Err() != nil {
		return nil, open, ctx.Err()
	}
	files := now.Parts
	if err != nil {
		base.Warnings = append(base.Warnings, i18n.F("couldn't see whether %s has more parts: %v", base.Name, err))
	}
	if len(files) == 0 {
		return base, open, nil
	}

	indexes, sources := make([]*ArchiveIndex, len(files)), make([]*RemoteSource, len(files))
	errs := make([]error, len(files))
	slots := make(chan struct{}, maxPartPeeks)
	var wg sync.WaitGroup
	for i, f := range files {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			partOpts := opts
			partOpts.KnownSize = f.Size
			indexes[i], sources[i], errs[i] = openFileOf(ctx, f.RemotePath, partOpts)
		})
	}
	wg.Wait()

	var (
		parts    []*ArchiveIndex
		warnings []string
	)
	for i, f := range files {
		switch err := errs[i]; {
		case err == nil && complete(indexes[i]):
			parts, open, sources[i] = append(parts, indexes[i]), append(open, sources[i]), nil
			warnings = append(warnings, indexes[i].Warnings...)
		case err == nil, errors.Is(err, crypto.ErrInvalidPadding), errors.Is(err, crypto.ErrInvalidHeader):
			// One bad file, such as an upload cut short, must not take the
			// rest of the backup with it.
			warnings = append(warnings, i18n.F("%s was left out: it is incomplete or has another password", f.Name))
		default:
			closeAll(sources)
			return nil, open, fmt.Errorf("%s: %w", f.Name, err)
		}
	}
	closeAll(sources) // of those left out
	idx := withParts(base, parts)
	idx.partFiles = files
	idx.Warnings = append(idx.Warnings, warnings...)
	idx.Duration = time.Since(started)
	return idx, open, nil
}

// complete reports whether the file idx was read from holds all it lists.
func complete(idx *ArchiveIndex) bool {
	for _, e := range idx.Entries {
		if e.Part == 0 && e.DataOffset+e.Size > idx.PlainSize {
			return false
		}
	}
	return true
}

// container is a .tar.enc container open for reading, with its parts.
type container struct {
	Index *ArchiveIndex

	target string
	opts   PeekOptions // how it was opened
	files  []openFile  // by entry Part
	open   context.Context
	close  context.CancelFunc

	next     atomic.Pointer[container] // what took its place (renewed)
	renewing sync.Mutex

	earlyMu sync.Mutex
	early   map[span]*early // what is read before its turn (ahead.go)
}

func newContainer(target string, idx *ArchiveIndex, files int, opts PeekOptions) *container {
	opts.OnEntry, opts.KnownSize = nil, 0
	c := &container{Index: idx, target: target, opts: opts, files: make([]openFile, files)}
	for i := range c.files {
		c.files[i].part = i
	}
	c.open, c.close = context.WithCancel(context.Background())
	return c
}

// openFile is a file of a container, opened on first use.
type openFile struct {
	part  int
	mu    sync.Mutex
	src   *RemoteSource
	still bool     // it is what its index was read from, by its folder's listing
	kept  *stretch // waits for the entry that comes next in it
}

// take returns what is kept of the file, which is no longer kept then.
func (f *openFile) take() *stretch {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.kept
	f.kept = nil
	return s
}

// stretch is what one request reads of a file of a container, decrypted: an
// entry, or several one after the other.
type stretch struct {
	io.ReadCloser
	at, until int64
}

func (s *stretch) Read(p []byte) (int, error) {
	n, err := s.ReadCloser.Read(p)
	s.at += int64(n)
	return n, err
}

// piece is where e is in its file, for paths.ReadInOrder.
func (c *container) piece(e crypto.TarEntryMeta) *paths.Piece {
	return &paths.Piece{File: &c.files[e.Part], At: e.DataOffset, End: e.DataOffset + e.Size}
}

// read opens entry e from byte off on. If p, which may be nil, says that it is
// read in order with others, it goes on in the request of the entry before, and
// leaves its own to the next one once it was read to its end.
func (c *container) read(ctx context.Context, e crypto.TarEntryMeta, off int64, p *paths.Piece, tracker *transfer.Tracker) (io.ReadCloser, error) {
	at, end := e.DataOffset+off, e.DataOffset+e.Size
	f, until := &c.files[e.Part], end
	var (
		s    *stretch
		next []span
	)
	if p != nil && p.Until > 0 {
		s, until, next = f.take(), p.Until, c.spanned(p.Next)
	}
	if s != nil && (s.until != until || at < s.at || at-s.at > paths.MaxGap) {
		_ = s.Close()
		s = nil
	}
	if s == nil {
		var err error
		if s, err = c.request(ctx, span{e.Part, at, until}, next, tracker); err != nil {
			return nil, err
		}
	}
	if _, err := io.CopyN(io.Discard, s, at-s.at); err != nil {
		_ = s.Close()
		return nil, err
	}
	return &pieceReader{io.LimitReader(s, e.Size-off), s, c, f, end}, nil
}

// pieceReader reads an entry of a stretch.
type pieceReader struct {
	io.Reader
	s   *stretch
	c   *container
	f   *openFile
	end int64
}

func (r *pieceReader) Close() error {
	if r.s.at != r.end || r.end == r.s.until {
		return r.s.Close()
	}
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	if r.c.open.Err() != nil || r.f.kept != nil {
		return r.s.Close()
	}
	r.f.kept = r.s
	return nil
}

type containerOptions struct {
	PeekOptions
	Index *ArchiveIndex // read earlier; used only if it still matches the live files
	// OnPeek is called when the container's index has to be read.
	OnPeek func()

	listed func() (RemoteEntry, error) // partsLater, when already asked
}

// openContainer opens target for reading its entries. An index read earlier
// is reused only while every file still matches it: containers carry no MAC,
// so a stale key or offset would silently yield garbage.
func openContainer(ctx context.Context, target string, opts containerOptions) (*container, error) {
	if opts.Password == "" {
		return nil, crypto.ErrEmptyPassword
	}
	listCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	listed := opts.listed
	if listed == nil {
		listed = partsLater(listCtx, target, opts.RcloneBin, opts.RcloneFlags)
	}
	open := func(idx *ArchiveIndex, sources []*RemoteSource, now RemoteEntry) (*container, error) {
		c := newContainer(target, idx, 1+len(idx.Parts), opts.PeekOptions)
		for i, src := range sources {
			if src.toStream() {
				c.files[i].src = src
			} else {
				_ = src.Close()
			}
		}
		for i := range c.files {
			c.files[i].still = slices.ContainsFunc(append([]RemoteEntry{now}, now.Parts...), idx.file(i).isStill)
		}
		src, err := c.source(ctx, 0)
		if err == nil && src.Target() != idx.Target { // it moved: idx has the old path
			err = errContainerChanged
		}
		return c, err
	}
	peek := func(knownSize int64) (*container, error) {
		if opts.OnPeek != nil {
			opts.OnPeek()
		}
		po := opts.PeekOptions
		po.KnownSize = knownSize
		idx, sources, err := openWithParts(ctx, target, po, listed)
		if err != nil {
			closeAll(sources)
			return nil, err
		}
		return open(idx, sources, RemoteEntry{})
	}

	idx, known := opts.Index, opts.Index.usable()
	var (
		c   *container
		err error
	)
	if known {
		var now RemoteEntry
		if rcListEnabled.Load() && idx.date != "" { // a listing takes less than a read
			if e, lerr := listed(); lerr == nil && idx.hasParts(e.Parts) {
				now = e
			}
		}
		if c, err = open(idx, nil, now); err == nil {
			// An error here means the parts can't be told: the ones known stay.
			if e, lerr := listed(); lerr == nil && !idx.hasParts(e.Parts) {
				err = errContainerChanged
			}
		}
	} else {
		size := opts.KnownSize
		if opts.Index != nil && opts.Index.CipherSize > 0 {
			size = opts.Index.CipherSize
		}
		if c, err = peek(size); c == nil {
			return nil, err
		}
	}
	if errors.Is(err, errContainerChanged) {
		_ = c.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		RefreshRemoteListings(ctx)
		if c, err = peek(0); c == nil { // the size known may be stale too
			return nil, err
		}
	}
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

var errContainerChanged = i18n.Error("the container changed while it was being opened; try again")

// usable reports whether idx has the keys to read its files, which an index
// decoded from JSON lacks.
func (idx *ArchiveIndex) usable() bool {
	return idx != nil && len(idx.KeyMat.Key) == 32 && len(idx.KeyMat.Salt) == crypto.SaltSize && idx.CipherSize > 0
}

// source returns the open file holding the entries whose Part is part.
func (c *container) source(ctx context.Context, part int) (*RemoteSource, error) {
	f := &c.files[part]
	f.mu.Lock()
	defer f.mu.Unlock()
	if c.open.Err() != nil {
		return nil, os.ErrClosed
	}
	if f.src != nil {
		return f.src, nil
	}
	idx := c.Index.file(part)
	probe := serveProbeBytes
	if f.still {
		probe = 0
	}
	src, err := openRemoteSourceForMode(ctx, idx.Target, c.opts.RcloneBin, c.opts.RcloneFlags, idx.CipherSize, openModeStream, probe)
	if err != nil {
		return nil, err
	}
	if f.still {
		src.is(idx)
	}
	if !indexMatchesSource(ctx, src, idx) {
		_ = src.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errContainerChanged
	}
	f.src = src
	return src, nil
}

// isReplaced reports whether err, from reading a file of a container, says that
// it isn't what was opened any more, or isn't there.
func isReplaced(err error) bool {
	return errors.Is(err, errContainerChanged) || errors.Is(err, errReplaced) || isGone(err)
}

const (
	renewTries = 6
	renewals   = 3 // of one container, for one reader
)

// renewPause is between the tries.
var renewPause = func() <-chan time.Time { return time.After(2 * time.Second) }

// renewed opens the container again after isReplaced: its parts were joined
// (join.go), or it was sent again. While that happens it isn't there for a
// moment.
func (c *container) renewed(ctx context.Context) (*container, error) {
	c.renewing.Lock()
	defer c.renewing.Unlock()
	if n := c.next.Load(); n != nil { // for another reader
		return n, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(c.open, cancel)()
	for try := 1; ; try++ {
		RefreshRemoteListings(ctx)
		n, err := openContainer(ctx, c.target, containerOptions{PeekOptions: c.opts})
		if err == nil {
			c.next.Store(n)
			c.closeEarly()
			return n, nil
		}
		if try == renewTries || !isReplaced(err) || ctx.Err() != nil {
			return nil, err
		}
		select {
		case <-renewPause():
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// has returns the entry of c that is e in the container it took the place of.
func (c *container) has(e crypto.TarEntryMeta) (crypto.TarEntryMeta, bool) {
	at := func(p func(o crypto.TarEntryMeta) string) int {
		return slices.IndexFunc(c.Index.Entries, func(o crypto.TarEntryMeta) bool {
			return !o.IsDir && o.Size == e.Size && entryKey(p(o)) == entryKey(e.Path)
		})
	}
	i := at(func(o crypto.TarEntryMeta) string { return o.Path })
	if i < 0 { // it was moved in there meanwhile
		i = at(func(o crypto.TarEntryMeta) string { return o.Was })
	}
	if i < 0 {
		return e, false
	}
	return c.Index.Entries[i], true
}

// openEntry reads entry e, decrypted, from byte off on. If p says that it is read
// in order with others, they share a request.
func (c *container) openEntry(ctx context.Context, e crypto.TarEntryMeta, off int64, p *paths.Piece, tracker *transfer.Tracker) (io.ReadCloser, error) {
	if off >= e.Size {
		return io.NopCloser(strings.NewReader("")), nil
	}
	r := &entryReader{ctx: ctx, c: c, e: e, off: off, p: p, tracker: tracker}
	if err := r.open(nil); err != nil {
		return nil, err
	}
	return r, nil
}

// entryReader reads an entry of a container, and goes on from what takes the
// container's place meanwhile.
type entryReader struct {
	ctx     context.Context
	c       *container
	e       crypto.TarEntryMeta
	off     int64
	p       *paths.Piece // see container.read
	tracker *transfer.Tracker
	cur     io.ReadCloser
	renewed int // how often
}

// open opens the entry where r is, after a read failed with err unless that is
// nil.
func (r *entryReader) open(err error) error {
	for {
		if err != nil {
			if !isReplaced(err) || r.renewed == renewals || r.ctx.Err() != nil {
				return err
			}
			r.renewed++
			if _, rerr := r.c.renewed(r.ctx); rerr != nil {
				return err
			}
		}
		for n := r.c.next.Load(); n != nil; n = r.c.next.Load() {
			e, ok := n.has(r.e)
			if !ok {
				return fmt.Errorf("%s: %w", r.e.Path, errReplaced)
			}
			r.c, r.e, r.p = n, e, nil // which is about the file that was there
		}
		if r.cur, err = r.c.read(r.ctx, r.e, r.off, r.p, r.tracker); err == nil {
			return nil
		}
	}
}

func (r *entryReader) Read(p []byte) (int, error) {
	for {
		n, err := r.cur.Read(p)
		r.off += int64(n)
		if n > 0 || !isReplaced(err) {
			return n, err
		}
		_ = r.cur.Close()
		if err := r.open(err); err != nil {
			return 0, err
		}
	}
}

func (r *entryReader) Close() error { return r.cur.Close() }

func (c *container) Close() error {
	c.close()
	c.renewing.Lock() // nothing takes its place any more
	next := c.next.Load()
	c.renewing.Unlock()
	if next != nil {
		_ = next.Close()
	}
	c.closeEarly()
	var errs []error
	for i := range c.files {
		f := &c.files[i]
		f.mu.Lock()
		if f.kept != nil {
			errs = append(errs, f.kept.Close())
			f.kept = nil
		}
		if f.src != nil {
			errs = append(errs, f.src.Close())
			f.src = nil
		}
		f.mu.Unlock()
	}
	return errors.Join(errs...)
}
