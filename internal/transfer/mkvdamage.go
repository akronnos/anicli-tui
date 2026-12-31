package transfer

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/binary"
	"fmt"
	"hash/maphash"
	"io"
	"slices"
	"strings"
	"time"

	"anicli-tui/internal/i18n"
)

// A torrent's seeder with a damaged copy sends zeros where the video should be,
// and what a merge reads before the pieces are checked goes into its file as if
// it were right. LookThrough finds what that leaves, by reading the file once and
// without decoding it, so that even a phone keeps up with a download:
//
//   - zeros inside of a picture. H.264 and HEVC never have more than two in a row.
//   - audio whose own checksum is wrong (FLAC has one for every 0.1 s).
//   - stretches that aren't there. FFmpeg goes on at the next cluster when it
//     can't make out what it reads, and leaves out what is in between.
//   - tracks that are there twice, as their list was read again after it.
//
// What is wrong in another way, and still looks like video, isn't found.

// VideoLook is what reading a video to its end told.
type VideoLook struct {
	Known  bool // it could be looked into: other formats than Matroska can't
	Length time.Duration
	Tracks []LookedTrack
	Fonts  []string // the names of those that are damaged
	Broken bool     // it ends before its time, or can't be followed to its end
}

// LookedTrack is a track, and what is wrong with it.
type LookedTrack struct {
	Kind, Codec, Lang, Title string // Kind is "video", "audio", "subtitle" or ""
	Spots                    []Spot
	Twice                    bool // another one is the same
}

// Spot is a place where a track is damaged, or where nothing of it is there.
type Spot struct {
	From, To time.Duration
	Missing  bool
}

const (
	mkvTrackType     = 0x83
	mkvCodecID       = 0x86
	mkvCodecPrivate  = 0x63A2
	mkvLanguage      = 0x22B59C
	mkvLanguageBCP47 = 0x22B59D
	mkvName          = 0x536E
	mkvEncodings     = 0x6D80
	mkvEncoding      = 0x6240
	mkvCompression   = 0x5034
	mkvCompAlgo      = 0x4254
	mkvCompSettings  = 0x4255
	mkvEncryption    = 0x5035
	mkvAttachedFile  = 0x61A7
	mkvFileName      = 0x466E
	mkvFileData      = 0x465C

	// zeroRun is far more than H.264 and HEVC allow (2), so that no stream that
	// an encoder was careless with is taken for a damaged one.
	zeroRun = 32
	// longZeros is what nothing else has either: other videos, and fonts whose
	// sums don't agree.
	longZeros = 1024
	// holeAtLeast is how long no picture has to come for some to be missing.
	holeAtLeast = 300 * time.Millisecond
	// spotsTogether joins what is damaged in one go: chunks of a torrent.
	spotsTogether = 2 * time.Second
	mostSpots     = 1000
)

// mkvLooked is a track while it is looked through.
type mkvLooked struct {
	LookedTrack
	prefix []byte // taken off every frame by "header stripping"
	opaque bool   // compressed or encrypted: only its times can be told
	nal    int    // bytes of the length before each part of a picture; 0 for other codecs
	flac   bool

	frames, sum uint64
	times       []time.Duration // the latest, sorted: B-frames come after later ones
	last        time.Duration   // the latest that was taken off times
	steps       map[time.Duration]int
	usual       time.Duration // the step that came most
	gaps        []Spot        // that may be holes: which of them are is told at the end
	seen        bool
}

