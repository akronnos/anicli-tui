package termimg

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"math"
	"strconv"
	"strings"
	"testing"
)

// photoLike is a smooth, photo-like test image: two gradients, a soft disc
// and one hard diagonal edge.
func photoLike(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			fx, fy := float64(x)/float64(w), float64(y)/float64(h)
			r := 40 + 180*fx
			g := 30 + 150*fy
			b := 90 + 120*(1-fx)*fy
			if d := math.Hypot(fx-0.5, fy-0.4); d < 0.25 {
				k := 1 - d/0.25
				r, g, b = r+(250-r)*k, g+(220-g)*k, b+(120-b)*k
			}
			if fx+fy > 1.4 {
				r, g, b = 20, 20, 30
			}
			img.SetRGBA(x, y, color.RGBA{uint8(r), uint8(g), uint8(b), 255})
		}
	}
	return img
}

// sixelImage is a decoded sixel image: colors in the 0–100 register scale.
type sixelImage struct {
	w, h   int // raster attributes
	maxY   int // painted height (whole bands)
	pix    map[[2]int][3]int
	colors int // registers defined
}

// decodeSixel parses one DCS sixel sequence as a terminal would.
func decodeSixel(t *testing.T, data []byte) sixelImage {
	t.Helper()
	s := string(data)
	if !strings.HasPrefix(s, "\x1bP") || !strings.HasSuffix(s, "\x1b\\") {
		t.Fatalf("not a DCS sequence: %q…", s[:min(20, len(s))])
	}
	q := strings.IndexByte(s, 'q')
	if params := s[2:q]; params != "0;1;0" {
		t.Fatalf("DCS params = %q, want 0;1;0 (keep unpainted pixels)", params)
	}
	body := s[q+1 : len(s)-2]
	img := sixelImage{pix: map[[2]int][3]int{}}
	regs := map[int][3]int{}
	cur := -1
	x, y := 0, 0
	num := func(i int) (int, int) {
		j := i
		for j < len(body) && body[j] >= '0' && body[j] <= '9' {
			j++
		}
		n, err := strconv.Atoi(body[i:j])
		if err != nil {
			t.Fatalf("bad number at %d in %q", i, body[i:min(len(body), i+10)])
		}
		return n, j
	}
	for i := 0; i < len(body); {
		switch c := body[i]; {
		case c == '"':
			var v [4]int
			i++
			for k := 0; k < 4; k++ {
				v[k], i = num(i)
				if k < 3 {
					if body[i] != ';' {
						t.Fatalf("raster attributes need 4 values")
					}
					i++
				}
			}
			if v[0] != 1 || v[1] != 1 {
				t.Fatalf("pixel aspect %d:%d, want 1:1", v[0], v[1])
			}
			img.w, img.h = v[2], v[3]
		case c == '#':
			var n int
			n, i = num(i + 1)
			if n > 255 {
				t.Fatalf("register %d beyond 255 (Termux rejects it)", n)
			}
			if i < len(body) && body[i] == ';' {
				var v [4]int
				for k := 0; k < 4; k++ {
					v[k], i = num(i + 1)
				}
				if v[0] != 2 {
					t.Fatalf("color space %d, want 2 (RGB)", v[0])
				}
				regs[n] = [3]int{v[1], v[2], v[3]}
				img.colors++
			} else {
				if _, ok := regs[n]; !ok {
					t.Fatalf("register %d selected before being defined", n)
				}
				cur = n
			}
		case c == '!':
			var n int
			n, i = num(i + 1)
			ch := body[i]
			i++
			for ; n > 0; n-- {
				img.paint(regs[cur], x, y, ch)
				x++
			}
		case c == '$':
			x = 0
			i++
		case c == '-':
			x, y = 0, y+sixelBand
			i++
		case c >= '?' && c <= '~':
			img.paint(regs[cur], x, y, c)
			x++
			i++
		default:
			t.Fatalf("unexpected byte %q in sixel data", c)
		}
	}
	return img
}

