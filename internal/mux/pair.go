package mux

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync/atomic"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/player"
)

// file is one source file of a merge.
type file struct {
	item player.Item
	src  string // what ffmpeg opens: a local path or loopback URL
	rel  string // where the merged episode goes (videos only)
	bare string // rel without the note on the release's folder (paths.Note), if it has one
	keep int    // how many names of rel, from the first, are not the release's
	key  epKey
	show string // the anime that its name says it is of: showIn

	guess *seasonGuess // its season, when only the other side tells it (seasonof.go)
	isnt  int          // the season that it was taken for, until its audio was compared

	standalone bool   // a bare subtitle or audio file: its name gives the language
	nameLang   string // language in its name

	uses int // merges still to read it

	from  *origin
	came  *atomic.Int64 // how much was read of it (origin.go)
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
	ID      string // for Candidates
	Name    string
	Episode string // "S01E05", or "" when the name gives none
	Reason  string
	Video   bool // or else a file of the sources
}

// pair is the sources of one episode.
type pair struct {
	video *file
	audio []sourced
	subs  []sourced
	notes []string

	guessed []*file // the only special of each side (see lone), or of a season that was guessed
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

	counts numbering // how its files and the videos are numbered (numbering.go)
	unlike []Match   // specials that were taken for the same, until their audio was compared
}

func (r role) files() []*file {
	var out []*file
	for _, s := range r.sources {
		out = append(out, s.files...)
	}
	return out
}

// Names is what the names of some files tell. Reading them takes longer than
// matching them, so it is done once.
type Names []file

// NamesOf reads the names of some files.
func NamesOf(items []player.Item) Names {
	out := make(Names, len(items))
	for i, it := range items {
		out[i].item = it
		out[i].describe()
	}
	return out
}

// Has tells which of the videos the files of a source have the episode of, by
// their names, as Prepare matches them.
func Has(videos, from Names) []bool {
	vs := slices.Clone(videos).files() // matching changes them
	pairs, _ := pairFiles(vs, role{sources: []source{{files: slices.Clone(from).files()}}}, role{})
	out := make([]bool, len(vs))
	for i, v := range vs {
		out[i] = slices.ContainsFunc(pairs, func(p pair) bool { return p.video == v })
	}
	return out
}

// pairFiles matches every video with its audio and subtitle files by season
// and episode, one file from every source that has it. A role without files
// is not asked for. Files that match nothing, or more than one thing, are
// reported instead of guessed. What was given by hand goes first.
func pairFiles(videos []*file, audio, subs role, matches ...Match) (pairs []pair, unpaired []Unpaired) {
	given := byHand(matches)
	files := slices.Concat(audio.files(), subs.files())
	tellSeasons(videos, files)
	tellSeasons(files, videos) // by what they were just told, too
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
	audio.counts, subs.counts = compareNumbers(videos, audio.files()), compareNumbers(videos, subs.files())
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
			got, guessed, notes, reason := want.match(v, videos, given)
			if reason != "" {
				missing = append(missing, reason)
				continue
			}
			*want.to = got
			p.guessed = append(p.guessed, guessed...)
			p.notes = append(p.notes, notes...)
		}
		if len(missing) == 0 && len(p.audio)+len(p.subs) == 0 {
			missing = p.notes // optional ones, both of them
		}
		if len(missing) > 0 {
			unpaired = append(unpaired, Unpaired{ID: v.id(), Name: v.item.Title, Episode: v.key.String(), Reason: strings.Join(missing, "; "), Video: true})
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
				unpaired = append(unpaired, Unpaired{ID: f.id(), Name: f.item.Title, Episode: f.key.String(), Reason: i18n.F("source of %s without a matching video", r.name)})
			}
		}
	}
	return pairs, unpaired
}

