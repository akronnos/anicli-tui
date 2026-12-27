package archive

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"anicli-tui/internal/crypto"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

type breaks struct{ left int }

func (w *breaks) Write(p []byte) (int, error) {
	if w.left -= len(p); w.left < 0 {
		return 0, errors.New("broken")
	}
	return len(p), nil
}

// What was sent halfway, or arrived damaged, is read again from the start,
// whatever was left open of the time before.
func TestItemsOfAContainerAreReadAgain(t *testing.T) {
	file := filepath.Join(t.TempDir(), "Show.tar.enc")
	var plan paths.Plan
	want := map[string]string{}
	for i := range 12 {
		data := bytes.Repeat([]byte{byte(i + 1)}, 300<<10+i)
		it := paths.PlannedItem{RelPath: fmt.Sprintf("Show/%02d.mp3", i), Size: int64(len(data))}
		it.OpenStream = opens(data)
		plan.Items = append(plan.Items, it)
		want[it.RelPath] = string(data)
	}
	var sent bytes.Buffer
	send := func(w io.Writer) error {
		return transfer.StreamPlanToWriter(t.Context(), nil, plan, w, time.Unix(1700000000, 0), transfer.StreamOptions{Password: "x"}, nil)
	}
	if err := errors.Join(send(&sent), os.WriteFile(file, sent.Bytes(), 0o600)); err != nil {
		t.Fatal(err)
	}

	items, done, err := buildZeroDiskRemoteStreamItems(t.Context(), []archiveSelectGroup{{Archive: file, FullArchive: true}}, "x", nil, transfer.StreamOptions{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	plan.Items = items
	f := items[0].Piece.File.(*openFile)
	for _, after := range []int{700 << 10, 1700 << 10} {
		if err := send(&breaks{after}); err == nil {
			t.Fatal("it didn't break")
		}
	}
	for range 2 {
		sent.Reset()
		if err := send(&sent); err != nil {
			t.Fatal(err)
		}
		if f.kept != nil {
			t.Error("a request is left open after the last file")
		}
		dec, err := crypto.NewDecryptReader(&sent, "x")
		if err != nil {
			t.Fatal(err)
		}
		tr, n := tar.NewReader(dec), 0
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if h.Typeflag != tar.TypeReg { // its index
				continue
			}
			data, err := io.ReadAll(tr)
			if err != nil || string(data) != want[h.Name] {
				t.Fatalf("%s has %d bytes that aren't its own, %v", h.Name, len(data), err)
			}
			n++
		}
		if n != len(want) {
			t.Errorf("%d files, want %d", n, len(want))
		}
	}

	open := func(i int) io.ReadCloser {
		t.Helper()
		r, err := items[i].OpenStream(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	readAll := func(i int) io.ReadCloser {
		t.Helper()
		r := open(i)
		if data, err := io.ReadAll(r); err != nil || string(data) != want[items[i].RelPath] {
			t.Errorf("%s has %d bytes that aren't its own, %v", items[i].RelPath, len(data), err)
		}
		return r
	}
	paths.ReadInOrder(items)
	// What waits is of no use for a file that was read before, nor for one far ahead.
	for _, i := range []int{0, 1, 2, 1, 0, 11, 3} {
		_ = readAll(i).Close()
	}
	// What broke off doesn't wait: it may be of no use to anybody.
	r := open(4)
	if _, err := io.CopyN(io.Discard, r, 1000); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil || f.kept != nil {
		t.Errorf("a request that was given up waits, %v", err)
	}
	// Closing the container closes what waits, and nothing waits after that.
	one, two := readAll(5), readAll(6)
	if err := one.Close(); err != nil || f.kept == nil {
		t.Fatalf("nothing waits: %v", err)
	}
	done()
	if f.kept != nil {
		t.Error("it waits for a container that is closed")
	}
	if err := two.Close(); err != nil || f.kept != nil {
		t.Errorf("left open: %v", err)
	}
}

func opens(data []byte) func(context.Context) (io.ReadCloser, error) {
	return func(context.Context) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
}
