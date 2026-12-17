package termimg

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func solidRGBA(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func TestFitCellsKeepsPosterAspect(t *testing.T) {
	// MAL posters are 225×318; with square half-block pixels (cell 1:2) a
	// 10-row cover is round(10·2·225/318) = 14 cells wide.
	if cols, rows := FitCells(225, 318, 40, 10, 0.5); cols != 14 || rows != 10 {
		t.Fatalf("height-bound fit = %dx%d, want 14x10", cols, rows)
	}
	// Width-bound: 10 columns allow round(10/1.415) = 7 rows.
	if cols, rows := FitCells(225, 318, 10, 30, 0.5); cols != 10 || rows != 7 {
		t.Fatalf("width-bound fit = %dx%d, want 10x7", cols, rows)
	}
	// Wider cells (Termux fonts are often ~0.6) need fewer columns.
	if cols, _ := FitCells(225, 318, 40, 10, 0.6); cols != 12 {
		t.Fatalf("aspect 0.6 fit cols = %d, want 12", cols)
	}
	if cols, rows := FitCells(0, 10, 10, 10, 0.5); cols != 0 || rows != 0 {
		t.Fatalf("invalid image must not fit, got %dx%d", cols, rows)
	}
	// Never exceeds the box and never returns 0 for a valid image.
	for _, box := range [][2]int{{1, 1}, {3, 40}, {200, 2}, {37, 23}} {
		cols, rows := FitCells(1000, 90, box[0], box[1], 0.5)
		if cols < 1 || rows < 1 || cols > box[0] || rows > box[1] {
			t.Fatalf("FitCells within %v = %dx%d", box, cols, rows)
		}
	}
}

func TestRenderHalfBlocksTrueColorAnd256(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 1, 2))
	img.SetRGBA(0, 0, color.RGBA{255, 0, 0, 255})
	img.SetRGBA(0, 1, color.RGBA{0, 0, 255, 255})

	got := Render(img, 1, 1, ModeTrueColor, HalfBlocks, Fill{})
	want := "\x1b[38;2;255;0;0;48;2;0;0;255m▀\x1b[0m"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("truecolor render = %q, want %q", got, want)
	}
	got = Render(img, 1, 1, Mode256, HalfBlocks, Fill{})
	want = "\x1b[38;5;196;48;5;21m▀\x1b[0m"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("256-color render = %q, want %q", got, want)
	}
	for _, sym := range []Symbols{HalfBlocks, Blocks} {
		if Render(img, 1, 1, ModeOff, sym, Fill{}) != nil {
			t.Fatal("ModeOff must draw nothing")
		}
		if Render(nil, 4, 4, ModeTrueColor, sym, Fill{}) != nil || Render(img, 0, 3, ModeTrueColor, sym, Fill{}) != nil {
			t.Fatal("empty input must draw nothing")
		}
	}
}

// quadImage builds a cols×1-cell image from 2×2 pixel blocks given as
// [TL, TR, BL, BR] per cell.
func quadImage(cells ...[4]color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 2*len(cells), 2))
	for i, c := range cells {
		img.SetRGBA(2*i, 0, c[0])
		img.SetRGBA(2*i+1, 0, c[1])
		img.SetRGBA(2*i, 1, c[2])
		img.SetRGBA(2*i+1, 1, c[3])
	}
	return img
}

func TestRenderBlocksPicksQuadrantsAndReusesColors(t *testing.T) {
	red, blue, green := color.RGBA{255, 0, 0, 255}, color.RGBA{0, 0, 255, 255}, color.RGBA{0, 255, 0, 255}
	cases := []struct {
		name  string
		cells [][4]color.RGBA
		want  string
	}{
		{"left|right, then the same split reversed: complement glyph, no new colors",
			[][4]color.RGBA{{red, blue, red, blue}, {blue, red, blue, red}},
			"\x1b[38;2;255;0;0;48;2;0;0;255m▌▐\x1b[0m"},
		{"top|bottom stays the half block",
			[][4]color.RGBA{{red, red, blue, blue}},
			"\x1b[38;2;255;0;0;48;2;0;0;255m▀\x1b[0m"},
		{"diagonal",
			[][4]color.RGBA{{red, blue, blue, red}},
			"\x1b[38;2;255;0;0;48;2;0;0;255m▚\x1b[0m"},
		{"single quadrant (the same as ▛ in swapped colors)",
			[][4]color.RGBA{{blue, blue, blue, red}},
			"\x1b[38;2;255;0;0;48;2;0;0;255m▗\x1b[0m"},
		{"flat cell: a space, only the background color",
			[][4]color.RGBA{{green, green, green, green}},
			"\x1b[48;2;0;255;0m \x1b[0m"},
	}
	for _, tc := range cases {
		got := Render(quadImage(tc.cells...), len(tc.cells), 1, ModeTrueColor, Blocks, Fill{})
		if len(got) != 1 || got[0] != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	got := Render(quadImage([4]color.RGBA{red, blue, red, blue}), 1, 1, Mode256, Blocks, Fill{})
	if want := "\x1b[38;5;196;48;5;21m▌\x1b[0m"; len(got) != 1 || got[0] != want {
		t.Fatalf("256-color quadrant = %q, want %q", got, want)
	}
}

// eighthsImage builds a len(ks)×1-cell image of 8×8 pixel cells: in cell i
// the bottom ks[i] rows (or, with cols, the left ks[i] columns) are red and
// the rest blue.
func eighthsImage(cols bool, ks ...int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 8*len(ks), 8))
	for i, k := range ks {
		for y := 0; y < 8; y++ {
			for x := 0; x < 8; x++ {
				c := color.RGBA{0, 0, 255, 255}
				if (!cols && y >= 8-k) || (cols && x < k) {
					c = color.RGBA{255, 0, 0, 255}
				}
				img.SetRGBA(8*i+x, y, c)
			}
		}
	}
	return img
}

