package releases

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/text/unicode/norm"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/paths"
)

// Source is what a release was made from.
type Source string

const (
	Untold Source = "" // its title doesn't say
	Cam    Source = "cam"
	TV     Source = "tv"
	DVD    Source = "dvd"
	Web    Source = "web"
	BD     Source = "bd"
)

// Title is what the title of a torrent tells, or that of an anime.
type Title struct {
	Source     Source
	Disc       bool   // the disc as it is (BDMV, ISO), and not video files
	Remux      bool   // the disc's video, as it is
	Height     int    // 1080, 720…; 0: untold
	Codec      string // HEVC, AV1, AVC; "": untold
	Dual       bool   // audio in more than one language
	Portuguese bool   // it has something in Portuguese: audio, or subtitles

	names    []string // what the anime is called, in each language, and what comes after a season's number
	group    string   // who made it, if it says so
	seasons  []int
	parts    []int
	years    []int
	volumes  span
	episodes span
	inSeason bool // the episodes are counted within the season: "S02E05"
	complete bool // it says so
	film     bool // it is about one, going by its words
	films    span // "Movie 4"
	extras   bool // it has only those: "S00E01", "[OP.ED]"
}

// span goes from one number to another. The zero span is none.
type span struct{ from, to int }

func (s span) none() bool { return s == span{} }
func (s span) count() int { return s.to - s.from + 1 }

const (
	tech = "\x01" // stands for what was read of how a release was made: no name comes after it
	mark = "\x02" // stands for a season, a volume…: a name ends there
)

