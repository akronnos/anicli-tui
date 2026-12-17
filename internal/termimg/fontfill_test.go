package termimg

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"math"
	"strconv"
	"strings"
	"testing"
)

// fontSpec describes a minimal TrueType font for ReadBlockFont: "█" is
// glyph 1, spanning blockBottom..blockTop.
type fontSpec struct {
	asc, desc, gap        int // hhea, desc negative as stored
	typo                  [3]int
	useTypo               bool
	blockTop, blockBottom int
	cmap12                bool // format 12 instead of format 4
	glyphArray            bool // format 4 through idRangeOffset/glyphIdArray
	longLoca              bool
	ttc                   bool
	noBlock               bool // "█" not in the cmap
	emptyGlyph            bool // "█" mapped to an outline-less glyph
}

func buildFont(s fontSpec) []byte {
	be := binary.BigEndian
	u16 := func(b *bytes.Buffer, v int) { _ = binary.Write(b, be, uint16(v)) }
	u32 := func(b *bytes.Buffer, v int) { _ = binary.Write(b, be, uint32(v)) }

	head := make([]byte, 54)
	be.PutUint16(head[18:], 2048)
	if s.longLoca {
		be.PutUint16(head[50:], 1)
	}
	hhea := make([]byte, 36)
	be.PutUint16(hhea[4:], uint16(int16(s.asc)))
	be.PutUint16(hhea[6:], uint16(int16(s.desc)))
	be.PutUint16(hhea[8:], uint16(int16(s.gap)))
	os2 := make([]byte, 96)
	be.PutUint16(os2[0:], 4)
	if s.useTypo {
		be.PutUint16(os2[62:], 1<<7)
	}
	be.PutUint16(os2[68:], uint16(int16(s.typo[0])))
	be.PutUint16(os2[70:], uint16(int16(s.typo[1])))
	be.PutUint16(os2[72:], uint16(int16(s.typo[2])))

	code := 0x2588
	if s.noBlock {
		code = 0x2587 // "▇" only
	}
	var sub bytes.Buffer
	enc := 1
	switch {
	case s.cmap12:
		enc = 10
		u16(&sub, 12)
		u16(&sub, 0)
		u32(&sub, 28)
		u32(&sub, 0)
		u32(&sub, 1)
		u32(&sub, code)
		u32(&sub, code)
		u32(&sub, 1)
	case s.glyphArray: // segment 0x2580..0x2588 maps through glyphIdArray
		var arr bytes.Buffer
		for c := 0x2580; c <= 0x2588; c++ {
			u16(&arr, map[bool]int{true: 1, false: 0}[c == code])
		}
		segs := 2
		u16(&sub, 4)
		u16(&sub, 16+8*segs+arr.Len())
		u16(&sub, 0)
		u16(&sub, 2*segs)
		u16(&sub, 0)
		u16(&sub, 0)
		u16(&sub, 0)
		u16(&sub, 0x2588) // endCode
		u16(&sub, 0xFFFF)
		u16(&sub, 0)      // reservedPad
		u16(&sub, 0x2580) // startCode
		u16(&sub, 0xFFFF)
		u16(&sub, 0) // idDelta
		u16(&sub, 1)
		u16(&sub, 2*segs) // idRangeOffset: from its own slot to glyphIdArray
		u16(&sub, 0)
		sub.Write(arr.Bytes())
	default:
		segs := 2
		u16(&sub, 4)
		u16(&sub, 16+8*segs)
		u16(&sub, 0)
		u16(&sub, 2*segs)
		u16(&sub, 0)
		u16(&sub, 0)
		u16(&sub, 0)
		u16(&sub, code)
		u16(&sub, 0xFFFF)
		u16(&sub, 0)
		u16(&sub, code)
		u16(&sub, 0xFFFF)
		u16(&sub, (1-code)&0xFFFF)
		u16(&sub, 1)
		u16(&sub, 0)
		u16(&sub, 0)
	}
	var cmap bytes.Buffer
	u16(&cmap, 0)
	u16(&cmap, 1)
	u16(&cmap, 3)
	u16(&cmap, enc)
	u32(&cmap, 12)
	cmap.Write(sub.Bytes())

	var glyf bytes.Buffer
	glyphLen := 12
	if !s.emptyGlyph {
		u16(&glyf, 1)
		u16(&glyf, 0)
		u16(&glyf, s.blockBottom)
		u16(&glyf, 1233)
		u16(&glyf, s.blockTop)
		u16(&glyf, 0)
	} else {
		glyphLen = 0
	}
	var loca bytes.Buffer
	for _, off := range []int{0, 0, glyphLen} {
		if s.longLoca {
			u32(&loca, off)
		} else {
			u16(&loca, off/2)
		}
	}

	tables := []struct {
		tag  string
		data []byte
	}{{"OS/2", os2}, {"cmap", cmap.Bytes()}, {"glyf", glyf.Bytes()}, {"head", head}, {"hhea", hhea}, {"loca", loca.Bytes()}}
	base := 0
	var out bytes.Buffer
	if s.ttc {
		out.WriteString("ttcf")
		u32(&out, 0x00010000)
		u32(&out, 1)
		u32(&out, 16)
		base = 16
	}
	u32(&out, 0x00010000)
	u16(&out, len(tables))
	u16(&out, 0)
	u16(&out, 0)
	u16(&out, 0)
	off := base + 12 + 16*len(tables)
	for _, t := range tables {
		out.WriteString(t.tag)
		u32(&out, 0)
		u32(&out, off)
		u32(&out, len(t.data))
		off += (len(t.data) + 3) &^ 3
	}
	for _, t := range tables {
		out.Write(t.data)
		out.Write(make([]byte, (4-len(t.data)%4)%4))
	}
	return out.Bytes()
}

