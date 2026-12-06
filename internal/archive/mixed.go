package archive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// MixedDownloadOptions configures consolidated downloading across any combination
// of Anitsu remote items, remote .tar.enc partial entries, and local files.
type MixedDownloadOptions struct {
	DestDir        string
	RemotePassword string
	IndexCache     map[string]*ArchiveIndex
	IncludeCovers  bool
	IncludeOST     bool
	Force          bool
	Threads        int
	Concurrency    int
	RcloneBin      string
	RcloneFlags    []string
	Reencode         transfer.ReencodeOptions
	Catalog          []catalog.Entry
	NyaaBaseURL      string
	TorrentSeedRatio float64
	Tracker          *transfer.Tracker
}

// MixedStreamOptions configures streaming any combination of Anitsu items,
// remote .tar.enc partial entries, local files, and Nyaa torrents into one encrypted .tar.enc.
type MixedStreamOptions struct {
	transfer.StreamOptions
	IncludeCovers  bool
	IncludeOST     bool
	Catalog        []catalog.Entry
	SourcePassword string
	IndexCache     map[string]*ArchiveIndex
	NyaaBaseURL    string
	NyaaStageFirst bool
}

type archiveSelectGroup struct {
	Archive      string
	FullArchive  bool
	SelectPaths  []string
	Selector     string
	DestOverride string
}

