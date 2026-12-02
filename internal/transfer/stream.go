package transfer

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/paths"
)

type StreamOptions struct {
	RemoteDir      string   // rclone remote path, e.g. "gdrive:Animes/Backups"
	ContainerName  string   // optional override; defaults to LCA dir name + ".tar.enc"
	Password       string   // OpenSSL AES-256-CBC/PBKDF2 password
	Threads        int      // parallel HTTP Range threads feeding the RAM ring buffer
	ChunkSizeMB    int      // range chunk size in MiB (default 4)
	RAMBufferMB    int      // max RAM budget in MiB for the ring buffer (default 64)
	DriveChunkSize string   // rclone --drive-chunk-size (default "128M")
	RcloneBin      string   // default "rclone"
	RcloneFlags    []string // extra rclone flags
	SkipExisting   bool
	Tracker        *Tracker
}

type StreamResult struct {
	RemoteTarget  string
	ContainerName string
	PlainTarBytes int64
	CipherBytes   int64
	FilesCount    int
	Skipped       bool
	Duration      time.Duration
}

type countingDiscard int64

func (c *countingDiscard) Write(p []byte) (int, error) {
	*c += countingDiscard(len(p))
	return len(p), nil
}

// ComputeExactTarSize computes the exact byte length of the uncompressed POSIX
// tar archive produced for plan.Items without reading any file payloads.
func ComputeExactTarSize(items []paths.PlannedItem, modTime time.Time) (int64, error) {
	var total countingDiscard
	tw := tar.NewWriter(&total)
	for _, it := range items {
		hdr := makeTarHeader(it, modTime)
		// Write header with Size=0 into countingDiscard to measure exact header + PAX blocks,
		// then account for the real file payload + 512-byte tar block padding!
		// Wait: if Size >= 8 GiB, tar emits a PAX `size=...` record whose length depends on Size.
		// So we measure with a tiny custom trick: construct header with actual Size and measure
		// ONLY the header bytes by using a countingWriter wrapper that records before returning,
		// OR compute directly via tar.Writer? Even simpler: tar.Writer.WriteHeader writes ONLY
		// the header bytes immediately and never asks for payload bytes until Write/Close!
		// Wait: tar.Writer.WriteHeader fails on the NEXT WriteHeader if previous payload wasn't written!
		// Solution: create a fresh tar.Writer per header (just 1 small struct!) to measure header
		// bytes with the REAL it.Size (handles >8 GiB PAX size headers accurately!), then add
		// padded payload size, then add 1024 bytes for the tar EOF double zero block!
		var hdrCount countingDiscard
		htw := tar.NewWriter(&hdrCount)
		if err := htw.WriteHeader(hdr); err != nil {
			return 0, fmt.Errorf("calcular cabeçalho tar para %s: %w", it.RelPath, err)
		}
		total += hdrCount
		if it.Size > 0 {
			padded := ((it.Size + 511) / 512) * 512
			total += countingDiscard(padded)
		}
	}
	_ = tw // unused; tar trailer is always exactly 2 * 512 = 1024 zero bytes
	total += 1024
	return int64(total), nil
}

func makeTarHeader(it paths.PlannedItem, modTime time.Time) *tar.Header {
	size := it.Size
	if it.IsCover {
		size = int64(len(it.CoverData))
	}
	return &tar.Header{
		Name:     it.RelPath,
		Mode:     0o644,
		Size:     size,
		ModTime:  modTime,
		Typeflag: tar.TypeReg,
		Format:   tar.FormatPAX,
	}
}

// JoinRclonePath cleanly joins a rclone remote base (e.g. "gdrive:Backups" or
// "/tmp/localdir") with a container filename.
func JoinRclonePath(remoteDir, filename string) string {
	remoteDir = strings.TrimSpace(remoteDir)
	if remoteDir == "" {
		return filename
	}
	if strings.HasSuffix(remoteDir, ":") || strings.HasSuffix(remoteDir, "/") {
		return remoteDir + filename
	}
	return remoteDir + "/" + filename
}

