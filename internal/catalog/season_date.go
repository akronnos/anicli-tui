package catalog

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"anicli-tui/internal/paths"
)

// SeasonDateMeta captures normalized season and release-date attributes parsed
// from anime directories, release titles, OST folders, or archive names.
type SeasonDateMeta struct {
	Season         int
	HasSeason      bool
	InferredSeason int
	Part           int
	Year           int
	Month          int
	Day            int
	IsFinalSeason  bool
	IsMultiSeason  bool
	IsSpecial      bool
}

// HasDate reports whether at least a valid release year was detected.
func (m SeasonDateMeta) HasDate() bool {
	return m.Year > 0
}

// EffectiveSeason returns the explicit season number when present, or the
// chronologically inferred season rank when derived from multi-date siblings.
func (m SeasonDateMeta) EffectiveSeason() int {
	if m.HasSeason && m.Season > 0 {
		return m.Season
	}
	if m.InferredSeason > 0 {
		return m.InferredSeason
	}
	return 0
}

// DateKey returns a sortable YYYYMMDD integer (using month=1, day=1 for partial dates).
func (m SeasonDateMeta) DateKey() int {
	if m.Year <= 0 {
		return 0
	}
	mo := m.Month
	if mo <= 0 {
		mo = 1
	}
	d := m.Day
	if d <= 0 {
		d = 1
	}
	return m.Year*10000 + mo*100 + d
}

// MergeFrom enriches m with missing season/date attributes from other without
// overwriting an existing explicit season or year.
func (m SeasonDateMeta) MergeFrom(other SeasonDateMeta) SeasonDateMeta {
	if !m.HasSeason && other.HasSeason && other.Season > 0 && !m.IsMultiSeason {
		m.Season = other.Season
		m.HasSeason = true
	}
	if m.Part == 0 && other.Part > 0 {
		m.Part = other.Part
	}
	if !m.IsFinalSeason && other.IsFinalSeason {
		m.IsFinalSeason = true
	}
	if !m.IsMultiSeason && other.IsMultiSeason {
		m.IsMultiSeason = true
	}
	if !m.IsSpecial && other.IsSpecial {
		m.IsSpecial = true
	}
	if m.Year == 0 && other.Year > 0 {
		m.Year = other.Year
		m.Month = other.Month
		m.Day = other.Day
	} else if m.Year > 0 && other.Year == m.Year {
		if m.Month == 0 && other.Month > 0 {
			m.Month = other.Month
		}
		if m.Day == 0 && other.Day > 0 && (m.Month == other.Month || other.Month == 0) {
			m.Day = other.Day
		}
	}
	return m
}

