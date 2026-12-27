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

// The first item of each request knows those of the requests that come later.
func TestReadInOrderKnowsWhatComesNext(t *testing.T) {
	open := func(context.Context) (io.ReadCloser, error) { return nil, nil }
	far := 2 * MaxGap
	var items []PlannedItem
	for _, p := range []struct {
		file string
		at   int64
	}{{"a", 0}, {"a", 10}, {"b", 0}, {"a", 20}, {"a", far}, {"b", far}, {"a", far + 10}, {"a", 3 * far}} {
		items = append(items, PlannedItem{OpenStream: open, Size: 10, Piece: &Piece{File: p.file, At: p.at, End: p.at + 10}})
	}
	items[3].OpenStream = nil // isn't read from it
	first := []int{0, 2, 4, 5, 7}
	items[0].OpenStream = nil // then the second is the first one of its request
	ReadInOrder(items)
	if n := len(items[1].Piece.Next); n != 4 {
		t.Errorf("knows of %d requests after its own, want 4", n)
	}
	items[0].OpenStream = open
	for range 2 {
		ReadInOrder(items)
		for i, it := range items {
			var want []*Piece
			if at := slices.Index(first, i); at >= 0 {
				for _, j := range first[at+1:] {
					want = append(want, items[j].Piece)
				}
			}
			if !slices.Equal(it.Piece.Next, want) {
				t.Errorf("item %d knows of %d requests after its own, want %d", i, len(it.Piece.Next), len(want))
			}
		}
	}
}