var (
	signs    = strings.NewReplacer("【", "[", "】", "]", "「", "[", "」", "]", "『", "[", "』", "]", "〈", "[", "〉", "]", "／", " / ", "｜", " | ", "★", " ", "☆", " ", "♪", " ", "’", "'", "‘", "'", "´", "'", "–", "-", "—", "-", "−", "-", "〜", "~", "×", "x", "º", "ª", "°", "ª")
	reExt    = regexp.MustCompile(`(?i)\.(?:mkv|mp4|avi|webm|m4v|ts|m2ts|iso|zip|rar)$`)
	reCRC    = regexp.MustCompile(`(?i)[\[(][0-9a-f]{8}[\])]`)
	reJoined = regexp.MustCompile(`(?i)\b(bd|web|dvd|tv)(\d{3,4}p)\b`) // "BD1080p"

	reSize   = regexp.MustCompile(`(?i)\b\d{3,4}\s?x\s?(\d{3,4})(?:p|i)?\b`)
	reHeight = regexp.MustCompile(`(?i)\b(2160|1440|1080|1032|1036|960|900|816|810|720|576|540|480|360)[pi]?(?:\+?hi10p?)?\b`)
	reFourK  = regexp.MustCompile(`(?i)\b(?:4k(?:\s*uhd)?|uhd)\b`)

	reCam   = regexp.MustCompile(`(?i)\b(?:hd-?)?(?:cam(?:-?rip)?|telesync|hdts|ts-?rip)\b(?:\s*v\d)?`)
	reDisc  = regexp.MustCompile(`(?i)\b(?:bdmv|bd-?iso|bd-?(?:25|50|66|100)|blu-?ray\s*(?:disc|disk|iso|box)|iso)\b`)
	reRemux = regexp.MustCompile(`(?i)\b(?:(?:bd|blu-?ray|uhd)\s*[- ]?\s*re-?mux|re-?mux)\b`)
	reBD    = regexp.MustCompile(`(?i)\b(?:(?:uhd|usa?|jp|ita|uk|ger)?-?(?:bd|bluray|blu-ray|blu ray)(?:-?rips?|-?box)?|bd-?rip)\b`)
	reWeb   = regexp.MustCompile(`(?i)\b(?:web(?:-?dl|-?rip|-?hd)?|amzn|nflx?|dsnp|crunchyroll|cr\s+web(?:-?dl|-?rip)?|hidive|bili(?:bili)?|abema|baha|iq|iqiyi|funi(?:mation)?)\b`)
	reDVD   = regexp.MustCompile(`(?i)\b(?:dvd(?:-?rip|-?iso|-?remux|\d+)?|r[12]j?\s*dvd|laserdisc|ldrip|vhs(?:-?rip)?)\b`)
	reTV    = regexp.MustCompile(`(?i)\b(?:hdtv(?:-?rip)?|tv-?rip|dtv|bs11|at-?x)\b`)

	reHEVC  = regexp.MustCompile(`(?i)\b(?:hevc|hvec|[xh][. ]?265)\b`)
	reAV1   = regexp.MustCompile(`(?i)\bav1\b`)
	reAVC   = regexp.MustCompile(`(?i)\b(?:avc|[xh][. ]?264|hi10p?)\b`)
	reVideo = regexp.MustCompile(`(?i)\b(?:(?:8|10|12)-?\s?bits?|main\s?10p?|hdr(?:10\+?)?|sdr|dv|yuv\d{3}p?\d*|ma10p|ma444-10p|xvid|divx|vp9|\d{2}(?:\.\d+)?\s?fps|\d+(?:\.\d+)?\s?mbps)\b`)
	reAudio = regexp.MustCompile(`(?i)\b(?:flac|alac|opus|e-?aac\+?|aac|e-?ac-?3|ac-?3|ddp?\+?(?:\s?\d\.\d)?|dts(?:-?(?:hd|x))?(?:\s?ma)?|true-?hd|atmos|l?pcm|mp3|vorbis)(?:\s?x?\d(?:\.\d)?)?(?:ch)?\b`)

	reDual     = regexp.MustCompile(`(?i)\b(?:dual(?:[- ]?[aá]udio)?|multi[- ]?[aá]udios?|multi[- ]?dub|tri[- ]?[aá]udio|[aá]udio duplo|multi|(?:\d+\s?)?dubs)\b`)
	rePort     = regexp.MustCompile(`(?i)\b(?:pt[- ]?br|pt-?pt|portugu[eê]se?|portugu[eê]s|legendad[oa]s?|dublad[oa]s?|brazilian)\b`)
	reSubs     = regexp.MustCompile(`(?i)\b(?:(?:multi(?:ple)?|eng(?:lish)?|esp?|spa|ger|ita?|fr|jpn?)[- ]?sub(?:title)?s?|subbed|softsubs?|hardsubs?|raws?|uncensored|uncut|sem censura|repack|remastered|fixed)\b`)
	reComplete = regexp.MustCompile(`(?i)\b(?:batch|(?:the\s+)?complete(?:\s+(?:series|season|collection|batch))?|completo|completa|fin|全集)\b`)

	reYear     = regexp.MustCompile(`\b((?:19|20)\d{2})\b(?:\s?[-~]\s?((?:19|20)\d{2})\b)?`)
	reVolume   = regexp.MustCompile(`(?i)\b(?:(bd-?box)|vol(?:umes?|s)?|dis[ck]s?|box)[. ]*0*(\d{1,2})(?:\s?[-~+&]\s?(?:vol[. ]*)?0*(\d{1,2}))?\b`)
	reVolumeJP = regexp.MustCompile(`第?\s?0*(\d{1,2})(?:\s?[-~]\s?0*(\d{1,2}))?\s?巻`)

	reWordOrdinal = regexp.MustCompile(`(?i)\b(first|second|third|fourth|fifth|primeira|segunda|terceira|quarta|quinta)\s+(?:season|temporada)\b`)
	reOrdinal     = regexp.MustCompile(`(?i)\b0*(\d{1,2})\s?(?:st|nd|rd|th|\.?\s?ª|\.?a)\s?(?:season|temporada|temp\b\.?)`)
	reSeason      = regexp.MustCompile(`(?i)\b(?:seasons?|temporadas?|temp\.?|saisons?|staffeln?|stagion[ei])\s?0*(\d{1,2})(?:v\d)?\b`)
	reShort       = regexp.MustCompile(`(?i)\bs0*(\d{1,2})(?:\s?e(?:p)?0*(\d{1,4})(?:\s?[-~]\s?(?:s\d{1,2})?e?0*(\d{1,4}))?)?(?:v\d)?\b`)
	reNoSpace     = regexp.MustCompile(`(?i)^\s?([-~+&,/]|e|and|\s)\s?(s|seasons?\s?|temporadas?\s?)?0*(\d{1,2})\b`)
	reCJKSeason   = regexp.MustCompile(`第\s?([0-9一二三四五六七八九十]{1,2})\s?(?:季|期|シーズン)|\b(\d{1,2})\s?기`)
	reRoman       = regexp.MustCompile(`(?:\s)(II|III|IV|V|VI|VII)(?:\s*$|\s*[:|/\x01\x02+]|\s+-\s)`)
	reLastNumber  = regexp.MustCompile(`(?:[\pL!?.\d]\s+)([2-9])(?:\s*$|\s*[:|/\x01\x02+])`)

	rePart      = regexp.MustCompile(`(?i)\b(?:part|parte|cour|pt)[. ]?\s?0*(\d{1,2})(?:\s?[-~+&]\s?0*(\d{1,2}))?\b`)
	rePartShort = regexp.MustCompile(`\bP0?([1-4])\b`)
	reRomanPart = regexp.MustCompile(`(?i)\b(?:part|parte|cour)\s(III|II|IV|I)\b`)
	reHalf      = regexp.MustCompile(`(?i)\b(?:(zenpen|zenhan)|kouhen|kouhan)\b`) // the first half, or the other one
	reNthPart   = regexp.MustCompile(`(?i)\b0*(\d)(?:st|nd|rd|th|ª)\s(?:part|parte|cour)\b`)

	reEpisodes = regexp.MustCompile(`(?i)(?:\bep(?:isodes?|is[oó]dios?)?s?[. :]*|\be)0*(\d{1,4})(?:\.5)?(?:v\d)?(?:\s?[-~]\s?(?:ep?)?0*(\d{1,4}))?(?:v\d)?\b`)
	reRange    = regexp.MustCompile(`(?:^|[\s\[(])0*(\d{1,4})\s?[-~]\s?0*(\d{1,4})(?:v\d)?(?:$|[\s\]),+\x01\x02])`)
	reDash     = regexp.MustCompile(`(?i)[\s\x02]-\s+0*(\d{1,4})(?:\.5)?(?:v\d)?(?:\s?[-~]\s?0*(\d{1,4}))?(?:v\d)?(?:$|[\s\])\x01\x02])`)
	reAfter    = regexp.MustCompile(`\x02\s*0*(\d{1,4})(?:v\d)?(?:\s*$|\s+[\x01\x02]|\s*[\])\[(])`) // "S2 19"
	reAlone    = regexp.MustCompile(`^\s*0*(\d{1,3})(?:v\d)?\s*$`)

	reFilm     = regexp.MustCompile(`(?i)(?:^|[^+&\s]\s*)(?:\b(?:the\s+)?movies?\b|\bfilme?s?\b|\bgekijou|\btheatrical\b|\brecap\b|剧场|劇場|总集|總集|総集)`)
	reFilmNo   = regexp.MustCompile(`(?i)\b(?:movies?|filme?s?|gekijouban)\s*0*(\d{1,2})(?:\s?[-~+&]\s?0*(\d{1,2}))?\b`)
	reExtras   = regexp.MustCompile(`(?i)(?:^|[^+&\s]\s+)(?:extras?|specials?|sps?|creditless|menus?|ost|(?:nc)?ops?\s?[./&+,-]?\s?(?:nc)?eds?|nc(?:op|ed)s?)\s*$`)
	reNameEnds = regexp.MustCompile(`(?i)[|\x02+]|\s/\s?|\s?/\s|\ba\.?k\.?a\.?\b`)
)

