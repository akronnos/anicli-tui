package paths

import (
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"anicli-tui/internal/i18n"
)

// TargetKind identifies the origin of a selectable/transferable entry.
type TargetKind int

const (
	TargetAnitsu TargetKind = iota
	TargetLocal
	TargetRemotePartial
	TargetNyaa
	TargetDir
)

const (
	localTargetPrefix  = "local:"
	remoteTargetPrefix = "remote:"
	nyaaTargetPrefix   = "nyaa:"
	dirTargetPrefix    = "mkdir:"
)

// ParsedTarget describes a normalized target entry from TUI selection,
// saved download lists, or CLI arguments.
type ParsedTarget struct {
	Raw           string
	Kind          TargetKind
	AnitsuPath    string
	LocalPath     string
	RemoteArchive string
	NyaaSource    string
	DirPath       string
	InnerPath     string
	DestOverride  string
}

// TargetGroups partitions raw targets across Anitsu, Local, Remote partial, Nyaa, and EmptyDir sources.
type TargetGroups struct {
	Anitsu           []string
	Locals           []string
	Remotes          []ParsedTarget
	Nyaas            []ParsedTarget
	EmptyDirs        []string
	AnitsuTargets    []ParsedTarget
	LocalTargets     []ParsedTarget
	HasDestOverrides bool
}

// HasCustomLayout reports whether any target uses an explicit destination override or empty directory.
func (g TargetGroups) HasCustomLayout() bool {
	return g.HasDestOverrides || len(g.EmptyDirs) > 0
}

// ExpandLocalPath expands a leading "~" or "~/" into the current user's home directory.
func ExpandLocalPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if s == "~" || strings.HasPrefix(s, "~/") || strings.HasPrefix(s, "~\\") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if s == "~" {
				return home
			}
			return filepath.Join(home, s[2:])
		}
	}
	return s
}

func escapePipeSpec(target string) string {
	s := strings.ReplaceAll(target, "%", "%25")
	return strings.ReplaceAll(s, "|", "%7C")
}

func unescapePipeSpec(escaped string) string {
	s := strings.ReplaceAll(escaped, "%7C", "|")
	return strings.ReplaceAll(s, "%25", "%")
}

// FormatLocalTarget encodes a local file or directory path for unified selection and lists.
func FormatLocalTarget(localPath string) string {
	s := ExpandLocalPath(localPath)
	if s == "" {
		return ""
	}
	if abs, err := filepath.Abs(s); err == nil {
		s = abs
	}
	return localTargetPrefix + filepath.Clean(s)
}

// FormatRemotePartialTarget encodes a remote archive (.tar.enc) and optional inner
// entry path for unified selection and mixed lists.
func FormatRemotePartialTarget(archiveTarget, innerPath string) string {
	arch := strings.TrimSpace(archiveTarget)
	if arch == "" {
		return ""
	}
	inner := strings.Trim(strings.ReplaceAll(innerPath, "\\", "/"), "/")
	encoded := remoteTargetPrefix + escapePipeSpec(arch)
	if inner != "" {
		encoded += "|" + inner
	}
	return encoded
}

// FormatNyaaTarget encodes a Nyaa torrent source (ID, URL, magnet link, infohash,
// or .torrent path) and optional inner entry path for unified selection and lists.
// AnimeTosho releases are encoded as "tosho:<id>" targets instead.
func FormatNyaaTarget(source, innerPath string) string {
	src := strings.TrimSpace(source)
	if src == "" {
		return ""
	}
	if t := FormatToshoTarget(src, innerPath); t != "" {
		return t
	}
	inner := strings.Trim(strings.ReplaceAll(innerPath, "\\", "/"), "/")
	encoded := nyaaTargetPrefix + escapePipeSpec(src)
	if inner != "" {
		encoded += "|" + inner
	}
	return encoded
}

// FormatDirTarget encodes an explicit empty/custom directory path ("mkdir:<relpath>").
func FormatDirTarget(dirPath string) string {
	clean := CleanDestOverride(dirPath)
	if clean == "" {
		return ""
	}
	return dirTargetPrefix + clean
}

