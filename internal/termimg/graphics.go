package termimg

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"strconv"
	"strings"

	"anicli-tui/internal/i18n"
)

// ---------------------------------------------------------------------------
// Photo-like covers: real pixels through a terminal graphics protocol, where
// the terminal has one (kitty, Ghostty, WezTerm, iTerm2, foot, Konsole,
// Windows Terminal, Termux builds with image support…). Text-cell rendering
// (Render) stays the fallback everywhere else.
// ---------------------------------------------------------------------------

// Protocol is a terminal graphics protocol.
type Protocol int

const (
	// ProtoNone: no graphics protocol; covers are drawn with block text.
	ProtoNone Protocol = iota
	// ProtoSixel: DEC sixel images (256-color palette, dithered).
	ProtoSixel
	// ProtoITerm2: iTerm2 inline images (OSC 1337 File=), full color JPEG.
	ProtoITerm2
	// ProtoKitty: the kitty graphics protocol, full color, sent once and
	// then placed by ID.
	ProtoKitty
)

func (p Protocol) String() string {
	switch p {
	case ProtoSixel:
		return "Sixel"
	case ProtoITerm2:
		return "iTerm2"
	case ProtoKitty:
		return "Kitty"
	}
	return "none"
}

// ParseProtocol maps a protocol name (any case: "sixel", "iterm2", "kitty")
// to its Protocol.
func ParseProtocol(s string) (Protocol, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "sixel":
		return ProtoSixel, true
	case "iterm2", "iterm":
		return ProtoITerm2, true
	case "kitty":
		return ProtoKitty, true
	}
	return ProtoNone, false
}

// Strip is a horizontal slice of a Graphic, Rows cell rows tall starting at
// cell row Row of the image. Data draws it with the cursor on its top-left
// cell. Slices let a caller repaint only the rows text overwrote.
type Strip struct {
	Row, Rows int
	Data      []byte
}

// Graphic is an image encoded for one protocol and one cell box: Cols×Rows
// cells, every cell covered.
type Graphic struct {
	Proto      Protocol
	Cols, Rows int
	Strips     []Strip
	// Kitty only: Transmit uploads the pixels as image ImageID, once; the
	// single strip then places them (a=p) without moving the cursor.
	ImageID  uint32
	Transmit []byte
}

// Size is the encoded size in bytes.
func (g *Graphic) Size() int {
	n := len(g.Transmit)
	for _, s := range g.Strips {
		n += len(s.Data)
	}
	return n
}

// ErrBadBox reports a cell box or cell size EncodeGraphic cannot use.
var ErrBadBox = i18n.Error("invalid image size")

// maxGraphicPixels bounds the pixel box of one graphic (a 4K screen's worth).
const maxGraphicPixels = 3840 * 2160

// jpegQuality for iTerm2 strips: high enough that strip seams and blocking
// stay invisible, small enough that a phone-sized cover is ~50 KB.
const jpegQuality = 90

// EncodeGraphic fits img into cols×rows cells of cellW×cellH pixels (the
// image is center-cropped to the box shape, never letterboxed) and encodes
// it for proto. imageID names the image for Kitty; others ignore it.
func EncodeGraphic(img *image.RGBA, cols, rows, cellW, cellH int, proto Protocol, imageID uint32) (*Graphic, error) {
	if img == nil || img.Bounds().Empty() {
		return nil, ErrUnsupported
	}
	if cols <= 0 || rows <= 0 || cellW <= 0 || cellH <= 0 || cols*cellW*rows*cellH > maxGraphicPixels {
		return nil, ErrBadBox
	}
	boxW, boxH := cols*cellW, rows*cellH
	src := cropToAspect(img, boxW, boxH)
	g := &Graphic{Proto: proto, Cols: cols, Rows: rows}
	switch proto {
	case ProtoSixel:
		px := scaleImage(src, boxW, boxH)
		pal := quantizePalette(px, 256)
		idx := ditherToPalette(px, pal)
		// Strips end on band boundaries: k rows of cellH pixels make a
		// multiple of 6. Only the last strip can have a partial band, which
		// is dropped (≤5 pixel rows of the box bottom stay unpainted).
		k := sixelBand / gcd(cellH, sixelBand)
		for r := 0; r < rows; r += k {
			n := min(k, rows-r)
			y0 := r * cellH
			h := n * cellH / sixelBand * sixelBand
			if h == 0 {
				continue
			}
			g.Strips = append(g.Strips, Strip{Row: r, Rows: n, Data: appendSixel(nil, idx, boxW, y0, y0+h, pal)})
		}
	case ProtoITerm2:
		px := scaleImage(src, boxW, boxH)
		var buf bytes.Buffer
		for r := 0; r < rows; r++ {
			strip := px.SubImage(image.Rect(0, r*cellH, boxW, (r+1)*cellH))
			buf.Reset()
			if err := jpeg.Encode(&buf, strip, &jpeg.Options{Quality: jpegQuality}); err != nil {
				return nil, err
			}
			g.Strips = append(g.Strips, Strip{Row: r, Rows: 1, Data: iterm2Image(buf.Bytes(), cols, 1)})
		}
	case ProtoKitty:
		// Kitty scales on the GPU: send the source pixels (shrunk to the
		// box when larger) instead of an upscaled copy.
		sb := src.Bounds()
		tw, th := boxW, boxH
		if sb.Dx() < tw {
			tw, th = sb.Dx(), sb.Dy()
		}
		px := scaleImage(src, tw, th)
		if imageID == 0 {
			imageID = 1
		}
		t, err := kittyTransmit(px, imageID)
		if err != nil {
			return nil, err
		}
		g.ImageID, g.Transmit = imageID, t
		g.Strips = []Strip{{Row: 0, Rows: rows, Data: KittyPlace(imageID, cols, rows)}}
	default:
		return nil, ErrUnsupported
	}
	return g, nil
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return max(1, a)
}

