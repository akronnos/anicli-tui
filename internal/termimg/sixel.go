package termimg

import (
	"image/color"
	"strconv"
)

// sixelBand is the height of one sixel row: each data character paints a
// column of 6 pixels.
const sixelBand = 6

// appendSixel encodes pixel rows [y0, y1) of the w-wide paletted image idx
// as one sixel image (DCS q … ST) and appends it to dst. The height must be
// a multiple of sixelBand: terminals such as Termux size images by whole
// bands, and a partial band would spill into the next cell row.
//
// Only the palette entries the rows use are defined, as registers 0…n-1 in
// palette order, so every strip is self-contained.
func appendSixel(dst []byte, idx []uint8, w, y0, y1 int, pal []color.RGBA) []byte {
	h := y1 - y0
	dst = append(dst, "\x1bP0;1;0q\"1;1;"...)
	dst = strconv.AppendInt(dst, int64(w), 10)
	dst = append(dst, ';')
	dst = strconv.AppendInt(dst, int64(h), 10)

	var used [256]bool
	for _, c := range idx[y0*w : y1*w] {
		used[c] = true
	}
	var reg [256]int // palette index → register
	n := 0
	for i, u := range used {
		if !u || i >= len(pal) {
			continue
		}
		reg[i] = n
		p := pal[i]
		dst = append(dst, '#')
		dst = strconv.AppendInt(dst, int64(n), 10)
		dst = append(dst, ";2;"...)
		dst = strconv.AppendInt(dst, int64(pct(p.R)), 10)
		dst = append(dst, ';')
		dst = strconv.AppendInt(dst, int64(pct(p.G)), 10)
		dst = append(dst, ';')
		dst = strconv.AppendInt(dst, int64(pct(p.B)), 10)
		n++
	}

	// Per band: the 6-bit column masks of every color present, and the span
	// of columns each color touches (nothing is emitted outside it).
	bits := make([]uint8, 256*w)
	var lo, hi [256]int
	var inBand [256]bool
	present := make([]int, 0, 256)
	for by := y0; by < y1; by += sixelBand {
		for _, c := range present {
			inBand[c] = false
		}
		present = present[:0]
		for dy := 0; dy < sixelBand && by+dy < y1; dy++ {
			row := idx[(by+dy)*w : (by+dy+1)*w]
			mask := uint8(1) << dy
			for x, c := range row {
				if !inBand[c] {
					inBand[c] = true
					present = append(present, int(c))
					lo[c], hi[c] = x, x
				} else if x < lo[c] {
					lo[c] = x
				} else if x > hi[c] {
					hi[c] = x
				}
				bits[int(c)*w+x] |= mask
			}
		}
		if by > y0 {
			dst = append(dst, '-')
		}
		sortInts(present)
		for k, c := range present {
			if k > 0 {
				dst = append(dst, '$')
			}
			dst = append(dst, '#')
			dst = strconv.AppendInt(dst, int64(reg[c]), 10)
			m := bits[c*w : (c+1)*w]
			dst = appendSixelRun(dst, 0, lo[c]) // blank lead-in
			run, prev := 0, byte(0)
			for x := lo[c]; x <= hi[c]; x++ {
				ch := '?' + m[x]
				if run > 0 && ch != prev {
					dst = appendRepeat(dst, prev, run)
					run = 0
				}
				prev = ch
				run++
				m[x] = 0
			}
			dst = appendRepeat(dst, prev, run)
		}
	}
	return append(dst, "\x1b\\"...)
}

func appendSixelRun(dst []byte, from, to int) []byte {
	if to > from {
		dst = appendRepeat(dst, '?', to-from)
	}
	return dst
}

// appendRepeat writes n copies of ch, as "!n" + ch when that is shorter.
func appendRepeat(dst []byte, ch byte, n int) []byte {
	if n <= 0 {
		return dst
	}
	if n > 3 {
		dst = append(dst, '!')
		dst = strconv.AppendInt(dst, int64(n), 10)
		return append(dst, ch)
	}
	for ; n > 0; n-- {
		dst = append(dst, ch)
	}
	return dst
}

// pct maps an 8-bit channel to the 0–100 scale of sixel color registers.
func pct(v uint8) int { return (int(v)*100 + 127) / 255 }

func sortInts(s []int) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
