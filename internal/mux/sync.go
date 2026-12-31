package mux

import (
	"cmp"
	"context"
	"math"
	"path"
	"slices"
	"strings"
	"time"

	"anicli-tui/internal/avsync"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/transfer"
)

// syncSlack is how small a measured delay goes unapplied: well under what
// anyone notices, and what encoders alone shift a track by.
const syncSlack = 10 * time.Millisecond

// measured is what comparing a source's audio with the video's found.
type measured struct {
	res   avsync.Result
	err   error
	shift float64       // seconds the clocks of the two files differ by in the merge
	delay time.Duration // what the merge plays the source's tracks later by

	// Of a source cut differently, what the merge plays and when.
	parts      []transfer.MuxPart
	videoAudio int     // the video's track that it was compared with
	videoStart float64 // where in the merge the video begins
}

// ok reports whether delay can be trusted.
func (m measured) ok() bool { return m.err == nil && m.res.Measured() }

// alike reports whether the two are the same episode, for all that the audio
// tells of one that lasts so many seconds. Different ones may have the opening
// and the ending in common, at the same places, but not what lies between them.
func (m measured) alike(lasts float64) bool {
	c := m.res.Change
	return len(m.res.Points) > 1 && (c == nil || c.Gradual || len(m.res.Sections) > 0) &&
		slices.ContainsFunc(m.res.Points, func(p avsync.Point) bool { return p.At > lasts/4 && p.At < lasts*3/4 })
}

// dropUnlike takes apart what was guessed to be the same but doesn't sound so: the
// specials, as each side has a single one, and the seasons, by most of their
// episodes, as one of them may be cut differently. It reports whether there were
// any.
func (p *Plan) dropUnlike() bool {
	var unlike []Match
	seasons := make(map[*seasonGuess]int) // how many more episodes sound alike than not
	for _, j := range p.Jobs {
		for _, f := range j.pair.guessed {
			m, ok := j.synced[f]
			if !ok || m.err != nil {
				continue
			}
			alike := m.alike(j.info[j.pair.video].DurationSec)
			switch g := guessedSeason(j.pair.video, f); {
			case g != nil && alike:
				seasons[g]++
			case g != nil:
				seasons[g]--
			case !alike:
				unlike = append(unlike, Match{j.ID(), f.id()})
			}
		}
	}
	wrong := false
	for g, more := range seasons {
		if more < 0 {
			g.notSo(slices.Concat(p.videos, p.sourceFiles()))
			wrong = true
		}
	}
	if len(unlike) == 0 && !wrong {
		return false
	}
	p.audio.unlike = append(p.audio.unlike, unlike...)
	p.subs.unlike = append(p.subs.unlike, unlike...)
	p.pair()
	return true
}

// clockBase is how much of a file's own clock the merge takes off: MPEG-TS
// clocks start anywhere, so they are moved to 0.
func clockBase(f *file, info inspect.VideoInfo) float64 {
	switch strings.ToLower(path.Ext(f.name())) {
	case ".ts", ".m2ts", ".mts", ".mpg", ".mpeg":
		return info.StartSec
	}
	return 0
}

// syncFiles lists the job's sources whose delay is to be measured: those
// with audio, of roles given no delay.
func (j *Job) syncFiles(opts Options) []*file {
	if !opts.Sync {
		return nil
	}
	var out []*file
	for _, r := range []struct {
		files []sourced
		src   TrackSource
	}{{j.pair.audio, opts.Audio}, {j.pair.subs, opts.Subs}} {
		if len(r.src.Delays) > 0 {
			continue
		}
		for _, f := range r.files {
			if f.file != j.pair.video && !slices.Contains(out, f.file) && len(j.info[f.file].Audio) > 0 {
				out = append(out, f.file)
			}
		}
	}
	return out
}