var (
	reMetaCRC32      = regexp.MustCompile(`(?i)\[[0-9a-f]{8}\]`)
	reMetaTechTokens = regexp.MustCompile(`(?i)(?:^|[\s._(\[-])(?:1920x1080|3840x2160|1280x720|2160p|1080p|720p|480p|4k|h\.?26[45]|x26[45]|10-?bit|8-?bit|24-?bit|16-?bit|\d+(?:\.\d+)?\s*khz|\d+\s*hz|\d+\s*kbps)(?:$|[\s._)\]-])`)
	reMetaDiscVol    = regexp.MustCompile(`(?i)(?:^|[\s._(\[-])(?:disc|disk|cd|vol\.?|volume|side|opus|no\.?)\s*[-:_]?\s*(?:\d{1,3}|I{1,3}|IV|[AB])(?:$|[\s._)\]-])`)
	reMetaMultiSpan  = regexp.MustCompile(`(?i)(?:(?:^|[\s._(\[-])(?:seasons?|temporadas?)\s*0?\d{1,2}\s*[-~–/]+\s*0?\d{1,2}(?:$|[\s._)\]-])|(?:^|[\s._(\[-])S0?\d{1,2}\s*[-~–/]+\s*S?0?\d{1,2}(?:$|[\s._)\]-])|\b\d{1,2}(?:st|nd|rd|th)\s*[-~–/]+\s*\d{1,2}(?:st|nd|rd|th)\s+seasons?\b|\b(?:complete\s+(?:series|collection|soundtracks?|osts?)|all\s+seasons)\b)`)
	reMetaPartSpan   = regexp.MustCompile(`(?i)(?:^|[\s._(\[-])(?:parts?|partes?|cours?)\s*0?\d{1,2}\s*[-~–/]+\s*0?\d{1,2}(?:$|[\s._)\]-])`)
	reMetaTrailRoman = regexp.MustCompile(`\s+(?:II|III|IV)\s*$`)

	reMetaSpecial    = regexp.MustCompile(`(?i)\b(?:ovas?|oads?|onas?|specials?|especiais|movies?|filmes?|theatrical|gekijouban|spin-?offs?|recaps?)\b`)
	reMetaSeasonWord = regexp.MustCompile(`(?i)(?:^|[\s._(\[-])(?:seasons?|temporadas?|temp\.?)\s*[-:_]?\s*0*([1-9]|1\d|2[0-5])(?:$|[\s._)\]-])`)
	reMetaSeasonOrdE = regexp.MustCompile(`(?i)\b([1-9]|1\d|2[0-5])(?:st|nd|rd|th)\s+season\b`)
	reMetaSeasonOrdP = regexp.MustCompile(`(?i)\b([1-9]|1\d|2[0-5])[ªaº°]\s*(?:temporada|temp\.?)\b`)
	reMetaWordOrd    = regexp.MustCompile(`(?i)\b(first|second|third|fourth|fifth|primeira|segunda|terceira|quarta|quinta)\s+(?:season|temporada)\b`)
	reMetaShortS     = regexp.MustCompile(`(?i)(?:^|[\s._(\[-])S0*([1-9]|1\d|2[0-5])(?:E\d{1,3}(?:[-~]\d{1,3})?)?(?:$|[\s._)\]-])`)
	reMetaShortT     = regexp.MustCompile(`(?i)(?:^|[\s._(\[-])T0*([1-9])(?:$|[\s._)\]-])`)
	reMetaFinalS     = regexp.MustCompile(`(?i)\b(?:the\s+)?final\s+(?:season|temporada)\b`)
	reMetaPartWord   = regexp.MustCompile(`(?i)(?:^|[\s._(\[-])(?:parts?|partes?|cours?)\s*[-:_]?\s*0*([1-9])(?:$|[\s._)\]-])`)
	reMetaPartOrd    = regexp.MustCompile(`(?i)\b([1-9])(?:st|nd|rd|th|[ªaº°])\s*(?:cour|part|parte)\b`)
	reMetaRomanPart  = regexp.MustCompile(`(?i)(?:parts?|partes?|cours?|acts?|chapters?|sides?)\s+(I{1,3}|IV)\b`)
	reMetaRoman      = regexp.MustCompile(`(?:^|[\s._(\[-])(II|III|IV)(?:$|[\s._)\]-])`)

	reMetaDateYMD      = regexp.MustCompile(`(?:^|[^\d])(19[6-9]\d|20[0-3]\d)[-./](0?[1-9]|1[0-2])[-./](0?[1-9]|[12]\d|3[01])(?:$|[^\d])`)
	reMetaDateCompact8 = regexp.MustCompile(`[\[(](19[6-9]\d|20[0-3]\d)(0[1-9]|1[0-2])(0[1-9]|[12]\d|3[01])[\])]`)
	reMetaDateYYMD     = regexp.MustCompile(`[\[(](\d{2})[-.](\d{2})[-.](\d{2})[\])]`)
	reMetaDateYM       = regexp.MustCompile(`(?:^|[^\d])(19[6-9]\d|20[0-3]\d)[-./](0?[1-9]|1[0-2])(?:$|[^\d])`)
	reMetaNamedMonthY  = regexp.MustCompile(`(?i)\b(winter|inverno|spring|primavera|summer|ver[aã]o|fall|autumn|outono|jan(?:uary|eiro)?|feb(?:ruary)?|fev(?:ereiro)?|mar(?:ch|[cç]o)?|apr(?:il)?|abr(?:il)?|may|mai(?:o)?|jun(?:e|ho)?|jul(?:y|ho)?|aug(?:ust)?|ago(?:sto)?|sep(?:tember)?|set(?:embro)?|oct(?:ober)?|out(?:ubro)?|nov(?:ember|embro)?|dec(?:ember)?|dez(?:embro)?)\s*[-/,]?\s*(19[6-9]\d|20[0-3]\d)\b`)
	reMetaYearNamedM   = regexp.MustCompile(`(?i)\b(19[6-9]\d|20[0-3]\d)\s*[-/,]?\s*(winter|inverno|spring|primavera|summer|ver[aã]o|fall|autumn|outono|jan(?:uary|eiro)?|feb(?:ruary)?|fev(?:ereiro)?|mar(?:ch|[cç]o)?|apr(?:il)?|abr(?:il)?|may|mai(?:o)?|jun(?:e|ho)?|jul(?:y|ho)?|aug(?:ust)?|ago(?:sto)?|sep(?:tember)?|set(?:embro)?|oct(?:ober)?|out(?:ubro)?|nov(?:ember|embro)?|dec(?:ember)?|dez(?:embro)?)\b`)
	reMetaYearOnly     = regexp.MustCompile(`(?:^|[\s._(\[-])(19[6-9]\d|20[0-3]\d)(?:$|[\s._)\]-])`)
)

