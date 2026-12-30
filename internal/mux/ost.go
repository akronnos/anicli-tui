package mux

import (
	"cmp"
	"context"
	"path"
	"slices"
	"strings"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// ost is what Anitsu has of the soundtrack of what is merged. It goes along
// with the episodes, wherever those come from.
type ost struct {
	looked map[string]bool     // folders of episodes that it was looked for for
	songs  []paths.PlannedItem // where they go, as a download would put them
	err    error               // why there may be more: they are looked for again
	format string              // Options.OSTFormat, when they were
	twice  int64               // the size of the songs that are left out for it

	dir  string          // where it was seen which of them are there
	here map[string]bool // by their path
}

// SetOST says whether the OST goes along, and in what format, for a plan that is
// used again.
func (p *Plan) SetOST(on bool, format string) { p.opts.IncludeOST, p.opts.OSTFormat = on, format }

// canFindOST reports whether somebody is signed in: only Anitsu has them.
func (p *Plan) canFindOST() bool {
	c := p.opts.Resolve.Client
	return c != nil && !c.IsPublicOnly()
}

// FindOST looks for the OST, if it is to go along. Once found it is only
// looked for again when the episodes are to go to other folders, as another
// choice of tracks may name those of the seasons differently.
func (p *Plan) FindOST(ctx context.Context, onStatus func(string)) {
	if !p.opts.IncludeOST || !p.canFindOST() {
		return
	}
	looked := make(map[string]bool)
	for _, j := range p.Jobs {
		looked[path.Dir(j.Rel)] = true
	}
	known := p.ost.format == p.opts.OSTFormat
	for dir := range looked {
		known = known && p.ost.looked[dir]
	}
	if known {
		return
	}
	var episodes []string
	for _, j := range p.Jobs {
		episodes = append(episodes, j.Rel)
	}
	var missing error
	var twice int64
	plan := transfer.AttachExtrasForRoots(ctx, paths.Plan{}, p.roots(), nil, transfer.PlanExtrasOptions{
		ItemPaths:  episodes,
		Client:     p.opts.Resolve.Client,
		Catalog:    p.opts.Catalog,
		IncludeOST: true,
		OSTFormat:  p.opts.OSTFormat,
		OnLeftOut:  func(size int64) { twice += size },
		OnStatus:   onStatus,
		OnMissing:  func(err error) { missing = err },
	})
	if ctx.Err() != nil {
		return
	}
	if missing != nil {
		looked = nil
	}
	p.ost = ost{looked: looked, songs: plan.Items, err: missing, format: p.opts.OSTFormat, twice: twice}
}

// missingOST is why some of the OST may be missing, if it is to go along.
func (p *Plan) missingOST() error {
	if !p.opts.IncludeOST {
		return nil
	}
	return p.ost.err
}

// songsOf are those that go with jobs. A season's go to its folder, and only
// with one of its episodes.
func (p *Plan) songsOf(jobs []*Job) []paths.PlannedItem {
	if !p.opts.IncludeOST {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(p.ost.songs), func(it paths.PlannedItem) bool {
		over, _, _ := strings.Cut(strings.ToLower(it.RelPath), "/ost/")
		return !slices.ContainsFunc(jobs, func(j *Job) bool {
			return slices.ContainsFunc(j.names(), func(rel string) bool { return strings.HasPrefix(strings.ToLower(rel), over+"/") })
		})
	})
}

// SongsToSend are those that go with p.Jobs to a container, without what
// uploaded, which is there already, has of them.
func (p *Plan) SongsToSend(uploaded *archive.ArchiveIndex) []paths.PlannedItem {
	songs := p.songsOf(p.Jobs)
	if uploaded == nil || len(songs) == 0 {
		return songs
	}
	return uploaded.Lacks(songs)
}

// SongsToSave are those that go with p.Jobs to a folder, without the ones that
// were there when it was first asked about.
func (p *Plan) SongsToSave(dir string) []paths.PlannedItem {
	o := &p.ost
	if o.here == nil || o.dir != dir {
		o.dir, o.here = dir, make(map[string]bool)
		for _, it := range o.songs {
			o.here[it.RelPath] = songThere(dir, it)
		}
	}
	return slices.DeleteFunc(p.songsOf(p.Jobs), func(it paths.PlannedItem) bool { return o.here[it.RelPath] })
}

func songThere(dir string, it paths.PlannedItem) bool {
	return transfer.LocalCopyExists(paths.LocalPath(dir, it.RelPath), it.Size, transfer.ReencodeOptions{})
}

// AboutOST says what goes along of the OST, when left is what is still to go,
// or why nothing does. It is "" if it wasn't asked for.
func (p *Plan) AboutOST(left []paths.PlannedItem) string {
	switch all := p.songsOf(p.Jobs); {
	case !p.opts.IncludeOST:
		return ""
	case !p.canFindOST():
		return i18n.T("The OST doesn't go along: it needs a login to Anitsu")
	case p.ost.err != nil && len(all) == 0:
		return i18n.F("The cloud didn't say whether it has the OST (%s). It is asked again when the merge starts", p.ost.err)
	case p.ost.err != nil:
		return i18n.F("OST: %s, but the cloud didn't list all of it (%s). It is asked again when the merge starts", i18n.N(len(all), "file", "files"), p.ost.err)
	case len(all) == 0:
		return i18n.T("No OST was found on Anitsu")
	case len(left) == 0:
		return i18n.F("OST: %s there already", i18n.N(len(all), "file", "files"))
	case p.ost.twice > 0 && p.ost.format == config.OSTFLAC:
		return i18n.F("OST: %s, %s, without %s of the same songs in MP3", i18n.N(len(left), "file", "files"), transfer.FormatBytes(bytesOf(left)), transfer.FormatBytes(p.ost.twice))
	case p.ost.twice > 0:
		return i18n.F("OST: %s, %s, without %s of the same songs in other versions", i18n.N(len(left), "file", "files"), transfer.FormatBytes(bytesOf(left)), transfer.FormatBytes(p.ost.twice))
	}
	return i18n.F("OST: %s, %s", i18n.N(len(left), "file", "files"), transfer.FormatBytes(bytesOf(left)))
}

func bytesOf(items []paths.PlannedItem) (n int64) {
	for _, it := range items {
		n += it.Size
	}
	return n
}

// saveOST downloads the songs that go with jobs, which are in dir. Without
// some of them the episodes are still of use: that is only told.
func (p *Plan) saveOST(ctx context.Context, dir string, jobs []*Job, tracker *transfer.Tracker) (saved int, err error) {
	defer func() { err = cmp.Or(err, p.missingOST()) }()
	songs := p.songsOf(jobs)
	for _, it := range p.songsOf(p.Jobs) {
		if !slices.ContainsFunc(songs, func(s paths.PlannedItem) bool { return s.RelPath == it.RelPath }) {
			tracker.UpdateFile(it.RelPath, 0, it.Size, "skipped", "")
		}
	}
	if len(songs) == 0 || ctx.Err() != nil {
		return 0, ctx.Err()
	}
	tracker.SetActivity(i18n.F("Downloading the OST: %s…", i18n.N(len(songs), "file", "files")))
	err = transfer.DownloadLocal(ctx, p.opts.Resolve.Client, paths.Plan{Items: songs}, transfer.LocalDownloadOptions{
		DestDir:  dir,
		Threads:  p.opts.Threads,
		Tracker:  tracker,
		WhatFits: true,
		Beside:   true,
	})
	for _, it := range songs {
		if songThere(dir, it) {
			saved++
		}
	}
	return saved, err
}
