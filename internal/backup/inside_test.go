package backup

import (
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
)

func TestInside(t *testing.T) {
	entries := func(paths ...string) (out []crypto.TarEntryMeta) {
		for _, p := range paths {
			out = append(out, crypto.TarEntryMeta{Path: p, Size: int64(len(p) - strings.LastIndex(p, "/"))})
		}
		return out
	}
	known := func(target string, paths ...string) Container {
		c := Container{Target: target}
		for _, e := range entries(paths...) {
			c.Files = append(c.Files, File{Path: e.Path, Size: e.Size})
		}
		return c
	}
	idx := &archive.ArchiveIndex{Target: "gd:Show.tar.enc", Entries: entries("Show/S1/ep1.mkv", "Show/S1/ep2.mkv", "Show/Copy/ep2.mkv", "Show/ep3.mkv", "Show/1.mp3")}
	all := []Container{known("gd:Show.tar.enc", "Show/S1/ep1.mkv", "Show/ep3.mkv"), known("gd:Other.tar.enc", "Other/EP3.mkv")}
	for _, c := range []struct {
		gone  []crypto.TarEntryMeta
		all   []Container
		says  string
		loses bool
	}{
		{entries("Show/1.mp3"), all, "", false},
		{entries("Show/S1/ep1.mkv"), all, "✗ This video is nowhere else in the backup.", true},
		{entries("Show/S1/ep1.mkv"), nil, "? The backup wasn't read yet", true},
		{entries("Show/S1/ep2.mkv"), nil, "✓ The backup has this video somewhere else too.", false}, // in the container itself
		{entries("Show/S1/ep2.mkv", "Show/Copy/ep2.mkv"), all, "✗ These videos are nowhere else in the backup.", true},
		{entries("Show/ep3.mkv"), all, "✓ The backup has this video somewhere else too.", false},
		{entries("Show/S1/ep2.mkv", "Show/ep3.mkv"), all, "✓ The backup has these videos somewhere else too.", false},
		{entries("Show/S1/ep1.mkv", "Show/ep3.mkv"), all, "✗ 1 of the 2 videos are nowhere else in the backup.", true},
	} {
		if says, loses := inside(idx, c.gone, c.all); !strings.HasPrefix(says, c.says) || c.says == "" && says != "" || loses != c.loses {
			t.Errorf("%v: %q, %v", c.gone, says, loses)
		}
	}
}
