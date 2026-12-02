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
	"anicli-tui/internal/paths"
)

type LocalDownloadOptions struct {
	DestDir     string
	Threads     int  // parallel HTTP Range connections per file
	Concurrency int  // simultaneous files
	MinPartSize int64
	Force       bool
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
				err := downloadSingleItem(ctx, client, j.item, opts, tracker)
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
	tracker *Tracker,
) error {
	dest := paths.LocalPath(opts.DestDir, item.RelPath)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("criar pasta %s: %w", filepath.Dir(dest), err)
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

	// Skip already completed file unless Force is set.
	if !opts.Force && total > 0 {
		if info, err := os.Stat(dest); err == nil && info.Size() == total {
			tracker.AddBytes(total)
			tracker.UpdateFile(item.RelPath, total, total, "pulado", "")
			return nil
		}
	}

	tracker.UpdateFile(item.RelPath, 0, total, "baixando", "")

	// Choose parallel WriteAt vs single sequential stream.
	if opts.Threads > 1 && partialOK && total >= opts.MinPartSize*2 {
		err := downloadParallelWriteAt(ctx, client, item.RemotePath, item.RelPath, dest, total, opts.Threads, opts.MinPartSize, tracker)
		if err == nil {
			tracker.UpdateFile(item.RelPath, total, total, "ok", "")
			return nil
		}
		if !errors.Is(err, anitsu.ErrRangeIgnored) {
			return err
		}
		// Server ignored Range -> remove pre-allocated parallel .part & state before sequential fallback.
		_ = os.Remove(dest + ".part.state")
		_ = os.Remove(dest + ".part")
	}

	if err := downloadSequential(ctx, client, item.RemotePath, item.RelPath, dest, total, tracker); err != nil {
		return err
	}
	tracker.UpdateFile(item.RelPath, total, total, "ok", "")
	return nil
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

	resp, err := client.OpenDownload(ctx, remotePath, existing, -1)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	var (
		done int64
		f    *os.File
	)
	if existing > 0 && resp.StatusCode == http.StatusPartialContent {
		start, ok := anitsu.ParseContentRangeStart(resp.Header.Get("Content-Range"))
		if !ok || start != existing {
			existing = 0
		}
	}
	if existing > 0 && resp.StatusCode == http.StatusPartialContent {
		f, err = os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		done = existing
		tracker.AddBytes(existing)
	} else {
		f, err = os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		done = 0
	}
	if err != nil {
		return err
	}

	buf := make([]byte, 256*1024)
	for {
		if ctx.Err() != nil {
			_ = f.Close()
			return ctx.Err()
		}
		if !tracker.WaitIfPaused(ctx.Done()) {
			_ = f.Close()
			return context.Canceled
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				_ = f.Close()
				return werr
			}
			done += int64(n)
			tracker.AddBytes(int64(n))
			tracker.SetCurrentFile(relPath, done, total)
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			_ = f.Close()
			return rerr
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	if total > 0 && done != total {
		return fmt.Errorf("arquivo %s incompleto: %d de %d bytes", relPath, done, total)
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
			var lastErr error
			for attempt := 0; attempt < 5; attempt++ {
				if dlCtx.Err() != nil {
					return
				}
				stateMu.Lock()
				curDone := state.Segments[i].Done
				stateMu.Unlock()
				if curDone >= segLen {
					return
				}

				from := seg.Start + curDone
				resp, err := client.OpenDownload(dlCtx, remotePath, from, seg.End)
				if err != nil {
					lastErr = err
					continue
				}
				if resp.StatusCode == http.StatusOK {
					_ = resp.Body.Close()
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
					lastErr = fmt.Errorf("HTTP %d para range %d-%d", resp.StatusCode, from, seg.End)
					continue
				}
				if crStart, ok := anitsu.ParseContentRangeStart(resp.Header.Get("Content-Range")); !ok || crStart != from {
					_ = resp.Body.Close()
					lastErr = fmt.Errorf("Content-Range inesperado (%s, esperado início %d)", resp.Header.Get("Content-Range"), from)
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
					n, rerr := resp.Body.Read(buf)
					if n > 0 {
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

				if readErr == nil && got == segLen {
					return
				}
				if errors.Is(readErr, context.Canceled) {
					return
				}
				lastErr = readErr
				if lastErr == nil {
					lastErr = fmt.Errorf("parte %d truncada (%d/%d bytes)", i, got, segLen)
				}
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
