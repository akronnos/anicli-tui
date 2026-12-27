package transfer

import (
	"cmp"
	"context"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/seasons"
)

// animeAt is an anime and the folder that it goes to.
type animeAt struct {
	dir   string
	entry catalog.Entry
}

// animeOf finds the anime that files of the clouds are of.
func animeOf(entries []catalog.Entry, files []string) []animeAt {
	matched := catalog.MatchFolders(entries, files)
	maps.Copy(matched, catalog.MatchCovers(entries, files)) // of two with one folder, the one with a cover
	at := make([]animeAt, 0, len(matched))
	for _, dir := range slices.Sorted(maps.Keys(matched)) {
		at = append(at, animeAt{dir, matched[dir]})
	}
	return at
}

// artwork is a cover and the folder that it is for.
type artwork struct {
	dir, title string
	entry      catalog.Entry // whose cover it is
	url        string        // instead, when a season has its own
}

func (a artwork) fetch(ctx context.Context) (data []byte, err error) {
	if a.url != "" {
		data, _, err = catalog.FetchCoverURL(ctx, a.url, false)
	} else {
		data, _, err = catalog.FetchCoverBytes(ctx, a.entry)
	}
	return data, err
}

func (a artwork) path() string {
	return paths.JoinRemote(a.dir, paths.SafeName(catalog.CoverFilename(cmp.Or(a.url, a.entry.Image))))
}

// seasonDir is the folder of a season other than the one that the catalog has.
type seasonDir struct {
	dir   string
	of    seasons.Of
	anime int
}

// seasonDirs finds the folders of seasons that files are in, inside those of
// the anime of at. A folder of files ends in a slash. own are the folders of
// each anime's own season, the one that the catalog has.
func seasonDirs(at []animeAt, files []string) (dirs []seasonDir, own [][]string) {
	own = make([][]string, len(at))
	byDir := make(map[string]int, len(at))
	for i, a := range at {
		byDir[strings.ToLower(a.dir)] = i
		if name := path.Base(a.dir); seasons.Named([]string{name}) != "" { // "Overlord II", by itself
			dirs = append(dirs, seasonDir{a.dir, seasons.Of{Anime: a.entry, Folder: name}, i})
		}
	}
	seen := make(map[string]bool)
	for _, f := range files {
		segs := paths.SplitRemote(f)
		if !strings.HasSuffix(f, "/") {
			segs = segs[:max(0, len(segs)-1)]
		}
		upTo := func(n int) string { return strings.Join(segs[:n], "/") }
		if seen[upTo(len(segs))] {
			continue
		}
		seen[upTo(len(segs))] = true
		root, anime := len(segs), 0
		for ; root > 0; root-- {
			if i, ok := byDir[strings.ToLower(upTo(root))]; ok {
				anime = i
				break
			}
		}
		if root == 0 {
			continue
		}
		first := ""
		for i := root; i < len(segs); i++ {
			dir, e := upTo(i+1), at[anime].entry
			if seasons.Asks(e, segs[i]) {
				if !slices.ContainsFunc(dirs, func(d seasonDir) bool { return d.dir == dir }) {
					dirs = append(dirs, seasonDir{dir, seasons.Of{Anime: e, Folder: segs[i]}, anime})
				}
				first = ""
				break // what is in it is of that season
			}
			if seasons.IsAnime(e, segs[i]) && !seasons.IsRelease(segs[i]) {
				first = dir
			}
		}
		if first != "" && !slices.Contains(own[anime], first) {
			own[anime] = append(own[anime], first)
		}
	}
	return dirs, own
}

