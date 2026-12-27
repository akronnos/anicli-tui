package mux

import (
	"path"
	"slices"
	"strings"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
)

// Sources splits the targets of a role into its sources, each of which gives
// an episode its own file. A folder, torrent or container is one source.
// Files named one by one are one source as far as they are different episodes
// of the same folder, so that marking a season's files is like naming the
// folder, while two files of one episode are two sources.
func Sources(targets []string) [][]string {
	type group struct {
		dir string // "" for a target that is a source by itself
		eps map[epKey]bool
	}
	var (
		out    [][]string
		groups []group
	)
next:
	for i, t := range targets {
		if slices.Contains(targets[:i], t) {
			continue
		}
		dir, name := targetFile(t)
		if name == "" {
			out, groups = append(out, []string{t}), append(groups, group{})
			continue
		}
		ep := parseEpisode(name)
		for g := range groups {
			if groups[g].dir == dir && !groups[g].eps[ep] {
				groups[g].eps[ep] = true
				out[g] = append(out[g], t)
				continue next
			}
		}
		out, groups = append(out, []string{t}), append(groups, group{dir, map[epKey]bool{ep: true}})
	}
	return out
}

// targetFile returns the path of the one file t names, and what identifies
// the folder it is in; both are "" when t names more than a file.
func targetFile(t string) (dir, name string) {
	src, _, _ := paths.TargetSourceOnly(t)
	pt := paths.ParseTarget(src)
	name = src
	switch pt.Kind {
	case paths.TargetNyaa, paths.TargetRemotePartial:
		name = pt.InnerPath
	case paths.TargetLocal:
		name = pt.LocalPath
	}
	name = strings.TrimRight(strings.ReplaceAll(name, "\\", "/"), "/")
	if !player.IsVideo(name) && !player.IsAudio(name) && !isSubtitleName(name) {
		return "", ""
	}
	return player.SharedSource(src) + "\x00" + path.Dir(name), name
}

// sourceLabel names a source in messages: the release or folder it is, and
// how many files were picked from it.
func sourceLabel(targets []string, files []*file) string {
	_, name, _ := paths.FormatTargetDisplay(targets[0])
	if _, file := targetFile(targets[0]); file != "" && len(targets) > 1 {
		if dir := path.Base(path.Dir(file)); dir != "." && dir != "/" {
			name = dir
		}
		return i18n.F("%s (%d files)", name, len(targets))
	}
	if len(files) > 0 && files[0].item.Release != "" && paths.ParseTarget(targets[0]).InnerPath == "" {
		return files[0].item.Release
	}
	return name
}