// measure compares the audio of each source in syncFiles with the video's.
func (j *Job) measure(ctx context.Context, opts Options) {
	j.synced = make(map[*file]measured)
	files := j.syncFiles(opts)
	if len(files) == 0 {
		return
	}
	ffmpeg, err := transfer.ResolveFFmpeg(opts.FFmpegBin)
	vinfo := j.info[j.pair.video]
	if err == nil && len(vinfo.Audio) == 0 {
		err = i18n.Error("the video has no audio to compare with")
	}
	for _, f := range files {
		if ctx.Err() != nil {
			return
		}
		m := measured{err: err}
		if err == nil {
			info := j.info[f]
			ri, oi := comparable(vinfo.Audio, info.Audio)
			m.res, m.err = avsync.Measure(ctx, avsync.Options{
				FFmpeg: ffmpeg,
				Ref:    avsync.Track{Src: j.pair.video.src, Index: ri, Duration: vinfo.DurationSec, Within: j.pair.video.within},
				Other:  avsync.Track{Src: f.src, Index: oi, Duration: info.DurationSec, Within: f.within},
			})
			// The measurement counts from each file's start; the merge keeps
			// their clocks, but for MPEG-TS.
			m.shift = (vinfo.StartSec - clockBase(j.pair.video, vinfo)) - (info.StartSec - clockBase(f, info))
		}
		if ctx.Err() != nil {
			return
		}
		if m.ok() {
			d := time.Duration(math.Round((m.res.Delay+m.shift)*1000)) * time.Millisecond
			if d.Abs() >= syncSlack {
				m.delay = d
			}
			if len(m.res.Sections) > 0 {
				m.videoStart = vinfo.StartSec - clockBase(j.pair.video, vinfo)
				m.videoAudio, _ = comparable(vinfo.Audio, j.info[f].Audio)
				m.parts = m.inParts(vinfo.DurationSec, j.info[f].DurationSec)
			}
		}
		j.synced[f] = m
	}
}

// leastFill is how short, in seconds, something that a source lacks is left
// silent.
const leastFill = 0.1

// inParts lays the sections of a source out in the merge. video and source are
// how long the two last. What the source lacks is filled by the video.
func (m measured) inParts(video, source float64) []transfer.MuxPart {
	var out []transfer.MuxPart
	end := 0.0 // of the part before
	fill := func(to float64) {
		if to-max(end, m.videoStart) >= leastFill {
			out = append(out, transfer.MuxPart{Start: end, End: to, Video: true})
			end = to
		}
	}
	total := m.videoStart + video
	for i, s := range m.res.Sections {
		later := s.Delay + m.shift
		sourceStart := m.videoStart - m.shift // where in its own clock it begins
		from := max(m.videoStart+s.Start, sourceStart+later)
		to := min(m.videoStart+s.End, sourceStart+source+later, total)
		if to-from < leastFill {
			continue
		}
		fill(from)
		if i == len(m.res.Sections)-1 && total-to < 1 {
			to = total // the last moment is silence
		}
		out = append(out, transfer.MuxPart{Start: end, End: to, Later: later})
		end = to
	}
	fill(total)
	return out
}

// comparable picks an audio track of each side to compare: Japanese if both
// have it, else a language both have, else each one's default. A dub keeps
// the music and effects of the original, so any pair can match.
func comparable(ref, other []inspect.AudioStream) (int, int) {
	lang := func(tracks []inspect.AudioStream, l string) int {
		return slices.IndexFunc(tracks, func(a inspect.AudioStream) bool { return normLang(a.Language) == l })
	}
	for _, l := range []string{"jpn"} {
		if r, o := lang(ref, l), lang(other, l); r >= 0 && o >= 0 {
			return r, o
		}
	}
	for r, a := range ref {
		if l := normLang(a.Language); l != "" {
			if o := lang(other, l); o >= 0 {
				return r, o
			}
		}
	}
	main := func(tracks []inspect.AudioStream) int {
		return max(0, slices.IndexFunc(tracks, func(a inspect.AudioStream) bool { return a.Default }))
	}
	return main(ref), main(other)
}

// syncDelay returns the delay to play t's tracks with, from src's or from
// measuring; synced tells which. With parts, each of them has its own.
func (j *Job) syncDelay(t foundTrack, src TrackSource) (d time.Duration, parts, synced bool) {
	if t.id.Source > 0 && len(src.Delays) == 0 {
		if m, ok := j.synced[t.from]; ok && m.ok() {
			return m.delay, len(m.parts) > 0, true
		}
	}
	return src.delay(t.id.Source), false, false
}

