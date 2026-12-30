package archive

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// MixedDownloadOptions configures consolidated downloading across any combination
// of Anitsu remote items, remote .tar.enc partial entries, and local files.
type MixedDownloadOptions struct {
	DestDir          string
	RemotePassword   string
	IndexCache       map[string]*ArchiveIndex
	IncludeCovers    bool
	IncludeOST       bool
	OSTFormat        string // see transfer.PlanExtrasOptions
	Force            bool
	Threads          int
	Concurrency      int
	RcloneBin        string
	RcloneFlags      []string
	Reencode         transfer.ReencodeOptions
	Catalog          []catalog.Entry
	NyaaBaseURL      string
	TorrentSeedRatio float64
	Tracker          *transfer.Tracker
	WhatFits         bool // get the files that fit when not all of them do, instead of none
}

// MixedStreamOptions configures streaming any combination of Anitsu items,
// remote .tar.enc partial entries, local files, and Nyaa torrents into one encrypted .tar.enc.
type MixedStreamOptions struct {
	transfer.StreamOptions
	IfExists       IfExists
	IncludeCovers  bool
	IncludeOST     bool
	OSTFormat      string // see transfer.PlanExtrasOptions
	Catalog        []catalog.Entry
	SourcePassword string
	IndexCache     map[string]*ArchiveIndex
	NyaaBaseURL    string
	NyaaStageFirst bool
	Homes          HomesOf // for PreviewUpload; nil if nobody knows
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
		return "", i18n.Errorf("invalid entry path in the container: %q", raw)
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

	opened := make(map[string]*container, len(groups))
	cleanup := func() {
		for _, c := range opened {
			_ = c.Close()
		}
	}

	var items []paths.PlannedItem
	for _, grp := range groups {
		c := opened[grp.Archive]
		if c == nil {
			var err error
			c, err = openContainer(ctx, grp.Archive, containerOptions{
				PeekOptions: PeekOptions{
					Password:    password,
					RcloneBin:   opts.RcloneBin,
					RcloneFlags: opts.RcloneFlags,
					OnEntry: func(count int, _ crypto.TarEntryMeta) {
						if tracker != nil {
							tracker.SetActivity(i18n.F("Reading index: %d file(s)…", count))
						}
					},
				},
				Index: cache[grp.Archive],
				OnPeek: func() {
					if tracker != nil {
						_, archName := SplitRemoteParent(grp.Archive)
						tracker.SetStage(transfer.StageScanning, i18n.F("Reading the index of %s…", nonEmptyArchiveSel(archName)))
					}
				},
			})
			if err != nil {
				return nil, cleanup, err
			}
			opened[grp.Archive] = c
			if tracker != nil {
				tracker.SetActivity("")
				tracker.Warn(c.Index.Warnings...)
			}
		}

		got, err := grp.items(c.Index)
		if err != nil {
			return nil, cleanup, err
		}
		for _, it := range got {
			if entry := it.entry; !entry.IsDir {
				p := c.piece(entry)
				it.Piece = p
				it.OpenStream = func(streamCtx context.Context) (io.ReadCloser, error) {
					return transfer.NewSeekableStreamReader(streamCtx, entry.Size, 256*1024, func(reqCtx context.Context, off int64) (io.ReadCloser, error) {
						return c.openEntry(reqCtx, entry, off, p, tracker)
					}), nil
				}
			}
			items = append(items, it.PlannedItem)
		}
	}

	return items, cleanup, nil
}

// chosenEntry is a file of a container, and its place in what is sent.
type chosenEntry struct {
	paths.PlannedItem
	entry crypto.TarEntryMeta
}

// items lists what grp chooses of the container of idx, in the order in which
// they are read. None of them can be opened.
func (grp archiveSelectGroup) items(idx *ArchiveIndex) ([]chosenEntry, error) {
	var sel []string
	if !grp.FullArchive {
		sel = grp.SelectPaths
	}
	matched := FilterEntries(idx.Entries, sel)
	if len(matched) == 0 {
		return nil, i18n.Error("no file in the container matches the given selection")
	}
	slices.SortFunc(matched, compareReadOrder)

	out := make([]chosenEntry, 0, len(matched))
	for _, e := range matched {
		from := e.Path
		if grp.DestOverride != "" {
			from = chosenAs(e, sel)
		}
		rel, err := sanitizeArchiveRelPath(from)
		if err != nil {
			return nil, err
		}
		it := paths.PlannedItem{RelPath: rel, IsDir: e.IsDir}
		if grp.DestOverride != "" {
			it.RelPath, it.PreserveRelPath = paths.RebaseRelPathWithOverride(rel, grp.Selector, grp.DestOverride), true
		}
		if !e.IsDir {
			it.Size = e.Size
		}
		out = append(out, chosenEntry{it, e})
	}
	return out, nil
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

// skipTorrentFilesAt returns the BuildOptions.SkipFile of a torrent download
// into destDir: a file is skipped when its copy is already where
// MergeMixedPlansWithNyaa will place it (singleAnime as there). force
// downloads everything again.
func skipTorrentFilesAt(destDir, singleAnime string, force bool, reencode transfer.ReencodeOptions) func(paths.PlannedItem) bool {
	if force {
		return nil
	}
	return func(it paths.PlannedItem) bool {
		return transfer.LocalCopyExists(torrentFileAt(destDir, singleAnime, it), it.Size, reencode)
	}
}

// hasTorrentFileAt returns the BuildOptions.Has of such a download: whatever its
// size, a file there says where the release goes.
func hasTorrentFileAt(destDir, singleAnime string) func(paths.PlannedItem) bool {
	return func(it paths.PlannedItem) bool {
		p := torrentFileAt(destDir, singleAnime, it)
		for _, p := range []string{p, transfer.ReencodeOutputLocalPath(p)} {
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return true
			}
		}
		return false
	}
}