// match finds the files of r for the video v, one of videos, and says which of
// them are guessed. reason says why there is none.
func (r role) match(v *file, videos []*file, given hand) (got []sourced, guessed []*file, notes []string, reason string) {
	numbered := v.key.ep != "" || v.key.kind != ""
	named := r.named(v, videos)
	if !numbered && len(videos) > 1 && len(named) == 0 && !given.has(v) {
		return nil, nil, nil, i18n.T("no episode number in the name")
	}
	seen := make(map[string]bool)
	lacks := make([]string, len(r.sources))
	var gave []source
	var unlike *file
	for i, s := range r.sources {
		var note, reason string
		files, rest := given.split(v, s)
		switch {
		case len(files) > 0:
		case named[i] != nil && !given.taken[named[i].id()]:
			files = []*file{named[i]}
		case numbered || len(videos) == 1:
			files, note, reason = rest.match(v, videos, r)
			for _, f := range files {
				if guessedSeason(v, f) != nil {
					guessed = append(guessed, f)
				}
			}
		}
		if reason != "" {
			return nil, nil, nil, reason
		}
		if len(files) == 0 {
			switch only := rest.lone(v, videos, r); {
			case len(only) == 0:
			case slices.ContainsFunc(only, func(f *file) bool { return slices.Contains(r.unlike, Match{v.id(), f.id()}) }):
				unlike = only[0]
			default:
				files, note = only, ""
				guessed = append(guessed, only...)
			}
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
		if lacks[i] != "" && !slices.ContainsFunc(gave, func(o source) bool { return !r.overlap(o, s) }) {
			notes = append(notes, lacks[i])
		}
	}
	if len(got) == 0 {
		reason = i18n.F("no %s for %s", r.name, v.key)
		if !numbered && v.key.season == 0 {
			reason = i18n.F("no source of %s matches", r.name)
		}
		if name, season := r.mistaken(v); name != "" {
			reason = i18n.F("%s looked like season %d, but its audio is different: match them by hand if they are the same", name, season)
		}
		if unlike != nil {
			reason = i18n.F("%s is the only special of the source, but its audio is different: match them by hand if they are the same", unlike.name())
		}
		if r.optional || given.has(v) {
			return nil, nil, []string{reason}, ""
		}
		return nil, nil, nil, reason
	}
	return got, guessed, notes, ""
}

// mistaken is the file that v would go with, or v itself, if it were of the
// season that it was taken for before the audio was compared.
func (r role) mistaken(v *file) (name string, season int) {
	if v.isnt > 0 {
		return v.name(), v.isnt
	}
	for _, f := range r.files() {
		if f.isnt > 0 && f.isnt == v.key.season && f.key.ep == v.key.ep && f.key.kind == v.key.kind {
			return f.name(), f.isnt
		}
	}
	return "", 0
}

// overlap reports whether some episode is in both sources.
func (r role) overlap(s, o source) bool {
	return slices.ContainsFunc(s.files, func(a *file) bool {
		return slices.ContainsFunc(o.files, func(b *file) bool { return r.counts.files.ep(a) == r.counts.files.ep(b) && a.key.kind == b.key.kind })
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
		if !r.counts.sameSeason(v, f) {
			continue
		}
		if r.counts.files.ep(f) == r.counts.videos.ep(v) && f.key.kind == v.key.kind && !f.ofAnother(v, videos) {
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

	if got = oneOf(got, v); len(got) > 1 && !got[0].bareSubtitle() {
		return nil, "", i18n.F("%d files of %s for the same episode in a single source (%s)", len(got), r.name, someNames(got))
	}
	return got, "", ""
}

// oneOf leaves those of files, all of the episode v, that a merge takes. Bare
// subtitle files come one per language, and win over the tracks inside a video of
// the same episode. Of anything else, more than one is left when nothing tells
// which.
func oneOf(files []*file, v *file) []*file {
	var bare []*file
	for _, f := range files {
		if f.bareSubtitle() {
			bare = append(bare, f)
		}
	}
	if len(bare) > 0 {
		return newestVersions(bare)
	}
	return sameShow(newestVersions(files), v)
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