// RemoteFileExists checks whether remoteTarget already exists via `rclone lsf`.
func RemoteFileExists(ctx context.Context, rcloneBin, remoteTarget string) (bool, error) {
	if rcloneBin == "" {
		rcloneBin = "rclone"
	}
	cmd := exec.CommandContext(ctx, rcloneBin, "lsf", remoteTarget)
	out, err := cmd.Output()
	if err != nil {
		// Non-zero exit on non-existent object is expected in rclone lsf.
		return false, nil
	}
	return strings.TrimSpace(string(out)) != "", nil
}

// StreamToRemote streams plan.Items with zero disk staging:
//
//	Anitsu HTTP Range (parallel bounded RAM ring)
//	  -> uncompressed tar (preserving LCA folder inside container)
//	  -> OpenSSL AES-256-CBC/PBKDF2
//	  -> rclone rcat --size <exact> --drive-chunk-size <128M> <remote>/<container>.tar.enc
func StreamToRemote(ctx context.Context, client *anitsu.Client, plan paths.Plan, opts StreamOptions) (StreamResult, error) {
	started := time.Now()
	if len(plan.Items) == 0 {
		return StreamResult{}, errors.New("nenhum arquivo para transmitir")
	}
	if strings.TrimSpace(opts.RemoteDir) == "" {
		return StreamResult{}, errors.New("caminho remoto rclone não configurado (use --remote ou `anicli config set default_remote gdrive:pasta`)")
	}
	if opts.Password == "" {
		return StreamResult{}, crypto.ErrEmptyPassword
	}
	rcloneBin := opts.RcloneBin
	if rcloneBin == "" {
		rcloneBin = "rclone"
	}
	if _, err := exec.LookPath(rcloneBin); err != nil {
		return StreamResult{}, fmt.Errorf("executável `%s` não encontrado no PATH: instale o rclone primeiro", rcloneBin)
	}

	container := paths.ContainerFilename(opts.ContainerName, plan.DefaultContainerName())
	remoteTarget := JoinRclonePath(opts.RemoteDir, container)

	tracker := opts.Tracker
	if tracker == nil {
		tracker = NewTracker(container, nil)
	}

	if opts.SkipExisting {
		if exists, _ := RemoteFileExists(ctx, rcloneBin, remoteTarget); exists {
			tracker.SetStage(StageDone, fmt.Sprintf("Contêiner já existe no remoto: %s (pulado)", container))
			return StreamResult{
				RemoteTarget:  remoteTarget,
				ContainerName: container,
				FilesCount:    len(plan.Items),
				Skipped:       true,
				Duration:      time.Since(started),
			}, nil
		}
	}

	// Ensure every non-cover file has exact known size (probe if any missing).
	for i := range plan.Items {
		if !plan.Items[i].IsCover && plan.Items[i].Size <= 0 {
			pr, err := client.Probe(ctx, plan.Items[i].RemotePath)
			if err != nil {
				return StreamResult{}, fmt.Errorf("probe %s: %w", plan.Items[i].RelPath, err)
			}
			plan.Items[i].Size = pr.Total
		}
	}

	modTime := time.Now().UTC().Truncate(time.Second)
	tarSize, err := ComputeExactTarSize(plan.Items, modTime)
	if err != nil {
		return StreamResult{}, err
	}
	cipherSize := crypto.EncryptedSize(tarSize)

	args := []string{"rcat", "--size", fmt.Sprintf("%d", cipherSize)}
	hasDriveChunk := false
	for _, f := range opts.RcloneFlags {
		if strings.HasPrefix(f, "--drive-chunk-size") {
			hasDriveChunk = true
		}
	}
	if !hasDriveChunk && strings.TrimSpace(opts.DriveChunkSize) != "" {
		args = append(args, "--drive-chunk-size", strings.TrimSpace(opts.DriveChunkSize))
	}
	args = append(args, opts.RcloneFlags...)
	args = append(args, remoteTarget)

	cmd := exec.CommandContext(ctx, rcloneBin, args...)
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	pr, pw := io.Pipe()
	cmd.Stdin = pr

	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return StreamResult{}, fmt.Errorf("iniciar rclone rcat: %w", err)
	}

	names := make([]string, len(plan.Items))
	sizes := make([]int64, len(plan.Items))
	for i, it := range plan.Items {
		names[i] = it.RelPath
		sizes[i] = it.Size
	}
	tracker.InitFiles(names, sizes)
	tracker.SetTotalBytes(cipherSize)
	tracker.SetStage(StageStreaming, fmt.Sprintf("Transmitindo %s -> %s", container, remoteTarget))

	var writeErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		cw := &countingProgressWriter{
			dst:     pw,
			tracker: tracker,
		}
		bw := bufio.NewWriterSize(cw, 1024*1024) // 1 MiB pipe buffer
		err := StreamPlanToWriter(ctx, client, plan, bw, modTime, opts, tracker)
		if err == nil {
			err = bw.Flush()
		}
		writeErr = err
		if err != nil {
			_ = pw.CloseWithError(err)
		} else {
			_ = pw.Close()
		}
	}()

	cmdErr := cmd.Wait()
	_ = pr.Close()
	wg.Wait()

	if writeErr != nil {
		if errors.Is(writeErr, context.Canceled) {
			tracker.SetStage(StageCancelled, "Transmissão cancelada")
		} else {
			tracker.SetError(writeErr)
		}
		return StreamResult{}, writeErr
	}
	if cmdErr != nil {
		msg := strings.TrimSpace(stderrBuf.String())
		if msg != "" {
			err = fmt.Errorf("rclone rcat falhou: %w (%s)", cmdErr, msg)
		} else {
			err = fmt.Errorf("rclone rcat falhou: %w", cmdErr)
		}
		tracker.SetError(err)
		return StreamResult{}, err
	}

	tracker.SetStage(StageDone, fmt.Sprintf("Upload criptografado concluído: %s", remoteTarget))
	return StreamResult{
		RemoteTarget:  remoteTarget,
		ContainerName: container,
		PlainTarBytes: tarSize,
		CipherBytes:   cipherSize,
		FilesCount:    len(plan.Items),
		Duration:      time.Since(started),
	}, nil
}

