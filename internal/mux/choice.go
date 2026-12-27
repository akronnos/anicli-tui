package mux

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
)

// TrackID tells a track from the others of its kind, and is the same in every
// episode of a release.
type TrackID struct {
	Source int // the nth of the role's Sources, from 1; 0 is the video itself
	Lang   string
	Title  string
	Forced bool
	Nth    int // among the tracks of an episode that are alike in the above, from 1
}

func (id TrackID) describe(kind transfer.MuxTrackKind) string {
	s := kindName(kind) + " " + nonEmpty(id.Lang, i18n.T("no language##track"))
	if id.Title != "" {
		s += " “" + id.Title + "”"
	}
	if id.Nth > 1 {
		s += fmt.Sprintf(" (%dª)", id.Nth)
	}
	return s
}

func nonEmpty(s, other string) string {
	if s == "" {
		return other
	}
	return s
}

// Choice is which tracks were picked one by one. The zero value picks none:
// the merge takes what the TrackSources ask for.
type Choice struct {
	kinds [2]*kindChoice
}

type kindChoice struct {
	ids []TrackID // in output order
	def TrackID   // zero: decided as without a choice
}

// from takes the chosen tracks out of all, those an episode has.
func (c *kindChoice) from(j *Job, kind transfer.MuxTrackKind, all []foundTrack) (out []foundTrack, err error) {
	for _, id := range c.ids {
		i := slices.IndexFunc(all, func(t foundTrack) bool { return t.id == id })
		if i < 0 {
			if !j.hasSource(kind, id.Source) {
				continue // already noted, or a source of other episodes
			}
			j.note(i18n.F("no %s in this episode", id.describe(kind)))
			continue
		}
		out = append(out, all[i])
	}
	if len(out) == 0 && len(c.ids) > 0 {
		return nil, i18n.Errorf("none of the chosen %s tracks is in this episode", kindName(kind))
	}
	return out, nil
}

func (j *Job) hasSource(kind transfer.MuxTrackKind, src int) bool {
	files := j.pair.audio
	if kind == transfer.MuxSubtitle {
		files = j.pair.subs
	}
	return src == 0 || slices.ContainsFunc(files, func(f sourced) bool { return f.src == src })
}

// TrackGroup is a track as the episodes of a merge have it.
type TrackGroup struct {
	TrackID
	Label    string // the source it comes from
	Codec    string
	Channels int // audio only
	Episodes int // how many have it
	On       bool
	Default  bool
}

// TrackGroups lists the tracks of one kind that a checked plan can take,
// source by source and the video's own last.
func (p *Plan) TrackGroups(kind transfer.MuxTrackKind) []TrackGroup {
	var out []TrackGroup
	at := make(map[TrackID]int)
	hasDefault := false
	for _, j := range p.Jobs {
		if j.read != nil || j.info == nil {
			continue
		}
		for _, t := range j.found(kind, p.source(kind)) {
			i, ok := at[t.id]
			if !ok {
				i = len(out)
				at[t.id] = i
				g := TrackGroup{TrackID: t.id, Label: i18n.T("of the video itself"), Codec: t.codec, Channels: t.channel}
				if n := t.id.Source; n > 0 && n <= len(p.labels[kind]) {
					g.Label = p.labels[kind][n-1]
				}
				out = append(out, g)
			}
			out[i].Episodes++
		}
		for i, t := range j.taken(kind) {
			if g, ok := at[t.id]; ok {
				out[g].On = true
				if !hasDefault && j.isDefault(kind, i) {
					out[g].Default, hasDefault = true, true
				}
			}
		}
	}
	// An episode without the default track plays another one.
	if c := p.choice.kinds[kind]; c != nil && c.def != (TrackID{}) {
		for i := range out {
			out[i].Default = out[i].TrackID == c.def
		}
	}
	slices.SortStableFunc(out, func(a, b TrackGroup) int { return sourceRank(a.Source) - sourceRank(b.Source) })
	return out
}

func sourceRank(src int) int {
	if src == 0 {
		return 1 << 20
	}
	return src
}

func (p *Plan) source(kind transfer.MuxTrackKind) TrackSource {
	if kind == transfer.MuxSubtitle {
		return p.opts.Subs
	}
	return p.opts.Audio
}

// taken returns the tracks of one kind in the job's output.
func (j *Job) taken(kind transfer.MuxTrackKind) []foundTrack {
	var out []foundTrack
	for _, t := range j.tracks {
		if t.kind == kind {
			out = append(out, t)
		}
	}
	return out
}

// isDefault reports whether the nth track of one kind plays by default.
func (j *Job) isDefault(kind transfer.MuxTrackKind, n int) bool {
	for i, t := range j.tracks {
		if t.kind != kind {
			continue
		}
		if n == 0 {
			if i >= len(j.spec.Tracks) {
				return false
			}
			if mt := j.spec.Tracks[i]; mt.SetDefault {
				return mt.Default
			}
			return t.def
		}
		n--
	}
	return false
}

// chosen returns the tracks of one kind the merge takes now, in order.
func (p *Plan) chosen(kind transfer.MuxTrackKind) []TrackID {
	if c := p.choice.kinds[kind]; c != nil {
		return slices.Clone(c.ids)
	}
	var out []TrackID
	for _, j := range p.Jobs {
		for _, t := range j.taken(kind) {
			if !slices.Contains(out, t.id) {
				out = append(out, t.id)
			}
		}
	}
	return out
}

