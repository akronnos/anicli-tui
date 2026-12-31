// Package mkvtest makes up small Matroska files, for tests of what looks for
// damage in them.
package mkvtest

import (
	"encoding/binary"
	"slices"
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

func element(id uint32, body []byte) []byte {
	raw := binary.BigEndian.AppendUint32(nil, id)
	for raw[0] == 0 {
		raw = raw[1:]
	}
	raw = binary.BigEndian.AppendUint64(raw, 1<<56|uint64(len(body)))
	return append(raw, body...)
}
