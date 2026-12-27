package inspect

import (
	"fmt"
	"strings"

	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
)

// ScoreBreakdown details each component contributing to the 0-100 quality score.
type ScoreBreakdown struct {
	Resolution    int // /25
	CodecAndDepth int // /25
	Bitrate       int // /20
	Audio         int // /15
	Subtitles     int // /15
}

type QualityScore struct {
	Total     int    // 0..100
	Grade     string // S, A, B, C, D
	Summary   string // concise PT-BR verdict
	Breakdown ScoreBreakdown
	Tags      []string // e.g. ["1080p", "HEVC 10-bit", "FLAC", "ASS+Fonts", "PT-BR", "Dual Audio"]
}

// Evaluate computes an anime-oriented quality score (0..100) from VideoInfo.
func Evaluate(info VideoInfo) QualityScore {
	var b ScoreBreakdown
	var tags []string

	// 1. Resolution (max 25)
	var v VideoStream
	hasVideo := len(info.Video) > 0
	if hasVideo {
		v = info.Video[0]
	}
	resH := effectiveHeight(v.Width, v.Height)
	switch {
	case resH >= 2160:
		b.Resolution = 25
		tags = append(tags, "4K")
	case resH >= 1080:
		b.Resolution = 24
		tags = append(tags, "1080p")
	case resH >= 720:
		b.Resolution = 17
		tags = append(tags, "720p")
	case resH >= 480:
		b.Resolution = 9
		tags = append(tags, "480p")
	case resH > 0:
		b.Resolution = 4
		tags = append(tags, fmt.Sprintf("%dp", resH))
	}

	// 2. Codec & Bit Depth / HDR (max 25)
	codecNorm := NormalizeVideoCodec(v.Codec)
	switch codecNorm {
	case "AV2", "H.266", "AV1":
		b.CodecAndDepth = 15
	case "HEVC":
		b.CodecAndDepth = 14
	case "VP9":
		b.CodecAndDepth = 12
	case "H.264":
		b.CodecAndDepth = 11
	case "":
		b.CodecAndDepth = 0
	default:
		b.CodecAndDepth = 5
	}

	depthTag := ""
	if v.BitDepth >= 10 {
		b.CodecAndDepth += 8
		depthTag = fmt.Sprintf("%d-bit", v.BitDepth)
	} else if v.BitDepth > 0 {
		b.CodecAndDepth += 3
	} else if hasVideo {
		// Unknown depth (e.g. basic fallback parser) -> neutral partial credit
		b.CodecAndDepth += 4
	}
	if v.HDR {
		b.CodecAndDepth += 2
		tags = append(tags, "HDR")
	}
	if b.CodecAndDepth > 25 {
		b.CodecAndDepth = 25
	}
	if codecNorm != "" {
		if depthTag != "" {
			tags = append(tags, codecNorm+" "+depthTag)
		} else {
			tags = append(tags, codecNorm)
		}
	}

	// 3. Bitrate efficiency normalized by resolution & codec (max 20)
	vBitrate := v.BitrateBPS
	if vBitrate <= 0 && info.OverallBitrateBPS > 0 {
		vBitrate = int64(float64(info.OverallBitrateBPS) * videoShare)
	}
	if vBitrate <= 0 && info.FileSize > 0 && info.DurationSec > 1 {
		vBitrate = VideoBitrate(info.FileSize, info.DurationSec)
	}
	if vBitrate > 0 && resH > 0 {
		switch ratio := Richness(v.Codec, resH, vBitrate); {
		case ratio >= 1.15:
			b.Bitrate = 20
		case ratio >= 0.85:
			b.Bitrate = 18
		case ratio >= Good:
			b.Bitrate = 15
		case ratio >= 0.40:
			b.Bitrate = 11
		case ratio >= 0.25:
			b.Bitrate = 7
		default:
			b.Bitrate = 4
		}
	} else if hasVideo {
		b.Bitrate = 11 // neutral when duration/bitrate unknown
	}

	// 4. Audio (max 15)
	bestAudioPts := 0
	bestAudioTag := ""
	hasPTAudio := false
	hasSurround := false
	has48k := false
	audioLangs := make(map[string]struct{})
	for _, a := range info.Audio {
		ac := normalizeAudioCodec(a.Codec)
		pts := 6
		switch ac {
		case "FLAC", "TrueHD", "DTS-HD MA", "PCM":
			pts = 12
		case "Opus":
			if a.BitrateBPS == 0 || a.BitrateBPS >= 128_000 {
				pts = 11
			} else {
				pts = 9
			}
		case "EAC3", "DTS":
			pts = 10
		case "AAC", "AC3":
			if a.BitrateBPS >= 192_000 || a.BitrateBPS == 0 {
				pts = 9
			} else {
				pts = 7
			}
		case "MP3", "Vorbis":
			pts = 5
		}
		if pts > bestAudioPts {
			bestAudioPts = pts
			bestAudioTag = ac
		}
		if a.Channels >= 6 {
			hasSurround = true
		}
		if a.SampleRate >= 48000 {
			has48k = true
		}
		if isPortuguese(a.Language, a.Title) {
			hasPTAudio = true
		}
		lang := strings.ToLower(strings.TrimSpace(a.Language))
		if lang != "" && lang != "und" {
			audioLangs[lang] = struct{}{}
		}
	}
	b.Audio = bestAudioPts
	if len(audioLangs) >= 2 || len(info.Audio) >= 2 {
		b.Audio += 2
		tags = append(tags, i18n.T("Dual/Multi Audio"))
	}
	if hasSurround {
		b.Audio += 1
	}
	if has48k {
		b.Audio += 1
	}
	if b.Audio > 15 {
		b.Audio = 15
	}
	if bestAudioTag != "" {
		tags = append(tags, bestAudioTag)
	}

	// 5. Subtitles & Anime Packaging Extras (max 15)
	bestSubPts := 0
	hasASS := false
	hasPTSub := false
	for _, s := range info.Subtitles {
		sc := normalizeSubCodec(s.Codec)
		pts := 4
		switch sc {
		case "ASS/SSA":
			pts = 9
			hasASS = true
		case "SRT", "WebVTT":
			pts = 6
		case "PGS", "VobSub":
			pts = 5
		}
		if pts > bestSubPts {
			bestSubPts = pts
		}
		if isPortuguese(s.Language, s.Title) {
			hasPTSub = true
		}
	}
	if len(info.Subtitles) == 0 && hasPTAudio {
		// Pure PT-BR dubbed release doesn't strictly need subs
		b.Subtitles = 8
	} else {
		b.Subtitles = bestSubPts
	}
	if hasPTSub || hasPTAudio {
		b.Subtitles += 3
		tags = append(tags, "PT-BR")
	}
	if hasASS && info.FontCount > 0 {
		b.Subtitles += 2
		tags = append(tags, i18n.T("ASS+Fonts"))
	} else if hasASS {
		tags = append(tags, "ASS")
	}
	if info.ChapterCount > 0 {
		b.Subtitles += 1
		tags = append(tags, i18n.T("Chapters"))
	}
	if b.Subtitles > 15 {
		b.Subtitles = 15
	}

	total := b.Resolution + b.CodecAndDepth + b.Bitrate + b.Audio + b.Subtitles
	if total > 100 {
		total = 100
	}

	var grade, summary string
	switch {
	case total >= 90:
		grade = "S"
		summary = i18n.T("Excellent (Blu-ray standard / archival)")
	case total >= 78:
		grade = "A"
		summary = i18n.T("Very good (high fidelity)")
	case total >= 64:
		grade = "B"
		summary = i18n.T("Good (fine to watch or archive)")
	case total >= 48:
		grade = "C"
		summary = i18n.T("Fair (compression or limited features)")
	default:
		grade = "D"
		summary = i18n.T("Low (reduced resolution/bitrate/tracks)")
	}

	return QualityScore{
		Total:     total,
		Grade:     grade,
		Summary:   summary,
		Breakdown: b,
		Tags:      tags,
	}
}