var (
	numerals = map[string]int{"I": 1, "II": 2, "III": 3, "IV": 4, "V": 5, "VI": 6, "VII": 7}
	hanzi    = map[string]int{"一": 1, "二": 2, "三": 3, "四": 4, "五": 5, "六": 6, "七": 7, "八": 8, "九": 9, "十": 10}
	spelled  = map[string]int{"first": 1, "second": 2, "third": 3, "fourth": 4, "fifth": 5, "primeira": 1, "segunda": 2, "terceira": 3, "quarta": 4, "quinta": 5}
	ofKind   = map[string]bool{"movie": true, "film": true, "filme": true, "ova": true, "oad": true, "ona": true, "special": true, "especial": true, "gekijouban": true, "no": true}
)

func number(s string) int { n, _ := strconv.Atoi(s); return n }

// through reads "a" or "a-b".
func (s *span) through(a, b string) {
	*s = span{number(a), max(number(a), number(b))}
}

// Read tells what the title of a torrent says, or that of an anime.
func Read(title string) Title {
	var t Title
	title, _ = paths.Unnoted(strings.TrimSpace(title)) // a folder that aniCLI made
	s := norm.NFKC.String(signs.Replace(title))
	s = reExt.ReplaceAllString(s, "")
	if !strings.Contains(s, " ") {
		s = strings.NewReplacer("_", " ", ".", " ").Replace(s) // Scene.Style.Names
	} else {
		s = strings.ReplaceAll(s, "_", " ")
	}
	s = reCRC.ReplaceAllString(s, " ")
	s = reJoined.ReplaceAllString(s, "$1 $2")

	// take reads what re finds, and leaves what stands for it in its place.
	take := func(re *regexp.Regexp, stands string, f func(m []string)) {
		s = re.ReplaceAllStringFunc(s, func(x string) string {
			if f != nil {
				f(re.FindStringSubmatch(x))
			}
			return stands
		})
	}
	is := func(b *bool) func([]string) { return func([]string) { *b = true } }
	from := func(src Source) func([]string) {
		return func([]string) {
			if sourceRank[src] > sourceRank[t.Source] {
				t.Source = src
			}
		}
	}

	take(reVolume, mark, func(m []string) {
		t.volumes.through(m[2], m[3])
		if m[1] != "" { // "BD-BOX 2"
			t.Source = BD
		}
	})
	take(reVolumeJP, mark, func(m []string) { t.volumes.through(m[1], m[2]) })
	take(reSize, tech, func(m []string) { t.Height = max(t.Height, number(m[1])) })
	take(reHeight, tech, func(m []string) { t.Height = max(t.Height, number(m[1])) })
	take(reFourK, tech, func([]string) { t.Height = max(t.Height, 2160) })
	take(reDisc, tech, func([]string) { t.Disc, t.Source = true, BD })
	take(reRemux, tech, func([]string) { t.Remux = true })
	take(reBD, tech, from(BD))
	if t.Remux && t.Source == Untold {
		t.Source = BD
	}
	take(reCam, tech, func([]string) { t.Source = Cam })
	take(reWeb, tech, from(Web))
	take(reDVD, tech, from(DVD))
	take(reTV, tech, from(TV))
	codec := func(c string) func([]string) { return func([]string) { t.Codec = cmp.Or(t.Codec, c) } }
	take(reAV1, tech, codec("AV1"))
	take(reHEVC, tech, codec("HEVC"))
	take(reAVC, tech, codec("AVC"))
	take(reVideo, tech, nil)
	take(reAudio, tech, nil)
	take(rePort, tech, is(&t.Portuguese))
	take(reSubs, tech, nil)
	take(reDual, tech, is(&t.Dual))
	take(reComplete, mark, is(&t.complete))

	if m := reFilmNo.FindStringSubmatch(s); m != nil {
		t.films.through(m[1], m[2])
	}
	t.readNumbers(&s, take)
	t.film = reFilm.MatchString(s)
	t.readNames(s)
	slices.Sort(t.seasons)
	t.seasons = slices.Compact(t.seasons)
	slices.Sort(t.parts)
	t.parts = slices.Compact(t.parts)
	return t
}

