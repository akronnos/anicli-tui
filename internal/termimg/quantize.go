package termimg

import (
	"image"
	"image/color"
)

// ---------------------------------------------------------------------------
// Palette quantization for Sixel: Xiaolin Wu's variance-minimizing color
// quantizer ("Efficient Statistical Computations for Optimal Color
// Quantization", Graphics Gems II, 1991) picks the palette; Floyd–Steinberg
// error diffusion maps pixels to it. 256 well-chosen colors with diffusion
// are hard to tell from true color on a poster.
// ---------------------------------------------------------------------------

// wuSide is the histogram side: 32 levels per channel plus a zero border
// that makes the cumulative moments' lower bounds free.
const wuSide = 33

type wuBox struct{ r0, r1, g0, g1, b0, b1 int } // (r0, r1] × (g0, g1] × (b0, b1]

type wuMoments struct {
	wt, mr, mg, mb []int64
	m2             []float64
}

func wuIndex(r, g, b int) int { return (r*wuSide+g)*wuSide + b }

// quantizePalette returns at most n colors representing img.
func quantizePalette(img *image.RGBA, n int) []color.RGBA {
	if n < 1 {
		n = 1
	}
	const size = wuSide * wuSide * wuSide
	m := wuMoments{
		wt: make([]int64, size), mr: make([]int64, size),
		mg: make([]int64, size), mb: make([]int64, size),
		m2: make([]float64, size),
	}
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		row := img.Pix[img.PixOffset(b.Min.X, y):]
		row = row[:b.Dx()*4]
		for i := 0; i+3 < len(row); i += 4 {
			r, g, bl := int(row[i]), int(row[i+1]), int(row[i+2])
			at := wuIndex(r>>3+1, g>>3+1, bl>>3+1)
			m.wt[at]++
			m.mr[at] += int64(r)
			m.mg[at] += int64(g)
			m.mb[at] += int64(bl)
			m.m2[at] += float64(r*r + g*g + bl*bl)
		}
	}
	m.cumulate()

	boxes := make([]wuBox, n)
	vv := make([]float64, n)
	boxes[0] = wuBox{0, 32, 0, 32, 0, 32}
	next, count := 0, 1
	for count < n {
		if m.cut(&boxes[next], &boxes[count]) {
			vv[next] = m.variance(boxes[next])
			vv[count] = m.variance(boxes[count])
			count++
		} else {
			vv[next] = 0 // cannot split: never pick it again
		}
		next = 0
		for k := 1; k < count; k++ {
			if vv[k] > vv[next] {
				next = k
			}
		}
		if vv[next] <= 0 {
			break
		}
	}
	pal := make([]color.RGBA, 0, count)
	for _, bx := range boxes[:count] {
		w := m.vol(bx, m.wt)
		if w <= 0 {
			continue
		}
		pal = append(pal, color.RGBA{
			R: uint8((m.vol(bx, m.mr) + w/2) / w),
			G: uint8((m.vol(bx, m.mg) + w/2) / w),
			B: uint8((m.vol(bx, m.mb) + w/2) / w),
			A: 0xff,
		})
	}
	if len(pal) == 0 {
		pal = append(pal, color.RGBA{A: 0xff})
	}
	return pal
}

// cumulate turns the histogram into cumulative moments, so the sums over any
// box are eight lookups.
func (m *wuMoments) cumulate() {
	var area, ar, ag, ab [wuSide]int64
	var area2 [wuSide]float64
	for r := 1; r < wuSide; r++ {
		area, ar, ag, ab, area2 = [wuSide]int64{}, [wuSide]int64{}, [wuSide]int64{}, [wuSide]int64{}, [wuSide]float64{}
		for g := 1; g < wuSide; g++ {
			var line, lr, lg, lb int64
			var line2 float64
			for b := 1; b < wuSide; b++ {
				i := wuIndex(r, g, b)
				line += m.wt[i]
				lr += m.mr[i]
				lg += m.mg[i]
				lb += m.mb[i]
				line2 += m.m2[i]
				area[b] += line
				ar[b] += lr
				ag[b] += lg
				ab[b] += lb
				area2[b] += line2
				p := i - wuSide*wuSide // [r-1][g][b]
				m.wt[i] = m.wt[p] + area[b]
				m.mr[i] = m.mr[p] + ar[b]
				m.mg[i] = m.mg[p] + ag[b]
				m.mb[i] = m.mb[p] + ab[b]
				m.m2[i] = m.m2[p] + area2[b]
			}
		}
	}
}

