package mux

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"anicli-tui/internal/i18n"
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
	rate    int
	def     bool
	forced  bool
}

func audioTracks(info inspect.VideoInfo) []track {
	out := make([]track, 0, len(info.Audio))
	for i, a := range info.Audio {
		out = append(out, track{index: i, lang: normLang(a.Language), title: a.Title, codec: a.Codec, channel: a.Channels, rate: a.SampleRate, def: a.Default, forced: a.Forced})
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
		return i18n.T("subtitle")
	}
	return i18n.T("audio")
}

// describe fills in what f's name tells.
func (f *file) describe() {
	f.key, f.show = parseEpisode(f.item.Path), showIn(f.name())
	if name := f.name(); !transfer.IsVideoFile(name) {
		f.standalone = true
		_, f.nameLang = splitLangSuffix(strings.TrimSuffix(name, path.Ext(name)))
	}
}

// durationSlack is how far apart two cuts of one episode can end without a
// warning. Encodes of the same cut end within a second of each other.
const durationSlack = 2.0

// probe reads the headers of the job's sources.
func (j *Job) probe(ctx context.Context) {
	j.reading = reading{info: make(map[*file]inspect.VideoInfo)}
	for _, f := range j.files() {
		info, err := f.probe(ctx)
		if err != nil {
			j.read, j.lost = i18n.Errorf("read %s: %w", f.name(), err), f
			return
		}
		j.info[f] = info
	}
	if len(j.info[j.pair.video].Video) == 0 {
		j.read = i18n.Errorf("%s has no video track", j.pair.video.name())
	}
}

// foundTrack is a track a merge can take.
type foundTrack struct {
	track
	kind   transfer.MuxTrackKind
	from   *file
	id     TrackID
	remark string // to show when the track is taken
	sole   bool   // nothing tells its language, but it is all the file has
	synced bool   // its delay was measured from the audio
	made   string // the codec that it is encoded again in, if it is
}

// sourcesOf returns the job's files for one kind of track, and what to take from
// them. When an Optional source has none, that is what the video's own tracks
// were to give next to them.
func (j *Job) sourcesOf(kind transfer.MuxTrackKind, src TrackSource) ([]sourced, TrackSource) {
	files := j.pair.audio
	if kind == transfer.MuxSubtitle {
		files = j.pair.subs
	}
	if len(files) == 0 && src.Optional {
		src.Langs, src.Keep, src.KeepLangs = src.keepLangs(), false, nil
	}
	return files, src
}

// found lists every track of one kind in the job's files: those of its
// sources, then the video's own.
func (j *Job) found(kind transfer.MuxTrackKind, src TrackSource) []foundTrack {
	files, src := j.sourcesOf(kind, src)
	var out []foundTrack
	seen := make(map[TrackID]int)
	for _, f := range append(slices.Clone(files), sourced{j.pair.video, 0}) {
		all := tracksOf(kind, j.info[f.file])
		langs := normLangs(src.Langs)
		if f.src == 0 && len(files) > 0 {
			langs = src.keepLangs()
		}
		for _, t := range all {
			ft := foundTrack{track: t, kind: kind, from: f.file}
			if ft.lang == "" && f.nameLang != "" {
				ft.lang, ft.relabel = f.nameLang, true
			}
			// A track without a language can only be the one asked for when
			// it is the only one, and the source was named for having it.
			if ft.lang == "" && len(all) == 1 && len(langs) > 0 && (f.src == 0 || !src.Optional) {
				ft.sole = true
				if len(langs) == 1 {
					ft.lang, ft.relabel = langs[0], true
				}
				if !f.standalone {
					ft.remark = i18n.F("the only track of %s doesn't say its language; used as %s", f.name(), strings.Join(langs, "/"))
				}
			}
			ft.id = TrackID{Source: f.src, Lang: ft.lang, Title: ft.title, Forced: ft.forced}
			seen[ft.id]++
			ft.id.Nth = seen[ft.id]
			out = append(out, ft)
		}
	}
	return out
}

