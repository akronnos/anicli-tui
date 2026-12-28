package transfer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/paths"
)

type LocalDownloadOptions struct {
	DestDir     string
	Threads     int // parallel HTTP Range connections per file
	Concurrency int // simultaneous files
	MinPartSize int64
	Force       bool
	Reencode    ReencodeOptions
	Tracker     *Tracker
	// WhatFits gets the files that fit when not all of them do. Without it,
	// nothing is downloaded then.
	WhatFits bool
	// Beside has the files be some of those of a larger job. Tracker knows
	// them already, and whoever runs the job tells how it goes and ends.
	Beside bool
}

type partSegment struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
	Done  int64 `json:"done"`

	// In memory only. claimed is Done plus the write in progress: a split
	// never hands out bytes below it. owned marks a segment a worker is on.
	claimed int64
	owned   bool
}

type partState struct {
	Total    int64         `json:"total"`
	Segments []partSegment `json:"segments"`
}

// DownloadLocal downloads all items in plan under opts.DestDir preserving the
// LCA directory structure. Uses concurrent file workers + multi-connection HTTP
// Range writing directly via File.WriteAt into a single `.part` file (zero
// post-download concatenation overhead) with crash-safe resume.
func DownloadLocal(ctx context.Context, client *anitsu.Client, plan paths.Plan, opts LocalDownloadOptions) error {
	if len(plan.Items) == 0 {
		return i18n.Error("no file to download")
	}
	if opts.Reencode.Enabled {
		if _, err := ResolveFFmpeg(opts.Reencode.Bin); err != nil {
			return err
		}
	}
	if opts.Threads < 1 {
		opts.Threads = 4
	}
	if opts.Concurrency < 1 {
		opts.Concurrency = 3
	}
	if opts.MinPartSize <= 0 {
		opts.MinPartSize = 4 * 1024 * 1024 // 4 MiB minimum per range worker
	}

	tracker := opts.Tracker
	if tracker == nil {
		tracker = NewTracker(i18n.T("Local download"), nil)
	}

	// Limit concurrent FFmpeg processes to 1 so parallel downloads keep running
	// at full network speed without saturating CPU/RAM during transcoding.
	encodeSem := make(chan struct{}, 1)

	names := make([]string, len(plan.Items))
	sizes := make([]int64, len(plan.Items))
	for i, it := range plan.Items {
		names[i] = it.RelPath
		sizes[i] = it.Size
	}
	var videos, others atomic.Int64 // what is left to re-encode, and to write
	if opts.Reencode.Enabled {
		opts.Reencode = opts.Reencode.WatchRest(opts.DestDir, tracker, func() (int64, int64) { return videos.Load(), others.Load() })
	}
	left := func(it paths.PlannedItem) *atomic.Int64 {
		dest := paths.LocalPath(opts.DestDir, it.RelPath)
		switch video := opts.Reencode.Enabled && IsVideoFile(dest); {
		case it.IsDir || it.IsCover:
			return nil
		case !opts.Force && LocalCopyExists(dest, it.Size, opts.Reencode):
			if info, err := os.Stat(ReencodeOutputLocalPath(dest)); video && err == nil && info.Size() != it.Size {
				opts.Reencode.Shrink.Add(it.Size, info.Size())
			}
			return nil
		case video:
			return &videos
		}
		return &others
	}
	queued := make([]job, len(plan.Items))
	for i, it := range plan.Items {
		queued[i] = job{it, left(it)}
		if n := queued[i].left; n != nil {
			n.Add(it.Size)
		}
	}
	if !opts.Beside {
		tracker.InitFiles(names, sizes)
	}
	if !opts.WhatFits {
		if err := CheckRoom(opts.DestDir, opts.Needs(plan)); err != nil {
			var full *NoRoomError
			if errors.As(err, &full) { // that has only half of what is expected of videos
				full.Need += opts.Reencode.Shrink.Least(videos.Load())
			}
			tracker.SetError(err)
			return err
		}
	}
	gate := roomGate{dir: opts.DestDir}
	if !opts.Beside {
		tracker.SetStage(StageRunning, i18n.F("Downloading %d file(s) to %s", len(plan.Items), opts.DestDir))
	}

	jobs := make(chan job)
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)

	workers := opts.Concurrency
	if opts.Reencode.Enabled {
		if totalRAM := systemTotalRAMBytes(); totalRAM > 0 && totalRAM <= 5<<30 && workers > 1 {
			workers = 1
		}
	}
	if workers > len(plan.Items) {
		workers = len(plan.Items)
	}

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				if ctx.Err() != nil {
					return
				}
				if !tracker.WaitIfPaused(ctx.Done()) {
					return
				}
				begin := func(dest string, size int64) error {
					if err := gate.enter(ctx, j.item.RelPath, Writing{Part: dest + ".part", Size: size}); err != nil {
						return err
					}
					if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
						return i18n.Errorf("create folder %s: %w", filepath.Dir(dest), err)
					}
					return nil
				}
				err := downloadSingleItem(ctx, client, j.item, opts, begin, encodeSem, tracker)
				gate.leave(j.item.RelPath)
				if j.left != nil {
					j.left.Add(-j.item.Size)
				}
				if err != nil {
					if errors.Is(err, context.Canceled) {
						tracker.UpdateFile(j.item.RelPath, -1, j.item.Size, "cancelled", "")
					} else {
						tracker.UpdateFile(j.item.RelPath, -1, j.item.Size, "error", err.Error())
					}
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					continue
				}
				tracker.IncDoneFiles()
			}
		}()
	}

