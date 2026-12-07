package transfer

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/paths"
)

// BuildPlanWithCovers creates a paths.Plan from resolved remote files rooted at
// each anime's directory and, when includeCovers is true, matches catalog entries
// and embeds their cover images into each anime folder.
func BuildPlanWithCovers(
	ctx context.Context,
	files []anitsu.RemoteFile,
	entries []catalog.Entry,
	includeCovers bool,
	onStatus func(string),
) paths.Plan {
	items := make([]paths.PlannedItem, 0, len(files))
	remotePaths := make([]string, 0, len(files))
	for _, f := range files {
		items = append(items, paths.PlannedItem{
			RemotePath: f.RemotePath,
			Size:       f.Size,
		})
		remotePaths = append(remotePaths, f.RemotePath)
	}
	var knownFolders []string
	if len(entries) > 0 {
		for folder := range catalog.MatchFolders(entries, remotePaths) {
			knownFolders = append(knownFolders, folder)
		}
	}
	basePlan := paths.BuildPlanWithFolders(items, knownFolders)
	if !includeCovers || len(entries) == 0 || len(items) == 0 {
		return basePlan
	}

	matched := catalog.MatchCovers(entries, remotePaths)
	if len(matched) == 0 {
		return basePlan
	}

	if onStatus != nil {
		onStatus(fmt.Sprintf("Baixando %d capa(s)...", len(matched)))
	}

	type coverJob struct {
		folder string
		entry  catalog.Entry
	}
	jobs := make([]coverJob, 0, len(matched))
	for folder, e := range matched {
		jobs = append(jobs, coverJob{folder: folder, entry: e})
	}

	var (
		mu         sync.Mutex
		coverItems []paths.PlannedItem
		wg         sync.WaitGroup
		sem        = make(chan struct{}, 4)
	)

	existingRel := make(map[string]struct{}, len(basePlan.Items))
	for _, it := range basePlan.Items {
		existingRel[strings.ToLower(it.RelPath)] = struct{}{}
	}

	for _, job := range jobs {
		wg.Add(1)
		go func(j coverJob) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			data, fname, err := catalog.FetchCoverBytes(ctx, j.entry)
			if err != nil || len(data) == 0 {
				return
			}

			// Keep the LCA directory unchanged when user selected a subfolder
			// (e.g. Re-Zero/Season 1) inside the anime folder (Re-Zero).
			targetFolder := j.folder
			if basePlan.CommonDirPath != "" && isStrictAncestor(j.folder, basePlan.CommonDirPath) {
				targetFolder = basePlan.CommonDirPath
			}
			coverRemote := paths.JoinRemote(targetFolder, fname)

			mu.Lock()
			coverItems = append(coverItems, paths.PlannedItem{
				RemotePath: coverRemote,
				Size:       int64(len(data)),
				IsCover:    true,
				CoverData:  data,
			})
			mu.Unlock()
		}(job)
	}
	wg.Wait()

	if len(coverItems) == 0 {
		return basePlan
	}

	combined := append(items, coverItems...)
	fullPlan := paths.BuildPlanWithFolders(combined, knownFolders)
	// Deduplicate if remote folder already had an identically named cover file.
	dedup := make([]paths.PlannedItem, 0, len(fullPlan.Items))
	seen := make(map[string]struct{}, len(fullPlan.Items))
	for _, it := range fullPlan.Items {
		key := strings.ToLower(it.RelPath)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		dedup = append(dedup, it)
	}
	fullPlan.Items = dedup
	return fullPlan
}

