package mux

import (
	"context"
	"fmt"
	"math"
	"path"
	"slices"
	"strings"
	"time"

	"anicli-tui/internal/inspect"
	"anicli-tui/internal/transfer"
)

// track is one audio or subtitle track of a source file.
type track struct {
	index   int // among the file's tracks of its kind
	lang    string
	relabel bool // the file's own tag does not say lang
	title   string
	codec   string
	channel int
	def     bool
	forced  bool
}

func audioTracks(info inspect.VideoInfo) []track {
	out := make([]track, 0, len(info.Audio))
	for i, a := range info.Audio {
		out = append(out, track{index: i, lang: normLang(a.Language), title: a.Title, codec: a.Codec, channel: a.Channels, def: a.Default, forced: a.Forced})
	}
	return out
}

func subtitleTracks(info inspect.VideoInfo) []track {
	out := make([]track, 0, len(info.Subtitles))
	for i, s := range info.Subtitles {
		out = append(out, track{index: i, lang: normLang(s.Language), title: s.Title, codec: s.Codec, def: s.Default, forced: s.Forced})
	}
	return out
}

func tracksOf(kind transfer.MuxTrackKind, info inspect.VideoInfo) []track {
	if kind == transfer.MuxSubtitle {
		return subtitleTracks(info)
	}
	return audioTracks(info)
}

func kindName(kind transfer.MuxTrackKind) string {
	if kind == transfer.MuxSubtitle {
		return "legenda"
	}
	return "áudio"
}

// describe fills in what f's name tells.
func (f *file) describe() {
	f.key = parseEpisode(f.item.Path)
	if name := f.name(); !transfer.IsVideoFile(name) {
		f.standalone = true
		_, f.nameLang = splitLangSuffix(strings.TrimSuffix(name, path.Ext(name)))
	}
}

// choose picks the tracks of f in langs, in the order langs lists them, or
// all of them when langs is empty. A track without a language is only taken
// when it is the only one, as there is nothing else it could be; note then
// says so. have lists the languages on offer when nothing fits.
func (f *file) choose(all []track, langs []string) (sel []track, note string, have []string) {
	for i := range all {
		if all[i].lang == "" && f.nameLang != "" {
			all[i].lang, all[i].relabel = f.nameLang, true
		}
	}
	if len(langs) == 0 {
		return all, "", nil
	}
	for _, l := range langs {
		for _, t := range all {
			if t.lang == l {
				sel = append(sel, t)
			}
		}
	}
	if len(sel) > 0 {
		return sel, "", nil
	}
	if len(all) == 1 && all[0].lang == "" {
		t := all[0]
		if len(langs) == 1 {
			t.lang, t.relabel = langs[0], true
		}
		if !f.standalone {
			note = fmt.Sprintf("a única faixa de %s não informa o idioma; usada como %s", f.name(), strings.Join(langs, "/"))
		}
		return []track{t}, note, nil
	}
	for _, t := range all {
		l := t.lang
		if l == "" {
			l = "sem idioma"
		}
		if !slices.Contains(have, l) {
			have = append(have, l)
		}
	}
	return nil, "", have
}

// durationSlack is how far apart two cuts of one episode can end without a
// warning. Encodes of the same cut end within a second of each other.
const durationSlack = 2.0

// analyze probes the job's sources and chooses the tracks to merge.
func (j *Job) analyze(ctx context.Context, opts Options) error {
	vinfo, err := j.pair.video.probe(ctx)
	if err != nil {
		return fmt.Errorf("ler %s: %w", j.pair.video.name(), err)
	}
	if len(vinfo.Video) == 0 {
		return fmt.Errorf("%s não tem faixa de vídeo", j.pair.video.name())
	}
	b := specBuilder{job: j, inputs: make(map[inputKey]int)}
	b.spec.DurationSec = vinfo.DurationSec
	b.input(j.pair.video, vinfo, 0)
	j.video = vinfo

	var audio []*file
	if j.pair.audio != nil {
		audio = []*file{j.pair.audio}
	}
	if err := b.add(ctx, transfer.MuxAudio, audio, opts.Audio, vinfo); err != nil {
		return err
	}
	if err := b.add(ctx, transfer.MuxSubtitle, j.pair.subs, opts.Subs, vinfo); err != nil {
		return err
	}
	j.spec = b.spec
	return nil
}

type inputKey struct {
	f     *file
	delay time.Duration
}

type specBuilder struct {
	job    *Job
	spec   transfer.MuxSpec
	inputs map[inputKey]int
}

// input returns the position of f, delayed by delay, among the inputs,
// adding it when it is new: audio and subtitles from one file share it.
func (b *specBuilder) input(f *file, info inspect.VideoInfo, delay time.Duration) int {
	k := inputKey{f, delay}
	if i, ok := b.inputs[k]; ok {
		return i
	}
	in := transfer.MuxInput{Src: f.src, Name: f.name(), Delay: delay}
	switch strings.ToLower(path.Ext(f.name())) {
	case ".ts", ".m2ts", ".mts", ".mpg", ".mpeg":
		in.StartSec = info.StartSec
	}
	b.spec.Inputs = append(b.spec.Inputs, in)
	b.inputs[k] = len(b.spec.Inputs) - 1
	return b.inputs[k]
}