func looksLikeBareMagnetOrNyaaURL(trimmed string) bool {
	low := strings.ToLower(trimmed)
	if strings.HasPrefix(low, "magnet:?") {
		return true
	}
	if strings.HasPrefix(low, "https://") || strings.HasPrefix(low, "http://") {
		u, err := url.Parse(trimmed)
		if err == nil {
			host := strings.ToLower(u.Hostname())
			if strings.Contains(host, "nyaa") {
				return true
			}
		}
		// .torrent files stored by AnimeTosho (storage.animetosho.net).
		if IsToshoTorrent(trimmed) {
			return true
		}
	}
	return false
}

func splitDestOverride(raw string) (srcPart, destPart string) {
	// Require whitespace on both sides of "=>" so URLs and normal filenames
	// containing '=' or '>' are never misinterpreted as placement overrides.
	for i := len(raw) - 4; i >= 0; i-- {
		if (raw[i] == ' ' || raw[i] == '\t') && raw[i+1] == '=' && raw[i+2] == '>' && (raw[i+3] == ' ' || raw[i+3] == '\t') {
			return raw[:i], raw[i+4:]
		}
	}
	return raw, ""
}

// CleanDestOverride sanitizes an explicit destination container/subpath override
// into slash-separated safe path segments (rejecting traversal segments).
func CleanDestOverride(raw string) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	s = strings.Trim(s, "/")
	if s == "" {
		return ""
	}
	parts := strings.Split(s, "/")
	clean := make([]string, 0, len(parts))
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" || trimmed == "." || trimmed == ".." {
			continue
		}
		if safe := SafeName(trimmed); safe != "" {
			clean = append(clean, safe)
		}
	}
	return strings.Join(clean, "/")
}

func cleanSlashRel(raw string) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	s = strings.TrimPrefix(s, "./")
	return strings.Trim(s, "/")
}

func joinFileIntoDestOverride(relFile, destDirOrFile string) string {
	srcExt := strings.ToLower(path.Ext(relFile))
	destExt := strings.ToLower(path.Ext(destDirOrFile))
	if srcExt != "" && destExt != "" && strings.EqualFold(srcExt, destExt) {
		return sanitizeSlashPath(destDirOrFile)
	}
	return sanitizeSlashPath(path.Join(destDirOrFile, path.Base(relFile)))
}

func sanitizeSlashPath(raw string) string {
	parts := strings.Split(cleanSlashRel(raw), "/")
	safe := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			continue
		}
		if sn := SafeName(p); sn != "" {
			safe = append(safe, sn)
		}
	}
	return strings.Join(safe, "/")
}

func equalFoldSegs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !strings.EqualFold(strings.TrimSpace(a[i]), strings.TrimSpace(b[i])) {
			return false
		}
	}
	return true
}

// RebaseRelPathWithOverride maps an item's relative path under an explicit
// "=> dest" override, stripping any matched selector prefix while avoiding
// double nesting (e.g. "|Extras => .../Extras" -> ".../Extras/<files>").
func RebaseRelPathWithOverride(relPath, selector, destOverride string) string {
	rel := cleanSlashRel(relPath)
	dest := CleanDestOverride(destOverride)
	if dest == "" {
		return sanitizeSlashPath(rel)
	}
	if rel == "" {
		return dest
	}

	sel := cleanSlashRel(selector)
	if sel == "" {
		return sanitizeSlashPath(path.Join(dest, rel))
	}

	stripPrefix := sel
	hasGlob := strings.ContainsAny(sel, "*?[")
	if hasGlob {
		parent := path.Dir(sel)
		if parent == "." || parent == "/" || strings.ContainsAny(parent, "*?[") {
			stripPrefix = ""
		} else {
			stripPrefix = cleanSlashRel(parent)
		}
	}

	relLow := strings.ToLower(rel)
	if stripPrefix != "" {
		preLow := strings.ToLower(stripPrefix)
		if !hasGlob && relLow == preLow {
			return joinFileIntoDestOverride(rel, dest)
		}
		if strings.HasPrefix(relLow, preLow+"/") {
			sub := strings.TrimLeft(rel[len(stripPrefix):], "/")
			if sub == "" {
				return joinFileIntoDestOverride(rel, dest)
			}
			return sanitizeSlashPath(path.Join(dest, sub))
		}
		relSegs := strings.Split(rel, "/")
		preSegs := strings.Split(stripPrefix, "/")
		if len(preSegs) <= len(relSegs) {
			for i := 0; i <= len(relSegs)-len(preSegs); i++ {
				if equalFoldSegs(relSegs[i:i+len(preSegs)], preSegs) {
					if i+len(preSegs) == len(relSegs) {
						return joinFileIntoDestOverride(rel, dest)
					}
					return sanitizeSlashPath(path.Join(dest, strings.Join(relSegs[i+len(preSegs):], "/")))
				}
			}
		}
	}
	return sanitizeSlashPath(path.Join(dest, rel))
}