func groupRemotePartials(remotes []paths.ParsedTarget) []archiveSelectGroup {
	order := make([]string, 0, len(remotes))
	byKey := make(map[string]*archiveSelectGroup, len(remotes))
	for _, r := range remotes {
		inner := strings.Trim(strings.ReplaceAll(r.InnerPath, "\\", "/"), "/")
		destOvr := paths.CleanDestOverride(r.DestOverride)

		// Entries with explicit "=> dest" overrides stay isolated per (archive, selector, dest)
		// so each group retains its exact selector prefix when rebasing paths.
		key := r.RemoteArchive + "\x00"
		if destOvr != "" {
			key = r.RemoteArchive + "\x00" + inner + "\x00" + destOvr
		}

		g, ok := byKey[key]
		if !ok {
			g = &archiveSelectGroup{
				Archive:      r.RemoteArchive,
				Selector:     inner,
				DestOverride: destOvr,
			}
			byKey[key] = g
			order = append(order, key)
		}
		if inner == "" {
			g.FullArchive = true
			g.SelectPaths = nil
			continue
		}
		if !g.FullArchive {
			g.SelectPaths = append(g.SelectPaths, inner)
		}
	}
	out := make([]archiveSelectGroup, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	return out
}

func walkStagedDirItems(root string) ([]paths.PlannedItem, error) {
	cleanRoot := filepath.Clean(root)
	var items []paths.PlannedItem
	err := filepath.WalkDir(cleanRoot, func(cur string, d fs.DirEntry, werr error) error {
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
		rel, rerr := filepath.Rel(cleanRoot, cur)
		if rerr != nil {
			return rerr
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		cleanParts := make([]string, 0, len(parts))
		for _, p := range parts {
			if p == "" || p == "." || p == ".." {
				continue
			}
			cleanParts = append(cleanParts, paths.SafeName(p))
		}
		if len(cleanParts) == 0 {
			return nil
		}
		items = append(items, paths.PlannedItem{
			LocalPath: cur,
			RelPath:   strings.Join(cleanParts, "/"),
			Size:      info.Size(),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}

func sanitizeArchiveRelPath(raw string) (string, error) {
	if _, err := crypto.SafeJoinExtract(".", raw); err != nil {
		return "", err
	}
	cleaned := path.Clean(strings.Trim(strings.ReplaceAll(raw, "\\", "/"), "/"))
	parts := strings.Split(cleaned, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			continue
		}
		if sn := paths.SafeName(p); sn != "" {
			out = append(out, sn)
		}
	}
	if len(out) == 0 {
		return "", fmt.Errorf("caminho de entrada inválido no contêiner: %q", raw)
	}
	return strings.Join(out, "/"), nil
}

func buildZeroDiskRemoteStreamItems(
	ctx context.Context,
	groups []archiveSelectGroup,
	password string,
	cache map[string]*ArchiveIndex,
	opts transfer.StreamOptions,
	tracker *transfer.Tracker,
) ([]paths.PlannedItem, func(), error) {
	if len(groups) == 0 {
		return nil, nil, nil
	}
	if password == "" {
		return nil, nil, crypto.ErrEmptyPassword
	}

	sources := make(map[string]*RemoteSource, len(groups))
	idxMap := make(map[string]*ArchiveIndex, len(groups))
	cleanup := func() {
		for _, s := range sources {
			if s != nil {
				_ = s.Close()
			}
		}
	}

	var items []paths.PlannedItem
	for _, grp := range groups {
		idx := idxMap[grp.Archive]
		if idx == nil && cache != nil {
			idx = cache[grp.Archive]
		}
		if idx == nil || len(idx.KeyMat.Key) == 0 {
			var knownSize int64
			if idx != nil && idx.CipherSize > 0 {
				knownSize = idx.CipherSize
			}
			_, archName := SplitRemoteParent(grp.Archive)
			if tracker != nil {
				tracker.SetStage(transfer.StageScanning, fmt.Sprintf("Lendo índice de %s…", nonEmptyArchiveSel(archName)))
			}
			peekSrc, err := openRemoteSource(ctx, grp.Archive, opts.RcloneBin, opts.RcloneFlags, knownSize, openModePeek)
			if err != nil {
				return nil, cleanup, err
			}
			peeked, perr := peekFromSource(ctx, peekSrc, password, time.Now(), func(count int, _ crypto.TarEntryMeta) {
				if tracker != nil {
					tracker.SetActivity(fmt.Sprintf("Lendo índice: %d arquivo(s)…", count))
				}
			})
			_ = peekSrc.Close()
			if tracker != nil {
				tracker.SetActivity("")
			}
			if perr != nil {
				return nil, cleanup, perr
			}
			idx = peeked
			idxMap[grp.Archive] = idx
		}

		streamSrc := sources[grp.Archive]
		if streamSrc == nil {
			s, err := openRemoteSource(ctx, grp.Archive, opts.RcloneBin, opts.RcloneFlags, idx.CipherSize, openModeStream)
			if err != nil {
				return nil, cleanup, err
			}
			sources[grp.Archive] = s
			streamSrc = s
		}

		var sel []string
		if !grp.FullArchive {
			sel = grp.SelectPaths
		}
		matched := FilterEntries(idx.Entries, sel)
		if len(matched) == 0 {
			return nil, cleanup, errors.New("nenhum arquivo no contêiner corresponde à seleção informada")
		}
		sort.Slice(matched, func(i, j int) bool {
			return matched[i].DataOffset < matched[j].DataOffset
		})

		sOpts := RemoteStreamOptions{
			Threads:        opts.Threads,
			RAMBufferBytes: int64(opts.RAMBufferMB) * 1024 * 1024,
			Tracker:        tracker,
		}
		km := idx.KeyMat
		src := streamSrc
		for _, e := range matched {
			safeRel, serr := sanitizeArchiveRelPath(e.Path)
			if serr != nil {
				return nil, cleanup, serr
			}
			mappedRel := safeRel
			preserveRel := false
			if grp.DestOverride != "" {
				mappedRel = paths.RebaseRelPathWithOverride(safeRel, grp.Selector, grp.DestOverride)
				preserveRel = true
			}
			entry := e
			items = append(items, paths.PlannedItem{
				RelPath:         mappedRel,
				PreserveRelPath: preserveRel,
				Size:            entry.Size,
				OpenStream: func(streamCtx context.Context) (io.ReadCloser, error) {
					return transfer.NewSeekableStreamReader(streamCtx, entry.Size, 256*1024, func(reqCtx context.Context, off int64) (io.ReadCloser, error) {
						return openArchiveEntryReader(reqCtx, src, km, entry.DataOffset+off, entry.Size-off, sOpts)
					}), nil
				},
			})
		}
	}

	return items, cleanup, nil
}

func firstPathSegment(rel string) string {
	trimmed := strings.Trim(strings.ReplaceAll(rel, "\\", "/"), "/")
	if trimmed == "" {
		return ""
	}
	if idx := strings.IndexByte(trimmed, '/'); idx >= 0 {
		return trimmed[:idx]
	}
	return ""
}

func commonTopAnimeSegment(items []paths.PlannedItem) string {
	if len(items) == 0 {
		return ""
	}
	first := firstPathSegment(items[0].RelPath)
	if first == "" || paths.IsBucketFolderName(first) {
		return ""
	}
	for _, it := range items[1:] {
		if !strings.EqualFold(firstPathSegment(it.RelPath), first) {
			return ""
		}
	}
	return first
}

// rebaseLocalToAnimeRoot preserves relative ancestor subpaths inside singleAnimeRoot
// when present on disk (e.g. ".../Re-Zero/[2024] S3/[group]/ep.mkv" -> "Re-Zero/[2024] S3/[group]/ep.mkv"),
// or nests local folders/files cleanly under singleAnimeRoot when not yet rooted there.
func rebaseLocalToAnimeRoot(items []paths.PlannedItem, singleAnimeRoot string) []paths.PlannedItem {
	if len(items) == 0 || singleAnimeRoot == "" {
		return items
	}
	rootSafe := paths.SafeName(singleAnimeRoot)
	out := make([]paths.PlannedItem, len(items))
	for i, it := range items {
		out[i] = it
		if it.PreserveRelPath {
			continue
		}
		rebased := false
		if it.LocalPath != "" {
			clean := filepath.ToSlash(filepath.Clean(it.LocalPath))
			vol := filepath.VolumeName(it.LocalPath)
			if vol != "" {
				clean = strings.TrimPrefix(clean, filepath.ToSlash(vol))
			}
			segs := strings.Split(strings.Trim(clean, "/"), "/")
			// Scan directory segments closest to leaf first (exclude filename at len-1).
			for idx := len(segs) - 2; idx >= 0; idx-- {
				if strings.EqualFold(paths.SafeName(segs[idx]), rootSafe) {
					safeSegs := make([]string, 0, len(segs)-idx)
					safeSegs = append(safeSegs, rootSafe)
					for _, s := range segs[idx+1:] {
						if sn := paths.SafeName(s); sn != "" {
							safeSegs = append(safeSegs, sn)
						}
					}
					if len(safeSegs) > 1 {
						out[i].RelPath = strings.Join(safeSegs, "/")
						rebased = true
					}
					break
				}
			}
		}
		if rebased {
			continue
		}
		firstSeg := firstPathSegment(it.RelPath)
		if firstSeg == "" || !strings.EqualFold(paths.SafeName(firstSeg), rootSafe) {
			out[i].RelPath = path.Join(rootSafe, strings.TrimLeft(it.RelPath, "/"))
		}
	}
	return out
}

// MergeMixedPlans combines Anitsu planned items, staged remote-archive items,
// and local files into a single consistent paths.Plan without duplicate entries.
func MergeMixedPlans(
	anitsuPlan paths.Plan,
	remoteItems []paths.PlannedItem,
	localPlan paths.Plan,
	archiveFallbackName string,
) paths.Plan {
	return MergeMixedPlansWithNyaa(anitsuPlan, remoteItems, localPlan, paths.Plan{}, archiveFallbackName)
}

// MergeMixedPlansWithNyaa combines Anitsu, staged remote-archive, local, and
// Nyaa planned items into a single consistent paths.Plan without duplicates.
func MergeMixedPlansWithNyaa(
	anitsuPlan paths.Plan,
	remoteItems []paths.PlannedItem,
	localPlan paths.Plan,
	nyaaPlan paths.Plan,
	archiveFallbackName string,
) paths.Plan {
	var rootName, rootPath string
	switch {
	case anitsuPlan.CommonDirName != "":
		rootName = anitsuPlan.CommonDirName
		rootPath = anitsuPlan.CommonDirPath
	case len(remoteItems) > 0:
		if single := commonTopAnimeSegment(remoteItems); single != "" {
			rootName = single
		} else if archiveFallbackName != "" {
			rootName = paths.SafeName(archiveFallbackName)
		}
	case nyaaPlan.CommonDirName != "":
		rootName = nyaaPlan.CommonDirName
	case localPlan.CommonDirName != "":
		rootName = localPlan.CommonDirName
	}

	// Only nest external local/nyaa files/folders when all base targets share a single
	// anime directory (not across multi-anime category buckets like "Animes").
	singleAnimeRoot := commonTopAnimeSegment(anitsuPlan.Items)
	if singleAnimeRoot == "" && len(anitsuPlan.Items) == 0 {
		singleAnimeRoot = commonTopAnimeSegment(remoteItems)
	}

	adjustLooseRemote := func(items []paths.PlannedItem) []paths.PlannedItem {
		if len(items) == 0 || rootName == "" {
			return items
		}
		out := make([]paths.PlannedItem, len(items))
		for i, it := range items {
			out[i] = it
			if it.PreserveRelPath {
				continue
			}
			if !strings.ContainsRune(strings.Trim(it.RelPath, "/"), '/') {
				out[i].RelPath = path.Join(rootName, strings.TrimLeft(it.RelPath, "/"))
			}
		}
		return out
	}

	localAdjusted := rebaseLocalToAnimeRoot(localPlan.Items, singleAnimeRoot)
	if singleAnimeRoot == "" && rootName != "" {
		localAdjusted = adjustLooseRemote(localAdjusted)
	}
	nyaaAdjusted := rebaseNyaaToAnimeRoot(nyaaPlan.Items, singleAnimeRoot)

	var combined []paths.PlannedItem
	seen := make(map[string]int)
	addItems := func(src []paths.PlannedItem) {
		for _, it := range src {
			key := strings.ToLower(strings.Trim(strings.ReplaceAll(it.RelPath, "\\", "/"), "/"))
			if key == "" {
				continue
			}
			if idx, dup := seen[key]; dup {
				combined[idx] = it
				continue
			}
			seen[key] = len(combined)
			combined = append(combined, it)
		}
	}

	addItems(anitsuPlan.Items)
	addItems(adjustLooseRemote(remoteItems))
	addItems(localAdjusted)
	addItems(nyaaAdjusted)
	paths.SortPlanned(combined)

	if rootName == "" && len(combined) > 0 {
		if single := commonTopAnimeSegment(combined); single != "" {
			rootName = single
		}
	}

	return paths.Plan{
		CommonDirPath: rootPath,
		CommonDirName: rootName,
		Items:         combined,
	}
}

func rebaseNyaaToAnimeRoot(items []paths.PlannedItem, singleAnimeRoot string) []paths.PlannedItem {
	if len(items) == 0 || singleAnimeRoot == "" {
		return items
	}
	rootSafe := paths.SafeName(singleAnimeRoot)
	out := make([]paths.PlannedItem, len(items))
	for i, it := range items {
		out[i] = it
		if it.PreserveRelPath {
			continue
		}
		trimmed := strings.TrimLeft(strings.ReplaceAll(it.RelPath, "\\", "/"), "/")
		first := firstPathSegment(trimmed)
		if first != "" && strings.EqualFold(paths.SafeName(first), rootSafe) {
			continue
		}
		out[i].RelPath = path.Join(rootSafe, trimmed)
	}
	return out
}

func resolveAnitsuMixedPlan(
	ctx context.Context,
	client *anitsu.Client,
	anitsuTargets []paths.ParsedTarget,
	catEntries []catalog.Entry,
	includeCovers, includeOST bool,
	tracker *transfer.Tracker,
) (paths.Plan, error) {
	if len(anitsuTargets) == 0 {
		return paths.Plan{}, nil
	}
	if client == nil {
		return paths.Plan{}, errors.New("cliente Anitsu não autenticado")
	}
	if tracker != nil {
		tracker.SetStage(transfer.StageScanning, "Mapeando arquivos no Anitsu...")
	}

	var plainPaths []string
	var overrideTargets []paths.ParsedTarget
	for _, at := range anitsuTargets {
		if at.DestOverride != "" {
			overrideTargets = append(overrideTargets, at)
		} else if at.AnitsuPath != "" {
			plainPaths = append(plainPaths, at.AnitsuPath)
		}
	}

	if (includeCovers || includeOST) && len(catEntries) == 0 {
		catEntries, _ = catalog.LoadOrFetch(ctx, false, nil)
	}

	var plan paths.Plan
	if len(plainPaths) > 0 {
		files, err := client.ResolveTargets(ctx, plainPaths, func(n int) {
			if tracker != nil {
				tracker.SetStage(transfer.StageScanning, fmt.Sprintf("%d itens encontrados...", n))
			}
		})
		if err != nil {
			return paths.Plan{}, err
		}
		if len(files) == 0 {
			return paths.Plan{}, errors.New("nenhum arquivo encontrado no Anitsu")
		}
		plan = transfer.BuildPlanWithExtras(ctx, files, transfer.PlanExtrasOptions{
			Client:        client,
			Catalog:       catEntries,
			IncludeCovers: includeCovers,
			IncludeOST:    includeOST,
			OnStatus: func(s string) {
				if tracker != nil {
					tracker.SetStage(transfer.StageCovers, s)
				}
			},
		})
	}

	for _, ot := range overrideTargets {
		files, err := client.ResolveTargets(ctx, []string{ot.AnitsuPath}, func(n int) {
			if tracker != nil {
				tracker.SetStage(transfer.StageScanning, fmt.Sprintf("%d itens encontrados...", n))
			}
		})
		if err != nil {
			return paths.Plan{}, err
		}
		if len(files) == 0 {
			return paths.Plan{}, fmt.Errorf("nenhum arquivo encontrado no Anitsu (%s)", ot.AnitsuPath)
		}
		for _, rf := range files {
			rel := paths.RebaseRelPathWithOverride(rf.RemotePath, ot.AnitsuPath, ot.DestOverride)
			plan.Items = append(plan.Items, paths.PlannedItem{
				RemotePath:      rf.RemotePath,
				RelPath:         rel,
				PreserveRelPath: true,
				Size:            rf.Size,
			})
		}
	}

	if len(plan.Items) == 0 {
		return paths.Plan{}, errors.New("nenhum arquivo encontrado no Anitsu")
	}
	paths.SortPlanned(plan.Items)
	if plan.CommonDirName == "" {
		plan.CommonDirName = commonTopAnimeSegment(plan.Items)
	}
	return plan, nil
}

func buildLocalPlanForTargets(targets []paths.ParsedTarget) (paths.Plan, error) {
	if len(targets) == 0 {
		return paths.Plan{}, nil
	}
	var plainPaths []string
	var overrideTargets []paths.ParsedTarget
	for _, lt := range targets {
		if lt.DestOverride != "" {
			overrideTargets = append(overrideTargets, lt)
		} else if lt.LocalPath != "" {
			plainPaths = append(plainPaths, lt.LocalPath)
		}
	}

	var combined paths.Plan
	if len(plainPaths) > 0 {
		p, err := transfer.BuildLocalPlan(plainPaths)
		if err != nil {
			return paths.Plan{}, err
		}
		combined = p
	}

	for _, ot := range overrideTargets {
		subPlan, err := transfer.BuildLocalPlan([]string{ot.LocalPath})
		if err != nil {
			return paths.Plan{}, err
		}
		selector := subPlan.CommonDirName
		if selector == "" && len(subPlan.Items) == 1 {
			selector = subPlan.Items[0].RelPath
		}
		for _, it := range subPlan.Items {
			it.RelPath = paths.RebaseRelPathWithOverride(it.RelPath, selector, ot.DestOverride)
			it.PreserveRelPath = true
			combined.Items = append(combined.Items, it)
		}
	}

	paths.SortPlanned(combined.Items)
	if combined.CommonDirName == "" {
		combined.CommonDirName = commonTopAnimeSegment(combined.Items)
	}
	return combined, nil
}

func moveMappedTempArchiveFiles(subStage, destDir string, grp archiveSelectGroup, force bool) error {
	items, err := walkStagedDirItems(subStage)
	if err != nil {
		return err
	}
	for _, it := range items {
		mappedRel := paths.RebaseRelPathWithOverride(it.RelPath, grp.Selector, grp.DestOverride)
		dst, serr := crypto.SafeJoinExtract(destDir, mappedRel)
		if serr != nil {
			return serr
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if !force {
			if info, stErr := os.Stat(dst); stErr == nil && !info.IsDir() && info.Size() == it.Size {
				continue
			}
		} else {
			_ = os.Remove(dst)
		}
		if err := os.Rename(it.LocalPath, dst); err != nil {
			return err
		}
	}
	return nil
}

func stageRemoteArchiveGroups(
	ctx context.Context,
	destDir string,
	groups []archiveSelectGroup,
	password string,
	cache map[string]*ArchiveIndex,
	force bool,
	finalStep bool,
	threads int,
	ramBufferMB int,
	rcloneBin string,
	rcloneFlags []string,
	reenc transfer.ReencodeOptions,
	tracker *transfer.Tracker,
) error {
	if len(groups) == 0 {
		return nil
	}
	if password == "" {
		return crypto.ErrEmptyPassword
	}
	for gi, grp := range groups {
		var cachedIdx *ArchiveIndex
		if cache != nil {
			cachedIdx = cache[grp.Archive]
		}
		var knownSize int64
		if cachedIdx != nil {
			knownSize = cachedIdx.CipherSize
		}
		var sel []string
		if !grp.FullArchive {
			sel = grp.SelectPaths
		}
		ropts := RestoreOptions{
			DestDir:           destDir,
			Password:          password,
			SelectPaths:       sel,
			Index:             cachedIdx,
			KnownSize:         knownSize,
			Force:             force,
			SuppressDoneStage: !finalStep || gi < len(groups)-1,
			Threads:           threads,
			RAMBufferMB:       ramBufferMB,
			RcloneBin:         rcloneBin,
			RcloneFlags:       rcloneFlags,
			Reencode:          reenc,
			Tracker:           tracker,
		}
		if grp.DestOverride != "" && !grp.FullArchive {
			g := grp
			ropts.MapRelPath = func(archPath string) string {
				return paths.RebaseRelPathWithOverride(archPath, g.Selector, g.DestOverride)
			}
		} else if grp.DestOverride != "" && grp.FullArchive {
			subStage, err := os.MkdirTemp(destDir, ".anicli-remote-stage-")
			if err != nil {
				return fmt.Errorf("criar pasta temporária de restauração: %w", err)
			}
			ropts.DestDir = subStage
			ropts.Force = true
			_, rerr := Restore(ctx, grp.Archive, ropts)
			if rerr != nil {
				_ = os.RemoveAll(subStage)
				return rerr
			}
			merr := moveMappedTempArchiveFiles(subStage, destDir, grp, force)
			_ = os.RemoveAll(subStage)
			if merr != nil {
				return merr
			}
			continue
		}
		if _, err := Restore(ctx, grp.Archive, ropts); err != nil {
			return err
		}
	}
	return nil
}

// DownloadMixed consolidates Anitsu remote items, remote .tar.enc partial
// entries, local files, and Nyaa torrents into opts.DestDir with optional covers/OST/FFmpeg.
func DownloadMixed(ctx context.Context, client *anitsu.Client, rawTargets []string, opts MixedDownloadOptions) error {
	tg := paths.PartitionAllTargets(rawTargets)
	anitsuPaths, localPaths, remotePartials, nyaaTargets := tg.Anitsu, tg.Locals, tg.Remotes, tg.Nyaas
	if len(anitsuPaths) == 0 && len(localPaths) == 0 && len(remotePartials) == 0 && len(nyaaTargets) == 0 {
		return errors.New("nenhum alvo válido para download")
	}

	destDir := strings.TrimSpace(opts.DestDir)
	if destDir == "" {
		destDir = "."
	}

	groups := groupRemotePartials(remotePartials)
	if len(groups) > 0 && opts.RemotePassword == "" {
		return crypto.ErrEmptyPassword
	}

	tracker := opts.Tracker
	if tracker == nil {
		tracker = transfer.NewTracker("Download", nil)
	}

	// Fast path: pure remote archive restore (with or without FFmpeg HTTP re-encode)
	// writes directly to DestDir without duplicate local temporary copies.
	if len(anitsuPaths) == 0 && len(localPaths) == 0 && len(nyaaTargets) == 0 && len(groups) > 0 {
		return stageRemoteArchiveGroups(ctx, destDir, groups, opts.RemotePassword, opts.IndexCache, opts.Force, true, opts.Threads, 64, opts.RcloneBin, opts.RcloneFlags, opts.Reencode, tracker)
	}

	anitsuPlan, err := resolveAnitsuMixedPlan(ctx, client, tg.AnitsuTargets, opts.Catalog, opts.IncludeCovers, opts.IncludeOST, tracker)
	if err != nil {
		tracker.SetError(err)
		return err
	}

	localPlan, err := buildLocalPlanForTargets(tg.LocalTargets)
	if err != nil {
		tracker.SetError(err)
		return err
	}

	var remoteItems []paths.PlannedItem
	if len(groups) > 0 {
		isFinalRemote := len(anitsuPlan.Items) == 0 && len(localPlan.Items) == 0 && len(nyaaTargets) == 0
		if err := stageRemoteArchiveGroups(ctx, destDir, groups, opts.RemotePassword, opts.IndexCache, opts.Force, isFinalRemote, opts.Threads, 64, opts.RcloneBin, opts.RcloneFlags, opts.Reencode, tracker); err != nil {
			return err
		}
		if isFinalRemote {
			return nil
		}
	}

	var nyaaPrep *nyaa.PreparedTorrentPlan
	var nyaaPlan paths.Plan
	seedHandled := false
	nyaaGroups := nyaa.GroupTargets(nyaaTargets)
	if len(nyaaGroups) > 0 {
		baseURL := strings.TrimSpace(opts.NyaaBaseURL)
		if baseURL == "" {
			if cfg, cerr := config.Load(); cerr == nil {
				baseURL = cfg.NyaaBaseURL
			}
		}
		singleAnime := commonTopAnimeSegment(anitsuPlan.Items)
		if singleAnime == "" && len(anitsuPlan.Items) == 0 {
			singleAnime = commonTopAnimeSegment(remoteItems)
		}
		nyaaPrep, err = nyaa.PrepareDownload(ctx, nyaaGroups, filepath.Join(destDir, ".anicli-torrents"), nyaa.BuildOptions{
			Client:        client,
			BaseURL:       baseURL,
			Catalog:       opts.Catalog,
			IncludeCovers: opts.IncludeCovers,
			IncludeOST:    opts.IncludeOST,
			ContainerName: singleAnime,
			Reencode:      opts.Reencode,
			SeedRatio:     opts.TorrentSeedRatio,
			Tracker:       tracker,
		})
		if err != nil {
			tracker.SetError(err)
			return err
		}
		defer func() {
			if !seedHandled && nyaaPrep.Session != nil {
				nyaaPrep.Session.Close(true)
			}
		}()
		nyaaPlan = nyaaPrep.Plan
	}

	combined := MergeMixedPlansWithNyaa(anitsuPlan, remoteItems, localPlan, nyaaPlan, "")
	if len(combined.Items) == 0 {
		err := errors.New("nenhum arquivo encontrado nos alvos selecionados")
		tracker.SetError(err)
		return err
	}

	// When Reencode is disabled, O(1)-move/link staged torrent data directly into DestDir
	// instead of letting DownloadLocal perform an extra byte-for-byte disk copy.
	if nyaaPrep != nil && !opts.Reencode.Enabled && len(nyaaPrep.MoveReadyPaths) > 0 {
		movedSrcs := make(map[string]bool, len(nyaaPrep.MoveReadyPaths))
		for _, diskPath := range nyaaPrep.MoveReadyPaths {
			movedSrcs[diskPath] = true
		}
		var moveSubset []paths.PlannedItem
		var remain []paths.PlannedItem
		for _, it := range combined.Items {
			if it.LocalPath != "" && movedSrcs[it.LocalPath] {
				moveSubset = append(moveSubset, it)
				continue
			}
			remain = append(remain, it)
		}
		movePrep := *nyaaPrep
		movePrep.Plan.Items = moveSubset
		if err := nyaa.PlaceDownloadedFiles(destDir, &movePrep, opts.TorrentSeedRatio != 0, tracker); err != nil {
			tracker.SetError(err)
			return err
		}
		combined.Items = remain
	}

	if len(combined.Items) > 0 {
		if err := transfer.DownloadLocal(ctx, client, combined, transfer.LocalDownloadOptions{
			DestDir:     destDir,
			Threads:     opts.Threads,
			Concurrency: opts.Concurrency,
			Force:       opts.Force,
			Reencode:    opts.Reencode,
			Tracker:     tracker,
		}); err != nil {
			return err
		}
	}

	if nyaaPrep != nil {
		seedHandled = true
		if err := nyaaPrep.FinishAndCleanup(ctx, tracker); err != nil {
			return err
		}
	}
	return nil
}

// StreamMixed combines Anitsu remote items, remote .tar.enc partial entries,
// local files, and Nyaa torrents into a single encrypted .tar.enc upload stream via rclone.
func StreamMixed(ctx context.Context, client *anitsu.Client, rawTargets []string, opts MixedStreamOptions) (transfer.StreamResult, error) {
	tg := paths.PartitionAllTargets(rawTargets)
	anitsuPaths, localPaths, remotePartials, nyaaTargets := tg.Anitsu, tg.Locals, tg.Remotes, tg.Nyaas
	if len(anitsuPaths) == 0 && len(localPaths) == 0 && len(remotePartials) == 0 && len(nyaaTargets) == 0 {
		return transfer.StreamResult{}, errors.New("nenhum alvo válido para transmissão")
	}

	tracker := opts.Tracker
	if tracker == nil {
		tracker = transfer.NewTracker("Stream", nil)
	}
	opts.Tracker = tracker

	// Pure local path -> delegate straight to UploadLocalToRemote (includes Reencode & Anitsu buckets).
	if len(anitsuPaths) == 0 && len(remotePartials) == 0 && len(nyaaTargets) == 0 && !tg.HasDestOverrides {
		return transfer.UploadLocalToRemote(ctx, localPaths, opts.StreamOptions)
	}

	anitsuPlan, err := resolveAnitsuMixedPlan(ctx, client, tg.AnitsuTargets, opts.Catalog, opts.IncludeCovers, opts.IncludeOST, tracker)
	if err != nil {
		tracker.SetError(err)
		return transfer.StreamResult{}, err
	}

	// Fast zero-disk path for pure Anitsu batches.
	if len(localPaths) == 0 && len(remotePartials) == 0 && len(nyaaTargets) == 0 {
		return transfer.StreamToRemote(ctx, client, anitsuPlan, opts.StreamOptions)
	}

	localPlan, err := buildLocalPlanForTargets(tg.LocalTargets)
	if err != nil {
		tracker.SetError(err)
		return transfer.StreamResult{}, err
	}

	groups := groupRemotePartials(remotePartials)
	var remoteItems []paths.PlannedItem
	var fallbackName string
	if len(groups) > 0 {
		srcPass := opts.SourcePassword
		if srcPass == "" {
			srcPass = opts.Password
		}
		if srcPass == "" {
			tracker.SetError(crypto.ErrEmptyPassword)
			return transfer.StreamResult{}, crypto.ErrEmptyPassword
		}
		_, firstArchFile := SplitRemoteParent(groups[0].Archive)
		fallbackName = strings.TrimSuffix(strings.TrimSuffix(firstArchFile, ".enc"), ".tar")

		if opts.Reencode.Enabled && !opts.Reencode.HTTPInput {
			stageDir, _, serr := transfer.CreateReencodeTempDir(opts.Reencode, "anicli-mixed-stream-")
			if serr != nil {
				tracker.SetError(serr)
				return transfer.StreamResult{}, serr
			}
			defer os.RemoveAll(stageDir)

			var defaultGroups []archiveSelectGroup
			var overrideGroups []archiveSelectGroup
			for _, grp := range groups {
				if grp.DestOverride != "" {
					overrideGroups = append(overrideGroups, grp)
				} else {
					defaultGroups = append(defaultGroups, grp)
				}
			}

			if len(defaultGroups) > 0 {
				defaultStage, derr := os.MkdirTemp(stageDir, "default-")
				if derr != nil {
					tracker.SetError(derr)
					return transfer.StreamResult{}, derr
				}
				if err := stageRemoteArchiveGroups(ctx, defaultStage, defaultGroups, srcPass, opts.IndexCache, true, false, opts.Threads, opts.RAMBufferMB, opts.RcloneBin, opts.RcloneFlags, transfer.ReencodeOptions{}, tracker); err != nil {
					return transfer.StreamResult{}, err
				}
				staged, werr := walkStagedDirItems(defaultStage)
				if werr != nil {
					tracker.SetError(werr)
					return transfer.StreamResult{}, werr
				}
				remoteItems = append(remoteItems, staged...)
			}

			for _, grp := range overrideGroups {
				subStage, oerr := os.MkdirTemp(stageDir, "override-")
				if oerr != nil {
					tracker.SetError(oerr)
					return transfer.StreamResult{}, oerr
				}
				if err := stageRemoteArchiveGroups(ctx, subStage, []archiveSelectGroup{{
					Archive:     grp.Archive,
					FullArchive: grp.FullArchive,
					SelectPaths: grp.SelectPaths,
				}}, srcPass, opts.IndexCache, true, false, opts.Threads, opts.RAMBufferMB, opts.RcloneBin, opts.RcloneFlags, transfer.ReencodeOptions{}, tracker); err != nil {
					return transfer.StreamResult{}, err
				}
				staged, werr := walkStagedDirItems(subStage)
				if werr != nil {
					tracker.SetError(werr)
					return transfer.StreamResult{}, werr
				}
				for _, it := range staged {
					it.RelPath = paths.RebaseRelPathWithOverride(it.RelPath, grp.Selector, grp.DestOverride)
					it.PreserveRelPath = true
					remoteItems = append(remoteItems, it)
				}
			}
		} else {
			items, cleanupRemote, rerr := buildZeroDiskRemoteStreamItems(ctx, groups, srcPass, opts.IndexCache, opts.StreamOptions, tracker)
			if cleanupRemote != nil {
				defer cleanupRemote()
			}
			if rerr != nil {
				if errors.Is(rerr, context.Canceled) {
					tracker.SetStage(transfer.StageCancelled, "Transmissão cancelada")
				} else {
					tracker.SetError(rerr)
				}
				return transfer.StreamResult{}, rerr
			}
			remoteItems = items
		}
	}

	var nyaaPrep *nyaa.PreparedTorrentPlan
	var nyaaPlan paths.Plan
	nyaaGroups := nyaa.GroupTargets(nyaaTargets)
	if len(nyaaGroups) > 0 {
		baseURL := strings.TrimSpace(opts.NyaaBaseURL)
		if baseURL == "" {
			if cfg, cerr := config.Load(); cerr == nil {
				baseURL = cfg.NyaaBaseURL
			}
		}
		overrideRoot := commonTopAnimeSegment(anitsuPlan.Items)
		if overrideRoot == "" && len(anitsuPlan.Items) == 0 {
			overrideRoot = commonTopAnimeSegment(remoteItems)
		}
		if overrideRoot == "" {
			overrideRoot = strings.TrimSpace(opts.ContainerName)
		}
		nyaaPrep, err = nyaa.PrepareStream(ctx, nyaaGroups, nyaa.BuildOptions{
			Client:        client,
			BaseURL:       baseURL,
			Catalog:       opts.Catalog,
			IncludeCovers: opts.IncludeCovers,
			IncludeOST:    opts.IncludeOST,
			ContainerName: overrideRoot,
			Reencode:      opts.Reencode,
			StageFirst:    opts.NyaaStageFirst,
			Tracker:       tracker,
		})
		if err != nil {
			tracker.SetError(err)
			return transfer.StreamResult{}, err
		}
		seedHandled := false
		defer func() {
			if !seedHandled && nyaaPrep.Session != nil {
				nyaaPrep.Session.Close(true)
			}
		}()
		nyaaPlan = nyaaPrep.Plan
	}

	combined := MergeMixedPlansWithNyaa(anitsuPlan, remoteItems, localPlan, nyaaPlan, fallbackName)
	if len(combined.Items) == 0 {
		err := errors.New("nenhum arquivo encontrado nos alvos selecionados")
		tracker.SetError(err)
		return transfer.StreamResult{}, err
	}
	if combined.CommonDirName == "" && strings.TrimSpace(opts.ContainerName) == "" {
		opts.ContainerName = "Selecao-Combinada"
	}

	if opts.Reencode.Enabled {
		reencCleanup, rerr := transfer.ReencodeLocalPlanItems(ctx, &combined, opts.StreamOptions, tracker)
		if reencCleanup != nil {
			defer reencCleanup()
		}
		if rerr != nil {
			tracker.SetError(rerr)
			return transfer.StreamResult{}, rerr
		}
	}

	return transfer.StreamToRemote(ctx, client, combined, opts.StreamOptions)
}

// ComputeMixedSize summarizes total size and file counts across Anitsu, Local,
// Remote archive partials, and Nyaa torrent targets for inspection/UI modals.
func ComputeMixedSize(
	ctx context.Context,
	client *anitsu.Client,
	rawTargets []string,
	indexCache map[string]*ArchiveIndex,
	rcloneBin string,
	rcloneFlags []string,
	remotePass string,
) (inspect.SizeSummary, error) {
	tg := paths.PartitionAllTargets(rawTargets)
	anitsuPaths, localPaths, remotePartials, nyaaTargets := tg.Anitsu, tg.Locals, tg.Remotes, tg.Nyaas
	var files []anitsu.RemoteFile

	if len(anitsuPaths) > 0 {
		if client == nil {
			return inspect.SizeSummary{}, errors.New("cliente Anitsu não autenticado")
		}
		rf, err := client.ResolveTargets(ctx, anitsuPaths, nil)
		if err != nil {
			return inspect.SizeSummary{}, err
		}
		files = append(files, rf...)
	}

	if len(localPaths) > 0 {
		localPlan, err := transfer.BuildLocalPlan(localPaths)
		if err != nil {
			return inspect.SizeSummary{}, err
		}
		for _, it := range localPlan.Items {
			files = append(files, anitsu.RemoteFile{
				RemotePath: it.RelPath,
				Size:       it.Size,
			})
		}
	}

	for _, grp := range groupRemotePartials(remotePartials) {
		var idx *ArchiveIndex
		if indexCache != nil {
			idx = indexCache[grp.Archive]
		}
		if idx == nil {
			if remotePass == "" {
				return inspect.SizeSummary{}, fmt.Errorf("informe a senha ou abra %s no Remoto primeiro para calcular tamanho", grp.Archive)
			}
			var perr error
			idx, perr = Peek(ctx, grp.Archive, PeekOptions{
				Password:    remotePass,
				RcloneBin:   rcloneBin,
				RcloneFlags: rcloneFlags,
			})
			if perr != nil {
				return inspect.SizeSummary{}, perr
			}
		}
		matched := FilterEntries(idx.Entries, grp.SelectPaths)
		for _, m := range matched {
			files = append(files, anitsu.RemoteFile{
				RemotePath: m.Path,
				Size:       m.Size,
			})
		}
	}

	nyaaGroups := nyaa.GroupTargets(nyaaTargets)
	if len(nyaaGroups) > 0 {
		var baseURL string
		if cfg, err := config.Load(); err == nil {
			baseURL = cfg.NyaaBaseURL
		}
		for _, grp := range nyaaGroups {
			meta, err := nyaa.FetchTorrentMeta(ctx, grp.Source, nyaa.MetaOptions{BaseURL: baseURL})
			if err != nil {
				return inspect.SizeSummary{}, err
			}
			for _, f := range nyaa.SelectMetaFiles(meta, grp.SelectPaths) {
				files = append(files, anitsu.RemoteFile{
					RemotePath: f.Path,
					Size:       f.Size,
				})
			}
		}
	}

	return inspect.SummarizeFiles(rawTargets, files), nil
}