// LookThrough reads r, a video file, to its end, whatever it finds.
func LookThrough(r io.Reader) (v VideoLook) {
	defer func() { _, _ = io.Copy(io.Discard, r) }()
	in := &mkvInput{r: bufio.NewReaderSize(r, 256<<10), numbers: map[byte]byte{}}
	if id, err := in.r.Peek(4); err != nil || binary.BigEndian.Uint32(id) != mkvEBML {
		return v
	}
	if in.readHeader() != nil {
		return VideoLook{Known: true, Broken: true}
	}
	v.Known = true
	tracks := make(map[byte]*mkvLooked)
	var order []*mkvLooked
	for _, entry := range in.tracks {
		if n, t := lookAtTrack(entry); t != nil {
			tracks[n] = t
			order = append(order, t)
		}
	}
	for _, a := range in.attachments {
		if name, whole := wholeFont(a); !whole {
			v.Fonts = append(v.Fonts, name)
		}
	}
	var err error
	for err = in.next(); err == nil; err = in.next() {
		block := in.block()
		if len(block) < 4 {
			continue
		}
		t := tracks[block[0]&0x7f]
		if t == nil {
			continue
		}
		at := time.Duration(in.ts) * time.Duration(in.scale)
		v.Length = max(v.Length, at)
		t.arrives(at)
		frames, ok := laced(block)
		if !ok {
			t.damaged(at)
			continue
		}
		for _, f := range frames {
			t.frames++
			middle := f[len(f)/2:]
			t.sum = t.sum*1099511628211 + maphash.Bytes(sameSeed, middle[:min(64, len(middle))]) + uint64(len(f))
			if !t.whole(f) {
				t.damaged(at)
			}
		}
	}
	v.Broken = err != io.EOF
	for _, t := range order {
		for _, at := range t.times {
			t.pass(at)
		}
	}
	for i, t := range order {
		t.settle(order)
		t.Twice = slices.ContainsFunc(order[:i], func(o *mkvLooked) bool {
			return t.frames > 0 && o.Kind == t.Kind && o.Lang == t.Lang && o.Title == t.Title && o.frames == t.frames && o.sum == t.sum
		})
		v.Tracks = append(v.Tracks, t.LookedTrack)
	}
	return v
}

// block is the block next in line, without what a group has after it.
func (m *mkvInput) block() []byte {
	block := m.data[m.at:]
	if m.id == mkvBlockGroup {
		_ = eachMKVChild(m.data, func(id uint32, _, body []byte) error {
			if id == mkvBlock {
				block = body
			}
			return nil
		})
	}
	return block
}

// lookAtTrack reads a TrackEntry.
func lookAtTrack(entry []byte) (number byte, t *mkvLooked) {
	t = &mkvLooked{steps: make(map[time.Duration]int)}
	t.Lang = "eng" // what Matroska means by none
	var private []byte
	_ = eachMKVChild(entry, func(id uint32, _, body []byte) error {
		if id != mkvTrackEntry {
			return nil
		}
		return eachMKVChild(body, func(id uint32, _, body []byte) error {
			switch id {
			case mkvTrackNumber:
				if n := mkvUint(body); n <= 127 {
					number = byte(n)
				}
			case mkvTrackType:
				t.Kind = map[uint64]string{1: "video", 2: "audio", 17: "subtitle"}[mkvUint(body)]
			case mkvCodecID:
				t.Codec = strings.TrimRight(string(body), "\x00")
			case mkvCodecPrivate:
				private = body
			case mkvLanguage, mkvLanguageBCP47:
				t.Lang = strings.TrimRight(string(body), "\x00")
			case mkvName:
				t.Title = strings.TrimRight(string(body), "\x00")
			case mkvEncodings:
				t.encoded(body)
			}
			return nil
		})
	})
	if number == 0 {
		return 0, nil
	}
	switch {
	case t.opaque:
	case t.Codec == "V_MPEG4/ISO/AVC" && len(private) > 4 && private[0] == 1:
		t.nal = int(private[4]&3) + 1
	case t.Codec == "V_MPEGH/ISO/HEVC" && len(private) > 21:
		t.nal = int(private[21]&3) + 1
	case t.Codec == "A_FLAC":
		t.flac = true
	}
	return number, t
}

// encoded reads how the frames of a track were packed.
func (t *mkvLooked) encoded(body []byte) {
	_ = eachMKVChild(body, func(id uint32, _, body []byte) error {
		if id != mkvEncoding {
			return nil
		}
		return eachMKVChild(body, func(id uint32, _, body []byte) error {
			switch id {
			case mkvEncryption:
				t.opaque = true
			case mkvCompression:
				algo, settings := uint64(0), []byte(nil)
				_ = eachMKVChild(body, func(id uint32, _, body []byte) error {
					switch id {
					case mkvCompAlgo:
						algo = mkvUint(body)
					case mkvCompSettings:
						settings = body
					}
					return nil
				})
				if algo == 3 && t.prefix == nil {
					t.prefix = bytes.Clone(settings)
				} else {
					t.opaque = true
				}
			}
			return nil
		})
	})
}

