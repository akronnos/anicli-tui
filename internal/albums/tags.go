package albums

import (
	"bytes"
	"encoding/binary"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding/japanese"
)

// HeadSize is how much of a song tells its tags: they come first, and what
// is after a picture doesn't matter any more.
const HeadSize = 64 << 10

// Tags are what a song says of its album.
type Tags struct {
	Album, Artist string
	Year          int
	Picture       bool // there is one inside, which players show
}

// ReadTags reads them from the beginning of an MP3 or a FLAC. Of other files
// nothing is known.
func ReadTags(head []byte) Tags {
	switch {
	case bytes.HasPrefix(head, []byte("ID3")):
		return id3(head)
	case bytes.HasPrefix(head, []byte("fLaC")):
		return flac(head[4:])
	}
	return Tags{}
}

// id3 reads an ID3v2 tag. head may end anywhere in it.
func id3(head []byte) (t Tags) {
	if len(head) < 10 {
		return t
	}
	version, body := head[3], head[10:]
	if size := syncsafe(head[6:10]); size < len(body) {
		body = body[:size]
	}
	if head[5]&0x40 != 0 && len(body) >= 4 { // an extended header, which only version 4 counts in its own size
		skip := syncsafe(body[:4])
		if version == 3 {
			skip = int(binary.BigEndian.Uint32(body)) + 4
		}
		body = body[min(max(skip, 0), len(body)):]
	}
	name, header := 4, 10
	if version == 2 {
		name, header = 3, 6
	}
	stuffed := head[5]&0x80 != 0
	if stuffed && version < 4 { // as a whole; later ones have it in each part
		body = unstuffed(body)
	}
	var artist string
	for len(body) >= header && body[0] != 0 {
		id, size, flags := string(body[:name]), 0, byte(0)
		switch version {
		case 2:
			size = int(body[3])<<16 | int(body[4])<<8 | int(body[5])
		case 3:
			size = int(binary.BigEndian.Uint32(body[4:]))
		default:
			size, flags = syncsafe(body[4:8]), body[9]
		}
		body = body[header:]
		if size < 0 {
			break
		}
		text := body[:min(size, len(body))]
		if flags&1 != 0 { // its length comes first
			text = text[min(4, len(text)):]
		}
		if version >= 4 && (stuffed || flags&2 != 0) {
			text = unstuffed(text)
		}
		switch id {
		case "APIC", "PIC":
			t.Picture = t.Picture || size > 512 // an empty one, or an icon, isn't a cover
		case "TALB", "TAL":
			t.Album = id3Text(text)
		case "TPE1", "TP1":
			artist = id3Text(text)
		case "TPE2", "TP2":
			t.Artist = id3Text(text)
		case "TYER", "TYE", "TDRC", "TDRL":
			t.Year = max(t.Year, year(id3Text(text)))
		}
		body = body[min(size, len(body)):]
	}
	t.pickArtist(artist)
	return t
}

// unstuffed takes out the zeros that some programs put after each 0xff, so
// that nothing in a tag looks like sound.
func unstuffed(b []byte) []byte { return bytes.ReplaceAll(b, []byte{0xff, 0}, []byte{0xff}) }

func syncsafe(b []byte) int {
	return int(b[0]&0x7f)<<21 | int(b[1]&0x7f)<<14 | int(b[2]&0x7f)<<7 | int(b[3]&0x7f)
}

func id3Text(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	kind, b := b[0], b[1:]
	var s string
	switch kind {
	case 1, 2: // UTF-16, with a byte order mark or big endian
		order := binary.ByteOrder(binary.BigEndian)
		if bytes.HasPrefix(b, []byte{0xff, 0xfe}) {
			order, b = binary.LittleEndian, b[2:]
		} else if bytes.HasPrefix(b, []byte{0xfe, 0xff}) {
			b = b[2:]
		}
		units := make([]uint16, 0, len(b)/2)
		for ; len(b) >= 2; b = b[2:] {
			units = append(units, order.Uint16(b))
		}
		s = string(utf16.Decode(units))
	case 0:
		s = plain(b)
	default:
		s = strings.ToValidUTF8(string(b), "")
	}
	s, _, _ = strings.Cut(s, "\x00") // the first of several values
	return strings.TrimSpace(s)
}

// plain reads text that says it is Latin-1. In old files from Japan it is
// Shift JIS all the same.
func plain(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	if s, err := japanese.ShiftJIS.NewDecoder().Bytes(b); err == nil && !bytes.ContainsRune(s, utf8.RuneError) && japaneseText(string(s)) {
		return string(s)
	}
	out := make([]rune, len(b))
	for i, c := range b {
		out[i] = rune(c)
	}
	return string(out)
}

// flac reads the blocks before the sound.
func flac(b []byte) (t Tags) {
	var artist string
	for last := false; !last && len(b) >= 4; {
		kind, size := b[0]&0x7f, int(b[1])<<16|int(b[2])<<8|int(b[3])
		last, b = b[0]&0x80 != 0, b[4:]
		switch body := b[:min(size, len(b))]; kind {
		case 6:
			t.Picture = t.Picture || size > 512
		case 4:
			next := func() []byte {
				if len(body) < 4 {
					body = nil
					return nil
				}
				n := min(int(binary.LittleEndian.Uint32(body)), len(body)-4)
				out := body[4 : 4+max(n, 0)]
				body = body[4+max(n, 0):]
				return out
			}
			next() // who wrote it
			if len(body) < 4 {
				break
			}
			for body = body[4:]; len(body) >= 4; {
				key, value, _ := strings.Cut(strings.ToValidUTF8(string(next()), ""), "=")
				switch strings.ToUpper(key) {
				case "ALBUM":
					t.Album = strings.TrimSpace(value)
				case "ARTIST":
					artist = strings.TrimSpace(value)
				case "ALBUMARTIST", "ALBUM ARTIST":
					t.Artist = strings.TrimSpace(value)
				case "DATE", "YEAR":
					t.Year = max(t.Year, year(value))
				}
			}
		}
		b = b[min(size, len(b)):]
	}
	t.pickArtist(artist)
	return t
}

// pickArtist takes the song's artist when the album's says nothing.
func (t *Tags) pickArtist(artist string) {
	if n := fold(t.Artist); n == "" || n == "va" || n == "variousartists" || n == "various" {
		t.Artist = artist
	}
}

// year is that of a date, 0 when it has none.
func year(date string) int {
	date = strings.TrimSpace(date)
	if len(date) < 4 {
		return 0
	}
	n, _ := strconv.Atoi(date[:4])
	if n < 1950 || n > 2100 {
		return 0
	}
	return n
}
