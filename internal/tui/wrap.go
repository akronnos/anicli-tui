package tui

import (
	"slices"
	"strings"
	"unicode"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/i18n"
)

// Text that says something (messages, labels, hints, errors) goes on to the
// next line on narrow screens. truncW is for names in lists, which the panel
// under the list has whole.

// wrapStyled breaks an already styled line at w columns, keeping its styles.
// The lines after the first align with the text, past its mark or checkbox.
func wrapStyled(line string, w int) []string {
	if w <= 0 || ansi.StringWidth(line) <= w {
		return []string{line}
	}
	plain := []rune(ansi.Strip(line))
	indent := 0
	for indent < len(plain) && strings.ContainsRune(" >›»•→↳⚠✗✓!?", plain[indent]) {
		indent++
	}
	if rest := string(plain[indent:]); strings.HasPrefix(rest, "[ ] ") || strings.HasPrefix(rest, "[✓] ") {
		indent += 4
	}
	if indent > w/3 {
		indent = 0
	}

	var out []string
	pad, at, col := "", 0, 0 // at indexes plain, col counts its cells
	for at < len(plain) {
		room := w - len(pad)
		end, used, brk := at, 0, -1
		for end < len(plain) {
			rw := ansi.StringWidth(string(plain[end]))
			if used+rw > room {
				break
			}
			used += rw
			end++
			// Past the indent, a line may end at a space or inside a path,
			// but not right after the "/" it begins with.
			if end > indent && end < len(plain) && (plain[end] == ' ' ||
				strings.ContainsRune("/_-", plain[end-1]) && plain[max(0, end-2)] != ' ' && end-at > room/2) {
				brk = end
			}
		}
		if end < len(plain) && brk > at {
			end = brk
		}
		if end == at {
			end++ // wider than the whole room
		}
		cells := ansi.StringWidth(string(plain[at:end]))
		out = append(out, pad+ansi.Cut(line, col, col+cells))
		col += cells
		for at = end; at < len(plain) && plain[at] == ' '; at++ {
			col++
		}
		pad = strings.Repeat(" ", indent)
	}
	return out
}

// wrapLines wraps the lines of a window and moves the pinned one along,
// giving its first and last line. Each line says which row it is of, as any part
// of them may be on screen.
func wrapLines(lines []string, w int, keep inView) ([]string, inView) {
	var out []string
	at, row := keep, ""
	for i, ln := range lines {
		if mark, rest := cutRow(ln); mark != "" {
			row, ln = mark, rest
		}
		if i == keep.first {
			at.first = len(out)
		}
		for _, l := range wrapStyled(ln, w) {
			out = append(out, row+l)
		}
		if i == keep.last {
			at.last = len(out) - 1
		}
	}
	return out, at
}

// wrapName breaks the name of a file or folder, or a path, into lines of at most
// w columns: between words, or after one of the marks that join them where there
// is no space ("[Group]_Show_-_01.mkv"). Only a word longer than a line is cut.
// The lines after the first align with the name, past its marks.
func wrapName(s string, w int) []string {
	const marks = " ○●◐▶▸▾◂•↳✓📦📁"
	s = strings.TrimRight(s, " ")
	name := strings.TrimLeft(s, marks)
	first := strings.TrimSuffix(s, name)
	if ansi.StringWidth(first) > w/3 { // deep in a tree
		first = strings.TrimLeft(first, " ")
	}
	pad := strings.Repeat(" ", ansi.StringWidth(first))
	rest, room := []rune(name), max(1, w-len(pad))
	out := []string{}
	for {
		n := nameBreak(rest, room)
		out = append(out, pad+strings.TrimRight(string(rest[:n]), " "))
		for n < len(rest) && rest[n] == ' ' {
			n++
		}
		if rest = rest[n:]; len(rest) == 0 {
			break
		}
	}
	out[0] = first + strings.TrimPrefix(out[0], pad)
	return out
}

// wrapParts breaks a text whose parts have a " · " between them into lines of at
// most w columns, after one of those: only a part longer than a line is broken.
func wrapParts(s string, w int) []string {
	const sep = " · "
	var out []string
	line := ""
	for part := range strings.SplitSeq(s, sep) {
		if line != "" && ansi.StringWidth(line+sep+part) <= w {
			line += sep + part
			continue
		}
		if line != "" {
			out = append(out, line)
		}
		broken := strings.Split(wrapWords(part, w), "\n")
		out = append(out, broken[:len(broken)-1]...)
		line = broken[len(broken)-1]
	}
	return append(out, line)
}

// folderLines tells in at most two lines which folder a list is of. If there is
// no room for all of its path, the folders it is in give way to its own name.
func folderLines(dir string, w int) []string { return pathLines("◂ ", "/"+dir, w) }

// pathLines is folderLines for any path, after a mark.
func pathLines(mark, p string, w int) []string {
	lines := wrapName(mark+p, w)
	for len(lines) > 2 && strings.Contains(p, "/") {
		_, p, _ = strings.Cut(p, "/")
		lines = wrapName(mark+"…/"+p, w)
	}
	return capLines(lines, 2, w)
}

// nameBreak is how much of a name goes on a line of room columns.
func nameBreak(name []rune, room int) int {
	space, join := 0, 0 // where it may end, and the columns up to there
	spaceW, joinW := 0, 0
	used, end := 0, 0
	for ; end < len(name); end++ {
		if name[end] == ' ' && end > 0 {
			space, spaceW = end, used
		}
		rw := ansi.StringWidth(string(name[end]))
		if used+rw > room {
			break
		}
		if used += rw; rw == 0 && join == end || joinsWords(name, end) {
			join, joinW = end+1, used
		}
	}
	switch {
	case end == len(name):
		return end
	case 2*spaceW >= room:
		return space
	case 2*joinW >= room:
		return join
	}
	if space > 0 { // a short line, for a word that has the next one for itself
		word := name[space+1:]
		if i := slices.Index(word, ' '); i >= 0 {
			word = word[:i]
		}
		if ansi.StringWidth(string(word)) <= room {
			return space
		}
	}
	return max(1, end)
}

