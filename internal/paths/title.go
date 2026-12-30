package paths

import (
	"path/filepath"
	"regexp"
	"strings"
)

// The title of an anime in the name of a folder, file, release or container.

var (
	reLeadTag  = regexp.MustCompile(`^\s*(?:\[[^\]]+\]|\([^\)]+\))\s*`)
	reTrailTag = regexp.MustCompile(`\s*(?:\[[^\]]*\]|\([^\)]*\))\s*$`)
	reCRC32    = regexp.MustCompile(`(?i)\[[0-9a-f]{8}\]`)
	reSeasonEp = regexp.MustCompile(`(?i)(?:\s+-\s*(?:ep(?:isode)?\.?\s*)?\d+(?:\s*[-~]\s*\d+)?(?:v\d+)?(?:\s+(?:end|final))?|\s+(?:s\d{1,2}e\d{1,3}(?:\s*[-~]\s*e?\d{1,3})?|ep(?:isode)?\.?\s*\d+(?:\s*[-~]\s*\d+)?|\d{1,3}\s*[-~]\s*\d{1,3}|season\s+\d+|temporada\s+\d+|\d+(?:st|nd|rd|th)\s+season|part\s+\d+|parte\s+\d+|cour\s+\d+|s\d{1,2}|batch|extras?|ovas?|specials?|especiais|complete(?:\s+series)?))\s*$`)
	// ReleaseTech matches from the first word on that tells how a video was made.
	ReleaseTech  = regexp.MustCompile(`(?i)\s+(?:2160p|1080p|720p|480p|4k|bdrip|bd-?rip|bluray|blu-ray|web-?dl|webrip|hdtv|dvdrip|hevc|x265|h\.?265|x264|h\.?264|av1|10-?bit|8-?bit|dual[-\s]*audio|multi[-\s]*(?:sub|audio)|(?:flac|aac|opus|ac3|dts|ddp?)(?:[1257]\.[01])?)\b.*$`)
	reBracketOK  = regexp.MustCompile(`(?i)1080p|720p|480p|2160p|4k|hevc|x265|x264|av1|10-?bit|8-?bit|bd|bluray|web|dual|multi|flac|opus|aac|batch|complete|season|temporada|hi10|raw|sub|dub|remux|v\d+$|^\d{1,3}[-~]\d{1,3}$|^[0-9a-f]{8}$|^\d{4}$`)
	reMarks      = regexp.MustCompile(`(?i)(?:\s+(?:repack|proper|dual|multi|uncensored|remux|bd|dvd|web|tv|amzn|cr|nf))+$`)
	reTitleYear  = regexp.MustCompile(`(?i)\s((?:19|20)\d{2})(\s+s\d{1,2}(?:e\d.*)?)?$`)
	reFolderYear = regexp.MustCompile(`^\s*[\[(](?:19|20)\d{2}(?:\.\d{1,2})?[\])]`)
	mediaExts    = map[string]bool{
		".mkv": true, ".mp4": true, ".avi": true, ".webm": true,
		".mov": true, ".m4v": true, ".ts": true, ".m2ts": true,
		".flac": true, ".mp3": true, ".opus": true, ".aac": true,
		".torrent": true, ".tar": true, ".enc": true,
	}
)

// IsMediaExt reports whether ext, in small letters, ends the name of a file and not
// a title.
func IsMediaExt(ext string) bool { return mediaExts[ext] }

