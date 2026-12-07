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
	"sync"
	"sync/atomic"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/paths"
)

type LocalDownloadOptions struct {
	DestDir     string
	Threads     int  // parallel HTTP Range connections per file
	Concurrency int  // simultaneous files
	MinPartSize int64
	Force       bool
	Reencode    ReencodeOptions
	Tracker     *Tracker
}

type partSegment struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
	Done  int64 `json:"done"`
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
		return errors.New("nenhum arquivo para baixar")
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
		tracker = NewTracker("Download local", nil)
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
	tracker.InitFiles(names, sizes)
	tracker.SetStage(StageRunning, fmt.Sprintf("Baixando %d arquivo(s) para %s", len(plan.Items), opts.DestDir))

	type job struct {
		item paths.PlannedItem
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
				err := downloadSingleItem(ctx, client, j.item, opts, encodeSem, tracker)
				if err != nil {
					if errors.Is(err, context.Canceled) {
						tracker.UpdateFile(j.item.RelPath, -1, j.item.Size, "cancelado", "")
					} else {
						tracker.UpdateFile(j.item.RelPath, -1, j.item.Size, "erro", err.Error())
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
	for _, it := range plan.Items {
		select {
		case <-ctx.Done():
			break sendLoop
		case jobs <- job{item: it}:
		}
	}
	close(jobs)
	wg.Wait()

	if firstErr != nil {
		if errors.Is(firstErr, context.Canceled) {
			tracker.SetStage(StageCancelled, "Download cancelado")
		} else {
			tracker.SetError(firstErr)
		}
		return firstErr
	}
	if ctx.Err() != nil {
		tracker.SetStage(StageCancelled, "Download cancelado")
		return ctx.Err()
	}
	tracker.SetStage(StageDone, fmt.Sprintf("Download concluído (%d arquivo(s))", len(plan.Items)))
	return nil
}

func downloadSingleItem(
	ctx context.Context,
	client *anitsu.Client,
	item paths.PlannedItem,
	opts LocalDownloadOptions,
	encodeSem chan struct{},
	tracker *Tracker,
) error {
	dest := paths.LocalPath(opts.DestDir, item.RelPath)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("criar pasta %s: %w", filepath.Dir(dest), err)
	}

	// Explicit empty directory created via custom layout / mkdir:.
	if item.IsDir {
		if err := os.MkdirAll(dest, 0o755); err != nil {
			return fmt.Errorf("criar pasta %s: %w", dest, err)
		}
		tracker.UpdateFile(item.RelPath, 0, 0, "ok", "")
		return nil
	}

	// Cover image already fetched in memory.
	if item.IsCover {
		tracker.UpdateFile(item.RelPath, 0, int64(len(item.CoverData)), "baixando", "")
		if err := os.WriteFile(dest, item.CoverData, 0o644); err != nil {
			return err
		}
		tracker.AddBytes(int64(len(item.CoverData)))
		tracker.UpdateFile(item.RelPath, int64(len(item.CoverData)), int64(len(item.CoverData)), "ok", "")
		return nil
	}

	// Local source item (e.g. consolidated alongside Anitsu/remote downloads).
	if item.LocalPath != "" {
		return consolidateLocalSingleItem(ctx, item, dest, opts, encodeSem, tracker)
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
				tracker.AddBytes(total)
				tracker.UpdateFile(item.RelPath, total, total, "pulado", "")
				return nil
			}
		}

		tracker.UpdateFile(item.RelPath, 0, total, "baixando", "")
		if err := fetchRemoteFileToPath(ctx, client, item.RemotePath, item.RelPath, dest, total, partialOK, opts, tracker); err != nil {
			return err
		}
		tracker.UpdateFile(item.RelPath, total, total, "ok", "")
		return nil
	}

	finalDest := ReencodeOutputLocalPath(dest)
	finalRel := ReencodeOutputRelPath(item.RelPath)
	rawPath := finalDest + ".src"
	_, hasSrc := os.Stat(rawPath)
	_, hasSrcPart := os.Stat(rawPath + ".part")

	// Skip if an already re-encoded output exists cleanly (unless --force).
	if !opts.Force && hasSrc != nil && hasSrcPart != nil {
		if info, err := os.Stat(finalDest); err == nil && info.Size() > 0 && (total <= 0 || info.Size() != total) {
			tracker.AddBytes(total)
			tracker.UpdateFile(item.RelPath, total, total, "pulado", "")
			return nil
		}
	}

	// If the exact original file is already on disk, transcode it in place cleanly.
	encodeInput := rawPath
	removeInputAfter := true
	if !opts.Force && total > 0 && hasSrc != nil && hasSrcPart != nil {
		if info, err := os.Stat(dest); err == nil && info.Size() == total {
			tracker.AddBytes(total)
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
				tracker.UpdateFile(item.RelPath, 0, total, "baixando", "")
				if err := fetchRemoteFileToPath(ctx, client, item.RemotePath, item.RelPath, dest, total, partialOK, opts, tracker); err != nil {
					return err
				}
				codecTag := FormatSkippedCodecsSummary([]string{dec.DetectedCodec}, opts.Reencode)
				tracker.SetActivity(fmt.Sprintf("ffmpeg: pulado (%s em %s)", paths.SafeName(filepath.Base(dest)), codecTag))
				tracker.UpdateFile(item.RelPath, total, total, "ok", "")
				return nil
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
					return fmt.Errorf("mover vídeo re-encodado %s: %w", finalRel, err)
				}
				tracker.AddBytes(total)
				tracker.UpdateFile(item.RelPath, total, total, "ok", "")
				return nil
			}
			_ = os.Remove(tmpOut)
			if ctx.Err() != nil || isFFmpegNoSpaceError(rerr, rerr.Error()) {
				return rerr
			}
			tracker.SetActivity("ffmpeg: entrada HTTP falhou, baixando arquivo temporário...")
		}
	}

	if encodeInput == rawPath {
		if info, err := os.Stat(rawPath); err == nil && total > 0 && info.Size() == total {
			tracker.AddBytes(total)
		} else {
			tracker.UpdateFile(item.RelPath, 0, total, "baixando", "")
			if err := fetchRemoteFileToPath(ctx, client, item.RemotePath, item.RelPath, rawPath, total, partialOK, opts, tracker); err != nil {
				return err
			}
		}
	}

	dec := DecideLocalReencode(ctx, encodeInput, opts.Reencode)
	if dec.SkipAll {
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
				tracker.UpdateFile(item.RelPath, 0, total, "baixando", "")
				if err := fetchRemoteFileToPath(ctx, client, item.RemotePath, item.RelPath, dest, total, partialOK, opts, tracker); err != nil {
					return err
				}
				codecTag := FormatSkippedCodecsSummary([]string{dec.DetectedCodec}, opts.Reencode)
				tracker.SetActivity(fmt.Sprintf("ffmpeg: pulado (%s em %s)", paths.SafeName(filepath.Base(dest)), codecTag))
				tracker.UpdateFile(item.RelPath, total, total, "ok", "")
				return nil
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
					return fmt.Errorf("mover vídeo re-encodado %s: %w", finalRel, err)
				}
				tracker.AddBytes(total)
				tracker.UpdateFile(item.RelPath, total, total, "ok", "")
				return nil
			}
			_ = os.Remove(tmpOut)
			if ctx.Err() != nil || isFFmpegNoSpaceError(rerr, rerr.Error()) {
				return rerr
			}
			tracker.SetActivity("ffmpeg: entrada HTTP falhou, baixando arquivo temporário...")
		}
	}

	if encodeInput == rawPath {
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return err
			}
			if err := os.Rename(rawPath, dest); err != nil {
				return fmt.Errorf("mover vídeo %s: %w", item.RelPath, err)
			}
		}
		codecTag := FormatSkippedCodecsSummary([]string{dec.DetectedCodec}, opts.Reencode)
		tracker.SetActivity(fmt.Sprintf("ffmpeg: pulado (%s em %s)", paths.SafeName(filepath.Base(dest)), codecTag))
		status := "ok"
		if encodeInput == dest {
			status = "pulado"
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
		return fmt.Errorf("mover vídeo re-encodado %s: %w", finalRel, err)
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
	encodeSem chan struct{},
	tracker *Tracker,
) error {
	st, err := os.Stat(item.LocalPath)
	if err != nil {
		return fmt.Errorf("ler arquivo local %s: %w", item.RelPath, err)
	}
	total := st.Size()
	sameSrcDst := pathsAreSameFile(item.LocalPath, dest)

	reencodeVideo := opts.Reencode.Enabled && IsVideoFile(dest)
	if !reencodeVideo {
		if sameSrcDst || (!opts.Force && total > 0 && sameSizeFile(dest, total)) {
			tracker.AddBytes(total)
			tracker.UpdateFile(item.RelPath, total, total, "pulado", "")
			return nil
		}
		tracker.UpdateFile(item.RelPath, 0, total, "copiando", "")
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
		tracker.SetActivity(fmt.Sprintf("ffmpeg: pulado (%s em %s)", paths.SafeName(filepath.Base(dest)), codecTag))
		if sameSrcDst || (!opts.Force && total > 0 && sameSizeFile(dest, total)) {
			tracker.AddBytes(total)
			tracker.UpdateFile(item.RelPath, total, total, "pulado", "")
			return nil
		}
		tracker.UpdateFile(item.RelPath, 0, total, "copiando", "")
		if err := copyFileAtomic(ctx, item.LocalPath, dest, tracker); err != nil {
			return err
		}
		tracker.UpdateFile(item.RelPath, total, total, "ok", "")
		return nil
	}

	if !opts.Force && !pathsAreSameFile(item.LocalPath, finalDest) && sameNonZeroDifferentSize(finalDest, total) {
		tracker.AddBytes(total)
		tracker.UpdateFile(item.RelPath, total, total, "pulado", "")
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

	tracker.UpdateFile(item.RelPath, 0, total, "re-enc", "")
	tmpOut := finalDest + ".reenc.mkv"
	if err := ReencodeFile(ctx, item.LocalPath, tmpOut, dec.EffectiveOpts, tracker, finalRel); err != nil {
		_ = os.Remove(tmpOut)
		return err
	}
	if err := os.Rename(tmpOut, finalDest); err != nil {
		_ = os.Remove(tmpOut)
		return fmt.Errorf("mover vídeo re-encodado %s: %w", finalRel, err)
	}
	tracker.AddBytes(total)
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
				tracker.AddBytes(int64(n))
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
			tracker.AddBytes(total)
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
			retryMsg = fmt.Sprintf("↻ Reconectando download (%d/%d)…", consecutiveErrs, maxSeqErrs)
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
				tracker.AddBytes(existing)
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
			return fmt.Errorf("arquivo %s incompleto: %d de %d bytes", relPath, done, total)
		}
		retryMsg = fmt.Sprintf("↻ Retomando download (%d/%d)…", consecutiveErrs, maxSeqErrs)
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

	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	if !resumed {
		if err := f.Truncate(total); err != nil {
			_ = f.Close()
			return fmt.Errorf("pré-alocar %s: %w", partPath, err)
		}
	}

	var (
		fileDone atomic.Int64
		stateMu  sync.Mutex
		firstErr error
		errMu    sync.Mutex
	)
	for _, seg := range state.Segments {
		if seg.Done > 0 {
			fileDone.Add(seg.Done)
			tracker.AddBytes(seg.Done)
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

	var wg sync.WaitGroup
	for idx := range state.Segments {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tracker.AddActiveWorkers(1)
			defer tracker.AddActiveWorkers(-1)

			stateMu.Lock()
			seg := state.Segments[i]
			stateMu.Unlock()

			segLen := seg.End - seg.Start + 1
			if seg.Done >= segLen {
				return
			}

			buf := make([]byte, 256*1024)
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
					return
				}
				if !tracker.WaitIfPaused(dlCtx.Done()) {
					return
				}
				if attempt > 0 {
					SleepTransferBackoff(dlCtx, stalls)
					if dlCtx.Err() != nil {
						return
					}
					if !tracker.WaitIfPaused(dlCtx.Done()) {
						return
					}
				}
				stateMu.Lock()
				curDone := state.Segments[i].Done
				stateMu.Unlock()
				if curDone >= segLen {
					return
				}

				from := seg.Start + curDone
				reqCtx, reqCancel := context.WithCancel(dlCtx)
				resp, err := client.OpenDownload(reqCtx, remotePath, from, seg.End)
				if err != nil {
					reqCancel()
					if dlCtx.Err() != nil {
						return
					}
					lastErr = err
					stalls++
					retryMsg = fmt.Sprintf("↻ Reconectando parte %d (%d/%d)…", i+1, stalls, maxStalls)
					tracker.SetActivity(retryMsg)
					continue
				}
				if resp.StatusCode == http.StatusOK {
					_ = resp.Body.Close()
					reqCancel()
					errMu.Lock()
					if firstErr == nil {
						firstErr = anitsu.ErrRangeIgnored
						cancel()
					}
					errMu.Unlock()
					return
				}
				if resp.StatusCode != http.StatusPartialContent {
					_ = resp.Body.Close()
					reqCancel()
					lastErr = fmt.Errorf("HTTP %d para range %d-%d", resp.StatusCode, from, seg.End)
					stalls++
					continue
				}
				if crStart, ok := anitsu.ParseContentRangeStart(resp.Header.Get("Content-Range")); !ok || crStart != from {
					_ = resp.Body.Close()
					reqCancel()
					lastErr = fmt.Errorf("Content-Range inesperado (%s, esperado início %d)", resp.Header.Get("Content-Range"), from)
					stalls++
					continue
				}

				writeOff := from
				got := curDone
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
						remain := segLen - got
						if int64(n) > remain {
							n = int(remain)
						}
						if _, werr := f.WriteAt(buf[:n], writeOff); werr != nil {
							readErr = werr
							break
						}
						writeOff += int64(n)
						got += int64(n)
						stateMu.Lock()
						state.Segments[i].Done = got
						stateMu.Unlock()
						curTotal := fileDone.Add(int64(n))
						tracker.AddBytes(int64(n))
						tracker.SetCurrentFile(relPath, curTotal, total)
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

				if readErr == nil && got == segLen {
					return
				}
				if dlCtx.Err() != nil {
					return
				}
				if errors.Is(readErr, context.Canceled) {
					return
				}
				if errors.Is(readErr, ErrReadIdleTimeout) {
					client.CloseIdleDownloads()
				}
				if got == curDone {
					stalls++
				}
				lastErr = readErr
				if lastErr == nil {
					lastErr = fmt.Errorf("parte %d truncada (%d/%d bytes)", i, got, segLen)
				}
				retryMsg = fmt.Sprintf("↻ Retomando parte %d (%d/%d)…", i+1, stalls, maxStalls)
				tracker.SetActivity(retryMsg)
			}

			if lastErr != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = lastErr
					cancel()
				}
				errMu.Unlock()
			}
		}(idx)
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
			return fmt.Errorf("segmento %d incompleto (%d/%d)", i, seg.Done, seg.End-seg.Start+1)
		}
	}

	_ = os.Remove(statePath)
	return os.Rename(partPath, dest)
}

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
	return st, true
}
