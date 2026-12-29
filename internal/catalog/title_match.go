package catalog

import (
	"path/filepath"
	"regexp"
	"strings"
)

var (
	reCleanLeadTag   = regexp.MustCompile(`^\s*(?:\[[^\]]+\]|\([^\)]+\))\s*`)
	reCleanTrailTag  = regexp.MustCompile(`\s*(?:\[[^\]]*\]|\([^\)]*\))\s*$`)
	reCleanCRC32     = regexp.MustCompile(`(?i)\[[0-9a-f]{8}\]`)
	reCleanSeasonEp  = regexp.MustCompile(`(?i)(?:\s+-\s*(?:ep(?:isode)?\.?\s*)?\d+(?:\s*[-~]\s*\d+)?(?:v\d+)?(?:\s+(?:end|final))?|\s+(?:s\d{1,2}e\d{1,3}(?:\s*[-~]\s*e?\d{1,3})?|ep(?:isode)?\.?\s*\d+(?:\s*[-~]\s*\d+)?|\d{1,3}\s*[-~]\s*\d{1,3}|season\s+\d+|temporada\s+\d+|\d+(?:st|nd|rd|th)\s+season|part\s+\d+|parte\s+\d+|cour\s+\d+|s\d{1,2}|batch|extras?|ovas?|specials?|especiais|complete(?:\s+series)?))\s*$`)
	reCleanTech      = regexp.MustCompile(`(?i)\s+(?:2160p|1080p|720p|480p|4k|bdrip|bd-?rip|bluray|blu-ray|web-?dl|webrip|hdtv|dvdrip|hevc|x265|h\.?265|x264|h\.?264|av1|10-?bit|8-?bit|dual[-\s]*audio|multi[-\s]*(?:sub|audio)|flac|aac|opus|ac3|dts)\b.*$`)
	reCleanBracketOK = regexp.MustCompile(`(?i)1080p|720p|480p|2160p|4k|hevc|x265|x264|av1|10-?bit|8-?bit|bd|bluray|web|dual|multi|flac|opus|aac|batch|complete|season|temporada|hi10|raw|sub|dub|remux|v\d+$|^\d{1,3}[-~]\d{1,3}$|^[0-9a-f]{8}$|^\d{4}$`)
	cleanMediaExts   = map[string]bool{
		".mkv": true, ".mp4": true, ".avi": true, ".webm": true,
		".mov": true, ".m4v": true, ".ts": true, ".m2ts": true,
		".flac": true, ".mp3": true, ".opus": true, ".aac": true,
		".torrent": true, ".tar": true, ".enc": true,
	}
	reCleanMarks = regexp.MustCompile(`(?i)(?:\s+(?:repack|proper|dual|multi|uncensored|remux|bd|dvd|web|tv|amzn|cr|nf))+$`)
	reCleanYear  = regexp.MustCompile(`(?i)\s((?:19|20)\d{2})(\s+s\d{1,2}(?:e\d.*)?)?$`)
	reShared     = regexp.MustCompile(`(?i)^(?:downloads?|animes?|anitsu|v[ií]deos?|home|music|pictures|others?|library|android|mangas?|complete|specials?|extras?|sps?|openings?|endings?)$`)
)

// IsShared tells if a folder is, by its name, one of many anime, or of what
// any of them has. Some titles begin with these: "Down Load…", "Special A",
// "Extra Olympia Kyklos".
func IsShared(name string) bool { return reShared.MatchString(strings.TrimSpace(name)) }

// Undotted is the name of a file or folder as most releases write it, when dots
// stand for its spaces: "Show.2018.S02E03.REPACK.1080p.Blu-ray.Opus2.0.x265-Me"
// gives "Show (2018) S02E03". What tells how it was made goes, as nothing sets it
// apart there. Any other name stays as it is.
func Undotted(name string) string {
	if strings.Contains(name, " ") || strings.Count(name, ".") < 2 {
		return name
	}
	s := strings.Join(strings.Fields(strings.ReplaceAll(name, ".", " ")), " ")
	if cut := reCleanTech.ReplaceAllString(s, ""); cut != s {
		s = reCleanMarks.ReplaceAllString(cut, "")
	}
	return reCleanYear.ReplaceAllString(s, " ($1)$2")
}

