package archive

import (
	"archive/tar"
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// ArchiveIndex holds the full tar table-of-contents discovered by peeking an
// encrypted .tar.enc archive without downloading its file payloads.
type ArchiveIndex struct {
	Target        string                `json:"target"`
	Name          string                `json:"name"`
	CipherSize    int64                 `json:"cipher_size"`
	PlainSize     int64                 `json:"plain_size"`
	Entries       []crypto.TarEntryMeta `json:"entries"`
	KeyMat        crypto.KeyMaterial    `json:"-"`
	TotalFiles    int                   `json:"total_files"`
	TotalBytes    int64                 `json:"total_bytes"`
	Duration      time.Duration         `json:"duration"`
	FastServe     bool                  `json:"fast_serve"`
	EmbeddedIndex bool                  `json:"embedded_index,omitempty"`
	// Parts are the files added to the container after Target, each with its
	// own index (see parts.go). Entries covers them all; the sizes and keys
	// here are Target's.
	Parts []*ArchiveIndex `json:"parts,omitempty"`
	// Warnings says what is missing from Entries, such as a damaged part.
	Warnings []string `json:"warnings,omitempty"`

	partFiles []RemoteEntry         // the parts as listed when Entries was read
	own       []crypto.TarEntryMeta // the entries of Target alone, once Entries has those of the parts
	changes   *changeList           // what Target says was moved or deleted in the container, if it is one of those
	unread    bool                  // Target has changes in a way that isn't known here
	altered   []bool                // by Part: something in that file isn't where it has it
	date      string                // of Target when it was read, as its server says it; "" if it doesn't
}

type PeekOptions struct {
	Password    string
	RcloneBin   string
	RcloneFlags []string
	KnownSize   int64
	OnEntry     func(count int, entry crypto.TarEntryMeta)
	// Once is for going through many containers: no rclone is left running
	// for the folder of each, only the one that all of them share.
	Once bool
	// Alone reads just this file, without looking for the container's parts.
	Alone bool
}

// peekFile reads the index of one container file.
func peekFile(ctx context.Context, target string, opts PeekOptions) (*ArchiveIndex, error) {
	idx, src, err := openFileOf(ctx, target, opts)
	if err != nil {
		return nil, err
	}
	_ = src.Close()
	return idx, nil
}

// openFileOf reads the index of one container file, which stays open.
func openFileOf(ctx context.Context, target string, opts PeekOptions) (*ArchiveIndex, *RemoteSource, error) {
	if opts.Password == "" {
		return nil, nil, crypto.ErrEmptyPassword
	}
	started := time.Now()
	mode := openModePeek
	if opts.Once {
		mode = openModePeekOnce
	}
	src, err := openRemoteSourceForMode(ctx, target, opts.RcloneBin, opts.RcloneFlags, opts.KnownSize, mode, 0)
	if err != nil {
		return nil, nil, err
	}
	idx, err := peekFromSource(ctx, src, opts.Password, started, opts.OnEntry, nil)
	if err != nil {
		_ = src.Close()
		return nil, nil, err
	}
	return idx, src, nil
}

// errNoIndex is of a container without an index of its own or in the cache.
var errNoIndex = i18n.Error("the container has no index")

// peekFromSource reads the index of the container behind src. If that means
// going through its files, a request for each, worthWalking (if not nil) is
// asked first, with the path of the first of them; its no is errNoIndex.
func peekFromSource(
	ctx context.Context,
	src *RemoteSource,
	password string,
	started time.Time,
	onEntry func(count int, entry crypto.TarEntryMeta),
	worthWalking func(first string) bool,
) (*ArchiveIndex, error) {
	// Fetch head (0..64 KiB, containing OpenSSL header + PAX TOC) and tail (PKCS#7 block)
	// in a single parallel HTTP round-trip before decrypting.
	src.PrefetchPeekWindow(ctx)

	dec, err := crypto.NewRandomAccessDecryptor(src, src.Size(), password)
	if err != nil {
		return nil, err
	}
	km := dec.KeyMaterial()
	plainSize := dec.PlainSize()

	// Fast disk-cache hit: password + salt + CipherSize + PlainSize were just
	// verified live against the archive, so we can skip all N tar header jumps!
	var (
		entries       []crypto.TarEntryMeta
		embeddedIndex bool
		fromCache     bool
	)
	if cached, ok := loadPeekDiskCache(src.Size(), plainSize, km.Salt); ok {
		entries = cached
		fromCache = true
		if onEntry != nil {
			count := 0
			for _, m := range entries {
				if !m.IsDir {
					count++
					onEntry(count, m)
				}
			}
		}
	} else {
		// Without an embedded index each file costs a trip to the remote,
		// which can take many minutes: what is found is kept on the way.
		walk := peekWalk{cipherSize: src.Size(), plainSize: plainSize, salt: km.Salt}
		walk.load()
		embedded := len(walk.entries) == 0 && fetchEmbeddedIndex(ctx, src, dec)
		if !embedded && worthWalking != nil && !worthWalking(firstPath(dec)) {
			return nil, errNoIndex
		}
		count := 0
		tell := func(m crypto.TarEntryMeta) {
			if !m.IsDir {
				count++
				if onEntry != nil {
					onEntry(count, m)
				}
			}
		}
		for _, m := range walk.entries {
			tell(m)
		}
		onNew := func(m crypto.TarEntryMeta) {
			walk.add(m)
			tell(m)
		}
		resumed := len(walk.entries) > 0
		var perr error
		entries, embeddedIndex, perr = crypto.ResumeEncryptedTarPeek(ctx, dec, walk.entries, onNew)
		if resumed && errors.Is(perr, tar.ErrHeader) { // what was kept doesn't fit
			walk.forget()
			entries, embeddedIndex, perr = crypto.ResumeEncryptedTarPeek(ctx, dec, nil, onNew)
		}
		if perr != nil {
			walk.save()
			return nil, perr
		}
		walk.forget()
	}

	var (
		totalFiles int
		totalBytes int64
	)
	for _, e := range entries {
		if !e.IsDir {
			totalFiles++
			totalBytes += e.Size
		}
	}

	var changes *changeList
	var warnings []string
	if len(entries) == 0 {
		var cerr error
		if changes, cerr = readChanges(io.NewSectionReader(dec, 0, plainSize)); cerr != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", src.Name(), cerr))
		}
	}

	idx := &ArchiveIndex{
		Target:        src.Target(),
		Name:          src.Name(),
		CipherSize:    src.Size(),
		PlainSize:     plainSize,
		Entries:       entries,
		KeyMat:        km,
		TotalFiles:    totalFiles,
		TotalBytes:    totalBytes,
		Duration:      time.Since(started),
		FastServe:     src.FastServe(),
		EmbeddedIndex: embeddedIndex,
		Warnings:      warnings,
		changes:       changes,
		unread:        len(warnings) > 0,
	}
	if date := src.live().date.Load(); date != nil {
		idx.date = *date
	}
	if !fromCache {
		savePeekDiskCache(idx)
	}
	return idx, nil
}

// firstPath is the path of the first file of a container, "" if it can't be
// read.
func firstPath(dec *crypto.RandomAccessDecryptor) string {
	tr := tar.NewReader(io.NewSectionReader(dec, 0, dec.PlainSize()))
	for {
		hdr, err := tr.Next()
		if err != nil {
			return ""
		}
		if hdr.Typeflag != tar.TypeXGlobalHeader {
			return hdr.Name
		}
	}
}

// fetchEmbeddedIndex fetches, in one parallel round, the ciphertext holding
// the archive's leading PAX global header (the embedded index) when it runs
// past the prefetched head window. Read the ordinary way, through 8 KiB
// windows over a Peek daemon, every 64 KiB of it cost two round trips. It
// reports whether there is such a header.
func fetchEmbeddedIndex(ctx context.Context, src *RemoteSource, dec *crypto.RandomAccessDecryptor) bool {
	var hdr [512]byte
	if n, err := dec.ReadAt(hdr[:], 0); n != len(hdr) || (err != nil && !errors.Is(err, io.EOF)) {
		return false
	}
	if hdr[156] != tar.TypeXGlobalHeader {
		return false
	}
	size, err := strconv.ParseInt(strings.Trim(string(hdr[124:136]), " \x00"), 8, 64)
	if err != nil || size <= 0 {
		return false
	}
	// The tar reader reads through 8 KiB windows, the last of which runs
	// past the index.
	const readerWindow = 8 << 10
	plainEnd := min(int64(len(hdr))+size+readerWindow, dec.PlainSize())
	cr, err := crypto.CipherRangeForPlain(0, plainEnd)
	if err != nil {
		return false
	}
	src.FetchHead(ctx, cr.Offset+cr.Length)
	return true
}

