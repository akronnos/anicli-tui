package inspect

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"

	"anicli-tui/internal/i18n"
)

// ParseMKVHeader parses Matroska / WebM EBML header elements (Info, Tracks,
// Chapters, Attachments) from a prefix slice (typically 128–512 KiB) without
// requiring ffprobe.
func ParseMKVHeader(buf []byte, fileSize int64) (VideoInfo, error) {
	if len(buf) < 4 || !bytes.Equal(buf[:4], []byte{0x1A, 0x45, 0xDF, 0xA3}) {
		return VideoInfo{}, i18n.Error("EBML/MKV signature not found")
	}
	info := VideoInfo{
		Container: "Matroska / MKV",
		FileSize:  fileSize,
		Engine:    i18n.T("native (EBML)"),
	}

	pos := 0
	var timecodeScale float64 = 1_000_000 // default 1ms in ns
	var durationUnits float64

	// Walk top-level elements (EBML header, then Segment).
	for pos < len(buf) {
		id, n1, ok := readEBMLID(buf[pos:])
		if !ok {
			break
		}
		pos += n1
		size, unknown, n2, ok := readEBMLSize(buf[pos:])
		if !ok {
			break
		}
		pos += n2

		// Segment ID = 0x18538067
		if id == 0x18538067 {
			segEnd := len(buf)
			if !unknown && int64(pos)+size < int64(segEnd) {
				segEnd = pos + int(size)
			}
			parseMKVSegment(buf[pos:segEnd], &info, &timecodeScale, &durationUnits)
			break
		}
		if unknown || int64(pos)+size > int64(len(buf)) {
			break
		}
		pos += int(size)
	}

	if durationUnits > 0 {
		info.DurationSec = (durationUnits * timecodeScale) / 1e9
		if info.DurationSec > 0 && fileSize > 0 {
			info.OverallBitrateBPS = int64((float64(fileSize) * 8.0) / info.DurationSec)
		}
	}
	if len(info.Video) == 0 && len(info.Audio) == 0 && len(info.Subtitles) == 0 {
		return info, i18n.Error("no track found in the MKV header that was read")
	}
	info.Score = Evaluate(info)
	return info, nil
}

func parseMKVSegment(seg []byte, info *VideoInfo, timecodeScale, durationUnits *float64) {
	pos := 0
	for pos < len(seg) {
		id, n1, ok := readEBMLID(seg[pos:])
		if !ok {
			break
		}
		pos += n1
		size, unknown, n2, ok := readEBMLSize(seg[pos:])
		if !ok {
			break
		}
		pos += n2

		// Stop once we hit Cluster (media frames begin)
		if id == 0x1F43B675 {
			break
		}

		avail := len(seg) - pos
		elemLen := avail
		if !unknown && size < int64(avail) {
			elemLen = int(size)
		}
		body := seg[pos : pos+elemLen]

		switch id {
		case 0x1549A966: // Info
			parseMKVInfo(body, timecodeScale, durationUnits)
		case 0x1654AE6B: // Tracks
			parseMKVTracks(body, info)
			if !unknown {
				info.Missing = max(0, size-int64(avail))
			}
		case 0x1941A469: // Attachments
			info.FontCount += countMKVAttachments(body)
		case 0x1043A770: // Chapters
			info.ChapterCount += countMKVChapters(body)
		}

		if unknown || int64(pos)+size > int64(len(seg)) {
			break
		}
		pos += int(size)
	}
}

func parseMKVInfo(body []byte, timecodeScale, durationUnits *float64) {
	pos := 0
	for pos < len(body) {
		id, n1, ok := readEBMLID(body[pos:])
		if !ok {
			break
		}
		pos += n1
		size, unknown, n2, ok := readEBMLSize(body[pos:])
		if !ok || unknown || int64(pos)+size > int64(len(body)) {
			break
		}
		pos += n2
		val := body[pos : pos+int(size)]
		switch id {
		case 0x2AD7B1: // TimestampScale
			if u := readUintBE(val); u > 0 {
				*timecodeScale = float64(u)
			}
		case 0x4489: // Duration (4 or 8 byte IEEE float)
			if len(val) == 4 {
				*durationUnits = float64(math.Float32frombits(binary.BigEndian.Uint32(val)))
			} else if len(val) == 8 {
				*durationUnits = math.Float64frombits(binary.BigEndian.Uint64(val))
			}
		}
		pos += int(size)
	}
}