func (s *sixelImage) paint(c [3]int, x, y int, ch byte) {
	bits := ch - '?'
	if bits != 0 {
		s.maxY = max(s.maxY, y+sixelBand)
	}
	for k := 0; k < sixelBand; k++ {
		if bits&(1<<k) != 0 {
			s.pix[[2]int{x, y + k}] = c
		}
	}
}

func TestSixelEncodesExactPalettePixels(t *testing.T) {
	pal := []color.RGBA{{255, 0, 0, 255}, {0, 255, 0, 255}, {0, 0, 255, 255}, {255, 255, 255, 255}}
	w, h := 23, 12
	idx := make([]uint8, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			switch {
			case x < 9: // long runs: repeat introducer
				idx[y*w+x] = 0
			case (x+y)%2 == 0: // checker: every color in every band
				idx[y*w+x] = 1
			default:
				idx[y*w+x] = 3
			}
		}
	}
	data := appendSixel(nil, idx, w, 0, h, pal)
	img := decodeSixel(t, data)
	if img.w != w || img.h != h || img.maxY != h {
		t.Fatalf("size %dx%d painted %d, want %dx%d", img.w, img.h, img.maxY, w, h)
	}
	if img.colors != 3 { // blue is unused
		t.Fatalf("defined %d registers, want only the 3 used", img.colors)
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			p := pal[idx[y*w+x]]
			want := [3]int{pct(p.R), pct(p.G), pct(p.B)}
			if got, ok := img.pix[[2]int{x, y}]; !ok || got != want {
				t.Fatalf("pixel %d,%d = %v (%v), want %v", x, y, got, ok, want)
			}
		}
	}
	if !bytes.Contains(data, []byte("!9")) {
		t.Fatalf("expected run-length encoding of the 9-pixel run: %q", data)
	}
	if bytes.HasSuffix(data, []byte("-\x1b\\")) {
		t.Fatalf("a trailing '-' grows the image by a band in some terminals")
	}
}

func TestQuantizeFindsFewColorsExactly(t *testing.T) {
	cols := []color.RGBA{
		{0, 0, 0, 255}, {255, 255, 255, 255}, {200, 30, 40, 255}, {20, 160, 60, 255},
		{30, 60, 200, 255}, {240, 200, 30, 255}, {120, 120, 120, 255}, {90, 20, 140, 255},
	}
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.SetRGBA(x, y, cols[(x/8+y/8*3)%len(cols)])
		}
	}
	pal := quantizePalette(img, 256)
	if len(pal) != len(cols) {
		t.Fatalf("palette has %d colors, want %d: %v", len(pal), len(cols), pal)
	}
	idx := ditherToPalette(img, pal)
	for i, v := range idx {
		x, y := i%64, i/64
		if pal[v] != img.RGBAAt(x, y) {
			t.Fatalf("pixel %d,%d mapped to %v, want exact %v", x, y, pal[v], img.RGBAAt(x, y))
		}
	}
}

