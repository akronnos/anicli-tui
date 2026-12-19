package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"anicli-tui/internal/crypto"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/paths"
)

// ExpandLocalPath expands a leading "~" or "~/" into the current user's home directory.
func ExpandLocalPath(raw string) string {
	return paths.ExpandLocalPath(raw)
}

type localResolvedTarget struct {
	absPath string
	isDir   bool
	size    int64
}

type localCollectedFile struct {
	localPath string
	relSegs   []string
	size      int64
}

// BuildLocalPlan walks local file and directory targets into a sorted paths.Plan
// preserving the common ancestor folder at the root of the archive.
func BuildLocalPlan(targets []string) (paths.Plan, error) {
	if len(targets) == 0 {
		return paths.Plan{}, errors.New("informe ao menos um arquivo ou diretório local")
	}

	resolved := make([]localResolvedTarget, 0, len(targets))
	for _, raw := range targets {
		p := ExpandLocalPath(raw)
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return paths.Plan{}, fmt.Errorf("caminho inválido %q: %w", raw, err)
		}
		st, err := os.Stat(abs)
		if err != nil {
			return paths.Plan{}, fmt.Errorf("acessar %q: %w", raw, err)
		}
		resolved = append(resolved, localResolvedTarget{
			absPath: abs,
			isDir:   st.IsDir(),
			size:    st.Size(),
		})
	}
	if len(resolved) == 0 {
		return paths.Plan{}, errors.New("informe ao menos um arquivo ou diretório local")
	}

	// Single directory target: preserve that exact directory as the LCA root
	// inside the container even if it only contains a single subfolder (e.g.
	// uploading ".../Re-Zero" containing only "Season 1/ep01.mkv" keeps "Re-Zero/Season 1/ep01.mkv").
	if len(resolved) == 1 && resolved[0].isDir {
		rootAbs := filepath.Clean(resolved[0].absPath)
		rootName := paths.SafeName(filepath.Base(rootAbs))
		if rootName == "" || rootName == "arquivo" {
			rootName = "backup"
		}
		var items []paths.PlannedItem
		err := filepath.WalkDir(rootAbs, func(cur string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return werr
			}
			if d.IsDir() {
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil {
				return ierr
			}
			if !info.Mode().IsRegular() {
				return nil
			}
			rel, rerr := filepath.Rel(rootAbs, cur)
			if rerr != nil {
				return rerr
			}
			segs := splitSlashSafe(rel)
			allSegs := append([]string{rootName}, segs...)
			items = append(items, paths.PlannedItem{
				LocalPath: cur,
				RelPath:   strings.Join(allSegs, "/"),
				Size:      info.Size(),
			})
			return nil
		})
		if err != nil {
			return paths.Plan{}, fmt.Errorf("listar diretório %q: %w", targets[0], err)
		}
		if len(items) == 0 {
			return paths.Plan{}, fmt.Errorf("nenhum arquivo encontrado em %q", targets[0])
		}
		paths.SortPlanned(items)
		return paths.Plan{
			CommonDirPath: rootAbs,
			CommonDirName: rootName,
			Items:         items,
		}, nil
	}

	// Single file target.
	if len(resolved) == 1 && !resolved[0].isDir {
		name := paths.SafeName(filepath.Base(resolved[0].absPath))
		return paths.Plan{
			CommonDirPath: "",
			CommonDirName: "",
			Items: []paths.PlannedItem{{
				LocalPath: resolved[0].absPath,
				RelPath:   name,
				Size:      resolved[0].size,
			}},
		}, nil
	}

	// Multiple local targets: find deepest common ancestor across parent directories
	// (so sibling dirs A and B under Parent become Parent/A/... and Parent/B/...
	// with CommonDirName = Parent).
	var collected []localCollectedFile
	seenLocal := make(map[string]struct{}, 64)
	var commonAnchor []string

	for i, rt := range resolved {
		anchorDir := filepath.Dir(rt.absPath)
		anchorSegs := splitLocalDirSegments(anchorDir)
		if i == 0 {
			commonAnchor = anchorSegs
		} else {
			limit := len(commonAnchor)
			if len(anchorSegs) < limit {
				limit = len(anchorSegs)
			}
			k := 0
			for k < limit && commonAnchor[k] == anchorSegs[k] {
				k++
			}
			commonAnchor = commonAnchor[:k]
		}

		if !rt.isDir {
			if _, dup := seenLocal[rt.absPath]; dup {
				continue
			}
			seenLocal[rt.absPath] = struct{}{}
			collected = append(collected, localCollectedFile{
				localPath: rt.absPath,
				relSegs:   splitLocalDirSegments(rt.absPath),
				size:      rt.size,
			})
			continue
		}

		err := filepath.WalkDir(rt.absPath, func(cur string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return werr
			}
			if d.IsDir() {
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil {
				return ierr
			}
			if !info.Mode().IsRegular() {
				return nil
			}
			if _, dup := seenLocal[cur]; dup {
				return nil
			}
			seenLocal[cur] = struct{}{}
			collected = append(collected, localCollectedFile{
				localPath: cur,
				relSegs:   splitLocalDirSegments(cur),
				size:      info.Size(),
			})
			return nil
		})
		if err != nil {
			return paths.Plan{}, fmt.Errorf("listar diretório %q: %w", rt.absPath, err)
		}
	}

	if len(collected) == 0 {
		return paths.Plan{}, errors.New("nenhum arquivo encontrado nos caminhos selecionados")
	}

	allAnimeDirs := len(resolved) > 1
	for _, rt := range resolved {
		if !rt.isDir || paths.IsBucketFolderName(filepath.Base(rt.absPath)) {
			allAnimeDirs = false
			break
		}
	}

	stripCount := 0
	commonDirName := ""
	commonDirPath := ""
	if len(commonAnchor) > 0 {
		if allAnimeDirs {
			stripCount = len(commonAnchor)
		} else {
			stripCount = len(commonAnchor) - 1
		}
		commonDirName = paths.SafeName(commonAnchor[len(commonAnchor)-1])
		commonDirPath = "/" + strings.Join(commonAnchor, "/")
	}

	items := make([]paths.PlannedItem, 0, len(collected))
	for _, c := range collected {
		segs := c.relSegs
		if stripCount > 0 && stripCount < len(segs) {
			segs = segs[stripCount:]
		}
		safeSegs := make([]string, 0, len(segs))
		for _, s := range segs {
			if ss := paths.SafeName(s); ss != "" {
				safeSegs = append(safeSegs, ss)
			}
		}
		items = append(items, paths.PlannedItem{
			LocalPath: c.localPath,
			RelPath:   strings.Join(safeSegs, "/"),
			Size:      c.size,
		})
	}
	paths.SortPlanned(items)
	return paths.Plan{
		CommonDirPath: commonDirPath,
		CommonDirName: commonDirName,
		Items:         items,
	}, nil
}

