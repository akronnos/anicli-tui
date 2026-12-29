package compare

import (
	"context"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
)

// Contents are the files of a release: all that its targets have, and not only
// the videos that it is told by.
type Contents struct {
	Base  string // the folder that they are in, as a target
	Files []File

	parts []string // what of Base was asked for; "." is all of it
}

// File is one of them. Path is its place in the base.
type File struct {
	Path string
	Size int64
}

// ContentsOf tells where targets are, which are of one source: folders and files
// of a cloud, of this device or of a remote. What is in a container or a torrent
// is told by its index.
func ContentsOf(targets []string) Contents {
	at := make([]string, len(targets))
	for i, t := range targets {
		at[i], _, _ = paths.TargetSourceOnly(t)
		at[i] = strings.TrimRight(filepath.ToSlash(at[i]), "/")
	}
	if len(at) == 1 && !player.IsVideo(at[0]) {
		return Contents{Base: targets[0], parts: []string{"."}}
	}
	base := folderOf(at[0])
	for _, t := range at {
		for base != "" && !strings.HasPrefix(t, base+"/") {
			base = folderOf(base)
		}
	}
	c := Contents{Base: base}
	if base == "local:" {
		c.Base += "/"
	}
	for _, t := range at {
		c.parts = append(c.parts, strings.Trim(strings.TrimPrefix(t, base), "/"))
	}
	c.parts = apartFrom(c.parts)
	return c
}

// List looks for the files of what ContentsOf was given.
func (c Contents) List(ctx context.Context, opts player.ResolveOptions) (Contents, error) {
	c.Files = nil
	opts.Pick = player.EveryFile
	for _, ask := range c.asks() {
		lib, err := player.Resolve(ctx, []string{c.at(ask)}, opts)
		if err != nil {
			return c, err
		}
		for _, it := range lib.Items {
			p := path.Join(ask, it.Rel)
			if len(lib.Items) == 1 && path.Base(ask) == it.Rel { // it is the file itself
				p = ask
			}
			if c.has(p) {
				c.Files = append(c.Files, File{Path: p, Size: it.Size})
			}
		}
		lib.Close()
	}
	return c, nil
}

// folderOf is the folder that a target is in, "" when it is in none.
func folderOf(target string) string {
	return target[:max(0, strings.LastIndexByte(target, '/'))]
}

// apartFrom leaves out the paths that are in others.
func apartFrom(all []string) (out []string) {
	for i, p := range all {
		if !slices.ContainsFunc(all, func(o string) bool { return strings.HasPrefix(p, o+"/") }) && !slices.Contains(all[:i], p) {
			out = append(out, p)
		}
	}
	return out
}

// asks are the folders to list for the parts. Of files, it is the one that they
// are in: asked about one by one, each would take the cloud two answers.
func (c Contents) asks() []string {
	if len(c.parts) == 1 || c.Base == "" {
		return c.parts
	}
	var out []string
	for _, p := range c.parts {
		if player.IsVideo(p) {
			p = path.Dir(p)
		}
		if p == "." {
			return []string{p}
		}
		out = append(out, p)
	}
	return apartFrom(out)
}

// has tells whether a file is one of those that were asked for.
func (c Contents) has(p string) bool {
	return slices.ContainsFunc(c.parts, func(part string) bool { return part == "." || part == p || strings.HasPrefix(p, part+"/") })
}

func (c Contents) at(p string) string {
	if c.Base == "" {
		return p
	}
	return TargetOf(c.Base, p)
}

// Targets name what is at p, a path in the base, or with "" everything. A folder
// that also has files that weren't asked for is named by those that were.
func (c Contents) Targets(p string) (out []string) {
	if p = strings.Trim(p, "/"); p != "" && c.has(p) {
		return []string{c.at(p)}
	}
	for _, part := range c.parts {
		if p == "" || strings.HasPrefix(part, p+"/") {
			out = append(out, c.at(part))
		}
	}
	return out
}
