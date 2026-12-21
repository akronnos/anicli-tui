package config

import (
	"slices"
	"strings"
)

// MuxPreset is a saved way of choosing tracks for a merge. It says nothing
// about the sources themselves, only what to take from them.
type MuxPreset struct {
	Name string `json:"name"`
	// SameSource uses one source for both audio and subtitles.
	SameSource bool      `json:"same_source,omitempty"`
	Audio      MuxTracks `json:"audio"`
	Subs       MuxTracks `json:"subs"`
}

// MuxTracks is what a MuxPreset takes of one kind of track. Languages are as
// the user wrote them; none means all.
type MuxTracks struct {
	Langs     []string `json:"langs,omitempty"`      // from the sources
	Keep      bool     `json:"keep,omitempty"`       // the video's own too
	KeepLangs []string `json:"keep_langs,omitempty"` // which of the video's own
	Default   string   `json:"default,omitempty"`    // language that plays by default
}

// Equal reports whether p and o do the same, whatever their names.
func (p MuxPreset) Equal(o MuxPreset) bool {
	return p.SameSource == o.SameSource && p.Audio.equal(o.Audio) && p.Subs.equal(o.Subs)
}

func (t MuxTracks) equal(o MuxTracks) bool {
	return t.Keep == o.Keep && strings.EqualFold(t.Default, o.Default) &&
		slices.EqualFunc(t.Langs, o.Langs, strings.EqualFold) && slices.EqualFunc(t.KeepLangs, o.KeepLangs, strings.EqualFold)
}

// builtinMuxPresets come with the program. Saving one under the same name
// replaces it.
func builtinMuxPresets() []MuxPreset {
	return []MuxPreset{{
		Name:       "dual",
		SameSource: true,
		Audio:      MuxTracks{Langs: []string{"por"}, Keep: true, KeepLangs: []string{"jpn"}, Default: "jpn"},
		Subs:       MuxTracks{Keep: true, Default: "por"},
	}}
}

// AllMuxPresets lists the presets that come with the program, then the saved
// ones.
func (s Settings) AllMuxPresets() []MuxPreset {
	out := builtinMuxPresets()
	for _, p := range s.MuxPresets {
		if i := indexMuxPreset(out, p.Name); i >= 0 {
			out[i] = p
		} else {
			out = append(out, p)
		}
	}
	return out
}

// FindMuxPreset returns the preset called name, whatever its case.
func (s Settings) FindMuxPreset(name string) (MuxPreset, bool) {
	all := s.AllMuxPresets()
	if i := indexMuxPreset(all, name); i >= 0 {
		return all[i], true
	}
	return MuxPreset{}, false
}

// SetMuxPreset saves p, in place of the one with its name.
func (s *Settings) SetMuxPreset(p MuxPreset) {
	s.MuxPresets = slices.Clone(s.MuxPresets)
	if i := indexMuxPreset(s.MuxPresets, p.Name); i >= 0 {
		s.MuxPresets[i] = p
	} else {
		s.MuxPresets = append(s.MuxPresets, p)
	}
}

// DeleteMuxPreset removes a saved preset. One that comes with the program
// goes back to what it was, and can't be removed: ok is then false unless it
// had been changed.
func (s *Settings) DeleteMuxPreset(name string) (ok bool) {
	i := indexMuxPreset(s.MuxPresets, name)
	if i < 0 {
		return false
	}
	s.MuxPresets = slices.Delete(slices.Clone(s.MuxPresets), i, i+1)
	return true
}

func indexMuxPreset(list []MuxPreset, name string) int {
	name = strings.TrimSpace(name)
	return slices.IndexFunc(list, func(p MuxPreset) bool { return strings.EqualFold(p.Name, name) })
}

// cleanMuxPresets drops what a hand-edited file may hold and no window could
// show: presets without a name, or with one that is taken.
func cleanMuxPresets(in []MuxPreset) []MuxPreset {
	var out []MuxPreset
	for _, p := range in {
		if p.Name = strings.TrimSpace(p.Name); p.Name != "" && indexMuxPreset(out, p.Name) < 0 {
			out = append(out, p)
		}
	}
	return out
}
