package mux

import (
	"context"
	"maps"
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
}

// ok reports whether delay can be trusted.
func (m measured) ok() bool { return m.err == nil && m.res.Measured() }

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
				Ref:    avsync.Track{Src: j.pair.video.src, Index: ri, Duration: vinfo.DurationSec},
				Other:  avsync.Track{Src: f.src, Index: oi, Duration: info.DurationSec},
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
		}
		j.synced[f] = m
	}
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
// measuring; synced tells which.
func (j *Job) syncDelay(t foundTrack, src TrackSource) (d time.Duration, synced bool) {
	if t.id.Source > 0 && len(src.Delays) == 0 {
		if m, ok := j.synced[t.from]; ok && m.ok() {
			return m.delay, true
		}
	}
	return src.delay(t.id.Source), false
}

// checkSync notes what measuring f found, the first time a track of f is
// taken. It reports whether the sync held all through, so a difference in
// length says nothing more.
func (b *specBuilder) checkSync(f *file) (held bool) {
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

// DifferentCut says why the sync of a source changes partway through, when
// it does: no single delay puts it in step. The merge then uses the delay of
// the part before the change.
func (j *Job) DifferentCut() string { return j.cut }

// Sync describes the delays measured from the audio for the tracks taken,
// like "+1.25 s" or "audio +1.25 s · subtitle same as the video"; empty when
// none was.
func (j *Job) Sync() string {
	var parts []string
	seen := make(map[transfer.MuxTrackKind]map[time.Duration]bool)
	var kinds []transfer.MuxTrackKind
	for i, t := range j.tracks {
		if !t.synced || i >= len(j.spec.Tracks) {
			continue
		}
		d := j.spec.Inputs[j.spec.Tracks[i].Input].Delay
		if seen[t.kind] == nil {
			seen[t.kind] = make(map[time.Duration]bool)
			kinds = append(kinds, t.kind)
		}
		seen[t.kind][d] = true
	}
	describe := func(ds map[time.Duration]bool) string {
		var out []string
		for _, d := range slices.Sorted(maps.Keys(ds)) {
			if d == 0 {
				out = append(out, i18n.T("same as the video"))
			} else {
				out = append(out, avsync.Seconds(d.Seconds()))
			}
		}
		return strings.Join(out, ", ")
	}
	all := make(map[time.Duration]bool)
	for _, k := range kinds {
		for d := range seen[k] {
			all[d] = true
		}
	}
	out := describe(all)
	if len(all) > 1 {
		for _, k := range kinds {
			parts = append(parts, kindName(k)+" "+describe(seen[k]))
		}
		out = strings.Join(parts, " · ")
	}
	if out != "" && j.cut != "" {
		out += i18n.T(" (up to the change)")
	}
	return out
}
