// Package termimg draws raster images (anime covers) as Unicode block text:
// every terminal cell shows two stacked pixels — "▀" painted with the top
// pixel as foreground and the bottom one as background — or, with Blocks,
// 8×8 samples drawn as the block element (quadrant ▘▚▌ or eighth ▂▅▎▊)
// and the two colors that represent them best. Unlike
// Sixel or the Kitty/iTerm2 graphics protocols this works in every color
// terminal (Termux, Windows Terminal, xterm, tmux, SSH sessions) and composes
// with lipgloss layouts like any other styled text, so a cover can sit inside
// a bordered panel, be clipped or padded.
//
// Resampling is a gamma-correct area average (box filter over linear light):
// the right filter for the strong downscales involved (a 225×318 poster into
// ~14×20 cells) — no aliasing, no muddy darkening of fine detail. Sharper
// kernels (Catmull-Rom, Lanczos) were measured on real posters: at 8×8
// samples per cell they change no visible cell, only add ringing.
package termimg

import (
	"bytes"
	"image"
	"image/color"
	_ "image/gif"  // register decoder
	_ "image/jpeg" // register decoder
	_ "image/png"  // register decoder
	"math"
	"strconv"
	"strings"

	"anicli-tui/internal/i18n"
)

// Mode selects how pixel colors are encoded in the output.
type Mode int

const (
	// ModeOff draws nothing (no color support, NO_COLOR, 16-color terminals:
	// a 16-color cover is unrecognizable).
	ModeOff Mode = iota
	// Mode256 quantizes to the xterm 256-color palette (6×6×6 cube + grays).
	Mode256
	// ModeTrueColor emits 24-bit SGR colors.
	ModeTrueColor
)

// halfBlock is the glyph of every HalfBlocks cell: the top pixel is its
// foreground color, the bottom pixel its background.
const halfBlock = "▀"

// DefaultCellAspect is the width/height ratio of one terminal cell assumed
// when the terminal does not report its pixel size. Monospace cells are about
// twice as tall as wide, so a half-block pixel is roughly square.
const DefaultCellAspect = 0.5

// clampAspect accepts measured cell ratios within the range real fonts
// produce; anything else is a bogus report and falls back to the default.
func clampAspect(a float64) (float64, bool) {
	if math.IsNaN(a) || a < 0.25 || a > 1.0 {
		return DefaultCellAspect, false
	}
	return a, true
}

// MaxPixels bounds the decoded image area: a huge local photo must not
// exhaust a phone's memory just to draw a thumbnail.
const MaxPixels = 40_000_000

var (
	// ErrUnsupported reports data that is not a decodable JPEG/PNG/GIF.
	ErrUnsupported = i18n.Error("image format not supported")
	// ErrTooLarge reports images above MaxPixels.
	ErrTooLarge = i18n.Error("image too large")
)

// Prepare decodes JPEG/PNG/GIF data and shrinks it so neither side exceeds
// maxSide (0 = keep size), compositing transparent pixels over bg. The
// result is a small opaque RGBA image, cheap to keep in memory and to
// re-render at any cell size.
func Prepare(data []byte, maxSide int, bg color.RGBA) (*image.RGBA, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, ErrUnsupported
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, ErrUnsupported
	}
	if int64(cfg.Width)*int64(cfg.Height) > MaxPixels {
		return nil, ErrTooLarge
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, ErrUnsupported
	}
	b := img.Bounds()
	dw, dh := b.Dx(), b.Dy()
	if dw <= 0 || dh <= 0 {
		return nil, ErrUnsupported
	}
	if maxSide > 0 && (dw > maxSide || dh > maxSide) {
		scale := math.Min(float64(maxSide)/float64(dw), float64(maxSide)/float64(dh))
		dw = max(1, int(math.Round(float64(dw)*scale)))
		dh = max(1, int(math.Round(float64(dh)*scale)))
	}
	return resample(img, dw, dh, bg), nil
}

