package termimg

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
)

// Fill is how much of each terminal cell the block elements leave
// uncovered, as fractions of the cell height: a strip at the top and one at
// the bottom that only the cell's background color paints. Most desktop
// terminals draw block elements themselves, filling the cell (zero Fill);
// Termux draws the font's own glyphs, and fonts with a large line spacing
// (MesloLGL, for one) draw them shorter than the row. Render places every
// color knowing those strips, instead of drawing striped, smeared covers.
type Fill struct {
	Top, Bottom float64
}

// minFillStrip is the smallest strip worth modelling (~1 px of a 60 px
// row); thinner ones are anti-aliasing noise.
const minFillStrip = 1.0 / 64

// normalized clamps f to plausible strips: none thinner than minFillStrip,
// and at least half of the cell left to the glyphs (anything else is bad
// font data, drawn as if there were no strips).
func (f Fill) normalized() Fill {
	if f.Top < minFillStrip || math.IsNaN(f.Top) {
		f.Top = 0
	}
	if f.Bottom < minFillStrip || math.IsNaN(f.Bottom) {
		f.Bottom = 0
	}
	if f.Top+f.Bottom > 0.5 {
		return Fill{}
	}
	return f
}

// BlockFont is where a TrueType font draws its full block "█" in the line a
// terminal lays out for it, in font units (y grows upwards from the
// baseline).
type BlockFont struct {
	UnitsPerEm               int
	Ascent, Descent, LineGap int // line metrics; Descent is positive
	BlockTop, BlockBottom    int // the block's yMax and yMin
}

// Fill returns the strips a cell cellPx pixels tall leaves uncovered when
// the font is drawn the way Termux lays rows out: the text size is the
// integer that yields a cellPx row (ceil of the line spacing), the baseline
// sits the whole pixels of the ascent below the row top, and the line gap
// goes below the descent. cellPx <= 0 (pixel size unknown) gives the
// unrounded fractions, within a pixel of the real thing.
func (f BlockFont) Fill(cellPx float64) Fill {
	line := float64(f.Ascent + f.Descent + f.LineGap)
	if f.UnitsPerEm <= 0 || line <= 0 || f.BlockTop <= f.BlockBottom {
		return Fill{}
	}
	if cellPx > 0 {
		// The integer text sizes whose rows are cellPx pixels tall form an
		// interval shorter than one: at most one of them, else the size is
		// fractional and the plain ratio is as close as it gets.
		upem := float64(f.UnitsPerEm)
		size := math.Floor(cellPx * upem / line)
		if math.Ceil(line*size/upem-1e-9) != cellPx {
			size = cellPx * upem / line
		}
		px := size / upem
		baseline := math.Floor(float64(f.Ascent)*px + 1e-9)
		top := baseline - float64(f.BlockTop)*px
		bottom := cellPx - (baseline - float64(f.BlockBottom)*px)
		return Fill{Top: max(0, top) / cellPx, Bottom: max(0, bottom) / cellPx}
	}
	return Fill{
		Top:    max(0, float64(f.Ascent-f.BlockTop)) / line,
		Bottom: max(0, float64(f.Descent+f.LineGap+f.BlockBottom)) / line,
	}
}

// errFont reports a font ReadBlockFont cannot measure.
var errFont = errors.New("termimg: unsupported or malformed font")

// ReadBlockFont measures a TrueType font (glyf outlines; the first font of
// a collection): its line metrics — hhea, or OS/2 typo metrics when the
// font sets USE_TYPO_METRICS, the choice FreeType (and so Android) makes —
// and the bounds of its "█". Fonts without that glyph, CFF-flavoured
// OpenType and malformed files return an error.
func ReadBlockFont(r io.ReaderAt) (BlockFont, error) {
	var f BlockFont
	base := int64(0)
	hdr := make([]byte, 12)
	if _, err := r.ReadAt(hdr, 0); err != nil {
		return f, errFont
	}
	if string(hdr[:4]) == "ttcf" { // collection: tag, version, numFonts, offsets[]
		var off [4]byte
		if binary.BigEndian.Uint32(hdr[8:]) == 0 {
			return f, errFont
		}
		if _, err := r.ReadAt(off[:], 12); err != nil {
			return f, errFont
		}
		base = int64(binary.BigEndian.Uint32(off[:]))
		if _, err := r.ReadAt(hdr, base); err != nil {
			return f, errFont
		}
	}
	if v := binary.BigEndian.Uint32(hdr); v != 0x00010000 && string(hdr[:4]) != "true" {
		return f, errFont // CFF ("OTTO") or not a font
	}
	n := int(binary.BigEndian.Uint16(hdr[4:]))
	if n == 0 || n > 512 {
		return f, errFont
	}
	dir := make([]byte, 16*n)
	if _, err := r.ReadAt(dir, base+12); err != nil {
		return f, errFont
	}
	type table struct{ off, size int64 }
	tables := map[string]table{}
	for i := 0; i < n; i++ {
		e := dir[16*i:]
		tables[string(e[:4])] = table{int64(binary.BigEndian.Uint32(e[8:])), int64(binary.BigEndian.Uint32(e[12:]))}
	}
	read := func(tag string, off, size int64) ([]byte, error) {
		t, ok := tables[tag]
		if !ok || off < 0 || size < 0 || off+size > t.size || size > 1<<22 {
			return nil, errFont
		}
		b := make([]byte, size)
		if _, err := r.ReadAt(b, t.off+off); err != nil {
			return nil, errFont
		}
		return b, nil
	}
	i16 := func(b []byte, at int) int { return int(int16(binary.BigEndian.Uint16(b[at:]))) }
	u16 := func(b []byte, at int) int { return int(binary.BigEndian.Uint16(b[at:])) }

	head, err := read("head", 0, 54)
	if err != nil {
		return f, err
	}
	f.UnitsPerEm = u16(head, 18)
	longLoca := i16(head, 50) == 1
	hhea, err := read("hhea", 0, 10)
	if err != nil {
		return f, err
	}
	f.Ascent, f.Descent, f.LineGap = i16(hhea, 4), -i16(hhea, 6), i16(hhea, 8)
	if os2, err := read("OS/2", 0, 78); err == nil {
		typo := u16(os2, 62)&(1<<7) != 0 || (f.Ascent == 0 && f.Descent == 0)
		if typo && (i16(os2, 68) != 0 || i16(os2, 70) != 0) {
			f.Ascent, f.Descent, f.LineGap = i16(os2, 68), -i16(os2, 70), i16(os2, 72)
		} else if f.Ascent == 0 && f.Descent == 0 {
			f.Ascent, f.Descent, f.LineGap = u16(os2, 74), u16(os2, 76), 0
		}
	}

	gid, err := cmapLookup(read, '█')
	if err != nil {
		return f, err
	}
	var start, end int64
	if longLoca {
		b, err := read("loca", int64(gid)*4, 8)
		if err != nil {
			return f, err
		}
		start, end = int64(binary.BigEndian.Uint32(b)), int64(binary.BigEndian.Uint32(b[4:]))
	} else {
		b, err := read("loca", int64(gid)*2, 4)
		if err != nil {
			return f, err
		}
		start, end = 2*int64(u16(b, 0)), 2*int64(u16(b, 2))
	}
	if end-start < 10 {
		return f, errFont // empty glyph: nothing drawn
	}
	g, err := read("glyf", start, 10)
	if err != nil {
		return f, err
	}
	f.BlockBottom, f.BlockTop = i16(g, 4), i16(g, 8)
	if f.UnitsPerEm == 0 || f.BlockTop <= f.BlockBottom {
		return f, errFont
	}
	return f, nil
}