// meslo is the user's MesloLGL Nerd Font Mono: blocks shorter than the row.
var meslo = fontSpec{asc: 2301, desc: -883, typo: [3]int{2301, -883, 0}, useTypo: true, blockTop: 1576, blockBottom: -512}

func TestReadBlockFont(t *testing.T) {
	want := BlockFont{UnitsPerEm: 2048, Ascent: 2301, Descent: 883, BlockTop: 1576, BlockBottom: -512}
	variants := map[string]func(*fontSpec){
		"format 4":            func(*fontSpec) {},
		"format 4 glyphArray": func(s *fontSpec) { s.glyphArray = true },
		"format 12, long loca, collection": func(s *fontSpec) {
			s.cmap12, s.longLoca, s.ttc = true, true, true
		},
	}
	for name, edit := range variants {
		s := meslo
		edit(&s)
		got, err := ReadBlockFont(bytes.NewReader(buildFont(s)))
		if err != nil || got != want {
			t.Fatalf("%s: ReadBlockFont = %+v, %v; want %+v", name, got, err, want)
		}
	}

	// hhea unless USE_TYPO_METRICS says the OS/2 typo metrics rule.
	s := meslo
	s.typo, s.useTypo = [3]int{1900, -500, 100}, false
	if got, _ := ReadBlockFont(bytes.NewReader(buildFont(s))); got.Ascent != 2301 || got.Descent != 883 || got.LineGap != 0 {
		t.Fatalf("without USE_TYPO_METRICS the hhea metrics apply: %+v", got)
	}
	s.useTypo = true
	if got, _ := ReadBlockFont(bytes.NewReader(buildFont(s))); got.Ascent != 1900 || got.Descent != 500 || got.LineGap != 100 {
		t.Fatalf("USE_TYPO_METRICS must select the typo metrics: %+v", got)
	}

	bad := map[string][]byte{
		"no █":        buildFont(func() fontSpec { s := meslo; s.noBlock = true; return s }()),
		"empty glyph": buildFont(func() fontSpec { s := meslo; s.emptyGlyph = true; return s }()),
		"CFF":         append([]byte("OTTO"), buildFont(meslo)[4:]...),
		"truncated":   buildFont(meslo)[:40],
		"not a font":  []byte("GIF89a, definitely not a font"),
	}
	for name, data := range bad {
		if _, err := ReadBlockFont(bytes.NewReader(data)); err == nil {
			t.Fatalf("%s: expected an error", name)
		}
	}
}