func torrentFileAt(destDir, singleAnime string, it paths.PlannedItem) string {
	return paths.LocalPath(destDir, rebaseNyaaToAnimeRoot([]paths.PlannedItem{it}, singleAnime)[0].RelPath)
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
		out[i].Under(rootSafe)
	}
	return out
}

func resolveAnitsuMixedPlan(
	ctx context.Context,
	client *anitsu.Client,
	anitsuTargets []paths.ParsedTarget,
	catEntries []catalog.Entry,
	includeCovers, includeOST bool,
	ostFormat string,
	tracker *transfer.Tracker,
) (paths.Plan, error) {
	if len(anitsuTargets) == 0 {
		return paths.Plan{}, nil
	}
	if client == nil {
		return paths.Plan{}, i18n.Error("the Anitsu client isn't signed in")
	}
	if tracker != nil {
		tracker.SetStage(transfer.StageScanning, i18n.T("Mapping files on Anitsu..."))
		ctx = anitsu.OnWait(ctx, func(left time.Duration) {
			if left == 0 {
				tracker.ClearActivity("")
				return
			}
			tracker.SetActivity(anitsu.AboutWait(left))
		})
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
				tracker.SetStage(transfer.StageScanning, i18n.F("%d items found...", n))
			}
		})
		if err != nil {
			return paths.Plan{}, err
		}
		if len(files) == 0 {
			return paths.Plan{}, i18n.Error("no file found on Anitsu")
		}
		plan = transfer.BuildPlanWithExtras(ctx, files, transfer.PlanExtrasOptions{
			Client:        client,
			Catalog:       catEntries,
			IncludeCovers: includeCovers,
			IncludeOST:    includeOST,
			OSTFormat:     ostFormat,
			OnStatus: func(s string) {
				if tracker != nil {
					tracker.SetStage(transfer.StageCovers, s)
				}
			},
			OnMissing: transfer.WarnOfOST(tracker),
		})
	}

	for _, ot := range overrideTargets {
		files, err := client.ResolveTargets(ctx, []string{ot.AnitsuPath}, func(n int) {
			if tracker != nil {
				tracker.SetStage(transfer.StageScanning, i18n.F("%d items found...", n))
			}
		})
		if err != nil {
			return paths.Plan{}, err
		}
		if len(files) == 0 {
			return paths.Plan{}, i18n.Errorf("no file found on Anitsu (%s)", ot.AnitsuPath)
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

	if (includeCovers || includeOST) && len(overrideTargets) > 0 && len(plan.Items) > 0 {
		attachedRoots := make(map[string]struct{})
		for _, ot := range overrideTargets {
			var otFiles []string
			otFiles = append(otFiles, ot.AnitsuPath)
			matched := catalog.MatchFolders(catEntries, otFiles)
			var entryPtr *catalog.Entry
			for _, ce := range matched {
				c := ce
				entryPtr = &c
				break
			}
			destRoot := firstPathSegment(ot.DestOverride)
			if destRoot == "" {
				destRoot = paths.CleanDestOverride(ot.DestOverride)
			}
			if destRoot == "" || (entryPtr == nil && !includeOST && !transfer.IsOST(ot.AnitsuPath)) { // its albums tell of what they are
				continue
			}
			rootKey := strings.ToLower(destRoot)
			if _, dup := attachedRoots[rootKey]; dup {
				continue
			}
			attachedRoots[rootKey] = struct{}{}
			if entryPtr == nil {
				_, leaf, _ := paths.TargetSourceOnly(ot.AnitsuPath)
				if leaf != "" {
					entryPtr = &catalog.Entry{Title: leaf, Name: leaf}
				}
			}
			if entryPtr != nil {
				plan = transfer.AttachCatalogExtrasToPlan(ctx, plan, destRoot, entryPtr, transfer.PlanExtrasOptions{
					Client:        client,
					Catalog:       catEntries,
					IncludeCovers: includeCovers,
					IncludeOST:    includeOST,
					OSTFormat:     ostFormat,
					OnStatus: func(s string) {
						if tracker != nil {
							tracker.SetStage(transfer.StageCovers, s)
						}
					},
					OnMissing: transfer.WarnOfOST(tracker),
				})
			}
		}
	}

	if len(plan.Items) == 0 {
		return paths.Plan{}, i18n.Error("no file found on Anitsu")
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

// stageRemoteArchiveGroups restores the groups one after the other with opts,
// which has what is common to all of them. Unless it sets SuppressDoneStage,
// the last one tells the tracker that the job is done. With WhatFits, what
// doesn't fit of one doesn't keep the others from being tried: as in Restore,
// the results are then of what did fit.
func stageRemoteArchiveGroups(
	ctx context.Context,
	groups []archiveSelectGroup,
	cache map[string]*ArchiveIndex,
	opts RestoreOptions,
) ([]string, map[string][]string, []string, error) {
	if len(groups) == 0 {
		return nil, nil, nil, nil
	}
	if opts.Password == "" {
		return nil, nil, nil, crypto.ErrEmptyPassword
	}
	destDir, force := opts.DestDir, opts.Force
	var (
		allRoots    []string
		allPaths    []string
		seenRoot    = make(map[string]struct{})
		seenPath    = make(map[string]struct{})
		hintsByRoot = make(map[string][]string)
	)
	addExtractedPath := func(p string) {
		p = strings.Trim(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/"), "/")
		if p == "" {
			return
		}
		k := strings.ToLower(p)
		if _, dup := seenPath[k]; !dup {
			seenPath[k] = struct{}{}
			allPaths = append(allPaths, p)
		}
	}
	addRootHints := func(root string, hints ...string) {
		root = strings.Trim(strings.ReplaceAll(strings.TrimSpace(root), "\\", "/"), "/")
		if root == "" {
			return
		}
		low := strings.ToLower(root)
		if _, exists := seenRoot[low]; !exists {
			seenRoot[low] = struct{}{}
			allRoots = append(allRoots, root)
		}
		for _, h := range hints {
			h = strings.TrimSpace(h)
			if h != "" {
				hintsByRoot[root] = append(hintsByRoot[root], h)
			}
		}
	}

	// Each has to leave room for those after it, as far as it is known what
	// they take.
	each := make([]RestoreOptions, len(groups))
	for gi := len(groups) - 1; gi >= 0; gi-- {
		grp, ropts := groups[gi], opts
		if !grp.FullArchive {
			ropts.SelectPaths = grp.SelectPaths
			if grp.DestOverride != "" {
				ropts.MapRelPath = func(archPath string) string {
					return paths.RebaseRelPathWithOverride(archPath, grp.Selector, grp.DestOverride)
				}
			}
		}
		if gi < len(groups)-1 {
			ropts.SuppressDoneStage = true
		}
		if idx := cache[grp.Archive]; idx != nil {
			ropts.Index, ropts.KnownSize = idx, idx.CipherSize
			need, _, _ := idx.Fit(ropts, transfer.Room{Bytes: -1})
			opts.Also += need
		}
		each[gi] = ropts
	}

	var full transfer.NoRoomError // of all of them, with WhatFits
	for gi, grp := range groups {
		ropts := each[gi]
		ropts.SuppressDoneStage = ropts.SuppressDoneStage || full.Need > 0
		_, archBase := SplitRemoteParent(grp.Archive)
		cleanArch := catalog.ExtractCleanAnimeName(archBase)
		if grp.DestOverride != "" && grp.FullArchive {
			subStage, err := os.MkdirTemp(destDir, ".anicli-remote-stage-")
			if err != nil {
				return nil, nil, nil, i18n.Errorf("create temporary folder for the restore: %w", err)
			}
			ropts.DestDir = subStage
			ropts.Force = true
			res, rerr := Restore(ctx, grp.Archive, ropts)
			var left *transfer.NoRoomError
			if errors.As(rerr, &left) {
				left.Dir = destDir
			}
			var merr error
			if rerr == nil || left != nil && left.Begun { // what fits is there, whole
				merr = moveMappedTempArchiveFiles(subStage, destDir, grp, force)
			}
			_ = os.RemoveAll(subStage)
			if opts.WhatFits && full.Adds(rerr) {
				rerr = nil
			}
			if err := cmp.Or(rerr, merr); err != nil {
				return nil, nil, nil, err
			}
			for _, ep := range res.ExtractedPaths {
				addExtractedPath(paths.RebaseRelPathWithOverride(ep, grp.Selector, grp.DestOverride))
			}
			overrideRoot := paths.CleanDestOverride(grp.DestOverride)
			hints := append([]string{cleanArch, archBase, grp.DestOverride}, res.ExtractedRoots...)
			addRootHints(overrideRoot, hints...)
			continue
		}
		res, err := Restore(ctx, grp.Archive, ropts)
		if err != nil && !(opts.WhatFits && full.Adds(err)) {
			return nil, nil, nil, err
		}
		for _, ep := range res.ExtractedPaths {
			addExtractedPath(ep)
		}
		if cleanOverride := paths.CleanDestOverride(grp.DestOverride); cleanOverride != "" {
			hints := append([]string{cleanArch, archBase, grp.DestOverride}, res.ExtractedRoots...)
			addRootHints(cleanOverride, hints...)
			continue
		}
		if len(res.ExtractedRoots) > 0 {
			for _, r := range res.ExtractedRoots {
				hints := []string{r, catalog.ExtractCleanAnimeName(r)}
				if len(res.ExtractedRoots) == 1 && cleanArch != "" {
					hints = append(hints, cleanArch, archBase)
				}
				addRootHints(r, hints...)
			}
		} else if cleanArch != "" {
			addRootHints(paths.SafeName(cleanArch), cleanArch, archBase)
		}
	}
	if full.Need > 0 {
		full.Begun = full.Begun || len(allPaths) > 0
		if !opts.SuppressDoneStage {
			opts.Tracker.SetError(&full)
		}
		return allRoots, hintsByRoot, allPaths, &full
	}
	return allRoots, hintsByRoot, allPaths, nil
}

func appendEmptyDirsToPlan(plan *paths.Plan, emptyDirs []string) {
	if plan == nil || len(emptyDirs) == 0 {
		return
	}
	seen := make(map[string]struct{}, len(plan.Items))
	for _, it := range plan.Items {
		rel := strings.ToLower(strings.Trim(strings.ReplaceAll(it.RelPath, "\\", "/"), "/"))
		if rel != "" {
			seen[rel] = struct{}{}
		}
	}
	for _, rawDir := range emptyDirs {
		d := paths.CleanDestOverride(rawDir)
		if d == "" {
			continue
		}
		k := strings.ToLower(d)
		if _, exists := seen[k]; exists {
			continue
		}
		seen[k] = struct{}{}
		plan.Items = append(plan.Items, paths.PlannedItem{
			RelPath:         d,
			PreserveRelPath: true,
			IsDir:           true,
		})
	}
	paths.SortPlanned(plan.Items)
	if plan.CommonDirName == "" {
		plan.CommonDirName = commonTopAnimeSegment(plan.Items)
	}
}

func createEmptyDirsLocal(destDir string, emptyDirs []string) error {
	for _, rawDir := range emptyDirs {
		d := paths.CleanDestOverride(rawDir)
		if d == "" {
			continue
		}
		dst, err := crypto.SafeJoinExtract(destDir, d)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
	}
	return nil
}

var prepareTorrents = nyaa.PrepareDownload // tests keep it off the network

// DownloadMixed consolidates Anitsu remote items, remote .tar.enc partial
// entries, local files, Nyaa torrents, and custom folders into opts.DestDir with optional covers/OST/FFmpeg.
func DownloadMixed(ctx context.Context, client *anitsu.Client, rawTargets []string, opts MixedDownloadOptions) error {
	tg := paths.PartitionAllTargets(rawTargets)
	anitsuPaths, localPaths, remotePartials, nyaaTargets, emptyDirs := tg.Anitsu, tg.Locals, tg.Remotes, tg.Nyaas, tg.EmptyDirs
	if len(anitsuPaths) == 0 && len(localPaths) == 0 && len(remotePartials) == 0 && len(nyaaTargets) == 0 && len(emptyDirs) == 0 {
		return i18n.Error("no valid target to download")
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

	// With WhatFits, what doesn't fit of one step doesn't keep the next from
	// being tried: the job tells of all that didn't at its end.
	var full transfer.NoRoomError
	goOn := func(err error) bool {
		full.Begun = full.Begun || err == nil
		return err == nil || opts.WhatFits && full.Adds(err)
	}
	noRoom := func() error {
		full.Room = transfer.RoomAt(destDir)
		tracker.SetError(&full)
		return &full
	}

	// Fast path: pure remote archive restore (with or without FFmpeg HTTP re-encode)
	// writes directly to DestDir without duplicate local temporary copies.
	wantsExtras := opts.IncludeCovers || opts.IncludeOST
	restore := RestoreOptions{
		DestDir:           destDir,
		Password:          opts.RemotePassword,
		Force:             opts.Force,
		SuppressDoneStage: wantsExtras,
		Threads:           opts.Threads,
		RcloneBin:         opts.RcloneBin,
		RcloneFlags:       opts.RcloneFlags,
		Reencode:          opts.Reencode,
		Tracker:           tracker,
		WhatFits:          opts.WhatFits,
	}
	if len(anitsuPaths) == 0 && len(localPaths) == 0 && len(nyaaTargets) == 0 && len(groups) > 0 {
		remoteRoots, remoteHints, remotePaths, err := stageRemoteArchiveGroups(ctx, groups, opts.IndexCache, restore)
		if !goOn(err) {
			return err
		}
		if err := createEmptyDirsLocal(destDir, emptyDirs); err != nil {
			return err
		}
		if full.Need > 0 {
			return noRoom()
		}
		if wantsExtras {
			extraFiles, extraBytes := downloadPlanExtrasLocal(ctx, destDir, remoteRoots, remoteHints, remotePaths, client, opts.Catalog, opts.IncludeCovers, opts.IncludeOST, opts.OSTFormat, opts.Threads, tracker)
			msg := i18n.F("Remote restore done")
			if extraFiles > 0 {
				msg = i18n.F("Remote restore done (+%d cover/OST, %s)", extraFiles, transfer.FormatBytes(extraBytes))
			}
			tracker.SetStage(transfer.StageDone, msg)
		}
		return nil
	}

	if len(anitsuPaths) == 0 && len(localPaths) == 0 && len(remotePartials) == 0 && len(nyaaTargets) == 0 && len(emptyDirs) > 0 {
		if err := createEmptyDirsLocal(destDir, emptyDirs); err != nil {
			tracker.SetError(err)
			return err
		}
		tracker.SetStage(transfer.StageDone, i18n.F("%d folder(s) created", len(emptyDirs)))
		return nil
	}

	anitsuPlan, err := resolveAnitsuMixedPlan(ctx, client, tg.AnitsuTargets, opts.Catalog, opts.IncludeCovers, opts.IncludeOST, opts.OSTFormat, tracker)
	if err != nil {
		tracker.SetError(err)
		return err
	}

	localPlan, err := buildLocalPlanForTargets(tg.LocalTargets)
	if err != nil {
		tracker.SetError(err)
		return err
	}

	direct := transfer.LocalDownloadOptions{
		DestDir:     destDir,
		Threads:     opts.Threads,
		Concurrency: opts.Concurrency,
		Force:       opts.Force,
		Reencode:    opts.Reencode,
		Tracker:     tracker,
		WhatFits:    opts.WhatFits,
	}
	// What comes first has to leave room for it.
	also := direct.Needs(MergeMixedPlans(anitsuPlan, nil, localPlan, ""))

	var (
		remoteItems []paths.PlannedItem
		remoteRoots []string
		remoteHints map[string][]string
		remotePaths []string
	)
	if len(groups) > 0 {
		isFinalRemote := len(anitsuPlan.Items) == 0 && len(localPlan.Items) == 0 && len(nyaaTargets) == 0
		var rerr error
		restore.SuppressDoneStage = wantsExtras || !isFinalRemote
		restore.Also = also
		remoteRoots, remoteHints, remotePaths, rerr = stageRemoteArchiveGroups(ctx, groups, opts.IndexCache, restore)
		if !goOn(rerr) {
			return rerr
		}
		if isFinalRemote {
			if err := createEmptyDirsLocal(destDir, emptyDirs); err != nil {
				return err
			}
			if full.Need > 0 {
				return noRoom()
			}
			if wantsExtras {
				extraFiles, extraBytes := downloadPlanExtrasLocal(ctx, destDir, remoteRoots, remoteHints, remotePaths, client, opts.Catalog, opts.IncludeCovers, opts.IncludeOST, opts.OSTFormat, opts.Threads, tracker)
				msg := i18n.T("Remote restore done")
				if extraFiles > 0 {
					msg = i18n.F("Remote restore done (+%d cover/OST, %s)", extraFiles, transfer.FormatBytes(extraBytes))
				}
				tracker.SetStage(transfer.StageDone, msg)
			}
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
		nyaaPrep, err = prepareTorrents(ctx, nyaaGroups, filepath.Join(destDir, ".anicli-torrents"), nyaa.BuildOptions{
			Client:        client,
			BaseURL:       baseURL,
			Catalog:       opts.Catalog,
			IncludeCovers: opts.IncludeCovers,
			IncludeOST:    opts.IncludeOST,
			OSTFormat:     opts.OSTFormat,
			ContainerName: singleAnime,
			Reencode:      opts.Reencode,
			SeedRatio:     opts.TorrentSeedRatio,
			Tracker:       tracker,
			SkipFile:      skipTorrentFilesAt(destDir, singleAnime, opts.Force, opts.Reencode),
			Has:           hasTorrentFileAt(destDir, singleAnime),
			Also:          also,
			WhatFits:      opts.WhatFits,
		})
		if !goOn(err) {
			tracker.SetError(err)
			return err
		}
		if err != nil { // none of them fit
			nyaaPrep = &nyaa.PreparedTorrentPlan{}
		}
		if nyaaPrep.LeftOut > 0 {
			goOn(&transfer.NoRoomError{Dir: destDir, Need: nyaaPrep.LeftOut, Begun: true})
		}
		defer func() {
			if !seedHandled && nyaaPrep.Session != nil {
				// Keeps what was downloaded for the next run.
				nyaaPrep.Session.Abort()
			}
		}()
		nyaaPlan = nyaaPrep.Plan
	}

	combined := MergeMixedPlansWithNyaa(anitsuPlan, remoteItems, localPlan, nyaaPlan, "")
	if wantsExtras {
		dlRoots, dlHints := collectMixedDownloadExtras(remoteRoots, remoteHints, tg.LocalTargets, localPlan.Items, anitsuPlan.Items, nyaaPlan.Items)
		if len(dlRoots) > 0 {
			dlItemPaths := append([]string(nil), remotePaths...)
			for _, it := range combined.Items {
				if it.RelPath != "" {
					dlItemPaths = append(dlItemPaths, it.RelPath)
				}
			}
			extrasPlan := transfer.AttachExtrasForRoots(ctx, paths.Plan{}, dlRoots, dlHints, transfer.PlanExtrasOptions{
				Client:        client,
				Catalog:       opts.Catalog,
				ItemPaths:     dlItemPaths,
				Others:        combined.Items,
				Dest:          destDir,
				IncludeCovers: opts.IncludeCovers,
				IncludeOST:    opts.IncludeOST,
				OSTFormat:     opts.OSTFormat,
				OnStatus: func(s string) {
					tracker.SetActivity(s)
				},
				OnMissing: transfer.WarnOfOST(tracker),
			})
			mergePlanItemsUnique(&combined, extrasPlan.Items)
		}
	}
	appendEmptyDirsToPlan(&combined, emptyDirs)
	if len(combined.Items) == 0 && full.Need == 0 {
		if nyaaPrep != nil && len(nyaaPrep.Skipped) > 0 {
			seedHandled = true
			if err := nyaaPrep.FinishAndCleanup(ctx, tracker); err != nil {
				return err
			}
			tracker.SetStage(transfer.StageDone, i18n.F("Nothing to download: %d torrent file(s) are already in %s", len(nyaaPrep.Skipped), destDir))
			return nil
		}
		err := i18n.Error("no file found in the selected targets")
		tracker.SetError(err)
		return err
	}

	// O(1)-move/link staged torrent data that isn't re-encoded directly into DestDir
	// instead of letting DownloadLocal perform an extra byte-for-byte disk copy, which
	// also takes the room twice.
	staysAsIs := func(it paths.PlannedItem) bool {
		return !opts.Reencode.Enabled || !transfer.IsVideoFile(it.RelPath) || transfer.DecideLocalReencode(ctx, it.LocalPath, opts.Reencode).SkipAll
	}
	if nyaaPrep != nil && len(nyaaPrep.MoveReadyPaths) > 0 {
		movedSrcs := make(map[string]bool, len(nyaaPrep.MoveReadyPaths))
		for _, diskPath := range nyaaPrep.MoveReadyPaths {
			movedSrcs[diskPath] = true
		}
		var moveSubset []paths.PlannedItem
		var remain []paths.PlannedItem
		for _, it := range combined.Items {
			if it.LocalPath != "" && movedSrcs[it.LocalPath] && staysAsIs(it) {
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
		if err := transfer.DownloadLocal(ctx, client, combined, direct); !goOn(err) {
			return err
		}
	}

	if nyaaPrep != nil && nyaaPrep.LeftOut == 0 {
		seedHandled = true
		if err := nyaaPrep.FinishAndCleanup(ctx, tracker); err != nil {
			return err
		}
	}
	if full.Need > 0 {
		return noRoom()
	}
	return nil
}

// StreamMixed combines Anitsu remote items, remote .tar.enc partial entries,
// local files, and Nyaa torrents into a single encrypted .tar.enc upload stream via rclone.
func StreamMixed(ctx context.Context, client *anitsu.Client, rawTargets []string, opts MixedStreamOptions) (transfer.StreamResult, error) {
	if opts.Tracker == nil {
		opts.Tracker = transfer.NewTracker("Stream", nil)
	}
	tracker := opts.Tracker
	tracker.CountAs(transfer.WaySent)

	var after []func()
	defer func() {
		for _, fn := range slices.Backward(after) {
			fn()
		}
	}()
	plan, err := planMixed(ctx, client, rawTargets, &opts, mixedSources{
		containers: func(groups []archiveSelectGroup, password string) ([]paths.PlannedItem, error) {
			if opts.Reencode.Enabled && !opts.Reencode.HTTPInput {
				stageDir, _, err := transfer.CreateReencodeTempDir(opts.Reencode, "anicli-mixed-stream-")
				if err != nil {
					tracker.SetError(err)
					return nil, err
				}
				after = append(after, func() { os.RemoveAll(stageDir) })
				return stagedContainerItems(ctx, groups, password, stageDir, opts)
			}
			items, cleanup, err := buildZeroDiskRemoteStreamItems(ctx, groups, password, opts.IndexCache, opts.StreamOptions, tracker)
			if cleanup != nil {
				after = append(after, cleanup)
			}
			if errors.Is(err, context.Canceled) {
				tracker.SetStage(transfer.StageCancelled, i18n.T("Stream cancelled"))
			} else if err != nil {
				tracker.SetError(err)
			}
			return items, err
		},
		torrents: func(groups []nyaa.GroupedTarget, build nyaa.BuildOptions) (paths.Plan, error) {
			prep, err := nyaa.PrepareStream(ctx, groups, build)
			if err != nil {
				tracker.SetError(err)
				return paths.Plan{}, err
			}
			after = append(after, func() {
				if prep.Session != nil {
					prep.Session.Abort()
				}
			})
			return prep.Plan, nil
		},
	})
	if err != nil {
		return transfer.StreamResult{}, err
	}
	return Upload(ctx, client, plan, opts.StreamOptions, opts.IfExists)
}

// stagedContainerItems brings what groups choose to stageDir, to be re-encoded
// from there.
func stagedContainerItems(ctx context.Context, groups []archiveSelectGroup, password, stageDir string, opts MixedStreamOptions) ([]paths.PlannedItem, error) {
	tracker := opts.Tracker
	restore := RestoreOptions{
		Password:          password,
		Force:             true,
		SuppressDoneStage: true,
		Threads:           opts.Threads,
		RcloneBin:         opts.RcloneBin,
		RcloneFlags:       opts.RcloneFlags,
		Tracker:           tracker,
	}
	var defaultGroups, overrideGroups []archiveSelectGroup
	for _, grp := range groups {
		if grp.DestOverride != "" {
			overrideGroups = append(overrideGroups, grp)
		} else {
			defaultGroups = append(defaultGroups, grp)
		}
	}
	stage := func(name string, groups []archiveSelectGroup) ([]paths.PlannedItem, error) {
		dir, err := os.MkdirTemp(stageDir, name)
		if err != nil {
			tracker.SetError(err)
			return nil, err
		}
		restore.DestDir = dir
		if _, _, _, err := stageRemoteArchiveGroups(ctx, groups, opts.IndexCache, restore); err != nil {
			return nil, err
		}
		staged, err := walkStagedDirItems(dir)
		if err != nil {
			tracker.SetError(err)
		}
		return staged, err
	}

	var items []paths.PlannedItem
	if len(defaultGroups) > 0 {
		staged, err := stage("default-", defaultGroups)
		if err != nil {
			return nil, err
		}
		items = append(items, staged...)
	}
	for _, grp := range overrideGroups {
		staged, err := stage("override-", []archiveSelectGroup{{
			Archive:     grp.Archive,
			FullArchive: grp.FullArchive,
			SelectPaths: grp.SelectPaths,
		}})
		if err != nil {
			return nil, err
		}
		for _, it := range staged {
			it.RelPath = paths.RebaseRelPathWithOverride(it.RelPath, grp.Selector, grp.DestOverride)
			it.PreserveRelPath = true
			items = append(items, it)
		}
	}
	return items, nil
}

// mixedSources is how the files of containers and torrents come into the plan
// of an upload: ready to be sent, or only listed, to tell what it would do. They
// tell the tracker what goes wrong.
type mixedSources struct {
	containers func(groups []archiveSelectGroup, password string) ([]paths.PlannedItem, error)
	torrents   func(groups []nyaa.GroupedTarget, build nyaa.BuildOptions) (paths.Plan, error)
	noCovers   bool // leaves them out, as each is asked of the network, and changes nothing else
}

// planMixed is what an upload of rawTargets sends, and gives opts the name of
// the container, if nothing else does.
func planMixed(ctx context.Context, client *anitsu.Client, rawTargets []string, opts *MixedStreamOptions, src mixedSources) (paths.Plan, error) {
	tg := paths.PartitionAllTargets(rawTargets)
	anitsuPaths, localPaths, remotePartials, nyaaTargets, emptyDirs := tg.Anitsu, tg.Locals, tg.Remotes, tg.Nyaas, tg.EmptyDirs
	if len(anitsuPaths) == 0 && len(localPaths) == 0 && len(remotePartials) == 0 && len(nyaaTargets) == 0 && len(emptyDirs) == 0 {
		return paths.Plan{}, i18n.Error("no valid target to stream")
	}
	tracker := opts.Tracker
	fail := func(err error) (paths.Plan, error) {
		tracker.SetError(err)
		return paths.Plan{}, err
	}

	// Pure local path without covers/OST/custom layout: the plan is the disk's.
	if len(anitsuPaths) == 0 && len(remotePartials) == 0 && len(nyaaTargets) == 0 && !tg.HasCustomLayout() && !opts.IncludeCovers && !opts.IncludeOST {
		plan, err := transfer.BuildLocalPlan(localPaths)
		if err != nil {
			return fail(err)
		}
		return plan, nil
	}
	covers := opts.IncludeCovers && !src.noCovers

	anitsuPlan, err := resolveAnitsuMixedPlan(ctx, client, tg.AnitsuTargets, opts.Catalog, covers, opts.IncludeOST, opts.OSTFormat, tracker)
	if err != nil {
		return fail(err)
	}

	// Fast zero-disk path for pure Anitsu batches (preserving any custom empty folders).
	if len(localPaths) == 0 && len(remotePartials) == 0 && len(nyaaTargets) == 0 && len(anitsuPaths) > 0 {
		appendEmptyDirsToPlan(&anitsuPlan, emptyDirs)
		return anitsuPlan, nil
	}

	localPlan, err := buildLocalPlanForTargets(tg.LocalTargets)
	if err != nil {
		return fail(err)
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
			return fail(crypto.ErrEmptyPassword)
		}
		_, firstArchFile := SplitRemoteParent(groups[0].Archive)
		fallbackName = strings.TrimSuffix(strings.TrimSuffix(firstArchFile, ".enc"), ".tar")
		if remoteItems, err = src.containers(groups, srcPass); err != nil {
			return paths.Plan{}, err
		}
	}

	var nyaaPlan paths.Plan
	if nyaaGroups := nyaa.GroupTargets(nyaaTargets); len(nyaaGroups) > 0 {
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
		nyaaPlan, err = src.torrents(nyaaGroups, nyaa.BuildOptions{
			Client:        client,
			BaseURL:       baseURL,
			Catalog:       opts.Catalog,
			IncludeCovers: covers,
			IncludeOST:    opts.IncludeOST,
			OSTFormat:     opts.OSTFormat,
			ContainerName: overrideRoot,
			Reencode:      opts.Reencode,
			StageFirst:    opts.NyaaStageFirst,
			Tracker:       tracker,
		})
		if err != nil {
			return paths.Plan{}, err
		}
	}

	combined := MergeMixedPlansWithNyaa(anitsuPlan, remoteItems, localPlan, nyaaPlan, fallbackName)
	appendEmptyDirsToPlan(&combined, emptyDirs)
	if covers || opts.IncludeOST {
		stRoots, stHints := collectMixedStreamExtras(combined.Items, anitsuPlan.Items, nyaaPlan.Items, groups, tg.LocalTargets, fallbackName, opts.ContainerName)
		if len(stRoots) > 0 {
			combined = transfer.AttachExtrasForRoots(ctx, combined, stRoots, stHints, transfer.PlanExtrasOptions{
				Client:        client,
				Catalog:       opts.Catalog,
				IncludeCovers: covers,
				IncludeOST:    opts.IncludeOST,
				OSTFormat:     opts.OSTFormat,
				OnStatus: func(s string) {
					tracker.SetActivity(s)
				},
				OnMissing: transfer.WarnOfOST(tracker),
			})
		}
	}
	if len(combined.Items) == 0 {
		return fail(i18n.Error("no file found in the selected targets"))
	}
	if combined.CommonDirName == "" && strings.TrimSpace(opts.ContainerName) == "" {
		opts.ContainerName = "Selecao-Combinada"
	}
	return combined, nil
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
			return inspect.SizeSummary{}, i18n.Error("the Anitsu client isn't signed in")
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
				return inspect.SizeSummary{}, i18n.Errorf("give the password, or open %s in Remote first, to compute its size", grp.Archive)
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

func firstRelSeg(rel string) string {
	s := strings.Trim(strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/"), "/")
	if s == "" {
		return ""
	}
	if idx := strings.IndexByte(s, '/'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return ""
}

func collectOverridePrefixes(groups []archiveSelectGroup, localTargets []paths.ParsedTarget) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(ov string) {
		c := paths.CleanDestOverride(ov)
		if c == "" {
			return
		}
		k := strings.ToLower(c)
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		out = append(out, c)
	}
	for _, g := range groups {
		add(g.DestOverride)
	}
	for _, lt := range localTargets {
		add(lt.DestOverride)
	}
	sort.Slice(out, func(i, j int) bool {
		return len(out[i]) > len(out[j])
	})
	return out
}

func placementRootForItem(rel string, overrides []string) string {
	slash := strings.Trim(strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/"), "/")
	if slash == "" {
		return ""
	}
	low := strings.ToLower(slash)
	for _, ov := range overrides {
		ovLow := strings.ToLower(ov)
		if low == ovLow || strings.HasPrefix(low, ovLow+"/") {
			return ov
		}
	}
	return firstRelSeg(slash)
}

func buildCoveredTopRoots(groups ...[]paths.PlannedItem) map[string]struct{} {
	set := make(map[string]struct{})
	for _, items := range groups {
		for _, it := range items {
			if it.IsDir {
				continue
			}
			if seg := firstRelSeg(it.RelPath); seg != "" {
				set[strings.ToLower(seg)] = struct{}{}
			}
		}
	}
	return set
}

func collectLocalHintsMap(localTargets []paths.ParsedTarget, overrides []string) (byOverride map[string][]string, bySeg map[string][]string, allHints []string) {
	byOverride = make(map[string][]string)
	bySeg = make(map[string][]string)
	for _, lt := range localTargets {
		base := filepath.Base(filepath.Clean(lt.LocalPath))
		clean := catalog.ExtractCleanAnimeName(base)
		hints := []string{base, clean}
		if lt.DestOverride != "" {
			ov := paths.CleanDestOverride(lt.DestOverride)
			byOverride[strings.ToLower(ov)] = append(byOverride[strings.ToLower(ov)], hints...)
			continue
		}
		if base != "" {
			bySeg[strings.ToLower(base)] = append(bySeg[strings.ToLower(base)], hints...)
		}
		if clean != "" {
			bySeg[strings.ToLower(clean)] = append(bySeg[strings.ToLower(clean)], hints...)
		}
		allHints = append(allHints, hints...)
	}
	_ = overrides
	return byOverride, bySeg, allHints
}

func collectMixedDownloadExtras(
	remoteRoots []string,
	remoteHints map[string][]string,
	localTargets []paths.ParsedTarget,
	localItems []paths.PlannedItem,
	anitsuItems []paths.PlannedItem,
	nyaaItems []paths.PlannedItem,
) ([]string, map[string][]string) {
	covered := buildCoveredTopRoots(anitsuItems, nyaaItems)
	overrides := collectOverridePrefixes(nil, localTargets)
	locByOv, locBySeg, locAll := collectLocalHintsMap(localTargets, overrides)

	var roots []string
	seen := make(map[string]struct{})
	hintsByRoot := make(map[string][]string)
	add := func(root string, hints ...string) {
		root = strings.Trim(strings.ReplaceAll(strings.TrimSpace(root), "\\", "/"), "/")
		if root == "" {
			return
		}
		top := firstRelSeg(root + "/")
		if _, isCov := covered[strings.ToLower(top)]; isCov && !strings.Contains(root, "/") {
			return
		}
		rk := strings.ToLower(root)
		if _, dup := seen[rk]; !dup {
			seen[rk] = struct{}{}
			roots = append(roots, root)
		}
		for _, h := range hints {
			if strings.TrimSpace(h) != "" {
				hintsByRoot[root] = append(hintsByRoot[root], h)
			}
		}
	}

	for _, rr := range remoteRoots {
		add(rr, remoteHints[rr]...)
	}
	var locRootsAdded []string
	for _, it := range localItems {
		if it.IsDir || it.IsCover {
			continue
		}
		root := placementRootForItem(it.RelPath, overrides)
		if root == "" {
			continue
		}
		rk := strings.ToLower(root)
		hints := []string{root, catalog.ExtractCleanAnimeName(root)}
		hints = append(hints, locByOv[rk]...)
		hints = append(hints, locBySeg[rk]...)
		hints = append(hints, locBySeg[strings.ToLower(firstRelSeg(root+"/"))]...)
		if _, dup := seen[rk]; !dup {
			locRootsAdded = append(locRootsAdded, root)
		}
		add(root, hints...)
	}
	if len(locRootsAdded) == 1 && len(locAll) > 0 {
		hintsByRoot[locRootsAdded[0]] = append(hintsByRoot[locRootsAdded[0]], locAll...)
	}
	return roots, hintsByRoot
}

func collectMixedStreamExtras(
	combinedItems []paths.PlannedItem,
	anitsuItems []paths.PlannedItem,
	nyaaItems []paths.PlannedItem,
	groups []archiveSelectGroup,
	localTargets []paths.ParsedTarget,
	fallbackName string,
	containerName string,
) ([]string, map[string][]string) {
	covered := buildCoveredTopRoots(anitsuItems, nyaaItems)
	overrides := collectOverridePrefixes(groups, localTargets)
	locByOv, locBySeg, locAll := collectLocalHintsMap(localTargets, overrides)

	grpByOv := make(map[string][]string)
	grpBySelTop := make(map[string][]string)
	var grpAll []string
	for _, g := range groups {
		_, archBase := SplitRemoteParent(g.Archive)
		cleanArch := catalog.ExtractCleanAnimeName(archBase)
		hints := []string{cleanArch, archBase}
		if g.DestOverride != "" {
			ov := paths.CleanDestOverride(g.DestOverride)
			grpByOv[strings.ToLower(ov)] = append(grpByOv[strings.ToLower(ov)], hints...)
		} else if len(g.SelectPaths) > 0 {
			for _, sp := range g.SelectPaths {
				if seg := firstRelSeg(sp + "/"); seg != "" {
					grpBySelTop[strings.ToLower(seg)] = append(grpBySelTop[strings.ToLower(seg)], hints...)
				}
			}
		}
		grpAll = append(grpAll, hints...)
	}

	var roots []string
	seen := make(map[string]struct{})
	hintsByRoot := make(map[string][]string)
	for _, it := range combinedItems {
		if it.IsDir || it.IsCover {
			continue
		}
		root := placementRootForItem(it.RelPath, overrides)
		if root == "" {
			cn := strings.TrimSpace(containerName)
			if cn != "" && !strings.EqualFold(cn, "Selecao-Combinada") {
				root = paths.SafeName(catalog.ExtractCleanAnimeName(cn))
			}
		}
		if root == "" {
			continue
		}
		top := firstRelSeg(root + "/")
		if _, isCov := covered[strings.ToLower(top)]; isCov && !strings.Contains(root, "/") {
			continue
		}
		rk := strings.ToLower(root)
		if _, dup := seen[rk]; !dup {
			seen[rk] = struct{}{}
			roots = append(roots, root)
		}
		hints := []string{root, catalog.ExtractCleanAnimeName(root)}
		hints = append(hints, locByOv[rk]...)
		hints = append(hints, locBySeg[rk]...)
		hints = append(hints, locBySeg[strings.ToLower(top)]...)
		hints = append(hints, grpByOv[rk]...)
		hints = append(hints, grpBySelTop[strings.ToLower(top)]...)
		hintsByRoot[root] = append(hintsByRoot[root], hints...)
	}
	if len(roots) == 1 {
		r := roots[0]
		hintsByRoot[r] = append(hintsByRoot[r], locAll...)
		hintsByRoot[r] = append(hintsByRoot[r], grpAll...)
		if fb := strings.TrimSpace(fallbackName); fb != "" {
			hintsByRoot[r] = append(hintsByRoot[r], fb, catalog.ExtractCleanAnimeName(fb))
		}
		if cn := strings.TrimSpace(containerName); cn != "" && !strings.EqualFold(cn, "Selecao-Combinada") {
			hintsByRoot[r] = append(hintsByRoot[r], cn, catalog.ExtractCleanAnimeName(cn))
		}
	}
	return roots, hintsByRoot
}

func mergePlanItemsUnique(dst *paths.Plan, extra []paths.PlannedItem) {
	if dst == nil || len(extra) == 0 {
		return
	}
	seen := make(map[string]struct{}, len(dst.Items))
	for _, it := range dst.Items {
		seen[strings.ToLower(it.RelPath)] = struct{}{}
	}
	added := false
	for _, it := range extra {
		k := strings.ToLower(it.RelPath)
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		dst.Items = append(dst.Items, it)
		added = true
	}
	if added {
		paths.SortPlanned(dst.Items)
	}
}
