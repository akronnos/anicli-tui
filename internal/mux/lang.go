package mux

import (
	"regexp"
	"strings"
)

// languages maps the names a language goes by in track tags, file names and
// flags to its ISO 639-2 code, as Matroska stores it.
var languages = func() map[string]string {
	m := make(map[string]string)
	for _, l := range []string{
		"jpn ja jp japanese japones japonês",
		"por pt pob ptb br portuguese portugues português brazilian",
		"eng en english ingles inglês",
		"spa es esp spanish espanol español espanhol",
		"fre fr fra french francais français frances francês",
		"ger de deu german deutsch alemao alemão",
		"ita it italian italiano",
		"chi zh zho chs cht chinese chines chinês",
		"kor ko kr korean coreano",
		"rus ru russian russo",
		"ara ar arabic arabe árabe",
		"ind id indonesian",
		"may ms msa malay",
		"tha th thai",
		"vie vi vietnamese",
		"pol pl polish",
		"tur tr turkish",
		"hin hi hindi",
		"dut nl nld dutch",
		"swe sv swedish",
		"nor no norwegian",
		"dan da danish",
		"fin fi finnish",
		"cat ca catalan",
	} {
		names := strings.Fields(l)
		for _, n := range names {
			m[n] = names[0]
		}
	}
	return m
}()

// normLang returns the ISO 639-2 code of a language tag or name ("pt-BR",
// "Japanese"), the tag itself when it is not a known one, and "" when it says
// nothing ("und").
func normLang(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || s == "und" || s == "unk" || s == "mul" || s == "zxx" {
		return ""
	}
	if code, ok := languages[s]; ok {
		return code
	}
	if i := strings.IndexAny(s, "-_"); i > 0 {
		if code, ok := languages[s[:i]]; ok {
			return code
		}
	}
	return s
}

func normLangs(in []string) []string {
	var out []string
	for _, s := range in {
		l := normLang(s)
		if l == "" {
			continue
		}
		dup := false
		for _, o := range out {
			dup = dup || o == l
		}
		if !dup {
			out = append(out, l)
		}
	}
	return out
}

var reLangSuffix = regexp.MustCompile(`(?i)(?:[._]|\s*[\[(]|\s+)([\p{L}]{2,10}(?:[-_][a-z]{2,4})?)[\])]?$`)

// splitLangSuffix splits the language off the end of a file name without its
// extension: "Show - 05.pt-BR" is "Show - 05" in "por". A bare word only
// counts when it is set apart by a dot, underscore or brackets.
func splitLangSuffix(stem string) (rest, lang string) {
	m := reLangSuffix.FindStringSubmatchIndex(stem)
	if m == nil || m[0] == 0 {
		return stem, ""
	}
	if sep := stem[m[0]:m[2]]; strings.TrimSpace(sep) == "" {
		return stem, ""
	}
	l := normLang(stem[m[2]:m[3]])
	if _, known := languages[l]; !known {
		return stem, ""
	}
	return strings.TrimSpace(stem[:m[0]]), l
}