// FilterEntries returns all regular-file entries matching any selector.
// Selectors may be:
//   - exact archive paths ("SAO/Season 1/ep01.mkv")
//   - folder prefixes ("SAO/Season 2" or "SAO/Season 2/")
//   - wildcard globs matched against full path or basename ("*.mkv", "*ep01*")
//
// A selector that finds nothing is taken for a path from before the files were
// moved inside the container: lists, the queue and what was watched keep those.
//
// When selectors is empty, all regular-file entries are returned.
func FilterEntries(entries []crypto.TarEntryMeta, selectors []string) []crypto.TarEntryMeta {
	var cleanSels []string
	for _, s := range selectors {
		s = strings.TrimSpace(strings.ReplaceAll(s, "\\", "/"))
		s = strings.TrimPrefix(s, "./")
		s = strings.Trim(s, "/")
		if s != "" {
			cleanSels = append(cleanSels, s)
		}
	}

	old := oldSelectors(entries, cleanSels)
	var matched []crypto.TarEntryMeta
	for _, e := range entries {
		if e.IsDir {
			continue
		}
		if len(cleanSels) == 0 || matchesAnySelector(e.Path, cleanSels) || e.Was != "" && matchesAnySelector(e.Was, old) {
			matched = append(matched, e)
		}
	}
	return matched
}

// oldSelectors are those that only find what was moved, where it was.
func oldSelectors(entries []crypto.TarEntryMeta, selectors []string) (out []string) {
	if !slices.ContainsFunc(entries, func(e crypto.TarEntryMeta) bool { return e.Was != "" }) {
		return nil
	}
	for _, sel := range selectors {
		if !slices.ContainsFunc(entries, func(e crypto.TarEntryMeta) bool { return !e.IsDir && matchesAnySelector(e.Path, []string{sel}) }) {
			out = append(out, sel)
		}
	}
	return out
}

// chosenAs is the path that selectors chose e by: the one that it had before it was
// moved, if only that one is among them.
func chosenAs(e crypto.TarEntryMeta, selectors []string) string {
	if e.Was != "" && !matchesAnySelector(e.Path, selectors) && matchesAnySelector(e.Was, selectors) {
		return e.Was
	}
	return e.Path
}

func matchesAnySelector(entryPath string, selectors []string) bool {
	p := strings.Trim(strings.ReplaceAll(entryPath, "\\", "/"), "/")
	pLow := strings.ToLower(p)
	baseLow := strings.ToLower(path.Base(p))

	for _, sel := range selectors {
		selLow := strings.ToLower(sel)
		if pLow == selLow || strings.HasPrefix(pLow, selLow+"/") {
			return true
		}
		if strings.ContainsAny(selLow, "*?[") {
			if matchWildcard(selLow, pLow) || matchWildcard(selLow, baseLow) {
				return true
			}
			if ok, _ := path.Match(selLow, pLow); ok {
				return true
			}
			if ok, _ := path.Match(selLow, baseLow); ok {
				return true
			}
		}
	}
	return false
}

