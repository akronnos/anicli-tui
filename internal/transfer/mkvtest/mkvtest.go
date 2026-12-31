// Package mkvtest makes up small Matroska files, for tests of what looks for
// damage in them and of what reads their tracks.
package mkvtest

import (
	"encoding/binary"
	"slices"
	"strconv"
	"strings"
)

const pace = 20 // milliseconds between two pieces of sound

// Episode is an MKV with seconds of Japanese audio, of which half a second is
// missing at each of holes, also in seconds.
func Episode(seconds int, holes ...int) []byte {
	track := element(0xAE, slices.Concat(
		element(0xD7, []byte{1}), element(0x83, []byte{2}),
		element(0x86, []byte("A_AAC")), element(0x22B59C, []byte("jpn"))))
	segment := element(0x1654AE6B, track)
	for s := range seconds {
		body := element(0xE7, binary.BigEndian.AppendUint32(nil, uint32(s*1000)))
		for ms := 0; ms < 1000; ms += pace {
			if ms >= 500 && slices.Contains(holes, s) {
				break
			}
			head := []byte{0x81, byte(ms >> 8), byte(ms), 0x80}
			body = append(body, element(0xA3, append(head, "sound "+string(rune('a'+s%26))+string(rune('a'+ms/pace%26))...))...)
		}
		segment = append(segment, element(0x1F43B675, body)...)
	}
	return append(element(0x1A45DFA3, element(0x4282, []byte("matroska"))), element(0x18538067, segment)...)
}

// Video is how an MKV with a picture and other tracks begins, with room for other things
// before what it says of them. Of each track it is told the language and the codec, and
// for subtitles how long their styles are: "jpn A_FLAC", "eng S_TEXT/ASS 5000".
func Video(room int, others ...string) []byte {
	number := func(id uint32, n int) []byte { return element(id, binary.BigEndian.AppendUint16(nil, uint16(n))) }
	tracks := element(0xAE, slices.Concat(number(0xD7, 1), element(0x83, []byte{1}), element(0x86, []byte("V_MPEGH/ISO/HEVC")),
		element(0xE0, slices.Concat(number(0xB0, 1920), number(0xBA, 1080)))))
	for i, other := range others {
		says := strings.Fields(other)
		kind, more := byte(2), element(0xE1, element(0x9F, []byte{2}))
		if len(says) > 2 {
			styles, _ := strconv.Atoi(says[2])
			kind, more = 17, element(0x63A2, make([]byte, styles))
		}
		tracks = append(tracks, element(0xAE, slices.Concat(number(0xD7, i+2), element(0x83, []byte{kind}),
			element(0x86, []byte(says[1])), element(0x22B59C, []byte(says[0])), more))...)
	}
	segment := append(element(0xEC, make([]byte, room)), element(0x1654AE6B, tracks)...)
	return append(element(0x1A45DFA3, element(0x4282, []byte("matroska"))), element(0x18538067, segment)...)
}

func element(id uint32, body []byte) []byte {
	raw := binary.BigEndian.AppendUint32(nil, id)
	for raw[0] == 0 {
		raw = raw[1:]
	}
	raw = binary.BigEndian.AppendUint64(raw, 1<<56|uint64(len(body)))
	return append(raw, body...)
}
