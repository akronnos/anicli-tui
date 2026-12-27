package archive_test

import (
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
)

// Of each file only how it begins is asked for, with one rclone for all.
func TestHeads(t *testing.T) {
	big, other := string(makePattern(3<<20, 1)), string(makePattern(2<<20, 2))
	p := newProvider(t, true, "ep1.mkv", big, "tiny.mkv", "abc", "none.mkv", "")
	writeContainer(t, filepath.Join(p.dir, "Letra S", "Show.part2.tar.enc"), "ep2.mkv", other)
	opts := archive.PeekOptions{Password: partsPass, RcloneBin: p.bin, Once: true}
	const n = 128 << 10
	want := map[string]string{"Show/ep1.mkv": big[:n], "Show/tiny.mkv": "abc", "Show/none.mkv": "", "/show/EP2.mkv": other[:n], "Show/gone.mkv": "!"}
	var names []string
	for name := range want {
		names = append(names, name)
	}
	told := 0
	read := func(name string, head []byte, err error) {
		told++
		if w := want[name]; (w == "!") != (err != nil) || err == nil && string(head) != w {
			t.Errorf("%s: %d bytes, err %v", name, len(head), err)
		}
	}
	if err := archive.Heads(t.Context(), p.target, names, n, opts, read); err != nil || told != len(want) {
		t.Fatalf("told of %d, err %v", told, err)
	}
	var bytes int64
	for _, r := range p.asked() {
		from, to, _ := strings.Cut(r, "-")
		a, _ := strconv.ParseInt(from, 10, 64)
		b, err := strconv.ParseInt(to, 10, 64)
		if err != nil {
			t.Errorf("asked for %q, without an end", r)
		}
		bytes += b - a + 1
	}
	if bytes > 1<<20 {
		t.Errorf("asked for %d KiB to read two starts of 128", bytes>>10)
	}
	p.noneRuns()

	opts.Password = "another"
	if err := archive.Heads(t.Context(), p.target, names, n, opts, func(string, []byte, error) { t.Error("told of a file that can't be read") }); err == nil {
		t.Error("took another password")
	}
}

// What happens to one file isn't the others' business.
func TestHeadsOfWhatFails(t *testing.T) {
	p := newProvider(t, true, "ep1.mkv", string(makePattern(3<<20, 1)), "ep2.mkv", string(makePattern(3<<20, 2)))
	c := p.open(archive.PlaybackOptions{})
	bad := c.Entries("Show/ep2.mkv")[0].DataOffset
	p.answers(func(w http.ResponseWriter, start, end int64) bool {
		if start < bad || start > bad+1024 {
			return false
		}
		w.WriteHeader(http.StatusForbidden)
		return true
	})
	got := map[string]bool{}
	if err := archive.Heads(t.Context(), p.target, []string{"Show/ep1.mkv", "Show/ep2.mkv"}, 4096, archive.PeekOptions{Password: partsPass, RcloneBin: p.bin, Once: true}, func(name string, head []byte, err error) {
		got[name] = err == nil && len(head) == 4096
	}); err != nil || !got["Show/ep1.mkv"] || got["Show/ep2.mkv"] || len(got) != 2 {
		t.Errorf("%v, err %v", got, err)
	}
}
