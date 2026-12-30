package mux

import (
	"regexp"
	"strings"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/paths"
)

// Releases are called in one of two ways: "[Group] Show - S01E01 (BD 1080p)", or
// "Show.S01E01.1080p.BluRay.x265-Group". All that is merged is called in the first,
// so that the seasons of an anime look alike and are together in a list, whatever
// release each has its video from.

var (
	// The season and episode in such a name, after the title.
	reSceneMark = regexp.MustCompile(`(?i) (s\d{1,2}(?: ?(?:e\d{1,3}(?:\.5)?(?:[ -]?e\d{1,3}|-\d{1,3})?(?:v\d)?|nc(?:op|ed)\d*[a-z]?|(?:sp|ova|ona)\d*))?|e\d{1,3}(?:\.5)?(?:v\d)?)(?: |$)`)
	reSceneYear = regexp.MustCompile(`^(.+) ((?:19|20)\d{2})$`)
	reYearLead  = regexp.MustCompile(`^\[(?:19|20)\d{2}(?:\.\d{1,2})?\] *`)
)

// sceneTag stands for the group of a name that had it last.
const sceneTag = "[-] "

// longScene is how long a name may get with that of the episode in it.
const longScene = 110

// bracketed gives a name of the second kind as one of the first, with sceneTag for
// its group. above are the folders that it is in: the title is written as in there.
// Any other name stays as it is.
func bracketed(name string, above []string, folder bool) string {
	if bare, ok := paths.Unnoted(name); ok && folder {
		if in := bracketed(bare, above, folder); in != bare {
			return paths.Note(in)
		}
		return name
	}
	stem, ext := name, ""
	if !folder {
		stem, ext = strings.TrimSuffix(name, ".mkv"), ".mkv"
	}
	what, made := paths.SplitRelease(stem)
	at := reSceneMark.FindStringSubmatchIndex(what)
	if made == "" && (folder || at == nil) || strings.ContainsAny(stem, "[](){}") || reTech.MatchString(reYear.ReplaceAllString(what, "")) {
		return name
	}
	whole, lead := what+" "+made, ""
	if at, _, kind := findGroup(whole); kind == groupScene {
		lead, made = sceneTag, strings.TrimSpace(whole[len(what):at])
	} else if what == stem || strings.Contains(stem, " ") {
		return name // no dots, and nothing tells that it is such a name
	}
	title, mark, of := what, "", ""
	if at != nil {
		title, mark, of = what[:at[0]], what[at[2]:at[3]], what[at[1]:]
	}
	year := ""
	if m := reSceneYear.FindStringSubmatch(title); m != nil {
		title, year = m[1], " ("+m[2]+")"
	}
	for _, dir := range above {
		if dir = reYearLead.ReplaceAllString(dir, ""); catalog.Normalize(dir) == catalog.Normalize(title) {
			title = dir
			break
		}
	}
	title += year
	join := " "
	if !folder {
		join = " - "
	}
	if mark != "" {
		title += join + mark
	}
	if of != "" && len([]rune(title+of+made)) < longScene {
		title += join + of
	}
	if made != "" {
		title += " (" + made + ")"
	}
	return lead + title + ext
}