func TestBlockFontFillMatchesTermuxRows(t *testing.T) {
	f, err := ReadBlockFont(bytes.NewReader(buildFont(meslo)))
	if err != nil {
		t.Fatal(err)
	}
	// Measured on the user's screenshot (61 px rows, 39 px text): the block
	// spans 12.8..52.8 px of the row. Termux's layout predicts 12.99..52.75.
	fill := f.Fill(61)
	if top, bottom := fill.Top*61, fill.Bottom*61; math.Abs(top-12.99) > 0.02 || math.Abs(bottom-8.25) > 0.02 {
		t.Fatalf("Fill(61) strips = %.2f px / %.2f px, want 12.99 / 8.25", top, bottom)
	}
	// Unknown pixel size: plain font-unit fractions.
	if got := f.Fill(0); math.Abs(got.Top-725.0/3184) > 1e-9 || math.Abs(got.Bottom-371.0/3184) > 1e-9 {
		t.Fatalf("Fill(0) = %+v", got)
	}
	// No integer text size gives a 60.5 px row: still a sane fill.
	if got := f.Fill(60.5); got.Top <= 0 || got.Bottom <= 0 || got.Top+got.Bottom >= 0.5 {
		t.Fatalf("Fill(60.5) = %+v", got)
	}
	// Blocks taller than the line (Android's symbol fallback) leave no strips.
	tall := BlockFont{UnitsPerEm: 2048, Ascent: 1900, Descent: 500, BlockTop: 1993, BlockBottom: -600}
	if got := tall.Fill(40); got != (Fill{}) {
		t.Fatalf("overfilling blocks must give no strips, got %+v", got)
	}
	if (BlockFont{}).Fill(61) != (Fill{}) {
		t.Fatal("an empty BlockFont must give no strips")
	}

	for in, want := range map[Fill]Fill{
		{Top: 0.01, Bottom: 0.2}:  {Bottom: 0.2}, // sub-pixel strip: noise
		{Top: 0.3, Bottom: 0.3}:   {},            // implausible: ignored
		{Top: 0.21, Bottom: 0.13}: {Top: 0.21, Bottom: 0.13},
	} {
		if got := in.normalized(); got != want {
			t.Fatalf("%+v.normalized() = %+v, want %+v", in, got, want)
		}
	}
}