// matchWildcard performs case-normalized wildcard matching where '*' matches
// any sequence of runes (including '/') and '?' matches any single rune.
func matchWildcard(pattern, text string) bool {
	p := []rune(pattern)
	t := []rune(text)
	pi, ti := 0, 0
	starIdx, matchIdx := -1, 0

	for ti < len(t) {
		if pi < len(p) && (p[pi] == '?' || p[pi] == t[ti]) {
			pi++
			ti++
		} else if pi < len(p) && p[pi] == '*' {
			starIdx = pi
			matchIdx = ti
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			ti = matchIdx
		} else {
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

type RestoreOptions struct {
	DestDir           string
	Password          string
	SelectPaths       []string            // empty = full archive restore; non-empty = targeted partial restore
	MapRelPath        func(string) string // optional relative extraction path remapper (for "=> dest" overrides)
	Index             *ArchiveIndex       // optional pre-peeked index to skip re-peeking on partial restore
	KnownSize         int64
	Force             bool
	SuppressDoneStage bool // when true (e.g. intermediate StreamMixed staging), report activity without marking parent tracker Done
	Threads           int  // of the covers and OST
	RcloneBin         string
	RcloneFlags       []string
	Reencode          transfer.ReencodeOptions
	IncludeCovers     bool
	IncludeOST        bool
	OSTFormat         string // see transfer.PlanExtrasOptions
	Client            *anitsu.Client
	Catalog           []catalog.Entry
	Tracker           *transfer.Tracker
	// Also is what the job brings to the same disk afterwards. If all of it
	// doesn't fit, nothing is restored, or with WhatFits only the files that
	// do: the result is then of those, and the error tells what the others take.
	Also     int64
	WhatFits bool
}

type RestoreResult struct {
	Target         string
	DestDir        string
	Partial        bool
	Files          int
	Skipped        int
	Bytes          int64
	Duration       time.Duration
	ExtractedRoots []string
	ExtractedPaths []string
}

// Restore downloads and decrypts either an entire .tar.enc archive or only the
// selected files/folders/globs, using random-access AES-256-CBC range jumping:
// files that follow each other come in a single stream, which for an entire
// archive is all of it. Files that the destination has already are skipped
// unless Force is set.
func Restore(ctx context.Context, target string, opts RestoreOptions) (RestoreResult, error) {
	started := time.Now()
	if opts.Password == "" {
		return RestoreResult{}, crypto.ErrEmptyPassword
	}
	destDir := strings.TrimSpace(opts.DestDir)
	if destDir == "" {
		destDir = "."
	}
	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return RestoreResult{}, err
	}
	if err := os.MkdirAll(absDest, 0o755); err != nil {
		return RestoreResult{}, i18n.Errorf("create destination %s: %w", absDest, err)
	}

	tracker := opts.Tracker
	if tracker == nil {
		tracker = transfer.NewTracker(path.Base(target), nil)
	}
	if _, local := isLocalRegularFile(target); local {
		tracker.CountAs(transfer.WayNone)
		defer tracker.CountAs(transfer.WayByStage)
	}
	fail := func(err error) (RestoreResult, error) {
		if errors.Is(err, context.Canceled) {
			tracker.SetStage(transfer.StageCancelled, i18n.T("Restore cancelled"))
		} else {
			tracker.SetError(err)
		}
		return RestoreResult{}, err
	}

	if opts.Reencode.Enabled {
		if _, rerr := transfer.ResolveFFmpeg(opts.Reencode.Bin); rerr != nil {
			return fail(rerr)
		}
	}

	listed := partsLater(ctx, target, opts.RcloneBin, opts.RcloneFlags)
	throughIndex := len(opts.SelectPaths) > 0 || opts.Reencode.Enabled
	var whole func() (*RemoteSource, error)
	if !throughIndex {
		// Most containers are a single file: it is opened meanwhile.
		take, giveUp := openLater(ctx, target, opts)
		defer giveUp()
		whole = take
		// Only the index of a container in parts tells the newest copy of a file.
		now, lerr := listed()
		if ctx.Err() != nil {
			return fail(ctx.Err())
		}
		if lerr != nil {
			tracker.Warn(i18n.F("couldn't see whether %s has more parts: %v", path.Base(target), lerr))
		}
		throughIndex = len(now.Parts) > 0 || lerr != nil && opts.Index.usable() && len(opts.Index.Parts) > 0
		if throughIndex {
			giveUp()
		}
	}

	innerOpts := opts
	wantsExtras := (opts.IncludeCovers || opts.IncludeOST) && ctx.Err() == nil
	if wantsExtras {
		innerOpts.SuppressDoneStage = true
	}

	var (
		res  RestoreResult
		name string
		c    *container
	)
	// What isn't there any more is looked for again before it is an error.
	try := func(err error) (RestoreResult, error) {
		if isReplaced(err) {
			return RestoreResult{}, err
		}
		return fail(err)
	}
	if throughIndex {
		var cerr error
		c, cerr = openContainer(ctx, target, containerOptions{
			PeekOptions: PeekOptions{
				Password:    opts.Password,
				RcloneBin:   opts.RcloneBin,
				RcloneFlags: opts.RcloneFlags,
				KnownSize:   opts.KnownSize,
				OnEntry: func(count int, _ crypto.TarEntryMeta) {
					tracker.SetActivity(i18n.F("Reading index: %d file(s)…", count))
				},
			},
			Index: opts.Index,
			OnPeek: func() {
				tracker.SetStage(transfer.StageScanning, i18n.F("Reading the index of %s…", path.Base(target)))
			},
			listed: listed,
		})
		if cerr != nil {
			return fail(cerr)
		}
		defer c.Close()
		tracker.SetActivity("")
		tracker.Warn(c.Index.Warnings...)
		name = c.Index.Name
		res, err = restorePartial(ctx, c, absDest, innerOpts, tracker, started, try)
	} else {
		src, idx, serr := openWhole(ctx, target, absDest, innerOpts, tracker, started, whole, listed)
		if serr != nil {
			return fail(serr)
		}
		c = newContainer(target, idx, 1, PeekOptions{Password: opts.Password, RcloneBin: opts.RcloneBin, RcloneFlags: opts.RcloneFlags})
		c.files[0].src = src
		defer c.Close()
		name = src.Name()
		if idx != nil {
			res, err = restorePartial(ctx, c, absDest, innerOpts, tracker, started, try)
		} else {
			res, err = restoreStreamed(ctx, src, absDest, innerOpts, tracker, started, try)
		}
	}
	for n := 0; isReplaced(err) && ctx.Err() == nil && n < renewals; n++ {
		// Its parts were joined, or it was sent again. It goes on from what is
		// there now, and what was restored is skipped.
		tracker.SetNotice("") // rclone's, of what isn't there any more
		tracker.SetActivity(i18n.T("The container changed: opening it again…"))
		now, nerr := c.renewed(ctx)
		if nerr != nil {
			break
		}
		c = now
		tracker.ResetTransferPhase(nil, nil, 0)
		res, err = restorePartial(ctx, c, absDest, innerOpts, tracker, started, try)
	}
	if isReplaced(err) {
		tracker.SetActivity("")
		return fail(cmp.Or(ctx.Err(), err))
	}
	if err != nil {
		var full *transfer.NoRoomError
		if errors.As(err, &full) && !opts.SuppressDoneStage {
			tracker.SetError(full)
		}
		return res, err
	}
	if wantsExtras {
		extraFiles, extraBytes := downloadRestoreExtras(ctx, absDest, target, name, res.ExtractedRoots, res.ExtractedPaths, opts, tracker)
		res.Files += extraFiles
		res.Bytes += extraBytes
		res.Duration = time.Since(started)
		if !opts.SuppressDoneStage {
			kindLabel := i18n.T("Restored")
			if res.Partial {
				kindLabel = i18n.T("Partial restore")
			}
			msg := i18n.F("%s: %d file(s) (%s)", kindLabel, res.Files, transfer.FormatBytes(res.Bytes))
			if res.Skipped > 0 {
				msg += i18n.F(", %d skipped", res.Skipped)
			}
			tracker.SetStage(transfer.StageDone, msg)
		}
	}
	return res, nil
}

// indexMatchesSource reports whether a previously peeked index still
// describes the live container behind src. Every upload writes a fresh random
// 8-byte salt into the OpenSSL header, so comparing it with the salt the index
// was derived from catches a re-upload under the same name even when the size
// is identical. Containers carry no MAC: decrypting with a stale key or offset
// table silently yields garbage, so any doubt (including a failed read) counts
// as stale. The header usually comes from the source's head cache for free.
func indexMatchesSource(ctx context.Context, src *RemoteSource, idx *ArchiveIndex) bool {
	if idx == nil || src == nil || len(idx.KeyMat.Salt) != crypto.SaltSize {
		return false
	}
	if idx.CipherSize > 0 && src.Size() > 0 && idx.CipherSize != src.Size() {
		return false
	}
	var hdr [crypto.HeaderSize]byte
	if n, err := src.ReadAtContext(ctx, hdr[:], 0); n != len(hdr) || (err != nil && !errors.Is(err, io.EOF)) {
		return false
	}
	return crypto.VerifyMagic(hdr[:]) && bytes.Equal(hdr[len(crypto.OpenSSLHeaderMagic):], idx.KeyMat.Salt)
}

// isStill reports whether e, from a listing, is the file that idx was read from,
// unchanged. Otherwise it may still be: not every remote knows the dates of its
// files.
func (idx *ArchiveIndex) isStill(e RemoteEntry) bool {
	return idx.date != "" && e.RemotePath == idx.Target && e.Size == idx.CipherSize &&
		e.ModTime.Year() > 2000 && e.ModTime.UTC().Format(http.TimeFormat) == idx.date
}

// is has s, just opened, go by what is known of its file, instead of reading its
// first bytes. If it is another after all, the first read says so (isAbout).
func (s *RemoteSource) is(idx *ArchiveIndex) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.localFile == nil && len(s.headCache) == 0 && s.size == idx.CipherSize {
		s.headCache = append([]byte(crypto.OpenSSLHeaderMagic), idx.KeyMat.Salt...)
		s.date.Store(&idx.date)
	}
}

// openLater opens target in the background, for reading all of it. take waits for
// it, and giveUp closes it unless it was taken; it is to be called in any case.
func openLater(ctx context.Context, target string, opts RestoreOptions) (take func() (*RemoteSource, error), giveUp func()) {
	type opened struct {
		src *RemoteSource
		err error
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan opened, 1)
	go func() {
		defer close(done)
		src, err := openRemoteSourceForMode(ctx, target, opts.RcloneBin, opts.RcloneFlags, opts.KnownSize, openModeStream, 0)
		done <- opened{src, err}
	}()
	take = func() (*RemoteSource, error) {
		o := <-done
		return o.src, o.err
	}
	return take, func() {
		cancel()
		if o := <-done; o.src != nil { // nil once it was taken
			_ = o.src.Close()
		}
	}
}

// openWhole goes on with the container at target, a single file that opened
// returns, for restoring all of it. idx is nil if it would take a request for each file, and nothing at the
// destination may spare any of them, nor is there too little room for all: the
// files are then found on the way.
func openWhole(ctx context.Context, target, absDest string, opts RestoreOptions, tracker *transfer.Tracker, started time.Time, opened func() (*RemoteSource, error), listed func() (RemoteEntry, error)) (src *RemoteSource, idx *ArchiveIndex, err error) {
	if src, err = opened(); err != nil {
		return nil, nil, err
	}
	if idx = opts.Index; idx.usable() {
		if now, lerr := listed(); lerr == nil && idx.isStill(now) {
			src.is(idx)
		}
		if len(idx.Parts) == 0 && indexMatchesSource(ctx, src, idx) {
			here := *idx
			here.Target = src.Target() // it may have moved
			return src, &here, nil
		}
		// The container changed since it was peeked (uploaded again under
		// the same name): neither its index nor its size holds.
		_ = src.Close()
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if src, err = openRemoteSourceForMode(ctx, target, opts.RcloneBin, opts.RcloneFlags, 0, openModeStream, 0); err != nil {
			return nil, nil, err
		}
	}
	idx, err = peekFromSource(ctx, src, opts.Password, started, func(count int, _ crypto.TarEntryMeta) {
		tracker.SetActivity(i18n.F("Reading index: %d file(s)…", count))
	}, func(first string) bool {
		if src.localFile != nil {
			return true
		}
		// Whether it fits after all, or what does, takes knowing the files.
		if opts.WhatFits || !transfer.RoomAt(absDest).Fits(src.Size()+opts.Also) {
			tracker.SetStage(transfer.StageScanning, i18n.F("Reading the index of %s…", src.Name()))
			return true
		}
		if root, _, _ := strings.Cut(strings.TrimPrefix(first, "./"), "/"); root != "" && !opts.Force {
			if p, err := crypto.SafeJoinExtract(absDest, root); err == nil {
				if _, err := os.Stat(p); err == nil {
					tracker.SetStage(transfer.StageScanning, i18n.F("Reading the index of %s…", src.Name()))
					return true
				}
			}
		}
		return false
	})
	tracker.SetActivity("")
	if err != nil && !errors.Is(err, errNoIndex) {
		_ = src.Close()
		return nil, nil, err
	}
	return src, idx, nil
}

// restoreStreamed restores all of a container as it comes.
func restoreStreamed(
	ctx context.Context,
	src *RemoteSource,
	absDest string,
	opts RestoreOptions,
	tracker *transfer.Tracker,
	started time.Time,
	fail func(error) (RestoreResult, error),
) (RestoreResult, error) {
	tracker.SetTotalBytes(src.Size())
	tracker.SetStage(transfer.StageRunning, i18n.F("Restoring %s -> %s", src.Name(), absDest))

	stream, err := src.OpenRangeStream(ctx, 0, src.Size(), tracker)
	if err != nil {
		return fail(err)
	}

	// Wrap raw ciphertext stream with pause-aware progress counting before decryption.
	pr := &progressPauseReader{
		ctx:     ctx,
		src:     stream,
		tracker: tracker,
	}
	roots := newRelRootSet()
	stats, extractErr := crypto.DecryptAndExtractTar(ctx, transfer.RoomReader(pr, absDest, src.Size()), opts.Password, absDest, func(name string, size int64) {
		roots.AddRel(name)
		tracker.SetCurrentFile(name, size, size)
		tracker.IncDoneFiles()
	})
	closeErr := stream.Close()

	if extractErr != nil {
		if ctx.Err() != nil {
			return fail(ctx.Err())
		}
		var full *transfer.NoRoomError
		if errors.As(extractErr, &full) {
			return fail(full)
		}
		if closeErr != nil && !errors.Is(extractErr, crypto.ErrInvalidPadding) && !errors.Is(extractErr, crypto.ErrInvalidHeader) {
			return fail(fmt.Errorf("%w (%v)", extractErr, closeErr))
		}
		return fail(extractErr)
	}
	if closeErr != nil && ctx.Err() == nil {
		return fail(closeErr)
	}

	doneMsg := i18n.F("Restored: %d file(s) (%s)", stats.Files, transfer.FormatBytes(stats.Bytes))
	if opts.SuppressDoneStage {
		tracker.SetActivity(doneMsg)
	} else {
		tracker.SetStage(transfer.StageDone, doneMsg)
	}
	return RestoreResult{
		Target:         src.Target(),
		DestDir:        absDest,
		Partial:        false,
		Files:          stats.Files,
		Bytes:          stats.Bytes,
		Duration:       time.Since(started),
		ExtractedRoots: roots.List(),
		ExtractedPaths: roots.Paths(),
	}, nil
}

// newest sorts entries in the order they are read, and leaves only the last
// of a file that is there more than once.
func newest(entries []crypto.TarEntryMeta) []crypto.TarEntryMeta {
	slices.SortFunc(entries, compareReadOrder)
	last := make(map[string]int, len(entries))
	for i, e := range entries {
		last[e.Path] = i
	}
	n := 0
	for i, e := range entries {
		if last[e.Path] == i {
			entries[n] = e
			n++
		}
	}
	return entries[:n]
}

// Fit tells what restoring from idx with opts takes, how many files it has
// still to write, and how many of them fit in room.
func (idx *ArchiveIndex) Fit(opts RestoreOptions, room transfer.Room) (need int64, files, fit int) {
	var todo []crypto.TarEntryMeta
	var n transfer.Needs
	for _, e := range newest(FilterEntries(idx.Entries, opts.SelectPaths)) {
		if w := opts.writing(e, opts.Force); w.Size > 0 {
			n.Add(w)
			todo = append(todo, e)
		}
	}
	fits, _ := transfer.WhatFits(todo, room, func(e crypto.TarEntryMeta) transfer.Writing { return opts.writing(e, true) })
	return n.Bytes(), len(todo), len(fits)
}

// writing tells what it takes to restore e.
func (opts RestoreOptions) writing(e crypto.TarEntryMeta, force bool) transfer.Writing {
	dest, err := crypto.SafeJoinExtract(opts.DestDir, opts.outRel(e))
	if err != nil {
		return transfer.Writing{}
	}
	return transfer.WritingOf(dest, e.Size, force, opts.Reencode)
}

// outRel is where the file of the container goes in the destination.
func (opts RestoreOptions) outRel(e crypto.TarEntryMeta) string {
	if opts.MapRelPath != nil {
		if mapped := strings.Trim(strings.ReplaceAll(opts.MapRelPath(chosenAs(e, opts.SelectPaths)), "\\", "/"), "/"); mapped != "" {
			return mapped
		}
	}
	return e.Path
}

func restorePartial(
	ctx context.Context,
	c *container,
	absDest string,
	opts RestoreOptions,
	tracker *transfer.Tracker,
	started time.Time,
	fail func(error) (RestoreResult, error),
) (RestoreResult, error) {
	idx := c.Index
	selected := FilterEntries(idx.Entries, opts.SelectPaths)
	if len(selected) == 0 && len(opts.SelectPaths) > 0 {
		return fail(i18n.Error("no file in the container matches the given selection"))
	}

	var emptyRestoreDirs []string
	var fileParents []string
	for _, e := range selected {
		if d := path.Dir(strings.Trim(e.Path, "/")); d != "." && d != "/" {
			fileParents = append(fileParents, strings.ToLower(d))
		}
	}
	for _, e := range idx.Entries {
		if !e.IsDir {
			continue
		}
		if len(opts.SelectPaths) > 0 && !matchesAnySelector(e.Path, opts.SelectPaths) {
			continue
		}
		eLow := strings.ToLower(strings.Trim(e.Path, "/"))
		hasChildFile := false
		for _, fp := range fileParents {
			if fp == eLow || strings.HasPrefix(fp, eLow+"/") {
				hasChildFile = true
				break
			}
		}
		if !hasChildFile {
			emptyRestoreDirs = append(emptyRestoreDirs, e.Path)
		}
	}

	// Read order, so range coalescing & remote reads proceed monotonically forward.
	selected = newest(selected)

	names := make([]string, len(selected))
	sizes := make([]int64, len(selected))
	for i, e := range selected {
		names[i] = e.Path
		sizes[i] = e.Size
	}
	tracker.InitFiles(names, sizes)
	tracker.SetStage(transfer.StageRunning, i18n.F("Restoring %d/%d file(s) -> %s", len(selected), idx.TotalFiles, absDest))

	// Skip already-restored files unless Force is set. When Reencode.Enabled,
	// split remaining videos into direct loopback HTTP transcode vs direct extraction.
	var (
		todo          []crypto.TarEntryMeta
		httpReencJobs []crypto.TarEntryMeta
		rawReencMap   = make(map[string]crypto.TarEntryMeta)
		skippedCount  int
		restoredFiles int
		restoredBytes int64
	)
	var encoded, unpacked int // how many of httpReencJobs, and then of todo, are done
	left := func() (videos, others int64) {
		for _, e := range httpReencJobs[encoded:] {
			videos += e.Size
		}
		for _, e := range todo[unpacked:] {
			if _, video := rawReencMap[e.Path]; video {
				videos += e.Size
			} else {
				others += e.Size
			}
		}
		return videos, others
	}
	if opts.Reencode.Enabled {
		opts.Reencode = opts.Reencode.WatchRest(absDest, tracker, left)
	}
	mapOutRel := opts.outRel
	for _, ed := range emptyRestoreDirs {
		if dest, err := crypto.SafeJoinExtract(absDest, mapOutRel(crypto.TarEntryMeta{Path: ed})); err == nil {
			_ = os.MkdirAll(dest, 0o755)
		}
	}
	for _, e := range selected {
		outRel := mapOutRel(e)
		dest, err := crypto.SafeJoinExtract(absDest, outRel)
		if err != nil {
			return fail(err)
		}
		if e.IsDir {
			if err := os.MkdirAll(dest, 0o755); err != nil {
				return fail(err)
			}
			tracker.UpdateFile(outRel, 0, 0, "ok", "")
			tracker.IncDoneFiles()
			continue
		}
		isReencVid := opts.Reencode.Enabled && e.Size > 0 && transfer.IsVideoFile(outRel)
		finalDest := dest
		if isReencVid {
			finalDest = transfer.ReencodeOutputLocalPath(dest)
		}
		if !opts.Force && e.Size >= 0 {
			if isReencVid {
				if info, serr := os.Stat(finalDest); serr == nil && !info.IsDir() && info.Size() > 0 && info.Size() != e.Size {
					opts.Reencode.Shrink.Add(e.Size, info.Size())
					skippedCount++
					tracker.AddPresent(e.Size)
					tracker.UpdateFile(outRel, e.Size, e.Size, "skipped", "")
					tracker.IncDoneFiles()
					continue
				}
				// A video the codec rules kept was restored byte for byte under
				// its own name. Probe that copy: if the rules still keep it,
				// it is done, and a rerun must not download it again.
				if info, serr := os.Stat(dest); serr == nil && !info.IsDir() && info.Size() == e.Size &&
					transfer.DecideLocalReencode(ctx, dest, opts.Reencode).SkipAll {
					skippedCount++
					tracker.AddPresent(e.Size)
					tracker.UpdateFile(outRel, e.Size, e.Size, "skipped", "")
					tracker.IncDoneFiles()
					continue
				}
			} else if info, serr := os.Stat(dest); serr == nil && !info.IsDir() && info.Size() == e.Size {
				skippedCount++
				tracker.AddPresent(e.Size)
				tracker.UpdateFile(outRel, e.Size, e.Size, "skipped", "")
				tracker.IncDoneFiles()
				continue
			}
		}
		if isReencVid && opts.Reencode.HTTPInput {
			httpReencJobs = append(httpReencJobs, e)
		} else {
			if isReencVid {
				rawReencMap[e.Path] = e
			}
			todo = append(todo, e)
		}
	}

	opts.DestDir = absDest
	// writing tells what it takes to unpack e: videos to re-encode wait beside
	// their place.
	writing := func(e crypto.TarEntryMeta) transfer.Writing {
		to := opts
		_, to.Reencode.Enabled = rawReencMap[e.Path]
		to.Reencode.HTTPInput = false
		return to.writing(e, true)
	}
	noRoom := func(need int64) error {
		return &transfer.NoRoomError{Dir: absDest, Need: need, Room: transfer.RoomAt(absDest), Begun: restoredFiles+skippedCount > 0}
	}
	// toCome is about what all that is left takes.
	toCome := func() int64 {
		videos, others := left()
		if n := opts.Reencode.Shrink.Expect(videos); n > 0 {
			videos = n
		}
		return videos + others
	}
	// checkRoom refuses todo if not all of it fits, or cuts it to what does.
	var leftOut int64
	checkRoom := func() error {
		room := transfer.RoomAt(absDest)
		if opts.WhatFits {
			fits, more := transfer.WhatFits(todo, room, writing)
			todo, leftOut = fits, leftOut+more
			return nil
		}
		var needs transfer.Needs
		for _, e := range todo {
			needs.Add(writing(e))
		}
		if need := needs.Bytes(); need > 0 && !room.Fits(need+opts.Also) {
			return noRoom(need + opts.Also)
		}
		return nil
	}
	if err := checkRoom(); err != nil {
		return fail(err)
	}

	if len(httpReencJobs) > 0 {
		ffprobeBin := transfer.ResolveFFprobe(opts.Reencode.Bin)
		for i, e := range httpReencJobs {
			encoded = i
			if ctx.Err() != nil {
				return fail(ctx.Err())
			}
			if !tracker.WaitIfPaused(ctx.Done()) {
				return fail(context.Canceled)
			}
			outRel := mapOutRel(e)
			dest, err := crypto.SafeJoinExtract(absDest, outRel)
			if err != nil {
				return fail(err)
			}
			if !transfer.RoomAt(absDest).Fits(opts.Reencode.Shrink.Least(e.Size)) {
				if !opts.WhatFits {
					return fail(noRoom(toCome()))
				}
				leftOut += opts.Reencode.Shrink.Expect(e.Size)
				continue
			}
			finalDest := transfer.ReencodeOutputLocalPath(dest)
			finalRel := transfer.ReencodeOutputRelPath(outRel)
			entry := e
			httpURL, closeHTTP, herr := transfer.StartStreamHTTPInput(ctx, entry.Path, entry.Size, func(reqCtx context.Context, off int64) (io.ReadCloser, error) {
				if off >= entry.Size {
					return io.NopCloser(strings.NewReader("")), nil
				}
				return c.openEntry(reqCtx, entry, off, nil, tracker)
			})
			if herr != nil {
				// Fall back to temp .src extraction if loopback listener cannot start.
				rawReencMap[e.Path] = e
				todo = append(todo, e)
				continue
			}
			dec := transfer.DecideReencodeFromInfo(inspect.VideoInfo{}, nil, opts.Reencode)
			if opts.Reencode.HasSkipRules() {
				uinfo, uerr := inspect.InspectURLWithFFprobe(ctx, httpURL, ffprobeBin, e.Path, e.Size)
				dec = transfer.DecideReencodeFromInfo(uinfo, uerr, opts.Reencode)
			}
			if dec.SkipAll {
				closeHTTP()
				codecTag := transfer.FormatSkippedCodecsSummary([]string{dec.DetectedCodec}, opts.Reencode)
				tracker.SetActivity(i18n.F("ffmpeg: skipped (%s is %s)", filepath.Base(dest), codecTag))
				// Extract original file directly without re-encoding.
				todo = append(todo, e)
				continue
			}

			if err := os.MkdirAll(filepath.Dir(finalDest), 0o755); err != nil {
				closeHTTP()
				return fail(err)
			}
			tmpOut := finalDest + ".reenc.mkv"
			tracker.UpdateFile(e.Path, 0, e.Size, "re-enc", "")
			encErr := transfer.ReencodeFile(ctx, httpURL, tmpOut, dec.EffectiveOpts, tracker, finalRel)
			closeHTTP()
			if encErr != nil {
				_ = os.Remove(tmpOut)
				if full := (*transfer.NoRoomError)(nil); errors.As(encErr, &full) {
					return fail(noRoom(max(full.Need, toCome())))
				}
				if ctx.Err() != nil || transfer.IsNoSpaceError(encErr) {
					return fail(encErr)
				}
				// Fallback to single temporary .src extraction on this entry.
				tracker.SetActivity(i18n.T("ffmpeg: HTTP input failed, extracting a temporary file..."))
				rawReencMap[e.Path] = e
				todo = append(todo, e)
				continue
			}
			if !e.ModTime.IsZero() {
				_ = os.Chtimes(tmpOut, e.ModTime, e.ModTime)
			}
			if err := os.Rename(tmpOut, finalDest); err != nil {
				_ = os.Remove(tmpOut)
				return fail(err)
			}
			var outSz int64 = e.Size
			if info, serr := os.Stat(finalDest); serr == nil {
				outSz = info.Size()
			}
			restoredFiles++
			restoredBytes += outSz
			tracker.AddUntimed(e.Size)
			tracker.UpdateFile(e.Path, e.Size, e.Size, "ok", "")
			tracker.IncDoneFiles()
		}
		encoded = len(httpReencJobs)
		slices.SortFunc(todo, compareReadOrder)
		// By now it is known which videos stay as they are, and what is left
		// of the disk by the others.
		if err := checkRoom(); err != nil {
			return fail(err)
		}
	}

	// Group contiguous/nearby entries into coalesced runs to minimize Range requests.
	runs := coalesceRuns(todo, paths.MaxGap)
	var toRead []span // where the runs are, but for those of empty files
	for _, run := range runs {
		last := run[len(run)-1]
		if sp := (span{run[0].Part, run[0].DataOffset, last.DataOffset + last.Size}); sp.size() > 0 {
			toRead = append(toRead, sp)
		}
	}
	copyBuf := make([]byte, 256*1024)
	step := transfer.RoomStep(toCome() + leftOut)
	unseen := step // bytes since the last look at the disk

	next := 0 // of todo, after the run
	for _, run := range runs {
		unpacked, next = next, next+len(run)
		if ctx.Err() != nil {
			return fail(ctx.Err())
		}
		if !tracker.WaitIfPaused(ctx.Done()) {
			return fail(context.Canceled)
		}

		// Handle runs consisting purely of empty files without hitting the remote.
		last := run[len(run)-1]
		runStart := run[0].DataOffset
		runEnd := last.DataOffset + last.Size
		runLen := runEnd - runStart

		if runLen == 0 {
			for _, e := range run {
				if err := writeEmptyEntry(absDest, mapOutRel(e), e); err != nil {
					return fail(err)
				}
				restoredFiles++
				tracker.UpdateFile(e.Path, 0, 0, "ok", "")
				tracker.IncDoneFiles()
			}
			continue
		}

		stream, err := c.request(ctx, toRead[0], toRead[1:], tracker)
		if err != nil {
			return fail(err)
		}
		toRead = toRead[1:]

		cursor := runStart
		for i, e := range run {
			if i > 0 {
				unpacked++
			}
			if ctx.Err() != nil {
				_ = stream.Close()
				return fail(ctx.Err())
			}
			if !tracker.WaitIfPaused(ctx.Done()) {
				_ = stream.Close()
				return fail(context.Canceled)
			}

			// Discard tiny tar header gap between coalesced entries.
			if gap := e.DataOffset - cursor; gap > 0 {
				if _, err := io.CopyN(io.Discard, stream, gap); err != nil {
					_ = stream.Close()
					return fail(i18n.Errorf("skip the tar range before %s: %w", e.Path, err))
				}
				cursor += gap
			}

			if unseen += e.Size; unseen > step { // something else may be filling it
				unseen = 0
				if !transfer.RoomAt(absDest).Fits(writing(e).Left()) {
					_ = stream.Close()
					return fail(noRoom(toCome() + leftOut))
				}
			}

			outRel := mapOutRel(e)
			dest, err := crypto.SafeJoinExtract(absDest, outRel)
			if err != nil {
				_ = stream.Close()
				return fail(err)
			}
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				_ = stream.Close()
				return fail(err)
			}

			_, needsRawReenc := rawReencMap[e.Path]
			extractDest := dest
			if needsRawReenc {
				extractDest = transfer.ReencodeOutputLocalPath(dest) + ".src"
			}
			tracker.UpdateFile(outRel, 0, e.Size, "running", "")
			partPath := extractDest + ".part"
			f, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				_ = stream.Close()
				return fail(err)
			}
			bw := bufio.NewWriterSize(f, 256*1024)

			var written int64
			var writeErr error
			for written < e.Size {
				if ctx.Err() != nil {
					writeErr = ctx.Err()
					break
				}
				if !tracker.WaitIfPaused(ctx.Done()) {
					writeErr = context.Canceled
					break
				}
				want := int64(len(copyBuf))
				if remain := e.Size - written; remain < want {
					want = remain
				}
				n, rerr := stream.Read(copyBuf[:want])
				if n > 0 {
					if _, werr := bw.Write(copyBuf[:n]); werr != nil {
						writeErr = werr
						break
					}
					written += int64(n)
					cursor += int64(n)
					tracker.AddBytes(int64(n))
					tracker.SetCurrentFile(e.Path, written, e.Size)
				}
				if rerr != nil {
					if errors.Is(rerr, io.EOF) && written == e.Size {
						break
					}
					writeErr = rerr
					break
				}
			}

			if ferr := bw.Flush(); ferr != nil && writeErr == nil {
				writeErr = ferr
			}
			if cerr := f.Close(); cerr != nil && writeErr == nil {
				writeErr = cerr
			}
			if writeErr != nil {
				_ = os.Remove(partPath)
				_ = stream.Close()
				return fail(i18n.Errorf("restore %s: %w", e.Path, writeErr))
			}
			if !e.ModTime.IsZero() {
				_ = os.Chtimes(partPath, e.ModTime, e.ModTime)
			}
			if err := os.Rename(partPath, extractDest); err != nil {
				_ = os.Remove(partPath)
				_ = stream.Close()
				return fail(err)
			}

			if needsRawReenc {
				finalDest := transfer.ReencodeOutputLocalPath(dest)
				finalRel := transfer.ReencodeOutputRelPath(e.Path)
				dec := transfer.DecideLocalReencode(ctx, extractDest, opts.Reencode)
				if dec.SkipAll {
					if err := os.Rename(extractDest, dest); err != nil {
						_ = os.Remove(extractDest)
						_ = stream.Close()
						return fail(err)
					}
					codecTag := transfer.FormatSkippedCodecsSummary([]string{dec.DetectedCodec}, opts.Reencode)
					tracker.SetActivity(i18n.F("ffmpeg: skipped (%s is %s)", filepath.Base(dest), codecTag))
					restoredFiles++
					restoredBytes += written
					tracker.UpdateFile(e.Path, e.Size, e.Size, "ok", "")
					tracker.IncDoneFiles()
					continue
				}
				tmpOut := finalDest + ".reenc.mkv"
				tracker.UpdateFile(e.Path, e.Size, e.Size, "re-enc", "")
				if rerr := transfer.ReencodeFile(ctx, extractDest, tmpOut, dec.EffectiveOpts, tracker, finalRel); rerr != nil {
					_ = os.Remove(tmpOut)
					_ = os.Remove(extractDest)
					_ = stream.Close()
					if full := (*transfer.NoRoomError)(nil); errors.As(rerr, &full) {
						return fail(noRoom(max(full.Need, toCome())))
					}
					return fail(rerr)
				}
				_ = os.Remove(extractDest)
				if !e.ModTime.IsZero() {
					_ = os.Chtimes(tmpOut, e.ModTime, e.ModTime)
				}
				if err := os.Rename(tmpOut, finalDest); err != nil {
					_ = os.Remove(tmpOut)
					_ = stream.Close()
					return fail(err)
				}
				var outSz int64 = written
				if info, serr := os.Stat(finalDest); serr == nil {
					outSz = info.Size()
				}
				restoredFiles++
				restoredBytes += outSz
				tracker.UpdateFile(e.Path, e.Size, e.Size, "ok", "")
				tracker.IncDoneFiles()
				continue
			}

			restoredFiles++
			restoredBytes += written
			tracker.UpdateFile(e.Path, e.Size, e.Size, "ok", "")
			tracker.IncDoneFiles()
		}

		if cerr := stream.Close(); cerr != nil && ctx.Err() == nil {
			// Ignore expected closed-pipe/EOF noise when all bytes were verified,
			// only fail if stream returned a real non-EOF error before finishing.
			_ = cerr
		}
	}

	roots := newRelRootSet()
	for _, e := range httpReencJobs {
		roots.AddRel(mapOutRel(e))
	}
	for _, e := range todo {
		roots.AddRel(mapOutRel(e))
	}
	if skippedCount > 0 {
		for _, e := range selected {
			roots.AddRel(mapOutRel(e))
		}
	}

	res := RestoreResult{
		Target:         idx.Target,
		DestDir:        absDest,
		Partial:        len(opts.SelectPaths) > 0,
		Files:          restoredFiles,
		Skipped:        skippedCount,
		Bytes:          restoredBytes,
		Duration:       time.Since(started),
		ExtractedRoots: roots.List(),
		ExtractedPaths: roots.Paths(),
	}
	if leftOut > 0 {
		return res, noRoom(leftOut)
	}

	kindLabel := i18n.T("Full")
	if len(opts.SelectPaths) > 0 {
		kindLabel = i18n.T("Partial")
	}
	msg := i18n.F("%s restore: %d file(s) (%s)", kindLabel, restoredFiles, transfer.FormatBytes(restoredBytes))
	if skippedCount > 0 {
		msg += i18n.F(", %d skipped", skippedCount)
	}
	if opts.SuppressDoneStage {
		tracker.SetActivity(msg)
	} else {
		tracker.SetStage(transfer.StageDone, msg)
	}
	return res, nil
}