// FitCells returns the largest cols×rows cell box, within maxCols×maxRows,
// that shows an imgW×imgH image without distortion. cellAspect is the width
// divided by the height of one terminal cell (see CellAspect); each cell
// holds one pixel column and two pixel rows.
func FitCells(imgW, imgH, maxCols, maxRows int, cellAspect float64) (cols, rows int) {
	if imgW <= 0 || imgH <= 0 || maxCols <= 0 || maxRows <= 0 {
		return 0, 0
	}
	if cellAspect <= 0 {
		cellAspect = DefaultCellAspect
	}
	// cols·cellW / (rows·cellH) must equal imgW/imgH.
	colsPerRow := float64(imgW) / float64(imgH) / cellAspect
	rows = maxRows
	cols = int(math.Round(float64(rows) * colsPerRow))
	if cols > maxCols {
		cols = maxCols
		rows = int(math.Round(float64(cols) / colsPerRow))
	}
	return max(1, min(cols, maxCols)), max(1, min(rows, maxRows))
}

// Symbols selects the block characters cells are drawn with.
type Symbols int

const (
	// HalfBlocks draws every cell as "▀": 1×2 pixels with exact colors. It
	// only needs the half block, which every terminal font has (and, around
	// the strips of a Fill, its siblings "▄" and "█").
	HalfBlocks Symbols = iota
	// Blocks samples every cell at 8×8 and draws it with the block element
	// that fits best — quadrants (▘▝▖▗▚▞▌▐▀) or horizontal/vertical eighths
	// (▁▂▃▅▆▇, ▏▎▍▋▊▉) — in the two colors that represent it best. Edges
	// land within an eighth of a cell instead of a half: sharper thumbnails,
	// most of all with fonts whose cells are tall.
	Blocks
)

// Render draws img into exactly rows lines of exactly cols cells. Every line
// starts with explicit colors and ends with an SGR reset, so lines can be
// placed anywhere (panels, joins, overlays) without bleeding into neighbours.
// fill is the part of each cell the terminal's block glyphs leave uncovered
// (zero for most terminals): colors are then fitted to what is really drawn.
// Returns nil for ModeOff or empty input.
func Render(img *image.RGBA, cols, rows int, mode Mode, sym Symbols, fill Fill) []string {
	if img == nil || img.Bounds().Empty() || cols <= 0 || rows <= 0 || mode == ModeOff {
		return nil
	}
	lay := newCellLayout(fill.normalized())
	shapes := blockShapes
	switch {
	case sym == HalfBlocks && lay.gapless():
		return encodeHalves(resample(img, cols, rows*2, color.RGBA{}), cols, rows, mode)
	case sym == HalfBlocks:
		shapes = halfGapShapes
	case !lay.gapless():
		shapes = gapShapes
	}
	b := img.Bounds()
	px := resampleSpans(img, spans(b.Dx(), cols*8), cellSpans(b.Dy(), rows, lay.parts), color.RGBA{})
	return encodeBlocks(px, cols, rows, mode, shapes, lay)
}

// cellLayout is how a cell is sampled: 8 rows over the area the block
// glyphs cover, plus one row for each strip they leave uncovered (Fill),
// which only the background color paints.
type cellLayout struct {
	parts         []float64 // sample row heights, fractions of the cell
	block         int       // index of the first of the 8 block rows
	wTop, wBottom float32   // strip row weights, in block rows (0: no strip)
}

func newCellLayout(f Fill) cellLayout {
	var l cellLayout
	blk := (1 - f.Top - f.Bottom) / 8
	if f.Top > 0 {
		l.parts = append(l.parts, f.Top)
		l.block = 1
		l.wTop = float32(f.Top / blk)
	}
	for i := 0; i < 8; i++ {
		l.parts = append(l.parts, blk)
	}
	if f.Bottom > 0 {
		l.parts = append(l.parts, f.Bottom)
		l.wBottom = float32(f.Bottom / blk)
	}
	return l
}

func (l cellLayout) gapless() bool { return l.wTop == 0 && l.wBottom == 0 }

