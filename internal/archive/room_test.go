package archive_test

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

func setRoom(t *testing.T, f func(string) transfer.Room) {
	t.Helper()
	old := transfer.RoomAt
	transfer.RoomAt = f
	t.Cleanup(func() { transfer.RoomAt = old })
}

// smallDisk makes dir a disk of size bytes.
func smallDisk(t *testing.T, dir string, size int64) {
	t.Helper()
	setRoom(t, func(string) transfer.Room {
		left := size
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				left -= transfer.OnDisk(p)
			}
			return nil
		})
		return transfer.Room{Bytes: max(0, left)}
	})
}

func episode(seed byte) string { return string(makePattern(1<<20, seed)) }

func names(tree map[string]string) string {
	return strings.Join(slices.Sorted(maps.Keys(tree)), " ")
}

// noRoom fails unless err is that need bytes don't fit in dir.
func noRoom(t *testing.T, err error, dir string, need int64, begun bool) {
	t.Helper()
	var full *transfer.NoRoomError
	if !errors.As(err, &full) || full.Dir != dir || full.Need != need || full.Begun != begun {
		t.Errorf("got %v (%+v), want %d bytes that don't fit in %s, begun: %t", err, full, need, dir, begun)
	}
}

func TestRestoreThatDoesNotFit(t *testing.T) {
	for _, indexed := range []bool{true, false} {
		t.Run(fmt.Sprintf("indexed=%t", indexed), func(t *testing.T) {
			p := newProvider(t, indexed, "ep1.mkv", episode(1), "ep2.mkv", episode(2), "ep3.mkv", episode(3))
			dest := t.TempDir()
			smallDisk(t, dest, 2500<<10)

			// It isn't begun.
			_, err := p.restore(dest, nil)
			noRoom(t, err, dest, 3<<20, false)
			for _, a := range p.asked() {
				var start, end int64
				if _, err := fmt.Sscanf(a, "%d-%d", &start, &end); err == nil && end-start > 200<<10 {
					t.Errorf("asked for %s of it", a)
				}
			}
			if got := readTree(t, dest); len(got) != 0 {
				t.Errorf("restored %s", names(got))
			}

			// Those that fit.
			whatFits := func(o *archive.RestoreOptions) { o.WhatFits = true }
			tracker := transfer.NewTracker("t", nil)
			res, err := p.restore(dest, func(o *archive.RestoreOptions) { o.WhatFits, o.Tracker = true, tracker })
			noRoom(t, err, dest, 1<<20, true)
			if snap := tracker.Snapshot(); res.Files != 2 || snap.Stage != transfer.StageError || snap.DoneFiles != 2 || snap.TotalFiles != 3 {
				t.Errorf("restored %+v, and tells %+v", res, snap)
			}
			if got := readTree(t, dest); len(got) != 2 || got["Show/ep1.mkv"] != episode(1) || got["Show/ep2.mkv"] != episode(2) {
				t.Errorf("restored %s", names(got))
			}

			// What is there takes nothing more.
			smallDisk(t, dest, 3200<<10)
			if res := p.mustRestore(dest, nil); res.Files != 1 || res.Skipped != 2 {
				t.Errorf("then restored %+v", res)
			}
			if res := p.mustRestore(dest, whatFits); res.Files != 0 || res.Skipped != 3 {
				t.Errorf("again: %+v", res)
			}

			// Nor do files that replace those, but for the one on the way.
			smallDisk(t, dest, 3500<<10)
			_, err = p.restore(dest, func(o *archive.RestoreOptions) { o.Force = true })
			noRoom(t, err, dest, 1<<20, false)
			smallDisk(t, dest, 4200<<10)
			if res := p.mustRestore(dest, func(o *archive.RestoreOptions) { o.Force = true }); res.Files != 3 {
				t.Errorf("by force: %+v", res)
			}

			// Not even one.
			small := t.TempDir()
			smallDisk(t, small, 900<<10)
			_, err = p.restore(small, whatFits)
			noRoom(t, err, small, 3<<20, false)

			// One on its own.
			smallDisk(t, small, 1100<<10)
			pick := func(o *archive.RestoreOptions) { o.SelectPaths = []string{"Show/ep2.mkv"} }
			if res := p.mustRestore(small, pick); res.Files != 1 {
				t.Errorf("one of them: %+v", res)
			}
		})
	}
}