// Dots that stay where others stand for spaces: "H.264", "Opus2.0", "S01E10.5".
var reOwnDots = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(\b[hx])\.(26[456]\b)`),
	regexp.MustCompile(`(?i)((?:^|[.-])(?:aac|e-?ac-?3|ac-?3|ddpa?|dd|dts(?:-?(?:hd|x|es))?(?:-?ma)?|flac|opus|truehd|atmos|l?pcm)?[1257])\.([01]\b)`),
	regexp.MustCompile(`(?i)(e\d{1,3})\.(5\b)`),
}

// spaced is a name in which dots stand for spaces with these in their place. Any
// other name stays as it is.
func spaced(name string) (string, bool) {
	if strings.Contains(name, " ") || strings.Count(name, ".") < 2 {
		return name, false
	}
	const kept = "\x00"
	for _, re := range reOwnDots {
		name = re.ReplaceAllString(name, "${1}"+kept+"${2}")
	}
	name = strings.Join(strings.Fields(strings.ReplaceAll(name, ".", " ")), " ")
	return strings.ReplaceAll(name, kept, "."), true
}

// SplitRelease splits the name that a release has without brackets, as in
// "Show.S02E03.REPACK.1080p.Blu-ray.Opus2.0.x265-Me", into what it is of, "Show
// S02E03", and how it was made, "REPACK 1080p Blu-ray Opus2.0 x265-Me", which is ""
// when it doesn't say.
func SplitRelease(name string) (what, made string) {
	what, _ = spaced(name)
	if at := ReleaseTech.FindStringIndex(what); at != nil {
		what, made = what[:at[0]], what[at[0]:]
		if at := reMarks.FindStringIndex(what); at != nil {
			what, made = what[:at[0]], what[at[0]:]+made
		}
	}
	return what, strings.TrimSpace(made)
}

// Undotted is the name of a file or folder as most releases write it, when dots
// stand for its spaces: "Show.2018.S02E03.REPACK.1080p.Blu-ray.Opus2.0.x265-Me"
// gives "Show (2018) S02E03". What tells how it was made goes, as nothing sets it
// apart there. Any other name stays as it is.
func Undotted(name string) string {
	if _, dotted := spaced(name); !dotted {
		return name
	}
	what, _ := SplitRelease(name)
	return reTitleYear.ReplaceAllString(what, " ($1)$2")
}

// CleanTitle is the title in the name of a container (e.g. "No_Game_No_Life.tar.enc"),
// folder or video, without its season and what releases add to it.
func CleanTitle(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasSuffix(strings.ToLower(s), containerExt) {
		s = s[:len(s)-len(containerExt)]
	} else if ext := strings.ToLower(filepath.Ext(s)); mediaExts[ext] {
		s = strings.TrimSuffix(s, filepath.Ext(s))
	}
	s = reCRC32.ReplaceAllString(s, " ")
	if !strings.ContainsRune(s, ' ') && strings.ContainsRune(s, '_') {
		s = strings.ReplaceAll(s, "_", " ")
	}
	for {
		next := reLeadTag.ReplaceAllString(s, "")
		if next == s || strings.TrimSpace(next) == "" {
			break
		}
		s = next
	}
	for i := 0; i < 8; i++ {
		prev := s
		for {
			m := reTrailTag.FindString(s)
			if m == "" {
				break
			}
			tag := strings.TrimSpace(m)
			inner := tag
			if len(inner) >= 2 {
				inner = inner[1 : len(inner)-1]
			}
			if reBracketOK.MatchString(inner) || strings.HasPrefix(tag, "[") {
				cand := strings.TrimSpace(strings.TrimSuffix(s, m))
				if cand == "" {
					break
				}
				s = cand
				continue
			}
			break
		}
		s = ReleaseTech.ReplaceAllString(s, "")
		s = reSeasonEp.ReplaceAllString(s, "")
		s = strings.TrimRight(s, " -._")
		if s == prev {
			break
		}
	}
	return strings.Join(strings.Fields(s), " ")
}

var (
	// Dots stand for spaces where they are around a season or a resolution.
	reDotted = regexp.MustCompile(`(?i)\.(?:s\d{1,2}(?:e\d+)?|\d{3,4}[pi])(?:\.|$)`)
	// What is left of names that say nothing of the anime.
	reNoTitle = regexp.MustCompile(`(?i)^(?:(?:season|temporada|parte?|cour|ep|s|e)\s*\d+|0\d+|\d+(?:st|nd|rd|th)\s+season)$`)
	reOnlyTag = regexp.MustCompile(`^(?:\s*(?:\[[^\]]*\]|\([^)]*\)))+\s*$`)
)

// ContainerTitle is what a container is called after when what goes into it is in
// a folder of that name: the anime. All its seasons go to the same one, so neither
// the season counts nor what a release says of itself: "[Me] Show S03 (BD 1080p)"
// is "Show". Names that say neither stay as they are, and so do Anitsu's, which
// start with the year.
func ContainerTitle(folder string) string {
	folder = strings.TrimSpace(folder)
	if reFolderYear.MatchString(folder) {
		return folder
	}
	name := folder
	if reDotted.MatchString(name) {
		name = Undotted(name)
	}
	title := CleanTitle(name)
	switch {
	case title == "", reNoTitle.MatchString(title), strings.Count(title, "[") != strings.Count(title, "]"):
		return folder
	case title == strings.TrimRight(folder, " -._"): // "S.H.E."
		return folder
	}
	if !strings.Contains(folder, " ") {
		name = strings.ReplaceAll(folder, "_", " ")
	}
	if rest, ok := strings.CutPrefix(name, title); ok && reOnlyTag.MatchString(rest) && !reBracketOK.MatchString(rest) {
		return folder // "Show [TV]"
	}
	return title
}