// encodeHalves draws px (cols×2rows pixels) as half-block cells.
func encodeHalves(px *image.RGBA, cols, rows int, mode Mode) []string {
	lines := make([]string, rows)
	var sb strings.Builder
	for r := 0; r < rows; r++ {
		sb.Reset()
		sb.Grow(cols * 24)
		const none = ^uint32(0)
		prevFG, prevBG := none, none
		top := px.Pix[(2*r)*px.Stride:]
		bot := px.Pix[(2*r+1)*px.Stride:]
		for x := 0; x < cols; x++ {
			i := x * 4
			fg := encodeColor(top[i], top[i+1], top[i+2], mode)
			bg := encodeColor(bot[i], bot[i+1], bot[i+2], mode)
			if fg != prevFG || bg != prevBG {
				sb.WriteString("\x1b[")
				if fg != prevFG {
					writeColor(&sb, fg, mode, false)
					if bg != prevBG {
						sb.WriteByte(';')
					}
				}
				if bg != prevBG {
					writeColor(&sb, bg, mode, true)
				}
				sb.WriteByte('m')
				prevFG, prevBG = fg, bg
			}
			sb.WriteString(halfBlock)
		}
		sb.WriteString("\x1b[0m")
		lines[r] = sb.String()
	}
	return lines
}

// blockShape is one way to split a cell in two colors: the glyph paints a
// row range, a column range or a set of quadrants of the cell's 8×8 samples
// in the foreground color and the rest in the background color.
type blockShape struct {
	glyph, comp string  // comp draws the complement split ("" = no glyph)
	kind        uint8   // shapeRows, shapeCols or shapeQuads
	lo, hi      int     // foreground rows or columns [lo, hi)
	quads       uint8   // foreground quadrants: bit 0 TL, 1 TR, 2 BL, 3 BR
	n           float32 // foreground samples
}

const (
	shapeRows = iota
	shapeCols
	shapeQuads
)

// blockShapes are the splits Blocks tries, in tie-break order: the half
// block first, so cells that need nothing finer look exactly like the
// HalfBlocks rendering, then quadrants, then eighths.
var blockShapes = func() []blockShape {
	quad := func(glyph, comp string, quads uint8) blockShape {
		n := 0
		for q := 0; q < 4; q++ {
			n += 16 * int(quads>>q&1)
		}
		return blockShape{glyph: glyph, comp: comp, kind: shapeQuads, quads: quads, n: float32(n)}
	}
	shapes := []blockShape{
		{glyph: "▀", comp: "▄", kind: shapeRows, lo: 0, hi: 4, n: 32},
		{glyph: "▌", comp: "▐", kind: shapeCols, lo: 0, hi: 4, n: 32},
		quad("▚", "▞", 0b1001),
		quad("▘", "▟", 0b0001), quad("▝", "▙", 0b0010), quad("▖", "▜", 0b0100), quad("▗", "▛", 0b1000),
	}
	lower := [...]string{"▁", "▂", "▃", "", "▅", "▆", "▇"} // bottom k eighths
	left := [...]string{"▏", "▎", "▍", "", "▋", "▊", "▉"}  // left k eighths
	for k := 1; k <= 7; k++ {
		if k == 4 { // the halves above
			continue
		}
		shapes = append(shapes,
			blockShape{glyph: lower[k-1], kind: shapeRows, lo: 8 - k, hi: 8, n: float32(8 * k)},
			blockShape{glyph: left[k-1], kind: shapeCols, lo: 0, hi: k, n: float32(8 * k)})
	}
	return shapes
}()

// gapShapes are the shapes for cells with uncovered strips. The strips
// always show the background color, so a glyph and its complement in
// swapped colors no longer look alike: both are fitted as shapes of their
// own (no comp swapping), and the full block "█" — strips against the rest
// of the cell — joins them. halfGapShapes is the HalfBlocks subset.
var gapShapes, halfGapShapes = func() ([]blockShape, []blockShape) {
	var all []blockShape
	for _, s := range blockShapes {
		c := s
		c.comp = ""
		all = append(all, c)
		if s.comp == "" {
			continue
		}
		inv := blockShape{glyph: s.comp, kind: s.kind, n: 64 - s.n}
		switch {
		case s.kind == shapeQuads:
			inv.quads = 0b1111 ^ s.quads
		case s.lo == 0:
			inv.lo, inv.hi = s.hi, 8
		default:
			inv.lo, inv.hi = 0, s.lo
		}
		all = append(all, inv)
	}
	full := blockShape{glyph: "█", kind: shapeRows, lo: 0, hi: 8, n: 64}
	all = append(all, full)
	return all, []blockShape{all[0], all[1], full} // ▀ ▄ █
}()