// cropToAspect returns the centered part of img with the w:h shape.
func cropToAspect(img *image.RGBA, w, h int) *image.RGBA {
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	switch {
	case sw*h > sh*w: // too wide
		nw := max(1, int(math.Round(float64(sh)*float64(w)/float64(h))))
		x0 := b.Min.X + (sw-nw)/2
		return img.SubImage(image.Rect(x0, b.Min.Y, x0+nw, b.Max.Y)).(*image.RGBA)
	case sw*h < sh*w: // too tall
		nh := max(1, int(math.Round(float64(sw)*float64(h)/float64(w))))
		y0 := b.Min.Y + (sh-nh)/2
		return img.SubImage(image.Rect(b.Min.X, y0, b.Max.X, y0+nh)).(*image.RGBA)
	}
	return img
}

// scaleImage resizes src to exactly w×h: an area average in linear light
// when shrinking (no aliasing), Catmull-Rom when enlarging (no blocks).
func scaleImage(src *image.RGBA, w, h int) *image.RGBA {
	b := src.Bounds()
	switch {
	case b.Dx() == w && b.Dy() == h:
		return src
	case w <= b.Dx() && h <= b.Dy():
		return resample(src, w, h, color.RGBA{})
	}
	return resizeCubic(src, w, h)
}

// cubicTaps returns, for each of dst output samples, the 4 source indices
// and Catmull-Rom weights centered on it (edges clamped).
func cubicTaps(src, dst int) (idx []int, wts []float32) {
	idx = make([]int, dst*4)
	wts = make([]float32, dst*4)
	scale := float64(src) / float64(dst)
	for d := 0; d < dst; d++ {
		c := (float64(d)+0.5)*scale - 0.5
		f := math.Floor(c)
		t := c - f
		w := [4]float64{
			((-0.5*t+1)*t - 0.5) * t,
			(1.5*t-2.5)*t*t + 1,
			((-1.5*t+2)*t + 0.5) * t,
			(0.5*t - 0.5) * t * t,
		}
		for k := 0; k < 4; k++ {
			idx[d*4+k] = min(src-1, max(0, int(f)-1+k))
			wts[d*4+k] = float32(w[k])
		}
	}
	return idx, wts
}

// resizeCubic is a separable Catmull-Rom resize in sRGB space.
func resizeCubic(src *image.RGBA, dw, dh int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	xi, xw := cubicTaps(sw, dw)
	yi, yw := cubicTaps(sh, dh)
	tmp := make([]float32, sh*dw*3)
	for y := 0; y < sh; y++ {
		row := src.Pix[src.PixOffset(b.Min.X, b.Min.Y+y):]
		row = row[:sw*4]
		t := tmp[y*dw*3 : (y+1)*dw*3]
		for x := 0; x < dw; x++ {
			var r, g, bl float32
			for k := 0; k < 4; k++ {
				i := xi[x*4+k] * 4
				w := xw[x*4+k]
				r += w * float32(row[i])
				g += w * float32(row[i+1])
				bl += w * float32(row[i+2])
			}
			t[x*3], t[x*3+1], t[x*3+2] = r, g, bl
		}
	}
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	acc := make([]float32, dw*3)
	for y := 0; y < dh; y++ {
		for i := range acc {
			acc[i] = 0
		}
		for k := 0; k < 4; k++ {
			s := tmp[yi[y*4+k]*dw*3:]
			s = s[:len(acc)]
			w := yw[y*4+k]
			for i, v := range s {
				acc[i] += w * v
			}
		}
		o := out.Pix[y*out.Stride : y*out.Stride+dw*4]
		for x := 0; x < dw; x++ {
			o[x*4] = clamp8(acc[x*3])
			o[x*4+1] = clamp8(acc[x*3+1])
			o[x*4+2] = clamp8(acc[x*3+2])
			o[x*4+3] = 0xff
		}
	}
	return out
}