func TestDitherKeepsLocalAveragesWithFewColors(t *testing.T) {
	// A gray ramp through 4 grays: plain nearest-color mapping is off by ~21
	// levels on average; error diffusion keeps every 4×4 average close.
	img := image.NewRGBA(image.Rect(0, 0, 128, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 128; x++ {
			v := uint8(x * 2)
			img.SetRGBA(x, y, color.RGBA{v, v, v, 255})
		}
	}
	pal := []color.RGBA{{0, 0, 0, 255}, {85, 85, 85, 255}, {170, 170, 170, 255}, {255, 255, 255, 255}}
	idx := ditherToPalette(img, pal)
	got := func(x, y int) [3]float64 {
		p := pal[idx[y*128+x]]
		return [3]float64{float64(p.R), float64(p.G), float64(p.B)}
	}
	if e := blockError(got, rgbAt(img), 128, 32, 4); e > 6 {
		t.Fatalf("4×4 averages stray %.1f levels: no error diffusion?", e)
	}
}

// blockError is the mean per-channel difference between a and b averaged
// over n×n blocks: dithering trades per-pixel error for correct averages.
func blockError(a, b func(x, y int) [3]float64, w, h, n int) float64 {
	var sum float64
	var cnt int
	for by := 0; by+n <= h; by += n {
		for bx := 0; bx+n <= w; bx += n {
			var sa, sb [3]float64
			for y := by; y < by+n; y++ {
				for x := bx; x < bx+n; x++ {
					pa, pb := a(x, y), b(x, y)
					for k := 0; k < 3; k++ {
						sa[k] += pa[k]
						sb[k] += pb[k]
					}
				}
			}
			for k := 0; k < 3; k++ {
				sum += math.Abs(sa[k]-sb[k]) / float64(n*n)
				cnt++
			}
		}
	}
	return sum / float64(cnt)
}

func rgbAt(img *image.RGBA) func(x, y int) [3]float64 {
	return func(x, y int) [3]float64 {
		c := img.RGBAAt(img.Bounds().Min.X+x, img.Bounds().Min.Y+y)
		return [3]float64{float64(c.R), float64(c.G), float64(c.B)}
	}
}

func TestEncodeGraphicSixelStripsCoverTheBox(t *testing.T) {
	src := photoLike(200, 300)
	for _, tc := range []struct{ cols, rows, cw, ch int }{
		{10, 8, 25, 52}, // Termux today: 52 px rows → strips of 3 rows (156 px)
		{12, 7, 22, 47}, // odd row height → strips of 6 rows, last one cut
		{9, 6, 10, 18},  // 18 px rows: every row is whole bands
	} {
		g, err := EncodeGraphic(src, tc.cols, tc.rows, tc.cw, tc.ch, ProtoSixel, 0)
		if err != nil {
			t.Fatal(err)
		}
		boxW, boxH := tc.cols*tc.cw, tc.rows*tc.ch
		want := scaleImage(cropToAspect(src, boxW, boxH), boxW, boxH)
		row := 0
		decoded := map[[2]int][3]int{}
		for _, s := range g.Strips {
			if s.Row != row {
				t.Fatalf("%v: strip at row %d, want %d (gap/overlap)", tc, s.Row, row)
			}
			img := decodeSixel(t, s.Data)
			if img.w != boxW || img.h%sixelBand != 0 || img.h > s.Rows*tc.ch || img.maxY != img.h {
				t.Fatalf("%v: strip %dx%d painted %d, want %d wide, whole bands within %d px",
					tc, img.w, img.h, img.maxY, boxW, s.Rows*tc.ch)
			}
			if s.Row+s.Rows < tc.rows && img.h != s.Rows*tc.ch {
				t.Fatalf("%v: inner strip of %d px must fill its %d rows", tc, img.h, s.Rows)
			}
			for k, v := range img.pix {
				decoded[[2]int{k[0], k[1] + s.Row*tc.ch}] = v
			}
			row += s.Rows
		}
		if row != tc.rows {
			t.Fatalf("%v: strips cover %d rows, want %d", tc, row, tc.rows)
		}
		h := boxH / sixelBand * sixelBand // only the last band may be unpainted
		got := func(x, y int) [3]float64 {
			c := decoded[[2]int{x, y}]
			return [3]float64{float64(c[0]) * 2.55, float64(c[1]) * 2.55, float64(c[2]) * 2.55}
		}
		if e := blockError(got, rgbAt(want), boxW, h-h%4, 4); e > 3 {
			t.Fatalf("%v: dithered sixel strays %.2f levels from the image (4×4 averages)", tc, e)
		}
	}
}

// parseITerm2 splits an OSC 1337 File= sequence into its arguments and file.
func parseITerm2(t *testing.T, data []byte) (map[string]string, []byte) {
	t.Helper()
	s := string(data)
	const pre = "\x1b]1337;File="
	if !strings.HasPrefix(s, pre) || !strings.HasSuffix(s, "\a") {
		t.Fatalf("not an OSC 1337 File sequence: %q…", s[:min(30, len(s))])
	}
	argStr, payload, ok := strings.Cut(s[len(pre):len(s)-1], ":")
	if !ok {
		t.Fatal("no ':' before the payload")
	}
	args := map[string]string{}
	for _, kv := range strings.Split(argStr, ";") {
		k, v, _ := strings.Cut(kv, "=")
		args[k] = v
	}
	file, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		t.Fatal(err)
	}
	if args["size"] != strconv.Itoa(len(file)) {
		t.Fatalf("size=%s, payload is %d bytes", args["size"], len(file))
	}
	return args, file
}

