package paths

import (
	"path"
	"path/filepath"
	"strings"
	"unicode"
)

// PlannedItem maps an Anitsu remote path (or cover virtual item) to its
// normalized relative path rooted at the lowest common ancestor directory.
type PlannedItem struct {
	RemotePath string // exact remote path on Anitsu (preserved verbatim, including any trailing spaces)
	RelPath    string // slash-separated safe path starting at CommonDir (used in tar & local dest)
	Size       int64
	IsCover    bool
	CoverData  []byte
}

// Plan represents the resolved file structure and container naming for a batch.
type Plan struct {
	// CommonDirPath is the full remote directory path of the lowest common ancestor
	// (e.g. "Animes/Letra R/Re-Zero"), or "" if files share no common directory.
	CommonDirPath string
	// CommonDirName is the leaf folder name of the LCA (e.g. "Re-Zero"), or "" if none.
	CommonDirName string
	// Items are naturally sorted by RelPath.
	Items []PlannedItem
}

// DefaultContainerName returns the default container filename (without directory,
// ending in ".tar.enc") derived from the LCA directory name.
func (p Plan) DefaultContainerName() string {
	if p.CommonDirName != "" {
		return ContainerFilename("", p.CommonDirName)
	}
	if len(p.Items) == 1 {
		base := path.Base(p.Items[0].RelPath)
		ext := path.Ext(base)
		stem := strings.TrimSuffix(base, ext)
		if stem != "" {
			return ContainerFilename("", stem)
		}
	}
	return "anitsu-archive.tar.enc"
}

// ContainerFilename builds a safe ".tar.enc" container name. If custom is set,
// it is used; otherwise fallback is used.
func ContainerFilename(custom, fallback string) string {
	name := strings.TrimSpace(custom)
	if name == "" {
		name = strings.TrimSpace(fallback)
	}
	if name == "" {
		name = "anitsu-archive"
	}
	// Strip any path separators if user passed a path-like name.
	name = strings.ReplaceAll(name, "\\", "/")
	name = path.Base(name)
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".tar.enc"):
		stem := name[:len(name)-len(".tar.enc")]
		return SafeName(stem) + ".tar.enc"
	case strings.HasSuffix(lower, ".enc"):
		stem := name[:len(name)-len(".enc")]
		return SafeName(stem) + ".enc"
	default:
		return SafeName(name) + ".tar.enc"
	}
}

// SplitRemote splits a remote Anitsu path into non-empty path components while
// preserving internal/trailing spaces inside component names.
func SplitRemote(remote string) []string {
	raw := strings.ReplaceAll(remote, "\\", "/")
	parts := strings.Split(raw, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			continue
		}
		out = append(out, p)
	}
	return out
}

// JoinRemote joins two remote Anitsu path segments with a single slash.
func JoinRemote(base, name string) string {
	base = strings.Trim(base, "/")
	name = strings.TrimLeft(name, "/")
	if base == "" {
		return name
	}
	if name == "" {
		return base
	}
	return base + "/" + name
}

// BuildPlan computes the Lowest Common Ancestor (LCA) directory across all input
// items and produces safe relative paths rooted at that common folder.
//
// Example:
//
//	Animes/Letra R/Re-Zero/S1/ep1.mkv
//	Animes/Letra R/Re-Zero/S2/ep1.mkv
//
// -> CommonDirPath = "Animes/Letra R/Re-Zero", CommonDirName = "Re-Zero"
// -> RelPaths: "Re-Zero/S1/ep1.mkv", "Re-Zero/S2/ep1.mkv"
//
// Example (multi-anime):
//
//	Animes/Letra R/Re-Zero/ep1.mkv
//	Animes/Letra B/Bleach/ep1.mkv
//
// -> CommonDirPath = "Animes", CommonDirName = "Animes"
// -> RelPaths: "Animes/Letra R/Re-Zero/ep1.mkv", "Animes/Letra B/Bleach/ep1.mkv"
func BuildPlan(items []PlannedItem) Plan {
	if len(items) == 0 {
		return Plan{}
	}

	splitAll := make([][]string, len(items))
	var commonDir []string

	for i, it := range items {
		segs := SplitRemote(it.RemotePath)
		splitAll[i] = segs
		var dirSegs []string
		if len(segs) > 1 {
			dirSegs = segs[:len(segs)-1]
		}
		if i == 0 {
			commonDir = append([]string(nil), dirSegs...)
		} else {
			limit := len(commonDir)
			if len(dirSegs) < limit {
				limit = len(dirSegs)
			}
			k := 0
			for k < limit && commonDir[k] == dirSegs[k] {
				k++
			}
			commonDir = commonDir[:k]
		}
	}

	stripCount := 0
	commonDirPath := ""
	commonDirName := ""
	if len(commonDir) > 0 {
		stripCount = len(commonDir) - 1
		commonDirPath = strings.Join(commonDir, "/")
		commonDirName = commonDir[len(commonDir)-1]
	}

	planned := make([]PlannedItem, 0, len(items))
	for i, it := range items {
		segs := splitAll[i]
		relSegs := segs
		if stripCount > 0 && stripCount < len(segs) {
			relSegs = segs[stripCount:]
		}
		safeSegs := make([]string, 0, len(relSegs))
		for _, seg := range relSegs {
			s := SafeName(seg)
			if s != "" {
				safeSegs = append(safeSegs, s)
			}
		}
		it.RelPath = strings.Join(safeSegs, "/")
		planned = append(planned, it)
	}

	// Natural sort matching AniGUI order (covers first within their directory).
	sortPlanned(planned)

	return Plan{
		CommonDirPath: commonDirPath,
		CommonDirName: commonDirName,
		Items:         planned,
	}
}