sendLoop:
	for _, j := range queued {
		select {
		case <-ctx.Done():
			break sendLoop
		case jobs <- j:
		}
	}
	close(jobs)
	wg.Wait()

	if opts.Beside {
		if err := ctx.Err(); err != nil {
			return err
		}
		return firstErr
	}
	if firstErr != nil {
		firstErr = noRoomFor(firstErr, tracker, opts.Reencode.Shrink)
		if errors.Is(firstErr, context.Canceled) {
			tracker.SetStage(StageCancelled, i18n.T("Download cancelled"))
		} else {
			tracker.SetError(firstErr)
		}
		return firstErr
	}
	if ctx.Err() != nil {
		tracker.SetStage(StageCancelled, i18n.T("Download cancelled"))
		return ctx.Err()
	}
	tracker.SetStage(StageDone, i18n.F("Download done (%d file(s))", len(plan.Items)))
	return nil
}

// job is an item of a download, and what counts it until it is there, if
// anything does.
type job struct {
	item paths.PlannedItem
	left *atomic.Int64
}

// downloadSingleItem calls begin before it writes a file, with how large that
// gets, or 0 if it isn't known: begin waits until there is room for it, and
// makes its folder. As that may have to wait for others to end, nobody does it
// while it holds encodeSem, which they may be waiting for.
func downloadSingleItem(
	ctx context.Context,
	client *anitsu.Client,
	item paths.PlannedItem,
	opts LocalDownloadOptions,
	begin func(dest string, size int64) error,
	encodeSem chan struct{},
	tracker *Tracker,
) error {
	dest := paths.LocalPath(opts.DestDir, item.RelPath)

	// Explicit empty directory created via custom layout / mkdir:.
	if item.IsDir {
		if err := os.MkdirAll(dest, 0o755); err != nil {
			return i18n.Errorf("create folder %s: %w", dest, err)
		}
		tracker.UpdateFile(item.RelPath, 0, 0, "ok", "")
		return nil
	}

	// Cover image already fetched in memory.
	if item.IsCover {
		size := int64(len(item.CoverData))
		if dir := filepath.Dir(dest); !opts.Force && (HasCover(dir) || songsCovered(dir)) {
			tracker.AddPresent(size)
			tracker.UpdateFile(item.RelPath, size, size, "skipped", "")
			return nil
		}
		if err := begin(dest, 0); err != nil {
			return err
		}
		tracker.UpdateFile(item.RelPath, 0, size, "running", "")
		if err := os.WriteFile(dest, item.CoverData, 0o644); err != nil {
			_ = os.Remove(dest) // half a cover would stay for good
			return err
		}
		tracker.AddBytes(size)
		tracker.UpdateFile(item.RelPath, size, size, "ok", "")
		return nil
	}

	// Local source item (e.g. consolidated alongside Anitsu/remote downloads).
	if item.LocalPath != "" {
		return consolidateLocalSingleItem(ctx, item, dest, opts, begin, encodeSem, tracker)
	}

	// Determine exact size & Range capability if unknown.
	total := item.Size
	partialOK := true
	if total <= 0 {
		pr, err := client.Probe(ctx, item.RemotePath)
		if err != nil {
			return fmt.Errorf("probe %s: %w", item.RelPath, err)
		}
		total = pr.Total
		partialOK = pr.Partial
	}

	reencodeVideo := opts.Reencode.Enabled && IsVideoFile(dest)
	if !reencodeVideo {
		// Skip already completed file unless Force is set.
		if !opts.Force && total > 0 {
			if info, err := os.Stat(dest); err == nil && info.Size() == total {
				tracker.AddPresent(total)
				tracker.UpdateFile(item.RelPath, total, total, "skipped", "")
				return nil
			}
		}

		if err := begin(dest, total); err != nil {
			return err
		}
		tracker.UpdateFile(item.RelPath, 0, total, "running", "")
		if err := fetchRemoteFileToPath(ctx, client, item.RemotePath, item.RelPath, dest, total, partialOK, opts, tracker); err != nil {
			return err
		}
		tracker.UpdateFile(item.RelPath, total, total, "ok", "")
		return nil
	}

	finalDest := ReencodeOutputLocalPath(dest)
	finalRel := ReencodeOutputRelPath(item.RelPath)
	rawPath := finalDest + ".src"
	least := opts.Reencode.Shrink.Least(total)
	_, hasSrc := os.Stat(rawPath)
	_, hasSrcPart := os.Stat(rawPath + ".part")

	// Skip if an already re-encoded output exists cleanly (unless --force).
	if !opts.Force && hasSrc != nil && hasSrcPart != nil {
		if info, err := os.Stat(finalDest); err == nil && info.Size() > 0 && (total <= 0 || info.Size() != total) {
			tracker.AddPresent(total)
			tracker.UpdateFile(item.RelPath, total, total, "skipped", "")
			return nil
		}
	}

	// If the exact original file is already on disk, transcode it in place cleanly.
	encodeInput := rawPath
	removeInputAfter := true
	if !opts.Force && total > 0 && hasSrc != nil && hasSrcPart != nil {
		if info, err := os.Stat(dest); err == nil && info.Size() == total {
			tracker.AddPresent(total)
			encodeInput = dest
			removeInputAfter = dest != finalDest
		}
	}

	// If raw isn't already on disk and loopback HTTP input is enabled, skip writing
	// a multi-GB .src file to disk by inspecting & transcoding directly over localhost HTTP.
	if encodeInput == rawPath && opts.Reencode.HTTPInput && hasSrc != nil && hasSrcPart != nil {
		if httpURL, closeHTTP, herr := StartRemoteHTTPInput(ctx, client, item.RemotePath, total); herr == nil {
			dec := ReencodeDecision{EffectiveOpts: opts.Reencode.withDefaults()}
			if opts.Reencode.HasSkipRules() {
				info, ierr := inspect.InspectRemoteFile(ctx, client, item.RemotePath, total)
				dec = DecideReencodeFromInfo(info, ierr, opts.Reencode)
				if dec.DetectedCodec == "" {
					if uinfo, uerr := inspect.InspectURLWithFFprobe(ctx, httpURL, siblingFFprobe(opts.Reencode.Bin), item.RelPath, total); uerr == nil {
						dec = DecideReencodeFromInfo(uinfo, nil, opts.Reencode)
					}
				}
			}
			if dec.SkipAll {
				closeHTTP()
				if err := begin(dest, total); err != nil {
					return err
				}
				tracker.UpdateFile(item.RelPath, 0, total, "running", "")
				if err := fetchRemoteFileToPath(ctx, client, item.RemotePath, item.RelPath, dest, total, partialOK, opts, tracker); err != nil {
					return err
				}
				codecTag := FormatSkippedCodecsSummary([]string{dec.DetectedCodec}, opts.Reencode)
				tracker.SetActivity(i18n.F("ffmpeg: skipped (%s is %s)", paths.SafeName(filepath.Base(dest)), codecTag))
				tracker.UpdateFile(item.RelPath, total, total, "ok", "")
				return nil
			}

			if err := begin(finalDest, least); err != nil {
				closeHTTP()
				return err
			}
			select {
			case encodeSem <- struct{}{}:
			case <-ctx.Done():
				closeHTTP()
				return ctx.Err()
			}
			if !tracker.WaitIfPaused(ctx.Done()) {
				<-encodeSem
				closeHTTP()
				return context.Canceled
			}

			tracker.UpdateFile(item.RelPath, 0, total, "re-enc", "")
			tmpOut := finalDest + ".reenc.mkv"
			rerr := ReencodeFile(ctx, httpURL, tmpOut, dec.EffectiveOpts, tracker, finalRel)
			<-encodeSem
			closeHTTP()
			if rerr == nil {
				if err := os.Rename(tmpOut, finalDest); err != nil {
					_ = os.Remove(tmpOut)
					return i18n.Errorf("move re-encoded video %s: %w", finalRel, err)
				}
				tracker.AddUntimed(total)
				tracker.UpdateFile(item.RelPath, total, total, "ok", "")
				return nil
			}
			_ = os.Remove(tmpOut)
			if ctx.Err() != nil || isFFmpegNoSpaceError(rerr, rerr.Error()) {
				return rerr
			}
			tracker.SetActivity(i18n.T("ffmpeg: HTTP input failed, downloading a temporary file..."))
		}
	}

	if encodeInput == rawPath {
		if info, err := os.Stat(rawPath); err == nil && total > 0 && info.Size() == total {
			tracker.AddPresent(total)
		} else {
			if err := begin(rawPath, total+least); err != nil {
				return err
			}
			tracker.UpdateFile(item.RelPath, 0, total, "running", "")
			if err := fetchRemoteFileToPath(ctx, client, item.RemotePath, item.RelPath, rawPath, total, partialOK, opts, tracker); err != nil {
				return err
			}
		}
	}

	dec := DecideLocalReencode(ctx, encodeInput, opts.Reencode)
	if dec.SkipAll {
		// The source is already on disk here (downloaded to rawPath above, or the
		// exact original at dest), so skipping only means keeping it in place.
		// Going back to the network (as this branch once did) downloaded the
		// whole video a second time and left the multi-GB .src file behind.
		if encodeInput == rawPath {
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return err
			}
			if err := os.Rename(rawPath, dest); err != nil {
				return i18n.Errorf("move video %s: %w", item.RelPath, err)
			}
		}
		codecTag := FormatSkippedCodecsSummary([]string{dec.DetectedCodec}, opts.Reencode)
		tracker.SetActivity(i18n.F("ffmpeg: skipped (%s is %s)", paths.SafeName(filepath.Base(dest)), codecTag))
		status := "ok"
		if encodeInput == dest {
			status = "skipped"
		}
		tracker.UpdateFile(item.RelPath, total, total, status, "")
		return nil
	}

	select {
	case encodeSem <- struct{}{}:
		defer func() { <-encodeSem }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if !tracker.WaitIfPaused(ctx.Done()) {
		return context.Canceled
	}

	tracker.UpdateFile(item.RelPath, total, total, "re-enc", "")
	tmpOut := finalDest + ".reenc.mkv"
	if err := ReencodeFile(ctx, encodeInput, tmpOut, dec.EffectiveOpts, tracker, finalRel); err != nil {
		_ = os.Remove(tmpOut)
		return err
	}
	if err := os.Rename(tmpOut, finalDest); err != nil {
		_ = os.Remove(tmpOut)
		return i18n.Errorf("move re-encoded video %s: %w", finalRel, err)
	}
	if removeInputAfter {
		_ = os.Remove(encodeInput)
	}
	tracker.UpdateFile(item.RelPath, total, total, "ok", "")
	return nil
}

