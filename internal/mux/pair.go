package mux

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/player"
)

// file is one source file of a merge.
type file struct {
	item player.Item
	src  string // what ffmpeg opens: a local path or loopback URL
	rel  string // where the merged episode goes (videos only)
	keep int    // how many names of rel, from the first, are not the release's
	key  epKey

	standalone bool   // a bare subtitle or audio file: its name gives the language
	nameLang   string // language in its name

	uses int // merges still to read it

	probe func(context.Context) (inspect.VideoInfo, error)
}

func (f *file) name() string { return f.item.Name }

// id is the same for a file reached through two sources that overlap, like a
// folder and one inside it.
func (f *file) id() string {
	return fmt.Sprintf("%d|%s|%s", f.item.Source, f.item.Origin, f.item.Path)
}

// Unpaired is a file left out of the merge, and why.
type Unpaired struct {
	Name    string
	Episode string // "S01E05", or "" when the name gives none
	Reason  string
}

// pair is the sources of one episode.
type pair struct {
	video *file
	audio []sourced
	subs  []sourced
	notes []string
}

// sourced is a file and which source of its role it came from, from 1 on.
type sourced struct {
	*file
	src int
}

// source is one place a role's tracks come from. It gives an episode one
// file, or several bare subtitle files (one per language).
type source struct {
	label string
	files []*file
}

type role struct {
	name     string // "audio", "subtitle"
	sources  []source
	optional bool // an episode can do without it when it has the other role
}

func (r role) files() []*file {
	var out []*file
	for _, s := range r.sources {
		out = append(out, s.files...)
	}
	return out
}

// pairFiles matches every video with its audio and subtitle files by season
// and episode, one file from every source that has it. A role without files
// is not asked for. Files that match nothing, or more than one thing, are
// reported instead of guessed.
func pairFiles(videos []*file, audio, subs role) (pairs []pair, unpaired []Unpaired) {
	markFirstSeason(videos)
	for _, r := range []role{audio, subs} {
		for _, s := range r.sources {
			markFirstSeason(s.files)
		}
		if seasons(videos) > 1 {
			// Sources of one season each: the one that states none is the
			// first. With a single season to fill they are releases of it.
			markFirstSeason(r.files())
		}
	}
	used := make(map[string]bool)

	for _, v := range videos {
		p := pair{video: v}
		var missing []string
		for _, want := range []struct {
			role
			to *[]sourced
		}{{audio, &p.audio}, {subs, &p.subs}} {
			if len(want.files()) == 0 {
				continue
			}
			got, notes, reason := want.match(v, videos)
			if reason != "" {
				missing = append(missing, reason)
				continue
			}
			*want.to = got
			p.notes = append(p.notes, notes...)
		}
		if len(missing) == 0 && len(p.audio)+len(p.subs) == 0 {
			missing = p.notes // optional ones, both of them
		}
		if len(missing) > 0 {
			unpaired = append(unpaired, Unpaired{Name: v.item.Title, Episode: v.key.String(), Reason: strings.Join(missing, "; ")})
			continue
		}
		for _, f := range slices.Concat(p.audio, p.subs) {
			used[f.id()] = true
		}
		pairs = append(pairs, p)
	}

	seen := make(map[string]bool)
	for _, r := range []role{audio, subs} {
		for _, f := range r.files() {
			if !used[f.id()] && !seen[f.id()] {
				seen[f.id()] = true
				unpaired = append(unpaired, Unpaired{Name: f.item.Title, Episode: f.key.String(), Reason: i18n.F("source of %s without a matching video", r.name)})
			}
		}
	}
	return pairs, unpaired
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

// match finds the files of r for the video v, one of videos. reason says why
// there is none.
func (r role) match(v *file, videos []*file) (got []sourced, notes []string, reason string) {
	numbered := v.key.ep != "" || v.key.kind != ""
	if !numbered && len(videos) > 1 {
		return nil, nil, i18n.T("no episode number in the name")
	}
	seen := make(map[string]bool)
	lacks := make([]string, len(r.sources))
	var gave []source
	for i, s := range r.sources {
		files, note, reason := s.match(v, videos, r)
		if reason != "" {
			return nil, nil, reason
		}
		lacks[i] = note
		if len(files) > 0 {
			gave = append(gave, s)
		}
		for _, f := range files {
			if !seen[f.id()] {
				seen[f.id()] = true
				got = append(got, sourced{f, i + 1})
			}
		}
	}
	for i, s := range r.sources {
		// The folder of another season isn't short of an episode.
		if lacks[i] != "" && !slices.ContainsFunc(gave, func(o source) bool { return !o.overlaps(s) }) {
			notes = append(notes, lacks[i])
		}
	}
	if len(got) == 0 {
		reason = i18n.F("no %s for %s", r.name, v.key)
		if !numbered && v.key.season == 0 {
			reason = i18n.F("no source of %s matches", r.name)
		}
		if r.optional {
			return nil, []string{reason}, ""
		}
		return nil, nil, reason
	}
	return got, notes, ""
}

// overlaps reports whether some episode is in both sources.
func (s source) overlaps(o source) bool {
	return slices.ContainsFunc(s.files, func(a *file) bool {
		return slices.ContainsFunc(o.files, func(b *file) bool { return a.key.ep == b.key.ep && a.key.kind == b.key.kind })
	})
}

// match finds the files of s, a source of r, for the video v. None is only
// worth a note when s has other episodes of the same season.
func (s source) match(v *file, videos []*file, r role) (got []*file, note, reason string) {
	if len(videos) == 1 && len(s.files) == 1 {
		// Both were picked by hand, so their names don't have to agree.
		a, b := v.key, s.files[0].key
		disagree := a.ep != "" && b.ep != "" && (a.ep != b.ep || a.kind != b.kind || (a.season > 0 && b.season > 0 && a.season != b.season))
		switch {
		case !disagree:
			return s.files, "", ""
		case len(r.sources) == 1:
			return s.files, i18n.F("the names say different episodes (video %s, %s %s)", a, r.name, b), ""
		}
	}

	covers := false
	for _, f := range s.files {
		if !sameSeason(v, videos, f, r) {
			continue
		}
		if f.key.ep == v.key.ep && f.key.kind == v.key.kind {
			got = append(got, f)
		}
		covers = covers || f.key.kind == ""
	}
	if len(got) == 0 {
		if covers && len(s.files) > 1 && v.key.kind == "" && v.key.ep != "" {
			note = i18n.F("no %s for %s in %s", r.name, v.key, s.label)
		}
		return nil, note, ""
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
		return nil, "", i18n.F("%d files of %s for the same episode in a single source (%s); give each folder or file as a source", len(got), r.name, strings.Join(names, ", "))
	}
	return got, "", ""
}

// sameSeason reports whether v and f, a file of r, can be of one season. When
// one of them states none, they can as long as the other side only has one
// season to choose from, or seasons that go on counting from one another.
func sameSeason(v *file, videos []*file, f *file, r role) bool {
	switch a, b := v.key.season, f.key.season; {
	case a == b:
		return true
	case a == 0:
		return seasons(r.files()) <= 1 || countOn(r.files())
	case b == 0:
		return seasons(videos) <= 1 || countOn(videos)
	}
	return false
}

// countOn reports whether no episode number is in two seasons.
func countOn(files []*file) bool {
	in := make(map[string]int)
	for _, f := range files {
		if f.key.kind != "" || f.key.ep == "" {
			continue
		}
		if s, ok := in[f.key.ep]; ok && s != f.key.season {
			return false
		}
		in[f.key.ep] = f.key.season
	}
	return true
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