// Which videos the codec rules keep as they are is known only once each of
// them is looked at. They count then.
func TestRestoreOfKeptVideosThatDoNotFit(t *testing.T) {
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg indisponível")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	sample := filepath.Join(t.TempDir(), "ep.mkv")
	if out, err := exec.Command(bin, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=320x240:d=3", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", sample).CombinedOutput(); err != nil {
		t.Skipf("sem amostra: %v (%s)", err, out)
	}
	b, err := os.ReadFile(sample)
	if err != nil || len(b) < 64<<10 {
		t.Fatalf("a sample of %d bytes: %v", len(b), err)
	}
	video, subs := string(b), strings.Repeat("legenda ", 100)
	size, end := int64(len(video)), int64(len(subs))
	file := filepath.Join(t.TempDir(), "Show.tar.enc")
	writeContainer(t, file, "ep1.mkv", video, "ep2.mkv", video, "ep3.mkv", video, "ep3.ass", subs)
	withArt := filepath.Join(t.TempDir(), "Show.tar.enc")
	writeContainer(t, withArt, "arte.zip", video+video+video, "ep1.mkv", video, "ep2.mkv", video, "ep3.mkv", video)

	for i, tc := range []struct {
		file                string
		httpInput, whatFits bool
		need                int64
		files               string
	}{
		{file, true, false, 3*size + end, ""}, // refused as soon as that is known
		{file, true, true, size, "Show/ep1.mkv Show/ep2.mkv Show/ep3.ass"},
		{file, false, false, size + end, "Show/ep1.mkv Show/ep2.mkv"}, // only once it is unpacked
		{withArt, true, false, 3 * size, ""},
		{withArt, true, true, 4 * size, "Show/ep1.mkv Show/ep2.mkv"},
	} {
		t.Run(fmt.Sprint(i+1), func(t *testing.T) {
			dest := t.TempDir()
			smallDisk(t, dest, size*5/2)
			res, err := archive.Restore(t.Context(), tc.file, archive.RestoreOptions{
				DestDir: dest, Password: partsPass, WhatFits: tc.whatFits,
				Reencode: transfer.ReencodeOptions{Enabled: true, HTTPInput: tc.httpInput, SkipCodecs: []string{"h264"}, VideoCodec: "libx265"},
			})
			noRoom(t, err, dest, tc.need, tc.files != "")
			got := readTree(t, dest)
			if names(got) != tc.files || tc.whatFits && res.Files != len(got) {
				t.Errorf("has %q, and tells %+v", names(got), res)
			}
			for name, data := range got {
				if data != video && data != subs {
					t.Errorf("%s has %d bytes", name, len(data))
				}
			}
		})
	}
}

// Something else may fill the disk after the start: what is whole stays.
func TestRestoreStopsWhenTheDiskFillsUp(t *testing.T) {
	for _, indexed := range []bool{true, false} {
		t.Run(fmt.Sprintf("indexed=%t", indexed), func(t *testing.T) {
			p := newProvider(t, indexed, "ep1.mkv", episode(1), "ep2.mkv", episode(2), "ep3.mkv", episode(3), "ep4.mkv", episode(4))
			dest := t.TempDir()
			setRoom(t, func(string) transfer.Room {
				if _, err := os.Stat(filepath.Join(dest, "Show", "ep2.mkv")); err == nil {
					return transfer.Room{Bytes: 100 << 10}
				}
				return transfer.Room{Bytes: 1 << 40}
			})
			_, err := p.restore(dest, nil)
			var full *transfer.NoRoomError
			if !errors.As(err, &full) || !full.Begun || full.Need > 2<<20 || full.Need < 1<<20 || err.Error() != full.Error() {
				t.Fatalf("got %v", err)
			}
			got := readTree(t, dest)
			if got["Show/ep1.mkv"] != episode(1) || got["Show/ep2.mkv"] != episode(2) || len(got) != 2 {
				t.Errorf("left %s", names(got))
			}
		})
	}
}

// A download is refused for all that it brings, not for each of its parts.
func TestMixedDownloadThatDoesNotFit(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	from := t.TempDir()
	var targets []string
	cache := map[string]*archive.ArchiveIndex{}
	for i, name := range []string{"A.tar.enc", "B.tar.enc", "Grande.tar.enc"} {
		file := filepath.Join(from, name)
		data := episode(byte(i))
		if i == 2 {
			data += data + data
		}
		writeContainer(t, file, fmt.Sprintf("ep%d.mkv", i+1), data)
		idx, err := archive.Peek(t.Context(), file, archive.PeekOptions{Password: partsPass})
		if err != nil {
			t.Fatal(err)
		}
		cache[file] = idx
		targets = append(targets, paths.FormatRemotePartialTarget(file, ""))
	}
	large := targets[2]
	targets = targets[:2]
	extra := filepath.Join(from, "extra.mkv")
	if err := os.WriteFile(extra, []byte(episode(7)), 0o644); err != nil {
		t.Fatal(err)
	}
	withExtra := append(slices.Clone(targets), paths.FormatLocalTarget(extra))
	largeFirst := append([]string{large}, withExtra...)
	elsewhere := []string{large + " => Outro", targets[0] + " => Aqui"}

	for _, tc := range []struct {
		what     string
		targets  []string
		size     int64
		whatFits bool
		need     int64 // that doesn't fit, 0 if all does
		begun    bool
		files    int
	}{
		{"two containers", targets, 1500 << 10, false, 2 << 20, false, 0},
		{"two containers that fit", targets, 2100 << 10, false, 0, false, 2},
		{"a file besides", withExtra, 2500 << 10, false, 3 << 20, false, 0},
		{"a file besides that fits", withExtra, 3200 << 10, false, 0, false, 3},
		{"what fits of two", targets, 1500 << 10, true, 1 << 20, true, 1},
		{"what fits with a file besides", withExtra, 2500 << 10, true, 1 << 20, true, 2},
		{"what fits after one that doesn't", largeFirst[:3], 2500 << 10, true, 3 << 20, true, 2},
		{"what fits of all kinds", largeFirst, 2500 << 10, true, 4 << 20, true, 2},
		{"what fits when only a file does", []string{large, withExtra[2]}, 2500 << 10, true, 3 << 20, true, 1},
		{"what fits in folders of other names", elsewhere, 2500 << 10, true, 3 << 20, true, 1},
		{"what fits when nothing does", []string{large}, 2500 << 10, true, 3 << 20, false, 0},
	} {
		dest := t.TempDir()
		smallDisk(t, dest, tc.size)
		tracker := transfer.NewTracker("t", nil)
		err := archive.DownloadMixed(t.Context(), nil, tc.targets, archive.MixedDownloadOptions{
			DestDir: dest, RemotePassword: partsPass, IndexCache: cache, WhatFits: tc.whatFits, Tracker: tracker,
		})
		stage := transfer.StageDone
		switch {
		case tc.need > 0:
			t.Log(tc.what)
			noRoom(t, err, dest, tc.need, tc.begun)
			stage = transfer.StageError
		case err != nil:
			t.Errorf("%s: %v", tc.what, err)
		}
		if snap := tracker.Snapshot(); snap.Stage != stage || err != nil && snap.Message != err.Error() {
			t.Errorf("%s: ended in %v with %q", tc.what, snap.Stage, snap.Message)
		}
		got := readTree(t, dest)
		for name, data := range got {
			if len(data) != 1<<20 {
				t.Errorf("%s: %s has %d bytes", tc.what, name, len(data))
			}
		}
		if len(got) != tc.files {
			t.Errorf("%s: got %s", tc.what, names(got))
		}
	}
}

