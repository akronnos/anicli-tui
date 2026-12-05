package transfer

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/paths"
)

// PlanExtrasOptions configures optional extras (cover artwork and soundtracks)
// attached to a download or stream plan alongside the main anime files.
type PlanExtrasOptions struct {
	Client        *anitsu.Client
	Catalog       []catalog.Entry
	OSTCatalog    []catalog.Entry // optional preloaded OST index; loaded/cached when nil
	IncludeCovers bool
	IncludeOST    bool
	OnStatus      func(string)
}

// BuildPlanWithExtras builds a LCA-preserving paths.Plan from files and
// optionally embeds cover artwork (when IncludeCovers is true) and matching OST
// folders from Anitsu Cloud (when IncludeOST is true).
func BuildPlanWithExtras(
	ctx context.Context,
	files []anitsu.RemoteFile,
	opts PlanExtrasOptions,
) paths.Plan {
	plan := BuildPlanWithCovers(ctx, files, opts.Catalog, opts.IncludeCovers, opts.OnStatus)
	if !opts.IncludeOST || opts.Client == nil || len(files) == 0 {
		return plan
	}
	return attachMatchedOSTs(ctx, plan, files, opts)
}

type animeOSTTarget struct {
	placementFolder string
	variants        []string
	searchQuery     string
}

// AttachCatalogExtrasToPlan embeds cover artwork (when IncludeCovers is true
// and matchedCatalog is non-nil) and matching Anitsu OST files (when IncludeOST
// is true and Client != nil) directly under rootDir inside plan.
func AttachCatalogExtrasToPlan(
	ctx context.Context,
	plan paths.Plan,
	rootDir string,
	matchedCatalog *catalog.Entry,
	opts PlanExtrasOptions,
) paths.Plan {
	safeRoot := paths.SafeName(strings.TrimSpace(rootDir))
	if safeRoot == "" {
		safeRoot = paths.SafeName(plan.CommonDirName)
	}
	if safeRoot == "" {
		return plan
	}

	existingRel := make(map[string]struct{}, len(plan.Items))
	for _, it := range plan.Items {
		existingRel[strings.ToLower(it.RelPath)] = struct{}{}
	}

	if opts.IncludeCovers && matchedCatalog != nil {
		if opts.OnStatus != nil {
			opts.OnStatus("Baixando capa de " + safeRoot + "...")
		}
		if data, fname, err := catalog.FetchCoverBytes(ctx, *matchedCatalog); err == nil && len(data) > 0 {
			rel := safeRoot + "/" + paths.SafeName(fname)
			if _, dup := existingRel[strings.ToLower(rel)]; !dup {
				existingRel[strings.ToLower(rel)] = struct{}{}
				plan.Items = append(plan.Items, paths.PlannedItem{
					RemotePath: rel,
					RelPath:    rel,
					Size:       int64(len(data)),
					IsCover:    true,
					CoverData:  data,
				})
			}
		}
	}

	if opts.IncludeOST && opts.Client != nil {
		variants := buildTitleVariants(matchedCatalog, nil, safeRoot)
		if len(variants) > 0 {
			targets := []animeOSTTarget{{
				placementFolder: safeRoot,
				variants:        variants,
				searchQuery:     catalog.StripOSTSuffixes(variants[0]),
			}}
			plan = attachMatchedOSTsForTargets(ctx, plan, targets, opts)
		}
	}

	paths.SortPlanned(plan.Items)
	return plan
}

func attachMatchedOSTs(
	ctx context.Context,
	basePlan paths.Plan,
	files []anitsu.RemoteFile,
	opts PlanExtrasOptions,
) paths.Plan {
	if ctx.Err() != nil {
		return basePlan
	}
	targets := collectAnimeOSTTargets(basePlan, files, opts.Catalog)
	if len(targets) == 0 {
		return basePlan
	}
	return attachMatchedOSTsForTargets(ctx, basePlan, targets, opts)
}