// StreamPlanToWriter writes the encrypted tar stream of plan directly to dst
// using the bounded-RAM parallel Range prefetcher. Exported for benchmarks & tests.
func StreamPlanToWriter(
	ctx context.Context,
	client *anitsu.Client,
	plan paths.Plan,
	dst io.Writer,
	modTime time.Time,
	opts StreamOptions,
	tracker *Tracker,
) error {
	threads := opts.Threads
	if threads < 1 {
		threads = 4
	}
	chunkMB := opts.ChunkSizeMB
	if chunkMB < 1 {
		chunkMB = 4
	}
	ramMB := opts.RAMBufferMB
	if ramMB < 8 {
		ramMB = 64
	}
	chunkSize := int64(chunkMB) * 1024 * 1024
	ramBudget := int64(ramMB) * 1024 * 1024

	enc, err := crypto.NewEncryptWriter(dst, opts.Password)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(enc)
	copyBuf := make([]byte, 256*1024)

	for _, it := range plan.Items {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if tracker != nil {
			if !tracker.WaitIfPaused(ctx.Done()) {
				return context.Canceled
			}
			tracker.UpdateFile(it.RelPath, 0, it.Size, "baixando", "")
		}

		hdr := makeTarHeader(it, modTime)
		if err := tw.WriteHeader(hdr); err != nil {
			return fmt.Errorf("gravar cabeçalho tar %s: %w", it.RelPath, err)
		}

		if it.IsCover {
			if _, err := tw.Write(it.CoverData); err != nil {
				return fmt.Errorf("gravar capa %s no tar: %w", it.RelPath, err)
			}
			if tracker != nil {
				tracker.UpdateFile(it.RelPath, int64(len(it.CoverData)), int64(len(it.CoverData)), "ok", "")
				tracker.IncDoneFiles()
			}
			continue
		}

		if it.Size == 0 {
			if tracker != nil {
				tracker.UpdateFile(it.RelPath, 0, 0, "ok", "")
				tracker.IncDoneFiles()
			}
			continue
		}

		if err := streamRemoteFileToTar(ctx, client, it, tw, copyBuf, threads, chunkSize, ramBudget, tracker); err != nil {
			if tracker != nil {
				tracker.UpdateFile(it.RelPath, -1, it.Size, "erro", err.Error())
			}
			return fmt.Errorf("transmitir %s: %w", it.RelPath, err)
		}
		if tracker != nil {
			tracker.UpdateFile(it.RelPath, it.Size, it.Size, "ok", "")
			tracker.IncDoneFiles()
		}
	}

	if err := tw.Close(); err != nil {
		return fmt.Errorf("finalizar tar: %w", err)
	}
	if err := enc.Close(); err != nil {
		return fmt.Errorf("finalizar criptografia: %w", err)
	}
	return nil
}

