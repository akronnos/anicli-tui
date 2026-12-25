package albums

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
	"unicode/utf16"

	"anicli-tui/internal/albums/albumstest"

	"golang.org/x/text/encoding/japanese"
)

// tag is an ID3 tag of that version with those frames.
func tag(version, flags byte, frames ...[]byte) []byte {
	body := bytes.Join(frames, nil)
	return append([]byte{'I', 'D', '3', version, 0, flags, byte(len(body) >> 21), byte(len(body) >> 14 & 0x7f), byte(len(body) >> 7 & 0x7f), byte(len(body) & 0x7f)}, body...)
}

// frame is one, as each version writes it.
func frame(version byte, id string, flags byte, text []byte) []byte {
	n := len(text)
	switch version {
	case 2:
		return append([]byte{id[0], id[1], id[2], byte(n >> 16), byte(n >> 8), byte(n)}, text...)
	case 3:
		return append(append(binary.BigEndian.AppendUint32([]byte(id), uint32(n)), 0, flags), text...)
	}
	return append([]byte{id[0], id[1], id[2], id[3], byte(n >> 21), byte(n >> 14 & 0x7f), byte(n >> 7 & 0x7f), byte(n & 0x7f), 0, flags}, text...)
}

func utf16Text(s string, order binary.AppendByteOrder, mark bool) []byte {
	out := []byte{2}
	if mark {
		out = order.AppendUint16([]byte{1}, 0xfeff)
	}
	for _, u := range utf16.Encode([]rune(s)) {
		out = order.AppendUint16(out, u)
	}
	return out
}

func latin(s string) []byte { return append([]byte{0}, s...) }

func utf(s string) []byte { return append([]byte{3}, s...) }

// flacTag is the beginning of a FLAC with those comments.
func flacTag(picture int, comments ...string) []byte {
	le := func(b []byte, s string) []byte {
		return append(binary.LittleEndian.AppendUint32(b, uint32(len(s))), s...)
	}
	block := func(kind byte, body []byte) []byte {
		return append([]byte{kind, byte(len(body) >> 16), byte(len(body) >> 8), byte(len(body))}, body...)
	}
	text := le(nil, "reference libFLAC")
	text = binary.LittleEndian.AppendUint32(text, uint32(len(comments)))
	for _, c := range comments {
		text = le(text, c)
	}
	out := append([]byte("fLaC"), block(0, make([]byte, 34))...)
	if picture > 0 {
		out = append(out, block(6, make([]byte, picture))...)
	}
	return append(append(out, block(4|0x80, text)...), "sound"...)
}

