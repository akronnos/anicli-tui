package compare

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/transfer"
)

// Summary says where a release is and how big: "Nyaa · 22.9 GiB · 139
// seeders · SeaDex: Best".
func (f Found) Summary() string {
	parts := []string{f.Site}
	if f.Size > 0 {
		parts = append(parts, transfer.FormatBytes(f.Size))
	}
	if f.Seeders != Unknown {
		parts = append(parts, fmt.Sprintf("%d seeders", f.Seeders))
	}
	switch {
	case f.Says != nil && f.For != "":
		parts = append(parts, i18n.F("%s for %s", f.Says, f.For))
	case f.Says != nil:
		parts = append(parts, f.Says.String())
	case f.SeaDex:
		parts = append(parts, "SeaDex")
	}
	switch {
	case f.Loose == 1:
		parts = append(parts, i18n.T("1 loose episode"))
	case f.Loose > 1:
		parts = append(parts, i18n.F("%d loose episodes, this is one", f.Loose))
	}
	return strings.Join(parts, " · ")
}

// VideoLine describes the video in short: "HEVC 1080p 10-bit".
func (s Source) VideoLine() string {
	if len(s.Info.Video) == 0 {
		return "—"
	}
	v := s.Info.Video[0]
	parts := []string{inspect.NormalizeVideoCodec(v.Codec)}
	if v.Height > 0 {
		parts = append(parts, fmt.Sprintf("%dp", v.Height))
	}
	if v.BitDepth > 8 {
		parts = append(parts, fmt.Sprintf("%d-bit", v.BitDepth))
	}
	if v.HDR {
		parts = append(parts, "HDR")
	}
	return strings.Join(parts, " ")
}

// AudioLine lists the audio tracks: "jpn Opus 2.0 · por AAC 2.0".
func (s Source) AudioLine() string {
	var parts []string
	for _, a := range s.Info.Audio {
		p := lang(a.Language) + " " + inspect.NormalizeAudioCodec(a.Codec)
		if ch := channels(a.Channels); ch != "" {
			p += " " + ch
		}
		parts = append(parts, p)
	}
	return joinCounted(parts)
}

// SubsLine lists the subtitle languages, with how many tracks each:
// "por ×2 · eng".
func (s Source) SubsLine() string {
	var parts []string
	for _, t := range s.Info.Subtitles {
		parts = append(parts, lang(t.Language))
	}
	return joinCounted(parts)
}

// Portuguese reports whether the release has Portuguese audio and subtitles.
func (s Source) Portuguese() (audio, subs bool) {
	for _, a := range s.Info.Audio {
		audio = audio || inspect.IsPortuguese(a.Language, a.Title)
	}
	for _, t := range s.Info.Subtitles {
		subs = subs || inspect.IsPortuguese(t.Language, t.Title)
	}
	return audio, subs
}

// videoScore is the part of the score about the picture alone.
func (s Source) videoScore() int {
	b := s.Info.Score.Breakdown
	return b.Resolution + b.CodecAndDepth + b.Bitrate
}

// OK reports whether the source was read.
func (s Source) OK() bool { return s.Err == "" && len(s.Info.Video) > 0 }

func lang(l string) string {
	if l = strings.TrimSpace(l); l == "" {
		return "und"
	}
	return l
}

func channels(n int) string {
	switch n {
	case 0:
		return ""
	case 1:
		return "1.0"
	case 2:
		return "2.0"
	case 6:
		return "5.1"
	case 8:
		return "7.1"
	}
	return fmt.Sprintf("%dch", n)
}

// joinCounted joins parts in order, a repeated one once with its count.
func joinCounted(parts []string) string {
	if len(parts) == 0 {
		return "—"
	}
	var order []string
	count := make(map[string]int)
	for _, p := range parts {
		if count[p] == 0 {
			order = append(order, p)
		}
		count[p]++
	}
	for i, p := range order {
		if n := count[p]; n > 1 {
			order[i] = fmt.Sprintf("%s ×%d", p, n)
		}
	}
	return strings.Join(order, " · ")
}

// Minutes is how long the episode read lasts, rounded; 0 when unknown.
func (s Source) Minutes() int { return int(math.Round(s.Info.DurationSec / 60)) }

// sameCut reports whether two sources may be the same edition, by how long
// their episodes last. Discs and streams of one edition differ by seconds, or
// by a preview or a sponsor card. A director's cut that joins episodes, or a
// recap film, is far off.
func sameCut(a, b Source) bool {
	x, y := a.Info.DurationSec, b.Info.DurationSec
	return x <= 0 || y <= 0 || math.Abs(x-y) <= max(90, 0.12*max(x, y))
}