func TestRenderFillPaintsStripsWithBackground(t *testing.T) {
	// One cell: green strips (top and bottom quarter), red between them —
	// exactly what "█" shows when its glyph spans the middle half of the row.
	img := image.NewRGBA(image.Rect(0, 0, 8, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 8; x++ {
			c := color.RGBA{255, 0, 0, 255}
			if y < 4 || y >= 12 {
				c = color.RGBA{0, 255, 0, 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	fill := Fill{Top: 0.25, Bottom: 0.25}
	want := "\x1b[38;2;255;0;0;48;2;0;255;0m█\x1b[0m"
	for _, sym := range []Symbols{Blocks, HalfBlocks} {
		if got := Render(img, 1, 1, ModeTrueColor, sym, fill); len(got) != 1 || got[0] != want {
			t.Fatalf("sym %d: got %q, want %q", sym, got, want)
		}
	}
	// A glyph and its complement in swapped colors differ once strips show
	// the background: red over blue with a top strip must paint the strip
	// red, so blue is the foreground of a lower block. (The strip is the top
	// 16 px; block rows are 6 px, so the edge at 34 px is a row boundary.)
	img = image.NewRGBA(image.Rect(0, 0, 8, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 8; x++ {
			c := color.RGBA{255, 0, 0, 255}
			if y >= 34 {
				c = color.RGBA{0, 0, 255, 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	got := Render(img, 1, 1, ModeTrueColor, Blocks, Fill{Top: 0.25})
	if want := "\x1b[38;2;0;0;255;48;2;255;0;0m▅\x1b[0m"; len(got) != 1 || got[0] != want {
		t.Fatalf("red over blue with a top strip = %q, want %q", got, want)
	}
}

// glyphMasks maps every glyph Render emits to the block-area cells (8×8,
// bit y*8+x) its foreground paints.
func glyphMasks() map[string]uint64 {
	masks := map[string]uint64{" ": 0}
	for _, s := range gapShapes {
		var m uint64
		for y := 0; y < 8; y++ {
			for x := 0; x < 8; x++ {
				in := false
				switch s.kind {
				case shapeRows:
					in = y >= s.lo && y < s.hi
				case shapeCols:
					in = x >= s.lo && x < s.hi
				default:
					in = s.quads>>(y/4*2+x/4)&1 == 1
				}
				if in {
					m |= 1 << (y*8 + x)
				}
			}
		}
		masks[s.glyph] = m
	}
	return masks
}

type shownCell struct {
	glyph  string
	fg, bg [3]int
}

// parseCells reads Render's truecolor output back into cells.
func parseCells(t *testing.T, line string) []shownCell {
	t.Helper()
	var cells []shownCell
	var fg, bg [3]int
	for i := 0; i < len(line); {
		if strings.HasPrefix(line[i:], "\x1b[") {
			end := strings.IndexByte(line[i:], 'm')
			ps := strings.Split(line[i+2:i+end], ";")
			for k := 0; k < len(ps); k++ {
				switch ps[k] {
				case "38", "48":
					var c [3]int
					for j := 0; j < 3; j++ {
						c[j], _ = strconv.Atoi(ps[k+2+j])
					}
					if ps[k] == "38" {
						fg = c
					} else {
						bg = c
					}
					k += 4
				}
			}
			i += end + 1
			continue
		}
		r := []rune(line[i:])[0]
		cells = append(cells, shownCell{string(r), fg, bg})
		i += len(string(r))
	}
	return cells
}

// shownError simulates the terminal drawing lines with block glyphs that
// leave the fill strips uncovered, and sums its color error against img
// (at 8×64 points per cell).
func shownError(t *testing.T, img *image.RGBA, lines []string, cols int, fill Fill) float64 {
	t.Helper()
	const sub = 64
	ref := resample(img, cols*8, len(lines)*sub, color.RGBA{})
	masks := glyphMasks()
	var sum float64
	for r, l := range lines {
		cells := parseCells(t, l)
		if len(cells) != cols {
			t.Fatalf("row %d has %d cells, want %d", r, len(cells), cols)
		}
		for c, cell := range cells {
			mask, ok := masks[cell.glyph]
			if !ok {
				t.Fatalf("unknown glyph %q", cell.glyph)
			}
			for y := 0; y < sub; y++ {
				yc := (float64(y) + 0.5) / sub
				by := -1
				if yc >= fill.Top && yc < 1-fill.Bottom {
					by = int((yc - fill.Top) / (1 - fill.Top - fill.Bottom) * 8)
				}
				for x := 0; x < 8; x++ {
					shown := cell.bg
					if by >= 0 && mask>>(by*8+x)&1 == 1 {
						shown = cell.fg
					}
					p := ref.Pix[(r*sub+y)*ref.Stride+(c*8+x)*4:]
					for ch, w := range [3]float64{2, 4, 3} {
						d := float64(int(p[ch]) - shown[ch])
						sum += w * d * d
					}
				}
			}
		}
	}
	return sum
}

func TestFillAwareRenderingShowsCloserToTheImage(t *testing.T) {
	img := posterLike()
	f, _ := ReadBlockFont(bytes.NewReader(buildFont(meslo)))
	fill := f.Fill(61) // the user's Termux rows
	for _, size := range [][2]int{{19, 10}, {17, 12}} {
		for _, sym := range []Symbols{Blocks, HalfBlocks} {
			naive := shownError(t, img, Render(img, size[0], size[1], ModeTrueColor, sym, Fill{}), size[0], fill)
			aware := shownError(t, img, Render(img, size[0], size[1], ModeTrueColor, sym, fill), size[0], fill)
			// And what a terminal that fills its cells shows of the plain rendering.
			full := shownError(t, img, Render(img, size[0], size[1], ModeTrueColor, sym, Fill{}), size[0], Fill{})
			t.Logf("%v sym %d: shown error naive %.3g, fill-aware %.3g (%.0f%%), gapless terminal %.3g",
				size, sym, naive, aware, 100*aware/naive, full)
			// Real posters gain far more (−27..30% on the user's 86 cover, its
			// streaks gone); this noisy synthetic one still has to gain.
			if aware > 0.95*naive {
				t.Fatalf("%v sym %d: fill-aware rendering must show closer to the image: %.3g vs naive %.3g", size, sym, aware, naive)
			}
		}
	}
}
