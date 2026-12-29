package archive

import (
	"cmp"
	"context"
	"path"
	"slices"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/once"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// UploadPreview is what an upload would find on the remotes, and what it would
// send, told before it starts. Covers aren't counted: they are small, there to
// go with something else, and would have to be looked for.
type UploadPreview struct {
	Name  string        // of the container
	Place string        // where it is, or goes to if it isn't there yet
	There *RemoteEntry  // what is there of it, with its parts, or nil
	All   UploadSending // everything that was chosen

	// Of There, if it could be read:
	Lacks   UploadSending // what would be added to it
	Changed int           // how many files of Lacks it has in another size
	Present int           // files it has already
	Lost    int           // files only it has, which a replacement would drop
	Unread  error         // why it couldn't: adding to it goes wrong, too

	// Homes has the containers that it could go to instead, if There is nil.
	Homes []Home
	Of    []string // the targets that were chosen
}

// UploadSending is what an upload sends.
type UploadSending struct {
	Files   int
	Folders int // that are empty
	Bytes   int64

	Target string // the rclone path it goes to

	load     transfer.Load
	replaces int64
}

func (p *UploadPreview) sending(items []paths.PlannedItem, ifExists IfExists, plan paths.Plan, opts transfer.StreamOptions) UploadSending {
	s := UploadSending{load: transfer.LoadOf(items, opts.Reencode)}
	for _, it := range items {
		if it.IsDir {
			s.Folders++
			continue
		}
		s.Files++
		s.Bytes += max(0, it.Size)
	}
	s.Target, s.replaces = UploadTarget(plan, p.There, ifExists, opts)
	return s
}

// Sends is what the upload sends with that answer to what to do with a
// container that is there.
func (p *UploadPreview) Sends(ifExists IfExists) UploadSending {
	switch {
	case p.There == nil, ifExists == IfExistsReplace:
		return p.All
	case ifExists == IfExistsSkip, p.Unread != nil:
		return UploadSending{}
	}
	return p.Lacks
}

// PreviewUpload tells what StreamMixed would do with the same arguments, except
// for opts.IfExists: what each answer to it does is in what it returns. It
// changes nothing and fetches nothing but lists. With a once.Memory in ctx,
// what was asked before isn't asked again.
func PreviewUpload(ctx context.Context, client *anitsu.Client, rawTargets []string, opts MixedStreamOptions) (*UploadPreview, error) {
	opts.Tracker = transfer.NewTracker("", nil) // nobody looks at it
	plan, err := planMixed(ctx, client, rawTargets, &opts, mixedSources{
		containers: func(groups []archiveSelectGroup, password string) ([]paths.PlannedItem, error) {
			return listContainerItems(ctx, groups, password, opts)
		},
		torrents: func(groups []nyaa.GroupedTarget, build nyaa.BuildOptions) (paths.Plan, error) {
			return nyaa.ListStream(ctx, groups, build)
		},
		noCovers: true,
	})
	if err != nil {
		return nil, err
	}
	p := &UploadPreview{Of: rawTargets}
	p.Name, p.Place = transfer.ResolveRemoteTarget(opts.StreamOptions, plan)
	if p.There, err = FindExisting(ctx, plan, opts.StreamOptions); err != nil {
		return nil, err
	}
	p.All = p.sending(plan.Items, IfExistsReplace, plan, opts.StreamOptions)
	if p.There == nil {
		p.Homes = FindHomes(ctx, plan, opts.StreamOptions, opts.Homes, nil, ContainersIn(rawTargets))
		return p, ctx.Err()
	}
	p.Name, p.Place = p.There.Name, p.There.Place()
	c, err := Compare(ctx, plan, *p.There, opts.StreamOptions)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		p.Unread = err
		return p, nil
	}
	p.Lacks = p.sending(c.Missing, IfExistsAdd, plan, opts.StreamOptions)
	p.Changed, p.Present = c.Changed, c.Present
	for _, f := range c.Lost {
		if !opts.IncludeCovers || !transfer.IsCoverName(path.Base(f)) { // another comes with the upload
			p.Lost++
		}
	}
	return p, nil
}

// listContainerItems lists what groups choose of containers.
func listContainerItems(ctx context.Context, groups []archiveSelectGroup, password string, opts MixedStreamOptions) ([]paths.PlannedItem, error) {
	var items []paths.PlannedItem
	for _, grp := range groups {
		idx := opts.IndexCache[grp.Archive]
		if idx == nil {
			var err error
			idx, err = once.Do(ctx, "peek "+grp.Archive+" "+password, nil, func() (*ArchiveIndex, error) {
				return Peek(ctx, grp.Archive, PeekOptions{Password: password, RcloneBin: opts.RcloneBin, RcloneFlags: opts.RcloneFlags})
			})
			if err != nil {
				return nil, err
			}
		}
		chosen, err := grp.items(idx)
		if err != nil {
			return nil, err
		}
		for _, it := range chosen {
			// What is re-encoded is brought here first, without its empty folders.
			if !it.IsDir || !opts.Reencode.Enabled || opts.Reencode.HTTPInput {
				items = append(items, it.PlannedItem)
			}
		}
	}
	return items, nil
}

// NoRoomFor tells why what the uploads of previews send doesn't fit on their
// remotes, in the words with which they would be refused, or "" if it does or
// nobody knows.
func NoRoomFor(ctx context.Context, previews []*UploadPreview, ifExists IfExists, opts transfer.StreamOptions) string {
	var together []UploadSending // of the uploads to one remote each
	for _, p := range previews {
		s := p.Sends(ifExists)
		if s.Files == 0 && s.Folders == 0 {
			continue
		}
		to := func(s UploadSending) string { dir, _ := SplitRemoteParent(s.Target); return askable(dir) }
		i := slices.IndexFunc(together, func(o UploadSending) bool { return to(o) == to(s) })
		if i < 0 {
			together = append(together, s)
			continue
		}
		o := &together[i]
		o.load.AsIs += s.load.AsIs
		o.load.More = o.load.More || s.load.More
		o.replaces += s.replaces
	}
	temp := ""
	if opts.Reencode.Enabled {
		temp = opts.Reencode.TempRemote
	}
	why := ""
	for _, s := range together {
		why = cmp.Or(why, FitsRemotes(ctx, s.Target, s.replaces, temp, opts)(s.load))
	}
	return why
}