func TestRenderBlocksPlacesEdgesToTheEighth(t *testing.T) {
	const redOnBlue = "\x1b[38;2;255;0;0;48;2;0;0;255m"
	// One color pair for the whole row: the half split reuses it as ▄.
	got := Render(eighthsImage(false, 1, 2, 3, 4, 5, 6, 7), 7, 1, ModeTrueColor, Blocks, Fill{})
	if want := redOnBlue + "▁▂▃▄▅▆▇\x1b[0m"; len(got) != 1 || got[0] != want {
		t.Fatalf("lower eighths = %q, want %q", got, want)
	}
	got = Render(eighthsImage(true, 1, 2, 3, 4, 5, 6, 7), 7, 1, ModeTrueColor, Blocks, Fill{})
	if want := redOnBlue + "▏▎▍▌▋▊▉\x1b[0m"; len(got) != 1 || got[0] != want {
		t.Fatalf("left eighths = %q, want %q", got, want)
	}
	// An edge at 3/8 of a cell in a larger source: the box filter keeps it.
	img := image.NewRGBA(image.Rect(0, 0, 40, 96))
	for y := 0; y < 96; y++ {
		for x := 0; x < 40; x++ {
			c := color.RGBA{0, 0, 255, 255}
			if x < 15 {
				c = color.RGBA{255, 0, 0, 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	got = Render(img, 1, 1, ModeTrueColor, Blocks, Fill{})
	if want := redOnBlue + "▍\x1b[0m"; len(got) != 1 || got[0] != want {
		t.Fatalf("3/8 edge = %q, want %q", got, want)
	}
	// Half blocks can only put it at 0 or 1/2 of the cell height.
	got = Render(eighthsImage(false, 2), 1, 1, ModeTrueColor, HalfBlocks, Fill{})
	if len(got) != 1 || !strings.HasSuffix(got[0], "▀\x1b[0m") {
		t.Fatalf("half-block render = %q", got)
	}
}

// renderError sums, over every cell of img drawn as cols×rows, the error of
// the best fit among shapes: how far the drawing is from the 8×8 samples.
func renderError(img *image.RGBA, cols, rows int, shapes []blockShape) float64 {
	px := resample(img, cols*8, rows*8, color.RGBA{})
	var sum float64
	for r := 0; r < rows; r++ {
		for c := 0; c < cols; c++ {
			_, _, _, e := bestShape(px, c*8, r*8, shapes, newCellLayout(Fill{}))
			sum += float64(e)
		}
	}
	return sum
}

func TestBlocksDrawPostersMoreFaithfully(t *testing.T) {
	img := posterLike()
	for _, size := range [][2]int{{10, 7}, {19, 10}, {17, 12}} {
		half := renderError(img, size[0], size[1], blockShapes[:1])  // ▀ only
		quads := renderError(img, size[0], size[1], blockShapes[:7]) // ▀▌ + quadrants
		blocks := renderError(img, size[0], size[1], blockShapes[:]) // + eighths
		t.Logf("%dx%d cells: error half %.0f, quadrants %.0f (%.0f%%), blocks %.0f (%.0f%%)",
			size[0], size[1], half, quads, 100*quads/half, blocks, 100*blocks/half)
		if !(blocks < quads && quads < half) {
			t.Fatalf("%v: every richer glyph set must draw closer to the image: half %.0f, quadrants %.0f, blocks %.0f",
				size, half, quads, blocks)
		}
	}
}

func TestRenderBlocksExactCells(t *testing.T) {
	img := posterLike()
	for _, mode := range []Mode{ModeTrueColor, Mode256} {
		lines := Render(img, 17, 12, mode, Blocks, Fill{})
		if len(lines) != 12 {
			t.Fatalf("rows = %d, want 12", len(lines))
		}
		for i, l := range lines {
			if w := ansi.StringWidth(l); w != 17 {
				t.Fatalf("line %d width = %d, want 17 (%q)", i, w, l)
			}
			if !strings.HasSuffix(l, "\x1b[0m") {
				t.Fatalf("line %d must end with an SGR reset: %q", i, l)
			}
			for _, r := range ansi.Strip(l) {
				if r != ' ' && !strings.ContainsRune("▀▄▌▐▖▗▘▝▚▞▙▛▜▟▁▂▃▅▆▇▏▎▍▋▊▉", r) {
					t.Fatalf("line %d has a non-block glyph %q", i, r)
				}
			}
		}
	}
}

func TestRenderExactCellsAndRunLengthColors(t *testing.T) {
	img := solidRGBA(40, 60, color.RGBA{10, 200, 30, 255})
	lines := Render(img, 12, 7, ModeTrueColor, HalfBlocks, Fill{})
	if len(lines) != 7 {
		t.Fatalf("rows = %d, want 7", len(lines))
	}
	for i, l := range lines {
		if w := ansi.StringWidth(l); w != 12 {
			t.Fatalf("line %d width = %d, want 12 (%q)", i, w, l)
		}
		if !strings.HasSuffix(l, "\x1b[0m") {
			t.Fatalf("line %d must end with an SGR reset: %q", i, l)
		}
		// A flat color emits its SGR once per line, not once per cell.
		if n := strings.Count(l, "\x1b["); n != 2 {
			t.Fatalf("line %d has %d SGR sequences, want 2 (color + reset): %q", i, n, l)
		}
		if strings.TrimSpace(ansi.Strip(l)) != strings.Repeat("▀", 12) {
			t.Fatalf("line %d glyphs = %q", i, ansi.Strip(l))
		}
	}
}

func TestTo256PicksCubeOrGrayRamp(t *testing.T) {
	cases := []struct {
		r, g, b uint8
		want    uint8
	}{
		{0, 0, 0, 16},
		{255, 255, 255, 231},
		{255, 0, 0, 196},
		{0, 0, 255, 21},
		{128, 128, 128, 244}, // exact gray-ramp level beats cube 102 (135,135,135)
		{8, 8, 8, 232},
		{95, 135, 175, 67},
	}
	for _, c := range cases {
		if got := To256(c.r, c.g, c.b); got != c.want {
			t.Errorf("To256(%d,%d,%d) = %d, want %d", c.r, c.g, c.b, got, c.want)
		}
	}
}

func TestResampleAveragesInLinearLight(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 2, 1))
	img.SetRGBA(0, 0, color.RGBA{0, 0, 0, 255})
	img.SetRGBA(1, 0, color.RGBA{255, 255, 255, 255})
	out := resample(img, 1, 1, color.RGBA{})
	// 50% linear light is sRGB ≈188; a naive sRGB average would give 128
	// and visibly darken downscaled detail.
	if v := out.Pix[0]; v < 186 || v > 190 {
		t.Fatalf("black/white average = %d, want ≈188", v)
	}
	// Non-integer ratio: 3 → 2 keeps total weight 1 (flat stays flat).
	flat := solidRGBA(3, 3, color.RGBA{90, 90, 90, 255})
	out = resample(flat, 2, 2, color.RGBA{})
	for i := 0; i < len(out.Pix); i += 4 {
		if out.Pix[i] != 90 || out.Pix[i+3] != 255 {
			t.Fatalf("flat 3→2 resample changed value: %v", out.Pix[i:i+4])
		}
	}
	// Upscaling works too (tiny covers on huge terminals).
	out = resample(flat, 7, 5, color.RGBA{})
	if out.Bounds().Dx() != 7 || out.Bounds().Dy() != 5 || out.Pix[0] != 90 {
		t.Fatalf("upscale = %v first=%v", out.Bounds(), out.Pix[:4])
	}
}

func encodePNG(t testing.TB, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func encodeJPEG(t testing.TB, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPrepareShrinksAndCompositesTransparency(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 400, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 400; x++ {
			if x < 200 {
				src.SetNRGBA(x, y, color.NRGBA{255, 0, 0, 255})
			} // right half stays fully transparent
		}
	}
	bg := color.RGBA{14, 16, 24, 255}
	out, err := Prepare(encodePNG(t, src), 100, bg)
	if err != nil {
		t.Fatal(err)
	}
	if b := out.Bounds(); b.Dx() != 100 || b.Dy() != 50 {
		t.Fatalf("Prepare size = %v, want 100x50", b)
	}
	left := out.RGBAAt(10, 25)
	right := out.RGBAAt(90, 25)
	if left.R < 250 || left.G > 5 || left.A != 255 {
		t.Fatalf("opaque red half = %v", left)
	}
	if right != bg {
		t.Fatalf("transparent half must show the panel background %v, got %v", bg, right)
	}
	// Small images are kept as-is.
	small, err := Prepare(encodePNG(t, solidRGBA(30, 40, color.RGBA{1, 2, 3, 255})), 256, bg)
	if err != nil || small.Bounds().Dx() != 30 || small.Bounds().Dy() != 40 {
		t.Fatalf("small image resized: %v err=%v", small.Bounds(), err)
	}
}

func TestPrepareDecodesJPEGAndRejectsGarbage(t *testing.T) {
	poster := solidRGBA(225, 318, color.RGBA{40, 120, 220, 255})
	out, err := Prepare(encodeJPEG(t, poster), 256, color.RGBA{})
	if err != nil {
		t.Fatal(err)
	}
	if b := out.Bounds(); b.Dx() != 181 || b.Dy() != 256 {
		t.Fatalf("JPEG prepare = %v, want 181x256", b)
	}
	c := out.RGBAAt(90, 128)
	if absDiff(c.R, 40) > 6 || absDiff(c.G, 120) > 6 || absDiff(c.B, 220) > 6 {
		t.Fatalf("JPEG colors drifted: %v", c)
	}
	for _, bad := range [][]byte{nil, []byte("tenki-cover-data"), []byte("<html>404</html>")} {
		if _, err := Prepare(bad, 256, color.RGBA{}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("Prepare(%q) err = %v, want ErrUnsupported", bad, err)
		}
	}
}

func absDiff(a, b uint8) uint8 {
	if a > b {
		return a - b
	}
	return b - a
}

func TestClampAspect(t *testing.T) {
	if a, ok := clampAspect(0.6); !ok || a != 0.6 {
		t.Fatalf("clampAspect(0.6) = %v %v", a, ok)
	}
	for _, bad := range []float64{0, 0.1, 3, -1} {
		if a, ok := clampAspect(bad); ok || a != DefaultCellAspect {
			t.Fatalf("clampAspect(%v) = %v %v, want default", bad, a, ok)
		}
	}
}

// Benchmarks: decoding + preparing a MAL-sized poster happens once per cover
// (off the UI goroutine); rendering happens once per cover size (cached).

func BenchmarkPreparePosterJPEG(b *testing.B) {
	data := encodeJPEG(b, solidRGBA(225, 318, color.RGBA{200, 80, 40, 255}))
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	for i := 0; i < b.N; i++ {
		if _, err := Prepare(data, 256, color.RGBA{}); err != nil {
			b.Fatal(err)
		}
	}
}

// posterLike is a detailed test image (gradients plus a fine checker), so
// renders pay the full cost of color changes and quadrant splits.
func posterLike() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 181, 256))
	for y := 0; y < 256; y++ {
		for x := 0; x < 181; x++ {
			c := color.RGBA{uint8(x * 255 / 181), uint8(y), uint8((x ^ y) * 7), 255}
			if (x/3+y/3)%2 == 0 {
				c.R, c.G = c.G, c.R
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func benchmarkRender(b *testing.B, cols, rows int, sym Symbols, fill ...Fill) {
	img := posterLike()
	f := Fill{}
	if len(fill) > 0 {
		f = fill[0]
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		Render(img, cols, rows, ModeTrueColor, sym, f)
	}
}

// termuxMeslo is the strips of MesloLGL in Termux's 61 px rows.
var termuxMeslo = Fill{Top: 12.99 / 61, Bottom: 8.25 / 61}

// Sizes: narrow-screen card, details panel, full-screen viewer.
func BenchmarkRenderCardHalf(b *testing.B)        { benchmarkRender(b, 19, 10, HalfBlocks) }
func BenchmarkRenderCardBlocks(b *testing.B)      { benchmarkRender(b, 19, 10, Blocks) }
func BenchmarkRenderInspectorHalf(b *testing.B)   { benchmarkRender(b, 17, 12, HalfBlocks) }
func BenchmarkRenderInspectorBlocks(b *testing.B) { benchmarkRender(b, 17, 12, Blocks) }
func BenchmarkRenderViewerHalf(b *testing.B)      { benchmarkRender(b, 42, 30, HalfBlocks) }
func BenchmarkRenderViewerBlocks(b *testing.B)    { benchmarkRender(b, 42, 30, Blocks) }

// Blocks fitted around the strips of a Termux font shorter than the row.
func BenchmarkRenderCardBlocksFill(b *testing.B)   { benchmarkRender(b, 19, 10, Blocks, termuxMeslo) }
func BenchmarkRenderViewerBlocksFill(b *testing.B) { benchmarkRender(b, 42, 30, Blocks, termuxMeslo) }
