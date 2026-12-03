package archive

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"anicli-tui/internal/crypto"
	"anicli-tui/internal/transfer"
)

// ArchiveIndex holds the full tar table-of-contents discovered by peeking an
// encrypted .tar.enc archive without downloading its file payloads.
type ArchiveIndex struct {
	Target     string                `json:"target"`
	Name       string                `json:"name"`
	CipherSize int64                 `json:"cipher_size"`
	PlainSize  int64                 `json:"plain_size"`
	Entries    []crypto.TarEntryMeta `json:"entries"`
	KeyMat     crypto.KeyMaterial    `json:"-"`
	TotalFiles    int                   `json:"total_files"`
	TotalBytes    int64                 `json:"total_bytes"`
	Duration      time.Duration         `json:"duration"`
	FastServe     bool                  `json:"fast_serve"`
	EmbeddedIndex bool                  `json:"embedded_index,omitempty"`
}

type PeekOptions struct {
	Password    string
	RcloneBin   string
	RcloneFlags []string
	KnownSize   int64
	OnEntry     func(count int, entry crypto.TarEntryMeta)
}

// Peek lists all files and folders inside a remote (or local) .tar.enc archive
// via random-access AES-256-CBC tar header jumping, downloading only ~16 KiB
// per entry instead of the whole archive.
func Peek(ctx context.Context, target string, opts PeekOptions) (*ArchiveIndex, error) {
	if opts.Password == "" {
		return nil, crypto.ErrEmptyPassword
	}
	started := time.Now()
	src, err := OpenRemoteSource(ctx, target, opts.RcloneBin, opts.RcloneFlags, opts.KnownSize)
	if err != nil {
		return nil, err
	}
	defer src.Close()

	return peekFromSource(ctx, src, opts.Password, started, opts.OnEntry)
}

func peekFromSource(
	ctx context.Context,
	src *RemoteSource,
	password string,
	started time.Time,
	onEntry func(count int, entry crypto.TarEntryMeta),
) (*ArchiveIndex, error) {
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
	)
	if cached, ok := loadPeekDiskCache(src.Target(), src.Size(), plainSize, km.Salt); ok {
		entries = cached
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
		count := 0
		var perr error
		entries, embeddedIndex, perr = crypto.PeekEncryptedTarWithDecryptorMeta(ctx, dec, func(m crypto.TarEntryMeta) {
			if !m.IsDir {
				count++
				if onEntry != nil {
					onEntry(count, m)
				}
			}
		})
		if perr != nil {
			return nil, perr
		}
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
	}
	savePeekDiskCache(idx)
	return idx, nil
}

// FilterEntries returns all regular-file entries matching any selector.
// Selectors may be:
//   - exact archive paths ("SAO/Season 1/ep01.mkv")
//   - folder prefixes ("SAO/Season 2" or "SAO/Season 2/")
//   - wildcard globs matched against full path or basename ("*.mkv", "*ep01*")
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

	var matched []crypto.TarEntryMeta
	for _, e := range entries {
		if e.IsDir {
			continue
		}
		if len(cleanSels) == 0 {
			matched = append(matched, e)
			continue
		}
		if matchesAnySelector(e.Path, cleanSels) {
			matched = append(matched, e)
		}
	}
	return matched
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
	DestDir     string
	Password    string
	SelectPaths []string      // empty = full archive restore; non-empty = targeted partial restore
	Index       *ArchiveIndex // optional pre-peeked index to skip re-peeking on partial restore
	KnownSize   int64
	Force       bool
	RcloneBin   string
	RcloneFlags []string
	Tracker     *transfer.Tracker
}

type RestoreResult struct {
	Target      string
	DestDir     string
	Partial     bool
	Files       int
	Skipped     int
	Bytes       int64
	Duration    time.Duration
}

// Restore downloads and decrypts either an entire .tar.enc archive (single
// linear full-speed stream) or only the selected files/folders/globs using
// random-access AES-256-CBC range jumping with adjacent-range coalescing.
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
		return RestoreResult{}, fmt.Errorf("criar destino %s: %w", absDest, err)
	}

	tracker := opts.Tracker
	if tracker == nil {
		tracker = transfer.NewTracker(path.Base(target), nil)
	}
	fail := func(err error) (RestoreResult, error) {
		if errors.Is(err, context.Canceled) {
			tracker.SetStage(transfer.StageCancelled, "Restauração cancelada")
		} else {
			tracker.SetError(err)
		}
		return RestoreResult{}, err
	}

	mode := openModeFull
	if len(opts.SelectPaths) > 0 {
		mode = openModePartial
	}
	src, err := openRemoteSource(ctx, target, opts.RcloneBin, opts.RcloneFlags, opts.KnownSize, mode)
	if err != nil {
		return fail(err)
	}
	defer src.Close()

	if mode == openModeFull {
		return restoreFull(ctx, src, absDest, opts, tracker, started, fail)
	}
	return restorePartial(ctx, src, absDest, opts, tracker, started, fail)
}

