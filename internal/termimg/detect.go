package termimg

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"
)

// Caps is what a terminal reported about its graphics support.
type Caps struct {
	Replied bool // answered Primary Device Attributes (the query's end marker)
	Sixel   bool // DA1 lists attribute 4
	Kitty   bool // answered the kitty graphics query with OK
	ITerm2  bool // answered OSC 1337 ReportCellSize (iTerm2, Termux)
	// Cell size in pixels from CSI 16 t (or ReportCellSize); 0 = unknown.
	CellW, CellH int
}

// GraphicsQueries are written to the terminal by QueryTerminal. Primary
// Device Attributes goes last: every terminal answers it, and in order, so
// its reply marks the end of all the others.
func GraphicsQueries(kitty bool) string {
	q := "\x1b]1337;ReportCellSize\a" + // iTerm2 / Termux: cell size
		"\x1b[16t" // xterm window op: cell size in pixels
	if kitty {
		q = KittyQuery + q
	}
	return q + "\x1b[c"
}

var (
	da1Re      = regexp.MustCompile(`\x1b\[\?([0-9;]*)c`)
	kittyRe    = regexp.MustCompile(`\x1b_G([^\x1b]*)\x1b\\`)
	cellSizeRe = regexp.MustCompile(`\x1b\[6;([0-9]+);([0-9]+)t`)
	// iTerm2 answers "OSC 1337 ; ReportCellSize=h;w;scale ST" in points;
	// Termux "ESC 1337;ReportCellSize=h;w BEL" in pixels (no "]").
	reportCellRe = regexp.MustCompile(`ReportCellSize=([0-9.]+);([0-9.]+)(?:;([0-9.]+))?`)
)

// RepliesComplete reports whether b holds the DA1 reply that ends a query.
func RepliesComplete(b []byte) bool { return da1Re.Match(b) }

// ParseReplies reads the terminal's answers to GraphicsQueries.
func ParseReplies(b []byte) Caps {
	var c Caps
	if m := da1Re.FindSubmatch(b); m != nil {
		c.Replied = true
		for _, a := range bytes.Split(m[1], []byte{';'}) {
			if string(a) == "4" {
				c.Sixel = true
			}
		}
	}
	for _, m := range kittyRe.FindAllSubmatch(b, -1) {
		keys, msg, _ := strings.Cut(string(m[1]), ";")
		if hasKey(keys, "i=31") && msg == "OK" {
			c.Kitty = true
		}
	}
	if m := reportCellRe.FindSubmatch(b); m != nil {
		c.ITerm2 = true
		h, _ := strconv.ParseFloat(string(m[1]), 64)
		w, _ := strconv.ParseFloat(string(m[2]), 64)
		scale := 1.0
		if len(m[3]) > 0 {
			if s, err := strconv.ParseFloat(string(m[3]), 64); err == nil && s > 0 {
				scale = s
			}
		}
		c.CellW, c.CellH = int(w*scale), int(h*scale)
	}
	if m := cellSizeRe.FindSubmatch(b); m != nil {
		h, _ := strconv.Atoi(string(m[1]))
		w, _ := strconv.Atoi(string(m[2]))
		if w > 0 && h > 0 {
			c.CellW, c.CellH = w, h
		}
	}
	return c
}

func hasKey(keys, kv string) bool {
	for _, k := range strings.Split(keys, ",") {
		if k == kv {
			return true
		}
	}
	return false
}

// ChooseProtocol picks the best protocol the terminal supports: Kitty (full
// color, uploaded once), then iTerm2 inline images (full color JPEG), then
// Sixel (256 colors). getenv supplies the environment (os.Getenv).
func ChooseProtocol(c Caps, getenv func(string) string) Protocol {
	prog := getenv("TERM_PROGRAM")
	// Terminals known by name speak iTerm2 images even without answering
	// ReportCellSize (WezTerm) — but only trust the name when the terminal
	// itself answered, and not through a multiplexer: tmux and screen keep
	// the outer terminal's variables (LC_TERMINAL) and drop its images.
	named := c.Replied && !InMultiplexer(getenv) &&
		(prog == "iTerm.app" || prog == "WezTerm" || getenv("LC_TERMINAL") == "iTerm2")
	switch {
	case c.Kitty && prog != "WezTerm": // WezTerm's iTerm2 support is its most complete
		return ProtoKitty
	case c.ITerm2 || named:
		return ProtoITerm2
	case c.Sixel:
		return ProtoSixel
	}
	return ProtoNone
}

// InMultiplexer reports whether the program runs inside tmux or GNU screen.
func InMultiplexer(getenv func(string) string) bool {
	if getenv("TMUX") != "" || getenv("STY") != "" {
		return true
	}
	t := getenv("TERM")
	return strings.HasPrefix(t, "tmux") || strings.HasPrefix(t, "screen")
}

// ShouldQuery reports whether the terminal can be asked about graphics at
// all: the Linux console and dumb terminals print unknown sequences.
func ShouldQuery(getenv func(string) string) bool {
	switch getenv("TERM") {
	case "", "dumb", "linux":
		return false
	}
	return true
}

// QueryKitty reports whether the kitty query is worth sending: Termux never
// speaks it, and versions before 0.118.2 print unknown APC strings.
func QueryKitty(getenv func(string) string) bool {
	return getenv("TERMUX_VERSION") == ""
}