func (m *wuMoments) vol(c wuBox, t []int64) int64 {
	return t[wuIndex(c.r1, c.g1, c.b1)] - t[wuIndex(c.r1, c.g1, c.b0)] -
		t[wuIndex(c.r1, c.g0, c.b1)] + t[wuIndex(c.r1, c.g0, c.b0)] -
		t[wuIndex(c.r0, c.g1, c.b1)] + t[wuIndex(c.r0, c.g1, c.b0)] +
		t[wuIndex(c.r0, c.g0, c.b1)] - t[wuIndex(c.r0, c.g0, c.b0)]
}

func (m *wuMoments) vol2(c wuBox) float64 {
	t := m.m2
	return t[wuIndex(c.r1, c.g1, c.b1)] - t[wuIndex(c.r1, c.g1, c.b0)] -
		t[wuIndex(c.r1, c.g0, c.b1)] + t[wuIndex(c.r1, c.g0, c.b0)] -
		t[wuIndex(c.r0, c.g1, c.b1)] + t[wuIndex(c.r0, c.g1, c.b0)] +
		t[wuIndex(c.r0, c.g0, c.b1)] - t[wuIndex(c.r0, c.g0, c.b0)]
}

// variance is the box's weighted color variance (0 for single cells).
func (m *wuMoments) variance(c wuBox) float64 {
	if (c.r1-c.r0)*(c.g1-c.g0)*(c.b1-c.b0) <= 1 {
		return 0
	}
	w := m.vol(c, m.wt)
	if w == 0 {
		return 0
	}
	dr, dg, db := float64(m.vol(c, m.mr)), float64(m.vol(c, m.mg)), float64(m.vol(c, m.mb))
	return m.vol2(c) - (dr*dr+dg*dg+db*db)/float64(w)
}

const (
	wuRed = iota
	wuGreen
	wuBlue
)

// bottom is the part of vol(c) that does not depend on the cut position.
func (m *wuMoments) bottom(c wuBox, dir int, t []int64) int64 {
	switch dir {
	case wuRed:
		return -t[wuIndex(c.r0, c.g1, c.b1)] + t[wuIndex(c.r0, c.g1, c.b0)] +
			t[wuIndex(c.r0, c.g0, c.b1)] - t[wuIndex(c.r0, c.g0, c.b0)]
	case wuGreen:
		return -t[wuIndex(c.r1, c.g0, c.b1)] + t[wuIndex(c.r1, c.g0, c.b0)] +
			t[wuIndex(c.r0, c.g0, c.b1)] - t[wuIndex(c.r0, c.g0, c.b0)]
	}
	return -t[wuIndex(c.r1, c.g1, c.b0)] + t[wuIndex(c.r1, c.g0, c.b0)] +
		t[wuIndex(c.r0, c.g1, c.b0)] - t[wuIndex(c.r0, c.g0, c.b0)]
}

// top is the part of vol(c) with the upper bound along dir moved to pos.
func (m *wuMoments) top(c wuBox, dir, pos int, t []int64) int64 {
	switch dir {
	case wuRed:
		return t[wuIndex(pos, c.g1, c.b1)] - t[wuIndex(pos, c.g1, c.b0)] -
			t[wuIndex(pos, c.g0, c.b1)] + t[wuIndex(pos, c.g0, c.b0)]
	case wuGreen:
		return t[wuIndex(c.r1, pos, c.b1)] - t[wuIndex(c.r1, pos, c.b0)] -
			t[wuIndex(c.r0, pos, c.b1)] + t[wuIndex(c.r0, pos, c.b0)]
	}
	return t[wuIndex(c.r1, c.g1, pos)] - t[wuIndex(c.r1, c.g0, pos)] -
		t[wuIndex(c.r0, c.g1, pos)] + t[wuIndex(c.r0, c.g0, pos)]
}

// maximize finds the cut along dir that leaves the two halves with the
// largest sum of squared means (= smallest total variance). cut < 0: none.
func (m *wuMoments) maximize(c wuBox, dir, first, last int, whole [4]int64) (best float64, cut int) {
	baseR, baseG, baseB := m.bottom(c, dir, m.mr), m.bottom(c, dir, m.mg), m.bottom(c, dir, m.mb)
	baseW := m.bottom(c, dir, m.wt)
	cut = -1
	for i := first; i < last; i++ {
		hr := baseR + m.top(c, dir, i, m.mr)
		hg := baseG + m.top(c, dir, i, m.mg)
		hb := baseB + m.top(c, dir, i, m.mb)
		hw := baseW + m.top(c, dir, i, m.wt)
		if hw == 0 {
			continue
		}
		v := float64(hr*hr+hg*hg+hb*hb) / float64(hw)
		hr, hg, hb, hw = whole[0]-hr, whole[1]-hg, whole[2]-hb, whole[3]-hw
		if hw == 0 {
			continue
		}
		v += float64(hr*hr+hg*hg+hb*hb) / float64(hw)
		if v > best {
			best, cut = v, i
		}
	}
	return best, cut
}

