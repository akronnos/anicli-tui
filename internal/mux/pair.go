package mux

import (
	"context"
	"fmt"
	"path"
	"strings"

	"anicli-tui/internal/inspect"
	"anicli-tui/internal/player"
)

// file is one source file of a merge.
type file struct {
	item player.Item
	src  string // what ffmpeg opens: a local path or loopback URL
	rel  string // where the merged episode goes (videos only)
	key  epKey

	standalone bool   // a bare subtitle or audio file: its name gives the language
	nameLang   string // language in its name

	uses int // merges still to read it

	probe func(context.Context) (inspect.VideoInfo, error)
}

func (f *file) name() string { return f.item.Name }

// Unpaired is a file left out of the merge, and why.
type Unpaired struct {
	Name    string
	Episode string // "S01E05", or "" when the name gives none
	Reason  string
}

// pair is the sources of one episode.
type pair struct {
	video *file
	audio *file
	subs  []*file
	notes []string
}

type role struct {
	name string // "áudio", "legenda"
	file []*file
}

// pairFiles matches every video with its audio and subtitle sources by
// season and episode. A role without files is not asked for. Files that
// match nothing, or more than one thing, are reported instead of guessed.
func pairFiles(videos []*file, audio, subs role) (pairs []pair, unpaired []Unpaired) {
	markFirstSeason(videos)
	markFirstSeason(audio.file)
	markFirstSeason(subs.file)
	used := make(map[*file]bool)

	for _, v := range videos {
		p := pair{video: v}
		var missing []string
		if len(audio.file) > 0 {
			got, note, reason := match(v, videos, audio)
			if reason != "" {
				missing = append(missing, reason)
			} else {
				p.audio = got[0]
				p.addNote(note)
			}
		}
		if len(subs.file) > 0 {
			got, note, reason := match(v, videos, subs)
			if reason != "" {
				missing = append(missing, reason)
			} else {
				p.subs = got
				p.addNote(note)
			}
		}
		if len(missing) > 0 {
			unpaired = append(unpaired, Unpaired{Name: v.item.Title, Episode: v.key.String(), Reason: strings.Join(missing, "; ")})
			continue
		}
		if p.audio != nil {
			used[p.audio] = true
		}
		for _, s := range p.subs {
			used[s] = true
		}
		pairs = append(pairs, p)
	}

	seen := make(map[*file]bool)
	for _, r := range []role{audio, subs} {
		for _, f := range r.file {
			if !used[f] && !seen[f] {
				seen[f] = true
				unpaired = append(unpaired, Unpaired{Name: f.item.Title, Episode: f.key.String(), Reason: "fonte de " + r.name + " sem vídeo correspondente"})
			}
		}
	}
	return pairs, unpaired
}

func (p *pair) addNote(n string) {
	if n != "" {
		p.notes = append(p.notes, n)
	}
}

// markFirstSeason gives season 1 to the files that state none, when the
// others next to them are all from season 2 on: releases rarely number the
// first season.
func markFirstSeason(files []*file) {
	lowest, unstated := 0, false
	for _, f := range files {
		switch s := f.key.season; {
		case s == 0:
			unstated = true
		case lowest == 0 || s < lowest:
			lowest = s
		}
	}
	if !unstated || lowest < 2 {
		return
	}
	for _, f := range files {
		if f.key.season == 0 {
			f.key.season = 1
		}
	}
}

// seasons counts the distinct seasons files state.
func seasons(files []*file) int {
	set := make(map[int]bool)
	for _, f := range files {
		if f.key.season > 0 {
			set[f.key.season] = true
		}
	}
	return len(set)
}

// match finds the files of r for the video v, one of videos: one file, or
// several bare subtitle files (one per language). reason says why there is
// none.
func match(v *file, videos []*file, r role) (got []*file, note, reason string) {
	if len(videos) == 1 && len(r.file) == 1 {
		// Both were picked by hand, so their names don't have to agree.
		f := r.file[0]
		if a, b := v.key, f.key; a.ep != "" && b.ep != "" && (a.ep != b.ep || a.kind != b.kind || (a.season > 0 && b.season > 0 && a.season != b.season)) {
			note = fmt.Sprintf("os nomes indicam episódios diferentes (vídeo %s, %s %s)", a, r.name, b)
		}
		return r.file, note, ""
	}
	if v.key.ep == "" && v.key.kind == "" && len(videos) > 1 {
		return nil, "", "nome sem número de episódio"
	}

	for _, f := range r.file {
		if f.key.ep == v.key.ep && f.key.kind == v.key.kind && sameSeason(v, videos, f, r.file) {
			got = append(got, f)
		}
	}
	if len(got) == 0 {
		if v.key.String() == "" {
			return nil, "", "nenhuma fonte de " + r.name + " corresponde"
		}
		return nil, "", fmt.Sprintf("sem %s para %s", r.name, v.key)
	}

	// Bare subtitle files come one per language, and win over the tracks
	// inside a video of the same episode.
	var bare []*file
	for _, f := range got {
		if f.standalone && isSubtitleName(f.name()) {
			bare = append(bare, f)
		}
	}
	if len(bare) > 0 {
		return newestVersions(bare), "", ""
	}
	got = newestVersions(got)
	if len(got) > 1 {
		names := make([]string, 0, 3)
		for _, f := range got[:min(len(got), 3)] {
			names = append(names, f.item.Title)
		}
		return nil, "", fmt.Sprintf("%d fontes de %s para o mesmo episódio (%s); indique uma só", len(got), r.name, strings.Join(names, ", "))
	}
	return got, "", ""
}

// sameSeason reports whether v and f can be of one season. When one of them
// states none, they can as long as the other side only has one season to
// choose from.
func sameSeason(v *file, videos []*file, f *file, sources []*file) bool {
	switch a, b := v.key.season, f.key.season; {
	case a == b:
		return true
	case a == 0:
		return seasons(sources) <= 1
	case b == 0:
		return seasons(videos) <= 1
	}
	return false
}

// newestVersions drops the files that a v2 or later of the same release
// replaces. Bare subtitles are compared per language.
func newestVersions(files []*file) []*file {
	best := make(map[string]int)
	for _, f := range files {
		best[f.nameLang] = max(best[f.nameLang], f.key.version)
	}
	var out []*file
	for _, f := range files {
		if f.key.version == best[f.nameLang] {
			out = append(out, f)
		}
	}
	return out
}

var subtitleExts = map[string]bool{".ass": true, ".ssa": true, ".srt": true, ".vtt": true, ".sup": true}

func isSubtitleName(name string) bool {
	return subtitleExts[strings.ToLower(path.Ext(name))]
}