// joinsWords tells if a name may go on in the next line after its rune i, though
// no space follows: "_", or the "." of "Show.S01", but not that of "5.1" or
// ".mkv". Japanese has no spaces, and may be broken anywhere.
func joinsWords(name []rune, i int) bool {
	if i+1 >= len(name) {
		return false
	}
	switch name[i] {
	case '/', '_', '-', ']', ')':
		return true
	case '.':
		if i == 0 || unicode.IsDigit(name[i-1]) && unicode.IsDigit(name[i+1]) {
			return false
		}
		ext := i + 1
		for ext < len(name) && (unicode.IsLetter(name[ext]) || unicode.IsDigit(name[ext])) {
			ext++
		}
		return ext-i > 5 || ext < len(name) && name[ext] != ' '
	}
	return ansi.StringWidth(string(name[i])) == 2
}

// cardLines renders text under the title of a card, at most n lines of it.
func cardLines(st lipgloss.Style, text string, w, n int) []string {
	lines := capLines(wrapStyled("   "+text, w), n, w)
	for i, l := range lines {
		lines[i] = st.Render(l)
	}
	return lines
}

// noteLines renders a message of a list pane.
func noteLines(st lipgloss.Style, text string, w int) []string {
	lines := wrapStyled(" "+text, w-1)
	for i, l := range lines {
		lines[i] = st.Render(l)
	}
	return lines
}

func (b *listBuf) note(st lipgloss.Style, text string, w int) {
	b.text(noteLines(st, text, w)...)
}

// fitHint shortens the keys shown under a window until they fit: short key
// names first, then without keys that don't say what they do, then without
// the last ones. The way out, at the end, stays, and so does more, which goes
// before it and says how to see the others, if there are any.
func fitHint(hint, more string, w int) string {
	parts, sep := hintParts(hint)
	last := len(parts) - 1
	if sep == "" || last == 0 {
		sep = " · "
	}
	stay := 1 // how many of the last ones do
	if more != "" {
		if sep == " " {
			more = strings.Replace(more, " ", ":", 1)
		}
		if slices.ContainsFunc(keysIn(parts[last]), func(k keyText) bool { return k.key == "esc" }) {
			stay = 2
		} else {
			last++
		}
		parts = slices.Insert(parts, last, more)
		last = len(parts) - 1
	}
	if hint = strings.Join(parts, sep); ansi.StringWidth(hint) <= w {
		return hint
	}
	short := strings.NewReplacer("["+i18n.T("Space")+"]", "␣", "[Enter]", "↵", "Enter", "↵", "Ctrl+", "^", "[", "", "]", "")
	for i, p := range parts {
		parts[i] = short.Replace(p)
	}
	wide := func() bool { return ansi.StringWidth(strings.Join(parts, sep)) > w }
	if wide() && strings.HasPrefix(parts[last], "Esc ") {
		parts[last] = "Esc"
	}
	for len(parts) > stay+1 && wide() {
		drop := len(parts) - 1 - stay
		if sep != " " {
			for i := drop; i > 0; i-- {
				if !strings.Contains(parts[i], " ") {
					drop = i
					break
				}
			}
		}
		parts = slices.Delete(parts, drop, drop+1)
	}
	if more != "" && len(parts) > stay && wide() {
		parts = parts[1:]
	}
	return strings.Join(parts, sep)
}

// inputView draws a text field: the one being edited on a single line that
// follows the cursor, the others with their whole value, which windows wrap.
func inputView(in textinput.Model) string {
	in.Placeholder = shortExample(in.Placeholder, in.Width-2) // the field keeps two columns
	if !in.Focused() && in.Value() != "" {
		in.Width = 0
	}
	in.SetCursor(in.Position()) // the value may be from before the width
	return in.View()
}

func shortExample(s string, w int) string {
	if w <= 0 || ansi.StringWidth(s) <= w {
		return s
	}
	for _, sep := range []string{" (", " — ", i18n.T(" or ")} {
		head, _, ok := strings.Cut(s, sep)
		if !ok {
			continue
		}
		if strings.HasPrefix(head, "(") {
			head += ")"
		}
		if ansi.StringWidth(head) <= w {
			return head
		}
	}
	if first := wrapStyled(s, w)[0]; strings.Contains(first, " ") {
		return strings.TrimRight(first, " ,:(")
	}
	return truncLeft(s, w)
}

// scrollWindow returns the items [off, end) to draw in avail lines, keeping
// cur whole among them. Items have their own heights.
func scrollWindow(off, cur, avail int, heights []int) (int, int) {
	if len(heights) == 0 {
		return 0, 0
	}
	cur = max(0, min(cur, len(heights)-1))
	off = max(0, min(off, cur))
	used := 0
	for _, h := range heights[off : cur+1] {
		used += h
	}
	for ; off < cur && used > avail; off++ {
		used -= heights[off]
	}
	end := cur + 1
	for ; end < len(heights) && used+heights[end] <= avail; end++ {
		used += heights[end]
	}
	for ; end == len(heights) && off > 0 && used+heights[off-1] <= avail; off-- {
		used += heights[off-1]
	}
	return off, end
}
