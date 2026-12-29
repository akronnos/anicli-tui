package transfer

import (
	"cmp"
	"context"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
)

// PlanExtrasOptions configures optional extras (cover artwork and soundtracks)
// attached to a download or stream plan alongside the main anime files.
type PlanExtrasOptions struct {
	Client        *anitsu.Client
	Catalog       []catalog.Entry
	OSTCatalog    []catalog.Entry     // optional preloaded OST index; loaded/cached when nil
	SearchHints   []string            // optional extra anime title hints (e.g. archive filename stem)
	ItemPaths     []string            // optional known file/folder RelPaths for per-season OST placement
	Others        []paths.PlannedItem // what else goes to the same place, besides the plan
	Dest          string              // folder of this device where that is; songs of ItemPaths are there already
	onlyCovers    bool                // nothing else waits for them
	IncludeCovers bool
	IncludeOST    bool
	OSTFormat     string // of the albums that are there in both (config.OSTFLAC, OSTMP3), or "" for all
	OnStatus      func(string)
	OnMissing     func(error)      // why the plan may lack some of the OST: the cloud didn't list it
	OnLeftOut     func(size int64) // of what is there in OSTFormat as well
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
	if opts.IncludeOST && opts.Client != nil && !opts.Client.IsPublicOnly() && len(files) > 0 {
		plan = attachMatchedOSTs(ctx, plan, files, opts)
	}
	if !opts.IncludeCovers || !slices.ContainsFunc(plan.Items, func(it paths.PlannedItem) bool { return isSong(it.RelPath) }) {
		return plan
	}
	var at []animeAt
	for _, t := range collectAnimeOSTTargets(plan, files, opts.Catalog) {
		if t.catalogEntry != nil {
			at = append(at, animeAt{resolvePlacementRel(t.placementFolder), *t.catalogEntry})
		}
	}
	return attachOSTCovers(ctx, plan, at, nil, opts)
}

// filesUnder are what goes to root, or is there already.
func filesUnder(root string, plan paths.Plan, opts PlanExtrasOptions) (files []string) {
	in := strings.ToLower(root) + "/"
	add := func(rel string) {
		if strings.HasPrefix(strings.ToLower(rel), in) {
			files = append(files, rel)
		}
	}
	for _, it := range plan.Items {
		add(it.RelPath)
	}
	for _, it := range opts.Others {
		add(it.RelPath)
	}
	for _, rel := range opts.ItemPaths {
		add(rel)
	}
	return files
}

type animeOSTTarget struct {
	placementFolder string
	variants        []string
	searchQuery     string
	catalogEntry    *catalog.Entry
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
	safeRoot := cleanSlashRel(rootDir)
	if safeRoot == "" {
		safeRoot = paths.SafeName(plan.CommonDirName)
	}
	if safeRoot == "" {
		return plan
	}

	if matchedCatalog == nil && len(opts.Catalog) > 0 {
		hints := make([]string, 0, 1+len(opts.SearchHints))
		hints = append(hints, safeRoot)
		hints = append(hints, opts.SearchHints...)
		if m, ok := catalog.MatchVideosByHints(hints, filesUnder(safeRoot, plan, opts), opts.Catalog); ok {
			copyE := m
			matchedCatalog = &copyE
		}
	}

	if opts.IncludeCovers && matchedCatalog != nil {
		plan = attachCovers(ctx, plan, []animeAt{{safeRoot, *matchedCatalog}}, opts)
	}

	if opts.IncludeOST && opts.Client != nil && !opts.Client.IsPublicOnly() {
		variants := buildTitleVariants(matchedCatalog, nil, safeRoot)
		for _, h := range opts.SearchHints {
			variants = appendVariantUnique(variants, h)
			if cleaned := catalog.ExtractCleanAnimeName(h); cleaned != "" {
				variants = appendVariantUnique(variants, cleaned)
			}
		}
		if len(variants) > 0 {
			targets := []animeOSTTarget{{
				placementFolder: safeRoot,
				variants:        variants,
				searchQuery:     catalog.StripOSTSuffixes(variants[0]),
				catalogEntry:    matchedCatalog,
			}}
			plan = attachMatchedOSTsForTargets(ctx, plan, targets, opts)
		}
	}
	var at []animeAt
	if matchedCatalog != nil {
		at = []animeAt{{safeRoot, *matchedCatalog}}
	}
	plan = attachOSTCovers(ctx, plan, at, []string{safeRoot}, opts)

	paths.SortPlanned(plan.Items)
	return plan
}

