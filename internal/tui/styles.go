package tui

import (
	"strings"
	"unicode"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"
	"golang.org/x/text/unicode/norm"

	"anicli-tui/internal/i18n"
)

// Palette — a calm dark theme with a single violet accent. Hex colors are
// degraded automatically by lipgloss/termenv on 256/16-color terminals and
// disabled entirely when NO_COLOR is set.
var (
	colorBg        = lipgloss.Color("#0E1018")
	colorSurface   = lipgloss.Color("#161A26")
	colorSurface2  = lipgloss.Color("#202538")
	colorAccent    = lipgloss.Color("#8B7CF8")
	colorAccentDim = lipgloss.Color("#4C4390")
	colorCyan      = lipgloss.Color("#5CC8F0")
	colorGreen     = lipgloss.Color("#34D399")
	colorAmber     = lipgloss.Color("#FBBF24")
	colorRed       = lipgloss.Color("#F87171")
	colorPink      = lipgloss.Color("#F472B6")
	colorText      = lipgloss.Color("#E5E9F0")
	colorMuted     = lipgloss.Color("#9AA4B8")
	colorDim       = lipgloss.Color("#5B6478")
	colorBackdrop  = lipgloss.Color("#3A4152")
	colorBorder    = lipgloss.Color("#2E3548")
	colorHighlight = lipgloss.Color("#262C42")

	styleHeader = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorText).
			Background(colorSurface)

	styleBrand = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#FFFFFF")).
			Background(colorAccent)

	styleBadgeSel = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#0B0D14")).
			Background(colorGreen)

	styleTabActive = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#FFFFFF")).
			Background(colorAccent)

	styleTabInactive = lipgloss.NewStyle().
				Foreground(colorMuted).
				Background(colorSurface2)

	styleSection = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorAccent)

	styleKey = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorCyan)

	styleBackdrop = lipgloss.NewStyle().
			Foreground(colorBackdrop)

	styleRowFocused = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#FFFFFF")).
			Background(colorHighlight)

	styleRowFocusedMuted = lipgloss.NewStyle().
				Foreground(colorCyan).
				Background(colorHighlight)

	styleRowNormal = lipgloss.NewStyle().
			Foreground(colorText)

	styleMuted = lipgloss.NewStyle().
			Foreground(colorMuted)

	styleDim = lipgloss.NewStyle().
			Foreground(colorDim)

	styleAccent = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorAccent)

	styleCyan = lipgloss.NewStyle().
			Foreground(colorCyan)

	styleGreen = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorGreen)

	styleAmber = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorAmber)

	styleRed = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorRed)

	styleFooter = lipgloss.NewStyle().
			Foreground(colorMuted).
			Background(colorSurface)

	styleFooterKey = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorCyan).
			Background(colorSurface)

	stylePreviewBox = lipgloss.NewStyle().
			Foreground(colorText).
			Background(colorSurface)
)

// truncW truncates s to fit within maxWidth terminal cells while properly
// preserving ANSI SGR escape codes (never corrupting styled strings!).
func truncW(s string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	if ansi.StringWidth(s) <= maxWidth {
		return s
	}
	if maxWidth == 1 {
		return "…"
	}
	return ansi.Truncate(s, maxWidth, "…")
}

// truncLeft truncates a plain path from the LEFT ("…/Letra R/Re-Zero") so the
// deepest/current folder name stays readable on narrow screens.
func truncLeft(s string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	if runewidth.StringWidth(s) <= maxWidth {
		return s
	}
	if maxWidth <= 2 {
		return "…"
	}
	runes := []rune(s)
	budget := maxWidth - 1 // reserve 1 col for '…'
	w := 0
	start := len(runes)
	for start > 0 {
		rw := runewidth.RuneWidth(runes[start-1])
		if w+rw > budget {
			break
		}
		w += rw
		start--
	}
	return "…" + string(runes[start:])
}

// wrapTwoLines splits plain text into up to 2 lines of maxWidth cells each,
// preferring clean word/separator breaks when possible.
func wrapTwoLines(s string, maxWidth int) (string, string) {
	if maxWidth <= 0 {
		return "", ""
	}
	if runewidth.StringWidth(s) <= maxWidth {
		return s, ""
	}
	runes := []rune(s)
	w := 0
	cut := 0
	lastBreak := -1
	for i, r := range runes {
		rw := runewidth.RuneWidth(r)
		if w+rw > maxWidth {
			cut = i
			break
		}
		w += rw
		if r == ' ' || r == '_' || r == '-' || r == '/' {
			lastBreak = i + 1
		}
		cut = i + 1
	}
	// Prefer a nearby separator if it keeps at least 55% of the first line full.
	if lastBreak > 0 && lastBreak*100 >= cut*55 && lastBreak < len(runes) {
		cut = lastBreak
	}
	l1 := strings.TrimRight(string(runes[:cut]), " ")
	rest := strings.TrimLeft(string(runes[cut:]), " ")
	l2 := truncW(rest, maxWidth)
	return l1, l2
}