// sampleSums accumulates a group of samples: linear light for the group's
// mean color, sRGB values and their squares for its error. All values are
// integers below 2^24 (64·255²), so float32 sums stay exact.
type sampleSums struct{ lin, s, s2 [3]float32 }

func (a *sampleSums) add(b *sampleSums) {
	for c := 0; c < 3; c++ {
		a.lin[c] += b.lin[c]
		a.s[c] += b.s[c]
		a.s2[c] += b.s2[c]
	}
}

func (a *sampleSums) minus(b *sampleSums) sampleSums {
	var d sampleSums
	for c := 0; c < 3; c++ {
		d.lin[c] = a.lin[c] - b.lin[c]
		d.s[c] = a.s[c] - b.s[c]
		d.s2[c] = a.s2[c] - b.s2[c]
	}
	return d
}

// lumaWeights weigh channel errors roughly like the eye does.
var lumaWeights = [3]float32{2, 4, 3}

// fit returns the mean color of a group of n samples (averaged in linear
// light, like the resampler) and its weighted squared sRGB error.
func (a *sampleSums) fit(n float32) (mean [3]uint8, err float32) {
	for c := 0; c < 3; c++ {
		mean[c] = toSRGB(a.lin[c] / n)
		m := float32(mean[c])
		err += lumaWeights[c] * (a.s2[c] - 2*m*a.s[c] + n*m*m)
	}
	return mean, err
}

// encodeBlocks draws px (8 columns and len(lay.parts) rows of samples per
// cell) as block-element cells, each the best of shapes.
func encodeBlocks(px *image.RGBA, cols, rows int, mode Mode, shapes []blockShape, lay cellLayout) []string {
	perCell := len(lay.parts)
	lines := make([]string, rows)
	var sb strings.Builder
	const none = ^uint32(0)
	for r := 0; r < rows; r++ {
		sb.Reset()
		sb.Grow(cols * 24)
		prevFG, prevBG := none, none
		for x := 0; x < cols; x++ {
			shape, f, b, _ := bestShape(px, x*8, r*perCell, shapes, lay)
			fg := encodeColor(f[0], f[1], f[2], mode)
			bg := encodeColor(b[0], b[1], b[2], mode)
			glyph := shape.glyph
			switch {
			case fg == bg: // one color: a space, the foreground is irrelevant
				glyph, fg = " ", prevFG
			case shape.comp != "" && b2i(bg == prevFG)+b2i(fg == prevBG) > b2i(fg == prevFG)+b2i(bg == prevBG):
				// The complement glyph keeps more of the current colors.
				glyph, fg, bg = shape.comp, bg, fg
			}
			if fg != prevFG || bg != prevBG {
				sb.WriteString("\x1b[")
				if fg != prevFG {
					writeColor(&sb, fg, mode, false)
					if bg != prevBG {
						sb.WriteByte(';')
					}
				}
				if bg != prevBG {
					writeColor(&sb, bg, mode, true)
				}
				sb.WriteByte('m')
				prevFG, prevBG = fg, bg
			}
			sb.WriteString(glyph)
		}
		sb.WriteString("\x1b[0m")
		lines[r] = sb.String()
	}
	return lines
}

