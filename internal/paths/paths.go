package paths

import (
	"context"
	"io"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Stage is a folder on this disk that holds a file while it is needed.
type Stage struct {
	Dir  string
	Have func() int64 // how much of the file is there by now
}

// PlannedItem maps an Anitsu remote path (or local upload path / cover virtual
// item) to its normalized relative path rooted at the anime directory.
type PlannedItem struct {
	RemotePath      string                                           // exact remote path on Anitsu (preserved verbatim, including any trailing spaces)
	LocalPath       string                                           // optional local source file path (used by local directory uploads)
	OpenStream      func(ctx context.Context) (io.ReadCloser, error) // optional streaming reader (e.g. Nyaa torrent file reader)
	Stage           *Stage                                           // where what OpenStream reads is kept until the upload ends, if it is
	Once            bool                                             // OpenStream isn't sure to read it a second time
	Piece           *Piece                                           // where OpenStream reads it, if that is in a file with other items
	RelPath         string                                           // slash-separated safe path starting at the anime folder (used in tar & local dest)
	Plain           string                                           // where it would go if the name of its folder told nothing (noted.go); "" if that is RelPath
	PreserveRelPath bool                                             // true when RelPath came from an explicit "=> dest" override
	Size            int64
	ModTime         time.Time // optional: the date that a container gives it, instead of that of the upload
	Was             string    // optional: the path that it had before it was moved inside a container
	IsCover         bool
	IsDir           bool
	CoverData       []byte
}

// Piece is where an item is in a file that others are in as well, such as a
// container on a remote. Copies of the item share it.
type Piece struct {
	File    any // the same for all items of one file, and comparable
	At, End int64

	// Until is set once the items are read in their order, each after the one
	// before: OpenStream then asks for the file up to there at once, as what
	// comes next is there. It is End for the last ones, and 0 before.
	Until int64
	// Next are the first ones of what is read later with other requests, in
	// their order. Only the first item of each request has them.
	Next []*Piece
}

// MaxGap is how much between two items of a file is read and thrown away rather
// than have the second in a request of its own, which takes a second or more to
// start from Drive.
const MaxGap int64 = 4 << 20

// ReadInOrder sets how far each item is read together with those that follow
// it, and what comes after that. There may be items of other files between them.
func ReadInOrder(items []PlannedItem) {
	next := make(map[any]*Piece) // in each file, the one that comes after this one
	for _, it := range slices.Backward(items) {
		p := it.Piece
		if p == nil || it.OpenStream == nil || it.Size == 0 { // the last ones aren't opened
			continue
		}
		p.Until = p.End
		if n := next[p.File]; n != nil {
			if gap := n.At - p.End; gap >= 0 && gap <= MaxGap {
				p.Until = n.Until
			}
		}
		p.Next, next[p.File] = nil, p
	}
	var firsts []*Piece
	clear(next)
	for _, it := range items { // now the one that came before
		p := it.Piece
		if p == nil || p.Until == 0 || it.OpenStream == nil || it.Size == 0 {
			continue
		}
		if last := next[p.File]; last == nil || last.Until != p.Until {
			firsts = append(firsts, p)
		}
		next[p.File] = p
	}
	for i, p := range firsts {
		p.Next = firsts[i+1:]
	}
}

// Plan represents the resolved file structure and container naming for a batch.
type Plan struct {
	// CommonDirPath is the full remote directory path shared across the anime
	// folders in this batch (e.g. "Animes/Letra R/Re-Zero"), or "" if none.
	CommonDirPath string
	// CommonDirName is the leaf folder name of CommonDirPath (e.g. "Re-Zero"),
	// still preserved inside the tar archive even when the outer container uses initials.
	CommonDirName string
	// FormerDirNames are what earlier versions would have called it.
	FormerDirNames []string
	// EmptyDirs lists optional explicit slash-separated empty directories to create.
	EmptyDirs []string
	// Items are naturally sorted by RelPath.
	Items []PlannedItem
}

// AnimeInitials builds uppercase initials from an anime name or directory title
// by splitting on spaces and punctuation separators ('-', ':', '/', '_', etc.)
// while keeping apostrophes inside words (e.g. "JoJo's") and preserving full
// integers (e.g. "Sousou no Frieren" -> "SNF", "Mob Psycho 100" -> "MP100",
// "86 Eighty-Six" -> "86ES", "Re-Zero" -> "RZ", "Overlord" -> "O").
func AnimeInitials(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	const (
		tokNone = iota
		tokWord
		tokNumber
		tokWordAfterNumber
	)
	state := tokNone
	for _, r := range trimmed {
		if r == '\'' || r == '’' {
			continue
		}
		switch {
		case unicode.IsDigit(r):
			state = tokNumber
			b.WriteRune(r)
		case unicode.IsLetter(r):
			if state == tokNone {
				folded := foldLatinRuneLower(unicode.ToLower(r))
				b.WriteRune(unicode.ToUpper(folded))
				state = tokWord
			} else if state == tokNumber {
				state = tokWordAfterNumber
			}
		default:
			state = tokNone
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return SafeName(b.String())
}

// DefaultContainerName returns the default container filename (without directory,
// ending in ".tar.enc"): the title of the anime with spaces replaced by underscores
// (e.g. "No Game No Life" -> "No_Game_No_Life.tar.enc").
func (p Plan) DefaultContainerName() string { return underscored(p.ContainerTitle()) }

// ContainerTitle is what the container is called after, or "" if nothing tells: the
// anime that the folder or the only file is of (see ContainerTitle). A folder of
// Anitsu's is one anime as it is.
func (p Plan) ContainerTitle() string {
	name := p.sourceName()
	if ExtractAnitsuBucket(p.CommonDirPath) != "" {
		return name
	}
	return ContainerTitle(name)
}

// sourceName is the folder that everything is in, or else the only file.
func (p Plan) sourceName() string {
	name := strings.TrimSpace(p.CommonDirName)
	if name == "" && len(p.Items) == 1 {
		base := path.Base(p.Items[0].RelPath)
		name = strings.TrimSpace(strings.TrimSuffix(base, path.Ext(base)))
	}
	return name
}

// OfRelease reports whether what everything is in is called as a release or a
// season of an anime is, and not only as the anime.
func (p Plan) OfRelease() bool { return p.ContainerTitle() != p.sourceName() }

func underscored(title string) string {
	return ContainerFilename("", strings.Join(strings.Fields(title), "_"))
}

// FormerContainerNames are the default container filenames of earlier versions, the
// latest first: that of the whole name of the folder, season and all, unless it is
// still the default, and that with its spaces kept (e.g. "No Game No Life.tar.enc").
// Uploads use them to recognize containers those versions uploaded.
func (p Plan) FormerContainerNames() (out []string) {
	for i, name := range append([]string{p.sourceName()}, p.FormerDirNames...) {
		spaced := ContainerFilename("", name)
		if whole := underscored(name); whole != spaced && (i > 0 || whole != p.DefaultContainerName()) {
			out = append(out, whole)
		}
		out = append(out, spaced)
	}
	return out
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

const containerExt = ".tar.enc"

// ContainerPartName names the file holding part n (2, 3, …) of a container:
// files added to a backup go in a file of their own next to it, since a
// remote file can't be appended to. "Show.tar.enc" -> "Show.part2.tar.enc".
func ContainerPartName(container string, n int) string {
	return strings.TrimSuffix(container, containerExt) + ".part" + strconv.Itoa(n) + containerExt
}

// SplitContainerPart undoes ContainerPartName: it returns the container a part
// belongs to and the part's number, or (name, 1) for any other name.
func SplitContainerPart(name string) (container string, n int) {
	stem, isContainer := strings.CutSuffix(name, containerExt)
	i := strings.LastIndex(stem, ".part")
	if !isContainer || i <= 0 {
		return name, 1
	}
	digits := stem[i+len(".part"):]
	n, err := strconv.Atoi(digits)
	if err != nil || n < 2 || strconv.Itoa(n) != digits {
		return name, 1
	}
	return stem[:i] + containerExt, n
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

// BuildPlan groups each item inside its anime directory (stripping category
// and alphabetical/seasonal bucket folders such as "Animes/Letra R/") and
// computes CommonDirPath/CommonDirName for container naming.
//
// Example (single anime with nested release folder):
//
//	Animes/Letra S/Serial Experiments Lain/BD 1080p/ep1.mkv
//
// -> CommonDirName = "Serial Experiments Lain"
// -> RelPath: "Serial Experiments Lain/BD 1080p/ep1.mkv"
//
// Example (multi-anime):
//
//	Animes/Letra R/Re-Zero/ep1.mkv
//	Animes/Letra B/Bleach/ep1.mkv
//
// -> CommonDirName = "Animes"
// -> RelPaths: "Re-Zero/ep1.mkv", "Bleach/ep1.mkv"
func BuildPlan(items []PlannedItem) Plan {
	return BuildPlanWithFolders(items, nil)
}

// BuildPlanWithFolders behaves like BuildPlan while honoring explicit catalog
// anime folder prefixes (e.g. "Animes/0-9/86 Eighty-Six") whenever present.
func BuildPlanWithFolders(items []PlannedItem, knownAnimeFolders []string) Plan {
	if len(items) == 0 {
		return Plan{}
	}

	knownSegs := make([][]string, 0, len(knownAnimeFolders))
	for _, kf := range knownAnimeFolders {
		if ks := splitPlanRemoteSegs(kf); len(ks) > 0 {
			knownSegs = append(knownSegs, ks)
		}
	}

	splitAll := make([][]string, len(items))
	animeIdxs := make([]int, len(items))
	var commonAnimeAncestor []string

	for i, it := range items {
		segs := splitPlanRemoteSegs(it.RemotePath)
		splitAll[i] = segs
		var dirSegs []string
		if len(segs) > 1 {
			dirSegs = segs[:len(segs)-1]
		}

		animeIdx := matchKnownFolderIndex(dirSegs, knownSegs)
		if animeIdx < 0 {
			animeIdx = InferAnimeRootIndex(dirSegs)
		}
		animeIdxs[i] = animeIdx

		var animeDirSegs []string
		if animeIdx >= 0 && animeIdx < len(dirSegs) {
			animeDirSegs = dirSegs[:animeIdx+1]
		}
		if i == 0 {
			commonAnimeAncestor = append([]string(nil), animeDirSegs...)
		} else {
			limit := len(commonAnimeAncestor)
			if len(animeDirSegs) < limit {
				limit = len(animeDirSegs)
			}
			k := 0
			for k < limit && commonAnimeAncestor[k] == animeDirSegs[k] {
				k++
			}
			commonAnimeAncestor = commonAnimeAncestor[:k]
		}
	}

	commonDirPath := ""
	commonDirName := ""
	if len(commonAnimeAncestor) > 0 {
		commonDirPath = strings.Join(commonAnimeAncestor, "/")
		commonDirName = commonAnimeAncestor[len(commonAnimeAncestor)-1]
	}

	planned := make([]PlannedItem, 0, len(items))
	for i, it := range items {
		segs := splitAll[i]
		stripCount := 0
		if animeIdxs[i] > 0 && animeIdxs[i] < len(segs) {
			stripCount = animeIdxs[i]
		}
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
	SortPlanned(planned)

	return Plan{
		CommonDirPath: commonDirPath,
		CommonDirName: commonDirName,
		Items:         planned,
	}
}

func splitPlanRemoteSegs(remotePath string) []string {
	if _, rel, ok := SplitWorldsubPath(remotePath); ok && rel != "" {
		return SplitRemote(rel)
	}
	return SplitRemote(remotePath)
}

func matchKnownFolderIndex(dirSegs []string, knownSegs [][]string) int {
	bestLen := 0
	for _, ks := range knownSegs {
		if len(ks) > len(dirSegs) || len(ks) <= bestLen {
			continue
		}
		match := true
		for i := range ks {
			if !strings.EqualFold(strings.TrimSpace(dirSegs[i]), strings.TrimSpace(ks[i])) {
				match = false
				break
			}
		}
		if match {
			bestLen = len(ks)
		}
	}
	if bestLen > 0 {
		return bestLen - 1
	}
	return -1
}

// InferAnimeRootIndex returns the index inside dirSegs corresponding to the
// anime directory (skipping top-level category and alphabetical/seasonal
// buckets such as "Animes", "Letra R", "0-9", or "Temporada 2025").
// Returns -1 when dirSegs is empty.
func InferAnimeRootIndex(dirSegs []string) int {
	if len(dirSegs) == 0 {
		return -1
	}
	for i := 0; i < len(dirSegs)-1; i++ {
		if isAlphabetBucket(dirSegs[i]) {
			return i + 1
		}
		if IsBucketFolderName(dirSegs[i]) {
			continue
		}
		return i
	}
	return len(dirSegs) - 1
}

func isAlphabetBucket(name string) bool {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	normed := foldAlphaNumLower(trimmed)
	runes := []rune(trimmed)
	if len(runes) == 1 && (runes[0] == '#' || unicode.IsLetter(runes[0])) {
		return true
	}
	if normed == "09" || normed == "az" || normed == "0z" {
		return true
	}
	return strings.HasPrefix(lower, "letra ") || strings.HasPrefix(lower, "letras ")
}

// IsBucketFolderName reports whether a folder inside a media tree (e.g.
// "Animes", "Filmes", "0-9", "Letra R", "A", "Em Lançamento", or "2025") is a
// category/grouping container rather than an anime title directory.
func IsBucketFolderName(name string) bool {
	if isAlphabetBucket(name) {
		return true
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	normed := foldAlphaNumLower(trimmed)

	switch normed {
	case "numeros", "simbolos",
		"anime", "animes", "filme", "filmes", "movie", "movies",
		"serie", "series", "ova", "ovas", "especial", "especiais", "special", "specials",
		"spinoff", "spinoffs", "curtas", "shorts",
		"lancamentos", "emlancamento", "emandamento", "temporada", "temporadas",
		"novos", "recentes", "outros", "dublados", "dublado", "legendados", "legendado",
		"completos", "completo", "colecao", "colecoes", "classicos", "donghua", "donghuas",
		"ost", "osts", "soundtrack", "soundtracks", "musica", "musicas", "music",
		"bluray", "bd", "4k", "1080p", "720p":
		return true
	}

	if len(trimmed) == 4 && isAllASCII4Digits(trimmed) && (strings.HasPrefix(trimmed, "19") || strings.HasPrefix(trimmed, "20")) {
		return true
	}

	for _, pref := range []string{
		"temporada ", "season ", "em lancamento", "em lançamento",
		"em andamento", "lancamentos ", "lançamentos ", "animes ", "animes(", "filmes ", "filmes(",
		"donghuas ", "ovas ", "doramas ", "series ", "séries ",
	} {
		if strings.HasPrefix(lower, pref) {
			return true
		}
	}
	return false
}

// IsAnitsuBucketFolder reports whether seg is an Anitsu top-level grouping
// bucket ("0-9" or "Letra A".."Letra Z").
func IsAnitsuBucketFolder(seg string) bool {
	trimmed := strings.TrimSpace(seg)
	if trimmed == "" {
		return false
	}
	if trimmed == "0-9" || trimmed == "0–9" {
		return true
	}
	if len(trimmed) == len("Letra A") && strings.EqualFold(trimmed[:len("Letra ")], "Letra ") {
		c := trimmed[len("Letra ")]
		return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
	}
	return false
}

// ExtractAnitsuBucket scans a remote path (e.g. "Animes/0-9/Hack (Franquia)/...")
// and returns the normalized Anitsu bucket ("0-9" or "Letra A".."Letra Z") if present.
func ExtractAnitsuBucket(remotePath string) string {
	for _, seg := range SplitRemote(remotePath) {
		if IsAnitsuBucketFolder(seg) {
			trimmed := strings.TrimSpace(seg)
			if trimmed == "0-9" || trimmed == "0–9" {
				return "0-9"
			}
			c := trimmed[len("Letra ")]
			if c >= 'a' && c <= 'z' {
				c -= 'a' - 'A'
			}
			return "Letra " + string(c)
		}
	}
	return ""
}

// AnitsuBucketForName returns Anitsu Cloud's alphabetical or numeric/symbol
// bucket folder name ("0-9" or "Letra A".."Letra Z") for an anime directory or
// container filename (folding accented Latin letters like "Übel Blatt" -> "Letra U").
func AnitsuBucketForName(name string) string {
	clean := strings.TrimSpace(name)
	for _, suf := range []string{".tar.enc", ".TAR.ENC", ".enc", ".ENC"} {
		if strings.HasSuffix(clean, suf) {
			clean = strings.TrimSpace(strings.TrimSuffix(clean, suf))
			break
		}
	}
	if clean == "" {
		return "0-9"
	}
	r := []rune(clean)[0]
	folded := foldLatinRuneLower(unicode.ToLower(r))
	if folded >= 'a' && folded <= 'z' {
		return "Letra " + string(folded-('a'-'A'))
	}
	return "0-9"
}

func foldLatinRuneLower(r rune) rune {
	switch r {
	case 'á', 'à', 'â', 'ã', 'ä':
		return 'a'
	case 'é', 'ê', 'è', 'ë':
		return 'e'
	case 'í', 'ì', 'î', 'ï':
		return 'i'
	case 'ñ':
		return 'n'
	case 'ó', 'ô', 'õ', 'ò', 'ö':
		return 'o'
	case 'ú', 'û', 'ù', 'ü':
		return 'u'
	case 'ý', 'ÿ':
		return 'y'
	case 'ç':
		return 'c'
	default:
		return r
	}
}

func foldAlphaNumLower(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(foldLatinRuneLower(r))
		}
	}
	return b.String()
}

func isAllASCII4Digits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return len(s) == 4
}

// SortPlanned sorts planned items naturally by directory and filename (covers first).
func SortPlanned(items []PlannedItem) {
	// Stable, so items that compare equal keep their order. (This was an
	// insertion sort, which gives the same order but is quadratic: about 15 s
	// for a 12,000-file list on a desktop CPU.)
	slices.SortStableFunc(items, ComparePlanned)
}

// ComparePlanned is the order SortPlanned puts items in.
func ComparePlanned(a, b PlannedItem) int {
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

// NoName is what SafeName calls what has no name of its own. It is a word of
// Portuguese because backups may have it: another would send them twice.
const NoName = "arquivo"

// SafeName sanitizes a single file or directory name identically to anigui-rust:
// strips path separators, replaces Windows/control invalid chars, trims trailing
// spaces/dots, avoids Windows reserved names, and caps length at 150 runes.
// What has no name left is called NoName.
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
		return NoName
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
// Digit runs compare by value in any script ("第９話" < "第１０話"), then
// shorter first ("1" < "01"); against anything else a digit sorts where '0'
// does. That keeps the order consistent (transitive), which sorting needs.
func NaturalCompare(a, b string) int {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		ca, wa := utf8.DecodeRuneInString(a[ia:])
		cb, wb := utf8.DecodeRuneInString(b[ib:])
		da, db := unicode.IsDigit(ca), unicode.IsDigit(cb)
		if da && db {
			ea, la := digitRunEnd(a, ia)
			eb, lb := digitRunEnd(b, ib)
			if c := compareDigitRuns(a[ia:ea], b[ib:eb]); c != 0 {
				return c
			}
			// Tie-break on leading zeros length
			if la != lb {
				if la < lb {
					return -1
				}
				return 1
			}
			ia, ib = ea, eb
			continue
		}
		if da {
			ca = '0'
		}
		if db {
			cb = '0'
		}
		la, lb := unicode.ToLower(ca), unicode.ToLower(cb)
		if la != lb {
			if la < lb {
				return -1
			}
			return 1
		}
		ia += wa
		ib += wb
	}
	switch {
	case ia >= len(a) && ib >= len(b):
		return 0
	case ia >= len(a):
		return -1
	default:
		return 1
	}
}

// digitRunEnd returns the byte offset just past the digits starting at byte i
// of s, and how many digits (runes) there are.
func digitRunEnd(s string, i int) (end, runes int) {
	for i < len(s) {
		r, w := utf8.DecodeRuneInString(s[i:])
		if !unicode.IsDigit(r) {
			break
		}
		i += w
		runes++
	}
	return i, runes
}

// compareDigitRuns compares two runs of digits by numeric value, digit by
// digit, so runs of any length compare without overflow.
func compareDigitRuns(a, b string) int {
	a, b = trimZeroDigits(a), trimZeroDigits(b)
	if na, nb := utf8.RuneCountInString(a), utf8.RuneCountInString(b); na != nb {
		if na < nb {
			return -1
		}
		return 1
	}
	for len(a) > 0 {
		ra, wa := utf8.DecodeRuneInString(a)
		rb, wb := utf8.DecodeRuneInString(b)
		if va, vb := digitValue(ra), digitValue(rb); va != vb {
			if va < vb {
				return -1
			}
			return 1
		}
		a, b = a[wa:], b[wb:]
	}
	return 0
}

func trimZeroDigits(s string) string {
	for len(s) > 0 {
		r, w := utf8.DecodeRuneInString(s)
		if digitValue(r) != 0 {
			break
		}
		s = s[w:]
	}
	return s
}

// digitValue returns the value (0-9) of a decimal digit in any script.
// Unicode encodes every script's digits 0 to 9 in one contiguous run (some
// runs hold several sets back to back), so the value is the distance from
// the start of the run, modulo 10.
func digitValue(r rune) int {
	if r >= '0' && r <= '9' {
		return int(r - '0')
	}
	start := r
	for unicode.IsDigit(start - 1) {
		start--
	}
	return int(r-start) % 10
}