// ParseSeasonDate extracts explicit season number, part/cour number, special/OVA
// flag, and release date/year from an anime folder, release name, or OST folder.
func ParseSeasonDate(raw string) SeasonDateMeta {
	s := strings.TrimSpace(raw)
	if s == "" {
		return SeasonDateMeta{}
	}
	if strings.HasSuffix(strings.ToLower(s), ".tar.enc") {
		s = s[:len(s)-len(".tar.enc")]
	} else if ext := strings.ToLower(filepath.Ext(s)); paths.IsMediaExt(ext) {
		s = strings.TrimSuffix(s, filepath.Ext(s))
	}
	s = reMetaCRC32.ReplaceAllString(s, " ")
	for i := 0; i < 4; i++ {
		next := reMetaTechTokens.ReplaceAllString(s, " ")
		if next == s {
			break
		}
		s = next
	}

	var meta SeasonDateMeta
	meta.IsSpecial = reMetaSpecial.MatchString(s)
	meta.IsFinalSeason = reMetaFinalS.MatchString(s)

	if reMetaMultiSpan.MatchString(s) {
		meta.IsMultiSeason = true
		s = reMetaMultiSpan.ReplaceAllString(s, " ")
	}
	s = reMetaPartSpan.ReplaceAllString(s, " ")

	// Strip Disc / CD / Vol tokens iteratively so "Disc 2" / "CD II" never look like Season 2.
	for i := 0; i < 4; i++ {
		next := reMetaDiscVol.ReplaceAllString(s, " ")
		if next == s {
			break
		}
		s = next
	}

	// 1. Date extraction before season parsing so YYYY-MM-DD isn't confused.
	if m := reMetaDateYMD.FindStringSubmatch(s); len(m) == 4 {
		meta.Year, _ = strconv.Atoi(m[1])
		meta.Month, _ = strconv.Atoi(m[2])
		meta.Day, _ = strconv.Atoi(m[3])
	} else if m := reMetaDateCompact8.FindStringSubmatch(s); len(m) == 4 {
		meta.Year, _ = strconv.Atoi(m[1])
		meta.Month, _ = strconv.Atoi(m[2])
		meta.Day, _ = strconv.Atoi(m[3])
	} else if m := reMetaDateYYMD.FindStringSubmatch(s); len(m) == 4 {
		yy, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		dy, _ := strconv.Atoi(m[3])
		if mo >= 1 && mo <= 12 && dy >= 1 && dy <= 31 {
			if yy >= 60 {
				meta.Year = 1900 + yy
			} else if yy <= 39 {
				meta.Year = 2000 + yy
			}
			meta.Month = mo
			meta.Day = dy
		}
	} else if m := reMetaDateYM.FindStringSubmatch(s); len(m) == 3 {
		meta.Year, _ = strconv.Atoi(m[1])
		meta.Month, _ = strconv.Atoi(m[2])
	} else if m := reMetaNamedMonthY.FindStringSubmatch(s); len(m) == 3 {
		meta.Month = parseSeasonOrMonthName(m[1])
		meta.Year, _ = strconv.Atoi(m[2])
	} else if m := reMetaYearNamedM.FindStringSubmatch(s); len(m) == 3 {
		meta.Year, _ = strconv.Atoi(m[1])
		meta.Month = parseSeasonOrMonthName(m[2])
	} else if m := reMetaYearOnly.FindStringSubmatch(s); len(m) == 2 {
		meta.Year, _ = strconv.Atoi(m[1])
	}

	// 2. Part / Cour extraction.
	if m := reMetaPartWord.FindStringSubmatch(s); len(m) == 2 {
		meta.Part, _ = strconv.Atoi(m[1])
	} else if m := reMetaPartOrd.FindStringSubmatch(s); len(m) == 2 {
		meta.Part, _ = strconv.Atoi(m[1])
	} else if m := reMetaRomanPart.FindStringSubmatch(s); len(m) == 2 {
		meta.Part = parseRoman1to4(m[1])
	}
	sNoPartRoman := reMetaRomanPart.ReplaceAllString(s, " ")

	// 3. Explicit single Season extraction (ignored when span like "Season 1-3" was seen).
	if !meta.IsMultiSeason {
		switch {
		case reMetaSeasonWord.MatchString(s):
			if m := reMetaSeasonWord.FindStringSubmatch(s); len(m) == 2 {
				meta.Season, _ = strconv.Atoi(m[1])
			}
		case reMetaSeasonOrdE.MatchString(s):
			if m := reMetaSeasonOrdE.FindStringSubmatch(s); len(m) == 2 {
				meta.Season, _ = strconv.Atoi(m[1])
			}
		case reMetaSeasonOrdP.MatchString(s):
			if m := reMetaSeasonOrdP.FindStringSubmatch(s); len(m) == 2 {
				meta.Season, _ = strconv.Atoi(m[1])
			}
		case reMetaWordOrd.MatchString(s):
			if m := reMetaWordOrd.FindStringSubmatch(s); len(m) == 2 {
				meta.Season = parseOrdinalWord1to5(m[1])
			}
		case reMetaShortS.MatchString(s):
			if m := reMetaShortS.FindStringSubmatch(s); len(m) == 2 {
				meta.Season, _ = strconv.Atoi(m[1])
			}
		case reMetaShortT.MatchString(s):
			if m := reMetaShortT.FindStringSubmatch(s); len(m) == 2 {
				meta.Season, _ = strconv.Atoi(m[1])
			}
		case reMetaRoman.MatchString(sNoPartRoman):
			if m := reMetaRoman.FindStringSubmatch(sNoPartRoman); len(m) == 2 {
				meta.Season = parseRoman1to4(m[1])
			}
		}
		if meta.Season > 0 {
			meta.HasSeason = true
		}
	}

	return meta
}

