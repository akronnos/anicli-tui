package paths

import (
	"math/rand/v2"
	"strings"
	"testing"
	"unicode"
)

// naturalCompareRunes is NaturalCompare as it was before the rewrite, kept as
// the reference it must still match on ASCII digits. (On other scripts the old
// one used garbage digit values and was not transitive.)
func naturalCompareRunes(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	ia, ib := 0, 0
	for ia < len(ra) && ib < len(rb) {
		ca, cb := ra[ia], rb[ib]
		if unicode.IsDigit(ca) && unicode.IsDigit(cb) {
			var na, nb uint64
			sa, sb := ia, ib
			for ia < len(ra) && unicode.IsDigit(ra[ia]) {
				na = na*10 + uint64(ra[ia]-'0')
				ia++
			}
			for ib < len(rb) && unicode.IsDigit(rb[ib]) {
				nb = nb*10 + uint64(rb[ib]-'0')
				ib++
			}
			if na != nb {
				if na < nb {
					return -1
				}
				return 1
			}
			// Tie-break on leading zeros length
			la, lb := ia-sa, ib-sb
			if la != lb {
				if la < lb {
					return -1
				}
				return 1
			}
			continue
		}
		la, lb := unicode.ToLower(ca), unicode.ToLower(cb)
		if la != lb {
			if la < lb {
				return -1
			}
			return 1
		}
		ia++
		ib++
	}
	switch {
	case ia == len(ra) && ib == len(rb):
		return 0
	case ia == len(ra):
		return -1
	default:
		return 1
	}
}

// insertionSortPlanned is SortPlanned as it was before it became a stable
// O(n log n) sort, kept as the reference for its order.
func insertionSortPlanned(items []PlannedItem) {
	for i := 1; i < len(items); i++ {
		cur := items[i]
		j := i - 1
		for j >= 0 && comparePlanned(cur, items[j]) < 0 {
			items[j+1] = items[j]
			j--
		}
		items[j+1] = cur
	}
}

// Pieces that stress every branch: case, leading zeros, punctuation on both
// sides of the digits, accents and invalid UTF-8; otherDigits adds digits of
// other scripts (Arabic-Indic, fullwidth, mathematical bold).
var (
	naturalPieces = []string{"a", "A", "b", "é", "É", "ep", "EP", "0", "00", "1", "01", "2", "9", "10", "007",
		" ", "-", ".", "[", "]", "_", "/", "\xff", "\xe2\x82", "S", "Season ", "第", "話"}
	otherDigits = []string{"٣", "٠", "０", "１２", "９", "𝟎", "𝟙"}
)

func randomNatural(r *rand.Rand, pieces []string) string {
	var b strings.Builder
	for n := r.IntN(7); n > 0; n-- {
		b.WriteString(pieces[r.IntN(len(pieces))])
	}
	return b.String()
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

func TestNaturalCompareMatchesRuneReference(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 200000 {
		a, b := randomNatural(r, naturalPieces), randomNatural(r, naturalPieces)
		if got, want := NaturalCompare(a, b), naturalCompareRunes(a, b); got != want {
			t.Fatalf("NaturalCompare(%q, %q) = %d, reference %d", a, b, got, want)
		}
	}
}

func TestSortPlannedMatchesInsertionSort(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for range 300 {
		n := r.IntN(60)
		items := make([]PlannedItem, n)
		for i := range items {
			rel := randomNatural(r, naturalPieces) + "/" + randomNatural(r, naturalPieces)
			if r.IntN(3) == 0 {
				rel = randomNatural(r, naturalPieces) // no folder
			}
			items[i] = PlannedItem{RelPath: rel, IsCover: r.IntN(8) == 0, RemotePath: string(rune('a' + i%26))}
			if r.IntN(4) == 0 && i > 0 {
				items[i].RelPath = items[r.IntN(i)].RelPath // ties keep input order
			}
		}
		want := append([]PlannedItem(nil), items...)
		insertionSortPlanned(want)
		SortPlanned(items)
		for i := range items {
			if items[i].RelPath != want[i].RelPath || items[i].RemotePath != want[i].RemotePath || items[i].IsCover != want[i].IsCover {
				t.Fatalf("position %d: got %q, insertion sort %q", i, items[i].RelPath, want[i].RelPath)
			}
		}
	}
}

// Sorting needs a consistent order: antisymmetric and transitive, digits of
// every script included.
func TestNaturalCompareIsConsistent(t *testing.T) {
	pieces := append(append([]string(nil), naturalPieces...), otherDigits...)
	r := rand.New(rand.NewPCG(5, 6))
	for range 300000 {
		a, b, c := randomNatural(r, pieces), randomNatural(r, pieces), randomNatural(r, pieces)
		ab, ba := sign(NaturalCompare(a, b)), sign(NaturalCompare(b, a))
		if ab != -ba {
			t.Fatalf("not antisymmetric: (%q, %q) = %d but reversed %d", a, b, ab, ba)
		}
		bc, ac := sign(NaturalCompare(b, c)), sign(NaturalCompare(a, c))
		if ab <= 0 && bc <= 0 && ac > 0 {
			t.Fatalf("not transitive: %q <= %q <= %q but %q > %q", a, b, c, a, c)
		}
	}
}

func TestNaturalCompareDigitsOfAnyScriptAndLength(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"第９話", "第１０話", -1},
		{"ep9", "ep１０", -1},
		{"ep１０", "ep10", 0},
		{"ep٣", "ep4", -1},
		{"\U0001D7D7", "8", 1},                                  // mathematical bold 9
		{"\U0001D7D9", "8", -1},                                 // mathematical double-struck 1
		{"x99999999999999999999", "x123456789012345678901", -1}, // past uint64
		{"x00000000000000000000000001", "x2", -1},
		{"1", "01", -1},
		{"ep01", "ep1a", 1}, // equal values: the leading zero decides at once
		{"9", "a", -1},
		{"１", "a", -1},
	} {
		if got := sign(NaturalCompare(tc.a, tc.b)); got != tc.want {
			t.Errorf("NaturalCompare(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
		if got := sign(NaturalCompare(tc.b, tc.a)); got != -tc.want {
			t.Errorf("NaturalCompare(%q, %q) = %d, want %d", tc.b, tc.a, got, -tc.want)
		}
	}
	_ = unicode.IsDigit
}