func attachMatchedOSTsForTargets(
	ctx context.Context,
	basePlan paths.Plan,
	targets []animeOSTTarget,
	opts PlanExtrasOptions,
) paths.Plan {
	if ctx.Err() != nil || len(targets) == 0 {
		return basePlan
	}

	ostIndex := opts.OSTCatalog
	if len(ostIndex) == 0 {
		if opts.OnStatus != nil {
			opts.OnStatus("Indexando pastas OST na nuvem...")
		}
		listFn := func(c context.Context, rp string) ([]catalog.CloudDirItem, error) {
			listing, err := opts.Client.List(c, rp)
			if err != nil {
				return nil, err
			}
			out := make([]catalog.CloudDirItem, len(listing.Files))
			for i, f := range listing.Files {
				out[i] = catalog.CloudDirItem{Name: f.Name, IsDirectory: f.IsDirectory}
			}
			return out, nil
		}
		if fetched, err := catalog.FetchCloudOSTFolders(ctx, false, listFn); err == nil {
			ostIndex = fetched
		}
	}

	if len(targets) == 0 {
		return basePlan
	}

	existingRemote := make(map[string]struct{}, len(basePlan.Items))
	existingRel := make(map[string]struct{}, len(basePlan.Items))
	for _, it := range basePlan.Items {
		if it.RemotePath != "" {
			existingRemote[strings.ToLower(strings.Trim(it.RemotePath, "/"))] = struct{}{}
		}
		if it.RelPath != "" {
			existingRel[strings.ToLower(it.RelPath)] = struct{}{}
		}
	}

	var extraOSTItems []paths.PlannedItem
	addedOSTFolders := make(map[string]struct{}, 4)

	for _, t := range targets {
		if ctx.Err() != nil {
			break
		}

		var candidates []catalog.Entry
		if len(ostIndex) > 0 {
			candidates = append(candidates, catalog.MatchOSTEntries(ostIndex, t.variants)...)
		}

		// Also query live `/api/search` for recently added OSTs not yet cached.
		if t.searchQuery != "" {
			if sr, err := opts.Client.Search(ctx, t.searchQuery); err == nil && sr != nil {
				var srvOST []catalog.Entry
				for _, r := range sr.Results {
					if strings.EqualFold(strings.TrimSpace(r.Kind), "ost") || isUnderOSTRootPath(r.Path) {
						cleanPath := strings.Trim(r.Path, "/")
						if cleanPath == "" {
							continue
						}
						parent, name := splitParentLeaf(cleanPath)
						if name == "" {
							name = strings.TrimSpace(r.Name)
						}
						srvOST = append(srvOST, catalog.Entry{
							Name:  name,
							Path:  parent,
							Title: name,
						})
					}
				}
				if len(srvOST) > 0 {
					candidates = append(candidates, catalog.MatchOSTEntries(srvOST, t.variants)...)
				}
			}
		}

		// Deduplicate matched OST folders across local index + live search.
		var uniqueFolders []catalog.Entry
		seenTargetOST := make(map[string]struct{}, len(candidates))
		for _, c := range candidates {
			folder := strings.Trim(c.Folder(), "/")
			if folder == "" {
				continue
			}
			key := strings.ToLower(folder)
			if _, dup := seenTargetOST[key]; dup {
				continue
			}
			if _, globalDup := addedOSTFolders[key]; globalDup {
				continue
			}
			seenTargetOST[key] = struct{}{}
			uniqueFolders = append(uniqueFolders, c)
		}
		if len(uniqueFolders) == 0 {
			continue
		}

		// Sort deterministically by folder path.
		sort.Slice(uniqueFolders, func(i, j int) bool {
			return paths.NaturalCompare(uniqueFolders[i].Folder(), uniqueFolders[j].Folder()) < 0
		})

		_, rawAnimeLeaf := splitParentLeaf(t.placementFolder)
		placementRel := ""
		if rawAnimeLeaf != "" {
			placementRel = paths.SafeName(rawAnimeLeaf)
		}
		if opts.OnStatus != nil {
			opts.OnStatus(fmt.Sprintf("Buscando %d pasta(s) OST para %s...", len(uniqueFolders), t.searchQuery))
		}

		for _, ostEntry := range uniqueFolders {
			ostFolder := strings.Trim(ostEntry.Folder(), "/")
			addedOSTFolders[strings.ToLower(ostFolder)] = struct{}{}

			ostFiles, err := opts.Client.ResolveTargets(ctx, []string{ostFolder}, nil)
			if err != nil || len(ostFiles) == 0 {
				continue
			}
			ostLeaf := paths.SafeName(ostEntry.Name)
			if ostLeaf == "" {
				ostLeaf = "OST"
			}

			ostBaseSegs := paths.SplitRemote(ostFolder)
			for _, of := range ostFiles {
				rk := strings.ToLower(strings.Trim(of.RemotePath, "/"))
				if _, dup := existingRemote[rk]; dup {
					continue
				}
				fileSegs := paths.SplitRemote(of.RemotePath)
				var subSegs []string
				if len(fileSegs) > len(ostBaseSegs) {
					subSegs = fileSegs[len(ostBaseSegs):]
				} else if len(fileSegs) > 0 {
					subSegs = fileSegs[len(fileSegs)-1:]
				}
				if len(subSegs) > 1 && strings.EqualFold(paths.SafeName(subSegs[0]), "OST") {
					subSegs = subSegs[1:]
				}

				buildRel := func(withLeaf bool) string {
					safeSub := make([]string, 0, len(subSegs)+3)
					if placementRel != "" {
						safeSub = append(safeSub, placementRel)
					}
					safeSub = append(safeSub, "OST")
					if withLeaf && ostLeaf != "" {
						safeSub = append(safeSub, ostLeaf)
					}
					for _, seg := range subSegs {
						if s := paths.SafeName(seg); s != "" {
							safeSub = append(safeSub, s)
						}
					}
					return strings.Join(safeSub, "/")
				}

				rel := buildRel(false)
				if _, dup := existingRel[strings.ToLower(rel)]; dup {
					// Disambiguate colliding track names across multiple matched OST folders.
					rel = buildRel(true)
					if _, dupLeaf := existingRel[strings.ToLower(rel)]; dupLeaf {
						continue
					}
				}
				existingRemote[rk] = struct{}{}
				existingRel[strings.ToLower(rel)] = struct{}{}
				extraOSTItems = append(extraOSTItems, paths.PlannedItem{
					RemotePath: of.RemotePath,
					RelPath:    rel,
					Size:       of.Size,
				})
			}
		}
	}

	if len(extraOSTItems) == 0 {
		return basePlan
	}
	basePlan.Items = append(basePlan.Items, extraOSTItems...)
	paths.SortPlanned(basePlan.Items)
	return basePlan
}