// pick chooses among all, the tracks found of one kind. With languages it
// takes those, in the order they are listed.
func (j *Job) pick(kind transfer.MuxTrackKind, all []foundTrack, src TrackSource, langs []string) ([]foundTrack, error) {
	files, src := j.sourcesOf(kind, src)
	external := len(files) > 0
	if !external {
		files = []sourced{{j.pair.video, 0}}
	}
	var (
		out     []foundTrack
		missing error
	)
	for _, f := range files {
		var have []string
		before := len(out)
		for _, t := range all {
			if t.from != f.file || t.id.Source != f.src {
				continue
			}
			if len(langs) == 0 || t.sole || slices.Contains(langs, t.lang) {
				out = append(out, t)
			}
			if l := nonEmpty(t.lang, i18n.T("no language##track")); !slices.Contains(have, l) {
				have = append(have, l)
			}
		}
		if len(out) == before && missing == nil { // another source may have the language
			missing = missingLang(f.file, kind, langs, have)
		}
	}
	lacks := len(out) == 0 && (external || len(langs) > 0)
	switch {
	case !lacks:
	case !src.Optional:
		return nil, missing
	case external:
		j.lacks = append(j.lacks, lack{kind: kind, langs: strings.Join(langs, "/"), why: missing.Error()})
	default: // it is the video that hasn't what was to stay
		j.note(wontHave(missing, kind, langs))
	}
	if len(langs) > 0 {
		slices.SortStableFunc(out, func(a, b foundTrack) int {
			return slices.Index(langs, a.lang) - slices.Index(langs, b.lang)
		})
	}
	if external && src.Keep {
		out = append(out, j.keep(kind, all, src.keepLangs(), out)...)
	}
	if len(out) == 0 { // an Optional source without them: better the video's than none
		if out = j.keep(kind, all, nil, nil); len(out) == 0 && lacks {
			j.note(wontHave(missing, kind, nil))
			if external {
				j.lacks[len(j.lacks)-1].none = true
			}
		}
	}
	if d := normLang(src.Default); d != "" {
		slices.SortStableFunc(out, func(a, b foundTrack) int { return notLang(a, d) - notLang(b, d) })
	}
	return out, nil
}

func notLang(t foundTrack, lang string) int {
	if t.lang == lang {
		return 0
	}
	return 1
}

// keep returns the video's own tracks in langs, or all of them, to go next to
// those of others.
func (j *Job) keep(kind transfer.MuxTrackKind, all []foundTrack, langs []string, others []foundTrack) []foundTrack {
	var (
		out  []foundTrack
		have []string
	)
	for _, t := range all {
		if t.id.Source != 0 {
			continue
		}
		if len(langs) == 0 || t.sole || slices.Contains(langs, t.lang) {
			out = append(out, t)
		}
		if l := nonEmpty(t.lang, i18n.T("no language##track")); !slices.Contains(have, l) {
			have = append(have, l)
		}
	}
	if len(out) == 0 && len(langs) > 0 {
		missing := missingLang(j.pair.video, kind, langs, have)
		if slices.ContainsFunc(others, func(t foundTrack) bool { return slices.Contains(langs, t.lang) }) {
			j.remark(missing.Error())
		} else {
			j.note(wontHave(missing, kind, langs))
		}
	}
	return out
}

// keepLangs is which of the video's own tracks stay next to the new ones;
// empty means any.
func (t TrackSource) keepLangs() []string {
	if !t.Keep {
		return nil
	}
	return normLangs(t.KeepLangs)
}

// build chooses the tracks of every job, without reading anything again.
func (p *Plan) build() {
	for _, j := range p.Jobs {
		if j.Err = j.read; j.Err == nil && j.info != nil {
			j.Err = j.build(p.opts, p.choice)
		}
	}
	p.rename()
	p.countReads()
}