// Reference is the source the others are compared with, the first one read:
// what the comparison was opened on. It is -1 when none was.
func Reference(sources []Source) int { return slices.IndexFunc(sources, Source.OK) }

// sameSeason reports whether two sources may have the same episodes. Only what
// is of one target is known to be of different seasons.
func sameSeason(a, b Source) bool {
	return a.Target != b.Target || len(a.seasons) == 0 || len(b.seasons) == 0 ||
		slices.ContainsFunc(a.seasons, func(s int) bool { return slices.Contains(b.seasons, s) })
}

func together(a, b Source) bool { return sameSeason(a, b) && sameCut(a, b) }

// OtherEdition reports whether sources[i] is another edition than the
// reference, or another season: its episodes don't line up with it, so nothing
// merges.
func OtherEdition(sources []Source, i int) bool {
	ref := Reference(sources)
	return ref >= 0 && sources[i].OK() && !together(sources[ref], sources[i])
}

// EditionNote says how sources[i] differs from the reference, "" when it is
// the same edition.
func EditionNote(sources []Source, i int) string {
	if !OtherEdition(sources, i) {
		return ""
	}
	ref := Reference(sources)
	if !sameSeason(sources[ref], sources[i]) {
		return i18n.F("Other episodes than %d", ref+1)
	}
	return i18n.F("Another edition: episodes of %d min, those of %d have %d", sources[i].Minutes(), ref+1, sources[ref].Minutes())
}

// Best is the source with the highest score among those of the reference's
// edition, -1 with fewer than two of them.
func Best(sources []Source) int {
	best, read := -1, 0
	for i, s := range sources {
		if !s.OK() || OtherEdition(sources, i) {
			continue
		}
		read++
		if best < 0 || s.Info.Score.Total > sources[best].Info.Score.Total {
			best = i
		}
	}
	if read < 2 {
		return -1
	}
	return best
}

// Pick says which source a merge would take each thing from, by index; -1
// is none: the video's source keeps its own.
type Pick struct {
	Video int `json:"video"`
	Audio int `json:"audio"`
	Subs  int `json:"subs"`

	// What has the episodes that these lack: a special, in a folder of its own.
	MoreVideo []int `json:"more_video,omitempty"`
	MoreAudio []int `json:"more_audio,omitempty"`
	MoreSubs  []int `json:"more_subs,omitempty"`
}

// VideoFrom, AudioFrom and SubsFrom are all the sources that each comes from.
func (p Pick) VideoFrom() []int { return allOf(p.Video, p.MoreVideo) }
func (p Pick) AudioFrom() []int { return allOf(p.Audio, p.MoreAudio) }
func (p Pick) SubsFrom() []int  { return allOf(p.Subs, p.MoreSubs) }

func allOf(first int, more []int) []int {
	if first < 0 {
		return nil
	}
	return append([]int{first}, more...)
}

func noPick() Pick { return Pick{Video: -1, Audio: -1, Subs: -1} }

// Suggest picks the best picture of each episode, then Portuguese audio and
// subtitles from another source when the picture's lacks them, the best scored
// first.
// Only sources of one edition go together: the reference's, or another one
// when nothing else is of the reference's. All are -1 when there is nothing
// to merge.
func Suggest(sources []Source) Pick {
	for _, group := range editions(sources) {
		if len(group) > 1 {
			return suggest(sources, group)
		}
	}
	return noPick()
}

// Nothing says why Suggest found nothing to merge, "" when it did or when
// there is nothing to compare yet.
func Nothing(sources []Source) string {
	groups := editions(sources)
	switch {
	case Suggest(sources).Video >= 0:
		return ""
	case slices.ContainsFunc(groups, func(g []int) bool { return len(g) > 1 }):
		return i18n.T("Nothing to merge: the one with the best video already has Portuguese audio and subtitles, or no other of the same edition has them.")
	case len(groups) > 1:
		return i18n.T("Nothing to merge: each source is of a different edition or season.")
	}
	return ""
}

// editions groups the sources read by edition, in order.
func editions(sources []Source) [][]int {
	var groups [][]int
	for i, s := range sources {
		if !s.OK() {
			continue
		}
		g := slices.IndexFunc(groups, func(g []int) bool { return together(sources[g[0]], s) })
		if g < 0 {
			groups = append(groups, []int{i})
		} else {
			groups[g] = append(groups[g], i)
		}
	}
	return groups
}