// ParseSeasonDateFromSegments merges parsed season/date attributes across path
// segments in priority order (earliest segment wins explicit conflicts).
func ParseSeasonDateFromSegments(segs ...string) SeasonDateMeta {
	var out SeasonDateMeta
	for _, seg := range segs {
		trimmed := strings.TrimSpace(seg)
		if trimmed == "" {
			continue
		}
		out = out.MergeFrom(ParseSeasonDate(trimmed))
	}
	return out
}

// ScoreSeasonDateMatch evaluates how well an OST's metadata matches a candidate
// anime season slot.
// Returns:
//   - < 0 when the OST explicitly conflicts with the slot (different season, part, or incompatible year/date)
//   - 0 when there is no season/date evidence linking the two
//   - > 0 when there is positive match evidence (higher = more specific)
func ScoreSeasonDateMatch(slotMeta, ostMeta SeasonDateMeta) int {
	if ostMeta.IsMultiSeason {
		return 0
	}

	// Hard season / final-season conflict checks.
	if slotMeta.HasSeason && ostMeta.HasSeason && slotMeta.Season != ostMeta.Season {
		return -1
	}
	if slotMeta.IsFinalSeason && ostMeta.HasSeason && ostMeta.Season == 1 {
		return -1
	}
	if ostMeta.IsFinalSeason && slotMeta.HasSeason && slotMeta.Season == 1 {
		return -1
	}
	if slotMeta.Part > 0 && ostMeta.Part > 0 && slotMeta.Part != ostMeta.Part {
		return -1
	}

	// Chronological rank checks when only one side uses explicit season numbers
	// and the other uses chronological inferred season rank across dated siblings.
	if !slotMeta.HasSeason && slotMeta.InferredSeason > 0 && ostMeta.HasSeason {
		if slotMeta.InferredSeason != ostMeta.Season {
			return -1
		}
	}
	if !ostMeta.HasSeason && ostMeta.InferredSeason > 0 && slotMeta.HasSeason {
		if ostMeta.InferredSeason != slotMeta.Season {
			return -1
		}
	}

	// Both have dates: ensure no multi-year divergence unless explicit Season/FinalSeason agrees.
	explicitSeasonAgree := (slotMeta.HasSeason && ostMeta.HasSeason && slotMeta.Season == ostMeta.Season) ||
		(slotMeta.IsFinalSeason && ostMeta.IsFinalSeason)

	score := 0
	if explicitSeasonAgree {
		score += 900
	} else if !slotMeta.HasSeason && slotMeta.InferredSeason > 0 && ostMeta.HasSeason && slotMeta.InferredSeason == ostMeta.Season {
		score += 650
	} else if slotMeta.HasSeason && !ostMeta.HasSeason && ostMeta.InferredSeason > 0 && slotMeta.Season == ostMeta.InferredSeason {
		score += 650
	}

	if slotMeta.Part > 0 && ostMeta.Part > 0 && slotMeta.Part == ostMeta.Part {
		score += 300
	}

	if slotMeta.Year > 0 && ostMeta.Year > 0 {
		switch {
		case slotMeta.Year == ostMeta.Year:
			if slotMeta.Month > 0 && ostMeta.Month > 0 {
				if slotMeta.Month == ostMeta.Month && slotMeta.Day > 0 && ostMeta.Day > 0 && slotMeta.Day == ostMeta.Day {
					score += 1200
				} else if slotMeta.Month == ostMeta.Month {
					score += 1000
				} else {
					diff := ostMeta.Month - slotMeta.Month
					if diff < 0 {
						diff = -diff
					}
					if diff <= 6 {
						// OST typically drops during or shortly after its season starts.
						bonus := 820 - diff*15
						if ostMeta.Month >= slotMeta.Month {
							bonus += 80
						} else if slotMeta.Month-ostMeta.Month >= 3 {
							return -1
						}
						score += bonus
					} else if explicitSeasonAgree {
						score += 100
					} else {
						// Far apart within the same year (e.g. Jan Cour 1 vs Oct Cour 2).
						return -1
					}
				}
			} else {
				score += 800
			}
		case ostMeta.Year == slotMeta.Year+1 && (ostMeta.Month > 0 && ostMeta.Month <= 3) && (slotMeta.Month == 0 || slotMeta.Month >= 9):
			// Fall season (Sep/Oct/Nov/Dec YYYY) with OST CD released in winter (Jan-Mar YYYY+1).
			if !explicitSeasonAgree {
				score += 450
			} else {
				score += 50
			}
		default:
			if !explicitSeasonAgree {
				return -1
			}
		}
	}

	return score
}