var sourceRank = map[Source]int{Untold: 0, TV: 1, DVD: 2, Web: 3, BD: 4, Cam: 5}

// readNumbers reads the seasons, parts, volumes, years and episodes in s.
func (t *Title) readNumbers(s *string, take func(*regexp.Regexp, string, func([]string))) {
	season := func(n int) {
		if n > 0 {
			t.seasons = append(t.seasons, n)
		}
	}
	take(reWordOrdinal, mark, func(m []string) { season(spelled[strings.ToLower(m[1])]) })
	take(reOrdinal, mark, func(m []string) { season(number(m[1])) })
	take(reCJKSeason, mark, func(m []string) { season(cmp.Or(hanzi[m[1]], number(m[1]), number(m[2]))) })
	specials, others := false, false
	for _, re := range []*regexp.Regexp{reShort, reSeason} {
		for {
			at := re.FindStringSubmatchIndex(*s)
			if at == nil {
				break
			}
			m := re.FindStringSubmatch((*s)[at[0]:at[1]])
			season(number(m[1]))
			end := at[1]
			if re == reShort && m[2] != "" {
				t.episodes.through(m[2], m[3])
				t.inSeason = true
				if number(m[1]) == 0 || t.episodes.to == 0 || strings.HasPrefix((*s)[end:], ".5") { // "S00E01", "S02E00", "S01E17.5"
					specials = true
				} else {
					others = true
				}
			} else {
				end += t.moreSeasons((*s)[end:], number(m[1]), season)
			}
			*s = (*s)[:at[0]] + mark + (*s)[end:]
		}
	}
	t.extras = specials && !others
	take(rePart, mark, func(m []string) {
		for n := number(m[1]); n <= max(number(m[1]), number(m[2])) && n < 20; n++ {
			t.parts = append(t.parts, n)
		}
	})
	take(reNthPart, mark, func(m []string) { t.parts = append(t.parts, number(m[1])) })
	take(reRomanPart, mark, func(m []string) { t.parts = append(t.parts, numerals[strings.ToUpper(m[1])]) })
	if len(t.parts) == 0 {
		take(reHalf, mark, func(m []string) {
			if m[1] != "" {
				t.parts = append(t.parts, 1)
			} else {
				t.parts = append(t.parts, 2)
			}
		})
	}
	if len(t.seasons) > 0 {
		take(rePartShort, mark, func(m []string) { t.parts = append(t.parts, number(m[1])) })
	}
	take(reYear, mark, func(m []string) {
		for y := number(m[1]); y <= max(number(m[1]), number(m[2])); y++ {
			t.years = append(t.years, y)
		}
	})
	if t.episodes.none() {
		for _, re := range []*regexp.Regexp{reEpisodes, reDash, reRange, reAfter} {
			if t.episodes.none() {
				take(re, mark, func(m []string) { t.episodes.through(m[1], strings.Join(m[2:], "")) })
			}
		}
	}
}

