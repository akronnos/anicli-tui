package mux

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

// An upload with archive.IfExistsUpgrade adds the merged episodes to the
// container that is there, and takes the versions that they are better than out
// of it. The rest of it stays: other seasons, films, openings, the OST.

// Older finds other versions of the episodes made, by the paths they are about
// to get, in the container of idx: for each of them the files that are, and why
// there may be more. backup.Older does.
type Older func(ctx context.Context, idx *archive.ArchiveIndex, made []string) (old [][]crypto.TarEntryMeta, warning string)

// outdated is what the jobs take the place of in a container.
type outdated struct {
	in      string // the container, as it was
	of      map[*Job][]crypto.TarEntryMeta
	warning string
}

// Outdated tells what each job takes the place of in uploaded, the container it
// goes to: the files there that it is made from, and those that Options.Older
// finds. What was told once stays so for as long as the container does, so that
// the upload does what the check said.
func (p *Plan) Outdated(ctx context.Context, uploaded *archive.ArchiveIndex) (old map[*Job][]crypto.TarEntryMeta, warning string) {
	in := fmt.Sprint(uploaded.Target, uploaded.TotalCipherSize(), uploaded.TotalFiles, uploaded.TotalBytes, uploaded.Changes())
	known := p.old.in == in && !slices.ContainsFunc(p.Jobs, func(j *Job) bool { _, ok := p.old.of[j]; return !ok })
	if known {
		return p.old.of, p.old.warning
	}
	o := outdated{in: in, of: make(map[*Job][]crypto.TarEntryMeta)}
	made := make([]string, len(p.Jobs))
	results := make(map[string]bool)
	for i, j := range p.Jobs {
		made[i] = j.Rel
		if earlier := j.UploadedAs(uploaded); earlier != "" {
			results[earlier] = true
		}
	}
	found := make([][]crypto.TarEntryMeta, len(p.Jobs))
	if p.opts.Older != nil {
		found, o.warning = p.opts.Older(ctx, uploaded, made)
	}
	for i, j := range p.Jobs {
		o.of[j] = []crypto.TarEntryMeta{}
		for _, e := range slices.Concat(j.sourcesIn(uploaded), found[i]) {
			if !results[e.Path] && !slices.ContainsFunc(o.of[j], func(k crypto.TarEntryMeta) bool { return k.Path == e.Path }) {
				o.of[j] = append(o.of[j], e)
			}
		}
	}
	if ctx.Err() == nil {
		p.old = o
	}
	return o.of, o.warning
}

// giveWay are the files that the jobs of p take the place of, each once.
func (p *Plan) giveWay(old map[*Job][]crypto.TarEntryMeta) (out []crypto.TarEntryMeta) {
	seen := make(map[string]bool)
	for _, j := range p.Jobs {
		for _, e := range old[j] {
			if !seen[e.Path] {
				seen[e.Path] = true
				out = append(out, e)
			}
		}
	}
	return out
}

// sourcesIn are the files of a container that the job is made from. They may
// have been read from a copy of it, as the backup often has one on another
// remote: the same path and size are the same file.
func (j *Job) sourcesIn(idx *archive.ArchiveIndex) (out []crypto.TarEntryMeta) {
	for _, f := range j.files() {
		if f.item.Source != player.SourceArchive {
			continue
		}
		for _, e := range idx.Entries {
			if !e.IsDir && e.Path == f.item.Path && e.Size == f.item.Size {
				out = append(out, e)
			}
		}
	}
	return out
}

// Replaced is a video of the backup and the merged one that took its place, by
// their paths and sizes.
type Replaced struct{ Old, New crypto.TarEntryMeta }

// Replaced tells what the episodes took the place of, once Stream has ended well
// with archive.IfExistsUpgrade: what it took out of the container that they went to,
// and what they are made from in others, which it leaves there.
func (p *Plan) Replaced() []Replaced { return p.replaced }

// noteReplaced works that out. made is what each job became in the container, and
// old what it took the place of there.
func (p *Plan) noteReplaced(made map[*Job]crypto.TarEntryMeta, old map[*Job][]crypto.TarEntryMeta) {
	p.replaced = nil
	type video struct {
		name string
		size int64
	}
	of := func(e crypto.TarEntryMeta) video { return video{strings.ToLower(path.Base(e.Path)), e.Size} }
	for _, j := range p.Jobs {
		now, ok := made[j]
		if !ok {
			continue
		}
		was := slices.Clone(old[j])
		for _, f := range j.reads() {
			if f.item.Source == player.SourceArchive {
				was = append(was, crypto.TarEntryMeta{Path: f.item.Path, Size: f.item.Size})
			}
		}
		seen := map[video]bool{of(now): true}
		for _, e := range was {
			if !seen[of(e)] && transfer.IsVideoFile(e.Path) {
				seen[of(e)] = true
				p.replaced = append(p.replaced, Replaced{e, now})
			}
		}
	}
}

// UploadedAs returns the path of an earlier result of the job in a
// container, or "". What the job is made from is none. One that was renamed in there
// since is found by the path that it had.
func (j *Job) UploadedAs(idx *archive.ArchiveIndex) string {
	sources := j.sourcesIn(idx)
	for _, at := range []func(crypto.TarEntryMeta) string{
		func(e crypto.TarEntryMeta) string { return e.Path },
		func(e crypto.TarEntryMeta) string { return e.Was },
	} {
		for _, rel := range j.names() {
			for _, e := range idx.Entries {
				if !e.IsDir && isResult(at(e), rel) &&
					!slices.ContainsFunc(sources, func(s crypto.TarEntryMeta) bool { return s.Path == e.Path }) {
					return e.Path
				}
			}
		}
	}
	return ""
}

// isResult reports whether the file at p is the merged one that goes to rel.
func isResult(p, rel string) bool {
	return p != "" && strings.EqualFold(path.Dir(p), path.Dir(rel)) && sealedAs(path.Base(rel), path.Base(p))
}