// A container that goes to a folder of another name is restored beside it
// first. What fits still arrives, and the error is about the destination.
func TestWhatFitsOfAContainerPutElsewhere(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	file := filepath.Join(t.TempDir(), "Show.tar.enc")
	writeContainer(t, file, "ep1.mkv", episode(1), "ep2.mkv", episode(2))
	target := paths.FormatRemotePartialTarget(file, "") + " => Outro/Nome"
	dest := t.TempDir()
	smallDisk(t, dest, 1500<<10)
	opts := archive.MixedDownloadOptions{DestDir: dest, RemotePassword: partsPass}
	noRoom(t, archive.DownloadMixed(t.Context(), nil, []string{target}, opts), dest, 2<<20, false)
	if left, _ := os.ReadDir(dest); len(left) != 0 {
		t.Errorf("left %v", left)
	}
	opts.WhatFits = true
	noRoom(t, archive.DownloadMixed(t.Context(), nil, []string{target}, opts), dest, 1<<20, true)
	if got := readTree(t, dest); len(got) != 1 || !strings.HasPrefix(names(got), "Outro/Nome/") {
		t.Errorf("got %s", names(got))
	}
}

func TestFitOfARestore(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	file := filepath.Join(t.TempDir(), "Show.tar.enc")
	writeContainer(t, file, "ep1.mkv", "antigo", "ep2.mkv", episode(2), "ep1.mkv", episode(1), "ep3.mkv", episode(3), "vazio.txt", "")
	idx, err := archive.Peek(t.Context(), file, archive.PeekOptions{Password: partsPass})
	if err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	before := fmt.Sprint(idx.Entries)
	for _, tc := range []struct {
		opts       archive.RestoreOptions
		room       int64
		need       int64
		files, fit int
	}{
		{archive.RestoreOptions{}, 2 << 20, 3 << 20, 3, 2},
		{archive.RestoreOptions{}, -1, 3 << 20, 3, 3},
		{archive.RestoreOptions{SelectPaths: []string{"Show/ep3.mkv"}}, 1 << 20, 1 << 20, 1, 1},
		{archive.RestoreOptions{SelectPaths: []string{"Show/ep3.mkv"}}, 100, 1 << 20, 1, 0},
	} {
		tc.opts.DestDir = dest
		need, files, fit := idx.Fit(tc.opts, transfer.Room{Bytes: tc.room})
		if need != tc.need || files != tc.files || fit != tc.fit {
			t.Errorf("%+v in %d: takes %d, %d of %d files fit", tc.opts, tc.room, need, fit, files)
		}
	}
	if fmt.Sprint(idx.Entries) != before {
		t.Error("the index was changed")
	}
	for name, data := range map[string]string{"ep1.mkv": episode(1), "ep2.mkv": "outro"} {
		if err := errors.Join(os.MkdirAll(filepath.Join(dest, "Show"), 0o755), os.WriteFile(filepath.Join(dest, "Show", name), []byte(data), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	if need, files, fit := idx.Fit(archive.RestoreOptions{DestDir: dest}, transfer.Room{Bytes: 1 << 21}); need != 2<<20-4096 || files != 2 || fit != 2 {
		t.Errorf("with one there: takes %d, %d of %d files fit", need, fit, files)
	}
}