func (j *Job) build(opts Options, choice Choice) error {
	j.notes, j.remarks, j.lacks = slices.Clone(j.pair.notes), nil, nil
	j.tracks, j.spec, j.cut = nil, transfer.MuxSpec{}, ""
	for _, f := range j.pair.guessed {
		if m, ok := j.synced[f]; ok && m.err == nil {
			continue
		}
		if g := guessedSeason(j.pair.video, f); g != nil {
			j.note(i18n.F("%s goes with it only for looking like season %d, by its title or number of episodes: check that it is the same", f.name(), g.season))
		} else {
			j.note(i18n.F("%s goes with it only for being the one special of the source: check that it is the same", f.name()))
		}
	}
	vinfo := j.info[j.pair.video]
	b := specBuilder{job: j, inputs: make(map[inputKey]int)}
	b.spec.DurationSec = vinfo.DurationSec
	b.input(j.pair.video, 0, false)
	audioErr := b.add(transfer.MuxAudio, opts.Audio, choice.kinds[transfer.MuxAudio])
	subsErr := b.add(transfer.MuxSubtitle, opts.Subs, choice.kinds[transfer.MuxSubtitle])
	if err := cmp.Or(audioErr, subsErr); err != nil {
		return err
	}
	if choice == (Choice{}) && !slices.ContainsFunc(j.tracks, func(t foundTrack) bool { return t.id.Source > 0 }) {
		why := j.Lacks()
		for _, n := range j.notes {
			if !slices.ContainsFunc(why, func(l string) bool { return strings.HasPrefix(n, l) }) {
				why = append(why, n)
			}
		}
		j.notes = nil // there will be no merged file for them to be about
		return i18n.Errorf("the sources have nothing of what was asked for: %s", strings.Join(why, "; "))
	}
	j.spec = b.spec
	return nil
}

type inputKey struct {
	f     *file
	delay time.Duration
	parts bool
}

type specBuilder struct {
	job    *Job
	spec   transfer.MuxSpec
	inputs map[inputKey]int
}

// input returns the position of f, delayed by delay or in the parts that
// measuring it told, among the inputs, adding it when it is new: audio and
// subtitles from one file share it.
func (b *specBuilder) input(f *file, delay time.Duration, parts bool) int {
	k := inputKey{f, delay, parts}
	if i, ok := b.inputs[k]; ok {
		return i
	}
	in := transfer.MuxInput{Src: f.src, Name: f.name(), Delay: delay}
	if parts {
		m := b.job.synced[f]
		in.Parts, in.VideoAudio, in.VideoStartSec = m.parts, m.videoAudio, m.videoStart
		in.Delay = 0
	}
	in.StartSec = clockBase(f, b.job.info[f])
	b.spec.Inputs = append(b.spec.Inputs, in)
	b.inputs[k] = len(b.spec.Inputs) - 1
	return b.inputs[k]
}

func (b *specBuilder) attach(input int) {
	if !slices.Contains(b.spec.Attachments, input) {
		b.spec.Attachments = append(b.spec.Attachments, input)
	}
}

// add appends the tracks of one kind: the chosen ones, or else those src
// asks for.
func (b *specBuilder) add(kind transfer.MuxTrackKind, src TrackSource, chosen *kindChoice) error {
	j := b.job
	_, src = j.sourcesOf(kind, src)
	langs := normLangs(src.Langs)
	all := j.found(kind, src)
	external := len(src.Targets) > 0
	var (
		out []foundTrack
		err error
	)
	if chosen == nil {
		out, err = j.pick(kind, all, src, langs)
	} else {
		out, err = chosen.from(j, kind, all)
	}
	if err != nil {
		return err
	}

	if kind == transfer.MuxSubtitle && !external {
		b.attach(0)
	}
	first := ""
	if len(out) > 0 && len(langs) > 0 {
		first = out[0].lang
	}
	if d := normLang(src.Default); d != "" && slices.ContainsFunc(out, func(t foundTrack) bool { return t.lang == d }) {
		first = d
	}
	def := defaultTrack(out, chosen, first)
	compared := make(map[*file]bool)
	for i, t := range out {
		delay, parts, synced := j.syncDelay(t, src)
		in := b.input(t.from, delay, parts)
		t.synced = synced
		j.remark(t.remark)
		if t.id.Source > 0 && !compared[t.from] {
			compared[t.from] = true
			if !b.checkSync(kind, t.from) {
				b.compareDurations(kind, t.from)
			}
		}
		if kind == transfer.MuxSubtitle {
			if t.from.standalone {
				b.attach(0) // it brings no fonts: the video's are its best chance
			} else {
				b.attach(in)
			}
		}
		mt := transfer.MuxTrack{
			Kind: kind, Input: in, Index: t.index, Codec: t.codec,
			// Tracks left as the video had them keep their flags.
			SetDefault: external || first != "" || chosen != nil,
			Default:    i == def,
		}
		if parts && kind == transfer.MuxAudio {
			mt.Channels, mt.SampleRate = t.channel, t.rate
			mt.Language, mt.Title = t.lang, t.title // a track that is made anew has none
			if to := transfer.RecodedAs(t.codec); to != t.codec {
				t.codec, t.made = t.codec+" → "+to, to
			}
		}
		if t.relabel {
			mt.Language = t.lang
		}
		// Two tracks a player would list the same way: say whose they are.
		if t.title == "" && slices.ContainsFunc(out, func(o foundTrack) bool { return o.lang == t.lang && o.id != t.id }) {
			t.title = releaseTag(t.from.name())
			mt.Title = t.title
		}
		b.spec.Tracks = append(b.spec.Tracks, mt)
		j.tracks = append(j.tracks, t)
	}
	return nil
}

