package mux

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"anicli-tui/internal/inspect"
	"anicli-tui/internal/transfer"
)

// The name of a release tells what audio it has: "FLACx2", "Opus2.0", "OPUS AAC". A
// merge often has another, and its name says that one, where the release said its own
// and in the way in which it did.

// sound is a codec that the audio of a merged file is in.
type sound struct {
	codec    string   // as it is written, "FLAC"
	channels []int    // of each track in it that tells
	tracks   int      // of a file that are in it: the most, for a folder
	added    bool     // some of them come from another file than the video
	langs    []string // of the tracks that tell theirs
}

// soundsOf is the audio of a merged file, or nil if there is any that names have no
// word for: what the release says of it stays then.
func soundsOf(tracks []foundTrack, video *file) (out []sound) {
	for _, t := range tracks {
		if t.kind != transfer.MuxAudio {
			continue
		}
		codec := codecNamed(cmp.Or(t.made, t.codec))
		if codec == "" {
			return nil
		}
		s := sound{codec: codec, tracks: 1, added: t.from != video}
		if t.channel > 0 {
			s.channels = []int{t.channel}
		}
		if t.lang != "" {
			s.langs = []string{t.lang}
		}
		if at := slices.IndexFunc(out, s.like); at >= 0 {
			s.tracks += out[at].tracks
			out[at] = out[at].with(s)
			continue
		}
		out = append(out, s)
	}
	return out
}

// like reports whether both are the same to who names a file: not all that reads a
// DTS track tells which kind it is.
func (s sound) like(o sound) bool { return family(s.codec) == family(o.codec) }

func family(codec string) string {
	if strings.HasPrefix(codec, "DTS") {
		return "DTS"
	}
	return codec
}

func (s sound) with(o sound) sound {
	s.channels, s.langs = slices.Concat(s.channels, o.channels), slices.Concat(s.langs, o.langs)
	s.tracks, s.added = max(s.tracks, o.tracks), s.added || o.added
	return s
}

// allSounds is the audio of a folder, of what the files in it have.
func allSounds(of, more []sound) []sound {
	of = slices.Clone(of)
	for _, s := range more {
		if at := slices.IndexFunc(of, s.like); at >= 0 {
			of[at] = of[at].with(s)
		} else {
			of = append(of, s)
		}
	}
	return of
}

// layouts are the channels that names tell of, by how many there are.
var layouts = map[int]string{1: "1.0", 2: "2.0", 3: "2.1", 5: "5.0", 6: "5.1", 7: "6.1", 8: "7.1"}

// layout is how the channels of most of its tracks are written, or "".
func (s sound) layout() string {
	most, times := 0, 0
	for _, c := range s.channels {
		n := 0
		for _, o := range s.channels {
			if o == c {
				n++
			}
		}
		if n > times {
			most, times = c, n
		}
	}
	return layouts[most]
}

// has reports whether one of its tracks may have the channels written as layout.
func (s sound) has(layout string) bool {
	return len(s.channels) < s.tracks || slices.ContainsFunc(s.channels, func(c int) bool {
		known, ok := layouts[c]
		return !ok || known == layout
	})
}

const codecWords = `(?:he-?|q|e-?)?aac(?:[ .-]?lc)?|flac|opus|e-?ac-?3|ac-?3|dd(?:p|\+)?a?` +
	`|dts(?:[ .-]?(?:hd(?:[ .-]?(?:ma|hra?))?|x|es))?|true-?hd|l?pcm|mp3|vorbis`