func TestEncodeGraphicITerm2RowStrips(t *testing.T) {
	src := photoLike(424, 600)
	const cols, rows, cw, ch = 14, 10, 25, 52
	g, err := EncodeGraphic(src, cols, rows, cw, ch, ProtoITerm2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Strips) != rows {
		t.Fatalf("%d strips, want one per row (%d)", len(g.Strips), rows)
	}
	boxW, boxH := cols*cw, rows*ch
	want := scaleImage(cropToAspect(src, boxW, boxH), boxW, boxH)
	for r, s := range g.Strips {
		if s.Row != r || s.Rows != 1 {
			t.Fatalf("strip %d covers rows %d+%d", r, s.Row, s.Rows)
		}
		args, file := parseITerm2(t, s.Data)
		if args["inline"] != "1" || args["width"] != strconv.Itoa(cols) || args["height"] != "1" ||
			args["preserveAspectRatio"] != "0" {
			t.Fatalf("strip %d args %v", r, args)
		}
		img, err := jpeg.Decode(bytes.NewReader(file))
		if err != nil {
			t.Fatal(err)
		}
		if b := img.Bounds(); b.Dx() != boxW || b.Dy() != ch {
			t.Fatalf("strip %d is %v, want exact %dx%d pixels (no terminal scaling)", r, b, boxW, ch)
		}
		got := func(x, y int) [3]float64 {
			c := color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)
			return [3]float64{float64(c.R), float64(c.G), float64(c.B)}
		}
		slice := want.SubImage(image.Rect(0, r*ch, boxW, (r+1)*ch)).(*image.RGBA)
		if e := blockError(got, rgbAt(slice), boxW, ch-ch%4, 4); e > 2.5 {
			t.Fatalf("strip %d strays %.2f levels from the image", r, e)
		}
	}
	if n := g.Size(); n > 120<<10 {
		t.Fatalf("a phone-sized cover takes %d KB; JPEG strips should stay small", n>>10)
	}
}

// kittyCommands splits a run of kitty APC commands into (keys, payload).
func kittyCommands(t *testing.T, data []byte) [][2]string {
	t.Helper()
	var out [][2]string
	for _, part := range strings.SplitAfter(string(data), "\x1b\\") {
		if part == "" {
			continue
		}
		if !strings.HasPrefix(part, "\x1b_G") {
			t.Fatalf("not a kitty command: %q", part)
		}
		body := strings.TrimSuffix(part[3:], "\x1b\\")
		keys, payload, _ := strings.Cut(body, ";")
		out = append(out, [2]string{keys, payload})
	}
	return out
}