func (b *specBuilder) attach(input int) {
	if !slices.Contains(b.spec.Attachments, input) {
		b.spec.Attachments = append(b.spec.Attachments, input)
	}
}

// add appends the tracks of one kind: those of files, or the video's own
// when files is empty, with src.Langs choosing among them.
func (b *specBuilder) add(ctx context.Context, kind transfer.MuxTrackKind, files []*file, src TrackSource, vinfo inspect.VideoInfo) error {
	j := b.job
	own := tracksOf(kind, vinfo)
	langs := normLangs(src.Langs)
	type chosen struct {
		track
		input int
		from  *file
	}
	var out []chosen

	if len(files) == 0 {
		sel, note, have := j.pair.video.choose(own, langs)
		if len(sel) == 0 && len(langs) > 0 {
			return missingLang(j.pair.video, kind, langs, have)
		}
		j.note(note)
		for _, t := range sel {
			out = append(out, chosen{t, 0, j.pair.video})
		}
		if kind == transfer.MuxSubtitle {
			b.attach(0)
		}
	} else {
		var lastErr error
		for _, f := range files {
			info, err := f.probe(ctx)
			if err != nil {
				return fmt.Errorf("ler %s: %w", f.name(), err)
			}
			sel, note, have := f.choose(tracksOf(kind, info), langs)
			if len(sel) == 0 {
				lastErr = missingLang(f, kind, langs, have)
				continue // another bare subtitle file may have the language
			}
			j.note(note)
			in := b.input(f, info, src.Delay)
			for _, t := range sel {
				out = append(out, chosen{t, in, f})
			}
			b.compareDurations(kind, f, info, vinfo)
			if kind == transfer.MuxSubtitle {
				if f.standalone {
					b.attach(0) // it brings no fonts: the video's are its best chance
				} else {
					b.attach(in)
				}
			}
		}
		if len(out) == 0 {
			return lastErr
		}
		if len(langs) > 0 {
			slices.SortStableFunc(out, func(a, c chosen) int {
				return slices.Index(langs, a.lang) - slices.Index(langs, c.lang)
			})
		}
	}

	external := len(out)
	if len(files) > 0 && src.Keep {
		for _, t := range own {
			out = append(out, chosen{t, 0, j.pair.video})
		}
		if kind == transfer.MuxSubtitle {
			b.attach(0)
		}
	}

	// Which track plays by default. Tracks left as the video had them keep
	// their flags; with new or fewer tracks, the source's own default wins
	// if it is among the first language's.
	setDefault := len(files) > 0 || len(langs) > 0
	def := -1
	for i, t := range out[:external] {
		if len(langs) > 0 && t.lang != out[0].lang {
			break
		}
		if t.def {
			def = i
			break
		}
		if def < 0 && !t.forced {
			def = i
		}
	}
	for i, t := range out {
		mt := transfer.MuxTrack{Kind: kind, Input: t.input, Index: t.index, Codec: t.codec, SetDefault: setDefault, Default: i == max(def, 0)}
		if t.relabel {
			mt.Language = t.lang
		}
		b.spec.Tracks = append(b.spec.Tracks, mt)
		j.tracks = append(j.tracks, trackLine{kind: kind, track: t.track, from: t.from})
	}
	return nil
}

func missingLang(f *file, kind transfer.MuxTrackKind, langs, have []string) error {
	if len(have) == 0 {
		return fmt.Errorf("%s não tem faixa de %s", f.name(), kindName(kind))
	}
	return fmt.Errorf("%s não tem %s em %s (tem: %s)", f.name(), kindName(kind), strings.Join(langs, "/"), strings.Join(have, ", "))
}

func (b *specBuilder) compareDurations(kind transfer.MuxTrackKind, f *file, info, vinfo inspect.VideoInfo) {
	v, s := vinfo.DurationSec, info.DurationSec
	if v <= 0 || s <= 0 {
		return
	}
	if f.standalone && kind == transfer.MuxSubtitle {
		if s > v+durationSlack {
			b.job.note(fmt.Sprintf("a legenda %s vai até %s, depois do fim do vídeo (%s): confira a sincronia", f.name(), clock(s), clock(v)))
		}
		return
	}
	if math.Abs(v-s) >= durationSlack {
		b.job.note(fmt.Sprintf("%s dura %s e o vídeo %s: confira a sincronia (cortes diferentes não se acertam só com atraso)", f.name(), clock(s), clock(v)))
	}
}

func clock(sec float64) string {
	s := int(math.Round(sec))
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%02d:%02d", s/60, s%60)
}