// AttachExtrasForRoots resolves covers and OSTs for arbitrary anime placement
// folders (e.g. extracted remote archives, plain rclone folders, or local dirs),
// using optional per-root search hints to identify the catalog/OST title.
func AttachExtrasForRoots(
	ctx context.Context,
	plan paths.Plan,
	roots []string,
	hintsByRoot map[string][]string,
	opts PlanExtrasOptions,
) paths.Plan {
	if (!opts.IncludeCovers && !opts.IncludeOST) || len(roots) == 0 {
		return plan
	}
	cat := opts.Catalog
	if len(cat) == 0 {
		anitsuCat, _ := catalog.LoadOrFetch(ctx, false, nil)
		wsCat, _ := catalog.LoadOrFetchWorldsub(ctx, false, nil)
		cat = catalog.MergeEntries(anitsuCat, wsCat)
		opts.Catalog = cat
	}
	seenRoots := make(map[string]struct{}, len(roots))
	var (
		ostTargets []animeOSTTarget
		covered    []animeAt
	)
	for _, root := range roots {
		cleanRoot := cleanSlashRel(root)
		if cleanRoot == "" {
			continue
		}
		rk := strings.ToLower(cleanRoot)
		if _, dup := seenRoots[rk]; dup {
			continue
		}
		seenRoots[rk] = struct{}{}

		hints := make([]string, 0, 2+len(hintsByRoot[root])+len(hintsByRoot[cleanRoot]))
		hints = append(hints, cleanRoot)
		if leaf := path.Base(cleanRoot); leaf != "" && leaf != "." {
			hints = append(hints, leaf)
		}
		hints = append(hints, hintsByRoot[root]...)
		hints = append(hints, hintsByRoot[cleanRoot]...)

		var matchedPtr *catalog.Entry
		if len(cat) > 0 {
			if m, ok := catalog.MatchVideosByHints(hints, filesUnder(cleanRoot, plan, opts), cat); ok {
				copyE := m
				matchedPtr = &copyE
			}
		}
		if matchedPtr != nil {
			covered = append(covered, animeAt{cleanRoot, *matchedPtr})
		}

		if opts.IncludeOST && opts.Client != nil && !opts.Client.IsPublicOnly() {
			variants := buildTitleVariants(matchedPtr, nil, cleanRoot)
			for _, h := range hints {
				variants = appendVariantUnique(variants, h)
				if cleaned := catalog.ExtractCleanAnimeName(h); cleaned != "" {
					variants = appendVariantUnique(variants, cleaned)
				}
			}
			if len(variants) > 0 {
				ostTargets = append(ostTargets, animeOSTTarget{
					placementFolder: cleanRoot,
					variants:        variants,
					searchQuery:     catalog.StripOSTSuffixes(variants[0]),
					catalogEntry:    matchedPtr,
				})
			}
		}
	}
	if opts.IncludeCovers {
		plan = attachCovers(ctx, plan, covered, opts)
	}
	paths.SortPlanned(plan.Items)
	if len(ostTargets) > 0 {
		plan = attachMatchedOSTsForTargets(ctx, plan, ostTargets, opts)
	}
	plan = attachOSTCovers(ctx, plan, covered, slices.Collect(maps.Keys(seenRoots)), opts)
	if plan.CommonDirName == "" && len(roots) == 1 {
		plan.CommonDirName = path.Base(cleanSlashRel(roots[0]))
	}
	return plan
}

// ResolveExtraTargetsAndHints derives local/container placement folders and
// title-matching hints for mixed targets including remote `.tar.enc` archives,
// plain rclone paths (e.g. `gdrive:Animes/Tenki no Ko`), local folders, Nyaa, and Anitsu.
func ResolveExtraTargetsAndHints(targets []string) (roots []string, hintsByRoot map[string][]string) {
	hintsByRoot = make(map[string][]string)
	seen := make(map[string]struct{})
	add := func(root string, hints ...string) {
		clean := cleanSlashRel(root)
		if clean == "" {
			return
		}
		rk := strings.ToLower(clean)
		if _, dup := seen[rk]; !dup {
			seen[rk] = struct{}{}
			roots = append(roots, clean)
		}
		for _, h := range hints {
			h = strings.TrimSpace(h)
			if h != "" {
				hintsByRoot[clean] = append(hintsByRoot[clean], h)
			}
		}
	}

	for _, raw := range targets {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		pt := paths.ParseTarget(trimmed)
		switch pt.Kind {
		case paths.TargetDir:
			continue
		case paths.TargetRemotePartial:
			archSlash := strings.ReplaceAll(pt.RemoteArchive, "\\", "/")
			archName := path.Base(strings.TrimRight(archSlash, "/"))
			archClean := catalog.ExtractCleanAnimeName(archName)
			innerFirst := firstCleanSeg(pt.InnerPath)
			var root string
			switch {
			case pt.DestOverride != "":
				root = paths.CleanDestOverride(pt.DestOverride)
			case innerFirst != "" && !paths.IsBucketFolderName(innerFirst) && len(strings.Split(strings.Trim(pt.InnerPath, "/"), "/")) > 0 && !strings.Contains(innerFirst, "."):
				root = paths.SafeName(innerFirst)
			case archClean != "":
				root = paths.SafeName(archClean)
			default:
				root = paths.SafeName(strings.TrimSuffix(strings.TrimSuffix(archName, ".enc"), ".tar"))
			}
			add(root, archClean, archName, pt.InnerPath, innerFirst)
		case paths.TargetLocal:
			base := filepath.Base(filepath.Clean(pt.LocalPath))
			clean := catalog.ExtractCleanAnimeName(base)
			var root string
			if info, err := os.Stat(pt.LocalPath); err == nil && info.IsDir() {
				root = paths.SafeName(base)
			} else {
				root = paths.SafeName(nonEmptyExtra(clean, base))
			}
			if pt.DestOverride != "" {
				root = paths.CleanDestOverride(pt.DestOverride)
			}
			add(root, base, clean)
		case paths.TargetNyaa:
			_, lbl, _ := paths.FormatTargetDisplay(trimmed)
			clean := catalog.ExtractCleanAnimeName(lbl)
			root := paths.SafeName(nonEmptyExtra(clean, lbl))
			if pt.DestOverride != "" {
				root = paths.CleanDestOverride(pt.DestOverride)
			}
			add(root, clean, lbl)
		default:
			// Detect plain rclone paths such as "gdrive:Animes/Letra N/No Game No Life"
			// (colons present, not http/worldsub).
			if strings.Contains(pt.AnitsuPath, ":") &&
				!strings.HasPrefix(strings.ToLower(pt.AnitsuPath), "http") &&
				!paths.IsWorldsubTarget(pt.AnitsuPath) {
				segs := paths.SplitRemote(pt.AnitsuPath)
				leaf := ""
				if len(segs) > 0 {
					leaf = segs[len(segs)-1]
				}
				if idx := strings.LastIndexAny(strings.TrimRight(pt.AnitsuPath, "/\\"), "/:"); idx >= 0 {
					leaf = strings.TrimSpace(pt.AnitsuPath[idx+1:])
				}
				clean := catalog.ExtractCleanAnimeName(leaf)
				var root string
				if isMediaOrArchiveName(leaf) {
					// File path: clean filename/release tags into anime folder name.
					root = paths.SafeName(nonEmptyExtra(clean, leaf))
				} else {
					// Folder path: preserve exact directory name (including year/season suffix like "Overlord (2015)").
					root = paths.SafeName(nonEmptyExtra(leaf, clean))
				}
				extraHints := []string{leaf, clean}
				if len(segs) >= 2 && !paths.IsBucketFolderName(segs[len(segs)-2]) {
					lm := catalog.ParseSeasonDate(leaf)
					if lm.HasSeason || lm.IsFinalSeason || lm.Part > 0 || (lm.HasDate() && clean == "") {
						parent := segs[len(segs)-2]
						root = paths.SafeName(nonEmptyExtra(parent, catalog.ExtractCleanAnimeName(parent)))
						extraHints = append([]string{parent, catalog.ExtractCleanAnimeName(parent)}, extraHints...)
					}
				}
				if pt.DestOverride != "" {
					root = paths.CleanDestOverride(pt.DestOverride)
				}
				add(root, extraHints...)
				continue
			}
			// Anitsu / Worldsub target.
			_, containerRel, isFile := paths.TargetContainerPath(trimmed)
			root := containerRel
			if isFile {
				root = path.Dir(containerRel)
				if root == "." {
					root = ""
				}
			}
			if root == "" {
				_, leaf, _ := paths.TargetSourceOnly(trimmed)
				root = paths.SafeName(catalog.ExtractCleanAnimeName(leaf))
			}
			add(root, pt.AnitsuPath, path.Base(strings.TrimRight(pt.AnitsuPath, "/")))
		}
	}
	return roots, hintsByRoot
}