func TestEncodeGraphicKittyUploadsOnceAndPlaces(t *testing.T) {
	src := photoLike(300, 420) // larger than the box: shrunk to it
	const cols, rows, cw, ch = 12, 9, 10, 20
	g, err := EncodeGraphic(src, cols, rows, cw, ch, ProtoKitty, 77)
	if err != nil {
		t.Fatal(err)
	}
	cmds := kittyCommands(t, g.Transmit)
	if len(cmds) < 2 {
		t.Fatalf("expected a chunked upload, got %d commands", len(cmds))
	}
	var payload strings.Builder
	for i, c := range cmds {
		if len(c[1]) > kittyChunk {
			t.Fatalf("chunk %d has %d bytes, max %d", i, len(c[1]), kittyChunk)
		}
		more := "m=1"
		if i == len(cmds)-1 {
			more = "m=0"
		}
		if !hasKey(c[0], more) {
			t.Fatalf("chunk %d keys %q, want %s", i, c[0], more)
		}
		if i > 0 && c[0] != more {
			t.Fatalf("later chunks carry only m=: %q", c[0])
		}
		payload.WriteString(c[1])
	}
	first := cmds[0][0]
	for _, kv := range []string{"a=t", "f=24", "o=z", "i=77", "q=2", "s=120", "v=180"} {
		if !hasKey(first, kv) {
			t.Fatalf("first chunk %q lacks %s", first, kv)
		}
	}
	z, err := base64.StdEncoding.DecodeString(payload.String())
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zlib.NewReader(bytes.NewReader(z))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(zr)
	if len(raw) != 120*180*3 {
		t.Fatalf("raw RGB is %d bytes, want %d", len(raw), 120*180*3)
	}
	if len(g.Strips) != 1 || string(g.Strips[0].Data) != "\x1b_Ga=p,q=2,p=1,C=1,i=77,c=12,r=9\x1b\\" {
		t.Fatalf("placement %+v", g.Strips)
	}
	if got := string(KittyDelete(77, true)); got != "\x1b_Ga=d,q=2,d=I,i=77\x1b\\" {
		t.Fatalf("delete %q", got)
	}

	// A small source is sent at its own size: kitty scales it.
	g, err = EncodeGraphic(photoLike(60, 90), cols, rows, cw, ch, ProtoKitty, 5)
	if err != nil {
		t.Fatal(err)
	}
	if first := kittyCommands(t, g.Transmit)[0][0]; !hasKey(first, "s=60") || !hasKey(first, "v=90") {
		t.Fatalf("small source upload %q, want its own 60x90", first)
	}
}

func TestEncodeGraphicRejectsBadInput(t *testing.T) {
	src := photoLike(20, 30)
	for _, tc := range []struct{ cols, rows, cw, ch int }{{0, 5, 10, 20}, {5, 5, 0, 20}, {400, 300, 40, 80}} {
		if _, err := EncodeGraphic(src, tc.cols, tc.rows, tc.cw, tc.ch, ProtoSixel, 0); err == nil {
			t.Fatalf("%v: want an error", tc)
		}
	}
	if _, err := EncodeGraphic(src, 4, 4, 10, 20, ProtoNone, 0); err == nil {
		t.Fatal("ProtoNone: want an error")
	}
	if _, err := EncodeGraphic(nil, 4, 4, 10, 20, ProtoSixel, 0); err == nil {
		t.Fatal("nil image: want an error")
	}
}

func TestCropToAspectCentersTheCut(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 100, 100))
	if b := cropToAspect(img, 50, 100).Bounds(); b != image.Rect(25, 0, 75, 100) {
		t.Fatalf("tall box: %v", b)
	}
	if b := cropToAspect(img, 100, 40).Bounds(); b != image.Rect(0, 30, 100, 70) {
		t.Fatalf("wide box: %v", b)
	}
	if b := cropToAspect(img, 7, 7).Bounds(); b != img.Bounds() {
		t.Fatalf("same shape: %v", b)
	}
}

