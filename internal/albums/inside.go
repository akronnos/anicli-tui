package albums

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"path"
	"slices"
	"strings"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/termimg"
)

// A player that plays over the network gets a song and nothing of its folder,
// so it shows only the picture that the song has inside. Many have none, with
// their cover beside them or nowhere. Those are given one on the way to the
// player: the files stay as they are.

// Room is how much longer a song gets for a cover, and gets all the same when
// there is none for it: how long it is has to be told long before it is known.
// Players tell what a file is by its first 256 KiB or so, where there is still
// some sound with this.
const Room = 240 << 10

// CoverMost is the largest picture that has room, with all that goes around it.
const CoverMost = Room - 4<<10

// TakesCover tells the songs that WithCover is for, by their names.
func TakesCover(name string) bool {
	switch strings.ToLower(path.Ext(strings.TrimSpace(name))) {
	case ".mp3", ".flac":
		return true
	}
	return false
}

// Fit gives a picture as it can go inside a song: as it is, or smaller if it is
// too large. It is nil for what is no picture.
func Fit(pic []byte) []byte {
	_, kind, err := image.DecodeConfig(bytes.NewReader(pic))
	if err != nil {
		return nil
	}
	if len(pic) <= CoverMost && (kind == "jpeg" || kind == "png") {
		return pic
	}
	for side := 1000; side > 100; side = side * 2 / 3 {
		img, err := termimg.Prepare(pic, side, color.RGBA{0xff, 0xff, 0xff, 0xff})
		if err != nil {
			return nil
		}
		for _, quality := range []int{90, 80} {
			var out bytes.Buffer
			if jpeg.Encode(&out, img, &jpeg.Options{Quality: quality}) != nil {
				return nil
			}
			if out.Len() <= CoverMost {
				return out.Bytes()
			}
			pic = out.Bytes() // quicker to read than what it came from
		}
	}
	return nil
}

// WithCover reads a song of size bytes with a cover inside, Room longer than it
// is. cover gives the picture, as Fit makes them, or nil; it is only asked if
// the song has none, and once its place is read. All the rest is as in src: the
// sound just comes Room later. What has no place for a cover is that much
// longer at its end.
func WithCover(src io.ReadSeekCloser, size int64, cover func() []byte) io.ReadSeekCloser {
	return &covered{src: src, size: size, cover: cover}
}

type covered struct {
	src   io.ReadSeekCloser
	size  int64
	cover func() []byte
	pos   int64 // what is read next of the song with its cover
	at    int64 // where src is

	head  []byte // what was read of its beginning
	begun bool   // the rest is known
	kind  songKind
	tag   int64 // where the ID3 tag that it begins with ends
	first int   // where the first frame is in it
	from  int64 // the song goes on from here after its cover
	own   bool  // it has a picture
	parts []part
}

type songKind int

const (
	otherKind  songKind = iota
	taggedKind          // an MP3 that begins with an ID3 tag
	bareKind            // an MP3 that doesn't
	flacKind            // a FLAC, perhaps after an ID3 tag
)

// part is a stretch of a song with its cover: data, or else n bytes, those of
// the song from from on, or zeros when that is < 0.
type part struct {
	data []byte
	from int64
	n    int64
}

func bytesPart(b []byte) part      { return part{data: b, n: int64(len(b))} }
func songPart(from, to int64) part { return part{from: from, n: to - from} }
func zeroPart(n int64) part        { return part{from: -1, n: n} }

func (c *covered) Seek(off int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		off += c.pos
	case io.SeekEnd:
		off += c.size + Room
	}
	if off < 0 {
		return 0, i18n.Error("negative offset")
	}
	c.pos = off
	return off, nil
}

func (c *covered) Close() error { return c.src.Close() }