func sortPlanned(items []PlannedItem) {
	// Insertion/quicksort via slice sort; simple O(n log n) stdlib-free or slices.SortFunc
	for i := 1; i < len(items); i++ {
		cur := items[i]
		j := i - 1
		for j >= 0 && comparePlanned(cur, items[j]) < 0 {
			items[j+1] = items[j]
			j--
		}
		items[j+1] = cur
	}
}

func comparePlanned(a, b PlannedItem) int {
	da, fa := path.Split(a.RelPath)
	db, fb := path.Split(b.RelPath)
	if da != db {
		return NaturalCompare(da, db)
	}
	if a.IsCover != b.IsCover {
		if a.IsCover {
			return -1
		}
		return 1
	}
	return NaturalCompare(fa, fb)
}

// LocalPath joins a base destination directory with a slash-separated RelPath,
// ensuring no path traversal can escape baseDir.
func LocalPath(baseDir, relPath string) string {
	parts := strings.Split(relPath, "/")
	clean := make([]string, 0, len(parts)+1)
	clean = append(clean, baseDir)
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			continue
		}
		clean = append(clean, SafeName(p))
	}
	return filepath.Join(clean...)
}

var reservedWinNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

// SafeName sanitizes a single file or directory name identically to anigui-rust:
// strips path separators, replaces Windows/control invalid chars, trims trailing
// spaces/dots, avoids Windows reserved names, and caps length at 150 runes.
func SafeName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	if idx := strings.LastIndexByte(name, '/'); idx >= 0 {
		name = name[idx+1:]
	}
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		if r < 0x20 || strings.ContainsRune(`<>:"|?*`, r) {
			b.WriteByte('_')
		} else {
			b.WriteRune(r)
		}
	}
	out := strings.TrimRight(b.String(), " .")
	if out == "" || out == "." || out == ".." {
		return "arquivo"
	}
	runes := []rune(out)
	if len(runes) > 150 {
		ext := path.Ext(out)
		extRunes := []rune(ext)
		if len(extRunes) > 12 {
			extRunes = nil
		}
		keep := 150 - len(extRunes)
		if keep < 1 {
			keep = 1
		}
		out = string(runes[:keep]) + string(extRunes)
	}
	head := out
	if dot := strings.IndexByte(head, '.'); dot >= 0 {
		head = head[:dot]
	}
	head = strings.ToUpper(strings.TrimRight(head, " "))
	if _, ok := reservedWinNames[head]; ok {
		out = "_" + out
	}
	return out
}

// NaturalCompare compares strings in human order (e.g. "ep2" < "ep10"), case-insensitive.
func NaturalCompare(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	ia, ib := 0, 0
	for ia < len(ra) && ib < len(rb) {
		ca, cb := ra[ia], rb[ib]
		if unicode.IsDigit(ca) && unicode.IsDigit(cb) {
			var na, nb uint64
			sa, sb := ia, ib
			for ia < len(ra) && unicode.IsDigit(ra[ia]) {
				na = na*10 + uint64(ra[ia]-'0')
				ia++
			}
			for ib < len(rb) && unicode.IsDigit(rb[ib]) {
				nb = nb*10 + uint64(rb[ib]-'0')
				ib++
			}
			if na != nb {
				if na < nb {
					return -1
				}
				return 1
			}
			// Tie-break on leading zeros length
			la, lb := ia-sa, ib-sb
			if la != lb {
				if la < lb {
					return -1
				}
				return 1
			}
			continue
		}
		la, lb := unicode.ToLower(ca), unicode.ToLower(cb)
		if la != lb {
			if la < lb {
				return -1
			}
			return 1
		}
		ia++
		ib++
	}
	switch {
	case ia == len(ra) && ib == len(rb):
		return 0
	case ia == len(ra):
		return -1
	default:
		return 1
	}
}
