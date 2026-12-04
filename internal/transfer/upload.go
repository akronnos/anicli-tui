package transfer

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"anicli-tui/internal/crypto"
	"anicli-tui/internal/paths"
)

// ExpandLocalPath expands a leading "~" or "~/" into the current user's home directory.
func ExpandLocalPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if s == "~" || strings.HasPrefix(s, "~/") || strings.HasPrefix(s, "~\\") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if s == "~" {
				return home
			}
			return filepath.Join(home, s[2:])
		}
	}
	return s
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

	if opts.Reencode.Enabled {
		type uploadEncJob struct {
			planIdx  int
			decision ReencodeDecision
		}
		var jobs []uploadEncJob
		var skippedCount int
		var skippedCodecs []string
		var totalRawVideo int64
		for i, it := range plan.Items {
			if !IsVideoFile(it.LocalPath) {
				continue
			}
			dec := DecideLocalReencode(ctx, it.LocalPath, opts.Reencode)
			if dec.SkipAll {
				skippedCount++
				if dec.DetectedCodec != "" {
					skippedCodecs = append(skippedCodecs, dec.DetectedCodec)
				}
				continue
			}
			jobs = append(jobs, uploadEncJob{planIdx: i, decision: dec})
			totalRawVideo += it.Size
		}
		if len(jobs) > 0 {
			tmpDir, availBytes, derr := CreateReencodeTempDir(opts.Reencode, "anicli-upload-reenc-")
			if derr != nil {
				return fail(fmt.Errorf("criar pasta temporária re-encode: %w", derr))
			}
			defer os.RemoveAll(tmpDir)
			if availBytes > 0 && availBytes < 64<<20 && uint64(totalRawVideo) > availBytes {
				return fail(fmt.Errorf("espaço em disco insuficiente em %s (%s livres)", tmpDir, FormatBytes(int64(availBytes))))
			}

			names := make([]string, len(jobs))
			sizes := make([]int64, len(jobs))
			for ji, j := range jobs {
				names[ji] = plan.Items[j.planIdx].RelPath
				sizes[ji] = plan.Items[j.planIdx].Size
			}
			tracker.InitFiles(names, sizes)
			tracker.SetTotalBytes(totalRawVideo)
			stageMsg := fmt.Sprintf("Re-encodando %d vídeo(s) com FFmpeg...", len(jobs))
			if skippedCount > 0 {
				stageMsg = fmt.Sprintf("Re-encodando %d vídeo(s) (%d em %s, pulado(s))...", len(jobs), skippedCount, FormatSkippedCodecsSummary(skippedCodecs, opts.Reencode))
			}
			tracker.SetStage(StageTranscoding, stageMsg)

			for ji, j := range jobs {
				if ctx.Err() != nil {
					return fail(ctx.Err())
				}
				if !tracker.WaitIfPaused(ctx.Done()) {
					return fail(context.Canceled)
				}
				it := plan.Items[j.planIdx]
				outRel := ReencodeOutputRelPath(it.RelPath)
				reencPath := filepath.Join(tmpDir, fmt.Sprintf("enc-%d.mkv", ji))

				tracker.UpdateFile(it.RelPath, 0, it.Size, "re-enc", "")
				if rerr := ReencodeFile(ctx, it.LocalPath, reencPath, j.decision.EffectiveOpts, tracker, outRel); rerr != nil {
					return fail(rerr)
				}
				st, serr := os.Stat(reencPath)
				if serr != nil {
					return fail(serr)
				}
				plan.Items[j.planIdx].LocalPath = reencPath
				plan.Items[j.planIdx].RelPath = outRel
				plan.Items[j.planIdx].Size = st.Size()
				tracker.AddBytes(it.Size)
				tracker.UpdateFile(it.RelPath, it.Size, it.Size, "ok", "")
				tracker.IncDoneFiles()
			}
			paths.SortPlanned(plan.Items)
		} else if skippedCount > 0 {
			tracker.SetActivity(fmt.Sprintf("Todos %d vídeo(s) em %s — enviando direto", skippedCount, FormatSkippedCodecsSummary(skippedCodecs, opts.Reencode)))
		}
	}

	return streamSourceToRemote(ctx, nil, plan, opts, started)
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