func (c *covered) Read(p []byte) (int, error) {
	if c.pos >= c.size+Room {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	if !c.begun {
		if err := c.begin(); err != nil {
			return 0, err
		}
		c.begun = true
	}
	if c.kind != otherKind && c.pos >= c.from+Room {
		return c.song(p, c.pos-Room)
	}
	if c.parts == nil {
		c.parts = c.lay()
	}
	at := c.pos
	for _, q := range c.parts {
		if at >= q.n {
			at -= q.n
			continue
		}
		p = p[:min(int64(len(p)), q.n-at)]
		if q.data == nil && q.from >= 0 {
			return c.song(p, q.from+at)
		}
		if q.data != nil {
			copy(p, q.data[at:])
		} else {
			clear(p)
		}
		c.pos += int64(len(p))
		return len(p), nil
	}
	return 0, io.EOF
}

// song reads what the song itself has at off.
func (c *covered) song(p []byte, off int64) (n int, err error) {
	if off < int64(len(c.head)) {
		n = copy(p, c.head[off:])
		c.pos += int64(n)
		return n, nil
	}
	if c.at != off {
		if _, err := c.src.Seek(off, io.SeekStart); err != nil {
			return 0, err
		}
		c.at = off
	}
	n, err = c.src.Read(p)
	c.at += int64(n)
	c.pos += int64(n)
	if n > 0 && errors.Is(err, io.EOF) {
		err = nil // more may come after it
	}
	return n, err
}

// more has at least n bytes of the song's beginning in head, if it has as many.
func (c *covered) more(n int64) error {
	have := int64(len(c.head))
	if n = min(n, c.size); n <= have {
		return nil
	}
	if c.at != have {
		if _, err := c.src.Seek(have, io.SeekStart); err != nil {
			return err
		}
		c.at = have
	}
	head := make([]byte, n)
	copy(head, c.head)
	got, err := io.ReadFull(c.src, head[have:])
	c.at += int64(got)
	c.head = head[:have+int64(got)]
	return err
}

// begin reads as much of the song as tells what it is, and where a cover goes.
func (c *covered) begin() error {
	c.kind, c.tag, c.first, c.from, c.own = otherKind, 0, 0, 0, false
	if err := c.more(10); err != nil || len(c.head) < 10 {
		return err
	}
	if bytes.HasPrefix(c.head, []byte("ID3")) {
		return c.beginTagged()
	}
	if c.head[0] == 0 { // some have a few zeros first
		if err := c.more(HeadSize); err != nil {
			return err
		}
	}
	switch sound := bytes.TrimLeft(c.head, "\x00"); {
	case isFrame(sound):
		c.kind = bareKind
	case bytes.HasPrefix(c.head, []byte("fLaC")):
		return c.beginFLAC(0)
	}
	return nil
}

// isFrame tells if b begins with the header of a frame of an MP3.
func isFrame(b []byte) bool {
	return len(b) >= 4 && b[0] == 0xff && b[1]&0xe0 == 0xe0 && // where it begins
		b[1]&0x18 != 0x08 && b[1]&0x06 != 0 && b[2]&0xf0 != 0xf0 && b[2]&0x0c != 0x0c // which MPEG, layer, bit and sample rate
}

func (c *covered) beginTagged() error {
	version, flags := c.head[3], c.head[5]
	tag := 10 + int64(syncsafe(c.head[6:10]))
	known := map[byte]byte{2: 0x80, 3: 0xe0, 4: 0xe0}[version] // one with something after it (0x10) can't have zeros at its end
	if known == 0 || flags&^known != 0 || c.head[6]|c.head[7]|c.head[8]|c.head[9] >= 0x80 || tag > c.size {
		return nil
	}
	if err := c.more(min(tag, HeadSize) + 4); err != nil {
		return err
	}
	if tag <= HeadSize && bytes.HasPrefix(c.head[tag:], []byte("fLaC")) {
		return c.beginFLAC(tag)
	}
	first := 10
	if flags&0x40 != 0 && tag >= 14 { // an extended header, which only version 4 counts in its own size
		if first += syncsafe(c.head[10:14]); version == 3 {
			first += 4
		}
	}
	if int64(first) > min(tag, int64(len(c.head))) {
		return nil
	}
	c.kind, c.tag, c.first, c.from = taggedKind, tag, first, tag
	c.own = ReadTags(c.head).Picture
	return nil
}

func (c *covered) beginFLAC(at int64) error {
	if err := c.more(at + HeadSize); err != nil {
		return err
	}
	if b := c.head[at:]; len(b) < flacStart || b[4]&0x7f != 0 || !bytes.Equal(b[5:8], []byte{0, 0, 34}) {
		return nil
	}
	c.kind, c.tag, c.from = flacKind, at, at+flacStart
	c.own = ReadTags(c.head[at:]).Picture
	return nil
}

// flacStart is what every FLAC begins with: its name, and the block that tells
// how it sounds. The others may have any order.
const flacStart = 4 + 4 + 34

// lay lays the beginning of the song out with its cover, until where the song
// goes on as it is.
func (c *covered) lay() []part {
	if c.kind == otherKind {
		return []part{songPart(0, c.size), zeroPart(Room)}
	}
	var pic []byte
	if !c.own {
		pic = c.cover()
	}
	mime := "image/jpeg"
	if bytes.HasPrefix(pic, []byte("\x89PNG")) {
		mime = "image/png"
	}
	with := c.layTagged
	if c.kind == flacKind {
		with = c.layFLAC
	}
	parts, ok := with(pic, mime)
	if !ok { // too large
		parts, _ = with(nil, "")
	}
	return parts
}

// fill has parts end where the song goes on. It is false if they are longer.
func (c *covered) fill(parts []part) ([]part, bool) {
	left := c.from + Room
	for _, p := range parts {
		left -= p.n
	}
	return append(parts, zeroPart(left)), left >= 0
}

func (c *covered) layTagged(pic []byte, mime string) ([]part, bool) {
	header := []byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, 0}
	if c.kind == taggedKind {
		header = slices.Clone(c.head[:10])
	}
	version, stuffing := header[3], header[5]&0x80 != 0
	for i, size := 0, c.from+Room-10; i < 4; i++ {
		header[6+i] = byte(size>>(21-7*i)) & 0x7f
	}
	parts := []part{bytesPart(header)}
	if pic == nil {
		if c.tag > 10 {
			parts = append(parts, songPart(10, c.tag))
		}
		return c.fill(parts)
	}

	frame := []byte("\x00" + mime + "\x00\x03\x00") // in Latin-1, the front, described by nothing
	switch {
	case version == 2 && mime == "image/png":
		frame = []byte("\x00PNG\x03\x00")
	case version == 2:
		frame = []byte("\x00JPG\x03\x00")
	}
	if stuffing && version >= 4 {
		frame, pic = stuffed(append(frame, pic...)), nil
	}
	size := len(frame) + len(pic)
	switch version {
	case 2:
		frame = append([]byte{'P', 'I', 'C', byte(size >> 16), byte(size >> 8), byte(size)}, frame...)
	case 3:
		frame = append(binary.BigEndian.AppendUint32([]byte("APIC"), uint32(size)), append([]byte{0, 0}, frame...)...)
	default:
		h := []byte{'A', 'P', 'I', 'C', byte(size>>21) & 0x7f, byte(size>>14) & 0x7f, byte(size>>7) & 0x7f, byte(size) & 0x7f, 0, 0}
		if stuffing {
			h[9] = 2
		}
		frame = append(h, frame...)
	}
	if !stuffing || version >= 4 {
		if c.first > 10 {
			parts = append(parts, songPart(10, int64(c.first)))
		}
		if parts = append(parts, bytesPart(frame)); len(pic) > 0 {
			parts = append(parts, bytesPart(pic))
		}
		if c.tag > int64(c.first) {
			parts = append(parts, songPart(int64(c.first), c.tag))
		}
		return c.fill(parts)
	}
	// Here the whole tag is stuffed, and programs don't agree on what that does
	// to the sizes in it. It goes without, if all of it was read.
	if c.tag > int64(len(c.head)) {
		return nil, false
	}
	old := unstuffed(c.head[10:c.tag])
	if c.first-10 > len(old) {
		return nil, false
	}
	header[5] &^= 0x80
	return c.fill(append(parts, bytesPart(old[:c.first-10]), bytesPart(frame), bytesPart(pic), bytesPart(old[c.first-10:])))
}

