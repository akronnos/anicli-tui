package mux

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
)

// lack is what the Optional sources of a job don't have, of what was asked.
type lack struct {
	kind  transfer.MuxTrackKind
	langs string // "por/eng"; empty when any would do
	why   string
	none  bool // the video has nothing of that kind either, which a note of the job says
}

// Lack is something that the sources were asked for and that episodes can do
// without, as with a preset that is used for every anime. Most have no dub, so
// that nobody has it is no warning. That only some lack it may be: there may be
// something wrong with their files.
type Lack struct {
	Jobs []int // the episodes without it, as positions in Plan.Jobs
	Of   int   // how many were looked at

	lack
}

// Everywhere reports whether no episode has it.
func (l Lack) Everywhere() bool { return len(l.Jobs) == l.Of }

// Tell says it in a sentence. which names the episodes without it.
func (l Lack) Tell(which string) string {
	what := trackIn(l.kind, l.langs)
	if l.Everywhere() {
		return i18n.F("no %s to add: the video's own stays", what)
	}
	return i18n.F("%d of %d episodes have %s to add. Missing in: %s", l.Of-len(l.Jobs), l.Of, what, which)
}

// trackIn names a kind of track in some languages: "audio in por".
func trackIn(kind transfer.MuxTrackKind, langs string) string {
	name := i18n.T("audio")
	if kind == transfer.MuxSubtitle {
		name = i18n.T("subtitles")
	}
	if langs == "" {
		return name
	}
	return i18n.F("%s in %s", name, langs)
}

// wontHave adds to why a track is missing what that means for the result.
func wontHave(why error, kind transfer.MuxTrackKind, langs []string) string {
	return i18n.F("%v. The merged file won't have %s", why, trackIn(kind, strings.Join(langs, "/")))
}

// Lacks tells, over all the episodes that were read, what the sources don't
// have of what was asked for.
func (p *Plan) Lacks() []Lack {
	if !slices.ContainsFunc(p.Jobs, func(j *Job) bool { return j.Err == nil }) {
		return nil // nothing goes in, and each says why
	}
	var out []Lack
	var read []int
	for i, j := range p.Jobs {
		if j.read != nil || j.info == nil {
			continue
		}
		read = append(read, i)
		for _, l := range j.lacks {
			at := slices.IndexFunc(out, func(o Lack) bool { return o.kind == l.kind && o.langs == l.langs })
			if at < 0 {
				at = len(out)
				out = append(out, Lack{lack: l})
			}
			out[at].Jobs = append(out[at].Jobs, i)
		}
	}
	for i := range out {
		out[i].Of = len(read)
	}
	out = slices.DeleteFunc(out, func(l Lack) bool { // then nothing of the video's own stays
		return l.Everywhere() && !slices.ContainsFunc(l.Jobs, func(i int) bool {
			return !slices.ContainsFunc(p.Jobs[i].lacks, func(o lack) bool { return o.kind == l.kind && o.none })
		})
	})
	for kind, src := range []TrackSource{transfer.MuxAudio: p.opts.Audio, transfer.MuxSubtitle: p.opts.Subs} {
		files := p.audio.files()
		if transfer.MuxTrackKind(kind) == transfer.MuxSubtitle {
			files = p.subs.files()
		}
		if len(read) > 0 && src.Optional && len(src.Targets) > 0 && len(files) == 0 && p.choice.kinds[kind] == nil { // only loose subtitles, say
			out = append(out, Lack{Jobs: read, Of: len(read), lack: lack{kind: transfer.MuxTrackKind(kind), langs: strings.Join(normLangs(src.Langs), "/")}})
		}
	}
	return out
}

// Lacks tells what the sources of this episode don't have, and what they do.
func (j *Job) Lacks() []string {
	var out []string
	for _, l := range j.lacks {
		out = append(out, l.why)
	}
	return out
}

// Episodes names some of Jobs, by their positions: "S01E01, S01E05–S01E12".
func (p *Plan) Episodes(jobs []int) string {
	name := func(i int) string {
		v := p.Jobs[i].pair.video
		return nonEmpty(v.key.String(), path.Base(v.name()))
	}
	var out []string
	for i := 0; i < len(jobs); {
		k := i
		for k+1 < len(jobs) && jobs[k+1] == jobs[k]+1 {
			k++
		}
		if s := name(jobs[i]); k == i {
			out = append(out, s)
		} else {
			out = append(out, fmt.Sprintf("%s–%s", s, name(jobs[k])))
		}
		i = k + 1
	}
	return strings.Join(out, ", ")
}