func consolidateLocalSingleItem(
	ctx context.Context,
	item paths.PlannedItem,
	dest string,
	opts LocalDownloadOptions,
	begin func(dest string, size int64) error,
	encodeSem chan struct{},
	tracker *Tracker,
) error {
	st, err := os.Stat(item.LocalPath)
	if err != nil {
		return i18n.Errorf("read local file %s: %w", item.RelPath, err)
	}
	total := st.Size()
	sameSrcDst := pathsAreSameFile(item.LocalPath, dest)

	reencodeVideo := opts.Reencode.Enabled && IsVideoFile(dest)
	if !reencodeVideo {
		if sameSrcDst || (!opts.Force && total > 0 && sameSizeFile(dest, total)) {
			tracker.AddPresent(total)
			tracker.UpdateFile(item.RelPath, total, total, "skipped", "")
			return nil
		}
		if err := begin(dest, total); err != nil {
			return err
		}
		tracker.UpdateFile(item.RelPath, 0, total, "copying", "")
		if err := copyFileAtomic(ctx, item.LocalPath, dest, tracker); err != nil {
			return err
		}
		tracker.UpdateFile(item.RelPath, total, total, "ok", "")
		return nil
	}

	finalDest := ReencodeOutputLocalPath(dest)
	finalRel := ReencodeOutputRelPath(item.RelPath)
	dec := DecideLocalReencode(ctx, item.LocalPath, opts.Reencode)
	if dec.SkipAll {
		codecTag := FormatSkippedCodecsSummary([]string{dec.DetectedCodec}, opts.Reencode)
		tracker.SetActivity(i18n.F("ffmpeg: skipped (%s is %s)", paths.SafeName(filepath.Base(dest)), codecTag))
		if sameSrcDst || (!opts.Force && total > 0 && sameSizeFile(dest, total)) {
			tracker.AddPresent(total)
			tracker.UpdateFile(item.RelPath, total, total, "skipped", "")
			return nil
		}
		if err := begin(dest, total); err != nil {
			return err
		}
		tracker.UpdateFile(item.RelPath, 0, total, "copying", "")
		if err := copyFileAtomic(ctx, item.LocalPath, dest, tracker); err != nil {
			return err
		}
		tracker.UpdateFile(item.RelPath, total, total, "ok", "")
		return nil
	}

	if !opts.Force && !pathsAreSameFile(item.LocalPath, finalDest) && sameNonZeroDifferentSize(finalDest, total) {
		tracker.AddPresent(total)
		tracker.UpdateFile(item.RelPath, total, total, "skipped", "")
		return nil
	}

	if err := begin(finalDest, opts.Reencode.Shrink.Least(total)); err != nil {
		return err
	}
	select {
	case encodeSem <- struct{}{}:
		defer func() { <-encodeSem }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if !tracker.WaitIfPaused(ctx.Done()) {
		return context.Canceled
	}

	tracker.UpdateFile(item.RelPath, 0, total, "re-enc", "")
	tmpOut := finalDest + ".reenc.mkv"
	if err := ReencodeFile(ctx, item.LocalPath, tmpOut, dec.EffectiveOpts, tracker, finalRel); err != nil {
		_ = os.Remove(tmpOut)
		return err
	}
	if err := os.Rename(tmpOut, finalDest); err != nil {
		_ = os.Remove(tmpOut)
		return i18n.Errorf("move re-encoded video %s: %w", finalRel, err)
	}
	tracker.AddLocal(total)
	tracker.UpdateFile(item.RelPath, total, total, "ok", "")
	return nil
}

func pathsAreSameFile(a, b string) bool {
	ca, ea := filepath.Abs(a)
	cb, eb := filepath.Abs(b)
	if ea == nil && eb == nil && ca == cb {
		return true
	}
	sa, ea := os.Stat(a)
	sb, eb := os.Stat(b)
	return ea == nil && eb == nil && os.SameFile(sa, sb)
}

// LocalCopyExists reports whether dest already holds a copy of a size-byte
// file, by the rules DownloadLocal skips local items with (unless forced): a
// file of the same size, or, with re-encoding on, the re-encoded .mkv of a
// video.
func LocalCopyExists(dest string, size int64, reencode ReencodeOptions) bool {
	if size > 0 && sameSizeFile(dest, size) {
		return true
	}
	if reencode.Enabled && IsVideoFile(dest) {
		return sameNonZeroDifferentSize(ReencodeOutputLocalPath(dest), size)
	}
	return false
}

func sameSizeFile(p string, want int64) bool {
	info, err := os.Stat(p)
	return err == nil && info.Size() == want
}

func sameNonZeroDifferentSize(p string, rawSize int64) bool {
	info, err := os.Stat(p)
	return err == nil && info.Size() > 0 && (rawSize <= 0 || info.Size() != rawSize)
}

func copyFileAtomic(ctx context.Context, src, dst string, tracker *Tracker) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	part := dst + ".part"
	out, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	buf := make([]byte, 256*1024)
	var copyErr error
	for {
		if ctx.Err() != nil {
			copyErr = ctx.Err()
			break
		}
		if tracker != nil && !tracker.WaitIfPaused(ctx.Done()) {
			copyErr = context.Canceled
			break
		}
		n, rerr := in.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				copyErr = werr
				break
			}
			if tracker != nil {
				tracker.AddLocal(int64(n))
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			copyErr = rerr
			break
		}
	}
	if cerr := out.Close(); copyErr == nil && cerr != nil {
		copyErr = cerr
	}
	if copyErr != nil {
		_ = os.Remove(part)
		return copyErr
	}
	return os.Rename(part, dst)
}