// DownloadCoversOnly fetches cover images standalone for the given remote paths
// (anime folders, files, or catalog paths) and writes them under destDir preserving
// the LCA folder structure.
func DownloadCoversOnly(
	ctx context.Context,
	remoteTargets []string,
	entries []catalog.Entry,
	destDir string,
	onProgress func(done, total int, name string),
) (int, error) {
	anitsuTargets, _, _ := paths.PartitionTargets(remoteTargets)
	matched := catalog.MatchCovers(entries, anitsuTargets)

	type coverTarget struct {
		folder      string
		exactRelDir string
		entry       catalog.Entry
	}
	list := make([]coverTarget, 0, len(matched))
	var items []paths.PlannedItem
	coveredFolders := make(map[string]struct{}, len(matched))

	for folder, e := range matched {
		fname := catalog.CoverFilename(e.Image)
		coveredFolders[strings.ToLower(strings.Trim(folder, "/"))] = struct{}{}
		list = append(list, coverTarget{folder: folder, entry: e})
		items = append(items, paths.PlannedItem{
			RemotePath: paths.JoinRemote(folder, fname),
			IsCover:    true,
		})
	}

	// Fallback title/hint matching for remote .tar.enc, plain rclone dirs,
	// local folders, Nyaa sources, or renamed Anitsu paths not matching by exact path.
	var fallbackTargets []string
	for _, raw := range remoteTargets {
		pt := paths.ParseTarget(raw)
		if pt.Kind == paths.TargetDir {
			continue
		}
		if pt.Kind == paths.TargetAnitsu && !strings.Contains(pt.AnitsuPath, ":") || paths.IsWorldsubTarget(raw) {
			segs := paths.SplitRemote(pt.AnitsuPath)
			alreadyMatched := false
			for l := 1; l <= len(segs); l++ {
				if _, ok := coveredFolders[strings.ToLower(strings.Join(segs[:l], "/"))]; ok {
					alreadyMatched = true
					break
				}
			}
			if alreadyMatched && pt.DestOverride == "" {
				continue
			}
		}
		fallbackTargets = append(fallbackTargets, raw)
	}
	if len(fallbackTargets) > 0 {
		roots, hintsByRoot := ResolveExtraTargetsAndHints(fallbackTargets)
		seenExtra := make(map[string]struct{})
		for _, root := range roots {
			hints := append([]string{root, path.Base(root)}, hintsByRoot[root]...)
			e, ok := catalog.MatchByHints(hints, entries)
			if !ok || strings.TrimSpace(e.Image) == "" {
				continue
			}
			rk := strings.ToLower(root)
			if _, dup := seenExtra[rk]; dup {
				continue
			}
			seenExtra[rk] = struct{}{}
			list = append(list, coverTarget{folder: root, exactRelDir: root, entry: e})
		}
	}

	if len(list) == 0 {
		return 0, fmt.Errorf("nenhuma capa encontrada no catálogo para os caminhos informados")
	}

	plan := paths.BuildPlan(items)
	relByRemote := make(map[string]string, len(plan.Items))
	for _, it := range plan.Items {
		relByRemote[it.RemotePath] = it.RelPath
	}

	var (
		saved int
		mu    sync.Mutex
		wg    sync.WaitGroup
		sem   = make(chan struct{}, 6)
		done  int
	)
	total := len(list)
	for _, ct := range list {
		wg.Add(1)
		go func(c coverTarget) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			data, fname, err := catalog.FetchCoverBytes(ctx, c.entry)
			if err != nil || len(data) == 0 {
				mu.Lock()
				done++
				if onProgress != nil {
					onProgress(done, total, c.entry.Title)
				}
				mu.Unlock()
				return
			}
			var rel string
			if c.exactRelDir != "" {
				rel = paths.JoinRemote(c.exactRelDir, fname)
			} else {
				remoteKey := paths.JoinRemote(c.folder, fname)
				rel = relByRemote[remoteKey]
				if rel == "" {
					rel = paths.SafeName(c.entry.Name) + "/" + fname
				}
			}
			dest := paths.LocalPath(destDir, rel)
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err == nil {
				if err := os.WriteFile(dest, data, 0o644); err == nil {
					mu.Lock()
					saved++
					mu.Unlock()
				}
			}
			mu.Lock()
			done++
			if onProgress != nil {
				onProgress(done, total, rel)
			}
			mu.Unlock()
		}(ct)
	}
	wg.Wait()
	return saved, ctx.Err()
}

func isStrictAncestor(ancestor, descendant string) bool {
	a := strings.Trim(ancestor, "/")
	d := strings.Trim(descendant, "/")
	if a == "" || d == "" || len(a) >= len(d) {
		return false
	}
	return strings.HasPrefix(strings.ToLower(d), strings.ToLower(a)+"/")
}