func (p *Plan) choose(kind transfer.MuxTrackKind, ids []TrackID, def TrackID) {
	if !slices.Contains(ids, def) {
		def = TrackID{}
	}
	p.choice.kinds[kind] = &kindChoice{ids: ids, def: def}
	p.build()
}

func (p *Plan) chosenDefault(kind transfer.MuxTrackKind) TrackID {
	if c := p.choice.kinds[kind]; c != nil {
		return c.def
	}
	return TrackID{}
}

// ToggleTrack adds a track to every episode that has it, or takes it out.
func (p *Plan) ToggleTrack(kind transfer.MuxTrackKind, id TrackID) {
	ids := p.chosen(kind)
	if i := slices.Index(ids, id); i >= 0 {
		ids = slices.Delete(ids, i, i+1)
	} else {
		ids = append(ids, id)
	}
	p.choose(kind, ids, p.chosenDefault(kind))
}

// SetDefaultTrack makes a track the one that plays by default, adding it if
// needed.
func (p *Plan) SetDefaultTrack(kind transfer.MuxTrackKind, id TrackID) {
	ids := p.chosen(kind)
	if !slices.Contains(ids, id) {
		ids = append(ids, id)
	}
	p.choose(kind, ids, id)
}

var reTrackNumbers = regexp.MustCompile(`^\s*\d+(?:\s*,\s*\d+)*\s*$`)

// SelectTracks takes only the tracks that patterns pick, in that order, the
// first one as default. A pattern is one or more numbers from TrackGroups
// ("2" or "1,3"), or words that must all be in the track: its language or
// part of its name ("por signs"). Words look at the role's sources, and at
// the video's own tracks when no source has it.
func (p *Plan) SelectTracks(kind transfer.MuxTrackKind, patterns []string) error {
	groups := p.TrackGroups(kind)
	src := p.source(kind)
	var ids []TrackID
	add := func(id TrackID) {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	for _, pat := range patterns {
		if reTrackNumbers.MatchString(pat) {
			for _, s := range strings.Split(pat, ",") {
				n, err := strconv.Atoi(strings.TrimSpace(s))
				if err != nil || n < 1 || n > len(groups) {
					return i18n.Errorf("there is no %s track number %s (there are %d)", kindName(kind), strings.TrimSpace(s), len(groups))
				}
				add(groups[n-1].TrackID)
			}
			continue
		}
		found := false
		match := func(own bool) {
			for _, g := range groups {
				if (g.Source == 0) == own && g.matches(pat) {
					found = true
					add(g.TrackID)
				}
			}
		}
		if match(false); !found {
			match(true)
		}
		if !found {
			var have []string
			for i, g := range groups {
				have = append(have, fmt.Sprintf("%d. %s", i+1, g))
			}
			return i18n.Errorf("no %s track matches %q (there are: %s)", kindName(kind), pat, nonEmpty(strings.Join(have, "; "), i18n.T("none##tracks")))
		}
	}
	if len(ids) == 0 {
		return i18n.Errorf("no %s track was given", kindName(kind))
	}
	def := ids[0]
	if src.Keep && len(src.Targets) > 0 {
		for _, g := range groups {
			if langs := src.keepLangs(); g.Source == 0 && (len(langs) == 0 || slices.Contains(langs, g.Lang)) {
				add(g.TrackID)
			}
		}
	}
	p.choose(kind, ids, def)
	return nil
}

func (g TrackGroup) matches(pattern string) bool {
	words := strings.Fields(strings.ToLower(pattern))
	for _, w := range words {
		if !strings.Contains(strings.ToLower(g.Title), w) && (g.Lang == "" || normLang(w) != g.Lang) {
			return false
		}
	}
	return len(words) > 0
}

// String describes the track in short: `por “Signs” ASS (forced)`.
func (g TrackGroup) String() string {
	s := nonEmpty(g.Lang, "?")
	if g.Title != "" {
		s += " “" + g.Title + "”"
	}
	s += " " + g.Codec
	switch g.Channels {
	case 0:
	case 1:
		s += " mono"
	case 2:
		s += " 2.0"
	case 6:
		s += " 5.1"
	case 8:
		s += " 7.1"
	default:
		s += fmt.Sprintf(" %dch", g.Channels)
	}
	if g.Forced {
		s += i18n.T(" (forced)")
	}
	return s
}

// Choice returns the tracks picked one by one, to use with a later plan for
// the same sources.
func (p *Plan) Choice() Choice { return p.choice }

// SetChoice picks the tracks c does.
func (p *Plan) SetChoice(c Choice) {
	p.choice = c
	p.build()
}

// Rules identifies which tracks t asks for, apart from where they come from
// and their delays.
func (t TrackSource) Rules() string {
	return fmt.Sprintf("%q %v %q %q %v", normLangs(t.Langs), t.Keep, t.keepLangs(), normLang(t.Default), t.Optional)
}

// Retrack changes how the tracks are chosen and delayed, for the same
// targets, without reading the sources again. Tracks picked one by one stay
// picked unless what is asked for of their kind changes.
func (p *Plan) Retrack(audio, subs TrackSource) error {
	for kind, next := range []TrackSource{audio, subs} {
		k := transfer.MuxTrackKind(kind)
		if err := next.check(kindName(k)); err != nil {
			return err
		}
		if p.source(k).Rules() != next.Rules() {
			p.choice.kinds[k] = nil
		}
	}
	audio.Targets, subs.Targets = p.opts.Audio.Targets, p.opts.Subs.Targets
	p.opts.Audio, p.opts.Subs = audio, subs
	p.build()
	return nil
}