// Good is the Richness from which a video is good to watch and to keep. Below
// it, how hard it was compressed starts to show.
const Good = 0.60

// videoShare is about how much of a file is its video.
const videoShare = 0.85

// VideoBitrate is about how many bits a second the video of a file has.
func VideoBitrate(size int64, seconds float64) int64 {
	return int64(float64(size) * 8 / seconds * videoShare)
}

// Richness is how many bits a video has against those of a great encode from
// a Blu-ray: 1 is as many. Some codecs do the same with fewer.
func Richness(codec string, height int, bps int64) float64 {
	var kbps float64 // in H.264
	switch h := effectiveHeight(0, height); {
	case h >= 2160:
		kbps = 18000
	case h >= 1080:
		kbps = 6000
	case h >= 720:
		kbps = 3000
	default:
		kbps = 1200
	}
	switch NormalizeVideoCodec(codec) {
	case "AV2", "H.266", "AV1":
		kbps *= 0.55
	case "HEVC":
		kbps *= 0.60
	case "VP9":
		kbps *= 0.65
	case "H.264", "":
	default:
		kbps *= 1.4
	}
	return float64(bps) / 1000 / kbps
}

// SameSize reports whether pictures of a and b lines are of about the same
// size: a 1036 is a 1080 without its black bars.
func SameSize(a, b int) bool { return effectiveHeight(0, a) == effectiveHeight(0, b) }

