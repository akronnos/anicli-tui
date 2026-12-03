package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"
)

var (
	colorBg        = lipgloss.Color("#0B0D14")
	colorSurface   = lipgloss.Color("#151926")
	colorSurface2  = lipgloss.Color("#1C2234")
	colorAccent    = lipgloss.Color("#7C6AF6")
	colorCyan      = lipgloss.Color("#38BDF8")
	colorGreen     = lipgloss.Color("#22C55E")
	colorAmber     = lipgloss.Color("#F59E0B")
	colorRed       = lipgloss.Color("#EF4444")
	colorText      = lipgloss.Color("#E2E8F0")
	colorMuted     = lipgloss.Color("#94A3B8")
	colorDim       = lipgloss.Color("#475569")
	colorBorder    = lipgloss.Color("#334155")
	colorHighlight = lipgloss.Color("#222B45")

	styleHeader = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorText).
			Background(colorSurface)

	styleBrand = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorAccent).
			Background(colorSurface)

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

	styleBox = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorBorder).
			Padding(0, 1)

	styleModal = lipgloss.NewStyle().
			Border(lipgloss.DoubleBorder()).
			BorderForeground(colorAccent).
			Background(colorBg).
			Padding(1, 2)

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

func renderProgressBar(pct float64, width int) string {
	if width < 4 {
		width = 4
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	filled := int((pct / 100.0) * float64(width))
	if filled > width {
		filled = width
	}
	bar := styleAccent.Render(strings.Repeat("█", filled)) +
		styleDim.Render(strings.Repeat("░", width-filled))
	return bar
}