// artworkFor tells which cover goes where: that of each anime in its folder,
// and in the folders of its seasons that files are in their own. The catalog
// has one for the whole anime, which is that of its first season; AniList has
// the others. A season that it doesn't know, or doesn't answer about, goes
// without one: another's would mislead.
func artworkFor(ctx context.Context, at []animeAt, files []string) []artwork {
	dirs, own := seasonDirs(at, files)
	ask := make([]seasons.Of, len(dirs))
	for i, d := range dirs {
		ask[i] = d.of
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	found, _ := seasons.LookupAll(ctx, ask, false) // what is known comes along with an error

	var ofSeasons []artwork
	covered, several := make([]bool, len(at)), make([]bool, len(at))
	for i, d := range dirs {
		if found[i].Image == "" {
			continue
		}
		ofSeasons = append(ofSeasons, artwork{dir: d.dir, title: found[i].Title, url: found[i].Image})
		if d.dir == at[d.anime].dir {
			covered[d.anime] = true
		} else {
			several[d.anime] = true
		}
	}
	var out []artwork
	for i, a := range at {
		if strings.TrimSpace(a.entry.Image) == "" {
			continue
		}
		var into []string
		if !covered[i] {
			into = []string{a.dir}
		}
		if several[i] { // the first season is one of them
			into = append(into, own[i]...)
		}
		for _, dir := range into {
			out = append(out, artwork{dir: dir, title: cmp.Or(a.entry.Title, a.entry.Name), entry: a.entry})
		}
	}
	return append(out, ofSeasons...)
}

// IsCoverName tells if a file of that name is taken for the cover of its folder.
func IsCoverName(name string) bool {
	ext := path.Ext(name)
	return strings.EqualFold(strings.TrimSuffix(name, ext), "cover") &&
		slices.Contains([]string{".jpg", ".jpeg", ".png", ".webp"}, strings.ToLower(ext))
}

// HasCover tells if a folder of this device has a cover, which may be the
// user's own.
func HasCover(dir string) bool {
	entries, _ := os.ReadDir(dir)
	return slices.ContainsFunc(entries, func(e os.DirEntry) bool { return IsCoverName(e.Name()) })
}

// uncovered leaves out of arts those for a folder that has a cover already,
// among files.
func uncovered(arts []artwork, files []string) []artwork {
	has := make(map[string]bool)
	for _, f := range files {
		if dir, name := path.Split(f); IsCoverName(name) {
			has[strings.ToLower(strings.Trim(dir, "/"))] = true
		}
	}
	return slices.DeleteFunc(arts, func(a artwork) bool { return has[strings.ToLower(a.dir)] })
}

// fetchArtwork downloads arts as items of a plan. Those that fail are left out.
func fetchArtwork(ctx context.Context, arts []artwork) []paths.PlannedItem {
	got := make([][]byte, len(arts))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, art := range arts {
		wg.Go(func() {
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			if data, err := art.fetch(ctx); err == nil {
				got[i] = data
			}
		})
	}
	wg.Wait()
	var out []paths.PlannedItem
	for i, art := range arts {
		if len(got[i]) > 0 {
			out = append(out, paths.PlannedItem{RemotePath: art.path(), RelPath: art.path(), Size: int64(len(got[i])), IsCover: true, CoverData: got[i]})
		}
	}
	return out
}

// attachCovers adds the covers of each anime of at, and of its seasons, to
// plan. ItemPaths of opts are files that will be there too.
func attachCovers(ctx context.Context, plan paths.Plan, at []animeAt, opts PlanExtrasOptions) paths.Plan {
	files := slices.Clone(opts.ItemPaths)
	for _, it := range plan.Items {
		if it.IsDir {
			files = append(files, it.RelPath+"/")
		} else {
			files = append(files, it.RelPath)
		}
	}
	arts := uncovered(artworkFor(ctx, at, files), files)
	if opts.OnStatus != nil && len(arts) == 1 {
		opts.OnStatus(i18n.F("Downloading the cover of %s...", arts[0].dir))
	} else if opts.OnStatus != nil && len(arts) > 1 {
		opts.OnStatus(i18n.F("Downloading %d cover(s)...", len(arts)))
	}
	plan.Items = append(plan.Items, fetchArtwork(ctx, arts)...)
	return plan
}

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

	// Of an anime that has another inside, whose files these all are, only
	// that one's folder is there.
	arts := slices.DeleteFunc(artworkFor(ctx, animeOf(entries, remotePaths), remotePaths), func(a artwork) bool {
		return isStrictAncestor(a.dir, basePlan.CommonDirPath)
	})
	arts = uncovered(arts, remotePaths)
	if onStatus != nil && len(arts) > 0 {
		onStatus(i18n.F("Downloading %d cover(s)...", len(arts)))
	}
	covers := fetchArtwork(ctx, arts)
	if len(covers) == 0 {
		return basePlan
	}
	return paths.BuildPlanWithFolders(append(items, covers...), knownFolders)
}

// CoversSaved says how DownloadCoversOnly ended.
func CoversSaved(n int, destDir string) string {
	if n == 0 {
		return i18n.T("Nothing to save: the albums have covers already")
	}
	return i18n.F("%d cover(s) saved in %s", n, destDir)
}

