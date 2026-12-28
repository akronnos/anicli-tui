package mux

import (
	"path"
	"regexp"
	"strings"
	"unicode"
)

var reSxENum = regexp.MustCompile(`(?i)\bs\d{1,2}[ ._-]*ep?[ ._-]*\d{1,4}\b`)

// special reports whether the file may be an OVA, a special or a film: what
// releases number each in its way, or not at all, but call the same.
func (f *file) special() bool {
	switch f.key.kind {
	case "":
		return f.key.ep == ""
	case "ova", "sp", "movie":
		return true
	}
	return false
}

// title is what the name of a file says, without what tells of the release, the
// season, the number and the kind: "fate stay night sunny day".
func (f *file) title() string {
	name := strings.ReplaceAll(strings.TrimSuffix(f.name(), path.Ext(f.name())), "_", " ")
	for _, re := range []*regexp.Regexp{reBrackets, reTech, reSxENum, reSeasonMark, reExtra} {
		name = re.ReplaceAllString(name, " ")
	}
	return strings.Join(strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }), " ")
}

// shared is what all the titles begin with: the name of the anime.
func shared(files []*file) string {
	var in []string
	for i, f := range files {
		words := strings.Fields(f.title())
		if i == 0 {
			in = words
			continue
		}
		n := 0
		for n < len(in) && n < len(words) && in[n] == words[n] {
			n++
		}
		in = in[:n]
	}
	return strings.Join(in, " ")
}

// named finds in each source the special that is called like v, by its place
// among the sources. The title has to say more than the name of the anime, which
// each side may write in its way, and to be that of a single file on each side.
func (r role) named(v *file, videos []*file) map[int]*file {
	if !v.special() || len(videos) < 2 {
		return nil
	}
	title, anime := v.title(), shared(videos)
	own := strings.TrimPrefix(title, anime)
	if own == "" {
		return nil
	}
	only := func(files []*file, anime string) *file {
		var found *file
		for _, f := range files {
			if t := f.title(); f.special() && (t == title || strings.TrimPrefix(t, anime) == own) {
				if found != nil {
					return nil
				}
				found = f
			}
		}
		return found
	}
	if only(videos, anime) == nil {
		return nil
	}
	out := make(map[int]*file)
	anime = shared(r.files())
	for i, s := range r.sources {
		if f := only(s.files, anime); f != nil {
			out[i] = f
		}
	}
	return out
}