// cut splits a in two along its best axis, writing the upper half to b.
func (m *wuMoments) cut(a, b *wuBox) bool {
	whole := [4]int64{m.vol(*a, m.mr), m.vol(*a, m.mg), m.vol(*a, m.mb), m.vol(*a, m.wt)}
	maxR, cutR := m.maximize(*a, wuRed, a.r0+1, a.r1, whole)
	maxG, cutG := m.maximize(*a, wuGreen, a.g0+1, a.g1, whole)
	maxB, cutB := m.maximize(*a, wuBlue, a.b0+1, a.b1, whole)
	*b = *a
	switch {
	case maxR >= maxG && maxR >= maxB:
		if cutR < 0 {
			return false
		}
		b.r0, a.r1 = cutR, cutR
	case maxG >= maxR && maxG >= maxB:
		if cutG < 0 {
			return false
		}
		b.g0, a.g1 = cutG, cutG
	default:
		if cutB < 0 {
			return false
		}
		b.b0, a.b1 = cutB, cutB
	}
	return true
}

// paletteMatcher finds the nearest palette entry (luma-weighted distance),
// memoized per 5-bit color cell: dithered images revisit the same few
// thousand cells over and over.
type paletteMatcher struct {
	pal   []color.RGBA
	cache []uint16 // 0 = not computed, else index+1
}

func newPaletteMatcher(pal []color.RGBA) *paletteMatcher {
	return &paletteMatcher{pal: pal, cache: make([]uint16, 1<<15)}
}

func (pm *paletteMatcher) nearest(r, g, b int) int {
	key := (r>>3)<<10 | (g>>3)<<5 | b>>3
	if v := pm.cache[key]; v != 0 {
		return int(v) - 1
	}
	// Match the cell's center so the answer does not depend on which pixel
	// visited it first.
	cr, cg, cb := r&^7|4, g&^7|4, b&^7|4
	best, bestD := 0, int(^uint(0)>>1)
	for i, p := range pm.pal {
		dr, dg, db := cr-int(p.R), cg-int(p.G), cb-int(p.B)
		d := 2*dr*dr + 4*dg*dg + 3*db*db
		if d < bestD {
			best, bestD = i, d
			if d == 0 {
				break
			}
		}
	}
	pm.cache[key] = uint16(best + 1)
	return best
}

// ditherToPalette maps img to palette indices with serpentine Floyd–Steinberg
// error diffusion. The result is row-major, one byte per pixel.
func ditherToPalette(img *image.RGBA, pal []color.RGBA) []uint8 {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	out := make([]uint8, w*h)
	if w == 0 || h == 0 {
		return out
	}
	pm := newPaletteMatcher(pal)
	// Errors in 1/16 units, with one pixel of padding on each side.
	cur := make([]int32, (w+2)*3)
	nxt := make([]int32, (w+2)*3)
	for y := 0; y < h; y++ {
		row := img.Pix[img.PixOffset(b.Min.X, b.Min.Y+y):]
		ltr := y%2 == 0
		x, end, step := 0, w, 1
		if !ltr {
			x, end, step = w-1, -1, -1
		}
		for ; x != end; x += step {
			e := (x + 1) * 3
			var c [3]int
			for k := 0; k < 3; k++ {
				v := int(row[x*4+k]) + int((cur[e+k]+8)>>4)
				c[k] = min(255, max(0, v))
			}
			idx := pm.nearest(c[0], c[1], c[2])
			out[y*w+x] = uint8(idx)
			p := pal[idx]
			errs := [3]int32{int32(c[0] - int(p.R)), int32(c[1] - int(p.G)), int32(c[2] - int(p.B))}
			ahead, behind := e+3*step, e-3*step
			for k := 0; k < 3; k++ {
				d := errs[k]
				cur[ahead+k] += d * 7
				nxt[behind+k] += d * 3
				nxt[e+k] += d * 5
				nxt[ahead+k] += d
			}
		}
		cur, nxt = nxt, cur
		for i := range nxt {
			nxt[i] = 0
		}
	}
	return out
}