func TestScaleImageUpscalesSmoothly(t *testing.T) {
	flat := solidRGBA(10, 10, color.RGBA{90, 140, 200, 255})
	up := scaleImage(flat, 37, 41)
	for y := 0; y < 41; y++ {
		for x := 0; x < 37; x++ {
			if c := up.RGBAAt(x, y); c != (color.RGBA{90, 140, 200, 255}) {
				t.Fatalf("flat image changed at %d,%d: %v", x, y, c)
			}
		}
	}
	// A ramp stays a ramp: no blocks (repeated values) and no overshoot.
	ramp := image.NewRGBA(image.Rect(0, 0, 8, 1))
	for x := 0; x < 8; x++ {
		ramp.SetRGBA(x, 0, color.RGBA{uint8(x * 30), 0, 0, 255})
	}
	up = scaleImage(ramp, 32, 1)
	for x := 3; x < 28; x++ { // away from the clamped edges
		if a, b := up.RGBAAt(x, 0).R, up.RGBAAt(x+1, 0).R; b <= a {
			t.Fatalf("ramp not strictly increasing at %d: %d then %d", x, a, b)
		}
	}
}

func TestParseRepliesOfRealTerminals(t *testing.T) {
	env := func(kv ...string) func(string) string {
		return func(k string) string {
			for i := 0; i+1 < len(kv); i += 2 {
				if kv[i] == k {
					return kv[i+1]
				}
			}
			return ""
		}
	}
	for _, tc := range []struct {
		name    string
		replies string
		env     func(string) string
		want    Caps
		proto   Protocol
	}{
		{
			name:    "Termux 0.118.3 (no images)",
			replies: "\x1b[6;52;25t\x1b[?64;1;2;6;9;15;18;21;22c",
			env:     env("TERMUX_VERSION", "0.118.3"),
			want:    Caps{Replied: true, CellW: 25, CellH: 52},
			proto:   ProtoNone,
		},
		{
			name: "Termux with image support (master)",
			// Termux answers ReportCellSize without the OSC "]".
			replies: "\x1b1337;ReportCellSize=52;25\a\x1b[6;52;25t\x1b[?64;1;2;4;6;9;15;18;21;22c",
			env:     env("TERMUX_VERSION", "0.119.0"),
			want:    Caps{Replied: true, Sixel: true, ITerm2: true, CellW: 25, CellH: 52},
			proto:   ProtoITerm2,
		},
		{
			name:    "kitty",
			replies: "\x1b_Gi=31;OK\x1b\\\x1b[6;34;17t\x1b[?62;c",
			env:     env("TERM", "xterm-kitty"),
			want:    Caps{Replied: true, Kitty: true, CellW: 17, CellH: 34},
			proto:   ProtoKitty,
		},
		{
			name:    "iTerm2 (points × scale)",
			replies: "\x1b]1337;ReportCellSize=17.0;8.0;2.0\x1b\\\x1b[?62;4c",
			env:     env("TERM_PROGRAM", "iTerm.app"),
			want:    Caps{Replied: true, Sixel: true, ITerm2: true, CellW: 16, CellH: 34},
			proto:   ProtoITerm2,
		},
		{
			name:    "WezTerm prefers iTerm2 images",
			replies: "\x1b_Gi=31;OK\x1b\\\x1b[?65;4;6;18;22c",
			env:     env("TERM_PROGRAM", "WezTerm"),
			want:    Caps{Replied: true, Sixel: true, Kitty: true},
			proto:   ProtoITerm2,
		},
		{
			name:    "foot (sixel only)",
			replies: "\x1b[?62;4;22c",
			env:     env("TERM", "foot"),
			want:    Caps{Replied: true, Sixel: true},
			proto:   ProtoSixel,
		},
		{
			name:    "kitty error reply is not support",
			replies: "\x1b_Gi=31;EINVAL:bad\x1b\\\x1b[?62;c",
			env:     env(),
			want:    Caps{Replied: true},
			proto:   ProtoNone,
		},
		{
			name:    "silent terminal",
			replies: "",
			env:     env(),
			want:    Caps{},
			proto:   ProtoNone,
		},
	} {
		got := ParseReplies([]byte(tc.replies))
		if got != tc.want {
			t.Fatalf("%s: caps %+v, want %+v", tc.name, got, tc.want)
		}
		if p := ChooseProtocol(got, tc.env); p != tc.proto {
			t.Fatalf("%s: protocol %v, want %v", tc.name, p, tc.proto)
		}
		if RepliesComplete([]byte(tc.replies)) != tc.want.Replied {
			t.Fatalf("%s: RepliesComplete disagrees", tc.name)
		}
	}
	// Terminal names only count when the terminal answered, outside tmux
	// and screen (they keep LC_TERMINAL but drop images).
	replied := Caps{Replied: true}
	for _, tc := range []struct {
		name  string
		caps  Caps
		env   func(string) string
		proto Protocol
	}{
		{"iTerm2 over ssh", replied, env("LC_TERMINAL", "iTerm2", "TERM", "xterm-256color"), ProtoITerm2},
		{"iTerm2 in tmux", replied, env("LC_TERMINAL", "iTerm2", "TMUX", "/tmp/tmux-1/default,1,0", "TERM", "tmux-256color"), ProtoNone},
		{"iTerm2 in screen", replied, env("LC_TERMINAL", "iTerm2", "TERM", "screen.xterm-256color"), ProtoNone},
		{"WezTerm, no answer (pipe, Windows)", Caps{}, env("TERM_PROGRAM", "WezTerm"), ProtoNone},
		{"tmux with sixel", Caps{Replied: true, Sixel: true}, env("TMUX", "x", "TERM", "tmux-256color"), ProtoSixel},
	} {
		if p := ChooseProtocol(tc.caps, tc.env); p != tc.proto {
			t.Fatalf("%s: protocol %v, want %v", tc.name, p, tc.proto)
		}
	}
	if q := GraphicsQueries(true); !strings.HasPrefix(q, KittyQuery) || !strings.HasSuffix(q, "\x1b[c") {
		t.Fatalf("queries %q: kitty first, DA1 last", q)
	}
	if strings.Contains(GraphicsQueries(false), "\x1b_G") {
		t.Fatal("kitty query sent where it must not be")
	}
	if !QueryKitty(env("TERM", "xterm-kitty")) || QueryKitty(env("TERMUX_VERSION", "0.118.3")) {
		t.Fatal("QueryKitty: Termux must not get the APC query")
	}
	if ShouldQuery(env("TERM", "linux")) || !ShouldQuery(env("TERM", "xterm-256color")) {
		t.Fatal("ShouldQuery")
	}
}