// ExtractCleanAnimeName normalizes an archive name (e.g. "No_Game_No_Life.tar.enc"),
// folder name, or video filename into a clean anime title suitable for catalog
// matching and OST lookups.
func ExtractCleanAnimeName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasSuffix(strings.ToLower(s), ".tar.enc") {
		s = s[:len(s)-len(".tar.enc")]
	} else if ext := strings.ToLower(filepath.Ext(s)); cleanMediaExts[ext] {
		s = strings.TrimSuffix(s, filepath.Ext(s))
	}
	s = reCleanCRC32.ReplaceAllString(s, " ")
	if !strings.ContainsRune(s, ' ') && strings.ContainsRune(s, '_') {
		s = strings.ReplaceAll(s, "_", " ")
	}
	for {
		next := reCleanLeadTag.ReplaceAllString(s, "")
		if next == s || strings.TrimSpace(next) == "" {
			break
		}
		s = next
	}
	for i := 0; i < 8; i++ {
		prev := s
		for {
			m := reCleanTrailTag.FindString(s)
			if m == "" {
				break
			}
			tag := strings.TrimSpace(m)
			inner := tag
			if len(inner) >= 2 {
				inner = inner[1 : len(inner)-1]
			}
			if reCleanBracketOK.MatchString(inner) || strings.HasPrefix(tag, "[") {
				cand := strings.TrimSpace(strings.TrimSuffix(s, m))
				if cand == "" {
					break
				}
				s = cand
				continue
			}
			break
		}
		s = reCleanTech.ReplaceAllString(s, "")
		s = reCleanSeasonEp.ReplaceAllString(s, "")
		s = strings.TrimRight(s, " -._")
		if s == prev {
			break
		}
	}
	return strings.Join(strings.Fields(s), " ")
}

// MatchByTitle finds a high-confidence catalog entry for an anime title, folder
// name, or `.tar.enc` container name (preferring entries with cover artwork on ties).
func MatchByTitle(titleOrFilename string, entries []Entry) (Entry, bool) {
	return MatchVideos(titleOrFilename, nil, entries)
}

// MatchVideos is MatchByTitle for what has files, which tell a film from a
// series of the same title.
func MatchVideos(titleOrFilename string, files []string, entries []Entry) (Entry, bool) {
	if len(entries) == 0 {
		return Entry{}, false
	}
	var queries []string
	if t := strings.TrimSpace(titleOrFilename); t != "" {
		queries = append(queries, t)
	}
	cleaned := ExtractCleanAnimeName(titleOrFilename)
	if IsShared(titleOrFilename) || IsShared(cleaned) {
		return Entry{}, false
	}
	if cleaned != "" && !strings.EqualFold(cleaned, strings.TrimSpace(titleOrFilename)) {
		queries = append(queries, cleaned)
	}

	var best Entry
	bestScore := 0
	l := lengthOf(files)
	for qIdx, rawQ := range queries {
		qn := Normalize(rawQ)
		if len(qn) < 2 {
			continue
		}
		for _, e := range entries {
			for _, field := range e.AllTitles() {
				fn := Normalize(field)
				if fn == "" {
					continue
				}
				score := 0
				switch {
				case fn == qn:
					score = 1000
				case len(qn) >= 5 && len(fn) >= 5 && strings.HasPrefix(qn, fn):
					score = 800 - minTitleDiff(100, len(qn)-len(fn))
				case len(qn) >= 5 && len(fn) >= 5 && strings.HasPrefix(fn, qn):
					score = 760 - minTitleDiff(100, len(fn)-len(qn))
				}
				if score > 0 && qIdx > 0 {
					score-- // slight preference for direct match over cleaned match
				}
				if score == 0 || score < bestScore {
					continue
				}
				if score > bestScore || likelier(e, best, l) {
					best, bestScore = e, score
				}
			}
		}
		if bestScore >= 900 {
			break
		}
	}
	if bestScore < 700 {
		return Entry{}, false
	}
	return best.orNamesake(titleOrFilename, l, entries), true
}

// MatchByHints returns the first confident catalog match across hints (e.g.
// extracted archive folder name first, archive `.tar.enc` filename fallback).
func MatchByHints(hints []string, entries []Entry) (Entry, bool) {
	return MatchVideosByHints(hints, nil, entries)
}

// MatchVideosByHints is MatchByHints for what has files, as in MatchVideos.
func MatchVideosByHints(hints, files []string, entries []Entry) (Entry, bool) {
	for _, h := range hints {
		if strings.TrimSpace(h) == "" {
			continue
		}
		if e, ok := MatchVideos(h, files, entries); ok {
			return e, true
		}
	}
	return Entry{}, false
}

func minTitleDiff(a, b int) int {
	if a < b {
		return a
	}
	return b
}
