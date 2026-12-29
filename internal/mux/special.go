package mux

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"anicli-tui/internal/transfer"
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

// aside reports whether the file is one of the specials that each release may
// number in its way: "S00E01" in one is "OVA" in another, or "10.5" in one that
// puts it after the episode that it follows.
func (f *file) aside() bool {
	return f.key.kind == "ova" || f.key.kind == "sp" || f.key.kind == "" && strings.Contains(f.key.ep, ".")
}

// lone finds the special of s that goes with the video v when each side has a
// single one, whatever they are called. That is a guess, as a 10.5 is often a
// recap: Analyze goes by the audio to tell.
func (s source) lone(v *file, videos []*file, r role) []*file {
	if !v.aside() || slices.ContainsFunc(videos, func(o *file) bool { return o != v && (o.aside() || o.special()) }) {
		return nil
	}
	var found []*file
	for _, f := range s.files {
		switch {
		case !f.aside() && !f.special():
			continue
		case !f.aside(), len(found) > 0 && (f.key.ep != found[0].key.ep || f.key.kind != found[0].key.kind || f.show != found[0].show):
			return nil
		}
		found = append(found, f)
	}
	stated := map[int]bool{v.key.season: true}
	for _, f := range found {
		stated[f.key.season] = true
	}
	for _, side := range []count{r.counts.videos, r.counts.files} {
		for season := range side.spans {
			stated[season] = true
		}
	}
	delete(stated, 0)
	if len(found) == 0 || len(stated) > 1 {
		return nil
	}
	if found = oneOf(found, v); len(found) > 1 && !found[0].bareSubtitle() {
		return nil
	}
	return found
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

// showIn is the name of the anime in that of a file, without spaces: "91days".
// It is empty where the name only tells the episode.
func showIn(name string) string {
	video := transfer.IsVideoFile(name)
	name = strings.TrimSuffix(name, path.Ext(name))
	if !video {
		name, _ = splitLangSuffix(name) // "ep05.pt-BR.srt"
	}
	name = strings.ReplaceAll(name, "_", " ")
	if !strings.ContainsRune(name, ' ') {
		name = strings.ReplaceAll(name, ".", " ")
	}
	name = reTech.ReplaceAllString(reBrackets.ReplaceAllString(name, " "), " ")
	name = strings.TrimRight(strings.Join(strings.Fields(name), " "), " -.")
	for _, re := range []*regexp.Regexp{reSxE, reNxM, reCreditless, reEpWord, reEpDash, reEpTrail} {
		if at := re.FindStringIndex(name); at != nil {
			name = name[:at[0]]
			break
		}
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, reSeasonMark.ReplaceAllString(name, " "))
}

// sameShow leaves those of files that are named for the same anime as v, if
// there are any. A release may come with shorts of another name that begin again
// with 1: "91 Daze", next to the episodes of "91 Days".
func sameShow(files []*file, v *file) []*file {
	var out []*file
	for _, f := range files {
		if f.show == v.show {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return files
	}
	return out
}

// ofAnother reports whether another of the videos is called like f, when v, which
// has the same number, isn't.
func (f *file) ofAnother(v *file, videos []*file) bool {
	return f.show != v.show && slices.ContainsFunc(videos, func(o *file) bool {
		return o.key.season == v.key.season && o.key.ep == v.key.ep && o.key.kind == v.key.kind && o.show == f.show
	})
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