// bestShape fits every shape to the cell whose samples start at (x0, y0)
// (laid out as lay says) and returns the one with the least error, its two
// colors and the error. One pass gathers prefix sums over the block rows and
// columns and the quadrant sums, so each shape costs a subtraction instead
// of a pass over 64 samples. Strip rows only ever join the background.
func bestShape(px *image.RGBA, x0, y0 int, shapes []blockShape, lay cellLayout) (best *blockShape, fg, bg [3]uint8, bestErr float32) {
	var rowPre, colPre [9]sampleSums // rowPre[k]: rows 0..k-1; colPre likewise
	var cols [8]sampleSums
	var quads [4]sampleSums
	by := y0 + lay.block
	for y := 0; y < 8; y++ {
		p := px.Pix[(by+y)*px.Stride+x0*4:]
		p = p[:32]
		var half [2]sampleSums // left and right half of the row
		for x := 0; x < 8; x++ {
			h, c := &half[x>>2], &cols[x]
			for ch := 0; ch < 3; ch++ {
				v := p[x*4+ch]
				l, f := srgbToLinear[v], float32(v)
				f2 := f * f
				h.lin[ch] += l
				h.s[ch] += f
				h.s2[ch] += f2
				c.lin[ch] += l
				c.s[ch] += f
				c.s2[ch] += f2
			}
		}
		q := y >> 2 * 2
		quads[q].add(&half[0])
		quads[q+1].add(&half[1])
		rowPre[y+1] = rowPre[y]
		rowPre[y+1].add(&half[0])
		rowPre[y+1].add(&half[1])
	}
	for x := 0; x < 8; x++ {
		colPre[x+1] = colPre[x]
		colPre[x+1].add(&cols[x])
	}
	total := rowPre[8]
	totalN := float32(64)
	strip := func(y int, w float32) {
		p := px.Pix[y*px.Stride+x0*4:]
		p = p[:32]
		var g sampleSums
		for x := 0; x < 8; x++ {
			for ch := 0; ch < 3; ch++ {
				v := p[x*4+ch]
				f := float32(v)
				g.lin[ch] += srgbToLinear[v]
				g.s[ch] += f
				g.s2[ch] += f * f
			}
		}
		for ch := 0; ch < 3; ch++ {
			g.lin[ch] *= w
			g.s[ch] *= w
			g.s2[ch] *= w
		}
		total.add(&g)
		totalN += 8 * w
	}
	if lay.wTop > 0 {
		strip(y0, lay.wTop)
	}
	if lay.wBottom > 0 {
		strip(by+8, lay.wBottom)
	}
	bestErr = float32(math.MaxFloat32)
	for i := range shapes {
		sh := &shapes[i]
		if totalN-sh.n <= 0 {
			continue // "█" with no strips: nothing for the background
		}
		var g sampleSums
		switch sh.kind {
		case shapeRows:
			g = rowPre[sh.hi].minus(&rowPre[sh.lo])
		case shapeCols:
			g = colPre[sh.hi].minus(&colPre[sh.lo])
		default:
			for q := 0; q < 4; q++ {
				if sh.quads>>q&1 == 1 {
					g.add(&quads[q])
				}
			}
		}
		rest := total.minus(&g)
		f, ef := g.fit(sh.n)
		b, eb := rest.fit(totalN - sh.n)
		if e := ef + eb; e < bestErr {
			best, bestErr, fg, bg = sh, e, f, b
			if e <= 0 {
				break
			}
		}
	}
	return best, fg, bg, bestErr
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// encodeColor packs a pixel as 0xRRGGBB (truecolor) or a palette index.
func encodeColor(r, g, b uint8, mode Mode) uint32 {
	if mode == Mode256 {
		return uint32(To256(r, g, b))
	}
	return uint32(r)<<16 | uint32(g)<<8 | uint32(b)
}

func writeColor(sb *strings.Builder, c uint32, mode Mode, bg bool) {
	if bg {
		sb.WriteString("48;")
	} else {
		sb.WriteString("38;")
	}
	if mode == Mode256 {
		sb.WriteString("5;")
		sb.WriteString(strconv.Itoa(int(c)))
		return
	}
	sb.WriteString("2;")
	sb.WriteString(strconv.Itoa(int(c >> 16 & 0xff)))
	sb.WriteByte(';')
	sb.WriteString(strconv.Itoa(int(c >> 8 & 0xff)))
	sb.WriteByte(';')
	sb.WriteString(strconv.Itoa(int(c & 0xff)))
}

// cubeLevels are the channel values of the xterm 6×6×6 color cube.
var cubeLevels = [6]int{0, 95, 135, 175, 215, 255}

func cubeIndex(v uint8) int {
	switch {
	case v < 48:
		return 0
	case v < 115:
		return 1
	}
	return (int(v) - 35) / 40
}

// To256 maps an sRGB color to the nearest xterm 256-color index, choosing
// between the color cube (16–231) and the gray ramp (232–255).
func To256(r, g, b uint8) uint8 {
	ri, gi, bi := cubeIndex(r), cubeIndex(g), cubeIndex(b)
	cubeDist := sq(int(r)-cubeLevels[ri]) + sq(int(g)-cubeLevels[gi]) + sq(int(b)-cubeLevels[bi])

	avg := (int(r) + int(g) + int(b)) / 3
	grayIdx := min(23, max(0, (avg-8+5)/10)) // gray levels are 8, 18 … 238
	gv := 8 + 10*grayIdx
	grayDist := sq(int(r)-gv) + sq(int(g)-gv) + sq(int(b)-gv)

	if grayDist < cubeDist {
		return uint8(232 + grayIdx)
	}
	return uint8(16 + 36*ri + 6*gi + bi)
}

func sq(v int) int { return v * v }

// ---------------------------------------------------------------------------
// Resampling
// ---------------------------------------------------------------------------

// srgbToLinear maps 8-bit sRGB to linear light; linearToSRGB is its inverse
// sampled at 4096 steps (finer than one 8-bit level everywhere).
var (
	srgbToLinear [256]float32
	linearToSRGB [4096]uint8
)

func init() {
	for i := range srgbToLinear {
		c := float64(i) / 255
		if c <= 0.04045 {
			c /= 12.92
		} else {
			c = math.Pow((c+0.055)/1.055, 2.4)
		}
		srgbToLinear[i] = float32(c)
	}
	for i := range linearToSRGB {
		l := float64(i) / float64(len(linearToSRGB)-1)
		var s float64
		if l <= 0.0031308 {
			s = l * 12.92
		} else {
			s = 1.055*math.Pow(l, 1/2.4) - 0.055
		}
		linearToSRGB[i] = uint8(math.Round(math.Max(0, math.Min(1, s)) * 255))
	}
}

func toSRGB(v float32) uint8 {
	i := int(v*float32(len(linearToSRGB)-1) + 0.5)
	if i < 0 {
		i = 0
	} else if i >= len(linearToSRGB) {
		i = len(linearToSRGB) - 1
	}
	return linearToSRGB[i]
}

type contrib struct {
	idx int
	w   float32
}

// spans lists, for each of dstN output samples, the source samples it covers
// and their overlap weights (summing to 1): an exact box filter that also
// handles non-integer ratios and upscaling.
func spans(srcN, dstN int) [][]contrib {
	return cellSpans(srcN, dstN, []float64{1})
}

// cellSpans is spans for srcN source samples split into cells equal cells,
// each split again into samples of the given fractions (summing to 1).
func cellSpans(srcN, cells int, parts []float64) [][]contrib {
	scale := float64(srcN) / float64(cells)
	bounds := make([]float64, 0, cells*len(parts)+1)
	for c := 0; c < cells; c++ {
		at := float64(c)
		for _, p := range parts {
			bounds = append(bounds, at*scale)
			at += p
		}
	}
	bounds = append(bounds, float64(srcN))
	out := make([][]contrib, len(bounds)-1)
	for d := range out {
		lo, hi := bounds[d], bounds[d+1]
		first := int(math.Floor(lo))
		last := min(srcN-1, int(math.Ceil(hi))-1)
		var cs []contrib
		var sum float64
		for s := first; s <= last; s++ {
			ov := math.Min(hi, float64(s+1)) - math.Max(lo, float64(s))
			if ov <= 1e-9 {
				continue
			}
			cs = append(cs, contrib{idx: s, w: float32(ov)})
			sum += ov
		}
		if len(cs) == 0 { // degenerate rounding: fall back to nearest
			cs = []contrib{{idx: min(srcN-1, max(0, first)), w: 1}}
			sum = 1
		}
		for i := range cs {
			cs[i].w = float32(float64(cs[i].w) / sum)
		}
		out[d] = cs
	}
	return out
}

// resample scales src to dw×dh with a separable area average in linear light.
// Source rows are streamed one at a time, so any decoded image type works
// without first materializing a full-size RGBA copy.
func resample(src image.Image, dw, dh int, bg color.RGBA) *image.RGBA {
	b := src.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 || dw <= 0 || dh <= 0 {
		return image.NewRGBA(image.Rect(0, 0, max(dw, 0), max(dh, 0)))
	}
	return resampleSpans(src, spans(b.Dx(), dw), spans(b.Dy(), dh), bg)
}

// resampleSpans is resample onto the samples xs and ys describe (from spans
// or cellSpans, for a non-empty src).
func resampleSpans(src image.Image, xs, ys [][]contrib, bg color.RGBA) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dw, dh := len(xs), len(ys)
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	byRow := make([][]contrib, sh) // source row → (dest row, weight)
	for d, cs := range ys {
		for _, c := range cs {
			byRow[c.idx] = append(byRow[c.idx], contrib{idx: d, w: c.w})
		}
	}
	acc := make([]float32, dw*dh*3)
	rowBytes := make([]uint8, sw*3)
	rowLin := make([]float32, sw*3)
	hrow := make([]float32, dw*3)
	bgc := [3]uint32{uint32(bg.R), uint32(bg.G), uint32(bg.B)}
	for sy := 0; sy < sh; sy++ {
		targets := byRow[sy]
		if len(targets) == 0 {
			continue
		}
		loadRow(src, b, b.Min.Y+sy, rowBytes, bgc)
		for i, v := range rowBytes {
			rowLin[i] = srgbToLinear[v]
		}
		for dx, cs := range xs {
			var r, g, bl float32
			for _, c := range cs {
				i := c.idx * 3
				r += c.w * rowLin[i]
				g += c.w * rowLin[i+1]
				bl += c.w * rowLin[i+2]
			}
			hrow[dx*3], hrow[dx*3+1], hrow[dx*3+2] = r, g, bl
		}
		for _, t := range targets {
			row := acc[t.idx*dw*3:]
			row = row[:len(hrow)] // lets the compiler drop bounds checks
			w := t.w
			for i, v := range hrow {
				row[i] += w * v
			}
		}
	}
	for i := 0; i < dw*dh; i++ {
		o := out.Pix[i*4 : i*4+4 : i*4+4]
		o[0] = toSRGB(acc[i*3])
		o[1] = toSRGB(acc[i*3+1])
		o[2] = toSRGB(acc[i*3+2])
		o[3] = 0xff
	}
	return out
}