func TestReadTags(t *testing.T) {
	sjis, err := japanese.ShiftJIS.NewEncoder().String("鈴木このみ")
	if err != nil {
		t.Fatal(err)
	}
	picture := append([]byte{0}, make([]byte, 2000)...)
	redo := Tags{Album: "Redo", Artist: "鈴木このみ", Year: 2016}
	// Zeros after each 0xff, as in a tag that must not look like sound.
	stuffed := func(b []byte) []byte { return bytes.ReplaceAll(b, []byte{0xff}, []byte{0xff, 0}) }
	for name, c := range map[string]struct {
		head []byte
		want Tags
	}{
		"2.2":              {tag(2, 0, frame(2, "TAL", 0, latin("Redo\x00")), frame(2, "TP1", 0, latin("One")), frame(2, "TYE", 0, latin("2016"))), Tags{Album: "Redo", Artist: "One", Year: 2016}},
		"2.2 with picture": {tag(2, 0, frame(2, "PIC", 0, picture), frame(2, "TAL", 0, latin("Redo"))), Tags{Album: "Redo", Picture: true}},
		"2.3, UTF-16":      {tag(3, 0, frame(3, "TALB", 0, utf16Text("Redo", binary.LittleEndian, true)), frame(3, "TPE1", 0, utf16Text("鈴木このみ", binary.BigEndian, true)), frame(3, "TYER", 0, latin("2016"))), redo},
		"2.3, Shift JIS":   {tag(3, 0, frame(3, "TALB", 0, latin("Redo")), frame(3, "TPE1", 0, latin(sjis)), frame(3, "TYER", 0, latin("2016-05-25"))), redo},
		"2.3, UTF-8":       {tag(3, 0, frame(3, "TALB", 0, latin("Redo")), frame(3, "TPE1", 0, latin("鈴木このみ")), frame(3, "TYER", 0, latin("2016"))), redo}, // though it says Latin-1
		"2.3, Latin-1":     {tag(3, 0, frame(3, "TALB", 0, latin("Caf\xe9"))), Tags{Album: "Café"}},
		"2.3, stuffed":     {tag(3, 0x80, stuffed(frame(3, "TPE1", 0, utf16Text("鈴木このみ", binary.LittleEndian, true))), frame(3, "TALB", 0, latin("Redo")), frame(3, "TYER", 0, latin("2016"))), redo},
		"2.3, extended":    {tag(3, 0x40, []byte{0, 0, 0, 6, 0, 0, 0, 0, 0, 0}, frame(3, "TALB", 0, latin("Redo"))), Tags{Album: "Redo"}},
		"2.4":              {tag(4, 0, frame(4, "TALB", 0, utf("Redo")), frame(4, "TPE1", 0, utf16Text("鈴木このみ", binary.BigEndian, false)), frame(4, "TDRC", 0, utf("2016-05-25T00:00")), frame(4, "APIC", 0, picture)), Tags{Album: "Redo", Artist: "鈴木このみ", Year: 2016, Picture: true}},
		"2.4, stuffed":     {tag(4, 0x80, frame(4, "TPE1", 3, append([]byte{0, 0, 0, 13}, stuffed(utf16Text("鈴木このみ", binary.LittleEndian, true))...)), frame(4, "TALB", 0, utf("Redo")), frame(4, "TDRC", 0, utf("2016"))), redo},
		"2.4, extended":    {tag(4, 0x40, []byte{0, 0, 0, 6, 1, 0}, frame(4, "TALB", 0, utf("Redo"))), Tags{Album: "Redo"}},
		"of the album":     {tag(3, 0, frame(3, "TPE1", 0, latin("One")), frame(3, "TPE2", 0, latin("The Band"))), Tags{Artist: "The Band"}},
		"of several":       {tag(3, 0, frame(3, "TPE1", 0, latin("One\x00Two")), frame(3, "TPE2", 0, latin("Various Artists"))), Tags{Artist: "One"}},
		"with an icon":     {tag(3, 0, frame(3, "APIC", 0, make([]byte, 200)), frame(3, "TALB", 0, latin("Redo"))), Tags{Album: "Redo"}},
		"with no year":     {tag(3, 0, frame(3, "TYER", 0, latin("0")), frame(3, "TDRC", 0, latin("99999")), frame(3, "TALB", 0, latin("Redo"))), Tags{Album: "Redo"}},
		"of the stand-in":  {albumstest.MP3("TALB", "Redo", "TPE1", "鈴木このみ", "TYER", "2016"), redo},
		"FLAC":             {flacTag(0, "TITLE=x", "album=Redo", "ARTIST=鈴木このみ", "DATE=2016-05-25"), redo},
		"FLAC, picture":    {flacTag(3000, "ALBUM=Redo", "ALBUMARTIST=鈴木このみ", "ARTIST=Other", "YEAR=2016"), Tags{Album: "Redo", Artist: "鈴木このみ", Year: 2016, Picture: true}},
		"sound":            {[]byte("\xff\xfb\xb0\x04sound"), Tags{}},
		"nothing":          {nil, Tags{}},
	} {
		if got := ReadTags(c.head); got != c.want {
			t.Errorf("%s: %+v, not %+v", name, got, c.want)
		}
	}
	// A picture that is larger than what was read is one too, and the names
	// that came before it count.
	big := tag(3, 0, frame(3, "TALB", 0, latin("Redo")), frame(3, "APIC", 0, make([]byte, 300<<10)))
	if got := ReadTags(big[:HeadSize]); got != (Tags{Album: "Redo", Picture: true}) {
		t.Errorf("cut in the picture: %+v", got)
	}
}

// Files of the cloud are what they are: none may stop a download.
func FuzzReadTags(f *testing.F) {
	for _, version := range []byte{2, 3, 4} {
		id := map[byte]string{2: "TAL"}[version]
		if id == "" {
			id = "TALB"
		}
		for _, flags := range []byte{0, 0x40, 0x80, 0xc0} {
			whole := tag(version, flags, frame(version, id, 3, utf16Text("Redo", binary.LittleEndian, true)), frame(version, id, 0, latin("x")))
			for n := 0; n <= len(whole); n += 3 {
				f.Add(whole[:n])
			}
		}
	}
	song := flacTag(600, "ALBUM=Redo", "ARTIST=One")
	for n := 0; n <= len(song); n += 5 {
		f.Add(song[:n])
	}
	f.Fuzz(func(t *testing.T, head []byte) {
		if got := ReadTags(head); strings.ContainsRune(got.Album+got.Artist, 0) || got.Year < 0 {
			t.Errorf("%+v", got)
		}
	})
}