type relRootSet struct {
	seen      map[string]string
	seenPaths map[string]string
}

func newRelRootSet() *relRootSet {
	return &relRootSet{
		seen:      make(map[string]string),
		seenPaths: make(map[string]string),
	}
}

func (r *relRootSet) AddRel(rel string) {
	slash := strings.Trim(strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/"), "/")
	if slash == "" {
		return
	}
	if _, exists := r.seenPaths[strings.ToLower(slash)]; !exists {
		r.seenPaths[strings.ToLower(slash)] = slash
	}
	seg := slash
	if idx := strings.IndexByte(slash, '/'); idx >= 0 {
		seg = strings.TrimSpace(slash[:idx])
	}
	if seg == "" || seg == "." || seg == ".." {
		return
	}
	low := strings.ToLower(seg)
	if _, exists := r.seen[low]; !exists {
		r.seen[low] = seg
	}
}

func (r *relRootSet) Len() int {
	return len(r.seen)
}

func (r *relRootSet) List() []string {
	if len(r.seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(r.seen))
	for _, v := range r.seen {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func (r *relRootSet) Paths() []string {
	if len(r.seenPaths) == 0 {
		return nil
	}
	out := make([]string, 0, len(r.seenPaths))
	for _, v := range r.seenPaths {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func downloadRestoreExtras(
	ctx context.Context,
	absDest string,
	target string,
	archName string,
	extractedRoots []string,
	extractedPaths []string,
	opts RestoreOptions,
	tracker *transfer.Tracker,
) (int, int64) {
	if ctx.Err() != nil || (!opts.IncludeCovers && !opts.IncludeOST) {
		return 0, 0
	}
	archBase := strings.TrimSpace(archName)
	if archBase == "" {
		_, archBase = SplitRemoteParent(target)
	}
	cleanArch := catalog.ExtractCleanAnimeName(archBase)

	var roots []string
	hintsByRoot := make(map[string][]string)
	if len(extractedRoots) > 0 {
		roots = append(roots, extractedRoots...)
		for _, r := range extractedRoots {
			h := []string{r, catalog.ExtractCleanAnimeName(r)}
			if len(extractedRoots) == 1 && cleanArch != "" {
				h = append(h, cleanArch, archBase)
			}
			hintsByRoot[r] = h
		}
	} else if cleanArch != "" {
		root := paths.SafeName(cleanArch)
		if root != "" {
			roots = []string{root}
			hintsByRoot[root] = []string{cleanArch, archBase}
		}
	}
	if len(roots) == 0 {
		return 0, 0
	}

	return downloadPlanExtrasLocal(ctx, absDest, roots, hintsByRoot, extractedPaths, opts.Client, opts.Catalog, opts.IncludeCovers, opts.IncludeOST, opts.OSTFormat, opts.Threads, tracker)
}

func downloadPlanExtrasLocal(
	ctx context.Context,
	absDest string,
	roots []string,
	hintsByRoot map[string][]string,
	itemPaths []string,
	client *anitsu.Client,
	cat []catalog.Entry,
	includeCovers bool,
	includeOST bool,
	ostFormat string,
	threads int,
	tracker *transfer.Tracker,
) (int, int64) {
	if ctx.Err() != nil || (!includeCovers && !includeOST) || len(roots) == 0 {
		return 0, 0
	}

	if tracker != nil {
		tracker.SetActivity(i18n.T("Looking for covers and OSTs of the restored anime…"))
	}
	extrasPlan := transfer.AttachExtrasForRoots(ctx, paths.Plan{}, roots, hintsByRoot, transfer.PlanExtrasOptions{
		Client:        client,
		Catalog:       cat,
		ItemPaths:     itemPaths,
		Dest:          absDest,
		IncludeCovers: includeCovers,
		IncludeOST:    includeOST,
		OSTFormat:     ostFormat,
		OnStatus: func(s string) {
			if tracker != nil {
				tracker.SetActivity(s)
			}
		},
		OnMissing: transfer.WarnOfOST(tracker),
	})
	if len(extrasPlan.Items) == 0 {
		return 0, 0
	}

	filtered := paths.Plan{CommonDirName: extrasPlan.CommonDirName}
	for _, it := range extrasPlan.Items {
		dest, jerr := crypto.SafeJoinExtract(absDest, it.RelPath)
		if jerr != nil {
			continue
		}
		if info, serr := os.Stat(dest); serr == nil && !info.IsDir() && info.Size() > 0 && (it.Size <= 0 || info.Size() == it.Size) {
			continue
		}
		filtered.Items = append(filtered.Items, it)
	}
	if len(filtered.Items) == 0 {
		return 0, 0
	}

	if tracker != nil {
		tracker.SetActivity(i18n.F("Downloading %d cover/OST file(s)…", len(filtered.Items)))
	}
	dlTracker := transfer.NewTracker(i18n.T("Cover/OST"), nil)
	if err := transfer.DownloadLocal(ctx, client, filtered, transfer.LocalDownloadOptions{
		DestDir:     absDest,
		Threads:     threads,
		Concurrency: 3,
		Tracker:     dlTracker,
		WhatFits:    true,
	}); err != nil && ctx.Err() == nil && tracker != nil {
		tracker.Warn(i18n.F("Cover/OST in part: %s", err))
	}

	var extraFiles int
	var extraBytes int64
	for _, it := range filtered.Items {
		dest, jerr := crypto.SafeJoinExtract(absDest, it.RelPath)
		if jerr != nil {
			continue
		}
		if info, serr := os.Stat(dest); serr == nil && !info.IsDir() && info.Size() > 0 {
			extraFiles++
			extraBytes += info.Size()
		}
	}
	return extraFiles, extraBytes
}

// compareReadOrder sorts entries by where they are in the container's files.
func compareReadOrder(a, b crypto.TarEntryMeta) int {
	return cmp.Or(cmp.Compare(a.Part, b.Part), cmp.Compare(a.DataOffset, b.DataOffset))
}

func coalesceRuns(entries []crypto.TarEntryMeta, maxGap int64) [][]crypto.TarEntryMeta {
	if len(entries) == 0 {
		return nil
	}
	var runs [][]crypto.TarEntryMeta
	cur := []crypto.TarEntryMeta{entries[0]}
	curEnd := entries[0].DataOffset + entries[0].Size

	for i := 1; i < len(entries); i++ {
		e := entries[i]
		gap := e.DataOffset - curEnd
		if e.Part == cur[0].Part && gap >= 0 && gap <= maxGap {
			cur = append(cur, e)
			if end := e.DataOffset + e.Size; end > curEnd {
				curEnd = end
			}
		} else {
			runs = append(runs, cur)
			cur = []crypto.TarEntryMeta{e}
			curEnd = e.DataOffset + e.Size
		}
	}
	runs = append(runs, cur)
	return runs
}

func writeEmptyEntry(absDest, outRel string, e crypto.TarEntryMeta) error {
	dest, err := crypto.SafeJoinExtract(absDest, outRel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if !e.ModTime.IsZero() {
		_ = os.Chtimes(dest, e.ModTime, e.ModTime)
	}
	return nil
}

type progressPauseReader struct {
	ctx     context.Context
	src     io.Reader
	tracker *transfer.Tracker
}

func (p *progressPauseReader) Read(buf []byte) (int, error) {
	if p.ctx.Err() != nil {
		return 0, p.ctx.Err()
	}
	if p.tracker != nil && !p.tracker.WaitIfPaused(p.ctx.Done()) {
		return 0, context.Canceled
	}
	n, err := p.src.Read(buf)
	if n > 0 && p.tracker != nil {
		p.tracker.AddBytes(int64(n))
	}
	return n, err
}

// RemoteInspectOptions configures ffprobe/native inspection of encrypted
// .tar.enc entries or unencrypted rclone remote media files via random-access range reads.
type RemoteInspectOptions struct {
	Password    string
	Index       *ArchiveIndex
	KnownSize   int64
	FFprobeBin  string
	RcloneBin   string
	RcloneFlags []string
}

// Probe block sizes for media read through an `rclone serve` daemon in
// inspect mode, whose chunk reads start at 1 MiB (buildServeHTTPArgs). A
// block of a .tar.enc entry costs up to 2 AES blocks more ciphertext than
// plaintext (the IV before it and the partial blocks at its ends), so a full
// 1 MiB block spilled 32 bytes into a second, sequential 2 MiB chunk request
// for every block; 32 bytes less keeps each read within one chunk.
const (
	plainProbeBlockSize     = inspect.ProbeBlockSize
	encryptedProbeBlockSize = inspect.ProbeBlockSize - 2*crypto.AESBlockSize
)

func inspectReaderAtMedia(ctx context.Context, ra io.ReaderAt, targetPath string, totalSize, blockSize int64, ffprobeBin string) (inspect.VideoInfo, error) {
	if totalSize <= 0 {
		return inspect.VideoInfo{}, i18n.Errorf("file %q is empty, or its size is unknown", targetPath)
	}
	probeCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	// Wrap raw remote/decrypted reader in a 1 MiB LRU block cache with
	// read-ahead, and fetch the head and tail in parallel right away, so
	// ffprobe never waits on dozens of serial Google Drive round-trips.
	bra, ok := ra.(*inspect.BufferedBlockReaderAt)
	if !ok {
		bra = inspect.NewBufferedBlockReaderAt(ra, totalSize, blockSize, inspect.ProbeCacheBlocks)
	}
	bra.Bind(probeCtx, inspect.ProbeReadAhead)
	inspect.PrefetchProbeWindows(probeCtx, bra, totalSize)

	var probeErr error
	httpURL, closeHTTP, herr := transfer.StartReaderAtHTTPInput(probeCtx, targetPath, bra, totalSize)
	if herr == nil {
		info, perr := inspect.InspectURLWithFFprobe(probeCtx, httpURL, transfer.ResolveFFprobe(ffprobeBin), targetPath, totalSize)
		closeHTTP()
		if perr == nil {
			return info, nil
		}
		probeErr = perr
	} else {
		probeErr = herr
	}

	// Fallback: pure-Go MKV/EBML header parser over the first 512 KiB (usually already in block 0).
	headLen := min(int64(512*1024), totalSize)
	buf := make([]byte, headLen)
	n, rerr := bra.ReadAtContext(ctx, buf, 0)
	if n > 0 {
		if info, merr := inspect.ParseMKVHeader(buf[:n], totalSize); merr == nil {
			info.Target = targetPath
			return info, nil
		}
	}
	if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
		return inspect.VideoInfo{}, rerr
	}
	return inspect.VideoInfo{}, probeErr
}

func pickInspectArchiveEntry(entries []crypto.TarEntryMeta, selector string) (*crypto.TarEntryMeta, inspect.SizeSummary, error) {
	cleanSel := strings.Trim(strings.ReplaceAll(strings.TrimSpace(selector), "\\", "/"), "/")
	var matched []crypto.TarEntryMeta
	if cleanSel == "" {
		matched = FilterEntries(entries, nil)
	} else {
		matched = FilterEntries(entries, []string{cleanSel})
	}
	if len(matched) == 0 {
		if cleanSel == "" {
			return nil, inspect.SizeSummary{}, i18n.Error("empty remote container")
		}
		return nil, inspect.SizeSummary{}, i18n.Errorf("no file matches %q in the container", cleanSel)
	}

	var sum inspect.SizeSummary
	sum.TotalFiles = len(matched)
	var exactIdx = -1
	var firstVideoIdx = -1
	for i, e := range matched {
		sum.TotalBytes += e.Size
		if transfer.IsVideoFile(e.Path) {
			sum.VideoFiles++
			if firstVideoIdx < 0 {
				firstVideoIdx = i
			}
		}
		if cleanSel != "" && strings.EqualFold(strings.Trim(strings.ReplaceAll(e.Path, "\\", "/"), "/"), cleanSel) {
			exactIdx = i
		}
	}

	if exactIdx >= 0 {
		e := matched[exactIdx]
		return &e, sum, nil
	}
	if firstVideoIdx >= 0 {
		e := matched[firstVideoIdx]
		return &e, sum, nil
	}
	if len(matched) == 1 {
		e := matched[0]
		return &e, sum, nil
	}
	return nil, sum, i18n.Errorf("no video found in %q (%d file(s))", nonEmptyArchiveSel(cleanSel), len(matched))
}

func nonEmptyArchiveSel(s string) string {
	if s == "" {
		return i18n.T("(root of the container)")
	}
	return s
}

type archiveEntryReadCloser struct {
	dec io.Reader
	rc  io.Closer
}

func (a *archiveEntryReadCloser) Read(p []byte) (int, error) { return a.dec.Read(p) }
func (a *archiveEntryReadCloser) Close() error               { return a.rc.Close() }

func openArchiveEntryReader(
	ctx context.Context,
	src *RemoteSource,
	km crypto.KeyMaterial,
	dataOffset, size int64,
	tracker *transfer.Tracker,
) (io.ReadCloser, error) {
	if size <= 0 {
		return io.NopCloser(strings.NewReader("")), nil
	}
	cr, err := crypto.CipherRangeForPlain(dataOffset, size)
	if err != nil {
		return nil, err
	}
	rawStream, err := src.OpenRangeStream(ctx, cr.Offset, cr.Length, tracker)
	if err != nil {
		return nil, err
	}
	dec, err := crypto.NewSubrangeDecryptReader(rawStream, km, cr)
	if err != nil {
		_ = rawStream.Close()
		return nil, err
	}
	return &archiveEntryReadCloser{dec: dec, rc: rawStream}, nil
}

// InspectRemoteEntry inspects an encrypted entry (or first video inside a
// folder/archive) inside a .tar.enc container using random-access range
// decryption without downloading the full archive or video payload.
//
// The media probe reads through an Inspect daemon, whose 1 MiB chunks suit
// its 1 MiB blocks. Without a usable index the archive is listed by Peek,
// through its own daemon (usually prewarmed by the remote browser) and disk
// cache, while the Inspect daemon starts.
func InspectRemoteEntry(
	ctx context.Context,
	archiveTarget string,
	selector string,
	opts RemoteInspectOptions,
) (inspect.VideoInfo, *ArchiveIndex, error) {
	if opts.Password == "" {
		return inspect.VideoInfo{}, opts.Index, crypto.ErrEmptyPassword
	}
	knownSize := opts.KnownSize
	if knownSize <= 0 && opts.Index != nil {
		knownSize = opts.Index.CipherSize
	}
	openFile := func(idx *ArchiveIndex, part int) (*RemoteSource, error) {
		f := idx.file(part)
		return openRemoteSourceForMode(ctx, f.Target, opts.RcloneBin, opts.RcloneFlags, f.CipherSize, openModeInspect, serveProbeBytes)
	}
	var (
		idx         = opts.Index
		src         *RemoteSource // the file holding targetEntry
		targetEntry *crypto.TarEntryMeta
		folderSum   inspect.SizeSummary
		err         error
	)
	if idx.usable() {
		targetEntry, folderSum, err = pickInspectArchiveEntry(idx.Entries, selector)
		if err == nil {
			// The probe reads the OpenSSL header, which indexMatchesSource checks.
			if src, err = openFile(idx, targetEntry.Part); err != nil {
				return inspect.VideoInfo{}, idx, err
			}
			if !indexMatchesSource(ctx, src, idx.file(targetEntry.Part)) {
				_ = src.Close()
				err = errContainerChanged
			}
		}
		if cerr := ctx.Err(); cerr != nil {
			return inspect.VideoInfo{}, nil, cerr
		}
		if err != nil {
			// The container was uploaded again or added to since: read it anew.
			// The caller caches the returned index, so its stale one heals.
			idx, knownSize = nil, 0
		}
	}
	if !idx.usable() {
		if src, idx, err = peekWhileOpeningInspect(ctx, archiveTarget, opts, knownSize); err != nil {
			return inspect.VideoInfo{}, idx, err
		}
		targetEntry, folderSum, err = pickInspectArchiveEntry(idx.Entries, selector)
		if err == nil && targetEntry.Part > 0 {
			_ = src.Close()
			src, err = openFile(idx, targetEntry.Part)
		}
		if err != nil {
			if src != nil {
				_ = src.Close()
			}
			return inspect.VideoInfo{}, idx, err
		}
	}
	defer src.Close()
	file := idx.file(targetEntry.Part)

	var raDec *crypto.RandomAccessDecryptor
	if len(file.KeyMat.Key) == 32 && file.PlainSize > 0 && file.CipherSize == src.Size() {
		raDec, err = crypto.NewRandomAccessDecryptorWithKey(src, src.Size(), file.PlainSize, file.KeyMat)
	}
	if raDec == nil || err != nil {
		src.PrefetchPeekWindow(ctx)
		raDec, err = crypto.NewRandomAccessDecryptor(src, src.Size(), opts.Password)
	}
	if err != nil {
		return inspect.VideoInfo{}, idx, err
	}
	ra := inspect.NewSectionContextReaderAt(raDec, targetEntry.DataOffset, targetEntry.Size)
	info, err := inspectReaderAtMedia(ctx, ra, targetEntry.Path, targetEntry.Size, encryptedProbeBlockSize, opts.FFprobeBin)
	if err != nil {
		return inspect.VideoInfo{}, idx, err
	}
	if folderSum.TotalFiles > 1 || (selector == "" && folderSum.TotalFiles > 0) {
		info.FolderTotalBytes = folderSum.TotalBytes
		info.FolderFileCount = folderSum.TotalFiles
		info.FolderVideoCount = folderSum.VideoFiles
	}
	return info, idx, nil
}

// peekWhileOpeningInspect lists archiveTarget through Peek while an Inspect
// source for it opens, and returns both.
func peekWhileOpeningInspect(ctx context.Context, archiveTarget string, opts RemoteInspectOptions, knownSize int64) (*RemoteSource, *ArchiveIndex, error) {
	type opened struct {
		src *RemoteSource
		err error
	}
	openCtx, cancelOpen := context.WithCancel(ctx)
	defer cancelOpen()
	openedCh := make(chan opened, 1)
	go func() {
		src, err := openRemoteSourceForMode(openCtx, archiveTarget, opts.RcloneBin, opts.RcloneFlags, knownSize, openModeInspect, serveProbeBytes)
		openedCh <- opened{src, err}
	}()

	idx, err := Peek(ctx, archiveTarget, PeekOptions{
		Password:    opts.Password,
		RcloneBin:   opts.RcloneBin,
		RcloneFlags: opts.RcloneFlags,
		KnownSize:   knownSize,
	})
	if err != nil {
		cancelOpen()
		if o := <-openedCh; o.src != nil {
			_ = o.src.Close()
		}
		return nil, nil, err
	}
	o := <-openedCh
	if o.err != nil {
		return nil, idx, o.err
	}
	return o.src, idx, nil
}

// InspectRemotePlainFile inspects a standalone non-encrypted remote file on
// an rclone remote using random-access HTTP Range reads via FFprobe/native fallback.
func InspectRemotePlainFile(ctx context.Context, remoteTarget string, opts RemoteInspectOptions) (inspect.VideoInfo, error) {
	src, err := openRemoteSourceForMode(ctx, remoteTarget, opts.RcloneBin, opts.RcloneFlags, opts.KnownSize, openModeInspect, 0)
	if err != nil {
		return inspect.VideoInfo{}, err
	}
	defer src.Close()
	return inspectReaderAtMedia(ctx, src, remoteTarget, src.Size(), plainProbeBlockSize, opts.FFprobeBin)
}