func clamp8(v float32) uint8 {
	switch {
	case v <= 0:
		return 0
	case v >= 255:
		return 255
	}
	return uint8(v + 0.5)
}

// ---------------------------------------------------------------------------
// iTerm2 inline images (OSC 1337)
// ---------------------------------------------------------------------------

// iterm2Image shows an encoded image file stretched over cols×rows cells.
// doNotMoveCursor keeps the cursor in place where supported (WezTerm,
// iTerm2); Termux ignores the unknown key.
func iterm2Image(file []byte, cols, rows int) []byte {
	enc := base64.StdEncoding
	dst := make([]byte, 0, 120+enc.EncodedLen(len(file)))
	dst = append(dst, "\x1b]1337;File=inline=1;size="...)
	dst = strconv.AppendInt(dst, int64(len(file)), 10)
	dst = append(dst, ";width="...)
	dst = strconv.AppendInt(dst, int64(cols), 10)
	dst = append(dst, ";height="...)
	dst = strconv.AppendInt(dst, int64(rows), 10)
	dst = append(dst, ";preserveAspectRatio=0;doNotMoveCursor=1:"...)
	dst = enc.AppendEncode(dst, file)
	return append(dst, '\a')
}

// ---------------------------------------------------------------------------
// Kitty graphics protocol
// ---------------------------------------------------------------------------

// KittyQuery asks whether the terminal speaks the kitty graphics protocol:
// supporting terminals answer "ESC _ G i=31;OK ESC \".
const KittyQuery = "\x1b_Gi=31,s=1,v=1,a=q,t=d,f=24;AAAA\x1b\\"

// kittyChunk is the protocol's maximum payload per escape code.
const kittyChunk = 4096

// kittyTransmit uploads img (RGB, zlib-compressed) as image id, quietly.
func kittyTransmit(img *image.RGBA, id uint32) ([]byte, error) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	var z bytes.Buffer
	zw, err := zlib.NewWriterLevel(&z, zlib.BestSpeed)
	if err != nil {
		return nil, err
	}
	row := make([]byte, w*3)
	for y := 0; y < h; y++ {
		p := img.Pix[img.PixOffset(b.Min.X, b.Min.Y+y):]
		for x := 0; x < w; x++ {
			row[x*3], row[x*3+1], row[x*3+2] = p[x*4], p[x*4+1], p[x*4+2]
		}
		if _, err := zw.Write(row); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	data := base64.StdEncoding.EncodeToString(z.Bytes())
	var dst []byte
	for i := 0; i < len(data) || i == 0; i += kittyChunk {
		end := min(len(data), i+kittyChunk)
		more := 0
		if end < len(data) {
			more = 1
		}
		dst = append(dst, "\x1b_G"...)
		if i == 0 {
			dst = append(dst, "a=t,t=d,f=24,o=z,q=2,s="...)
			dst = strconv.AppendInt(dst, int64(w), 10)
			dst = append(dst, ",v="...)
			dst = strconv.AppendInt(dst, int64(h), 10)
			dst = append(dst, ",i="...)
			dst = strconv.AppendUint(dst, uint64(id), 10)
			dst = append(dst, ',')
		}
		dst = append(dst, "m="...)
		dst = strconv.AppendInt(dst, int64(more), 10)
		dst = append(dst, ';')
		dst = append(dst, data[i:end]...)
		dst = append(dst, "\x1b\\"...)
	}
	return dst, nil
}

// KittyPlace shows image id over cols×rows cells at the cursor, as its
// placement 1 (placing again moves it), without moving the cursor.
func KittyPlace(id uint32, cols, rows int) []byte {
	dst := []byte("\x1b_Ga=p,q=2,p=1,C=1,i=")
	dst = strconv.AppendUint(dst, uint64(id), 10)
	dst = append(dst, ",c="...)
	dst = strconv.AppendInt(dst, int64(cols), 10)
	dst = append(dst, ",r="...)
	dst = strconv.AppendInt(dst, int64(rows), 10)
	return append(dst, "\x1b\\"...)
}

// KittyDelete removes image id from the screen; free also releases its
// pixels in the terminal (it must be transmitted again to be shown).
func KittyDelete(id uint32, free bool) []byte {
	d := "i"
	if free {
		d = "I"
	}
	dst := []byte("\x1b_Ga=d,q=2,d=" + d + ",i=")
	dst = strconv.AppendUint(dst, uint64(id), 10)
	return append(dst, "\x1b\\"...)
}