func padRightW(s string, width int) string {
	t := truncW(s, width)
	w := ansi.StringWidth(t)
	if w >= width {
		return t
	}
	return t + strings.Repeat(" ", width-w)
}

func dividerLine(w int) string {
	if w <= 0 {
		return ""
	}
	return styleDim.Render(strings.Repeat("─", w))
}

// wrapWords wraps text cleanly to maxWidth terminal cells on space boundaries
// (keeping tokens like "[PT-BR]" and "2.0" together), falling back to separator
// or rune splits only when a single token is wider than maxWidth.
func wrapWords(s string, maxWidth int) string {
	if maxWidth <= 0 || s == "" {
		return s
	}
	rawLines := strings.Split(s, "\n")
	out := make([]string, 0, len(rawLines))
	for _, raw := range rawLines {
		if runewidth.StringWidth(raw) <= maxWidth {
			out = append(out, raw)
			continue
		}
		out = append(out, wrapSingleParagraph(raw, maxWidth)...)
	}
	return strings.Join(out, "\n")
}

func wrapSingleParagraph(s string, maxWidth int) []string {
	leadLen := 0
	for leadLen < len(s) && s[leadLen] == ' ' {
		leadLen++
	}
	lead := ""
	if leadLen > 0 && leadLen < maxWidth-4 {
		lead = s[:leadLen]
	}
	words := strings.Fields(s)
	if len(words) == 0 {
		return []string{""}
	}

	var lines []string
	cur := lead
	curW := runewidth.StringWidth(cur)
	firstInLine := true

	// appendHardToken breaks a token that is wider than a line. What comes
	// after it goes on in its last one.
	appendHardToken := func(tok string) {
		r := []rune(tok)
		for {
			w := 0
			cut := 0
			lastSep := -1
			for i, ch := range r {
				rw := runewidth.RuneWidth(ch)
				if w+rw > maxWidth {
					break
				}
				w += rw
				cut = i + 1
				if ch == '/' || ch == '_' || ch == '-' || ch == ']' {
					lastSep = i + 1
				}
			}
			if cut == len(r) {
				cur, curW = string(r), w
				return
			}
			if cut == 0 {
				cut = 1
			}
			if lastSep*100 >= cut*45 {
				cut = lastSep
			}
			lines = append(lines, string(r[:cut]))
			r = r[cut:]
		}
	}

	for _, w := range words {
		ww := runewidth.StringWidth(w)
		if firstInLine {
			if curW+ww <= maxWidth {
				cur += w
				curW += ww
				firstInLine = false
				continue
			}
			if cur != "" {
				lines = append(lines, cur)
				cur = ""
				curW = 0
			}
			if ww <= maxWidth {
				cur = w
				curW = ww
			} else {
				appendHardToken(w)
			}
			firstInLine = false
			continue
		}
		if curW+1+ww <= maxWidth {
			cur += " " + w
			curW += 1 + ww
			continue
		}
		lines = append(lines, cur)
		cur = ""
		curW = 0
		if ww <= maxWidth {
			cur = w
			curW = ww
		} else {
			appendHardToken(w)
		}
	}
	if !firstInLine && cur != "" {
		lines = append(lines, cur)
	}
	if len(lines) == 0 {
		return []string{""}
	}
	return lines
}