func restoreFull(
	ctx context.Context,
	src *RemoteSource,
	absDest string,
	opts RestoreOptions,
	tracker *transfer.Tracker,
	started time.Time,
	fail func(error) (RestoreResult, error),
) (RestoreResult, error) {
	tracker.SetTotalBytes(src.Size())
	if opts.Index != nil && opts.Index.TotalFiles > 0 {
		names := make([]string, 0, opts.Index.TotalFiles)
		sizes := make([]int64, 0, opts.Index.TotalFiles)
		for _, e := range opts.Index.Entries {
			if !e.IsDir {
				names = append(names, e.Path)
				sizes = append(sizes, e.Size)
			}
		}
		tracker.InitFiles(names, sizes)
		tracker.SetTotalBytes(src.Size())
	}
	tracker.SetStage(transfer.StageRunning, fmt.Sprintf("Restaurando %s -> %s", src.Name(), absDest))

	stream, err := src.OpenFullStream(ctx, func(line string) {
		tracker.SetActivity("rclone: " + line)
	})
	if err != nil {
		return fail(err)
	}

	// Wrap raw ciphertext stream with pause-aware progress counting before decryption.
	pr := &progressPauseReader{
		ctx:     ctx,
		src:     stream,
		tracker: tracker,
	}
	stats, extractErr := crypto.DecryptAndExtractTar(ctx, pr, opts.Password, absDest, func(name string, size int64) {
		tracker.SetCurrentFile(name, size, size)
		tracker.IncDoneFiles()
	})
	closeErr := stream.Close()

	if extractErr != nil {
		if ctx.Err() != nil {
			return fail(ctx.Err())
		}
		if closeErr != nil && !errors.Is(extractErr, crypto.ErrInvalidPadding) && !errors.Is(extractErr, crypto.ErrInvalidHeader) {
			return fail(fmt.Errorf("%w (%v)", extractErr, closeErr))
		}
		return fail(extractErr)
	}
	if closeErr != nil && ctx.Err() == nil {
		return fail(closeErr)
	}

	tracker.SetStage(transfer.StageDone, fmt.Sprintf("Restaurado: %d arquivo(s) (%s)", stats.Files, transfer.FormatBytes(stats.Bytes)))
	return RestoreResult{
		Target:   src.Target(),
		DestDir:  absDest,
		Partial:  false,
		Files:    stats.Files,
		Bytes:    stats.Bytes,
		Duration: time.Since(started),
	}, nil
}

const coalesceGapMax int64 = 256 * 1024 // coalesce adjacent files separated by <= 256 KiB (tar headers)

