package paths

import (
	"context"
	"io"
	"slices"
	"testing"
)

func TestReadInOrder(t *testing.T) {
	open := func(context.Context) (io.ReadCloser, error) { return nil, nil }
	item := func(file string, at, size int64) PlannedItem {
		return PlannedItem{OpenStream: open, Size: size, Piece: &Piece{File: file, At: at, End: at + size}}
	}
	local, empty := item("a", 40, 10), item("a", 40, 0)
	local.OpenStream = nil // re-encoded meanwhile
	for name, tc := range map[string]struct {
		items []PlannedItem
		want  []int64
	}{
		"one after the other":       {[]PlannedItem{item("a", 0, 10), item("a", 20, 10), item("a", 40, 10)}, []int64{50, 50, 50}},
		"others between them":       {[]PlannedItem{item("a", 0, 10), item("b", 10, 10), {}, item("a", 20, 10), item("b", 20, 5)}, []int64{30, 25, 0, 30, 25}},
		"back":                      {[]PlannedItem{item("a", 20, 10), item("a", 0, 10), item("a", 10, 10)}, []int64{30, 20, 20}},
		"twice":                     {[]PlannedItem{item("a", 0, 10), item("a", 0, 10)}, []int64{10, 10}},
		"as far as is read past":    {[]PlannedItem{item("a", 0, 10), item("a", 10+MaxGap, 10)}, []int64{20 + MaxGap, 20 + MaxGap}},
		"further":                   {[]PlannedItem{item("a", 0, 10), item("a", 11+MaxGap, 10)}, []int64{10, 21 + MaxGap}},
		"what isn't read from it":   {[]PlannedItem{item("a", 0, 10), local, item("a", 60, 10)}, []int64{70, 0, 70}},
		"what is empty isn't asked": {[]PlannedItem{item("a", 0, 10), empty}, []int64{10, 0}},
	} {
		for range 2 { // as for what is sent again
			ReadInOrder(tc.items)
			var got []int64
			for _, it := range tc.items {
				if it.Piece == nil {
					got = append(got, 0)
				} else {
					got = append(got, it.Piece.Until)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("%s: up to %d, want %d", name, got, tc.want)
			}
		}
	}
}