// NormalizeTargetLine preserves local:, remote:, and nyaa: target encodings
// cleanly (handling raw magnet:/Nyaa URLs and " => dest" placement overrides
// automatically) while trimming leading slashes on plain Anitsu paths.
func NormalizeTargetLine(raw string) string {
	line := strings.TrimRight(raw, "\r\n")
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return ""
	}
	srcRaw, destRaw := splitDestOverride(line)
	srcNorm := normalizeSourceTargetLine(srcRaw)
	if srcNorm == "" {
		return ""
	}
	if dest := CleanDestOverride(destRaw); dest != "" {
		return srcNorm + " => " + dest
	}
	return srcNorm
}

func normalizeSourceTargetLine(raw string) string {
	line := strings.TrimRight(raw, "\r\n")
	if destRaw := strings.TrimSpace(line); destRaw == "" {
		return ""
	}
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return ""
	}
	leftTrim := strings.TrimLeft(line, " \t")
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, localTargetPrefix) {
		rest := strings.TrimSpace(leftTrim[len(localTargetPrefix):])
		p := ExpandLocalPath(rest)
		if p == "" {
			return ""
		}
		return localTargetPrefix + filepath.Clean(p)
	}
	if strings.HasPrefix(lower, remoteTargetPrefix) {
		rest := leftTrim[len(remoteTargetPrefix):]
		if idx := strings.IndexByte(rest, '|'); idx >= 0 {
			arch := unescapePipeSpec(strings.TrimSpace(rest[:idx]))
			inner := strings.Trim(strings.ReplaceAll(strings.TrimSpace(rest[idx+1:]), "\\", "/"), "/")
			return FormatRemotePartialTarget(arch, inner)
		}
		return FormatRemotePartialTarget(unescapePipeSpec(strings.TrimSpace(rest)), "")
	}
	if strings.HasPrefix(lower, nyaaTargetPrefix) {
		rest := leftTrim[len(nyaaTargetPrefix):]
		if idx := strings.IndexByte(rest, '|'); idx >= 0 {
			src := unescapePipeSpec(strings.TrimSpace(rest[:idx]))
			inner := strings.Trim(strings.ReplaceAll(strings.TrimSpace(rest[idx+1:]), "\\", "/"), "/")
			return FormatNyaaTarget(src, inner)
		}
		return FormatNyaaTarget(unescapePipeSpec(strings.TrimSpace(rest)), "")
	}
	if rest, ok := hasToshoPrefix(strings.TrimSpace(leftTrim)); ok {
		src, inner := rest, ""
		if idx := strings.IndexByte(rest, '|'); idx >= 0 {
			src = rest[:idx]
			inner = strings.Trim(strings.ReplaceAll(strings.TrimSpace(rest[idx+1:]), "\\", "/"), "/")
		}
		src = unescapePipeSpec(strings.TrimSpace(src))
		if t := FormatToshoTarget(ToshoTargetPrefix+src, inner); t != "" {
			return t
		}
		// Keep an unrecognized "tosho:" spec as a torrent target so the
		// transfer reports it instead of treating it as an Anitsu path.
		out := ToshoTargetPrefix + escapePipeSpec(src)
		if inner != "" {
			out += "|" + inner
		}
		return out
	}
	if strings.HasPrefix(lower, dirTargetPrefix) {
		return FormatDirTarget(leftTrim[len(dirTargetPrefix):])
	}
	if IsToshoSource(trimmed) {
		return FormatToshoTarget(trimmed, "")
	}
	if looksLikeBareMagnetOrNyaaURL(trimmed) {
		return FormatNyaaTarget(trimmed, "")
	}
	if IsWorldsubTarget(trimmed) {
		return NormalizeWorldsubTarget(leftTrim)
	}
	return strings.TrimLeft(line, " \t/")
}