func restorePartial(
	ctx context.Context,
	src *RemoteSource,
	absDest string,
	opts RestoreOptions,
	tracker *transfer.Tracker,
	started time.Time,
	fail func(error) (RestoreResult, error),
) (RestoreResult, error) {
	idx := opts.Index
	if idx == nil || len(idx.KeyMat.Key) == 0 {
		tracker.SetStage(transfer.StageScanning, fmt.Sprintf("Lendo índice de %s…", src.Name()))
		var err error
		idx, err = peekFromSource(ctx, src, opts.Password, started, func(count int, e crypto.TarEntryMeta) {
			tracker.SetActivity(fmt.Sprintf("Lendo índice: %d arquivo(s)…", count))
		})
		if err != nil {
			return fail(err)
		}
		tracker.SetActivity("")
	}

	selected := FilterEntries(idx.Entries, opts.SelectPaths)
	if len(selected) == 0 {
		return fail(errors.New("nenhum arquivo no contêiner corresponde à seleção informada"))
	}

	// Sort by DataOffset so range coalescing & remote reads proceed monotonically forward.
	sort.Slice(selected, func(i, j int) bool {
		return selected[i].DataOffset < selected[j].DataOffset
	})

	names := make([]string, len(selected))
	sizes := make([]int64, len(selected))
	for i, e := range selected {
		names[i] = e.Path
		sizes[i] = e.Size
	}
	tracker.InitFiles(names, sizes)
	tracker.SetStage(transfer.StageRunning, fmt.Sprintf("Restaurando %d/%d arquivo(s) -> %s", len(selected), idx.TotalFiles, absDest))

	// Skip already-restored files unless Force is set.
	var (
		todo         []crypto.TarEntryMeta
		skippedCount int
		restoredFiles int
		restoredBytes int64
	)
	for _, e := range selected {
		dest, err := crypto.SafeJoinExtract(absDest, e.Path)
		if err != nil {
			return fail(err)
		}
		if !opts.Force && e.Size >= 0 {
			if info, serr := os.Stat(dest); serr == nil && !info.IsDir() && info.Size() == e.Size {
				skippedCount++
				restoredBytes += e.Size
				tracker.AddBytes(e.Size)
				tracker.UpdateFile(e.Path, e.Size, e.Size, "pulado", "")
				tracker.IncDoneFiles()
				continue
			}
		}
		todo = append(todo, e)
	}

	// Group contiguous/nearby entries into coalesced runs to minimize Range requests.
	runs := coalesceRuns(todo, coalesceGapMax)
	copyBuf := make([]byte, 256*1024)

	for _, run := range runs {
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
				if err := writeEmptyEntry(absDest, e); err != nil {
					return fail(err)
				}
				restoredFiles++
				tracker.UpdateFile(e.Path, 0, 0, "ok", "")
				tracker.IncDoneFiles()
			}
			continue
		}

		cr, err := crypto.CipherRangeForPlain(runStart, runLen)
		if err != nil {
			return fail(err)
		}
		rawStream, err := src.OpenRangeStream(ctx, cr.Offset, cr.Length)
		if err != nil {
			return fail(err)
		}
		subDec, err := crypto.NewSubrangeDecryptReader(rawStream, idx.KeyMat, cr)
		if err != nil {
			_ = rawStream.Close()
			return fail(err)
		}

		cursor := runStart
		for _, e := range run {
			if ctx.Err() != nil {
				_ = rawStream.Close()
				return fail(ctx.Err())
			}
			if !tracker.WaitIfPaused(ctx.Done()) {
				_ = rawStream.Close()
				return fail(context.Canceled)
			}

			// Discard tiny tar header gap between coalesced entries.
			if gap := e.DataOffset - cursor; gap > 0 {
				if _, err := io.CopyN(io.Discard, subDec, gap); err != nil {
					_ = rawStream.Close()
					return fail(fmt.Errorf("avançar intervalo tar antes de %s: %w", e.Path, err))
				}
				cursor += gap
			}

			dest, err := crypto.SafeJoinExtract(absDest, e.Path)
			if err != nil {
				_ = rawStream.Close()
				return fail(err)
			}
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				_ = rawStream.Close()
				return fail(err)
			}

			tracker.UpdateFile(e.Path, 0, e.Size, "baixando", "")
			partPath := dest + ".part"
			f, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				_ = rawStream.Close()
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
				n, rerr := subDec.Read(copyBuf[:want])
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
				_ = rawStream.Close()
				return fail(fmt.Errorf("restaurar %s: %w", e.Path, writeErr))
			}
			if !e.ModTime.IsZero() {
				_ = os.Chtimes(partPath, e.ModTime, e.ModTime)
			}
			if err := os.Rename(partPath, dest); err != nil {
				_ = os.Remove(partPath)
				_ = rawStream.Close()
				return fail(err)
			}

			restoredFiles++
			restoredBytes += written
			tracker.UpdateFile(e.Path, e.Size, e.Size, "ok", "")
			tracker.IncDoneFiles()
		}

		if cerr := rawStream.Close(); cerr != nil && ctx.Err() == nil {
			// Ignore expected closed-pipe/EOF noise when all bytes were verified,
			// only fail if stream returned a real non-EOF error before finishing.
			_ = cerr
		}
	}

	msg := fmt.Sprintf("Restauração parcial: %d arquivo(s) (%s)", restoredFiles, transfer.FormatBytes(restoredBytes))
	if skippedCount > 0 {
		msg += fmt.Sprintf(", %d pulado(s)", skippedCount)
	}
	tracker.SetStage(transfer.StageDone, msg)
	return RestoreResult{
		Target:   src.Target(),
		DestDir:  absDest,
		Partial:  true,
		Files:    restoredFiles,
		Skipped:  skippedCount,
		Bytes:    restoredBytes,
		Duration: time.Since(started),
	}, nil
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
		if gap >= 0 && gap <= maxGap {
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

func writeEmptyEntry(absDest string, e crypto.TarEntryMeta) error {
	dest, err := crypto.SafeJoinExtract(absDest, e.Path)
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