func effectiveHeight(w, h int) int {
	if h >= 2000 || w >= 3600 {
		return 2160
	}
	if h >= 1000 || w >= 1800 {
		return 1080
	}
	if h >= 680 || w >= 1200 {
		return 720
	}
	if h >= 440 || w >= 700 {
		return 480
	}
	return h
}

// NormalizeVideoCodec maps container CodecIDs, FFprobe codec names, and
// FFmpeg encoder names (e.g., libx265, hevc_nvenc, V_MPEGH/ISO/HEVC) to a
// canonical codec family such as "HEVC", "H.264", "AV1", "AV2", "H.266", or "VP9".
func NormalizeVideoCodec(c string) string {
	return config.NormalizeVideoCodec(c)
}

// NormalizeAudioCodec maps an audio codec name, as ffprobe, Matroska or an
// FFmpeg encoder names it (e.g. "eac3", "A_OPUS", "libopus"), to a canonical
// name such as "AAC", "Opus", "EAC3", "FLAC" or "DTS-HD MA".
func NormalizeAudioCodec(c string) string { return normalizeAudioCodec(c) }

func normalizeAudioCodec(c string) string {
	u := strings.ToUpper(strings.TrimSpace(c))
	switch {
	case strings.Contains(u, "FLAC"):
		return "FLAC"
	case strings.Contains(u, "TRUEHD"):
		return "TrueHD"
	case strings.Contains(u, "DTS-HD") || strings.Contains(u, "DTSHD"):
		return "DTS-HD MA"
	case strings.Contains(u, "DTS"):
		return "DTS"
	case strings.Contains(u, "OPUS"):
		return "Opus"
	case strings.Contains(u, "EAC3") || strings.Contains(u, "E-AC-3") || strings.Contains(u, "EC-3"):
		return "EAC3"
	case strings.Contains(u, "AC3") || strings.Contains(u, "AC-3"):
		return "AC3"
	case strings.Contains(u, "AAC") || strings.Contains(u, "MP4A"):
		return "AAC"
	case strings.Contains(u, "PCM"):
		return "PCM"
	case strings.Contains(u, "VORBIS"):
		return "Vorbis"
	case strings.Contains(u, "MP3") || strings.Contains(u, "MPEG/L3"):
		return "MP3"
	default:
		return u
	}
}

func normalizeSubCodec(c string) string {
	u := strings.ToUpper(strings.TrimSpace(c))
	switch {
	case strings.Contains(u, "ASS") || strings.Contains(u, "SSA"):
		return "ASS/SSA"
	case strings.Contains(u, "SUBRIP") || strings.Contains(u, "SRT") || strings.Contains(u, "UTF8") || strings.Contains(u, "TX3G"):
		return "SRT"
	case strings.Contains(u, "WEBVTT") || strings.Contains(u, "VTT"):
		return "WebVTT"
	case strings.Contains(u, "PGS") || strings.Contains(u, "HDMV"):
		return "PGS"
	case strings.Contains(u, "VOBSUB") || strings.Contains(u, "DVD_SUBTITLE"):
		return "VobSub"
	default:
		return u
	}
}

func isPortuguese(lang, title string) bool {
	l := strings.ToLower(strings.TrimSpace(lang))
	t := strings.ToLower(strings.TrimSpace(title))
	if l == "por" || l == "pt" || l == "pt-br" || l == "pob" || l == "ptb" || strings.HasPrefix(l, "pt-") || strings.HasPrefix(l, "pt_") {
		return true
	}
	for _, kw := range []string{"portugu", "pt-br", "ptbr", "pt_br", "brasil", "brazil", "dublado"} {
		if strings.Contains(t, kw) {
			return true
		}
	}
	return false
}

// IsPortuguese reports whether a track's language tag or title says
// Portuguese.
func IsPortuguese(lang, title string) bool { return isPortuguese(lang, title) }
