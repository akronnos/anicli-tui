package nyaa

import (
	"bytes"
	"context"
	"strings"

	"github.com/anacrolix/torrent/metainfo"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
)

// ListStream is the plan that PrepareStream would make, only to tell what is in
// it: nothing of it can be read, no swarm is joined for it, and nothing is
// fetched but the .torrent. A magnet link that nobody opened before has none:
// only for that one, peers are asked for the list of files.
func ListStream(ctx context.Context, groups []GroupedTarget, opts BuildOptions) (paths.Plan, error) {
	type torrentOf struct {
		group GroupedTarget
		meta  TorrentMeta
		info  metainfo.Info
	}
	var found []torrentOf
	at := make(map[string]int)
	for _, grp := range groups {
		meta, err := FetchTorrentMeta(ctx, grp.Source, MetaOptions{BaseURL: opts.BaseURL, HTTPClient: opts.HTTPClient})
		if err != nil {
			return paths.Plan{}, err
		}
		if len(SelectMetaFiles(meta, grp.SelectPaths)) == 0 {
			return paths.Plan{}, i18n.Errorf("no matching file found in %q", meta.Title)
		}
		if i, dup := at[meta.InfoHash]; dup { // as in openTorrentsForGroups
			found[i].group = mergeGroupSelections(found[i].group, grp)
			continue
		}
		mi, err := metainfo.Load(bytes.NewReader(meta.TorrentData))
		if err != nil {
			return paths.Plan{}, i18n.Errorf("read the file list of %q: %w", meta.Title, err)
		}
		info, err := mi.UnmarshalInfo()
		if err != nil {
			return paths.Plan{}, i18n.Errorf("read the file list of %q: %w", meta.Title, err)
		}
		at[meta.InfoHash] = len(found)
		found = append(found, torrentOf{grp, meta, info})
	}

	var (
		items      []paths.PlannedItem
		selections []loadedTorrentSelection
		animeRoots = make(map[string]*catalog.Entry)
	)
	hashes := make([]string, len(found))
	for i, t := range found {
		hashes[i] = strings.ToLower(t.meta.InfoHash)
	}
	opts.taken = true // or it would tell of other folders than PrepareStream makes
	deband := opts.toDeband(ctx, hashes)
	for i, t := range found {
		sel := selectionOf(t.group, t.meta, len(found) == 1, opts)
		sel.layout, sel.deband = newTorrentLayout(&t.info), deband[hashes[i]]
		files := filesOf(&t.info)
		for _, fe := range sel.selectedEntries {
			if fe.Index < 0 || fe.Index >= len(files) {
				continue
			}
			it := sel.item(files[fe.Index], fe)
			items = append(items, it)
			if _, there := animeRoots[sel.animeRoot]; !it.PreserveRelPath && !there {
				animeRoots[sel.animeRoot] = sel.matchedCat
			}
		}
		selections = append(selections, sel)
	}
	plan := paths.Plan{CommonDirName: commonAnimeRootNameForItems(selections, items), Items: items}
	paths.SortPlanned(plan.Items)
	plan = attachExtrasForSelections(ctx, plan, animeRoots, opts)
	return plan, ctx.Err()
}