// ParseTarget decodes a target string into Anitsu, Local, RemotePartial, or Nyaa form.
func ParseTarget(raw string) ParsedTarget {
	norm := NormalizeTargetLine(raw)
	if norm == "" {
		return ParsedTarget{Raw: raw, Kind: TargetAnitsu}
	}
	srcNorm, destOverride := splitDestOverride(norm)
	if strings.HasPrefix(srcNorm, localTargetPrefix) {
		lp := srcNorm[len(localTargetPrefix):]
		return ParsedTarget{
			Raw:          norm,
			Kind:         TargetLocal,
			LocalPath:    lp,
			DestOverride: destOverride,
		}
	}
	if strings.HasPrefix(srcNorm, remoteTargetPrefix) {
		rest := srcNorm[len(remoteTargetPrefix):]
		arch := rest
		inner := ""
		if idx := strings.IndexByte(rest, '|'); idx >= 0 {
			arch = rest[:idx]
			inner = rest[idx+1:]
		}
		return ParsedTarget{
			Raw:           norm,
			Kind:          TargetRemotePartial,
			RemoteArchive: unescapePipeSpec(arch),
			InnerPath:     inner,
			DestOverride:  destOverride,
		}
	}
	if strings.HasPrefix(srcNorm, nyaaTargetPrefix) {
		rest := srcNorm[len(nyaaTargetPrefix):]
		src := rest
		inner := ""
		if idx := strings.IndexByte(rest, '|'); idx >= 0 {
			src = rest[:idx]
			inner = rest[idx+1:]
		}
		return ParsedTarget{
			Raw:          norm,
			Kind:         TargetNyaa,
			NyaaSource:   unescapePipeSpec(src),
			InnerPath:    inner,
			DestOverride: destOverride,
		}
	}
	if strings.HasPrefix(srcNorm, ToshoTargetPrefix) {
		rest := srcNorm[len(ToshoTargetPrefix):]
		src := rest
		inner := ""
		if idx := strings.IndexByte(rest, '|'); idx >= 0 {
			src = rest[:idx]
			inner = rest[idx+1:]
		}
		// The torrent engine (TargetNyaa) resolves "tosho:" sources itself.
		return ParsedTarget{
			Raw:          norm,
			Kind:         TargetNyaa,
			NyaaSource:   ToshoTargetPrefix + unescapePipeSpec(src),
			InnerPath:    inner,
			DestOverride: destOverride,
		}
	}
	if strings.HasPrefix(srcNorm, dirTargetPrefix) {
		dp := CleanDestOverride(srcNorm[len(dirTargetPrefix):])
		return ParsedTarget{
			Raw:          norm,
			Kind:         TargetDir,
			DirPath:      dp,
			DestOverride: destOverride,
		}
	}
	return ParsedTarget{
		Raw:          norm,
		Kind:         TargetAnitsu,
		AnitsuPath:   srcNorm,
		DestOverride: destOverride,
	}
}

// PartitionAllTargets groups targets across Anitsu, Local, Remote partial, and Nyaa sources.
func PartitionAllTargets(raws []string) TargetGroups {
	var out TargetGroups
	for _, raw := range raws {
		pt := ParseTarget(raw)
		if pt.DestOverride != "" {
			out.HasDestOverrides = true
		}
		switch pt.Kind {
		case TargetLocal:
			if pt.LocalPath != "" {
				out.Locals = append(out.Locals, pt.LocalPath)
				out.LocalTargets = append(out.LocalTargets, pt)
			}
		case TargetRemotePartial:
			if pt.RemoteArchive != "" {
				out.Remotes = append(out.Remotes, pt)
			}
		case TargetNyaa:
			if pt.NyaaSource != "" {
				out.Nyaas = append(out.Nyaas, pt)
			}
		case TargetDir:
			if pt.DirPath != "" {
				out.EmptyDirs = append(out.EmptyDirs, pt.DirPath)
			}
		default:
			if pt.AnitsuPath != "" {
				out.Anitsu = append(out.Anitsu, pt.AnitsuPath)
				out.AnitsuTargets = append(out.AnitsuTargets, pt)
			}
		}
	}
	return out
}

