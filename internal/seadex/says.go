package seadex

import (
	"slices"
	"strings"

	"anicli-tui/internal/i18n"
)

// Says is what SeaDex says of a release, in short.
type Says struct {
	Best bool     `json:"best,omitempty"` // else it is what to take when the best won't do
	Dual bool     `json:"dual,omitempty"`
	Tags []string `json:"tags,omitempty"`
}

// Says is what SeaDex says of r.
func (r Release) Says() Says { return Says{Best: r.Best, Dual: r.Dual, Tags: r.Tags} }

type tag struct {
	name string
	says i18n.Text
}

// tags are those that SeaDex has, in the order in which they are shown. Another
// one shows as SeaDex calls it.
var tags = []tag{
	{"Broken", "broken##tag"},
	{"Incomplete", "incomplete##tag"},
	{"Deband Required", "Deband required"},
	{"Deband Recommended", "Deband recommended"},
	{"YUV444P", "4:4:4"},
	{"VFR", "VFR"},
	{"HDR", "HDR"},
	{"Dolby Vision", "Dolby Vision"},
	{"Misplaced Special", "a special out of place"},
}

// Tag is what one of its tags is called here.
func Tag(name string) string {
	if at := slices.IndexFunc(tags, func(t tag) bool { return t.name == name }); at >= 0 {
		return tags[at].says.String()
	}
	return name
}

func (s Says) has(tag string) bool { return slices.Contains(s.Tags, tag) }

// Flawed reports whether SeaDex warns that something in the release is wrong, or
// missing.
func (s Says) Flawed() bool { return s.has("Broken") || s.has("Incomplete") }

// Incomplete reports whether part of it is missing.
func (s Says) Incomplete() bool { return s.has("Incomplete") }

// Deband reports whether the player has to smooth the gradients of the picture,
// or better does. Nothing in the file tells it to.
func (s Says) Deband() bool { return s.has("Deband Required") || s.has("Deband Recommended") }

// Place is where the release goes among others: the best first, and what has
// flaws last.
func (s Says) Place() int {
	n := 0
	if !s.Best {
		n++
	}
	if s.Flawed() {
		n += 2
	}
	return n
}

// Labels are what SeaDex says, in a word or two each: "Best", "Deband
// recommended".
func (s Says) Labels() []string {
	out := []string{i18n.T("Alt##seadex")}
	if s.Best {
		out[0] = i18n.T("Best##seadex")
	}
	place := func(name string) int {
		if at := slices.IndexFunc(tags, func(t tag) bool { return t.name == name }); at >= 0 {
			return at
		}
		return len(tags)
	}
	for _, t := range slices.SortedStableFunc(slices.Values(s.Tags), func(a, b string) int { return place(a) - place(b) }) {
		out = append(out, Tag(t))
	}
	if s.Dual {
		out = append(out, i18n.T("dual audio##seadex"))
	}
	return out
}

// String is all of that in a line: "SeaDex: Best, Deband recommended".
func (s Says) String() string { return "SeaDex: " + strings.Join(s.Labels(), ", ") }
