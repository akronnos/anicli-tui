package tui

import (
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

// The episodes of a season begin alike ("[Group] Name of the anime - 01 [BD…"), so
// that on a phone, where only the beginning fits, all of them would look the
// same. A name of which no more would be seen than what another one beside it
// begins with too loses that instead of its end.

// alike is what the name of a file has in common with those beside it.
type alike struct {
	start int // how many of its runes are also how at least a third of them begin, up to a whole word
	same  int // the columns it begins with like the one that is most like it
}

// leastAlike is how long the start has to be for "…" to take its place.
const leastAlike = 4

// alikeStarts compares the names of a folder.
func alikeStarts(names []string) map[string]alike {
	names = slices.Compact(slices.Sorted(slices.Values(names)))
	out := make(map[string]alike, len(names))
	for i := 1; i < len(names); i++ {
		a, b := names[i-1], names[i]
		n := 0
		for n < min(len(a), len(b)) && a[n] == b[n] {
			n++
		}
		same := ansi.StringWidth(strings.ToValidUTF8(a[:n], ""))
		for _, name := range []string{a, b} {
			out[name] = alike{same: max(out[name].same, same)}
		}
	}
	some := max(2, (len(names)+2)/3)
	starts := make([]int, len(names))
	for i := 0; i+some <= len(names); i++ { // sorted: what they share, all between them do
		if n := sharedStart(names[i], names[i+some-1]); n >= leastAlike {
			for at := range starts[i : i+some] {
				starts[i+at] = max(starts[i+at], n)
			}
		}
	}
	for i, name := range names {
		out[name] = alike{max(out[name].start, starts[i]), out[name].same}
	}
	return out
}

// alikePaths compares the files of a list with those that are in the same folder.
// What is "" isn't one of them.
func alikePaths(ps []string) []alike {
	names := make(map[string][]string)
	for _, p := range ps {
		if p != "" {
			names[path.Dir(p)] = append(names[path.Dir(p)], path.Base(p))
		}
	}
	likes := make(map[string]map[string]alike, len(names))
	for dir, all := range names {
		likes[dir] = alikeStarts(all)
	}
	out := make([]alike, len(ps))
	for i, p := range ps {
		out[i] = likes[path.Dir(p)][path.Base(p)]
	}
	return out
}

// sharedStart is how many runes two names begin with alike, up to a word that
// isn't the same in both, or to the last one before their extension.
func sharedStart(a, b string) int {
	x, y := []rune(strings.TrimSuffix(a, path.Ext(a))), []rune(strings.TrimSuffix(b, path.Ext(b)))
	n := 0
	for n < min(len(x), len(y)) && x[n] == y[n] {
		n++
	}
	if n == min(len(x), len(y)) {
		n-- // "01.mkv" and "01.ass", "Show" and "Show 2": something has to be left
	}
	for n > 0 && (inWord(x[n-1]) || n > 1 && x[n-1] == '.' && unicode.IsDigit(x[n-2])) { // "2007.04.25" is one, too
		n--
	}
	return max(0, n)
}

// inWord tells if a rune belongs to a word or number. Japanese has no spaces, and
// a number there begins where its digits do.
func inWord(r rune) bool {
	return (unicode.IsLetter(r) || unicode.IsDigit(r)) && ansi.StringWidth(string(r)) == 1
}

// shortName shortens the name of a file, or a path of which only the name has to
// be seen, to w columns.
func shortName(p string, like alike, w int) string {
	if ansi.StringWidth(p) <= w {
		return p
	}
	name := p[strings.LastIndex(strings.TrimSuffix(p, "/"), "/")+1:]
	switch {
	case ansi.StringWidth(name)+2 <= w: // with some of the folder it is in
		return truncLeft(p, w)
	case like.start >= leastAlike && like.same >= w-1: // all that would be seen before the "…"
		r := []rune(name)
		short := "…" + string(r[like.start:])
		if name == p {
			return truncW(short, w)
		}
		// Found in any folder: the season it is of, before what is its own,
		// tells more than what comes after.
		if ansi.StringWidth(short) <= w {
			return truncLeft(name, w)
		}
		end := like.start
		for end < len(r) && !inWord(r[end]) {
			end++
		}
		for end < len(r) && inWord(r[end]) {
			end++
		}
		if own := string(r[:end]); ansi.StringWidth(string(r[like.start:end]))+2 <= w {
			return truncLeft(own, w-1) + "…"
		}
		return truncW(short, w)
	}
	return truncW(name, w)
}

// shortFolder is shortName for a folder with what is in it, which is only told
// if its name leaves room for that.
func shortFolder(p, holds string, like alike, w int) string {
	name := path.Base(p) + "/"
	switch room := w - ansi.StringWidth(holds); {
	case ansi.StringWidth(p) <= room || ansi.StringWidth(name)+2 <= room:
		return shortName(p, like, room) + holds
	case ansi.StringWidth(name) <= w:
		return truncW(name+holds, w)
	}
	return shortName(name, like, w)
}

// markAlike notes in the rows of a container what their names have in common with
// those beside them in their folder, also with what a filter leaves out.
func (m *Model) markAlike() {
	if m.peekIndex == nil || len(m.peekRows) == 0 {
		return
	}
	type beside struct {
		dir     string
		folders bool
	}
	names := make(map[beside][]string)
	for _, r := range m.peekRows {
		names[beside{path.Dir(r.Path), r.IsDir}] = nil
	}
	seen := make(map[string]bool)
	add := func(p string, folder bool) {
		at := beside{path.Dir(p), folder}
		if all, ok := names[at]; ok {
			names[at] = append(all, path.Base(p))
		}
	}
	for _, e := range m.peekIndex.Entries {
		p := strings.Trim(e.Path, "/")
		if !e.IsDir {
			add(p, false)
			p = path.Dir(p)
		}
		for ; p != "." && p != "" && !seen[p]; p = path.Dir(p) {
			seen[p] = true
			add(p, true)
		}
	}
	likes := make(map[beside]map[string]alike, len(names))
	for at, all := range names {
		likes[at] = alikeStarts(all)
	}
	for i, r := range m.peekRows {
		m.peekRows[i].Alike = likes[beside{path.Dir(r.Path), r.IsDir}][path.Base(r.Path)]
	}
}