func suggest(sources []Source, group []int) Pick {
	best, videos := pictures(sources, group)
	for {
		if slices.Equal(videos, []int{best}) {
			return pick(sources, group, videos, false) // it is worth a merge even if the names don't tell
		}
		p := pick(sources, group, videos, true)
		// Those that would get nothing stay out of the merge.
		in := slices.DeleteFunc(slices.Clone(videos), func(v int) bool {
			at := slices.Index(videos, v)
			gets := func(from []int) bool {
				return from == nil || slices.ContainsFunc(from, func(i int) bool {
					c := sources[i].coversEach(these(sources, videos))
					return c != nil && c[at].Count() > 0
				})
			}
			return p.Video < 0 || !gets(p.AudioFrom()) || !gets(p.SubsFrom())
		})
		switch len(in) {
		case len(videos):
			return p
		case 0:
			in = []int{best}
		}
		videos = in
	}
}

// pictures are the sources with the best picture of each episode, of those that
// lack something and all of them the same, the one with the most episodes first.
// best is the one with the best picture of all. What SeaDex says goes before the
// score, which goes by the numbers of the file: people compared the pictures.
func pictures(sources []Source, group []int) (best int, videos []int) {
	better := func(a, b int) int {
		return cmp.Or(sources[a].preferred()-sources[b].preferred(), sources[b].videoScore()-sources[a].videoScore(), sources[b].Info.Score.Total-sources[a].Info.Score.Total)
	}
	best = slices.MinFunc(group, better)
	videos = []int{best}
	// Those of another season of the same folder are in no group with it.
	var others []int
	for i, s := range sources {
		if i != best && s.OK() && slices.ContainsFunc(group, func(j int) bool { return j != i && together(sources[j], s) }) {
			others = append(others, i)
		}
	}
	slices.SortStableFunc(others, better)
	told := settled(sources)
	for at, i := range others {
		// A better one may have its episodes and not be taken, for having others
		// that are better elsewhere: then these are as good as they get there.
		if !slices.ContainsFunc(append([]int{best}, others[:at]...), func(j int) bool { return !disjoint(told[i], told[j]) }) {
			videos = append(videos, i)
		}
	}
	lacking := slices.DeleteFunc(slices.Clone(videos), func(i int) bool { a, l := sources[i].Portuguese(); return a && l })
	if len(lacking) == 0 {
		return best, []int{best}
	}
	slices.SortStableFunc(lacking, func(a, b int) int { return sources[b].Count() - sources[a].Count() })
	audio, subs := sources[lacking[0]].Portuguese()
	return best, slices.DeleteFunc(lacking, func(i int) bool { a, l := sources[i].Portuguese(); return a != audio || l != subs })
}

// pick says where the audio and subtitles come from for the videos, all of which
// lack the same. sure leaves out what has none of their episodes, by the names.
func pick(sources []Source, group, videos []int, sure bool) Pick {
	p := noPick()
	audio, subs := sources[videos[0]].Portuguese()
	if !audio {
		p.Audio, p.MoreAudio = from(sources, group, videos, sure, func(s Source) bool { a, _ := s.Portuguese(); return a })
	}
	if !subs {
		p.Subs, p.MoreSubs = from(sources, group, videos, sure, func(s Source) bool { _, l := s.Portuguese(); return l })
	}
	if p.Audio < 0 && p.Subs < 0 {
		return noPick() // the best one has it all: nothing to merge
	}
	p.Video = videos[0]
	if len(videos) > 1 {
		p.MoreVideo = videos[1:]
	}
	return p
}

// these are the sources at some places.
func these(sources []Source, at []int) []Source {
	out := make([]Source, len(at))
	for i, n := range at {
		out[i] = sources[n]
	}
	return out
}