func fetchRemoteFileToPath(
	ctx context.Context,
	client *anitsu.Client,
	remotePath, relPath, dest string,
	total int64,
	partialOK bool,
	opts LocalDownloadOptions,
	tracker *Tracker,
) error {
	if opts.Threads > 1 && partialOK && total >= opts.MinPartSize*2 {
		err := downloadParallelWriteAt(ctx, client, remotePath, relPath, dest, total, opts.Threads, opts.MinPartSize, tracker)
		if err == nil {
			return nil
		}
		if !errors.Is(err, anitsu.ErrRangeIgnored) {
			return err
		}
		// Server ignored Range -> remove pre-allocated parallel .part & state before sequential fallback.
		_ = os.Remove(dest + ".part.state")
		_ = os.Remove(dest + ".part")
	}
	return downloadSequential(ctx, client, remotePath, relPath, dest, total, tracker)
}

func downloadSequential(
	ctx context.Context,
	client *anitsu.Client,
	remotePath, relPath, dest string,
	total int64,
	tracker *Tracker,
) error {
	partPath := dest + ".part"
	statePath := dest + ".part.state"
	// If a stale parallel .part.state exists, the .part file is sparse/pre-allocated
	// and cannot be resumed sequentially by file length.
	if _, err := os.Stat(statePath); err == nil {
		_ = os.Remove(statePath)
		_ = os.Remove(partPath)
	}
	var existing int64
	if info, err := os.Stat(partPath); err == nil {
		existing = info.Size()
		if total > 0 && existing == total {
			tracker.AddPresent(total)
			return os.Rename(partPath, dest)
		}
		if total > 0 && existing > total {
			existing = 0
		}
	}

	tracker.AddActiveWorkers(1)
	defer tracker.AddActiveWorkers(-1)

	done := existing
	countedExisting := false
	buf := make([]byte, 256*1024)
	consecutiveErrs := 0
	const maxSeqErrs = 8
	var retryMsg string

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !tracker.WaitIfPaused(ctx.Done()) {
			return context.Canceled
		}
		reqCtx, reqCancel := context.WithCancel(ctx)
		resp, err := client.OpenDownload(reqCtx, remotePath, done, -1)
		if err != nil {
			reqCancel()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			consecutiveErrs++
			if consecutiveErrs >= maxSeqErrs {
				return err
			}
			retryMsg = i18n.F("↻ Reconnecting download (%d/%d)…", consecutiveErrs, maxSeqErrs)
			tracker.SetActivity(retryMsg)
			SleepTransferBackoff(ctx, consecutiveErrs-1)
			continue
		}

		resumedOK := done > 0 && resp.StatusCode == http.StatusPartialContent
		if resumedOK {
			start, ok := anitsu.ParseContentRangeStart(resp.Header.Get("Content-Range"))
			if !ok || start != done {
				resumedOK = false
			}
		}

		var f *os.File
		if resumedOK {
			f, err = os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
			if err == nil && !countedExisting && existing > 0 {
				tracker.AddPresent(existing)
				countedExisting = true
			}
		} else {
			f, err = os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			done = 0
		}
		if err != nil {
			_ = resp.Body.Close()
			reqCancel()
			return err
		}

		var readErr error
		for {
			if ctx.Err() != nil {
				readErr = ctx.Err()
				break
			}
			if !tracker.WaitIfPaused(ctx.Done()) {
				readErr = context.Canceled
				break
			}
			n, rerr := ReadOnceWithIdleTimeout(reqCtx, resp.Body, reqCancel, buf, GetReadIdleTimeout())
			if n > 0 {
				consecutiveErrs = 0
				if retryMsg != "" {
					tracker.ClearActivity(retryMsg)
					retryMsg = ""
				}
				if _, werr := f.Write(buf[:n]); werr != nil {
					readErr = werr
					break
				}
				done += int64(n)
				tracker.AddBytes(int64(n))
				tracker.SetCurrentFile(relPath, done, total)
			}
			if errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				readErr = rerr
				break
			}
		}
		_ = resp.Body.Close()
		reqCancel()
		if cerr := f.Close(); cerr != nil && readErr == nil {
			readErr = cerr
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(readErr, context.Canceled) {
			return readErr
		}
		if readErr == nil && (total <= 0 || done == total) {
			break
		}
		if errors.Is(readErr, ErrReadIdleTimeout) {
			client.CloseIdleDownloads()
		}
		consecutiveErrs++
		if consecutiveErrs >= maxSeqErrs {
			if readErr != nil {
				return readErr
			}
			return i18n.Errorf("file %s is incomplete: %d of %d bytes", relPath, done, total)
		}
		retryMsg = i18n.F("↻ Resuming download (%d/%d)…", consecutiveErrs, maxSeqErrs)
		tracker.SetActivity(retryMsg)
		SleepTransferBackoff(ctx, consecutiveErrs-1)
	}
	return os.Rename(partPath, dest)
}