func parseMKVTracks(body []byte, info *VideoInfo) {
	pos := 0
	for pos < len(body) {
		id, n1, ok := readEBMLID(body[pos:])
		if !ok {
			break
		}
		pos += n1
		size, unknown, n2, ok := readEBMLSize(body[pos:])
		if !ok || unknown || int64(pos)+size > int64(len(body)) {
			break
		}
		pos += n2
		if id == 0xAE { // TrackEntry
			parseMKVTrackEntry(body[pos:pos+int(size)], info)
		}
		pos += int(size)
	}
}

func parseMKVTrackEntry(entry []byte, info *VideoInfo) {
	var (
		trackType  uint64
		codecID    string
		name       string
		lang       string
		langBCP47  string
		isDefault  = true
		isForced   = false
		width      int
		height     int
		channels   int
		sampleRate int
		bitDepth   int
		fps        float64
	)
	pos := 0
	for pos < len(entry) {
		id, n1, ok := readEBMLID(entry[pos:])
		if !ok {
			break
		}
		pos += n1
		size, unknown, n2, ok := readEBMLSize(entry[pos:])
		if !ok || unknown || int64(pos)+size > int64(len(entry)) {
			break
		}
		pos += n2
		val := entry[pos : pos+int(size)]
		switch id {
		case 0x83: // TrackType (1=video, 2=audio, 17=subtitle)
			trackType = readUintBE(val)
		case 0x86: // CodecID
			codecID = strings.TrimRight(string(val), "\x00")
		case 0x536E: // Name
			name = strings.TrimRight(string(val), "\x00")
		case 0x22B59C: // Language
			lang = strings.TrimRight(string(val), "\x00")
		case 0x22B59D: // LanguageBCP47
			langBCP47 = strings.TrimRight(string(val), "\x00")
		case 0x88: // FlagDefault
			isDefault = readUintBE(val) != 0
		case 0x55AA: // FlagForced
			isForced = readUintBE(val) != 0
		case 0x23E383: // DefaultDuration (ns per frame)
			if ns := readUintBE(val); ns > 0 {
				fps = 1e9 / float64(ns)
			}
		case 0xE0: // Video sub-element
			parseMKVVideoElem(val, &width, &height, &bitDepth)
		case 0xE1: // Audio sub-element
			parseMKVAudioElem(val, &channels, &sampleRate)
		}
		pos += int(size)
	}
	if langBCP47 != "" {
		lang = langBCP47
	}
	if lang == "" {
		lang = "und"
	}

	switch trackType {
	case 1: // Video
		info.Video = append(info.Video, VideoStream{
			Codec:    cleanMKVCodecID(codecID),
			Width:    width,
			Height:   height,
			FPS:      fps,
			BitDepth: bitDepth,
			Language: lang,
			Title:    name,
			Default:  isDefault,
		})
	case 2: // Audio
		if channels == 0 {
			channels = 2
		}
		info.Audio = append(info.Audio, AudioStream{
			Codec:      cleanMKVCodecID(codecID),
			Channels:   channels,
			SampleRate: sampleRate,
			Language:   lang,
			Title:      name,
			Default:    isDefault,
			Forced:     isForced,
		})
	case 17: // Subtitle
		info.Subtitles = append(info.Subtitles, SubtitleStream{
			Codec:    cleanMKVCodecID(codecID),
			Language: lang,
			Title:    name,
			Default:  isDefault,
			Forced:   isForced,
		})
	}
}

func parseMKVVideoElem(body []byte, w, h, bitDepth *int) {
	pos := 0
	for pos < len(body) {
		id, n1, ok := readEBMLID(body[pos:])
		if !ok {
			break
		}
		pos += n1
		size, unknown, n2, ok := readEBMLSize(body[pos:])
		if !ok || unknown || int64(pos)+size > int64(len(body)) {
			break
		}
		pos += n2
		val := body[pos : pos+int(size)]
		switch id {
		case 0xB0: // PixelWidth
			*w = int(readUintBE(val))
		case 0xBA: // PixelHeight
			*h = int(readUintBE(val))
		case 0x55B0: // Colour
			// Look for BitsPerChannel (0x55B2)
			cpos := 0
			for cpos < len(val) {
				cid, cn1, cok := readEBMLID(val[cpos:])
				if !cok {
					break
				}
				cpos += cn1
				csz, cunk, cn2, cok := readEBMLSize(val[cpos:])
				if !cok || cunk || int64(cpos)+csz > int64(len(val)) {
					break
				}
				cpos += cn2
				if cid == 0x55B2 {
					*bitDepth = int(readUintBE(val[cpos : cpos+int(csz)]))
				}
				cpos += int(csz)
			}
		}
		pos += int(size)
	}
}