// PartitionTargets groups targets into Anitsu paths, Local paths, and Remote partials.
func PartitionTargets(raws []string) (anitsu []string, locals []string, remotes []ParsedTarget) {
	g := PartitionAllTargets(raws)
	return g.Anitsu, g.Locals, g.Remotes
}

func formatNyaaSourceLabel(src string) string {
	if ts, ok := ParseToshoSource(src); ok {
		return ts.Label()
	}
	low := strings.ToLower(src)
	if strings.HasPrefix(low, "magnet:?") {
		if u, err := url.Parse(src); err == nil {
			if dn := strings.TrimSpace(u.Query().Get("dn")); dn != "" {
				return dn
			}
			if xt := strings.TrimSpace(u.Query().Get("xt")); xt != "" {
				return xt
			}
		}
		return src
	}
	if strings.Contains(src, "/") || strings.Contains(src, "\\") {
		base := path.Base(strings.TrimRight(strings.ReplaceAll(src, "\\", "/"), "/"))
		if base != "" && base != "." {
			return base
		}
	}
	return src
}

// FormatTargetDisplay returns a short source badge, primary label, and detail path
// suitable for TUI selection rows, list previews, and summaries.
func FormatTargetDisplay(raw string) (badge, label, detail string) {
	pt := ParseTarget(raw)
	switch pt.Kind {
	case TargetLocal:
		clean := filepath.Clean(pt.LocalPath)
		base := filepath.Base(clean)
		if base == "" || base == "." {
			base = clean
		}
		badge, label, detail = "[Local]", base, clean
	case TargetRemotePartial:
		archSlash := strings.ReplaceAll(pt.RemoteArchive, "\\", "/")
		archName := path.Base(strings.TrimRight(archSlash, "/"))
		if pt.InnerPath != "" {
			innerBase := path.Base(pt.InnerPath)
			badge, label, detail = "[Rem]", innerBase, archName+" › "+pt.InnerPath
		} else {
			badge, label, detail = "[Rem]", archName, pt.RemoteArchive
		}
	case TargetNyaa:
		srcLabel := formatNyaaSourceLabel(pt.NyaaSource)
		badge = TorrentSourceBadge(pt.NyaaSource)
		if pt.InnerPath != "" {
			innerBase := path.Base(pt.InnerPath)
			label, detail = innerBase, srcLabel+" › "+pt.InnerPath
		} else {
			label, detail = srcLabel, pt.NyaaSource
			if ts, ok := ParseToshoSource(pt.NyaaSource); ok && ts.ID > 0 {
				detail = ToshoViewURL(ts.ID)
			}
		}
	case TargetDir:
		base := path.Base(pt.DirPath)
		if base == "" || base == "." {
			base = pt.DirPath
		}
		badge, label, detail = i18n.T("[Folder]"), base, i18n.F("New folder -> %s", pt.DirPath)
	default:
		clean := strings.TrimRight(pt.AnitsuPath, "/")
		segs := SplitRemote(pt.AnitsuPath)
		name := clean
		if len(segs) > 0 {
			name = strings.TrimSpace(segs[len(segs)-1])
			if name == "" {
				name = segs[len(segs)-1]
			}
		}
		if _, rel, ok := SplitWorldsubPath(pt.AnitsuPath); ok {
			if rel == "" {
				name = "World Cloud"
			} else if rsegs := SplitRemote(rel); len(rsegs) > 0 {
				name = strings.TrimSpace(rsegs[len(rsegs)-1])
				if name == "" {
					name = rsegs[len(rsegs)-1]
				}
			}
			badge, label, detail = "[World]", name, pt.AnitsuPath
		} else {
			badge, label, detail = "[Anitsu]", name, pt.AnitsuPath
		}
	}
	if pt.DestOverride != "" {
		if detail != "" {
			detail += " -> " + pt.DestOverride
		} else {
			detail = "-> " + pt.DestOverride
		}
	}
	return badge, label, detail
}
