package archive_test

import (
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/transfer/mkvtest"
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

// The start of a file tells its tracks, and where it doesn't, it is read on.
func TestHeaders(t *testing.T) {
	p := newProvider(t, true,
		"ep1.mkv", string(mkvtest.Video(10, "jpn A_FLAC", "por A_AAC"))+string(makePattern(1<<20, 1)),
		"ep2.mkv", string(mkvtest.Video(300<<10, "jpn A_OPUS"))+string(makePattern(1<<20, 2)),
		"ep3.mkv", string(makePattern(1<<20, 3)))
	opts := archive.RemoteInspectOptions{Password: partsPass, RcloneBin: p.bin}
	for _, all := range []bool{true, false} {
		got := map[string]string{}
		err := archive.Headers(t.Context(), p.target, []string{"Show/ep1.mkv", "Show/ep2.mkv", "Show/ep3.mkv", "Show/ep4.mkv"}, opts,
			func(info inspect.VideoInfo) bool { return all && len(info.Video) > 0 },
			func(name string, info inspect.VideoInfo, err error) {
				says := ""
				for _, a := range info.Audio {
					says += a.Language + " " + a.Codec + " " + fmt.Sprint(a.Channels) + ", "
				}
				if err != nil {
					says = "✗"
				}
				got[name] += says
			})
		if want := map[string]string{"Show/ep1.mkv": "jpn FLAC 2, por AAC 2, ", "Show/ep2.mkv": "jpn Opus 2, ", "Show/ep3.mkv": "✗", "Show/ep4.mkv": "✗"}; err != nil || !maps.Equal(got, want) {
			t.Errorf("%q, err %v", got, err)
		}
	}
	p.noneRuns()

	opts.Password = "another"
	if err := archive.Headers(t.Context(), p.target, []string{"Show/ep1.mkv"}, opts, func(inspect.VideoInfo) bool { return true }, func(string, inspect.VideoInfo, error) { t.Error("told of a file that can't be read") }); err == nil {
		t.Error("took another password")
	}
}

// Subtitles with long styles leave tracks after what is read at first. Only their files
// are read again, all together, and only as far as it takes.
func TestHeadersWithLongStyles(t *testing.T) {
	long := []string{"jpn A_FLAC", "eng S_TEXT/ASS 200000", "por S_TEXT/ASS 90000", "por A_AAC"}
	p := newProvider(t, true,
		"ep1.mkv", string(mkvtest.Video(10, long...))+string(makePattern(3<<20, 1)),
		"ep2.mkv", string(mkvtest.Video(20, long...))+string(makePattern(3<<20, 2)),
		"ep3.mkv", string(mkvtest.Video(127<<10, "jpn A_FLAC", "eng S_TEXT/ASS 5000", "por A_AAC"))+string(makePattern(3<<20, 3)),
		"ep4.mkv", string(mkvtest.Video(30, "jpn A_FLAC"))+string(makePattern(3<<20, 4)),
		"ep5.mkv", string(mkvtest.Video(40, "jpn A_FLAC", "eng S_TEXT/ASS 4500000", "por A_AAC"))+string(makePattern(1<<20, 5)))
	read := func(enough func(inspect.VideoInfo) bool, names ...string) map[string]int {
		t.Helper()
		p.asked()
		got := map[string]int{}
		err := archive.Headers(t.Context(), p.target, names, archive.RemoteInspectOptions{Password: partsPass, RcloneBin: p.bin}, enough,
			func(name string, info inspect.VideoInfo, err error) {
				if got[name] = len(info.Audio); name == "Show/ep5.mkv" && info.Missing > 0 {
					got[name] = -1
				}
				if err != nil {
					t.Error(name, err)
				}
			})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	whole := func(info inspect.VideoInfo) bool { return info.Missing == 0 }
	if got, want := read(whole, "Show/ep1.mkv", "Show/ep2.mkv", "Show/ep3.mkv", "Show/ep4.mkv"), map[string]int{"Show/ep1.mkv": 2, "Show/ep2.mkv": 2, "Show/ep3.mkv": 2, "Show/ep4.mkv": 1}; !maps.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	if one := p.ran("serve"); len(one) > 0 {
		t.Errorf("looked into one by one: %q", one)
	}
	if got := read(whole, "Show/ep5.mkv"); got["Show/ep5.mkv"] != -1 || len(p.ran("serve")) == 0 {
		t.Errorf("with more styles than are read at once: %v", got) // which only ffprobe would read, of a whole file
	}
	// Who only wants the picture doesn't wait for more.
	if got := read(func(info inspect.VideoInfo) bool { return len(info.Video) > 0 }, "Show/ep1.mkv"); got["Show/ep1.mkv"] != 1 {
		t.Errorf("for the picture: %v", got)
	}
	p.noneRuns()
}