func parseMKVAudioElem(body []byte, ch, sr *int) {
	pos := 0
	for pos < len(body) {
		id, n1, ok := readEBMLID(body[pos:])
		if !ok {
			break
		}
		pos += n1
		size, unknown, n2, ok := readEBMLSize(body[pos:])
		if !ok || unknown || int64(pos)+size > int64(len(body)) {
			break
		}
		pos += n2
		val := body[pos : pos+int(size)]
		switch id {
		case 0x9F: // Channels
			*ch = int(readUintBE(val))
		case 0xB5: // SamplingFrequency (float)
			if len(val) == 4 {
				*sr = int(math.Float32frombits(binary.BigEndian.Uint32(val)))
			} else if len(val) == 8 {
				*sr = int(math.Float64frombits(binary.BigEndian.Uint64(val)))
			}
		}
		pos += int(size)
	}
}

func countMKVAttachments(body []byte) int {
	count := 0
	pos := 0
	for pos < len(body) {
		id, n1, ok := readEBMLID(body[pos:])
		if !ok {
			break
		}
		pos += n1
		size, unknown, n2, ok := readEBMLSize(body[pos:])
		if !ok || unknown || int64(pos)+size > int64(len(body)) {
			break
		}
		pos += n2
		if id == 0x61A7 { // AttachedFile
			count++
		}
		pos += int(size)
	}
	return count
}

func countMKVChapters(body []byte) int {
	// Count ChapterAtom occurrences (0xB6) recursively up to 2 levels
	count := 0
	pos := 0
	for pos < len(body) {
		id, n1, ok := readEBMLID(body[pos:])
		if !ok {
			break
		}
		pos += n1
		size, unknown, n2, ok := readEBMLSize(body[pos:])
		if !ok || unknown || int64(pos)+size > int64(len(body)) {
			break
		}
		pos += n2
		if id == 0x45B9 { // EditionEntry
			count += countMKVChapters(body[pos : pos+int(size)])
		} else if id == 0xB6 { // ChapterAtom
			count++
		}
		pos += int(size)
	}
	return count
}

func cleanMKVCodecID(id string) string {
	switch id {
	case "V_MPEGH/ISO/HEVC":
		return "HEVC"
	case "V_MPEG4/ISO/AVC":
		return "H.264"
	case "V_AV1":
		return "AV1"
	case "V_VP9":
		return "VP9"
	case "A_FLAC":
		return "FLAC"
	case "A_OPUS":
		return "Opus"
	case "A_AAC", "A_AAC/MPEG4/LC", "A_AAC/MPEG2/LC":
		return "AAC"
	case "A_AC3":
		return "AC3"
	case "A_EAC3":
		return "EAC3"
	case "A_DTS":
		return "DTS"
	case "A_TRUEHD":
		return "TrueHD"
	case "A_VORBIS":
		return "Vorbis"
	case "S_TEXT/ASS", "S_TEXT/SSA":
		return "ASS/SSA"
	case "S_TEXT/UTF8":
		return "SRT"
	case "S_TEXT/WEBVTT":
		return "WebVTT"
	case "S_HDMV/PGS":
		return "PGS"
	case "S_VOBSUB":
		return "VobSub"
	default:
		s := strings.TrimPrefix(id, "V_")
		s = strings.TrimPrefix(s, "A_")
		s = strings.TrimPrefix(s, "S_")
		return s
	}
}

func readEBMLID(b []byte) (uint64, int, bool) {
	if len(b) == 0 || b[0] == 0 {
		return 0, 0, false
	}
	first := b[0]
	length := 1
	mask := byte(0x80)
	for length <= 4 && (first&mask) == 0 {
		mask >>= 1
		length++
	}
	if length > 4 || length > len(b) {
		return 0, 0, false
	}
	var val uint64
	for i := 0; i < length; i++ {
		val = (val << 8) | uint64(b[i])
	}
	return val, length, true
}

func readEBMLSize(b []byte) (int64, bool, int, bool) {
	if len(b) == 0 || b[0] == 0 {
		return 0, false, 0, false
	}
	first := b[0]
	length := 1
	mask := byte(0x80)
	for length <= 8 && (first&mask) == 0 {
		mask >>= 1
		length++
	}
	if length > 8 || length > len(b) {
		return 0, false, 0, false
	}
	val := uint64(first & (mask - 1))
	allOnes := val == uint64(mask-1)
	for i := 1; i < length; i++ {
		val = (val << 8) | uint64(b[i])
		if b[i] != 0xFF {
			allOnes = false
		}
	}
	return int64(val), allOnes, length, true
}

func readUintBE(b []byte) uint64 {
	var v uint64
	for _, x := range b {
		v = (v << 8) | uint64(x)
	}
	return v
}