// laced returns the frames of a block, which begins with the track's number.
func laced(block []byte) (frames [][]byte, ok bool) {
	how, data := block[3]&6, block[4:]
	if how == 0 {
		return [][]byte{data}, true
	}
	if len(data) == 0 {
		return nil, false
	}
	n := int(data[0]) + 1
	sizes := make([]int, n)
	c := byteCursor{data: data, off: 1}
	left := func() int { return len(data) - c.off }
	switch how {
	case 2: // Xiph
		for i := range n - 1 {
			for {
				b, err := c.ReadByte()
				if err != nil {
					return nil, false
				}
				if sizes[i] += int(b); b < 255 {
					break
				}
			}
		}
	case 6: // EBML
		for i := range n - 1 {
			b, err := c.ReadByte()
			if err != nil || b == 0 {
				return nil, false
			}
			more := 0
			for b&(0x80>>more) == 0 {
				more++
			}
			size := int(b) &^ (0x80 >> more)
			for range more {
				if b, err = c.ReadByte(); err != nil {
					return nil, false
				}
				size = size<<8 | int(b)
			}
			if i > 0 {
				size += sizes[i-1] - (1<<(7*(more+1)-1) - 1)
			}
			sizes[i] = size
		}
	case 4: // all the same
		if left()%n != 0 {
			return nil, false
		}
		for i := range sizes {
			sizes[i] = left() / n
		}
	}
	if how != 4 {
		rest := left()
		for _, s := range sizes[:n-1] {
			rest -= s
		}
		sizes[n-1] = rest
	}
	for _, s := range sizes {
		if s < 0 || s > left() {
			return nil, false
		}
		frames = append(frames, data[c.off:c.off+s])
		c.off += s
	}
	return frames, true
}

var (
	noData   [zeroRun]byte
	sameSeed = maphash.MakeSeed()
)

// hasZeros reports whether b has n zeros in a row, n being zeroRun or more.
func hasZeros(b []byte, n int) bool {
	for {
		at := bytes.Index(b, noData[:])
		if at < 0 {
			return false
		}
		b = b[at:]
		rest := bytes.TrimLeft(b, "\x00")
		if len(b)-len(rest) >= n {
			return true
		}
		b = rest
	}
}

// whole reports whether a frame looks like what its codec writes.
func (t *mkvLooked) whole(f []byte) bool {
	switch {
	case t.opaque:
		return true
	case t.nal > 0:
		return wholePicture(t.prefix, f, t.nal)
	case t.flac:
		return len(t.prefix) > 0 || wholeFLAC(f)
	case t.Kind == "video":
		return !hasZeros(f, longZeros)
	}
	return true
}

// wholePicture reports whether the parts of a picture, each with its size before
// it, make up all of it, and have no zeros that can't be.
func wholePicture(prefix, f []byte, sizeBytes int) bool {
	if len(prefix) > 0 {
		f = append(bytes.Clone(prefix), f...)
	}
	for len(f) > 0 {
		if len(f) < sizeBytes {
			return false
		}
		n := mkvUint(f[:sizeBytes])
		f = f[sizeBytes:]
		if n > uint64(len(f)) {
			return false
		}
		if hasZeros(f[:n], zeroRun) {
			return false
		}
		f = f[n:]
	}
	return true
}

var flacTable = func() (t [256]uint16) {
	for i := range t {
		c := uint16(i) << 8
		for range 8 {
			if c&0x8000 != 0 {
				c = c<<1 ^ 0x8005
			} else {
				c <<= 1
			}
		}
		t[i] = c
	}
	return t
}()

// wholeFLAC checks the CRC-16 that ends every frame.
func wholeFLAC(f []byte) bool {
	if len(f) < 8 || f[0] != 0xff || f[1]&0xfe != 0xf8 {
		return false
	}
	var c uint16
	for _, b := range f {
		c = c<<8 ^ flacTable[byte(c>>8)^b]
	}
	return c == 0
}

