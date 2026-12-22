package archive_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
)

// A container without an index is walked file by file, which can take many
// minutes: a walk that is cut short goes on from where it was.
func TestPeekGoesOnWhereItStopped(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("ANICLI_CACHE_DIR", cache)
	target := filepath.Join(t.TempDir(), "Velho.tar.enc")
	files, order := make(map[string][]byte), []string{}
	for i := range 12 {
		name := fmt.Sprintf("Velho/%02d.mkv", i)
		if i == 7 {
			name = "Velho/vazio.txt"
		}
		order = append(order, name)
		files[name] = makePattern(i*20011, byte(i))
	}
	files["Velho/vazio.txt"] = nil
	buildTestArchiveFile(t, target, "senha", files, order)

	peek := func(ctx context.Context, password string, stopAt int) (*archive.ArchiveIndex, int, error) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		n := 0
		idx, err := archive.Peek(ctx, target, archive.PeekOptions{Password: password, OnEntry: func(count int, _ crypto.TarEntryMeta) {
			if n++; count != n {
				t.Errorf("entry %d told as %d", n, count)
			}
			if n == stopAt {
				cancel()
			}
		}})
		return idx, n, err
	}
	kept := func() []string {
		t.Helper()
		out, _ := filepath.Glob(filepath.Join(cache, "peek", "*.part"))
		return out
	}

	if _, n, err := peek(t.Context(), "senha", 5); !errors.Is(err, context.Canceled) || n != 5 || len(kept()) != 1 {
		t.Fatalf("%d entries, %v, kept %q", n, err, kept())
	}
	// Another password neither uses nor spoils what was kept.
	if _, _, err := peek(t.Context(), "outra", 0); err == nil {
		t.Fatal("opened with another password")
	}
	if _, n, err := peek(t.Context(), "senha", 9); !errors.Is(err, context.Canceled) || n != 9 {
		t.Fatalf("%d entries, %v", n, err)
	}
	// A mark in what was kept shows that it is what is used.
	raw, err := os.ReadFile(kept()[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kept()[0], bytes.Replace(raw, []byte("Velho/03.mkv"), []byte("Velho/3a.mkv"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	idx, n, err := peek(t.Context(), "senha", 0)
	if err != nil || n != len(order) || len(kept()) != 0 {
		t.Fatalf("%d entries, %v, kept %q", n, err, kept())
	}
	order[3] = "Velho/3a.mkv"
	var got []string
	for _, e := range idx.Entries {
		got = append(got, e.Path)
	}
	if !slices.Equal(got, order) {
		t.Fatalf("found %q", got)
	}

	// The offsets are right: what comes out of it is what went in.
	dest := t.TempDir()
	if _, err := archive.Restore(t.Context(), target, archive.RestoreOptions{Password: "senha", DestDir: dest, SelectPaths: []string{"Velho/11.mkv"}}); err != nil {
		t.Fatal(err)
	}
	if out, err := os.ReadFile(filepath.Join(dest, "Velho", "11.mkv")); err != nil || !bytes.Equal(out, files["Velho/11.mkv"]) {
		t.Fatalf("restored %d bytes, %v", len(out), err)
	}

	// What was kept and doesn't fit is thrown away.
	if err := os.RemoveAll(filepath.Join(cache, "peek")); err != nil {
		t.Fatal(err)
	}
	_, _, _ = peek(t.Context(), "senha", 4)
	raw, _ = os.ReadFile(kept()[0])
	i := bytes.LastIndex(raw, []byte(`"size":`))
	if err := os.WriteFile(kept()[0], append(append(bytes.Clone(raw[:i]), []byte(`"size":1`)...), raw[i+7:]...), 0o600); err != nil {
		t.Fatal(err)
	}
	if idx, _, err := peek(t.Context(), "senha", 0); err != nil || len(idx.Entries) != len(order) || len(kept()) != 0 {
		t.Fatalf("not from the beginning again: %v, kept %q", err, kept())
	}
}