// stuffed is what unstuffed undoes.
func stuffed(b []byte) []byte {
	out := make([]byte, 0, len(b)+len(b)/64)
	for i, v := range b {
		if out = append(out, v); v == 0xff && (i+1 == len(b) || b[i+1] == 0 || b[i+1] >= 0xe0) {
			out = append(out, 0)
		}
	}
	return out
}

func (c *covered) layFLAC(pic []byte, mime string) ([]part, bool) {
	start := slices.Clone(c.head[c.tag : c.tag+flacStart])
	last := start[4] & 0x80 // of the blocks before the sound
	start[4] &^= 0x80
	var parts []part
	if c.tag > 0 {
		parts = append(parts, songPart(0, c.tag))
	}
	parts = append(parts, bytesPart(start))
	left := int64(Room)
	if pic != nil {
		cfg, _, _ := image.DecodeConfig(bytes.NewReader(pic))
		about := binary.BigEndian.AppendUint32(nil, 3) // the front
		about = binary.BigEndian.AppendUint32(about, uint32(len(mime)))
		about = append(about, mime...)
		for _, n := range []int{0, cfg.Width, cfg.Height, 24, 0, len(pic)} { // described by nothing; its colors, and those of a palette
			about = binary.BigEndian.AppendUint32(about, uint32(n))
		}
		parts = append(parts, bytesPart(append(flacBlock(6, len(about)+len(pic)), about...)), bytesPart(pic))
		left -= int64(4 + len(about) + len(pic))
	}
	if left < 4 {
		return nil, false
	}
	block := flacBlock(1, int(left-4)) // of nothing
	block[0] |= last
	return append(parts, bytesPart(block), zeroPart(left-4)), true
}

func flacBlock(kind byte, size int) []byte {
	return []byte{kind, byte(size >> 16), byte(size >> 8), byte(size)}
}