func parseOrdinalWord1to5(w string) int {
	switch strings.ToLower(strings.TrimSpace(w)) {
	case "first", "primeira":
		return 1
	case "second", "segunda":
		return 2
	case "third", "terceira":
		return 3
	case "fourth", "quarta":
		return 4
	case "fifth", "quinta":
		return 5
	}
	return 0
}

func parseRoman1to4(r string) int {
	switch strings.ToUpper(strings.TrimSpace(r)) {
	case "I":
		return 1
	case "II":
		return 2
	case "III":
		return 3
	case "IV":
		return 4
	}
	return 0
}

func parseSeasonOrMonthName(tok string) int {
	s := foldASCIIForSeasonDate(strings.ToLower(strings.TrimSpace(tok)))
	switch {
	case strings.HasPrefix(s, "win") || strings.HasPrefix(s, "inv") || strings.HasPrefix(s, "jan"):
		return 1
	case strings.HasPrefix(s, "feb") || strings.HasPrefix(s, "fev"):
		return 2
	case strings.HasPrefix(s, "mar"):
		return 3
	case strings.HasPrefix(s, "spr") || strings.HasPrefix(s, "pri") || strings.HasPrefix(s, "apr") || strings.HasPrefix(s, "abr"):
		return 4
	case strings.HasPrefix(s, "may") || strings.HasPrefix(s, "mai"):
		return 5
	case strings.HasPrefix(s, "jun"):
		return 6
	case strings.HasPrefix(s, "sum") || strings.HasPrefix(s, "ver") || strings.HasPrefix(s, "jul"):
		return 7
	case strings.HasPrefix(s, "aug") || strings.HasPrefix(s, "ago"):
		return 8
	case strings.HasPrefix(s, "sep") || strings.HasPrefix(s, "set"):
		return 9
	case strings.HasPrefix(s, "fall") || strings.HasPrefix(s, "aut") || strings.HasPrefix(s, "out") || strings.HasPrefix(s, "oct"):
		return 10
	case strings.HasPrefix(s, "nov"):
		return 11
	case strings.HasPrefix(s, "dec") || strings.HasPrefix(s, "dez"):
		return 12
	}
	return 0
}

func foldASCIIForSeasonDate(s string) string {
	r := strings.NewReplacer(
		"ã", "a", "á", "a", "â", "a",
		"é", "e", "ê", "e",
		"í", "i",
		"ó", "o", "ô", "o",
		"ú", "u", "ç", "c",
	)
	return r.Replace(s)
}

// StripSeasonMarkers removes trailing season/part/final-season/Roman sequel markers
// (e.g. "Season 1", "2nd Season", "II", "Part 2", "The Final Season", "Complete")
// so OST/anime title matching links multi-season folders to the same base franchise.
func StripSeasonMarkers(raw string) string {
	s := ExtractCleanAnimeName(raw)
	if s == "" {
		return ""
	}
	for i := 0; i < 4; i++ {
		prev := s
		s = strings.TrimSpace(reMetaFinalS.ReplaceAllString(s, ""))
		s = strings.TrimSpace(reMetaTrailRoman.ReplaceAllString(s, ""))
		s = ExtractCleanAnimeName(s)
		if s == prev || len(Normalize(s)) < 2 {
			if len(Normalize(s)) < 2 {
				return prev
			}
			break
		}
	}
	return strings.TrimSpace(s)
}