func streamRemoteFileToTar(
	ctx context.Context,
	client *anitsu.Client,
	it paths.PlannedItem,
	tw *tar.Writer,
	copyBuf []byte,
	threads int,
	chunkSize int64,
	ramBudget int64,
	tracker *Tracker,
) error {
	// Use parallel bounded-RAM ring prefetcher when beneficial; fall back to
	// sequential GET automatically if file is small or server ignores Range.
	useParallel := threads > 1 && it.Size > chunkSize
	if useParallel {
		rr := NewOrderedRangeReader(ctx, client, it.RemotePath, it.Size, threads, chunkSize, ramBudget, tracker)
		var written int64
		var copyErr error
		for {
			if ctx.Err() != nil {
				copyErr = ctx.Err()
				break
			}
			n, rerr := rr.Read(copyBuf)
			if n > 0 {
				if _, werr := tw.Write(copyBuf[:n]); werr != nil {
					copyErr = werr
					break
				}
				written += int64(n)
				if tracker != nil {
					tracker.SetCurrentFile(it.RelPath, written, it.Size)
				}
			}
			if errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				copyErr = rerr
				break
			}
		}
		_ = rr.Close()
		if copyErr == nil {
			if written != it.Size {
				return fmt.Errorf("tamanho incorreto transmitido: %d != %d", written, it.Size)
			}
			return nil
		}
		// Only fall back to sequential if zero bytes were already written into the tar stream!
		if !errors.Is(copyErr, anitsu.ErrRangeIgnored) || written > 0 {
			return copyErr
		}
	}

	// Sequential fallback (supports resume if connection drops mid-file!)
	var written int64
	for written < it.Size {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		resp, err := client.OpenDownload(ctx, it.RemotePath, written, -1)
		if err != nil {
			return err
		}
		if written > 0 && resp.StatusCode != 206 {
			_ = resp.Body.Close()
			return errors.New("conexão interrompida durante stream sequencial e servidor não suportou Range para retomar")
		}
		for {
			if ctx.Err() != nil {
				_ = resp.Body.Close()
				return ctx.Err()
			}
			if tracker != nil && !tracker.WaitIfPaused(ctx.Done()) {
				_ = resp.Body.Close()
				return context.Canceled
			}
			n, rerr := resp.Body.Read(copyBuf)
			if n > 0 {
				remain := it.Size - written
				if int64(n) > remain {
					n = int(remain)
				}
				if _, werr := tw.Write(copyBuf[:n]); werr != nil {
					_ = resp.Body.Close()
					return werr
				}
				written += int64(n)
				if tracker != nil {
					tracker.SetCurrentFile(it.RelPath, written, it.Size)
				}
			}
			if errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				_ = resp.Body.Close()
				if written < it.Size {
					break // retry via Range from `written`
				}
				return rerr
			}
		}
		_ = resp.Body.Close()
	}
	return nil
}

type countingProgressWriter struct {
	dst     io.Writer
	tracker *Tracker
}

func (w *countingProgressWriter) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p)
	if n > 0 && w.tracker != nil {
		w.tracker.AddBytes(int64(n))
	}
	return n, err
}