func collectAnimeOSTTargets(basePlan paths.Plan, files []anitsu.RemoteFile, catEntries []catalog.Entry) []animeOSTTarget {
	byFolderLower := make(map[string]catalog.Entry, len(catEntries))
	for _, e := range catEntries {
		f := strings.Trim(e.Folder(), "/")
		if f != "" {
			byFolderLower[strings.ToLower(f)] = e
		}
	}

	seenPlacement := make(map[string]struct{}, 4)
	var out []animeOSTTarget

	for _, rf := range files {
		segs := paths.SplitRemote(rf.RemotePath)
		if len(segs) == 0 {
			continue
		}
		var matchedEntry *catalog.Entry
		var matchedFolder string
		for l := 1; l <= len(segs); l++ {
			cand := strings.Join(segs[:l], "/")
			if e, ok := byFolderLower[strings.ToLower(cand)]; ok {
				copyE := e
				matchedEntry = &copyE
				matchedFolder = cand
			}
		}

		placement := matchedFolder
		if placement == "" {
			placement = inferAnimeFolderFromSegments(segs)
		}
		if basePlan.CommonDirPath != "" && (placement == "" || isStrictAncestor(placement, basePlan.CommonDirPath)) {
			placement = basePlan.CommonDirPath
		}
		if placement == "" && len(segs) > 1 {
			placement = strings.Join(segs[:len(segs)-1], "/")
		}

		pKey := strings.ToLower(strings.Trim(placement, "/"))
		if _, dup := seenPlacement[pKey]; dup {
			continue
		}
		seenPlacement[pKey] = struct{}{}

		variants := buildTitleVariants(matchedEntry, segs, placement)
		if len(variants) == 0 {
			continue
		}
		out = append(out, animeOSTTarget{
			placementFolder: placement,
			variants:        variants,
			searchQuery:     catalog.StripOSTSuffixes(variants[0]),
		})
	}
	return out
}

func buildTitleVariants(entry *catalog.Entry, fileSegs []string, placement string) []string {
	seen := make(map[string]struct{}, 8)
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if len(catalog.Normalize(s)) < 2 {
			return
		}
		if _, dup := seen[s]; dup {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}

	if entry != nil {
		for _, t := range entry.AllTitles() {
			add(t)
		}
	}
	inferred := inferAnimeFolderFromSegments(fileSegs)
	if inferred != "" {
		_, leaf := splitParentLeaf(inferred)
		add(leaf)
	}
	if placement != "" {
		_, leaf := splitParentLeaf(placement)
		add(leaf)
	}
	// Expand split dual-titles ("A / B") cleanly.
	for _, v := range append([]string(nil), out...) {
		for _, sep := range []string{" / ", " | "} {
			if strings.Contains(v, sep) {
				for _, part := range strings.Split(v, sep) {
					if len(catalog.Normalize(part)) >= 4 {
						add(part)
					}
				}
			}
		}
	}
	return out
}

func inferAnimeFolderFromSegments(segs []string) string {
	if len(segs) <= 1 {
		return ""
	}
	dirSegs := segs[:len(segs)-1]
	idx := paths.InferAnimeRootIndex(dirSegs)
	if idx < 0 || idx >= len(dirSegs) {
		return ""
	}
	return strings.Join(dirSegs[:idx+1], "/")
}

func isUnderOSTRootPath(remotePath string) bool {
	segs := paths.SplitRemote(remotePath)
	if len(segs) == 0 {
		return false
	}
	n := catalog.Normalize(segs[0])
	switch n {
	case "ost", "osts", "soundtrack", "soundtracks", "musica", "musicas", "music":
		return true
	}
	return strings.HasPrefix(n, "ost")
}

func splitParentLeaf(cleanPath string) (string, string) {
	cleanPath = strings.Trim(cleanPath, "/")
	if cleanPath == "" {
		return "", ""
	}
	if idx := strings.LastIndexByte(cleanPath, '/'); idx >= 0 {
		return cleanPath[:idx], cleanPath[idx+1:]
	}
	return "", cleanPath
}
