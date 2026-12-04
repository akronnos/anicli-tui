package inspect

import (
	"fmt"
	"strings"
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
	Total     int            // 0..100
	Grade     string         // S, A, B, C, D
	Summary   string         // concise PT-BR verdict
	Breakdown ScoreBreakdown
	Tags      []string // e.g. ["1080p", "HEVC 10-bit", "FLAC", "ASS+Fontes", "PT-BR", "Dual Áudio"]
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
	codecEff := 1.0 // relative bitrate efficiency vs H.264
	switch codecNorm {
	case "AV1":
		b.CodecAndDepth = 15
		codecEff = 0.55
	case "HEVC":
		b.CodecAndDepth = 14
		codecEff = 0.60
	case "VP9":
		b.CodecAndDepth = 12
		codecEff = 0.65
	case "H.264":
		b.CodecAndDepth = 11
		codecEff = 1.0
	case "":
		b.CodecAndDepth = 0
	default:
		b.CodecAndDepth = 5
		codecEff = 1.4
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
		// Estimate video portion (~85% of total bitrate)
		vBitrate = int64(float64(info.OverallBitrateBPS) * 0.85)
	}
	if vBitrate <= 0 && info.FileSize > 0 && info.DurationSec > 1 {
		vBitrate = int64((float64(info.FileSize) * 8.0 / info.DurationSec) * 0.85)
	}
	if vBitrate > 0 && resH > 0 {
		// Target "great anime Blu-ray encode" bitrate in kbps for H.264 baseline
		var refKbps float64
		switch {
		case resH >= 2160:
			refKbps = 18000
		case resH >= 1080:
			refKbps = 6000
		case resH >= 720:
			refKbps = 3000
		default:
			refKbps = 1200
		}
		adjRef := refKbps * codecEff
		ratio := (float64(vBitrate) / 1000.0) / adjRef
		switch {
		case ratio >= 1.15:
			b.Bitrate = 20
		case ratio >= 0.85:
			b.Bitrate = 18
		case ratio >= 0.60:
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
		tags = append(tags, "Dual/Multi Áudio")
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
		tags = append(tags, "ASS+Fontes")
	} else if hasASS {
		tags = append(tags, "ASS")
	}
	if info.ChapterCount > 0 {
		b.Subtitles += 1
		tags = append(tags, "Capítulos")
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
		summary = "Excelente (padrão Blu-ray / arquivamento)"
	case total >= 78:
		grade = "A"
		summary = "Muito boa (alta fidelidade)"
	case total >= 64:
		grade = "B"
		summary = "Boa (adequada para assistir/arquivar)"
	case total >= 48:
		grade = "C"
		summary = "Regular (compressão ou recursos limitados)"
	default:
		grade = "D"
		summary = "Baixa (resolução/bitrate/faixas reduzidos)"
	}

	return QualityScore{
		Total:     total,
		Grade:     grade,
		Summary:   summary,
		Breakdown: b,
		Tags:      tags,
	}
}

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
// canonical codec family such as "HEVC", "H.264", "AV1", "VP9", or "VP8".
func NormalizeVideoCodec(c string) string {
	u := strings.ToUpper(strings.TrimSpace(c))
	switch {
	case strings.Contains(u, "HEVC") || strings.Contains(u, "H265") || strings.Contains(u, "H.265") || strings.Contains(u, "X265") || strings.Contains(u, "MPEGH/ISO/HEVC"):
		return "HEVC"
	case strings.Contains(u, "AV1") || strings.Contains(u, "AV01") || strings.Contains(u, "SVTAV1") || strings.Contains(u, "SVT-AV1") || strings.Contains(u, "LIBAOM") || strings.Contains(u, "RAV1E"):
		return "AV1"
	case strings.Contains(u, "VP9"):
		return "VP9"
	case strings.Contains(u, "VP8") || strings.Contains(u, "LIBVPX"):
		return "VP8"
	case strings.Contains(u, "H264") || strings.Contains(u, "H.264") || strings.Contains(u, "X264") || strings.Contains(u, "AVC") || u == "NVENC":
		return "H.264"
	case strings.Contains(u, "MPEG4") || strings.Contains(u, "XVID") || strings.Contains(u, "DIVX"):
		return "MPEG-4"
	case strings.Contains(u, "MPEG2"):
		return "MPEG-2"
	case strings.Contains(u, "PRORES"):
		return "ProRes"
	case strings.Contains(u, "FFV1"):
		return "FFV1"
	case u == "":
		return ""
	default:
		return u
	}
}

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
