package archive

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"testing"

	"anicli-tui/internal/crypto"
)

// So many changes that they don't fit are kept as one, but for the last.
func TestListThatGetsLong(t *testing.T) {
	was := maxChanges
	defer func() { maxChanges = was }()
	idx := &ArchiveIndex{Name: "Show.tar.enc", KeyMat: crypto.KeyMaterial{Salt: []byte("12345678")}}
	for i := range 50 {
		idx.Entries = append(idx.Entries, crypto.TarEntryMeta{Path: fmt.Sprintf("Show/ep%d.mkv", i), Size: 1})
	}
	shows := func(steps []changeStep) (out []string) {
		all := idx.stored(steps)
		for _, i := range visible(all) {
			out = append(out, all[i].now)
		}
		return out
	}
	var steps []changeStep
	list := func(edits ...Edit) {
		for _, e := range edits {
			parts := []*ArchiveIndex{{KeyMat: crypto.KeyMaterial{Salt: []byte("87654321")}, changes: &changeList{Steps: steps}}}
			done, err := idx.with(parts).Plan(e)
			if err != nil {
				t.Fatal(err)
			}
			steps = done.steps
		}
	}
	for i := range 30 {
		list(Edit{Move: []MoveTo{{fmt.Sprintf("Show/ep%d.mkv", i), fmt.Sprintf("Show/%d/", i*7919)}}}, Edit{Move: []MoveTo{{fmt.Sprintf("Show/%d", i*7919), fmt.Sprintf("Show/S%d", i)}}})
	}
	list(Edit{Delete: []string{"Show/S3", "Show/ep40.mkv"}})
	read := func() changeList {
		t.Helper()
		text, err := changeList{Has: []string{"x"}, Steps: steps}.encode()
		if err != nil {
			t.Fatal(err)
		}
		data, err := wrapChanges(text, "pw")
		if err != nil {
			t.Fatal(err)
		}
		dec, err := crypto.NewRandomAccessDecryptor(bytes.NewReader(data), int64(len(data)), "pw")
		if err != nil {
			t.Fatal(err)
		}
		l, err := readChanges(io.NewSectionReader(dec, 0, dec.PlainSize()))
		if err != nil || l == nil || !slices.Equal(l.Has, []string{"x"}) || len(text) > maxChanges {
			t.Fatalf("read %+v, %v of %d bytes", l, err, len(text))
		}
		return *l
	}
	whole := read()
	if len(whole.Steps) != 61 || !slices.Equal(shows(whole.Steps), shows(steps)) {
		t.Errorf("%d steps, that show %q", len(whole.Steps), shows(whole.Steps))
	}
	text, _ := changeList{Has: []string{"x"}, Steps: steps}.encode()
	maxChanges = len(text) - 1
	short := read()
	if len(short.Steps) != 2 || !slices.Equal(shows(short.Steps), shows(steps)) || !slices.Equal(shows(short.Steps[:1]), shows(steps[:60])) {
		t.Errorf("%d steps, that show %q", len(short.Steps), shows(short.Steps))
	}
	maxChanges = 100
	if _, err := (changeList{Steps: steps}).encode(); err == nil {
		t.Error("wrote down more than fits")
	}
}