// from is the source of group, of those that have what is wanted, to take it
// from for the episodes of the videos: the best scored, leaving out those with few
// of them, or also those not known to have any when it has to be sure. more are the
// others, of any group, with the episodes that it lacks.
func from(sources []Source, group, videos []int, sure bool, has func(Source) bool) (first int, more []int) {
	first = -1
	covers := make([]Cover, len(sources))
	most := 0
	for i, s := range sources {
		if !slices.Contains(videos, i) && has(s) {
			covers[i] = s.Covers(these(sources, videos)...)
			if slices.Contains(group, i) {
				most = max(most, covers[i].Count())
			}
		}
	}
	for _, i := range group {
		if slices.Contains(videos, i) || !has(sources[i]) || covers[i] != nil && 2*covers[i].Count() < most || sure && covers[i].Count() == 0 {
			continue
		}
		if first < 0 || sources[i].Info.Score.Total > sources[first].Info.Score.Total {
			first = i
		}
	}
	if first < 0 || covers[first] == nil {
		return first, nil
	}
	got := slices.Clone(covers[first])
	for {
		best, adds := -1, 0
		for i, c := range covers {
			if n := c.Count(); n > adds && !c.meets(got) && slices.ContainsFunc(videos, func(v int) bool { return Fits(sources[v], sources[first], sources[i]) }) {
				best, adds = i, n
			}
		}
		if best < 0 {
			return first, more
		}
		more = append(more, best)
		for e, has := range covers[best] {
			got[e] = got[e] || has
		}
	}
}

// Cover tells which of the episodes of some videos a source has.
type Cover []bool

// Count is how many it has.
func (c Cover) Count() int {
	n := 0
	for _, has := range c {
		if has {
			n++
		}
	}
	return n
}

// meets reports whether both have some episode: it would get the tracks of both.
func (c Cover) meets(o Cover) bool {
	for i := range c {
		if c[i] && o[i] {
			return true
		}
	}
	return false
}

// Covers tells which of the regular episodes of the sources that a video comes
// from, or of all the videos of one that has none, s has too, by the names of the
// files, as a merge of them all matches them. It is nil when the files of any
// aren't known.
func (s Source) Covers(videos ...Source) Cover {
	return slices.Concat(s.coversEach(videos)...)
}

// coversEach is Covers for each of the videos.
func (s Source) coversEach(videos []Source) []Cover {
	var names mux.Names
	all := make([]parsed, len(videos))
	for i, v := range videos {
		if len(s.Files) == 0 || len(v.Files) == 0 {
			return nil
		}
		all[i] = v.parsed()
		names = append(names, all[i].names...)
	}
	has := mux.Has(names, s.parsed().names)
	out := make([]Cover, len(videos))
	for i, v := range all {
		var mine Cover
		mine, has = has[:len(v.clips)], has[len(v.clips):]
		eps := regular(v.clips)
		if len(eps) == 0 {
			out[i] = mine
			continue
		}
		for _, at := range eps {
			out[i] = append(out[i], mine[at])
		}
	}
	return out
}

// settled are the sources with the seasons of those that state none, where another
// of them tells: "Stone Wars", next to a release of the first and the second.
func settled(sources []Source) []Source {
	out := slices.Clone(sources)
	for i, s := range sources {
		if !s.OK() || len(s.Files) == 0 {
			continue
		}
		p := s.parsed()
		for j, o := range sources {
			if j == i || !o.OK() || len(o.Files) == 0 {
				continue
			}
			if names, told := p.names.SeasonsBy(o.parsed().names); told {
				p.names = names
				break
			}
		}
		out[i].read = &p
	}
	return out
}

// Apart reports whether sources[i] and sources[j] are known to have no episode in
// common, so that one can complete the other. The rest may tell.
func Apart(sources []Source, i, j int) bool {
	told := settled(sources)
	return !sameSeason(told[i], told[j]) || disjoint(told[i], told[j])
}

// disjoint is Apart by the names of the files of the two alone, openings and such
// aside. Two seasons that both begin with 1 may not look it.
func disjoint(a, b Source) bool {
	if len(a.Files) == 0 || len(b.Files) == 0 {
		return false
	}
	x, y := a.parsed(), b.parsed()
	if len(x.clips) == 1 && len(y.clips) == 1 { // a merge would take two loose episodes for the same
		if r, o := x.clips[0], y.clips[0]; len(regular(x.clips)) > 0 && len(regular(y.clips)) > 0 && r.ep != o.ep && r.season == o.season {
			return true
		}
	}
	none := func(of, in parsed) bool {
		for i, has := range mux.Has(of.names, in.names) {
			if has && !of.clips[i].extra {
				return false
			}
		}
		return true
	}
	return none(x, y) && none(y, x)
}

// Fits reports whether s goes with the video, alone or completing what is taken
// from other: the special in another folder of the same anime may last less than
// the episodes, and it is no other edition for that.
func Fits(video, other, s Source) bool {
	return together(video, s) || together(video, other) && !sameSeason(other, s) && sameSeason(video, s)
}
