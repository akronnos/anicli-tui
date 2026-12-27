package config

import (
	"slices"
	"strings"
	"unicode"

	"anicli-tui/internal/i18n"
)

// CodecOption describes a selectable canonical video codec entry shown in the TUI.
type CodecOption struct {
	Canonical string
	Label     string
}

// KnownSkipCodecs lists the built-in video codecs offered in the TUI skip picker.
var KnownSkipCodecs = []CodecOption{
	{Canonical: "HEVC", Label: "HEVC (H.265 / x265)"},
	{Canonical: "AV1", Label: "AV1 (SVT-AV1 / libaom)"},
	{Canonical: "AV2", Label: "AV2 (AV02 / next-gen)"},
	{Canonical: "H.266", Label: "H.266 (VVC / vvenc)"},
	{Canonical: "VP9", Label: "VP9"},
	{Canonical: "VP8", Label: "VP8"},
	{Canonical: "H.264", Label: "H.264 (AVC / x264)"},
}

// NormalizeVideoCodec maps container CodecIDs, FFprobe codec names, and
// FFmpeg encoder names (e.g., libx265, libaom-av2, libvvenc, V_MPEGH/ISO/HEVC)
// to a canonical codec family such as "HEVC", "AV1", "AV2", "H.266", or "H.264".
func NormalizeVideoCodec(c string) string {
	u := strings.ToUpper(strings.TrimSpace(c))
	switch {
	case u == "":
		return ""
	case strings.Contains(u, "AV2") || strings.Contains(u, "AV02"):
		return "AV2"
	case strings.Contains(u, "H.266") || strings.Contains(u, "H266") || strings.Contains(u, "VVC") || strings.Contains(u, "VVENC"):
		return "H.266"
	case strings.Contains(u, "HEVC") || strings.Contains(u, "H265") || strings.Contains(u, "H.265") || strings.Contains(u, "X265") || strings.Contains(u, "HVC1") || strings.Contains(u, "HEV1"):
		return "HEVC"
	case strings.Contains(u, "AV1") || strings.Contains(u, "AV01") || strings.Contains(u, "SVTAV1") || strings.Contains(u, "SVT-AV1") || strings.Contains(u, "LIBAOM") || strings.Contains(u, "RAV1E"):
		return "AV1"
	case strings.Contains(u, "VP9"):
		return "VP9"
	case strings.Contains(u, "VP8") || strings.Contains(u, "LIBVPX"):
		return "VP8"
	case strings.Contains(u, "H264") || strings.Contains(u, "H.264") || strings.Contains(u, "X264") || strings.Contains(u, "AVC") || u == "NVENC":
		return "H.264"
	case strings.Contains(u, "MPEG4") || strings.Contains(u, "MPEG-4") || strings.Contains(u, "XVID") || strings.Contains(u, "DIVX"):
		return "MPEG-4"
	case strings.Contains(u, "MPEG2") || strings.Contains(u, "MPEG-2"):
		return "MPEG-2"
	case strings.Contains(u, "PRORES"):
		return "ProRes"
	case strings.Contains(u, "FFV1"):
		return "FFV1"
	default:
		return u
	}
}

// ParseSkipCodecs splits comma/space/semicolon-separated codec strings, normalizes
// aliases to canonical families, drops clear markers ("none"/"off"/"-"), and
// deduplicates while preserving order.
func ParseSkipCodecs(inputs ...string) []string {
	var out []string
	seen := make(map[string]struct{})
	for _, raw := range inputs {
		parts := strings.FieldsFunc(raw, func(r rune) bool {
			return unicode.IsSpace(r) || r == ',' || r == ';' || r == '|'
		})
		for _, part := range parts {
			tok := strings.TrimSpace(part)
			if tok == "" {
				continue
			}
			lower := strings.ToLower(tok)
			switch lower {
			case "none", "off", "clear", "-", "copy":
				continue
			}
			norm := NormalizeVideoCodec(tok)
			if norm == "" || norm == "COPY" {
				continue
			}
			if _, ok := seen[norm]; ok {
				continue
			}
			seen[norm] = struct{}{}
			out = append(out, norm)
		}
	}
	return out
}

// FormatSkipCodecs joins normalized codecs with ", " or returns "" if empty.
func FormatSkipCodecs(codecs []string) string {
	norm := ParseSkipCodecs(codecs...)
	if len(norm) == 0 {
		return ""
	}
	return strings.Join(norm, ", ")
}

// FormatSkipSummary formats a concise description combining skipSame and extra codecs
// for UI display.
func FormatSkipSummary(skipSame bool, targetCodec string, extra []string) string {
	targetFam := NormalizeVideoCodec(targetCodec)
	normExtra := ParseSkipCodecs(extra...)
	if !skipSame && len(normExtra) == 0 {
		return i18n.T("None (always re-encode)")
	}
	if skipSame && len(normExtra) == 0 {
		if targetFam != "" {
			return i18n.F("Target (%s)", targetFam)
		}
		return i18n.T("Same as the target")
	}
	if skipSame && targetFam != "" && !slices.Contains(normExtra, targetFam) {
		return i18n.F("Target + %s", strings.Join(normExtra, ", "))
	}
	return strings.Join(normExtra, ", ")
}