// loadRow writes row y of src as opaque 8-bit sRGB triples into dst,
// compositing any transparency over bg. Common decoder outputs (JPEG YCbCr,
// PNG RGBA/NRGBA/Gray) take allocation-free fast paths.
func loadRow(src image.Image, b image.Rectangle, y int, dst []uint8, bg [3]uint32) {
	w := b.Dx()
	switch s := src.(type) {
	case *image.YCbCr:
		for i := 0; i < w; i++ {
			x := b.Min.X + i
			yi := s.YOffset(x, y)
			ci := s.COffset(x, y)
			r, g, bl := color.YCbCrToRGB(s.Y[yi], s.Cb[ci], s.Cr[ci])
			dst[i*3], dst[i*3+1], dst[i*3+2] = r, g, bl
		}
	case *image.RGBA: // premultiplied alpha
		p := s.Pix[s.PixOffset(b.Min.X, y):]
		for i := 0; i < w; i++ {
			a := 255 - uint32(p[i*4+3])
			dst[i*3] = uint8(uint32(p[i*4]) + a*bg[0]/255)
			dst[i*3+1] = uint8(uint32(p[i*4+1]) + a*bg[1]/255)
			dst[i*3+2] = uint8(uint32(p[i*4+2]) + a*bg[2]/255)
		}
	case *image.NRGBA: // straight alpha
		p := s.Pix[s.PixOffset(b.Min.X, y):]
		for i := 0; i < w; i++ {
			a := uint32(p[i*4+3])
			dst[i*3] = uint8((uint32(p[i*4])*a + bg[0]*(255-a)) / 255)
			dst[i*3+1] = uint8((uint32(p[i*4+1])*a + bg[1]*(255-a)) / 255)
			dst[i*3+2] = uint8((uint32(p[i*4+2])*a + bg[2]*(255-a)) / 255)
		}
	case *image.Gray:
		p := s.Pix[s.PixOffset(b.Min.X, y):]
		for i := 0; i < w; i++ {
			dst[i*3], dst[i*3+1], dst[i*3+2] = p[i], p[i], p[i]
		}
	default:
		for i := 0; i < w; i++ {
			r, g, bl, a := src.At(b.Min.X+i, y).RGBA() // 16-bit, premultiplied
			t := 0xffff - a
			dst[i*3] = uint8((r + t*bg[0]/255) >> 8)
			dst[i*3+1] = uint8((g + t*bg[1]/255) >> 8)
			dst[i*3+2] = uint8((bl + t*bg[2]/255) >> 8)
		}
	}
}