// cmapLookup finds the glyph of r in the font's Unicode cmap (format 12,
// else format 4); 0 (.notdef) is an error.
func cmapLookup(read func(tag string, off, size int64) ([]byte, error), r rune) (int, error) {
	hdr, err := read("cmap", 0, 4)
	if err != nil {
		return 0, err
	}
	n := int64(binary.BigEndian.Uint16(hdr[2:]))
	recs, err := read("cmap", 4, 8*n)
	if err != nil {
		return 0, err
	}
	var fmt4, fmt12 int64 = -1, -1
	for i := int64(0); i < n; i++ {
		e := recs[8*i:]
		platform, enc := binary.BigEndian.Uint16(e), binary.BigEndian.Uint16(e[2:])
		if platform != 0 && !(platform == 3 && (enc == 1 || enc == 10)) {
			continue // only Unicode subtables
		}
		off := int64(binary.BigEndian.Uint32(e[4:]))
		fb, err := read("cmap", off, 2)
		if err != nil {
			continue
		}
		switch binary.BigEndian.Uint16(fb) {
		case 4:
			fmt4 = off
		case 12:
			fmt12 = off
		}
	}
	gid := 0
	switch {
	case fmt12 >= 0:
		h, err := read("cmap", fmt12, 16)
		if err != nil {
			return 0, err
		}
		groups, err := read("cmap", fmt12+16, 12*int64(binary.BigEndian.Uint32(h[12:])))
		if err != nil {
			return 0, err
		}
		for i := 0; i+12 <= len(groups); i += 12 {
			lo, hi := rune(binary.BigEndian.Uint32(groups[i:])), rune(binary.BigEndian.Uint32(groups[i+4:]))
			if r >= lo && r <= hi {
				gid = int(binary.BigEndian.Uint32(groups[i+8:])) + int(r-lo)
				break
			}
		}
	case fmt4 >= 0 && r <= 0xFFFF:
		h, err := read("cmap", fmt4, 4)
		if err != nil {
			return 0, err
		}
		t, err := read("cmap", fmt4, int64(binary.BigEndian.Uint16(h[2:])))
		if err != nil || len(t) < 14 {
			return 0, errFont
		}
		segs := int(binary.BigEndian.Uint16(t[6:])) / 2
		if len(t) < 16+8*segs {
			return 0, errFont
		}
		ends, starts := 14, 16+2*segs
		deltas, ranges := starts+2*segs, starts+4*segs
		at := func(i int) int { return int(binary.BigEndian.Uint16(t[i:])) }
		c := int(r)
		for s := 0; s < segs; s++ {
			if at(ends+2*s) < c {
				continue
			}
			if at(starts+2*s) > c {
				break
			}
			if ro := at(ranges + 2*s); ro == 0 {
				gid = (c + at(deltas+2*s)) & 0xFFFF
			} else if i := ranges + 2*s + ro + 2*(c-at(starts+2*s)); i+2 <= len(t) {
				if gid = at(i); gid != 0 {
					gid = (gid + at(deltas+2*s)) & 0xFFFF
				}
			}
			break
		}
	}
	if gid == 0 {
		return 0, errFont
	}
	return gid, nil
}

// TermuxBlockFont measures the font Termux draws with, ~/.termux/font.ttf,
// when this process runs in a Termux session (not over SSH, where another
// terminal draws). ok is false anywhere else and for Termux's default font,
// whose block glyphs (Android's symbol fallback) fill the row.
func TermuxBlockFont() (BlockFont, bool) {
	if os.Getenv("TERMUX_VERSION") == "" || os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return BlockFont{}, false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return BlockFont{}, false
	}
	fh, err := os.Open(filepath.Join(home, ".termux", "font.ttf"))
	if err != nil {
		return BlockFont{}, false
	}
	defer fh.Close()
	f, err := ReadBlockFont(fh)
	return f, err == nil
}