// defaultTrack returns which of out plays by default: the chosen one, or one
// in lang, or else one of the first source. Of several, the first source's
// own default wins, then its first one that is not forced. In a language that
// was asked for, a forced track (only signs) comes last even when it is its
// source's default, as in releases whose default audio is a dub.
func defaultTrack(out []foundTrack, chosen *kindChoice, lang string) int {
	if len(out) == 0 {
		return -1
	}
	if chosen != nil && chosen.def != (TrackID{}) {
		if i := slices.IndexFunc(out, func(t foundTrack) bool { return t.id == chosen.def }); i >= 0 {
			return i
		}
	}
	inLang := func(t foundTrack) bool { return lang == "" || t.lang == lang }
	source := out[max(0, slices.IndexFunc(out, inLang))].id.Source
	for _, ok := range []func(foundTrack) bool{
		func(t foundTrack) bool {
			return t.def && inLang(t) && t.id.Source == source && (lang == "" || !t.forced)
		},
		func(t foundTrack) bool { return !t.forced && inLang(t) && t.id.Source == source },
		func(t foundTrack) bool { return !t.forced && inLang(t) },
		func(t foundTrack) bool { return !t.forced },
	} {
		if i := slices.IndexFunc(out, ok); i >= 0 {
			return i
		}
	}
	return 0
}

var reReleaseTag = regexp.MustCompile(`^\s*[\[(]([^\])]+)[\])]`)

// releaseTag returns the group a release's name starts with.
func releaseTag(name string) string {
	if m := reReleaseTag.FindStringSubmatch(name); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func missingLang(f *file, kind transfer.MuxTrackKind, langs, have []string) error {
	if len(have) == 0 {
		return i18n.Errorf("%s has no %s track", f.name(), kindName(kind))
	}
	return i18n.Errorf("%s has no %s in %s (it has: %s)", f.name(), kindName(kind), strings.Join(langs, "/"), strings.Join(have, ", "))
}

func (b *specBuilder) compareDurations(kind transfer.MuxTrackKind, f *file) {
	v, s := b.job.info[b.job.pair.video].DurationSec, b.job.info[f].DurationSec
	if v <= 0 || s <= 0 {
		return
	}
	if f.standalone && kind == transfer.MuxSubtitle {
		if s > v+durationSlack {
			b.job.note(i18n.F("the subtitle %s goes on to %s, after the end of the video (%s): check the sync", f.name(), clock(s), clock(v)))
		}
		return
	}
	if math.Abs(v-s) >= durationSlack {
		b.job.note(i18n.F("%s lasts %s and the video %s: check the sync (different cuts can't be fixed with a delay alone)", f.name(), clock(s), clock(v)))
	}
}

func clock(sec float64) string {
	s := int(math.Round(sec))
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%02d:%02d", s/60, s%60)
}