// downloadParallelWriteAt downloads N byte ranges concurrently directly into
// one pre-sized `.part` file via `WriteAt` (pwrite), avoiding all post-download
// concatenation disk I/O while keeping crash-safe resume via `.part.state`.
func downloadParallelWriteAt(
	ctx context.Context,
	client *anitsu.Client,
	remotePath, relPath, dest string,
	total int64,
	threads int,
	minPartSize int64,
	tracker *Tracker,
) error {
	partPath := dest + ".part"
	statePath := dest + ".part.state"

	state, resumed := loadPartState(statePath, total)
	if resumed {
		if info, err := os.Stat(partPath); err != nil || info.Size() != total {
			resumed = false
		}
	}
	if !resumed {
		n := int64(threads)
		segSize := (total + n - 1) / n
		if segSize < minPartSize {
			segSize = minPartSize
		}
		var segs []partSegment
		for s := int64(0); s < total; {
			e := s + segSize - 1
			if e >= total {
				e = total - 1
			}
			segs = append(segs, partSegment{Start: s, End: e, Done: 0})
			s = e + 1
		}
		state = partState{Total: total, Segments: segs}
	}

	if !resumed {
		// Record the segment plan before pre-allocating. A full-size .part with
		// no .part.state (a crash between the two steps, or a state write that
		// failed silently) would later be taken by the sequential path as a
		// finished download, since its only check is "size == total": the file
		// would be accepted with zero-filled holes.
		raw, err := json.Marshal(state)
		if err == nil {
			err = os.WriteFile(statePath, raw, 0o600)
		}
		if err != nil {
			return i18n.Errorf("write resume state %s: %w", statePath, err)
		}
	}

	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	if !resumed {
		if err := f.Truncate(total); err != nil {
			_ = f.Close()
			return i18n.Errorf("preallocate %s: %w", partPath, err)
		}
	}

	var (
		fileDone atomic.Int64
		stateMu  sync.Mutex
		firstErr error
		errMu    sync.Mutex
	)
	for i, seg := range state.Segments {
		state.Segments[i].claimed = seg.Done
		if seg.Done > 0 {
			fileDone.Add(seg.Done)
			tracker.AddPresent(seg.Done)
		}
	}
	tracker.SetCurrentFile(relPath, fileDone.Load(), total)

	saveState := func() {
		stateMu.Lock()
		raw, err := json.Marshal(state)
		stateMu.Unlock()
		if err == nil {
			_ = os.WriteFile(statePath, raw, 0o600)
		}
	}
	saveState()

	dlCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Periodic state checkpoint goroutine
	stopCP := make(chan struct{})
	cpDone := make(chan struct{})
	go func() {
		defer close(cpDone)
		tk := time.NewTicker(1 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-stopCP:
				return
			case <-tk.C:
				saveState()
			}
		}
	}()

	setErr := func(err error) {
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
			cancel()
		}
		errMu.Unlock()
	}

	// claimSegment hands a worker the next piece of the file: a segment
	// nobody is downloading yet (one left by an earlier run, or a fresh
	// plan's), or else the second half of the segment with the most bytes
	// left. Splitting is what keeps every connection busy until the end: with
	// fixed segments, the file finishes only when the slowest connection does
	// while the others sit idle. A split never hands out bytes below the
	// owner's claimed mark, so the owner and the new segment never write the
	// same bytes.
	claimSegment := func() (int, bool) {
		stateMu.Lock()
		defer stateMu.Unlock()
		if dlCtx.Err() != nil {
			return 0, false
		}
		for i := range state.Segments {
			seg := &state.Segments[i]
			if !seg.owned && seg.Done < seg.End-seg.Start+1 {
				seg.owned = true
				seg.claimed = seg.Done
				return i, true
			}
		}
		best, bestLeft := -1, int64(0)
		for i := range state.Segments {
			seg := &state.Segments[i]
			if left := seg.End - (seg.Start + seg.claimed) + 1; seg.owned && left > bestLeft {
				best, bestLeft = i, left
			}
		}
		if best < 0 || bestLeft < 2*minPartSize {
			return 0, false
		}
		victim := &state.Segments[best]
		mid := victim.Start + victim.claimed + bestLeft/2
		state.Segments = append(state.Segments, partSegment{Start: mid, End: victim.End, owned: true})
		state.Segments[best].End = mid - 1
		return len(state.Segments) - 1, true
	}

	// runSegment downloads segment i until it is complete, retrying dropped or
	// stalled connections. The segment can shrink meanwhile (another worker
	// took its tail), so its end is always read back under the lock.
	runSegment := func(i int, buf []byte) error {
		var (
			lastErr  error
			retryMsg string
			stalls   int
		)
		const (
			maxStalls   = 8
			maxAttempts = 32
		)
		for attempt := 0; attempt < maxAttempts && stalls < maxStalls; attempt++ {
			if dlCtx.Err() != nil {
				return nil
			}
			if !tracker.WaitIfPaused(dlCtx.Done()) {
				return nil
			}
			if attempt > 0 {
				SleepTransferBackoff(dlCtx, stalls)
				if dlCtx.Err() != nil {
					return nil
				}
				if !tracker.WaitIfPaused(dlCtx.Done()) {
					return nil
				}
			}
			stateMu.Lock()
			seg := state.Segments[i]
			stateMu.Unlock()
			if seg.Done >= seg.End-seg.Start+1 {
				return nil
			}

			from := seg.Start + seg.Done
			reqCtx, reqCancel := context.WithCancel(dlCtx)
			resp, err := client.OpenDownload(reqCtx, remotePath, from, seg.End)
			if err != nil {
				reqCancel()
				if dlCtx.Err() != nil {
					return nil
				}
				lastErr = err
				stalls++
				retryMsg = i18n.F("↻ Reconnecting part %d (%d/%d)…", i+1, stalls, maxStalls)
				tracker.SetActivity(retryMsg)
				continue
			}
			if resp.StatusCode == http.StatusOK {
				_ = resp.Body.Close()
				reqCancel()
				return anitsu.ErrRangeIgnored
			}
			if resp.StatusCode != http.StatusPartialContent {
				_ = resp.Body.Close()
				reqCancel()
				lastErr = i18n.Errorf("HTTP %d for range %d-%d", resp.StatusCode, from, seg.End)
				stalls++
				continue
			}
			if crStart, ok := anitsu.ParseContentRangeStart(resp.Header.Get("Content-Range")); !ok || crStart != from {
				_ = resp.Body.Close()
				reqCancel()
				lastErr = i18n.Errorf("unexpected Content-Range (%s, expected to start at %d)", resp.Header.Get("Content-Range"), from)
				stalls++
				continue
			}

			got := seg.Done
			complete := false
			var readErr error
			for {
				if dlCtx.Err() != nil {
					readErr = dlCtx.Err()
					break
				}
				if !tracker.WaitIfPaused(dlCtx.Done()) {
					readErr = context.Canceled
					break
				}
				n, rerr := ReadOnceWithIdleTimeout(reqCtx, resp.Body, reqCancel, buf, GetReadIdleTimeout())
				if n > 0 {
					stalls = 0
					if retryMsg != "" {
						tracker.ClearActivity(retryMsg)
						retryMsg = ""
					}
					stateMu.Lock()
					segLen := state.Segments[i].End - seg.Start + 1
					if int64(n) > segLen-got {
						n = int(segLen - got)
					}
					state.Segments[i].claimed = got + int64(n)
					stateMu.Unlock()
					if n > 0 {
						if _, werr := f.WriteAt(buf[:n], seg.Start+got); werr != nil {
							readErr = werr
							break
						}
						got += int64(n)
						stateMu.Lock()
						state.Segments[i].Done = got
						stateMu.Unlock()
						curTotal := fileDone.Add(int64(n))
						tracker.AddBytes(int64(n))
						tracker.SetCurrentFile(relPath, curTotal, total)
					}
					if got >= segLen && seg.Start+segLen-1 < seg.End {
						// Done early: another worker took this segment's tail,
						// so drop the rest of the response. A segment done at
						// its requested end reads on to EOF instead, which
						// keeps the connection reusable.
						complete = true
						break
					}
				}
				if errors.Is(rerr, io.EOF) {
					break
				}
				if rerr != nil {
					readErr = rerr
					break
				}
			}
			_ = resp.Body.Close()
			reqCancel()

			if complete {
				return nil
			}
			if dlCtx.Err() != nil {
				return nil
			}
			if errors.Is(readErr, context.Canceled) {
				return nil
			}
			if errors.Is(readErr, ErrReadIdleTimeout) {
				client.CloseIdleDownloads()
			}
			if got == seg.Done {
				stalls++
			}
			lastErr = readErr
			if lastErr == nil {
				stateMu.Lock()
				segLen := state.Segments[i].End - seg.Start + 1
				stateMu.Unlock()
				if got >= segLen {
					return nil
				}
				lastErr = i18n.Errorf("part %d was cut short (%d/%d bytes)", i, got, segLen)
			}
			retryMsg = i18n.F("↻ Resuming part %d (%d/%d)…", i+1, stalls, maxStalls)
			tracker.SetActivity(retryMsg)
		}
		if lastErr == nil {
			lastErr = i18n.Errorf("part %d wasn't finished", i)
		}
		return lastErr
	}

	var wg sync.WaitGroup
	for range threads {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tracker.AddActiveWorkers(1)
			defer tracker.AddActiveWorkers(-1)
			buf := make([]byte, 256*1024)
			for {
				i, ok := claimSegment()
				if !ok {
					return
				}
				err := runSegment(i, buf)
				stateMu.Lock()
				state.Segments[i].owned = false
				stateMu.Unlock()
				if err != nil {
					setErr(err)
					return
				}
			}
		}()
	}

	wg.Wait()
	close(stopCP)
	<-cpDone
	saveState()

	if err := f.Close(); err != nil && firstErr == nil {
		firstErr = err
	}

	if firstErr != nil {
		return firstErr
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	for i, seg := range state.Segments {
		if seg.Done != seg.End-seg.Start+1 {
			return i18n.Errorf("segment %d is incomplete (%d/%d)", i, seg.Done, seg.End-seg.Start+1)
		}
	}

	_ = os.Remove(statePath)
	return os.Rename(partPath, dest)
}

// loadPartState reads a resume state and accepts it only when its segments
// tile [0, expectedTotal) exactly, with each Done within its segment: a
// damaged or foreign state could otherwise skip bytes or write past them.
func loadPartState(path string, expectedTotal int64) (partState, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return partState{}, false
	}
	var st partState
	if err := json.Unmarshal(raw, &st); err != nil {
		return partState{}, false
	}
	if st.Total != expectedTotal || len(st.Segments) == 0 {
		return partState{}, false
	}
	sorted := append([]partSegment(nil), st.Segments...)
	sort.Slice(sorted, func(a, b int) bool { return sorted[a].Start < sorted[b].Start })
	next := int64(0)
	for _, seg := range sorted {
		if seg.Start != next || seg.End < seg.Start || seg.Done < 0 || seg.Done > seg.End-seg.Start+1 {
			return partState{}, false
		}
		next = seg.End + 1
	}
	if next != expectedTotal {
		return partState{}, false
	}
	return st, true
}