// DownloadCoversOnly fetches cover images standalone for the given remote paths
// (anime folders, files, or catalog paths) and writes them under destDir preserving
// the LCA folder structure. The OSTs among them, and those that are on this
// device already, get theirs next to the songs; client lists the cloud's. It
// saves none, without an error, when all of these have one.
func DownloadCoversOnly(
	ctx context.Context,
	client *anitsu.Client,
	remoteTargets []string,
	entries []catalog.Entry,
	destDir string,
	onProgress func(done, total int, name string),
) (int, error) {
	anitsuTargets, _, _ := paths.PartitionTargets(remoteTargets)
	at := animeOf(entries, anitsuTargets)
	var (
		items          []paths.PlannedItem
		folders        []string
		coveredFolders = make(map[string]struct{}, len(at))
	)
	for _, a := range at {
		if strings.TrimSpace(a.entry.Image) != "" {
			coveredFolders[strings.ToLower(strings.Trim(a.dir, "/"))] = struct{}{}
		}
		folders = append(folders, a.dir)
	}
	files := slices.Clone(anitsuTargets)
	for i, f := range files {
		if !isMediaOrArchiveName(path.Base(f)) {
			files[i] = strings.TrimSuffix(f, "/") + "/" // a folder
		}
	}
	list := artworkFor(ctx, at, files)
	ofCloud := len(list) // the folders of the rest are where they go
	places := make([]animeAt, 0, len(at))
	for _, a := range at {
		places = append(places, animeAt{resolvePlacementRel(a.dir), a.entry})
	}
	for _, art := range list {
		items = append(items, paths.PlannedItem{RemotePath: art.path(), IsCover: true})
	}

	// Fallback title/hint matching for remote .tar.enc, plain rclone dirs,
	// local folders, Nyaa sources, or renamed Anitsu paths not matching by exact path.
	var fallbackTargets []string
	book := songBook{entries: entries}
	for _, raw := range remoteTargets {
		pt := paths.ParseTarget(raw)
		if pt.Kind == paths.TargetDir || pt.Kind == paths.TargetLocal && book.ofOST(pt.LocalPath) {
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
		var extra []animeAt
		for _, root := range roots {
			hints := append([]string{root, path.Base(root)}, hintsByRoot[root]...)
			e, ok := catalog.MatchByHints(hints, entries)
			if ost, _, _ := strings.Cut(root, "/"); slices.ContainsFunc(hints, isUnderOSTRootPath) {
				root = ost // its albums get their own
			}
			places = append(places, animeAt{root, e})
			if !ok || strings.TrimSpace(e.Image) == "" {
				continue
			}
			rk := strings.ToLower(root)
			if _, dup := seenExtra[rk]; dup {
				continue
			}
			seenExtra[rk] = struct{}{}
			extra = append(extra, animeAt{root, e})
		}
		list = append(list, artworkFor(ctx, extra, nil)...)
	}

	plan := paths.BuildPlanWithFolders(items, folders)
	relByRemote := make(map[string]string, len(plan.Items))
	for _, it := range plan.Items {
		relByRemote[it.RemotePath] = it.RelPath
	}

	var (
		saved  int
		failed error // why one wasn't
		mu     sync.Mutex
		wg     sync.WaitGroup
		sem    = make(chan struct{}, 6)
		done   int
	)
	total := len(list)
	for i, art := range list {
		wg.Go(func() {
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			rel := art.path()
			if i < ofCloud {
				rel = relByRemote[rel]
			}
			data, err := art.fetch(ctx)
			if err == nil {
				dest := paths.LocalPath(destDir, rel)
				if err = os.MkdirAll(filepath.Dir(dest), 0o755); err == nil {
					err = os.WriteFile(dest, data, 0o644)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if done++; err == nil {
				saved++
			} else {
				rel, failed = art.title, err
			}
			if onProgress != nil {
				onProgress(done, total, rel)
			}
		})
	}
	wg.Wait()

	n, covered, err := saveOSTCovers(ctx, remoteTargets, places, destDir, PlanExtrasOptions{
		Client: client, Catalog: entries, IncludeCovers: true, onlyCovers: true,
		OnStatus: func(s string) {
			if onProgress != nil {
				onProgress(done, total, s)
			}
		},
	})
	if n > 0 && onProgress != nil {
		onProgress(done+n, total+n, "OST")
	}
	saved += n
	switch {
	case ctx.Err() != nil:
		return saved, ctx.Err()
	case saved > 0:
		return saved, nil
	case err != nil:
		return 0, err
	case failed != nil:
		return 0, i18n.Errorf("no cover saved: %w", failed)
	case !covered:
		return 0, i18n.Error("no cover found for the given paths")
	}
	return 0, nil
}

func isStrictAncestor(ancestor, descendant string) bool {
	a := strings.Trim(ancestor, "/")
	d := strings.Trim(descendant, "/")
	if a == "" || d == "" || len(a) >= len(d) {
		return false
	}
	return strings.HasPrefix(strings.ToLower(d), strings.ToLower(a)+"/")
}
