package paths

import (
	"net/url"
	"strings"
)

// WorldsubTargetPrefix identifies canonical virtual paths routed to the public
// World Cloud (enhanced-gdrive-index) backend, e.g.:
//
//	worldsub:/0:/Seitokai ni mo Ana wa Aru! [TV]/ep01.mkv
const WorldsubTargetPrefix = "worldsub:"

func isGDIDriveSegment(seg string) bool {
	return len(seg) == 2 && seg[0] >= '0' && seg[0] <= '9' && seg[1] == ':'
}

func hasGDIDriveEscapedPath(p string) bool {
	trimmed := strings.TrimLeft(strings.TrimSpace(p), "/")
	if len(trimmed) >= 2 && trimmed[0] >= '0' && trimmed[0] <= '9' && trimmed[1] == ':' {
		return len(trimmed) == 2 || trimmed[2] == '/'
	}
	if len(trimmed) >= 4 && trimmed[0] >= '0' && trimmed[0] <= '9' && strings.EqualFold(trimmed[1:4], "%3a") {
		return len(trimmed) == 4 || trimmed[4] == '/'
	}
	return false
}

// IsWorldsubURL reports whether raw is an HTTP(S) URL targeting World Cloud
// or a Google Drive Index /<digit>:/ path.
func IsWorldsubURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	low := strings.ToLower(trimmed)
	if !strings.HasPrefix(low, "http://") && !strings.HasPrefix(low, "https://") {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, "worldsub") {
		return true
	}
	return hasGDIDriveEscapedPath(u.EscapedPath())
}

// IsWorldsubTarget reports whether raw identifies a World Cloud path or URL.
func IsWorldsubTarget(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	low := strings.ToLower(trimmed)
	if strings.HasPrefix(low, WorldsubTargetPrefix) {
		return true
	}
	return IsWorldsubURL(trimmed)
}

// NormalizeWorldsubTarget converts a worldsub: path or World Cloud HTTP(S) URL
// into its canonical decoded form ("worldsub:", "worldsub:/0:", or "worldsub:/0:/...").
func NormalizeWorldsubTarget(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	low := strings.ToLower(trimmed)
	if strings.HasPrefix(low, WorldsubTargetPrefix) {
		rest := strings.Trim(strings.ReplaceAll(trimmed[len(WorldsubTargetPrefix):], "\\", "/"), "/")
		if rest == "" {
			return WorldsubTargetPrefix
		}
		segs := strings.Split(rest, "/")
		var clean []string
		for _, s := range segs {
			if s == "" {
				continue
			}
			clean = append(clean, s)
		}
		if len(clean) == 0 {
			return WorldsubTargetPrefix
		}
		if isGDIDriveSegment(clean[0]) {
			return WorldsubTargetPrefix + "/" + strings.Join(clean, "/")
		}
		return WorldsubTargetPrefix + "/0:/" + strings.Join(clean, "/")
	}

	if IsWorldsubURL(trimmed) {
		u, err := url.Parse(trimmed)
		if err != nil {
			return WorldsubTargetPrefix
		}
		rawPath := strings.Trim(u.EscapedPath(), "/")
		if rawPath == "" {
			return WorldsubTargetPrefix + "/0:"
		}
		rawSegs := strings.Split(rawPath, "/")
		decoded := make([]string, 0, len(rawSegs))
		for _, seg := range rawSegs {
			if seg == "" {
				continue
			}
			if unesc, uerr := url.PathUnescape(seg); uerr == nil {
				decoded = append(decoded, unesc)
			} else {
				decoded = append(decoded, seg)
			}
		}
		if len(decoded) == 0 {
			return WorldsubTargetPrefix + "/0:"
		}
		if isGDIDriveSegment(decoded[0]) {
			return WorldsubTargetPrefix + "/" + strings.Join(decoded, "/")
		}
		return WorldsubTargetPrefix + "/0:/" + strings.Join(decoded, "/")
	}
	return trimmed
}

// SplitWorldsubPath extracts the GDI drive root (e.g. "0:") and decoded relative
// path inside that drive when raw is a World Cloud target.
func SplitWorldsubPath(raw string) (drive, rel string, ok bool) {
	if !IsWorldsubTarget(raw) {
		return "", "", false
	}
	norm := NormalizeWorldsubTarget(raw)
	rest := strings.TrimPrefix(norm, WorldsubTargetPrefix)
	rest = strings.TrimLeft(rest, "/")
	if rest == "" {
		return "", "", true
	}
	if idx := strings.IndexByte(rest, '/'); idx >= 0 {
		drv := rest[:idx]
		if isGDIDriveSegment(drv) {
			return drv, strings.TrimLeft(rest[idx+1:], "/"), true
		}
		return "0:", rest, true
	}
	if isGDIDriveSegment(rest) {
		return rest, "", true
	}
	return "0:", rest, true
}

// AllWorldsubTargets reports whether every non-empty target in paths is a World Cloud target.
func AllWorldsubTargets(paths []string) bool {
	if len(paths) == 0 {
		return false
	}
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		if !IsWorldsubTarget(p) {
			return false
		}
	}
	return true
}
