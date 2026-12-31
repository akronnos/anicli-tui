package mux

import (
	"path"
	"regexp"
	"strconv"
	"strings"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/transfer"
)

// epKey is which episode a file is, as its name and folders tell.
type epKey struct {
	season  int    // 0 when not stated
	ep      string // "5", "13.5"; "" when no number was found
	kind    string // "" for a regular episode, else "ncop", "nced", "ova", "sp", "movie", "pv", "cm", "menu"
	version int    // 1 unless the name says v2, v3...
}

func (k epKey) String() string {
	var b strings.Builder
	if k.season > 0 {
		b.WriteString("S" + pad2(strconv.Itoa(k.season)))
	}
	switch {
	case k.kind != "":
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(strings.ToUpper(k.kind) + k.ep)
	case k.ep != "":
		b.WriteString("E" + pad2(k.ep))
	default:
		return ""
	}
	return b.String()
}

func pad2(n string) string {
	whole, _, _ := strings.Cut(n, ".")
	if len(whole) < 2 {
		return "0" + n
	}
	return n
}

const epNum = `(\d{1,4}(?:\.5)?)(?:v(\d))?`

var (
	reCRC      = regexp.MustCompile(`(?i)[\[(][0-9a-f]{8}[\])]`)
	reBrackets = regexp.MustCompile(`\[[^\]]*\]|\([^)]*\)|\{[^}]*\}|【[^】]*】`)
	reHalfEp   = regexp.MustCompile(`(\d)\.5(\D|$)`)
	reTech     = regexp.MustCompile(`(?i)\b(?:\d{3,4}x\d{3,4}|\d{3,4}[pi]|[48]k|x26[45]|h[ .]?26[45]|hevc|avc|av1|hi10p?|(?:8|10|12)-?bits?|(?:aac|ac3|eac3|e-ac-3|ddp?|dts(?:-hd)?(?:[ .-]ma)?|flac|opus|truehd|l?pcm|mp3|vorbis)(?:[ .-]?[1257]\.?[01])?|[1257]\.[01]|\d{2}(?:\.\d+)?fps|(?:19|20)\d{2})\b`)
	// Season markers, so that their number is not taken for the episode's.
	reSeasonMark = regexp.MustCompile(`(?i)\b(?:(?:season|temporada|part|parte|cour)[ ._-]*\d{1,2}|\d{1,2}(?:st|nd|rd|th|[ªaº])[ ._-]*(?:season|temporada|cour|part|parte)|[st]\d{1,2})\b`)

	// Seasons spelled out. catalog.ParseSeasonDate reads the rest (roman
	// numerals, "Show 2"), but takes "S2 - 01" for a range of seasons.
	reSeasonStated = regexp.MustCompile(`(?i)\b(?:(\d{1,2})(?:st|nd|rd|th|[ªaº])[ ._-]*(?:season|temporada)|(?:season|temporada)[ ._-]*(\d{1,2})|[st](\d{1,2}))\b`)

	reSxE     = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s(\d{1,2})[ ._-]*ep?[ ._-]*` + epNum + `(?:\D|$)`)
	reNxM     = regexp.MustCompile(`(?i)(?:^|[ \[(._-])(\d{1,2})x(\d{2,3})(?:v(\d))?(?:$|[ \])._-])`)
	reEpWord  = regexp.MustCompile(`(?i)(?:(?:^|[^a-z0-9])(?:eps?|episode|epis[oó]dio|e|cap|cap[ií]tulo)[ ._-]*|#|第)` + epNum + `(?:\D|$)`)
	reEpDash  = regexp.MustCompile(`(?i)(?:^|\s)-\s*` + epNum + `(?:\s|$)`)
	reEpTag   = regexp.MustCompile(`(?i)\[` + epNum + `(?:[ _]?(?:end|fin))?\]`)
	reEpTrail = regexp.MustCompile(`(?i)(?:^|\s)` + epNum + `(?:\s+(?:end|final|fim))?$`)
	reEpLead  = regexp.MustCompile(`(?i)^` + epNum + `(?:[\s.-]|$)`)

	reCreditless = regexp.MustCompile(`(?i)(?:^|[^a-z])(?:nc|creditless[ ._-]*)(op|ed)(?:ening|ending|nding)?[ ._-]*(\d{1,3}[a-z]?)?(?:v(\d))?(?:$|[^a-z0-9])`)
	reExtra      = regexp.MustCompile(`(?i)(?:^|[^a-z])(?:(ovas?|oads?)|(specials?|especia(?:l|is))|(movies?|filmes?|gekijouban)|(pvs?|trailers?|teasers?)|(cms?)|(menus?))[ ._-]*(\d{1,3}[a-z]?)?(?:v(\d))?(?:$|[^a-z0-9])`)
	reSP         = regexp.MustCompile(`(?i)(?:^|[^a-z])sp[ ._-]*(\d{1,3})(?:v(\d))?(?:$|[^a-z0-9])`)
)

var extraKinds = []string{"ova", "sp", "movie", "pv", "cm", "menu"}

// resolutionLike are bracketed numbers that name a picture height.
var resolutionLike = map[string]bool{"480": true, "540": true, "576": true, "720": true, "810": true, "1080": true, "1440": true, "2160": true}

// parseEpisode reads the season, episode and kind out of a file's slash path.
func parseEpisode(p string) epKey {
	segs := strings.Split(strings.Trim(p, "/"), "/")
	base := segs[len(segs)-1]
	dirs := segs[:len(segs)-1]
	name := strings.TrimSuffix(base, path.Ext(base))
	if !transfer.IsVideoFile(base) {
		name, _ = splitLangSuffix(name) // "ep05.pt-BR.srt"
	}
	name = reCRC.ReplaceAllString(name, " ")
	name = strings.ReplaceAll(name, "_", " ")
	if !strings.ContainsRune(name, ' ') {
		name = reHalfEp.ReplaceAllString(name, "$1\x00$2")
		name = strings.ReplaceAll(name, ".", " ")
		name = strings.ReplaceAll(name, "\x00", ".5")
	}

	k := epKey{version: 1}
	if m := reSxE.FindStringSubmatch(name); m != nil {
		k.season, _ = strconv.Atoi(m[1])
		k.setEp(m[2], m[3])
		if k.season == 0 {
			k.kind = "sp" // S00 is where specials go
		}
		if m := reCreditless.FindStringSubmatch(name); m != nil {
			k.kind = "nc" + strings.ToLower(m[1]) // the one of that episode: "S01E12 NCED"
		}
		return k
	}
	if m := reNxM.FindStringSubmatch(name); m != nil {
		k.season, _ = strconv.Atoi(m[1])
		k.setEp(m[2], m[3])
		return k
	}
	k.season = statedSeason(name, dirs)

	if m := reCreditless.FindStringSubmatch(name); m != nil {
		k.kind = "nc" + strings.ToLower(m[1])
		k.setEp(m[2], m[3])
		return k
	}

	plain := reSeasonMark.ReplaceAllString(reTech.ReplaceAllString(reBrackets.ReplaceAllString(name, " "), " "), " ")
	plain = strings.TrimRight(strings.Join(strings.Fields(plain), " "), " -.")
	epAt := len(plain)
	switch {
	case k.matchEp(reEpWord, plain, &epAt), k.matchEp(reEpDash, plain, &epAt):
	default:
		tagged := false
		for _, m := range reEpTag.FindAllStringSubmatch(name, -1) {
			if !resolutionLike[m[1]] && !(len(m[1]) == 4 && (m[1][:2] == "19" || m[1][:2] == "20")) {
				k.setEp(m[1], m[2])
				tagged = true
				break
			}
		}
		if !tagged && !k.matchEp(reEpTrail, plain, &epAt) {
			k.matchEp(reEpLead, plain, &epAt)
		}
	}

	// "Show OVA - 01" is an OVA; "Show - 05 - Special Training" is episode 5.
	if m := reExtra.FindStringSubmatchIndex(plain); m != nil && m[0] <= epAt {
		for i, kind := range extraKinds {
			if m[2+2*i] >= 0 {
				k.kind = kind
			}
		}
		k.setGroups(plain, m, 7)
	} else if m := reSP.FindStringSubmatchIndex(plain); m != nil && m[0] <= epAt {
		k.kind = "sp"
		k.setGroups(plain, m, 1)
	} else if len(dirs) > 0 {
		// A folder of extras: "OVAs/01.mkv".
		if m := reExtra.FindStringSubmatch(dirs[len(dirs)-1]); m != nil && strings.TrimSpace(m[0]) == strings.TrimSpace(dirs[len(dirs)-1]) {
			for i, kind := range extraKinds {
				if m[1+i] != "" {
					k.kind = kind
				}
			}
		}
	}
	return k
}

// setEp records an episode number and version as a regexp captured them.
func (k *epKey) setEp(num, version string) {
	if num != "" {
		trimmed := strings.TrimLeft(num, "0")
		if trimmed == "" || trimmed[0] == '.' {
			trimmed = "0" + trimmed
		}
		k.ep = strings.ToLower(trimmed)
	}
	if v, err := strconv.Atoi(version); err == nil && v > 0 {
		k.version = v
	}
}

// setGroups is setEp for the groups g (number) and g+1 (version) of an index
// match on s; a kind without a number of its own keeps the one found before.
func (k *epKey) setGroups(s string, m []int, g int) {
	sub := func(g int) string {
		if m[2*g] < 0 {
			return ""
		}
		return s[m[2*g]:m[2*g+1]]
	}
	k.setEp(sub(g), sub(g+1))
}

func (k *epKey) matchEp(re *regexp.Regexp, s string, at *int) bool {
	m := re.FindStringSubmatchIndex(s)
	if m == nil {
		return false
	}
	*at = m[2]
	k.setGroups(s, m, 1)
	return true
}

// statedSeason returns the season a file's name states, or the nearest of
// its folders that states one; 0 when none does.
func statedSeason(name string, dirs []string) int {
	if n := seasonIn(name); n > 0 {
		return n
	}
	for i := len(dirs) - 1; i >= 0 && i >= len(dirs)-3; i-- {
		if n := seasonIn(dirs[i]); n > 0 {
			return n
		}
	}
	return 0
}

func seasonIn(name string) int {
	if m := reSeasonStated.FindStringSubmatch(name); m != nil {
		n, _ := strconv.Atoi(m[1] + m[2] + m[3]) // only one of them matched
		return n
	}
	if meta := catalog.ParseSeasonDate(name); meta.HasSeason {
		return meta.Season
	}
	return 0
}

// ParseEpisode reads the season (0 = not stated), episode number ("5",
// "13.5"; "" = none) and kind ("" for a regular episode, else "ova", "sp",
// "movie", "ncop"...) out of a file's slash path.
func ParseEpisode(p string) (season int, number, kind string) {
	k := parseEpisode(p)
	return k.season, k.ep, k.kind
}