// wholeFont reads an AttachedFile. A font has a sum for each of its tables, but
// some of those in use were changed without it. So a damaged one has to have a
// wrong sum and a long stretch of zeros.
func wholeFont(entry []byte) (name string, whole bool) {
	var data []byte
	_ = eachMKVChild(entry, func(id uint32, _, body []byte) error {
		if id != mkvAttachedFile {
			return nil
		}
		return eachMKVChild(body, func(id uint32, _, body []byte) error {
			switch id {
			case mkvFileName:
				name = string(body)
			case mkvFileData:
				data = body
			}
			return nil
		})
	})
	if len(data) < 12 || !hasZeros(data, longZeros) {
		return name, true
	}
	at := 0
	switch string(data[:4]) {
	case "\x00\x01\x00\x00", "OTTO", "true":
	case "ttcf": // several in one: the first is enough
		if len(data) < 16 {
			return name, true
		}
		at = int(binary.BigEndian.Uint32(data[12:]))
	default: // pictures, or a font that lost its beginning
		return name, !bytes.Equal(data[:12], noData[:12])
	}
	if at+12 > len(data) {
		return name, false
	}
	for i := range int(binary.BigEndian.Uint16(data[at+4:])) {
		e := at + 12 + 16*i
		if e+16 > len(data) {
			return name, false
		}
		off, n := int(binary.BigEndian.Uint32(data[e+8:])), int(binary.BigEndian.Uint32(data[e+12:]))
		if off+n > len(data) {
			return name, false
		}
		if table := data[off : off+n]; string(data[e:e+4]) != "head" && hasZeros(table, longZeros) && fontSum(table) != binary.BigEndian.Uint32(data[e+4:]) {
			return name, false
		}
	}
	return name, true
}

func fontSum(table []byte) (sum uint32) {
	for ; len(table) >= 4; table = table[4:] {
		sum += binary.BigEndian.Uint32(table)
	}
	var rest [4]byte
	copy(rest[:], table)
	return sum + binary.BigEndian.Uint32(rest[:])
}

const reorder = 64 // pictures, more than any encoder puts out of order

// arrives notes that something of t plays at the time at.
func (t *mkvLooked) arrives(at time.Duration) {
	i, _ := slices.BinarySearch(t.times, at)
	t.times = slices.Insert(t.times, i, at)
	if len(t.times) > reorder {
		t.pass(t.times[0])
		t.times = slices.Delete(t.times, 0, 1)
	}
}

// hole reports whether there is a hole in t if nothing comes for step. Audio
// never pauses: what comes next is where the last ended.
func (t *mkvLooked) hole(step time.Duration) bool {
	if t.Kind == "audio" {
		return step >= max(50*time.Millisecond, t.usual*5/2)
	}
	return step >= holeAtLeast
}

func (t *mkvLooked) pass(at time.Duration) {
	if t.seen {
		step := (at - t.last).Round(time.Millisecond)
		if t.hole(step) && len(t.gaps) < mostSpots {
			t.gaps = append(t.gaps, Spot{t.last, at, true})
		}
		if len(t.steps) < 1000 || t.steps[step] > 0 {
			if t.steps[step]++; t.steps[step] > t.steps[t.usual] {
				t.usual = step
			}
		}
	}
	t.last, t.seen = at, true
}

// regular reports whether a picture comes every so often, with hardly an
// exception.
func (t *mkvLooked) regular() bool {
	all := 0
	for _, n := range t.steps {
		all += n
	}
	near := t.steps[t.usual-time.Millisecond] + t.steps[t.usual] + t.steps[t.usual+time.Millisecond]
	return near*100 >= all*99
}

func (t *mkvLooked) damaged(at time.Duration) {
	if n := len(t.Spots); n > 0 && at-t.Spots[n-1].To < spotsTogether && at >= t.Spots[n-1].From {
		t.Spots[n-1].To = max(at, t.Spots[n-1].To)
	} else if n < mostSpots {
		t.Spots = append(t.Spots, Spot{From: at, To: at})
	}
}

// settle tells the gaps that are holes from those that are how the track is.
func (t *mkvLooked) settle(all []*mkvLooked) {
	t.gaps = slices.DeleteFunc(t.gaps, func(g Spot) bool { return !t.hole(g.To - g.From) }) // now that its pace is known
	if t.Kind == "video" && !t.regular() {                                                  // a still picture may last: a hole is where the audio has one too
		t.gaps = slices.DeleteFunc(t.gaps, func(g Spot) bool {
			return !slices.ContainsFunc(all, func(o *mkvLooked) bool {
				return o.Kind == "audio" && slices.ContainsFunc(o.gaps, func(h Spot) bool { return h.From < g.To && g.From < h.To })
			})
		})
	}
	if t.Kind == "audio" || t.Kind == "video" {
		t.Spots = append(t.Spots, t.gaps...)
		slices.SortStableFunc(t.Spots, func(a, b Spot) int { return cmp.Compare(a.From, b.From) })
	}
}