// formatChipLines packs bracketed tag chips like "[1080p]", "[PT-BR]" onto
// lines of at most maxWidth cells without ever splitting inside a single chip.
func formatChipLines(tags []string, maxWidth int) []string {
	if len(tags) == 0 || maxWidth <= 0 {
		return nil
	}
	var out []string
	cur := ""
	curW := 0
	for _, t := range tags {
		chip := "[" + t + "]"
		cw := runewidth.StringWidth(chip)
		if cw > maxWidth {
			if cur != "" {
				out = append(out, cur)
				cur = ""
				curW = 0
			}
			out = append(out, wrapSingleParagraph(chip, maxWidth)...)
			continue
		}
		if cur == "" {
			cur = chip
			curW = cw
		} else if curW+1+cw <= maxWidth {
			cur += " " + chip
			curW += 1 + cw
		} else {
			out = append(out, cur)
			cur = chip
			curW = cw
		}
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func renderProgressBar(pct float64, width int) string {
	return renderProgressBarColor(pct, width, colorAccent)
}

// partialBlocks are 1/8-cell steps so slow transfers still visibly move.
var partialBlocks = []string{"", "▏", "▎", "▍", "▌", "▋", "▊", "▉"}

// renderProgressBarColor draws a sub-cell precise bar (eighth blocks) in the
// given fill color over a dim track.
func renderProgressBarColor(pct float64, width int, fill lipgloss.TerminalColor) string {
	if width < 4 {
		width = 4
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	eighths := int((pct / 100.0) * float64(width*8))
	full := min(width, eighths/8)
	rem := eighths % 8
	head := ""
	if full < width && rem > 0 {
		head = partialBlocks[rem]
	}
	trackW := width - full - ansi.StringWidth(head)
	st := lipgloss.NewStyle().Foreground(fill)
	return st.Render(strings.Repeat("█", full)+head) + styleDim.Render(strings.Repeat("░", max(0, trackW)))
}

// stageColor maps a transfer stage to its semantic color.
func stageColor(done, failed, paused, idle bool) lipgloss.TerminalColor {
	switch {
	case failed:
		return colorRed
	case done:
		return colorGreen
	case paused:
		return colorAmber
	case idle:
		return colorDim
	}
	return colorAccent
}

// ---------------------------------------------------------------------------
// Glyphs & file-type icons (plain Unicode, no emoji/Nerd Font required so the
// UI renders identically on Termux, Windows Terminal and Linux consoles).
// ---------------------------------------------------------------------------

const (
	glyphFocusBar  = "▌"
	glyphChecked   = "●"
	glyphUnchecked = "○"
	glyphDir       = "▸"
	glyphVideo     = "▷"
	glyphAudio     = "♪"
	glyphImage     = "▣"
	glyphArchive   = "◈"
	glyphText      = "≡"
	glyphFile      = "·"
	glyphCloud     = "◎"
	glyphOK        = "✓"
	glyphErr       = "✗"
	glyphInfo      = "›"
	glyphStar      = "★"
)

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// fileIcon picks a type glyph from a file name.
func fileIcon(name string, isDir bool) string {
	if isDir {
		return glyphDir
	}
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".tar.enc"), strings.HasSuffix(lower, ".enc"):
		return glyphArchive
	}
	dot := strings.LastIndexByte(lower, '.')
	if dot < 0 {
		return glyphFile
	}
	switch lower[dot+1:] {
	case "mkv", "mp4", "avi", "m4v", "webm", "mov", "ts", "m2ts", "wmv", "flv", "ogm":
		return glyphVideo
	case "flac", "mp3", "m4a", "aac", "opus", "ogg", "wav", "ape", "alac", "wv", "tta", "cue":
		return glyphAudio
	case "jpg", "jpeg", "png", "webp", "gif", "bmp", "avif":
		return glyphImage
	case "zip", "rar", "7z", "tar", "gz", "xz", "zst", "torrent":
		return glyphArchive
	case "ass", "ssa", "srt", "vtt", "sup", "idx", "sub", "txt", "nfo", "md", "log":
		return glyphText
	}
	return glyphFile
}

// iconStyle colors a glyph by its semantic type.
func iconStyle(icon string) lipgloss.Style {
	switch icon {
	case glyphDir:
		return styleCyan
	case glyphVideo:
		return lipgloss.NewStyle().Foreground(colorAccent)
	case glyphAudio:
		return lipgloss.NewStyle().Foreground(colorPink)
	case glyphImage:
		return lipgloss.NewStyle().Foreground(colorAmber)
	case glyphArchive, glyphCloud, glyphOK:
		return lipgloss.NewStyle().Foreground(colorGreen)
	}
	return styleMuted
}

// ---------------------------------------------------------------------------
// Box drawing: rounded panels with titles/hints embedded in the border so no
// extra rows are spent on chrome (precious on 36x14 phone screens).
// ---------------------------------------------------------------------------

// drawBox renders bodyLines inside a rounded border exactly w cells wide.
// title (left) and badge (right) are embedded in the top border; hint is
// embedded in the bottom border. Body lines are truncated/padded to fit.
func drawBox(w int, title, badge, hint string, bodyLines []string, border lipgloss.TerminalColor, padX int) []string {
	if w < 8 {
		w = 8
	}
	innerW := max(1, w-2-padX*2)
	bs := lipgloss.NewStyle().Foreground(border)
	pad := strings.Repeat(" ", padX)

	out := make([]string, 0, len(bodyLines)+2)
	out = append(out, borderLine(w, "╭", "╮", title, badge, bs, styleSection))
	for _, ln := range bodyLines {
		out = append(out, bs.Render("│")+pad+padRightW(ln, innerW)+pad+bs.Render("│"))
	}
	out = append(out, borderLine(w, "╰", "╯", hint, "", bs, styleMuted))
	return out
}

// borderLine builds "╭─ title ──── badge ─╮" exactly w cells wide.
func borderLine(w int, left, right, title, badge string, bs, ts lipgloss.Style) string {
	inner := w - 2
	if inner < 0 {
		inner = 0
	}
	var b strings.Builder
	b.WriteString(bs.Render(left))
	used := 0
	if title != "" && inner >= 6 {
		maxT := inner - 4
		if badge != "" {
			maxT -= ansi.StringWidth(badge) + 3
		}
		if maxT >= 3 {
			t := truncW(title, maxT)
			b.WriteString(bs.Render("─ "))
			b.WriteString(ts.Render(t))
			b.WriteString(" ")
			used += 3 + ansi.StringWidth(t)
		}
	}
	badgeW := 0
	if badge != "" {
		badgeW = ansi.StringWidth(badge) + 3
	}
	fill := inner - used - badgeW
	if fill < 1 {
		badgeW = 0
		fill = inner - used
	}
	if fill > 0 {
		b.WriteString(bs.Render(strings.Repeat("─", fill)))
	}
	if badgeW > 0 {
		b.WriteString(" ")
		b.WriteString(styleMuted.Render(badge))
		b.WriteString(bs.Render(" ─"))
	}
	b.WriteString(bs.Render(right))
	return b.String()
}

// cutPlain returns the plain-text (no ANSI) cell range [from, to) of s,
// padding with spaces where a wide rune straddles a boundary.
func cutPlain(s string, from, to int) string {
	if to <= from {
		return ""
	}
	var b strings.Builder
	col := 0
	for _, r := range s {
		rw := runewidth.RuneWidth(r)
		if rw == 0 {
			continue
		}
		end := col + rw
		switch {
		case end <= from:
		case col >= to:
		case col < from || end > to:
			// wide rune straddles the cut: replace visible cells with spaces
			for c := max(col, from); c < min(end, to); c++ {
				b.WriteByte(' ')
			}
		default:
			b.WriteRune(r)
		}
		col = end
		if col >= to {
			break
		}
	}
	if col < to {
		b.WriteString(strings.Repeat(" ", to-max(col, from)))
	}
	return b.String()
}

// overlayCenter floats fg (a rendered modal) over a dimmed copy of bg, both
// sized to w×h, so dialogs read as layered on top of the current tab.
func overlayCenter(bg, fg string, w, h int) string {
	bgLines := strings.Split(bg, "\n")
	fgLines := strings.Split(fg, "\n")
	fgW := 0
	for _, l := range fgLines {
		fgW = max(fgW, ansi.StringWidth(l))
	}
	fgW = min(fgW, w)
	if len(fgLines) > h {
		fgLines = fgLines[:h]
	}
	x0 := max(0, (w-fgW)/2)
	y0 := max(0, (h-len(fgLines))/2)

	out := make([]string, h)
	for y := 0; y < h; y++ {
		plain := ""
		if y < len(bgLines) {
			plain = ansi.Strip(bgLines[y])
		}
		if y >= y0 && y < y0+len(fgLines) {
			left := cutPlain(plain, 0, x0)
			right := cutPlain(plain, x0+fgW, w)
			mid := padRightW(fgLines[y-y0], fgW)
			out[y] = styleBackdrop.Render(left) + mid + styleBackdrop.Render(right)
			continue
		}
		out[y] = styleBackdrop.Render(cutPlain(plain, 0, w))
	}
	return strings.Join(out, "\n")
}

// foldText lowercases and strips diacritics ("Catalog" -> "catalogo") for
// accent-insensitive matching in the command palette.
func foldText(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range norm.NFD.String(s) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// nItens formats an item count with its plural ("1 item", "3 items").
func nItens(n int) string {
	if n == 1 {
		return "1 item"
	}
	return i18n.F("%d items", n)
}