// checkSync notes what measuring f found, the first time a track of f is
// taken. It reports whether the sync held all through, so a difference in
// length says nothing more.
func (b *specBuilder) checkSync(kind transfer.MuxTrackKind, f *file) (held bool) {
	j := b.job
	m, ok := j.synced[f]
	if !ok {
		return false
	}
	name := f.name()
	switch {
	case m.err != nil:
		j.note(i18n.F("couldn't measure the sync of %s: %v. It goes in without a delay", name, m.err))
	case !m.res.Measured():
		j.note(i18n.F("couldn't measure the sync of %s: its audio didn't match the video's anywhere. It goes in without a delay", name))
	case len(m.parts) > 0:
		j.remark(m.describeParts(name))
		if kind == transfer.MuxAudio && slices.ContainsFunc(m.parts, func(p transfer.MuxPart) bool { return p.Video }) {
			j.remark(i18n.T("the video's own audio plays where the source has nothing"))
		}
		return true
	case m.res.Change != nil:
		c := m.res.Change
		var why string
		if c.Gradual {
			first, last := m.res.Points[0], m.res.Points[len(m.res.Points)-1]
			why = i18n.F("the sync of %s drifts (%s at %s, %s at %s): its speed is another",
				name, avsync.Seconds(first.Delay+m.shift), avsync.Clock(first.At), avsync.Seconds(last.Delay+m.shift), avsync.Clock(last.At))
		} else {
			why = i18n.F("the sync of %s changes between %s and %s (from %s to %s): they were cut differently",
				name, avsync.Clock(c.After), avsync.Clock(c.Before), avsync.Seconds(c.From+m.shift), avsync.Seconds(c.To+m.shift))
			if c.Again {
				why += i18n.T(", and changes again later")
			}
		}
		if j.cut == "" {
			j.cut = why
		}
		j.note(why)
	case len(m.res.Points) == 1:
		j.note(i18n.F("the sync of %s matched at a single point (at %s): check it", name, avsync.Clock(m.res.Points[0].At)))
	default:
		return true
	}
	return false
}

// describeParts tells what the merge does about a source cut differently.
func (m measured) describeParts(name string) string {
	var what []string
	for i, p := range m.parts {
		at := avsync.Clock(p.Start)
		if p.Video {
			what = append(what, i18n.F("at %s it lacks %s", at, avsync.Length(p.End-p.Start)))
		} else if i > 0 && !m.parts[i-1].Video && m.parts[i-1].Later > p.Later {
			what = append(what, i18n.F("at %s it has %s more, which are cut out", at, avsync.Length(m.parts[i-1].Later-p.Later)))
		} else if i > 0 && !m.parts[i-1].Video { // too short to fill
			what = append(what, i18n.F("at %s it lacks %s", at, avsync.Length(p.Later-m.parts[i-1].Later)))
		}
	}
	return i18n.F("%s was cut differently, and is put in step part by part: %s", name, strings.Join(what, "; "))
}

// DifferentCut says why the sync of a source changes partway through, when
// it does: no single delay puts it in step. The merge then uses the delay of
// the part before the change.
func (j *Job) DifferentCut() string { return j.cut }

// Sync describes the delays measured from the audio for the tracks taken,
// like "+1.25 s" or "audio +1.25 s · subtitle same as the video"; empty when
// none was.
func (j *Job) Sync() string {
	seen := make(map[transfer.MuxTrackKind][]transfer.MuxInput)
	var kinds []transfer.MuxTrackKind
	var all []transfer.MuxInput
	for i, t := range j.tracks {
		if !t.synced || i >= len(j.spec.Tracks) {
			continue
		}
		in := j.spec.Inputs[j.spec.Tracks[i].Input]
		if seen[t.kind] == nil {
			kinds = append(kinds, t.kind)
		}
		seen[t.kind] = append(seen[t.kind], in)
		all = append(all, in)
	}
	describe := func(ins []transfer.MuxInput) []string {
		var out []string
		for _, in := range slices.SortedStableFunc(slices.Values(ins), func(a, b transfer.MuxInput) int { return cmp.Compare(a.Delay, b.Delay) }) {
			if s := describeSync(in); !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
		return out
	}
	texts := describe(all)
	out := strings.Join(texts, ", ")
	if len(texts) > 1 {
		var parts []string
		for _, k := range kinds {
			parts = append(parts, kindName(k)+" "+strings.Join(describe(seen[k]), ", "))
		}
		out = strings.Join(parts, " · ")
	}
	if out != "" && j.cut != "" {
		out += i18n.T(" (up to the change)")
	}
	return out
}

// describeSync tells how much later than the video in plays, for each of its
// parts when it has some.
func describeSync(in transfer.MuxInput) string {
	delay := func(sec float64) string {
		if math.Abs(sec) < syncSlack.Seconds() {
			return i18n.T("same as the video")
		}
		return avsync.Seconds(sec)
	}
	if len(in.Parts) == 0 {
		return delay(in.Delay.Seconds())
	}
	var out []string
	for i, p := range in.Parts {
		switch {
		case p.Video:
		case i == 0:
			out = append(out, delay(p.Later))
		default:
			out = append(out, i18n.F("%s from %s on", delay(p.Later), avsync.Clock(p.Start)))
		}
	}
	return strings.Join(out, ", ")
}