// Wrong says what is wrong with the video, "" if nothing is.
func (v VideoLook) Wrong() string {
	const together, most = 5 * time.Second, 4
	var spots []Spot
	var damaged, twice, says []string
	for _, t := range v.Tracks {
		if len(t.Spots) > 0 {
			damaged = append(damaged, t.name())
			spots = append(spots, t.Spots...)
		}
		if t.Twice {
			twice = append(twice, t.name())
		}
	}
	slices.SortFunc(spots, func(a, b Spot) int { return cmp.Compare(a.From, b.From) })
	var places []Spot
	for _, s := range spots {
		if n := len(places); n > 0 && s.From-places[n-1].To < together {
			places[n-1].To = max(places[n-1].To, s.To)
		} else {
			places = append(places, s)
		}
	}
	if len(places) > 0 {
		at := make([]string, 0, most)
		for i, p := range places {
			if i == most-1 && len(places) > most {
				at = append(at, i18n.F("%d more places", len(places)-i))
				break
			}
			text := atClock(p.From)
			if long := p.To - p.From; long >= time.Second {
				text += fmt.Sprintf(" (%.0f s)", long.Seconds())
			}
			at = append(at, text)
		}
		says = append(says, i18n.F("damaged at %s: %s", strings.Join(at, ", "), strings.Join(damaged, ", ")))
	}
	for _, t := range twice {
		says = append(says, i18n.F("%s is there twice", t))
	}
	if len(v.Fonts) > 0 {
		says = append(says, i18n.F("damaged fonts: %s", strings.Join(v.Fonts, ", ")))
	}
	if v.Broken {
		says = append(says, i18n.F("it is cut or broken after %s", atClock(v.Length)))
	}
	return strings.Join(says, "; ")
}

// name is the track as users know it: "audio jpn".
func (t LookedTrack) name() string {
	switch t.Kind {
	case "video":
		return i18n.T("video")
	case "audio":
		return i18n.T("audio") + " " + t.Lang
	}
	return i18n.T("subtitle") + " " + t.Lang
}

func atClock(d time.Duration) string {
	s := int(d.Seconds())
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%02d:%02d", s/60, s%60)
}

// AmongOthers compares the videos of a folder. When most have the original audio,
// or subtitles, and one doesn't, that says so of it: the track may have been lost
// with the place that its name was in. That an episode has no dub is common, and
// what is much shorter than the others, like an opening, isn't one of them.
func AmongOthers(videos []VideoLook) []string {
	says := make([]string, len(videos))
	var lengths []time.Duration
	for _, v := range videos {
		if v.Known && !v.Broken {
			lengths = append(lengths, v.Length)
		}
	}
	if len(lengths) < 4 {
		return says
	}
	slices.Sort(lengths)
	usual := lengths[len(lengths)/2]
	type track struct{ kind, lang string }
	has := make([]map[track]bool, len(videos))
	count := make(map[track]int)
	var all []track
	episodes := 0
	for i, v := range videos {
		if !v.Known || v.Broken || v.Length < usual/2 {
			continue
		}
		episodes++
		has[i] = make(map[track]bool)
		for _, t := range v.Tracks {
			is := track{t.Kind, t.Lang}
			switch t.Kind {
			case "subtitle":
				is.lang = "" // a language more or less is nothing special
			case "audio":
				if is.lang == "ja" {
					is.lang = "jpn"
				}
			default:
				continue
			}
			if !has[i][is] {
				has[i][is] = true
				if count[is]++; count[is] == 1 {
					all = append(all, is)
				}
			}
		}
	}
	for i := range videos {
		var lacks []string
		for _, t := range all {
			dub := t.kind == "audio" && t.lang != "jpn" // which episodes often lack
			if has[i] == nil || has[i][t] || dub || (episodes-count[t])*3 > episodes {
				continue
			}
			if t.kind == "audio" {
				lacks = append(lacks, i18n.F("no audio in %s, which the others of its folder have", t.lang))
			} else {
				lacks = append(lacks, i18n.T("no subtitles, which the others of its folder have"))
			}
		}
		says[i] = strings.Join(lacks, "; ")
	}
	return says
}