// UploadLocalToRemote packs local directories/files into a POSIX tar archive
// with an embedded PAX index (ANICLI-IDX-V1), encrypts it with OpenSSL
// AES-256-CBC/PBKDF2, and streams it to an rclone remote (optionally
// re-encoding video files with FFmpeg first).
func UploadLocalToRemote(ctx context.Context, targets []string, opts StreamOptions) (StreamResult, error) {
	started := time.Now()
	plan, err := BuildLocalPlan(targets)
	if err != nil {
		if opts.Tracker != nil {
			opts.Tracker.SetError(err)
		}
		return StreamResult{}, err
	}

	container, remoteTarget := ResolveRemoteTarget(opts, plan)
	tracker := opts.Tracker
	if tracker == nil {
		tracker = NewTracker(container, nil)
		opts.Tracker = tracker
	}
	fail := func(ferr error) (StreamResult, error) {
		if errors.Is(ferr, context.Canceled) {
			tracker.SetStage(StageCancelled, "Upload cancelado")
		} else {
			tracker.SetError(ferr)
		}
		return StreamResult{}, ferr
	}

	if strings.TrimSpace(opts.RemoteDir) == "" {
		return fail(errors.New("caminho remoto rclone não configurado (use --remote ou `anicli config set default_remote gdrive:pasta`)"))
	}
	if opts.Password == "" {
		return fail(crypto.ErrEmptyPassword)
	}
	rcloneBin := opts.RcloneBin
	if rcloneBin == "" {
		rcloneBin = "rclone"
	}
	if _, err := exec.LookPath(rcloneBin); err != nil {
		return fail(fmt.Errorf("executável `%s` não encontrado no PATH: instale o rclone primeiro", rcloneBin))
	}
	if opts.Reencode.Enabled {
		if _, err := ResolveFFmpeg(opts.Reencode.Bin); err != nil {
			return fail(err)
		}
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

	if opts.Reencode.Enabled {
		cleanup, rerr := ReencodeLocalPlanItems(ctx, &plan, opts, tracker)
		if cleanup != nil {
			defer cleanup()
		}
		if rerr != nil {
			return fail(rerr)
		}
	}

	return streamSourceToRemote(ctx, nil, plan, opts, started)
}

// ReencodeLocalPlanItems transcodes any video entries in plan with LocalPath != ""
// or seekable OpenStream != nil (e.g. Nyaa direct HTTP swarm) according to opts.Reencode,
// updating their LocalPath/OpenStream, RelPath, and Size in place. When
// opts.Reencode.TempRemote is set, each encoded file is uploaded immediately to the
// scratch remote and removed locally so local disk only holds one episode at a time.
func ReencodeLocalPlanItems(ctx context.Context, plan *paths.Plan, opts StreamOptions, tracker *Tracker) (cleanup func(), err error) {
	if !opts.Reencode.Enabled || plan == nil || len(plan.Items) == 0 {
		return nil, nil
	}
	type localEncJob struct {
		planIdx  int
		decision ReencodeDecision
		isStream bool
	}
	var jobs []localEncJob
	var skippedCount int
	var skippedCodecs []string
	var totalRawVideo int64
	normOpts := opts.Reencode.withDefaults()

	for i, it := range plan.Items {
		if it.IsCover || it.IsDir || !IsVideoFile(it.RelPath) {
			continue
		}
		if it.LocalPath != "" {
			dec := DecideLocalReencode(ctx, it.LocalPath, opts.Reencode)
			if dec.SkipAll {
				skippedCount++
				if dec.DetectedCodec != "" {
					skippedCodecs = append(skippedCodecs, dec.DetectedCodec)
				}
				continue
			}
			jobs = append(jobs, localEncJob{planIdx: i, decision: dec})
			totalRawVideo += it.Size
			continue
		}
		if it.OpenStream != nil {
			dec := ReencodeDecision{EffectiveOpts: normOpts}
			if opts.Reencode.HasSkipRules() && opts.Reencode.HTTPInput {
				if url, closeHTTP, herr := StartHTTPReadSeekerServer(ctx, it.RelPath, it.Size, func(rctx context.Context) (io.ReadSeeker, error) {
					rc, oerr := it.OpenStream(rctx)
					if oerr != nil {
						return nil, oerr
					}
					rs, ok := rc.(io.ReadSeeker)
					if !ok {
						_ = rc.Close()
						return nil, errors.New("stream não suporta Seek para entrada HTTP")
					}
					return rs, nil
				}); herr == nil {
					pctx, cancelProbe := context.WithTimeout(ctx, 45*time.Second)
					uinfo, uerr := inspect.InspectURLWithFFprobe(pctx, url, siblingFFprobe(opts.Reencode.Bin), it.RelPath, it.Size)
					cancelProbe()
					closeHTTP()
					dec = DecideReencodeFromInfo(uinfo, uerr, opts.Reencode)
					if dec.SkipAll {
						skippedCount++
						if dec.DetectedCodec != "" {
							skippedCodecs = append(skippedCodecs, dec.DetectedCodec)
						}
						continue
					}
				}
			}
			jobs = append(jobs, localEncJob{planIdx: i, decision: dec, isStream: true})
			totalRawVideo += it.Size
		}
	}
	if len(jobs) == 0 {
		if skippedCount > 0 && tracker != nil {
			tracker.SetActivity(fmt.Sprintf("Todos %d vídeo(s) em %s — enviando direto", skippedCount, FormatSkippedCodecsSummary(skippedCodecs, opts.Reencode)))
		}
		return nil, nil
	}

	scratch, serr := NewRcloneScratchSession(opts.Reencode.TempRemote, opts.RcloneBin, opts.RcloneFlags, opts.DriveChunkSize, tracker)
	if serr != nil {
		return nil, serr
	}

	tmpDir, availBytes, derr := CreateReencodeTempDir(opts.Reencode, "anicli-local-reenc-")
	if derr != nil {
		if scratch != nil {
			scratch.Cleanup()
		}
		return nil, fmt.Errorf("criar pasta temporária re-encode: %w", derr)
	}
	cleanupFn := func() {
		if tmpDir != "" {
			_ = os.RemoveAll(tmpDir)
		}
		if scratch != nil {
			scratch.Cleanup()
		}
	}
	if scratch == nil && availBytes > 0 && availBytes < 64<<20 && uint64(totalRawVideo) > availBytes {
		cleanupFn()
		return nil, fmt.Errorf("espaço em disco insuficiente em %s (%s livres)", tmpDir, FormatBytes(int64(availBytes)))
	}

	if tracker != nil {
		names := make([]string, len(jobs))
		sizes := make([]int64, len(jobs))
		for ji, j := range jobs {
			names[ji] = plan.Items[j.planIdx].RelPath
			sizes[ji] = plan.Items[j.planIdx].Size
		}
		tracker.InitFiles(names, sizes)
		tracker.SetTotalBytes(totalRawVideo)
		stageMsg := fmt.Sprintf("Re-encodando %d vídeo(s) com FFmpeg...", len(jobs))
		if scratch != nil {
			stageMsg = fmt.Sprintf("Re-encodando %d vídeo(s) (temp_remote)...", len(jobs))
		}
		if skippedCount > 0 {
			stageMsg = fmt.Sprintf("%s (%d em %s, pulado(s))", stageMsg, skippedCount, FormatSkippedCodecsSummary(skippedCodecs, opts.Reencode))
		}
		tracker.SetStage(StageTranscoding, stageMsg)
	}

	for ji, j := range jobs {
		if ctx.Err() != nil {
			return cleanupFn, ctx.Err()
		}
		if tracker != nil && !tracker.WaitIfPaused(ctx.Done()) {
			return cleanupFn, context.Canceled
		}
		it := plan.Items[j.planIdx]
		outRel := ReencodeOutputRelPath(it.RelPath)
		encName := fmt.Sprintf("enc-%d.mkv", ji)
		if scratch != nil {
			encName = "enc-current.mkv"
		}
		reencPath := filepath.Join(tmpDir, encName)

		if tracker != nil {
			tracker.UpdateFile(it.RelPath, 0, it.Size, "re-enc", "")
		}

		if j.isStream {
			url, closeHTTP, herr := StartHTTPReadSeekerServer(ctx, it.RelPath, it.Size, func(rctx context.Context) (io.ReadSeeker, error) {
				rc, oerr := it.OpenStream(rctx)
				if oerr != nil {
					return nil, oerr
				}
				rs, ok := rc.(io.ReadSeeker)
				if !ok {
					_ = rc.Close()
					return nil, errors.New("stream não suporta Seek para entrada HTTP")
				}
				return rs, nil
			})
			if herr != nil {
				return cleanupFn, herr
			}
			rerr := ReencodeFile(ctx, url, reencPath, j.decision.EffectiveOpts, tracker, outRel)
			closeHTTP()
			if rerr != nil {
				return cleanupFn, rerr
			}
		} else {
			if rerr := ReencodeFile(ctx, it.LocalPath, reencPath, j.decision.EffectiveOpts, tracker, outRel); rerr != nil {
				return cleanupFn, rerr
			}
		}

		if scratch != nil {
			sz, openFn, stErr := scratch.StageEncodedFile(ctx, reencPath, fmt.Sprintf("enc-%d.mkv", ji), outRel)
			if stErr != nil {
				_ = os.Remove(reencPath)
				return cleanupFn, stErr
			}
			plan.Items[j.planIdx].LocalPath = ""
			plan.Items[j.planIdx].OpenStream = openFn
			plan.Items[j.planIdx].RelPath = outRel
			plan.Items[j.planIdx].Size = sz
		} else {
			st, serr := os.Stat(reencPath)
			if serr != nil {
				return cleanupFn, serr
			}
			plan.Items[j.planIdx].LocalPath = reencPath
			plan.Items[j.planIdx].OpenStream = nil
			plan.Items[j.planIdx].RelPath = outRel
			plan.Items[j.planIdx].Size = st.Size()
		}
		if tracker != nil {
			tracker.AddBytes(it.Size)
			tracker.UpdateFile(it.RelPath, it.Size, it.Size, "ok", "")
			tracker.IncDoneFiles()
		}
	}
	paths.SortPlanned(plan.Items)
	return cleanupFn, nil
}

func splitLocalDirSegments(absPath string) []string {
	clean := filepath.ToSlash(filepath.Clean(absPath))
	vol := filepath.VolumeName(absPath)
	if vol != "" {
		clean = strings.TrimPrefix(clean, filepath.ToSlash(vol))
	}
	parts := strings.Split(strings.Trim(clean, "/"), "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" && p != "." {
			out = append(out, p)
		}
	}
	return out
}

func splitSlashSafe(rel string) []string {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			continue
		}
		if s := paths.SafeName(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}
