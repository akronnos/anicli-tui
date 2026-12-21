package transfer

import (
	"archive/tar"
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/childproc"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/paths"
)

type StreamOptions struct {
	RemoteDir      string   // rclone remote path, e.g. "gdrive:Animes"
	ContainerName  string   // optional override; defaults to anime dir name + ".tar.enc"
	Flat           bool     // bypass automatic Anitsu bucket subfolder ("0-9", "Letra X")
	Password       string   // OpenSSL AES-256-CBC/PBKDF2 password
	Threads        int      // parallel HTTP Range threads feeding the RAM ring buffer
	ChunkSizeMB    int      // range chunk size in MiB (default 8)
	RAMBufferMB    int      // max RAM budget in MiB for the ring buffer (default 64)
	DriveChunkSize string   // rclone --drive-chunk-size (default "64M")
	RcloneBin      string   // default "rclone"
	RcloneFlags    []string // extra rclone flags
	SkipExisting   bool
	Reencode       ReencodeOptions
	Tracker        *Tracker
}

func (o StreamOptions) rclone() string {
	if o.RcloneBin == "" {
		return "rclone"
	}
	return o.RcloneBin
}

// Check reports what keeps an upload with these options from starting, so
// callers with slow work to do first can find out before it.
func (o StreamOptions) Check() error {
	if strings.TrimSpace(o.RemoteDir) == "" {
		return errors.New("caminho remoto rclone não configurado (use --remote ou `anicli config set default_remote gdrive:pasta`)")
	}
	if o.Password == "" {
		return crypto.ErrEmptyPassword
	}
	if _, err := exec.LookPath(o.rclone()); err != nil {
		return fmt.Errorf("executável `%s` não encontrado no PATH: instale o rclone primeiro", o.rclone())
	}
	return nil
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

// planTarLayout computes the exact uncompressed tar layout for items, including
// an embedded POSIX PAX global index header at offset 0 (enabling O(1) remote
// Peek without seeking across file payloads while staying 100% compatible with
// standard `openssl enc -d ... | tar -xf -`).
func planTarLayout(items []paths.PlannedItem, modTime time.Time) (*tar.Header, int64, error) {
	var entriesTotal int64
	metas := make([]crypto.TarEntryMeta, 0, len(items))

	for _, it := range items {
		hdr := makeTarHeader(it, modTime)
		var hdrCount countingDiscard
		htw := tar.NewWriter(&hdrCount)
		if err := htw.WriteHeader(hdr); err != nil {
			return nil, 0, fmt.Errorf("calcular cabeçalho tar para %s: %w", it.RelPath, err)
		}
		relDataOffset := entriesTotal + int64(hdrCount)
		cleanPath := strings.Trim(strings.TrimPrefix(strings.ReplaceAll(it.RelPath, "\\", "/"), "./"), "/")
		if cleanPath != "" {
			metas = append(metas, crypto.TarEntryMeta{
				Path:       cleanPath,
				Size:       hdr.Size,
				ModTime:    modTime,
				IsDir:      it.IsDir,
				DataOffset: relDataOffset,
			})
		}
		entriesTotal = relDataOffset
		if hdr.Size > 0 {
			padded := ((hdr.Size + 511) / 512) * 512
			entriesTotal += padded
		}
	}

	indexHdr, indexBytes, err := crypto.NewArchiveIndexPAXHeader(metas)
	if err != nil {
		return nil, 0, fmt.Errorf("gerar índice PAX do arquivo: %w", err)
	}
	// Tar trailer is always exactly 2 * 512 = 1024 zero bytes.
	return indexHdr, indexBytes + entriesTotal + 1024, nil
}

// ComputeExactTarSize computes the exact byte length of the uncompressed POSIX
// tar archive produced for plan.Items (including the embedded PAX global index
// header) without reading any file payloads.
func ComputeExactTarSize(items []paths.PlannedItem, modTime time.Time) (int64, error) {
	_, total, err := planTarLayout(items, modTime)
	return total, err
}

func makeTarHeader(it paths.PlannedItem, modTime time.Time) *tar.Header {
	if it.IsDir {
		name := strings.Trim(strings.ReplaceAll(it.RelPath, "\\", "/"), "/")
		if name == "" {
			name = "pasta"
		}
		return &tar.Header{
			Name:     name + "/",
			Mode:     0o755,
			Size:     0,
			ModTime:  modTime,
			Typeflag: tar.TypeDir,
			Format:   tar.FormatPAX,
		}
	}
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

func remoteBaseLastSegment(remoteDir string) string {
	s := strings.TrimRight(strings.TrimSpace(remoteDir), "/\\")
	if s == "" || strings.HasSuffix(s, ":") {
		return ""
	}
	if idx := strings.LastIndexAny(s, "/\\:"); idx >= 0 {
		return s[idx+1:]
	}
	return s
}

// ResolveRemoteTarget computes the container filename and destination rclone
// target path, automatically placing containers inside Anitsu's bucket folder
// ("0-9" or "Letra A".."Letra Z") unless opts.Flat is true or opts.RemoteDir
// already points inside an Anitsu bucket folder.
func ResolveRemoteTarget(opts StreamOptions, plan paths.Plan) (container, remoteTarget string) {
	container = paths.ContainerFilename(opts.ContainerName, plan.DefaultContainerName())
	dir := remoteContainerDir(opts, plan, container)
	if dir == "" {
		return container, container
	}
	return container, JoinRclonePath(dir, container)
}

// remoteContainerDir is the folder ResolveRemoteTarget puts container in:
// opts.RemoteDir itself, or its Anitsu bucket subfolder ("0-9", "Letra X").
func remoteContainerDir(opts StreamOptions, plan paths.Plan, container string) string {
	baseDir := strings.TrimSpace(opts.RemoteDir)
	if baseDir == "" || opts.Flat || paths.IsAnitsuBucketFolder(remoteBaseLastSegment(baseDir)) {
		return baseDir
	}
	bucket := paths.AnitsuBucketForName(container)
	if strings.TrimSpace(opts.ContainerName) == "" {
		if srcBucket := paths.ExtractAnitsuBucket(plan.CommonDirPath); srcBucket != "" {
			bucket = srcBucket
		} else if plan.CommonDirName != "" {
			bucket = paths.AnitsuBucketForName(plan.CommonDirName)
		}
	}
	if bucket == "" {
		return baseDir
	}
	return JoinRclonePath(baseDir, bucket)
}

// existingContainer is a place where a plan's container may already be.
type existingContainer struct {
	Target string // rclone path of the container
	Name   string // container filename
}

// skipExistingCandidates lists where a container for plan may already exist,
// in lookup order: the current target first, then where earlier versions
// uploaded it, so `--skip-existing` keeps recognizing those backups:
//   - main: flat in RemoteDir, spaces kept ("No Game No Life.tar.enc");
//   - early v2: bucket folder, spaces kept ("Letra N/No Game No Life.tar.enc").
func skipExistingCandidates(opts StreamOptions, plan paths.Plan, container, remoteTarget string) []existingContainer {
	out := []existingContainer{{Target: remoteTarget, Name: container}}
	baseDir := strings.TrimSpace(opts.RemoteDir)
	if baseDir == "" {
		return out
	}
	legacy := paths.ContainerFilename(opts.ContainerName, plan.LegacyContainerName())
	add := func(dir, name string) {
		target := JoinRclonePath(dir, name)
		for _, c := range out {
			if c.Target == target {
				return
			}
		}
		out = append(out, existingContainer{Target: target, Name: name})
	}
	add(baseDir, legacy)
	add(remoteContainerDir(opts, plan, container), legacy)
	return out
}

// findExistingContainer returns the first candidate already on the remote.
func findExistingContainer(ctx context.Context, rcloneBin string, rcloneFlags []string, candidates []existingContainer) (existingContainer, bool) {
	for _, c := range candidates {
		if ctx.Err() != nil {
			break
		}
		if exists, _ := RemoteFileExists(ctx, rcloneBin, rcloneFlags, c.Target); exists {
			return c, true
		}
	}
	return existingContainer{}, false
}

// FindContainer looks for the container plan would upload to, also where
// earlier versions put it when legacy is set. It returns its rclone path.
func FindContainer(ctx context.Context, opts StreamOptions, plan paths.Plan, legacy bool) (target string, ok bool) {
	container, remoteTarget := ResolveRemoteTarget(opts, plan)
	candidates := []existingContainer{{Target: remoteTarget, Name: container}}
	if legacy {
		candidates = skipExistingCandidates(opts, plan, container, remoteTarget)
	}
	found, ok := findExistingContainer(ctx, opts.rclone(), opts.RcloneFlags, candidates)
	return found.Target, ok
}

// ReadRcloneFlags returns the user's extra rclone flags for a command that
// does not upload (lsf, lsjson, cat, serve), without --size, which only
// `rclone rcat` accepts.
func ReadRcloneFlags(flags []string) []string {
	var out []string
	skipNext := false
	for _, f := range flags {
		if skipNext {
			skipNext = false
			continue
		}
		if f == "--size" {
			skipNext = true
			continue
		}
		if strings.HasPrefix(f, "--size=") {
			continue
		}
		out = append(out, f)
	}
	return out
}

// RemoteFileExists checks whether remoteTarget already exists via `rclone lsf`.
// It needs the user's extra rclone flags: one such as --config decides which
// remote a name refers to.
func RemoteFileExists(ctx context.Context, rcloneBin string, rcloneFlags []string, remoteTarget string) (bool, error) {
	if rcloneBin == "" {
		rcloneBin = "rclone"
	}
	args := append([]string{"lsf"}, ReadRcloneFlags(rcloneFlags)...)
	args = append(args, remoteTarget)
	cmd := exec.CommandContext(ctx, rcloneBin, args...)
	out, err := childproc.Output(cmd)
	if err != nil {
		// Non-zero exit on non-existent object is expected in rclone lsf.
		return false, nil
	}
	return strings.TrimSpace(string(out)) != "", nil
}

// StreamToRemote streams plan.Items directly to an rclone remote as an
// OpenSSL AES-256-CBC/PBKDF2 .tar.enc container (with zero disk staging unless
// opts.Reencode.Enabled transcodes videos through a transient temp stage).
func StreamToRemote(ctx context.Context, client *anitsu.Client, plan paths.Plan, opts StreamOptions) (StreamResult, error) {
	started := time.Now()
	if len(plan.Items) == 0 {
		return StreamResult{}, errors.New("nenhum arquivo para transmitir")
	}
	if opts.Reencode.Enabled {
		if _, err := ResolveFFmpeg(opts.Reencode.Bin); err != nil {
			return StreamResult{}, err
		}
	}

	// Ensure every non-cover remote file has exact known size (probe if missing).
	for i := range plan.Items {
		if !plan.Items[i].IsDir && !plan.Items[i].IsCover && plan.Items[i].LocalPath == "" && plan.Items[i].OpenStream == nil && plan.Items[i].Size <= 0 {
			pr, err := client.Probe(ctx, plan.Items[i].RemotePath)
			if err != nil {
				if opts.Tracker != nil {
					opts.Tracker.SetError(fmt.Errorf("probe %s: %w", plan.Items[i].RelPath, err))
				}
				return StreamResult{}, fmt.Errorf("probe %s: %w", plan.Items[i].RelPath, err)
			}
			plan.Items[i].Size = pr.Total
		}
	}

	if opts.Reencode.Enabled {
		cleanup, hasVideos, earlyRes, doneEarly, err := prepareRemoteReencodeStage(ctx, client, &plan, opts, started)
		if cleanup != nil {
			defer cleanup()
		}
		if err != nil {
			return StreamResult{}, err
		}
		if doneEarly {
			return earlyRes, nil
		}
		_ = hasVideos
	}

	return streamSourceToRemote(ctx, client, plan, opts, started)
}

func prepareRemoteReencodeStage(
	ctx context.Context,
	client *anitsu.Client,
	plan *paths.Plan,
	opts StreamOptions,
	started time.Time,
) (cleanup func(), hasVideos bool, early StreamResult, doneEarly bool, err error) {
	var videoIndices []int
	var totalRawVideo int64
	for i, it := range plan.Items {
		if !it.IsDir && !it.IsCover && it.LocalPath == "" && it.OpenStream == nil && IsVideoFile(it.RelPath) {
			videoIndices = append(videoIndices, i)
			totalRawVideo += it.Size
		}
	}
	if len(videoIndices) == 0 {
		return nil, false, StreamResult{}, false, nil
	}

	rcloneBin := opts.RcloneBin
	if rcloneBin == "" {
		rcloneBin = "rclone"
	}
	if _, lerr := exec.LookPath(rcloneBin); lerr != nil {
		return nil, false, StreamResult{}, false, fmt.Errorf("executável `%s` não encontrado no PATH: instale o rclone primeiro", rcloneBin)
	}
	if strings.TrimSpace(opts.RemoteDir) == "" {
		return nil, false, StreamResult{}, false, errors.New("caminho remoto rclone não configurado (use --remote ou `anicli config set default_remote gdrive:pasta`)")
	}
	if opts.Password == "" {
		return nil, false, StreamResult{}, false, crypto.ErrEmptyPassword
	}

	container, remoteTarget := ResolveRemoteTarget(opts, *plan)
	tracker := opts.Tracker
	if tracker == nil {
		tracker = NewTracker(container, nil)
	}
	fail := func(ferr error) error {
		if errors.Is(ferr, context.Canceled) {
			tracker.SetStage(StageCancelled, "Transmissão cancelada")
		} else {
			tracker.SetError(ferr)
		}
		return ferr
	}

	if opts.SkipExisting {
		if found, ok := findExistingContainer(ctx, rcloneBin, opts.RcloneFlags, skipExistingCandidates(opts, *plan, container, remoteTarget)); ok {
			tracker.SetStage(StageDone, fmt.Sprintf("Contêiner já existe no remoto: %s (pulado)", found.Name))
			return nil, true, StreamResult{
				RemoteTarget:  found.Target,
				ContainerName: found.Name,
				FilesCount:    len(plan.Items),
				Skipped:       true,
				Duration:      time.Since(started),
			}, true, nil
		}
	}

	type remoteWorkItem struct {
		planIdx  int
		decision ReencodeDecision
	}
	workItems := make([]remoteWorkItem, len(videoIndices))
	normOpts := opts.Reencode.withDefaults()
	skippedRemote := 0
	var skippedCodecs []string
	if opts.Reencode.HasSkipRules() {
		tracker.SetStage(StageScanning, fmt.Sprintf("Verificando codec de %d vídeo(s)...", len(videoIndices)))
		decisions := make([]ReencodeDecision, len(videoIndices))
		sem := make(chan struct{}, min(4, len(videoIndices)))
		var pwg sync.WaitGroup
		for vi, idx := range videoIndices {
			pwg.Add(1)
			go func(pos, planIdx int) {
				defer pwg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					decisions[pos] = ReencodeDecision{EffectiveOpts: normOpts}
					return
				}
				it := plan.Items[planIdx]
				info, perr := inspect.InspectRemoteFile(ctx, client, it.RemotePath, it.Size)
				decisions[pos] = DecideReencodeFromInfo(info, perr, opts.Reencode)
			}(vi, idx)
		}
		pwg.Wait()
		if ctx.Err() != nil {
			return nil, true, StreamResult{}, false, fail(ctx.Err())
		}
		workItems = workItems[:0]
		totalRawVideo = 0
		for vi, idx := range videoIndices {
			if decisions[vi].SkipAll {
				skippedRemote++
				if decisions[vi].DetectedCodec != "" {
					skippedCodecs = append(skippedCodecs, decisions[vi].DetectedCodec)
				}
				continue
			}
			workItems = append(workItems, remoteWorkItem{planIdx: idx, decision: decisions[vi]})
			totalRawVideo += plan.Items[idx].Size
		}
		if len(workItems) == 0 {
			if skippedRemote > 0 {
				tracker.SetActivity(fmt.Sprintf("Todos %d vídeo(s) em %s — transmitindo direto sem disco", skippedRemote, FormatSkippedCodecsSummary(skippedCodecs, opts.Reencode)))
			}
			return nil, false, StreamResult{}, false, nil
		}
	} else {
		for vi, idx := range videoIndices {
			workItems[vi] = remoteWorkItem{
				planIdx:  idx,
				decision: ReencodeDecision{EffectiveOpts: normOpts},
			}
		}
	}

	scratch, serr := NewRcloneScratchSession(opts.Reencode.TempRemote, rcloneBin, opts.RcloneFlags, opts.DriveChunkSize, tracker)
	if serr != nil {
		return nil, true, StreamResult{}, false, fail(serr)
	}

	tmpDir, availBytes, err := CreateReencodeTempDir(opts.Reencode, "anicli-stream-reenc-")
	if err != nil {
		if scratch != nil {
			scratch.Cleanup()
		}
		return nil, true, StreamResult{}, false, fail(fmt.Errorf("criar pasta temporária re-encode: %w", err))
	}
	cleanupFn := func() {
		if tmpDir != "" {
			_ = os.RemoveAll(tmpDir)
		}
		if scratch != nil {
			scratch.Cleanup()
		}
	}

	var maxEpBytes int64
	names := make([]string, len(workItems))
	sizes := make([]int64, len(workItems))
	for wi, w := range workItems {
		it := plan.Items[w.planIdx]
		names[wi] = it.RelPath
		sizes[wi] = it.Size
		if it.Size > maxEpBytes {
			maxEpBytes = it.Size
		}
	}
	if !opts.Reencode.HTTPInput && availBytes > 0 && maxEpBytes > 0 && availBytes < uint64(maxEpBytes)+32*1024*1024 {
		return cleanupFn, true, StreamResult{}, false, fail(fmt.Errorf(
			"espaço em disco insuficiente em %s (%s livres; episódio requer %s)",
			tmpDir, FormatBytes(int64(availBytes)), FormatBytes(maxEpBytes),
		))
	}

	tracker.InitFiles(names, sizes)
	tracker.SetTotalBytes(totalRawVideo)
	stageMsg := fmt.Sprintf("Baixando e re-encodando %d vídeo(s)...", len(workItems))
	if opts.Reencode.HTTPInput {
		stageMsg = fmt.Sprintf("Re-encodando %d vídeo(s) via HTTP...", len(workItems))
	}
	if scratch != nil {
		stageMsg += " (temp_remote)"
	}
	if skippedRemote > 0 {
		stageMsg = fmt.Sprintf("%s (%d em %s, pulado(s))", stageMsg, skippedRemote, FormatSkippedCodecsSummary(skippedCodecs, opts.Reencode))
	}
	tracker.SetStage(StageTranscoding, stageMsg)

	finalizeEncoded := func(planIdx int, reencPath, outRel string, rawItem paths.PlannedItem) error {
		if scratch != nil {
			sz, openFn, stErr := scratch.StageEncodedFile(ctx, reencPath, fmt.Sprintf("enc-%d.mkv", planIdx), outRel)
			if stErr != nil {
				_ = os.Remove(reencPath)
				return stErr
			}
			plan.Items[planIdx].LocalPath = ""
			plan.Items[planIdx].OpenStream = openFn
			plan.Items[planIdx].RelPath = outRel
			plan.Items[planIdx].Size = sz
		} else {
			st, serr := os.Stat(reencPath)
			if serr != nil {
				return serr
			}
			plan.Items[planIdx].LocalPath = reencPath
			plan.Items[planIdx].RelPath = outRel
			plan.Items[planIdx].Size = st.Size()
		}
		tracker.AddBytes(rawItem.Size)
		tracker.UpdateFile(rawItem.RelPath, rawItem.Size, rawItem.Size, "ok", "")
		tracker.IncDoneFiles()
		return nil
	}

	if opts.Reencode.HTTPInput {
		dlOpts := LocalDownloadOptions{
			Threads:     opts.Threads,
			Concurrency: 1,
			MinPartSize: 4 * 1024 * 1024,
		}
		for pos, w := range workItems {
			if ctx.Err() != nil {
				return cleanupFn, true, StreamResult{}, false, fail(ctx.Err())
			}
			if !tracker.WaitIfPaused(ctx.Done()) {
				return cleanupFn, true, StreamResult{}, false, fail(context.Canceled)
			}

			it := plan.Items[w.planIdx]
			dec := w.decision
			outRel := ReencodeOutputRelPath(it.RelPath)
			encName := fmt.Sprintf("enc-%d.mkv", w.planIdx)
			if scratch != nil {
				encName = "enc-current.mkv"
			}
			reencPath := filepath.Join(tmpDir, encName)

			encodedOK := false
			if httpURL, closeHTTP, herr := StartRemoteHTTPInput(ctx, client, it.RemotePath, it.Size); herr == nil {
				if opts.Reencode.HasSkipRules() && dec.DetectedCodec == "" {
					if uinfo, uerr := inspect.InspectURLWithFFprobe(ctx, httpURL, siblingFFprobe(opts.Reencode.Bin), it.RelPath, it.Size); uerr == nil {
						dec = DecideReencodeFromInfo(uinfo, nil, opts.Reencode)
					}
				}
				if dec.SkipAll {
					closeHTTP()
					tracker.AddBytes(it.Size)
					tracker.UpdateFile(it.RelPath, it.Size, it.Size, "pulado", "")
					tracker.IncDoneFiles()
					continue
				}
				tracker.UpdateFile(it.RelPath, 0, it.Size, "re-enc", "")
				rerr := ReencodeFile(ctx, httpURL, reencPath, dec.EffectiveOpts, tracker, outRel)
				closeHTTP()
				if rerr == nil {
					if ferr := finalizeEncoded(w.planIdx, reencPath, outRel, it); ferr != nil {
						return cleanupFn, true, StreamResult{}, false, fail(ferr)
					}
					encodedOK = true
				} else {
					_ = os.Remove(reencPath)
					if ctx.Err() != nil || isFFmpegNoSpaceError(rerr, rerr.Error()) {
						return cleanupFn, true, StreamResult{}, false, fail(rerr)
					}
					tracker.SetActivity("ffmpeg: entrada HTTP falhou, baixando arquivo temporário...")
				}
			}
			if encodedOK {
				continue
			}

			// Fallback: stage single raw episode on disk, probe/transcode, delete raw immediately.
			rawPath := filepath.Join(tmpDir, fmt.Sprintf("raw-%d%s", pos, filepath.Ext(it.RelPath)))
			tracker.UpdateFile(it.RelPath, 0, it.Size, "baixando", "")
			if perr := fetchRemoteFileToPath(ctx, client, it.RemotePath, it.RelPath, rawPath, it.Size, true, dlOpts, tracker); perr != nil {
				_ = os.Remove(rawPath)
				return cleanupFn, true, StreamResult{}, false, fail(perr)
			}
			if opts.Reencode.HasSkipRules() && dec.DetectedCodec == "" {
				dec = DecideLocalReencode(ctx, rawPath, opts.Reencode)
			}
			if dec.SkipAll {
				if scratch != nil {
					_ = os.Remove(rawPath)
				} else {
					plan.Items[w.planIdx].LocalPath = rawPath
				}
				tracker.UpdateFile(it.RelPath, it.Size, it.Size, "pulado", "")
				tracker.IncDoneFiles()
				continue
			}
			tracker.UpdateFile(it.RelPath, it.Size, it.Size, "re-enc", "")
			rerr := ReencodeFile(ctx, rawPath, reencPath, dec.EffectiveOpts, tracker, outRel)
			_ = os.Remove(rawPath)
			if rerr != nil {
				_ = os.Remove(reencPath)
				return cleanupFn, true, StreamResult{}, false, fail(rerr)
			}
			if ferr := finalizeEncoded(w.planIdx, reencPath, outRel, it); ferr != nil {
				return cleanupFn, true, StreamResult{}, false, fail(ferr)
			}
		}
		paths.SortPlanned(plan.Items)
		return cleanupFn, true, StreamResult{}, false, nil
	}

	dlOpts := LocalDownloadOptions{
		Threads:     opts.Threads,
		Concurrency: 1,
		MinPartSize: 4 * 1024 * 1024,
	}

	type fetchedItem struct {
		planIdx  int
		decision ReencodeDecision
		rawPath  string
		err      error
	}
	// On low-RAM (<=5 GiB) or tight-disk hosts, serialize download -> encode -> delete
	// so multi-GB downloads don't flood page cache / swap alongside FFmpeg. On larger
	// machines allow strictly 1 episode ahead (maxInFlight=2).
	totalRAM := systemTotalRAMBytes()
	allowPrefetch := (availBytes == 0 || (availBytes > uint64(maxEpBytes)*4 && availBytes > 8<<30)) &&
		(totalRAM == 0 || totalRAM > 5<<30)
	maxInFlight := 1
	if allowPrefetch {
		maxInFlight = 2
	}
	dlSlots := make(chan struct{}, maxInFlight)
	for i := 0; i < maxInFlight; i++ {
		dlSlots <- struct{}{}
	}
	fetchedCh := make(chan fetchedItem, maxInFlight)
	dlCtx, dlCancel := context.WithCancel(ctx)
	defer dlCancel()

	go func() {
		defer close(fetchedCh)
		for pos, w := range workItems {
			select {
			case <-dlSlots:
			case <-dlCtx.Done():
				return
			}
			if dlCtx.Err() != nil {
				return
			}
			it := plan.Items[w.planIdx]
			rawPath := filepath.Join(tmpDir, fmt.Sprintf("raw-%d%s", pos, filepath.Ext(it.RelPath)))
			tracker.UpdateFile(it.RelPath, 0, it.Size, "baixando", "")
			perr := fetchRemoteFileToPath(dlCtx, client, it.RemotePath, it.RelPath, rawPath, it.Size, true, dlOpts, tracker)
			if perr != nil {
				_ = os.Remove(rawPath)
			}
			select {
			case fetchedCh <- fetchedItem{planIdx: w.planIdx, decision: w.decision, rawPath: rawPath, err: perr}:
			case <-dlCtx.Done():
				_ = os.Remove(rawPath)
				return
			}
			if perr != nil {
				return
			}
		}
	}()

	releaseSlot := func() {
		select {
		case dlSlots <- struct{}{}:
		default:
		}
	}

	for job := range fetchedCh {
		if job.err != nil {
			dlCancel()
			return cleanupFn, true, StreamResult{}, false, fail(job.err)
		}
		if ctx.Err() != nil {
			dlCancel()
			return cleanupFn, true, StreamResult{}, false, fail(ctx.Err())
		}
		if !tracker.WaitIfPaused(ctx.Done()) {
			dlCancel()
			return cleanupFn, true, StreamResult{}, false, fail(context.Canceled)
		}

		it := plan.Items[job.planIdx]
		dec := job.decision
		// Re-check locally if remote header inspection was inconclusive.
		if opts.Reencode.HasSkipRules() && dec.DetectedCodec == "" {
			dec = DecideLocalReencode(ctx, job.rawPath, opts.Reencode)
		}
		if dec.SkipAll {
			plan.Items[job.planIdx].LocalPath = job.rawPath
			tracker.UpdateFile(it.RelPath, it.Size, it.Size, "pulado", "")
			tracker.IncDoneFiles()
			releaseSlot()
			continue
		}

		outRel := ReencodeOutputRelPath(it.RelPath)
		encName := fmt.Sprintf("enc-%d.mkv", job.planIdx)
		if scratch != nil {
			encName = "enc-current.mkv"
		}
		reencPath := filepath.Join(tmpDir, encName)

		tracker.UpdateFile(it.RelPath, it.Size, it.Size, "re-enc", "")
		rerr := ReencodeFile(ctx, job.rawPath, reencPath, dec.EffectiveOpts, tracker, outRel)
		_ = os.Remove(job.rawPath)
		if rerr != nil {
			dlCancel()
			return cleanupFn, true, StreamResult{}, false, fail(rerr)
		}
		if ferr := finalizeEncoded(job.planIdx, reencPath, outRel, it); ferr != nil {
			dlCancel()
			return cleanupFn, true, StreamResult{}, false, fail(ferr)
		}
		releaseSlot()
	}

	if ctx.Err() != nil {
		return cleanupFn, true, StreamResult{}, false, fail(ctx.Err())
	}
	paths.SortPlanned(plan.Items)
	return cleanupFn, true, StreamResult{}, false, nil
}

func streamSourceToRemote(ctx context.Context, client *anitsu.Client, plan paths.Plan, opts StreamOptions, started time.Time) (StreamResult, error) {
	if len(plan.Items) == 0 {
		return StreamResult{}, errors.New("nenhum arquivo para transmitir")
	}
	if err := opts.Check(); err != nil {
		return StreamResult{}, err
	}
	rcloneBin := opts.rclone()

	container, remoteTarget := ResolveRemoteTarget(opts, plan)

	tracker := opts.Tracker
	if tracker == nil {
		tracker = NewTracker(container, nil)
	}
	fail := func(err error) (StreamResult, error) {
		if errors.Is(err, context.Canceled) {
			tracker.SetStage(StageCancelled, "Transmissão cancelada")
		} else {
			tracker.SetError(err)
		}
		return StreamResult{}, err
	}

	if opts.SkipExisting {
		if found, ok := findExistingContainer(ctx, rcloneBin, opts.RcloneFlags, skipExistingCandidates(opts, plan, container, remoteTarget)); ok {
			tracker.SetStage(StageDone, fmt.Sprintf("Contêiner já existe no remoto: %s (pulado)", found.Name))
			return StreamResult{
				RemoteTarget:  found.Target,
				ContainerName: found.Name,
				FilesCount:    len(plan.Items),
				Skipped:       true,
				Duration:      time.Since(started),
			}, nil
		}
	}

	modTime := time.Now().UTC().Truncate(time.Second)
	tarSize, err := ComputeExactTarSize(plan.Items, modTime)
	if err != nil {
		return fail(err)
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
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return fail(fmt.Errorf("abrir stderr do rclone: %w", err))
	}

	pr, pw := io.Pipe()
	cmd.Stdin = pr

	if err := childproc.Start(cmd); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return fail(fmt.Errorf("iniciar rclone rcat: %w", err))
	}

	names := make([]string, len(plan.Items))
	sizes := make([]int64, len(plan.Items))
	for i, it := range plan.Items {
		names[i] = it.RelPath
		sizes[i] = it.Size
	}
	tracker.ResetTransferPhase(names, sizes, cipherSize)
	tracker.SetStage(StageStreaming, fmt.Sprintf("Transmitindo %s -> %s", container, remoteTarget))

	// Stream rclone stderr in real time so rate-limit/pacer retries and errors
	// surface immediately in the UI instead of looking like a silent 0 B/s stall.
	var (
		stderrMu    sync.Mutex
		stderrLines []string
		stderrWG    sync.WaitGroup
	)
	stderrWG.Add(1)
	go func() {
		defer stderrWG.Done()
		sc := bufio.NewScanner(stderrPipe)
		sc.Split(scanLinesOrCR)
		sc.Buffer(make([]byte, 4096), 64*1024)
		for sc.Scan() {
			line := cleanRcloneLogLine(sc.Text())
			if line == "" {
				continue
			}
			stderrMu.Lock()
			stderrLines = append(stderrLines, line)
			if len(stderrLines) > 32 {
				stderrLines = stderrLines[len(stderrLines)-32:]
			}
			stderrMu.Unlock()
			tracker.SetActivity("rclone: " + line)
		}
		// Keep draining if the scanner gave up (over-long line) so rclone can
		// never block on a full stderr pipe.
		_, _ = io.Copy(io.Discard, stderrPipe)
	}()

	streamCtx, streamCancel := context.WithCancel(ctx)
	defer streamCancel()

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
		err := StreamPlanToWriter(streamCtx, client, plan, bw, modTime, opts, tracker)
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

	// Drain stderr before Wait: Wait closes the pipe as soon as rclone exits,
	// which can cut off its last lines (usually the actual error message).
	stderrWG.Wait()
	cmdErr := cmd.Wait()
	// If rclone exited early (error or completion), cancel download workers right away.
	streamCancel()
	_ = pr.Close()
	wg.Wait()

	stderrMu.Lock()
	stderrSummary := strings.Join(stderrLines, " | ")
	stderrMu.Unlock()

	// Prefer the real rclone error over secondary io.ErrClosedPipe caused by rclone exiting.
	if cmdErr != nil && (writeErr == nil || errors.Is(writeErr, io.ErrClosedPipe) || (errors.Is(writeErr, context.Canceled) && ctx.Err() == nil)) {
		if stderrSummary != "" {
			return fail(fmt.Errorf("rclone rcat falhou: %w (%s)", cmdErr, stderrSummary))
		}
		return fail(fmt.Errorf("rclone rcat falhou: %w", cmdErr))
	}
	if writeErr != nil {
		if cmdErr != nil && stderrSummary != "" && !errors.Is(writeErr, context.Canceled) {
			return fail(fmt.Errorf("%w (rclone: %s)", writeErr, stderrSummary))
		}
		return fail(writeErr)
	}
	if cmdErr != nil {
		if stderrSummary != "" {
			return fail(fmt.Errorf("rclone rcat falhou: %w (%s)", cmdErr, stderrSummary))
		}
		return fail(fmt.Errorf("rclone rcat falhou: %w", cmdErr))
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
		chunkMB = 8
	}
	ramMB := opts.RAMBufferMB
	if ramMB < 8 {
		ramMB = 64
	}
	chunkSize := int64(chunkMB) * 1024 * 1024
	ramBudget := int64(ramMB) * 1024 * 1024

	indexHdr, _, err := planTarLayout(plan.Items, modTime)
	if err != nil {
		return err
	}

	enc, err := crypto.NewEncryptWriter(dst, opts.Password)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(enc)
	if indexHdr != nil {
		if err := tw.WriteHeader(indexHdr); err != nil {
			return fmt.Errorf("gravar índice PAX no tar: %w", err)
		}
	}
	copyBuf := make([]byte, 256*1024)

	// One reader prefetches every remote file in plan order, so connections
	// stay busy across file boundaries and files smaller than a chunk are
	// fetched in parallel instead of one request at a time. It is dropped
	// for the per-file path if the server turns out to ignore Range.
	var shared *OrderedRangeReader
	if threads > 1 && client != nil {
		if shared = newPlanRangeReader(ctx, client, plan.Items, threads, chunkSize, ramBudget, tracker); shared != nil {
			shared.Start()
			defer func() {
				if shared != nil { // nil once dropped for the per-file path
					_ = shared.Close()
				}
			}()
		}
	}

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

		if it.IsDir {
			if tracker != nil {
				tracker.UpdateFile(it.RelPath, 0, 0, "ok", "")
				tracker.IncDoneFiles()
			}
			continue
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

		switch {
		case it.LocalPath != "":
			if err := streamLocalFileToTar(ctx, it, tw, copyBuf, tracker); err != nil {
				if tracker != nil {
					tracker.UpdateFile(it.RelPath, -1, it.Size, "erro", err.Error())
				}
				return fmt.Errorf("enviar %s: %w", it.RelPath, err)
			}
		case it.OpenStream != nil:
			rc, oerr := it.OpenStream(ctx)
			if oerr != nil {
				if tracker != nil {
					tracker.UpdateFile(it.RelPath, -1, it.Size, "erro", oerr.Error())
				}
				return fmt.Errorf("abrir stream %s: %w", it.RelPath, oerr)
			}
			serr := streamReaderToTar(ctx, it, rc, tw, copyBuf, tracker)
			_ = rc.Close()
			if serr != nil {
				if tracker != nil {
					tracker.UpdateFile(it.RelPath, -1, it.Size, "erro", serr.Error())
				}
				return fmt.Errorf("transmitir %s: %w", it.RelPath, serr)
			}
		default:
			var (
				written int64
				err     error
			)
			if shared != nil {
				written, err = copySharedToTar(ctx, shared, it, tw, copyBuf, tracker)
				if errors.Is(err, anitsu.ErrRangeIgnored) {
					// Some file in the plan came back whole instead of ranged.
					// Finish this one from where it stopped and send the rest
					// file by file, which falls back to plain sequential GETs.
					_ = shared.Close()
					shared = nil
					err = streamRemoteFileToTarFrom(ctx, client, it, written, tw, copyBuf, threads, chunkSize, ramBudget, tracker)
				}
			} else {
				err = streamRemoteFileToTar(ctx, client, it, tw, copyBuf, threads, chunkSize, ramBudget, tracker)
			}
			if err != nil {
				failed := it.RelPath
				var se *spanFetchError
				if errors.As(err, &se) {
					// The prefetcher failed on a later file while this one
					// was being sent: name the file that actually failed.
					failed = se.RelPath
				}
				if tracker != nil {
					tracker.UpdateFile(failed, -1, 0, "erro", err.Error())
				}
				return fmt.Errorf("transmitir %s: %w", failed, err)
			}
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

func streamLocalFileToTar(
	ctx context.Context,
	it paths.PlannedItem,
	tw *tar.Writer,
	copyBuf []byte,
	tracker *Tracker,
) error {
	f, err := os.Open(it.LocalPath)
	if err != nil {
		return err
	}
	defer f.Close()
	return streamReaderToTar(ctx, it, f, tw, copyBuf, tracker)
}

func streamReaderToTar(
	ctx context.Context,
	it paths.PlannedItem,
	r io.Reader,
	tw *tar.Writer,
	copyBuf []byte,
	tracker *Tracker,
) error {
	var written int64
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if tracker != nil && !tracker.WaitIfPaused(ctx.Done()) {
			return context.Canceled
		}
		n, rerr := r.Read(copyBuf)
		if n > 0 {
			remain := it.Size - written
			if int64(n) > remain {
				n = int(remain)
			}
			if _, werr := tw.Write(copyBuf[:n]); werr != nil {
				return werr
			}
			written += int64(n)
			if tracker != nil {
				tracker.SetCurrentFile(it.RelPath, written, it.Size)
			}
		}
		if errors.Is(rerr, io.EOF) || written >= it.Size {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if written != it.Size {
		return fmt.Errorf("tamanho incorreto lido de %s: %d != %d", it.RelPath, written, it.Size)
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
	return streamRemoteSequentialToTar(ctx, client, it, 0, tw, copyBuf, tracker)
}

// streamRemoteFileToTarFrom sends it from byte startAt on: the whole file
// through streamRemoteFileToTar, or the rest of a file another reader stopped
// in the middle of over one resumed sequential request.
func streamRemoteFileToTarFrom(
	ctx context.Context,
	client *anitsu.Client,
	it paths.PlannedItem,
	startAt int64,
	tw *tar.Writer,
	copyBuf []byte,
	threads int,
	chunkSize int64,
	ramBudget int64,
	tracker *Tracker,
) error {
	if startAt <= 0 {
		return streamRemoteFileToTar(ctx, client, it, tw, copyBuf, threads, chunkSize, ramBudget, tracker)
	}
	return streamRemoteSequentialToTar(ctx, client, it, startAt, tw, copyBuf, tracker)
}

// isRemoteSpan reports whether StreamPlanToWriter downloads it from the
// Anitsu/World Cloud API (as opposed to a local file, stream, cover or dir).
func isRemoteSpan(it paths.PlannedItem) bool {
	return !it.IsDir && !it.IsCover && it.LocalPath == "" && it.OpenStream == nil && it.Size > 0
}

// spanFetchError tags a shared-reader failure with the file it happened in,
// which can be a later file than the one being written when it surfaces.
type spanFetchError struct {
	RelPath string
	Err     error
}

func (e *spanFetchError) Error() string { return e.Err.Error() }
func (e *spanFetchError) Unwrap() error { return e.Err }

// newPlanRangeReader returns one OrderedRangeReader over every remote file of
// items, back to back in plan order, or nil when there are none. Chunks never
// cross from one file into the next, so a file smaller than a chunk is
// fetched in one request alongside its neighbours.
func newPlanRangeReader(
	ctx context.Context,
	client *anitsu.Client,
	items []paths.PlannedItem,
	threads int,
	chunkSize int64,
	ramBudget int64,
	tracker *Tracker,
) *OrderedRangeReader {
	fetch := func(ctx context.Context, it paths.PlannedItem, start, end int64, dst []byte) error {
		return fetchRemoteRange(ctx, client, it.RemotePath, it.Size, start, end, dst)
	}
	return newPlanRangeReaderFunc(ctx, items, threads, chunkSize, ramBudget, tracker, fetch)
}

// newPlanRangeReaderFunc is newPlanRangeReader with the per-file range fetch
// supplied by the caller (start and end are offsets inside it).
func newPlanRangeReaderFunc(
	ctx context.Context,
	items []paths.PlannedItem,
	threads int,
	chunkSize int64,
	ramBudget int64,
	tracker *Tracker,
	fetch func(ctx context.Context, it paths.PlannedItem, start, end int64, dst []byte) error,
) *OrderedRangeReader {
	type span struct {
		item paths.PlannedItem
		base int64
	}
	var (
		spans  []span
		starts []int64
		total  int64
	)
	for _, it := range items {
		if !isRemoteSpan(it) {
			continue
		}
		spans = append(spans, span{item: it, base: total})
		for off := int64(0); off < it.Size; off += chunkSize {
			starts = append(starts, total+off)
		}
		total += it.Size
	}
	if len(spans) == 0 {
		return nil
	}
	fetcher := func(reqCtx context.Context, start, end int64, dst []byte) error {
		i := sort.Search(len(spans), func(i int) bool { return spans[i].base+spans[i].item.Size > start })
		sp := spans[i]
		err := fetch(reqCtx, sp.item, start-sp.base, end-sp.base, dst)
		if err == nil {
			return nil
		}
		// The reader unwraps FatalRangeError before reporting it, so the file
		// tag must go inside it to survive.
		var fatal FatalRangeError
		if errors.As(err, &fatal) {
			return FatalRangeError{Err: &spanFetchError{RelPath: sp.item.RelPath, Err: fatal.Err}}
		}
		return &spanFetchError{RelPath: sp.item.RelPath, Err: err}
	}
	return newChunkTableRangeReader(ctx, total, starts, threads, chunkSize, ramBudget, tracker, fetcher)
}

// copySharedToTar copies the next it.Size bytes of the shared plan reader
// (exactly the bytes of it) into tw and reports how many it wrote.
func copySharedToTar(
	ctx context.Context,
	rr *OrderedRangeReader,
	it paths.PlannedItem,
	tw *tar.Writer,
	copyBuf []byte,
	tracker *Tracker,
) (int64, error) {
	var written int64
	for written < it.Size {
		if ctx.Err() != nil {
			return written, ctx.Err()
		}
		want := min(int64(len(copyBuf)), it.Size-written)
		n, err := rr.Read(copyBuf[:want])
		if n > 0 {
			if _, werr := tw.Write(copyBuf[:n]); werr != nil {
				return written, werr
			}
			written += int64(n)
			if tracker != nil {
				tracker.SetCurrentFile(it.RelPath, written, it.Size)
			}
		}
		if err != nil && written < it.Size {
			if errors.Is(err, io.EOF) {
				return written, fmt.Errorf("tamanho incorreto transmitido: %d != %d", written, it.Size)
			}
			return written, err
		}
	}
	return written, nil
}

// streamRemoteSequentialToTar sends it from byte startAt to its end over a
// single GET with idle watchdog, reconnecting with Range from where it
// stopped if the connection drops mid-file.
func streamRemoteSequentialToTar(
	ctx context.Context,
	client *anitsu.Client,
	it paths.PlannedItem,
	startAt int64,
	tw *tar.Writer,
	copyBuf []byte,
	tracker *Tracker,
) error {
	var (
		written         = startAt
		consecutiveErrs int
		retryMsg        string
	)
	const maxSeqErrs = 8
	for written < it.Size {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if tracker != nil && !tracker.WaitIfPaused(ctx.Done()) {
			return context.Canceled
		}
		reqCtx, reqCancel := context.WithCancel(ctx)
		resp, err := client.OpenDownload(reqCtx, it.RemotePath, written, -1)
		if err != nil {
			reqCancel()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			consecutiveErrs++
			if consecutiveErrs >= maxSeqErrs {
				return err
			}
			if tracker != nil {
				retryMsg = fmt.Sprintf("↻ Reconectando stream sequencial (%d/%d)…", consecutiveErrs, maxSeqErrs)
				tracker.SetActivity(retryMsg)
			}
			SleepTransferBackoff(ctx, consecutiveErrs-1)
			continue
		}
		if written > 0 && resp.StatusCode != http.StatusPartialContent {
			_ = resp.Body.Close()
			reqCancel()
			return errors.New("conexão interrompida durante stream sequencial e servidor não suportou Range para retomar")
		}
		if written > 0 {
			// Bytes from any other offset would land in the tar unnoticed.
			if crStart, ok := anitsu.ParseContentRangeStart(resp.Header.Get("Content-Range")); !ok || crStart != written {
				_ = resp.Body.Close()
				reqCancel()
				return fmt.Errorf("Content-Range inesperado ao retomar stream (%s, esperado início %d)", resp.Header.Get("Content-Range"), written)
			}
		}
		var readErr error
		for {
			if ctx.Err() != nil {
				readErr = ctx.Err()
				break
			}
			if tracker != nil && !tracker.WaitIfPaused(ctx.Done()) {
				readErr = context.Canceled
				break
			}
			n, rerr := ReadOnceWithIdleTimeout(reqCtx, resp.Body, reqCancel, copyBuf, GetReadIdleTimeout())
			if n > 0 {
				consecutiveErrs = 0
				if tracker != nil && retryMsg != "" {
					tracker.ClearActivity(retryMsg)
					retryMsg = ""
				}
				remain := it.Size - written
				if int64(n) > remain {
					n = int(remain)
				}
				if _, werr := tw.Write(copyBuf[:n]); werr != nil {
					_ = resp.Body.Close()
					reqCancel()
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
				readErr = rerr
				break
			}
		}
		_ = resp.Body.Close()
		reqCancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(readErr, context.Canceled) {
			return readErr
		}
		if written < it.Size {
			if errors.Is(readErr, ErrReadIdleTimeout) {
				client.CloseIdleDownloads()
			}
			consecutiveErrs++
			if consecutiveErrs >= maxSeqErrs {
				if readErr != nil {
					return readErr
				}
				return fmt.Errorf("stream sequencial incompleto: %d/%d bytes", written, it.Size)
			}
			if tracker != nil {
				retryMsg = fmt.Sprintf("↻ Retomando stream (%d/%d)…", consecutiveErrs, maxSeqErrs)
				tracker.SetActivity(retryMsg)
			}
			SleepTransferBackoff(ctx, consecutiveErrs-1)
		}
	}
	return nil
}

const gdriveChunkUploadMsg = "↑ Enviando chunk p/ Google Drive…"

type countingProgressWriter struct {
	dst     io.Writer
	tracker *Tracker
}

func (w *countingProgressWriter) Write(p []byte) (int, error) {
	var (
		timer   *time.Timer
		flagged atomic.Bool
	)
	if w.tracker != nil {
		timer = time.AfterFunc(2*time.Second, func() {
			flagged.Store(true)
			w.tracker.SetActivity(gdriveChunkUploadMsg)
		})
	}
	n, err := w.dst.Write(p)
	if timer != nil {
		timer.Stop()
		if flagged.Load() {
			w.tracker.ClearActivity(gdriveChunkUploadMsg)
		}
	}
	if n > 0 && w.tracker != nil {
		w.tracker.AddBytes(int64(n))
	}
	return n, err
}

func scanLinesOrCR(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	for i, b := range data {
		if b == '\n' || b == '\r' {
			return i + 1, data[:i], nil
		}
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func cleanRcloneLogLine(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	// Strip standard rclone "YYYY/MM/DD HH:MM:SS " prefix (20 chars) for narrow terminals.
	if len(s) >= 20 && s[4] == '/' && s[7] == '/' && s[10] == ' ' && s[13] == ':' && s[16] == ':' && s[19] == ' ' {
		s = strings.TrimSpace(s[20:])
	}
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}