// DownloadExtrasOnly fetches cover artwork and/or matching Anitsu OST files
// standalone into dlOpts.DestDir for any combination of remote `.tar.enc`,
// plain rclone folders, Anitsu/World Cloud, Local, or Nyaa targets.
func DownloadExtrasOnly(
	ctx context.Context,
	client *anitsu.Client,
	targets []string,
	opts PlanExtrasOptions,
	dlOpts LocalDownloadOptions,
) (int, error) {
	if !opts.IncludeCovers && !opts.IncludeOST {
		return 0, nil
	}
	roots, hintsByRoot := ResolveExtraTargetsAndHints(targets)
	if len(roots) == 0 {
		return 0, i18n.Error("no valid anime was given to download extras of")
	}
	opts.Client, opts.Dest = client, dlOpts.DestDir
	var missing error
	opts.OnMissing = func(err error) { missing = err }
	opts.ItemPaths = append(append([]string(nil), opts.ItemPaths...), collectExtraTargetItemPaths(targets)...)
	plan := AttachExtrasForRoots(ctx, paths.Plan{}, roots, hintsByRoot, opts)
	if missing != nil {
		missing = i18n.Errorf("couldn't look for all of the OST: %w", missing)
	}
	if len(plan.Items) == 0 {
		if missing != nil {
			return 0, missing
		}
		if opts.IncludeOST && !opts.IncludeCovers && (client == nil || client.IsPublicOnly()) {
			return 0, i18n.Error("no OST found (run `anicli login` to look for OSTs on Anitsu)")
		}
		if opts.IncludeOST && (client == nil || client.IsPublicOnly()) {
			return 0, i18n.Error("no cover found in the catalog (OSTs need a login to Anitsu)")
		}
		return 0, i18n.Error("no cover or OST found for the given items")
	}
	if err := DownloadLocal(ctx, client, plan, dlOpts); err != nil {
		return 0, err
	}
	return len(plan.Items), missing
}

func appendVariantUnique(variants []string, s string) []string {
	s = strings.TrimSpace(s)
	if len(catalog.Normalize(s)) < 2 {
		return variants
	}
	for _, ex := range variants {
		if strings.EqualFold(ex, s) {
			return variants
		}
	}
	return append(variants, s)
}

func cleanSlashRel(p string) string {
	parts := strings.Split(strings.Trim(strings.ReplaceAll(p, "\\", "/"), "/"), "/")
	clean := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		if safe := paths.SafeName(seg); safe != "" {
			clean = append(clean, safe)
		}
	}
	return strings.Join(clean, "/")
}