func TestParseProtocolNames(t *testing.T) {
	for in, want := range map[string]Protocol{"sixel": ProtoSixel, " iTerm2 ": ProtoITerm2, "KITTY": ProtoKitty} {
		if p, ok := ParseProtocol(in); !ok || p != want {
			t.Fatalf("ParseProtocol(%q) = %v %v", in, p, ok)
		}
	}
	if _, ok := ParseProtocol("auto"); ok {
		t.Fatal("auto is not a protocol")
	}
}

// Sizes as on the user's phone (25×52 px cells): details panel, viewer.
func benchmarkGraphic(b *testing.B, cols, rows int, proto Protocol) {
	src := photoLike(424, 600) // MAL "large" poster size
	b.ReportAllocs()
	var size int
	for i := 0; i < b.N; i++ {
		g, err := EncodeGraphic(src, cols, rows, 25, 52, proto, 1)
		if err != nil {
			b.Fatal(err)
		}
		size = g.Size()
	}
	b.ReportMetric(float64(size)/1024, "KB")
}

func BenchmarkGraphicInspectorITerm2(b *testing.B) { benchmarkGraphic(b, 17, 12, ProtoITerm2) }
func BenchmarkGraphicInspectorSixel(b *testing.B)  { benchmarkGraphic(b, 17, 12, ProtoSixel) }
func BenchmarkGraphicInspectorKitty(b *testing.B)  { benchmarkGraphic(b, 17, 12, ProtoKitty) }
func BenchmarkGraphicViewerITerm2(b *testing.B)    { benchmarkGraphic(b, 36, 32, ProtoITerm2) }
func BenchmarkGraphicViewerSixel(b *testing.B)     { benchmarkGraphic(b, 36, 32, ProtoSixel) }
