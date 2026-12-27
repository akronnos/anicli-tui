package avsync

import (
	"math"
	"math/bits"
	"math/cmplx"
)

// match is where ref best fits inside other, and how well.
type match struct {
	lag   int     // samples into other where ref starts
	score float64 // normalized correlation there: 1 is the same signal
	rival float64 // the best fit elsewhere, against the best one (0..1)
}

// phatWeight flattens the spectrum before correlating: loud low notes would
// otherwise blur the peak over tens of milliseconds, and a sound both
// releases share (music, effects under a dub) would drown in what they don't.
const phatWeight = 0.8

// rivalGap is how far from the best fit another one counts as a rival: the
// peak of one sound is that wide.
const rivalGap = Rate / 40 // 25 ms

// bestMatch finds where ref (the shorter) lines up inside other, looking only
// where ref fits whole.
func bestMatch(ref, other []float32) match {
	if len(ref) == 0 || len(other) < len(ref) {
		return match{lag: -1}
	}
	x, y := emphasize(other), emphasize(ref)
	// The transform goes round, but where ref fits whole it never reaches the
	// end: there is no need for silence after other.
	n := 1 << bits.Len(uint(len(x)-1))
	z := make([]complex128, n)
	for i, v := range x {
		z[i] = complex(v, 0)
	}
	for i, v := range y {
		z[i] += complex(0, v)
	}
	fft(z, false)
	// z holds X + iY: split them and keep X·conj(Y), the cross spectrum,
	// weighted.
	weigh := func(c complex128) complex128 {
		m := real(c)*real(c) + imag(c)*imag(c)
		if m <= 1e-24 {
			return 0
		}
		w := math.Exp(-phatWeight / 2 * math.Log(m))
		return complex(real(c)*w, imag(c)*w)
	}
	for k := 0; k <= n/2; k++ {
		zk, zm := z[k], cmplx.Conj(z[(n-k)%n])
		xk, yk := (zk+zm)/2, (zk-zm)/complex(0, 2)
		c := weigh(xk * cmplx.Conj(yk))
		z[k] = c
		if k > 0 && k < n/2 {
			z[n-k] = cmplx.Conj(c)
		}
	}
	fft(z, true)

	last := len(x) - len(y)
	best := 0
	for l := 1; l <= last; l++ {
		if real(z[l]) > real(z[best]) {
			best = l
		}
	}
	peak := real(z[best])
	rival := 0.0
	for l := 0; l <= last; l++ {
		if (l < best-rivalGap || l > best+rivalGap) && real(z[l]) > rival {
			rival = real(z[l])
		}
	}
	m := match{lag: best, score: correlation(y, x[best:best+len(y)])}
	if peak > 0 {
		m.rival = rival / peak
	}
	return m
}

// emphasize removes the mean and tilts the signal toward the treble, where
// the onsets that pin a sound down are.
func emphasize(s []float32) []float64 {
	var mean float64
	for _, v := range s {
		mean += float64(v)
	}
	mean /= float64(len(s))
	out := make([]float64, len(s))
	prev := 0.0
	for i, v := range s {
		cur := float64(v) - mean
		out[i] = cur - 0.95*prev
		prev = cur
	}
	return out
}

func correlation(a, b []float64) float64 {
	var ab, aa, bb float64
	for i := range a {
		ab += a[i] * b[i]
		aa += a[i] * a[i]
		bb += b[i] * b[i]
	}
	if aa == 0 || bb == 0 {
		return 0
	}
	return ab / math.Sqrt(aa*bb)
}

// loudness is the root mean square of s.
func loudness(s []float32) float64 {
	if len(s) == 0 {
		return 0
	}
	var sum float64
	for _, v := range s {
		sum += float64(v) * float64(v)
	}
	return math.Sqrt(sum / float64(len(s)))
}

// fft transforms a in place; its length must be a power of two. The inverse
// is scaled by 1/n.
func fft(a []complex128, inverse bool) {
	n := len(a)
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			a[i], a[j] = a[j], a[i]
		}
	}
	sign := -1.0
	if inverse {
		sign = 1
	}
	// The turns of each size follow each other, those of size 2h from h on: read
	// with a step out of one table, they would push each other out of the cache.
	turns := make([]complex128, n)
	for k := range n / 2 {
		s, c := math.Sincos(sign * 2 * math.Pi * float64(k) / float64(n))
		turns[n/2+k] = complex(c, s)
	}
	for i := n/2 - 1; i > 0; i-- {
		turns[i] = turns[2*i]
	}
	butterflies(a, turns)
	if inverse {
		scale := 1 / float64(n)
		for i, v := range a {
			a[i] = complex(real(v)*scale, imag(v)*scale)
		}
	}
}

// butterflies does the steps of fft after the shuffle. It finishes one half
// before it begins the other, so that most of the work stays in the cache.
func butterflies(a, turns []complex128) {
	const small = 1 << 11
	n, from := len(a), 2
	if n > small {
		butterflies(a[:n/2], turns)
		butterflies(a[n/2:], turns)
		from = n
	}
	for size := from; size <= n; size <<= 1 {
		half := size / 2
		tw := turns[half:size]
		for start := 0; start < n; start += size {
			lo, hi := a[start:start+half], a[start+half:start+size]
			for k, w := range tw {
				u, v := lo[k], hi[k]
				t := complex(real(w)*real(v)-imag(w)*imag(v), real(w)*imag(v)+imag(w)*real(v))
				lo[k], hi[k] = u+t, u-t
			}
		}
	}
}