func firstCleanSeg(p string) string {
	s := strings.Trim(strings.ReplaceAll(p, "\\", "/"), "/")
	if s == "" {
		return ""
	}
	if idx := strings.IndexByte(s, '/'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return strings.TrimSpace(s)
}

func nonEmptyExtra(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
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
	if ctx.Err() != nil || len(targets) == 0 || opts.Client == nil || opts.Client.IsPublicOnly() {
		return basePlan
	}

	var (
		mu    sync.Mutex // several folders are listed at once
		doing string
	)
	say := func(text string, wait bool) {
		mu.Lock()
		defer mu.Unlock()
		if !wait {
			doing = text
		}
		if opts.OnStatus != nil {
			opts.OnStatus(cmp.Or(text, doing))
		}
	}
	tell := func(text string) { say(text, false) }
	ctx = anitsu.OnWait(ctx, func(left time.Duration) {
		text := ""
		if left > 0 {
			text = anitsu.AboutWait(left)
		}
		say(text, true)
	})
	missing := func(err error) {
		if opts.OnMissing != nil && ctx.Err() == nil {
			opts.OnMissing(err)
		}
	}

	ostIndex := opts.OSTCatalog
	var indexErr error // why there may be more in it
	if len(ostIndex) == 0 {
		tell(i18n.T("Indexing the OST folders of the cloud..."))
		ostIndex, indexErr = catalog.FetchCloudOSTFolders(ctx, false, CloudFolders(opts.Client))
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

	resolvedPlacements := make([]string, len(targets))
	baseKeys := make([]string, len(targets))
	baseKeyCounts := make(map[string]int, len(targets))
	targetMetas := make([]catalog.SeasonDateMeta, len(targets))

	for i, t := range targets {
		resolvedPlacements[i] = resolvePlacementRel(t.placementFolder)
		baseKey := normalizedBaseAnimeKey(t.variants, resolvedPlacements[i])
		baseKeys[i] = baseKey
		if baseKey != "" {
			baseKeyCounts[baseKey]++
		}
		tm := catalog.ParseSeasonDateFromSegments(t.placementFolder, resolvedPlacements[i])
		if t.catalogEntry != nil {
			catTitleMeta := catalog.ParseSeasonDate(nonEmptyExtra(t.catalogEntry.Title, t.catalogEntry.Name))
			if t.catalogEntry.Year != nil && *t.catalogEntry.Year > 0 && !tm.HasDate() {
				// Only inherit catalog entry year onto target root when its season matches (or neither specifies a conflicting season).
				if !(tm.HasSeason && catTitleMeta.HasSeason && tm.Season != catTitleMeta.Season) {
					catTitleMeta.Year = int(*t.catalogEntry.Year)
				}
			}
			tm = tm.MergeFrom(catTitleMeta)
		}
		targetMetas[i] = tm
	}
	assignChronologicalMetaRanks(targetMetas, baseKeys, baseKeyCounts)

	var extraOSTItems []paths.PlannedItem
	addedOSTTargetFolders := make(map[string]struct{}, 4)

	for ti, t := range targets {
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

		for _, shelf := range catalog.ShelvesFor(ostIndex, candidates, t.variants, t.catalogEntry) {
			on, err := foldersOn(ctx, opts.Client, shelf)
			if err != nil {
				missing(err)
			}
			candidates = append(candidates, catalog.MatchOSTEntries(on, t.variants)...)
		}
		if len(candidates) == 0 && indexErr != nil {
			missing(indexErr)
		}

		placementRel := resolvedPlacements[ti]
		targetFolderKey := strings.ToLower(placementRel)

		// Deduplicate matched OST folders across local index + live search for this target.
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
			if _, targetDup := addedOSTTargetFolders[key+"|"+targetFolderKey]; targetDup {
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

		slots := discoverSeasonSlots(placementRel, t.placementFolder, basePlan.Items, opts.ItemPaths)
		if len(slots) > 0 {
			enrichSeasonSlotsFromCatalog(slots, t.variants, opts.Catalog)
			assignChronologicalSlotRanks(slots)
		}
		targetMeta := targetMetas[ti]
		siblingMultiSeason := baseKeys[ti] != "" && baseKeyCounts[baseKeys[ti]] >= 2
		isSeasonScoped := len(slots) >= 2 || siblingMultiSeason ||
			(len(slots) == 1 && (slots[0].Meta.HasSeason || slots[0].Meta.IsFinalSeason)) ||
			targetMeta.HasSeason || targetMeta.IsFinalSeason

		only := len(slots) == 1 && !siblingMultiSeason && isOnlySeason(ctx, opts.Client, t.catalogEntry, slots[0])

		inferredOSTYears := inferOSTFolderYearRanks(slots, uniqueFolders)

		sources := catalog.OffShelves(uniqueFolders, placementRel, t.catalogEntry, opts.Catalog)
		tell(i18n.F("Fetching %d OST folder(s) for %s...", len(sources), t.searchQuery))

		for _, ostEntry := range sources {
			ostFolder := strings.Trim(ostEntry.Folder(), "/")
			addedOSTTargetFolders[strings.ToLower(ostFolder)+"|"+targetFolderKey] = struct{}{}
			ostFolderMeta := parseOSTEntryMeta(ostEntry.Entry)
			if ostFolderMeta.HasDate() && !ostFolderMeta.HasSeason {
				if inf, ok := inferredOSTYears[ostFolderMeta.Year]; ok {
					ostFolderMeta.InferredSeason = inf
				}
			}
			if isSeasonScoped && shouldSkipOSTFolderEarly(slots, targetMeta, ostFolderMeta) {
				continue
			}

			ostFiles, err := songsOf(ctx, opts.Client, ostEntry, func(n int) {
				tell(i18n.F("OST of %s: %d items found…", t.searchQuery, n))
			})
			if err != nil {
				missing(err)
				continue
			}
			ostFiles, twice := inOneFormat(ostFiles, opts.OSTFormat)
			if len(twice) > 0 && opts.OnLeftOut != nil {
				var size int64
				for _, f := range twice {
					size += f.Size
				}
				opts.OnLeftOut(size)
			}
			if len(ostFiles) == 0 {
				continue
			}
			ostLeaf := paths.SafeName(ostEntry.Name)
			if ostLeaf == "" {
				ostLeaf = "OST"
			}

			ostBaseSegs := paths.SplitRemote(ostFolder)
			// place tells where a file goes: the folder of the anime or of its
			// season, and the way to it from there.
			place := func(of anitsu.RemoteFile) (chosenDir string, subSegs []string, stripSub0, keepFile bool) {
				fileSegs := paths.SplitRemote(of.RemotePath)
				if len(fileSegs) > len(ostBaseSegs) {
					subSegs = fileSegs[len(ostBaseSegs):]
				} else if len(fileSegs) > 0 {
					subSegs = fileSegs[len(fileSegs)-1:]
				}
				if len(subSegs) > 1 && strings.EqualFold(paths.SafeName(subSegs[0]), "OST") {
					subSegs = subSegs[1:]
				}

				effectiveMeta := parseOSTFileMeta(subSegs, ostFolderMeta)
				if effectiveMeta.HasDate() && !effectiveMeta.HasSeason && effectiveMeta.InferredSeason == 0 {
					if inf, ok := inferredOSTYears[effectiveMeta.Year]; ok {
						effectiveMeta.InferredSeason = inf
					}
				}

				chosenDir, stripSub0, keepFile = routeOSTFilePlacement(
					placementRel,
					slots,
					targetMeta,
					isSeasonScoped,
					effectiveMeta,
					subSegs,
				)
				if only && keepFile {
					chosenDir = placementRel
				}
				return chosenDir, subSegs, stripSub0, keepFile
			}
			// The folder of a season isn't repeated in it, but only if it is one:
			// the songs of two would be put together.
			strips := make(map[string]map[string]bool)
			for _, of := range ostFiles {
				if dir, sub, strip, _ := place(of); strip {
					if strips[dir] == nil {
						strips[dir] = make(map[string]bool)
					}
					strips[dir][strings.ToLower(sub[0])] = true
				}
			}
			for _, of := range ostFiles {
				rk := strings.ToLower(strings.Trim(of.RemotePath, "/"))
				if _, dup := existingRemote[rk]; dup {
					continue
				}
				chosenDir, subSegs, stripSub0, keepFile := place(of)
				if !keepFile {
					continue
				}
				stripSub0 = stripSub0 && len(strips[chosenDir]) == 1
				rkScoped := strings.ToLower(chosenDir) + "|" + rk
				if _, dup := existingRemote[rkScoped]; dup {
					continue
				}

				primarySub := subSegs
				if stripSub0 && len(subSegs) > 1 {
					primarySub = subSegs[1:]
				}

				buildRel := func(subs []string, withLeaf bool) string {
					safeSub := make([]string, 0, len(subs)+3)
					if chosenDir != "" {
						safeSub = append(safeSub, chosenDir)
					}
					safeSub = append(safeSub, "OST")
					if withLeaf && ostLeaf != "" {
						safeSub = append(safeSub, ostLeaf)
					}
					for _, seg := range subs {
						if s := paths.SafeName(seg); s != "" {
							safeSub = append(safeSub, s)
						}
					}
					return strings.Join(safeSub, "/")
				}

				rel := buildRel(primarySub, false)
				if _, dup := existingRel[strings.ToLower(rel)]; dup {
					if stripSub0 && len(subSegs) > 1 {
						rel = buildRel(subSegs, false)
					}
					if _, dup2 := existingRel[strings.ToLower(rel)]; dup2 {
						// Disambiguate colliding track names across multiple matched OST folders.
						rel = buildRel(subSegs, true)
						if _, dupLeaf := existingRel[strings.ToLower(rel)]; dupLeaf {
							continue
						}
					}
				}
				existingRemote[rkScoped] = struct{}{}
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

// WarnOfOST is for PlanExtrasOptions.OnMissing, where the rest is of use without
// the songs that are missing.
func WarnOfOST(t *Tracker) func(error) {
	return func(err error) {
		if t != nil {
			t.Warn(i18n.F("Not all of the OST came: %s", err))
		}
	}
}

// foldersOn lists the folders of a shelf of the OSTs, one per anime.
func foldersOn(ctx context.Context, client *anitsu.Client, shelf catalog.Entry) (folders []catalog.Entry, err error) {
	at := strings.Trim(shelf.Folder(), "/")
	listing, err := client.List(ctx, at)
	if err != nil {
		return nil, err
	}
	for _, f := range listing.Files {
		if f.IsDirectory {
			folders = append(folders, catalog.Entry{Name: f.Name, Path: at, Title: f.Name})
		}
	}
	return folders, nil
}

// CloudFolders lists the folders of client's cloud for the indexes of the
// catalog. It is nil without a client.
func CloudFolders(client *anitsu.Client) catalog.CloudListFunc {
	if client == nil {
		return nil
	}
	return func(ctx context.Context, dir string) ([]catalog.CloudDirItem, error) {
		listing, err := client.List(ctx, dir)
		if err != nil {
			return nil, err
		}
		items := make([]catalog.CloudDirItem, len(listing.Files))
		for i, f := range listing.Files {
			items[i] = catalog.CloudDirItem{Name: f.Name, IsDirectory: f.IsDirectory, Stamp: f.Stamp()}
		}
		return items, nil
	}
}

// songsOf lists what is in src, and only looks into the folders it takes.
func songsOf(ctx context.Context, client *anitsu.Client, src catalog.OSTSource, onSeen func(int)) ([]anitsu.RemoteFile, error) {
	return client.ResolveKept(ctx, src.Folder(), func(f anitsu.FileInfo) bool {
		switch {
		case src.Takes == nil:
			return true
		case f.IsDirectory:
			return src.Takes(f.Name)
		}
		return src.Loose
	}, onSeen)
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
			catalogEntry:    matchedEntry,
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
	for _, v := range append([]string(nil), out...) {
		if base := catalog.StripSeasonMarkers(catalog.StripOSTSuffixes(v)); len(catalog.Normalize(base)) >= 4 {
			add(base)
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

// IsOST tells if a target is an OST of the cloud.
func IsOST(target string) bool {
	pt := paths.ParseTarget(target)
	return pt.Kind == paths.TargetAnitsu && isUnderOSTRootPath(pt.AnitsuPath)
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

func isUnderAnitsuOrWorldsubBucket(p string) bool {
	if paths.ExtractAnitsuBucket(p) != "" || paths.IsWorldsubTarget(p) {
		return true
	}
	segs := paths.SplitRemote(p)
	return len(segs) > 0 && paths.IsBucketFolderName(segs[0])
}

type ostSeasonSlot struct {
	RelDir string
	Meta   catalog.SeasonDateMeta
}

func resolvePlacementRel(placementFolder string) string {
	_, placementLeaf := splitParentLeaf(placementFolder)
	placementRel := cleanSlashRel(placementFolder)
	if strings.Contains(placementRel, "/") && isUnderAnitsuOrWorldsubBucket(placementFolder) {
		placementRel = paths.SafeName(placementLeaf)
	}
	if placementRel == "" && placementLeaf != "" {
		placementRel = paths.SafeName(placementLeaf)
	}
	return placementRel
}

func normalizedBaseAnimeKey(variants []string, fallback string) string {
	var raw string
	if len(variants) > 0 {
		raw = variants[0]
	} else {
		raw = path.Base(fallback)
	}
	clean := catalog.StripOSTSuffixes(catalog.ExtractCleanAnimeName(raw))
	if clean == "" {
		clean = catalog.ExtractCleanAnimeName(path.Base(fallback))
	}
	return catalog.Normalize(clean)
}

func assignChronologicalMetaRanks(metas []catalog.SeasonDateMeta, keys []string, counts map[string]int) {
	byKey := make(map[string][]int)
	for i, k := range keys {
		if k == "" || counts[k] < 2 {
			continue
		}
		if metas[i].HasDate() && !metas[i].IsSpecial && !metas[i].IsMultiSeason {
			byKey[k] = append(byKey[k], i)
		}
	}
	for _, idxs := range byKey {
		if len(idxs) < 2 {
			continue
		}
		sort.SliceStable(idxs, func(a, b int) bool {
			return metas[idxs[a]].DateKey() < metas[idxs[b]].DateKey()
		})
		// Ensure dates are distinct and any explicit season numbers match ascending order.
		seenDates := make(map[int]struct{}, len(idxs))
		ok := true
		for rank, idx := range idxs {
			dk := metas[idx].DateKey()
			if _, dup := seenDates[dk]; dup {
				ok = false
				break
			}
			seenDates[dk] = struct{}{}
			if metas[idx].HasSeason && metas[idx].Season != rank+1 {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		for rank, idx := range idxs {
			if !metas[idx].HasSeason {
				metas[idx].InferredSeason = rank + 1
			}
		}
	}
}

func discoverSeasonSlots(
	placementRel string,
	rawPlacement string,
	planItems []paths.PlannedItem,
	extraPaths []string,
) []ostSeasonSlot {
	if placementRel == "" {
		return nil
	}
	relLower := strings.ToLower(placementRel)
	rawClean := strings.ToLower(cleanSlashRel(rawPlacement))

	extractTail := func(candPath string, isDir bool) (dirSegs []string, fileSeg string, ok bool) {
		p := cleanSlashRel(candPath)
		if p == "" {
			return nil, "", false
		}
		pl := strings.ToLower(p)
		var tail string
		switch {
		case strings.HasPrefix(pl, relLower+"/"):
			tail = p[len(placementRel)+1:]
		case rawClean != "" && strings.HasPrefix(pl, rawClean+"/"):
			tail = p[len(rawClean)+1:]
		default:
			return nil, "", false
		}
		segs := strings.Split(tail, "/")
		if len(segs) == 0 {
			return nil, "", false
		}
		if isDir {
			return segs, "", true
		}
		if len(segs) == 1 {
			return nil, "", false
		}
		return segs[:len(segs)-1], segs[len(segs)-1], true
	}

	slotMap := make(map[string]ostSeasonSlot)
	consider := func(candPath string, isDir bool) {
		dirSegs, fileSeg, ok := extractTail(candPath, isDir)
		if !ok || len(dirSegs) == 0 {
			return
		}
		if isUnderOSTRootPath(strings.Join(dirSegs, "/")) {
			return
		}
		for i, seg := range dirSegs {
			sm := catalog.ParseSeasonDate(seg)
			if !sm.HasSeason && !sm.IsFinalSeason && !sm.HasDate() && sm.Part == 0 {
				continue
			}
			slotDir := placementRel + "/" + strings.Join(dirSegs[:i+1], "/")
			merged := sm
			for _, sub := range dirSegs[i+1:] {
				merged = merged.MergeFrom(catalog.ParseSeasonDate(sub))
			}
			if fileSeg != "" {
				fm := catalog.ParseSeasonDate(fileSeg)
				merged = merged.MergeFrom(catalog.SeasonDateMeta{
					Year:  fm.Year,
					Month: fm.Month,
					Day:   fm.Day,
					Part:  fm.Part,
				})
			}
			key := strings.ToLower(slotDir)
			if prev, exists := slotMap[key]; exists {
				prev.Meta = prev.Meta.MergeFrom(merged)
				slotMap[key] = prev
			} else {
				slotMap[key] = ostSeasonSlot{RelDir: slotDir, Meta: merged}
			}
			return
		}
	}

	for _, it := range planItems {
		if it.IsCover || it.RelPath == "" {
			continue
		}
		consider(it.RelPath, it.IsDir)
	}
	for _, ep := range extraPaths {
		trimmed := strings.TrimSpace(strings.ReplaceAll(ep, "\\", "/"))
		if trimmed == "" {
			continue
		}
		isDir := strings.HasSuffix(trimmed, "/")
		consider(strings.TrimSuffix(trimmed, "/"), isDir)
	}

	if len(slotMap) == 0 {
		return nil
	}
	out := make([]ostSeasonSlot, 0, len(slotMap))
	for _, s := range slotMap {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		return paths.NaturalCompare(out[i].RelDir, out[j].RelDir) < 0
	})
	return out
}

func enrichSeasonSlotsFromCatalog(slots []ostSeasonSlot, variants []string, entries []catalog.Entry) {
	if len(slots) == 0 || len(entries) == 0 || len(variants) == 0 {
		return
	}
	var baseTargets []string
	for _, v := range variants {
		clean := catalog.StripOSTSuffixes(catalog.ExtractCleanAnimeName(v))
		if nk := catalog.Normalize(clean); len(nk) >= 4 {
			baseTargets = append(baseTargets, nk)
		}
	}
	if len(baseTargets) == 0 {
		return
	}

	type catSeasonInfo struct {
		meta catalog.SeasonDateMeta
	}
	var related []catSeasonInfo
	earliestBaseYear := 0

	for _, e := range entries {
		if e.Year == nil || *e.Year <= 0 {
			continue
		}
		title := nonEmptyExtra(e.Title, e.Name)
		cleanTitle := catalog.StripOSTSuffixes(catalog.ExtractCleanAnimeName(title))
		tn := catalog.Normalize(cleanTitle)
		if tn == "" {
			continue
		}
		matchesBase := false
		for _, bt := range baseTargets {
			if tn == bt || strings.HasPrefix(tn, bt) || strings.HasPrefix(bt, tn) {
				matchesBase = true
				break
			}
		}
		if !matchesBase {
			continue
		}
		em := catalog.ParseSeasonDate(title)
		em.Year = int(*e.Year)
		related = append(related, catSeasonInfo{meta: em})
		if !em.HasSeason && !em.IsSpecial && !em.IsFinalSeason {
			if earliestBaseYear == 0 || em.Year < earliestBaseYear {
				earliestBaseYear = em.Year
			}
		}
	}
	if len(related) == 0 {
		return
	}

	for i := range slots {
		sm := &slots[i].Meta
		if sm.Year == 0 {
			for _, rel := range related {
				if sm.HasSeason && rel.meta.HasSeason && sm.Season == rel.meta.Season {
					sm.Year = rel.meta.Year
					break
				}
				if sm.IsFinalSeason && rel.meta.IsFinalSeason {
					sm.Year = rel.meta.Year
					break
				}
			}
			if sm.Year == 0 && sm.HasSeason && sm.Season == 1 && earliestBaseYear > 0 {
				sm.Year = earliestBaseYear
			}
		}
		if !sm.HasSeason && sm.Year > 0 {
			for _, rel := range related {
				if rel.meta.Year == sm.Year && rel.meta.HasSeason {
					sm.Season = rel.meta.Season
					sm.HasSeason = true
					break
				}
			}
		}
	}
}

func assignChronologicalSlotRanks(slots []ostSeasonSlot) {
	var datedIdx []int
	for i, s := range slots {
		if s.Meta.HasDate() && !s.Meta.IsSpecial && !s.Meta.IsMultiSeason {
			datedIdx = append(datedIdx, i)
		}
	}
	if len(datedIdx) < 2 {
		return
	}
	sort.SliceStable(datedIdx, func(a, b int) bool {
		return slots[datedIdx[a]].Meta.DateKey() < slots[datedIdx[b]].Meta.DateKey()
	})
	seenDates := make(map[int]struct{}, len(datedIdx))
	for rank, idx := range datedIdx {
		dk := slots[idx].Meta.DateKey()
		if _, dup := seenDates[dk]; dup {
			return
		}
		seenDates[dk] = struct{}{}
		if slots[idx].Meta.HasSeason && slots[idx].Meta.Season != rank+1 {
			return
		}
	}
	for rank, idx := range datedIdx {
		if !slots[idx].Meta.HasSeason {
			slots[idx].Meta.InferredSeason = rank + 1
		}
	}
}

func inferOSTFolderYearRanks(slots []ostSeasonSlot, folders []catalog.Entry) map[int]int {
	if len(slots) < 2 {
		return nil
	}
	orderedSlots := make([]ostSeasonSlot, 0, len(slots))
	for _, s := range slots {
		if !s.Meta.HasSeason || s.Meta.Year > 0 || s.Meta.IsSpecial || s.Meta.IsMultiSeason {
			return nil
		}
		orderedSlots = append(orderedSlots, s)
	}
	sort.Slice(orderedSlots, func(i, j int) bool {
		return orderedSlots[i].Meta.Season < orderedSlots[j].Meta.Season
	})

	yearSet := make(map[int]struct{})
	for _, f := range folders {
		om := parseOSTEntryMeta(f)
		if om.HasDate() && !om.HasSeason && !om.IsSpecial && !om.IsMultiSeason {
			yearSet[om.Year] = struct{}{}
		}
	}
	if len(yearSet) != len(orderedSlots) {
		return nil
	}
	years := make([]int, 0, len(yearSet))
	for y := range yearSet {
		years = append(years, y)
	}
	sort.Ints(years)

	out := make(map[int]int, len(years))
	for i, y := range years {
		out[y] = orderedSlots[i].Meta.Season
	}
	return out
}

func parseOSTEntryMeta(ostEntry catalog.Entry) catalog.SeasonDateMeta {
	meta := catalog.ParseSeasonDate(ostEntry.Name)
	for _, seg := range paths.SplitRemote(ostEntry.Path) {
		if isUnderOSTRootPath(seg) || paths.IsBucketFolderName(seg) {
			if len(seg) == 4 {
				// Numeric year bucket inside OSTs/ (e.g. OSTs/2020/Anime OST).
				meta = meta.MergeFrom(catalog.ParseSeasonDate(seg))
			}
			continue
		}
		meta = meta.MergeFrom(catalog.ParseSeasonDate(seg))
	}
	return meta
}

func parseOSTFileMeta(subSegs []string, ostFolderMeta catalog.SeasonDateMeta) catalog.SeasonDateMeta {
	if len(subSegs) == 0 {
		return ostFolderMeta
	}
	var dirSegs []string
	if len(subSegs) > 1 {
		dirSegs = subSegs[:len(subSegs)-1]
	}
	subMeta := catalog.ParseSeasonDateFromSegments(dirSegs...)
	fileMeta := catalog.ParseSeasonDate(subSegs[len(subSegs)-1])
	subMeta = subMeta.MergeFrom(fileMeta)
	return subMeta.MergeFrom(ostFolderMeta)
}

func shouldSkipOSTFolderEarly(slots []ostSeasonSlot, targetMeta, ostMeta catalog.SeasonDateMeta) bool {
	if ostMeta.IsMultiSeason {
		return false
	}
	if !ostMeta.HasSeason && !ostMeta.IsFinalSeason && !ostMeta.HasDate() {
		return false
	}
	if len(slots) == 0 {
		return catalog.ScoreSeasonDateMatch(targetMeta, ostMeta) < 0
	}
	allConflicted := true
	for _, s := range slots {
		sc := catalog.ScoreSeasonDateMatch(s.Meta, ostMeta)
		if sc >= 0 {
			allConflicted = false
			break
		}
	}
	if allConflicted {
		return true
	}
	return false
}

// isOnlySeason reports whether the cloud has no other season of the anime than
// the one in s: then its OST is that of the anime, even if the folder says S01.
func isOnlySeason(ctx context.Context, client *anitsu.Client, anime *catalog.Entry, s ostSeasonSlot) bool {
	if anime == nil {
		return false
	}
	there, err := client.List(ctx, anime.Folder())
	if err != nil {
		return false
	}
	found := false
	for _, f := range there.Files {
		if !f.IsDirectory {
			continue
		}
		if strings.EqualFold(paths.SafeName(f.Name), path.Base(s.RelDir)) {
			found = true
		} else if catalog.ScoreSeasonDateMatch(s.Meta, catalog.ParseSeasonDate(f.Name)) < 0 {
			return false
		}
	}
	return found
}

func routeOSTFilePlacement(
	basePlacementRel string,
	slots []ostSeasonSlot,
	targetMeta catalog.SeasonDateMeta,
	isSeasonScoped bool,
	ostMeta catalog.SeasonDateMeta,
	subSegs []string,
) (chosenDir string, stripSub0 bool, keep bool) {
	if len(slots) == 0 {
		if isSeasonScoped && catalog.ScoreSeasonDateMatch(targetMeta, ostMeta) < 0 {
			return "", false, false
		}
		return basePlacementRel, false, true
	}

	bestIdx := -1
	bestScore := 0
	tiedBest := false
	allConflicted := true

	for i, s := range slots {
		sc := catalog.ScoreSeasonDateMatch(s.Meta, ostMeta)
		if sc >= 0 {
			allConflicted = false
		}
		if sc > bestScore {
			bestScore = sc
			bestIdx = i
			tiedBest = false
		} else if sc > 0 && sc == bestScore {
			tiedBest = true
		}
	}

	if bestScore > 0 && !tiedBest && bestIdx >= 0 {
		chosenSlot := slots[bestIdx]
		strip := false
		if len(subSegs) > 1 {
			m0 := catalog.ParseSeasonDate(subSegs[0])
			// An album has a date too, which makes it no folder of a season.
			album := reDatedAlbum.MatchString(subSegs[0]) || reMusic.MatchString(subSegs[0]) && !m0.HasSeason && !m0.IsFinalSeason
			if !album && (m0.HasSeason || m0.HasDate() || m0.IsFinalSeason) && catalog.ScoreSeasonDateMatch(chosenSlot.Meta, m0) > 0 {
				strip = true
			}
		}
		return chosenSlot.RelDir, strip, true
	}

	if allConflicted && isSeasonScoped {
		return "", false, false
	}
	return basePlacementRel, false, true
}

func collectExtraTargetItemPaths(targets []string) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(p string) {
		p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
		if p == "" {
			return
		}
		k := strings.ToLower(p)
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		out = append(out, p)
	}

	for _, raw := range targets {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		pt := paths.ParseTarget(trimmed)
		switch pt.Kind {
		case paths.TargetLocal:
			info, err := os.Stat(pt.LocalPath)
			if err != nil || !info.IsDir() {
				continue
			}
			roots, _ := ResolveExtraTargetsAndHints([]string{raw})
			if len(roots) == 0 {
				continue
			}
			rootName := roots[0]
			cleanLocal := filepath.Clean(pt.LocalPath)
			_ = filepath.WalkDir(cleanLocal, func(p string, d fs.DirEntry, werr error) error {
				if werr != nil || p == cleanLocal {
					return nil
				}
				rel, rerr := filepath.Rel(cleanLocal, p)
				if rerr != nil {
					return nil
				}
				slashRel := filepath.ToSlash(rel)
				depth := strings.Count(slashRel, "/") + 1
				if d.IsDir() {
					add(rootName + "/" + slashRel + "/")
					if depth >= 3 {
						return filepath.SkipDir
					}
					return nil
				}
				add(rootName + "/" + slashRel)
				return nil
			})
		case paths.TargetRemotePartial:
			inner := cleanSlashRel(pt.InnerPath)
			if inner == "" {
				continue
			}
			roots, _ := ResolveExtraTargetsAndHints([]string{raw})
			if len(roots) == 0 {
				continue
			}
			rootName := roots[0]
			if strings.EqualFold(inner, rootName) || strings.HasPrefix(strings.ToLower(inner), strings.ToLower(rootName)+"/") {
				add(inner + "/")
			} else {
				add(rootName + "/" + inner + "/")
			}
		default:
			if strings.Contains(pt.AnitsuPath, ":") &&
				!strings.HasPrefix(strings.ToLower(pt.AnitsuPath), "http") &&
				!paths.IsWorldsubTarget(pt.AnitsuPath) {
				segs := paths.SplitRemote(pt.AnitsuPath)
				if len(segs) >= 2 {
					roots, _ := ResolveExtraTargetsAndHints([]string{raw})
					if len(roots) > 0 && !strings.EqualFold(segs[len(segs)-1], roots[0]) {
						add(roots[0] + "/" + segs[len(segs)-1] + "/")
					}
					add(strings.Join(segs[maxIntLocal(0, len(segs)-2):], "/") + "/")
				}
			}
		}
	}
	return out
}

func maxIntLocal(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func isMediaOrArchiveName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if strings.HasSuffix(low, ".tar.enc") {
		return true
	}
	switch strings.ToLower(path.Ext(low)) {
	case ".mkv", ".mp4", ".avi", ".mov", ".webm", ".m4v", ".ts", ".m2ts",
		".flac", ".mp3", ".opus", ".aac", ".m4a", ".wav",
		".enc", ".tar", ".srt", ".ass", ".ssa", ".torrent":
		return true
	}
	return false
}