var (
	// A codec, the channels and how many tracks there are: "FLAC", "Opus.2.0",
	// "DTS-HD MA 5.1", "DDP5.1 Atmos", "FLACx2".
	reSound = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(` + codecWords + `)((?:[ .-]?atmos)?(?:([ .-]?)([1-7]\.[0-2]))?(?:[ .-]?atmos)?(?:([ .]?x)([2-9]))?)(?:$|[^a-z0-9])`)
	// What tells, outside of brackets, that the title is over.
	reMade = regexp.MustCompile(`(?i)(?:^|[ .-])(?:\d{3,4}[pi]|\d{3,4}x\d{3,4}|[48]k|bd-?rip|blu-?ray|bd|remux|web(?:-?(?:dl|rip))?|hdtv|dvd(?:-?rip)?|hevc|avc|[xh][ .]?26[45]|av1|(?:8|10)-?bits?)(?:$|[ .-])`)
)

// codecNamed is how names write a codec, whatever way it is given in; "" for those
// that they don't.
func codecNamed(codec string) string {
	plain := strings.NewReplacer(" ", "", ".", "", "-", "", "_", "").Replace(strings.ToUpper(codec))
	switch {
	case strings.HasPrefix(plain, "DDP"), strings.HasPrefix(plain, "DD+"):
		return "EAC3"
	case strings.HasPrefix(plain, "DD"):
		return "AC3"
	case strings.HasPrefix(plain, "DTSHD"):
		return "DTS-HD MA"
	}
	switch known := inspect.NormalizeAudioCodec(plain); known {
	case "FLAC", "Opus", "AAC", "EAC3", "AC3", "DTS-HD MA", "DTS", "TrueHD", "PCM", "MP3", "Vorbis":
		return known
	}
	return ""
}

// toldSound is where a name tells of audio, and what it tells.
type toldSound struct {
	at, end       int
	sound         sound // only its codec
	layout, gap   string
	layoutAt, xAt int // where the channels and the number of tracks are, or -1
	layoutTo, xTo int
	tracks        int // or 0
}

// toldSounds finds those of a name: in what tells how the video was made, as titles
// have such words too ("Opus.COLORs", "Show - 05 (Magnum Opus)").
func toldSounds(name string) (out []toldSound) {
	plain := strings.ReplaceAll(name, "_", " ") // one byte for another
	for from := 0; ; {
		m := reSound.FindStringSubmatchIndex(plain[from:])
		if m == nil {
			break
		}
		part := func(g int) (at, end int, text string) {
			if at, end = m[2*g], m[2*g+1]; at < 0 {
				return -1, -1, ""
			}
			return from + at, from + end, name[from+at : from+end]
		}
		var t toldSound
		var codec, n string
		t.at, t.end, codec = part(1)
		t.sound.codec = codecNamed(codec)
		_, end, _ := part(2)
		_, _, t.gap = part(3)
		t.layoutAt, t.layoutTo, t.layout = part(4)
		t.xAt, _, _ = part(5)
		if _, t.xTo, n = part(6); n != "" {
			t.tracks = int(n[0] - '0')
		}
		t.end = max(t.end, end)
		out = append(out, t)
		from = t.end
	}
	if len(out) == 0 {
		return nil
	}

	brackets := reBrackets.FindAllStringIndex(plain, -1)
	outside := []byte(plain)
	for _, b := range brackets {
		for i := b[0]; i < b[1]; i++ {
			outside[i] = '|'
		}
	}
	made := reMade.FindIndex(outside)
	return slices.DeleteFunc(out, func(t toldSound) bool {
		at := slices.IndexFunc(brackets, func(b []int) bool { return b[0] < t.at && t.end <= b[1] })
		if at < 0 {
			return made == nil || t.at < made[1]-1
		}
		// What else is in the brackets has to tell of the release too.
		first, last := brackets[at][0], brackets[at][1]
		rest := []byte(plain[first+1 : last-1])
		for _, o := range out {
			for i := max(o.at, first+1); i < min(o.end, last-1); i++ {
				rest[i-first-1] = ' '
			}
		}
		if strings.Trim(string(rest), betweenSounds) == "" {
			return first == 0 // the group
		}
		other := strings.Trim(string(reYear.ReplaceAll(rest, nil)), betweenSounds)
		return !reTech.MatchString(other) && !reAbout.MatchString(other)
	})
}

// sounding is name, a file's or a folder's, with the audio that there is in place of
// what it says and isn't so. What it says nothing of stays unsaid, but for what comes
// from other files than the video.
func sounding(name string, has []sound) string {
	told := toldSounds(name)
	if len(told) == 0 || len(has) == 0 {
		return name
	}
	said, with := make([]int, len(has)), make([]string, len(told)) // "" for what goes
	gap, tells, first, last := "", false, -1, -1
	for i, t := range told {
		if t.layout != "" && !tells {
			gap, tells = t.gap, true
		}
		if at := slices.IndexFunc(has, t.sound.like); at >= 0 && said[at] < has[at].tracks {
			with[i] = t.of(name, has[at])
			said[at]++
			last = i
		} else if first < 0 {
			first = i
		}
	}
	join := joining(name, told)
	var more []string
	for i, s := range has {
		if said[i] == 0 && (s.added || last < 0) {
			more = append(more, s.written(tells, gap, join))
		}
	}
	if text := strings.Join(more, join); text != "" {
		if first >= 0 {
			with[first] = text
		} else {
			with[last] += join + text
		}
	}
	return replaced(name, told, with)
}

// soundless is name with a mark for all that it says of the audio: what two merges of
// one release have in common.
func soundless(name string) string {
	told := toldSounds(name)
	if len(told) == 0 {
		return name
	}
	with := make([]string, len(told))
	with[0] = "\x01"
	return replaced(name, told, with)
}

// betweenSounds are what may be between two codecs that are told together.
const betweenSounds = " ,+/|&._-"

func together(name string, a, b toldSound) bool {
	return strings.Trim(name[a.end:b.at], betweenSounds) == ""
}

// replaced is name with other texts for what it tells, and without what has none.
func replaced(name string, told []toldSound, with []string) string {
	var out strings.Builder
	at := 0
	for i := 0; i < len(told); {
		out.WriteString(name[at:told[i].at])
		text := with[i]
		for i++; i < len(told) && together(name, told[i-1], told[i]); i++ {
			if text != "" && with[i] != "" {
				text += name[told[i-1].end:told[i].at]
			}
			text += with[i]
		}
		out.WriteString(cmp.Or(text, gapMark))
		at = told[i-1].end
	}
	out.WriteString(name[at:])
	return closeGaps(out.String())
}

// of is what t says, corrected where that isn't so of s.
func (t toldSound) of(name string, s sound) string {
	text := name[t.at:t.end]
	if t.tracks > 0 && t.tracks != s.tracks {
		n := ""
		if s.tracks > 1 && s.tracks < 10 {
			n = name[t.xAt:t.xTo-1] + string(rune('0'+s.tracks))
		}
		text = text[:t.xAt-t.at] + n + text[t.xTo-t.at:]
	}
	if layout := s.layout(); t.layout != "" && layout != "" && !s.has(t.layout) {
		text = text[:t.layoutAt-t.at] + layout + text[t.layoutTo-t.at:]
	}
	return text
}

// written is how s is written next to others, with its channels after gap if they tell
// theirs.
func (s sound) written(tells bool, gap, join string) string {
	codec, layout := s.codec, s.layout()
	if tells && layout != "" {
		if gap == "" {
			switch codec {
			case "EAC3":
				codec = "DDP"
			case "AC3":
				codec = "DD"
			case "MP3", "DTS-HD MA": // a number after another, or after a word of its own
				gap = join
			}
		}
		codec += gap + layout
	}
	if join == "_" || join == "." {
		codec = strings.ReplaceAll(codec, " ", join)
	}
	return codec
}

// joining is what the name has between two codecs, or would have.
func joining(name string, told []toldSound) string {
	for i := 1; i < len(told); i++ {
		if together(name, told[i-1], told[i]) {
			return name[told[i-1].end:told[i].at]
		}
	}
	at := told[0].at - 1
	switch {
	case at >= 0 && strings.Contains(" _.", name[at:at+1]):
		return name[at : at+1]
	case !strings.Contains(name, " ") && strings.Contains(name, "_"):
		return "_"
	}
	return " "
}