// moreSeasons reads what follows a season's number and is about others:
// "S1-S3", "Season 1+2", "S1, S2". It returns how much of rest that is.
func (t *Title) moreSeasons(rest string, last int, season func(int)) (used int) {
	for {
		m := reNoSpace.FindStringSubmatch(rest[used:])
		if m == nil {
			return used
		}
		sep, named, n := strings.TrimSpace(strings.ToLower(m[1])), m[2] != "", number(m[3])
		spaced := strings.HasPrefix(rest[used:], " ")
		switch {
		case sep == "", sep == "e", sep == "and":
			if !named && sep == "" || n <= last { // "S2 05"
				return used
			}
			season(n)
		case sep == "-", sep == "~":
			if spaced && !named || n <= last { // "S2 - 05"
				return used
			}
			for i := last + 1; i <= n; i++ {
				season(i)
			}
		default: // "+", ",", "&", "/"
			if n <= last {
				return used
			}
			season(n)
		}
		last = n
		used += len(m[0])
	}
}

// readNames reads what is left of s: names, and who made the release.
func (t *Title) readNames(s string) {
	roman := func(x string) string {
		for _, re := range []*regexp.Regexp{reRoman, reLastNumber} {
			for {
				at := re.FindStringSubmatchIndex(x)
				if at == nil {
					break
				}
				n := cmp.Or(numerals[x[at[2]:at[3]]], number(x[at[2]:at[3]]))
				before := wordsOf(x[:at[2]])
				if len(before) == 0 || ofKind[before[len(before)-1]] { // "Movie 3"
					break
				}
				if len(t.seasons) == 0 || !slices.Contains(t.seasons, n) {
					t.seasons = append(t.seasons, n)
				}
				x = x[:at[2]] + mark + x[at[3]:]
			}
		}
		return x
	}
	before := byte(0) // the bracket before a piece
	for len(s) > 0 {
		piece, bracket := s, before
		if i := strings.IndexAny(s, "[](){}"); i >= 0 {
			piece, before, s = s[:i], s[i], s[i+1:]
		} else {
			s = ""
		}
		cut, _, _ := strings.Cut(piece, tech)
		if strings.TrimSpace(strings.Trim(piece, tech+mark+" -")) == "" {
			continue
		}
		inside := bracket == '[' || bracket == '(' || bracket == '{'
		named := len(t.names) > 1 || len(t.names) == 1 && (inside || t.group == "")         // else the number is the name: "[X] 86 (BD)"
		if m := reAlone.FindStringSubmatch(piece); m != nil && named && t.episodes.none() { // "[05]"
			t.episodes = span{number(m[1]), number(m[1])}
			continue
		}
		if len(t.seasons) < 2 { // else it has it all
			t.extras = t.extras || reExtras.MatchString(cut)
		}
		for _, n := range reNameEnds.Split(roman(cut), -1) {
			if n = strings.Trim(n, " -~:,.&"+mark); len(wordsOf(n)) > 0 {
				if len(t.names) == 0 && bracket == '[' {
					t.group = n
				}
				t.names = append(t.names, n)
			}
		}
	}
}

// Seasons are those that the title says it has, in order: none when it doesn't tell.
func (t Title) Seasons() []int { return t.seasons }

// words are those of all of its names.
func (t Title) words() []string { return wordsOf(strings.Join(t.names, " ")) }

// wordsOf splits a name into its words, folded.
func wordsOf(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(" -:._/()[]~,!?\"“”&+;|・、。", r) }) {
		if w := catalog.Normalize(f); w != "" {
			out = append(out, w)
		}
	}
	return out
}
