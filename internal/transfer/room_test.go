package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/paths"
)

func setRoom(t *testing.T, f func(string) Room) {
	t.Helper()
	old := RoomAt
	RoomAt = f
	t.Cleanup(func() { RoomAt = old })
}

// smallDisk makes dir a disk of size bytes.
func smallDisk(t *testing.T, dir string, size int64) {
	t.Helper()
	setRoom(t, func(string) Room {
		left := size
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				left -= OnDisk(p)
			}
			return nil
		})
		return Room{Bytes: max(0, left)}
	})
}

func writeFile(t *testing.T, file string, size int64) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.WriteFile(file, make([]byte, size), 0o644)); err != nil {
		t.Fatal(err)
	}
}

const kib = 1 << 10

func TestWhatADownloadTakes(t *testing.T) {
	told := new(Shrink) // others came out with 40%, so half of that is certain
	told.Add(100, 40)
	plan := paths.Plan{Items: []paths.PlannedItem{
		{RelPath: "Show", IsDir: true},
		{RelPath: "Show/cover.jpg", IsCover: true, Size: 40 * kib},
		{RelPath: "Show/ep1.mkv", Size: 40 * kib},
		{RelPath: "Show/ep2.mkv", Size: 80 * kib},
		{RelPath: "Show/ep3.mkv", Size: 40 * kib},
		{RelPath: "Show/ep3.ass", Size: 4 * kib},
		{RelPath: "Show/unknown.mkv"},
	}}
	for name, tc := range map[string]struct {
		there map[string]int64
		opts  LocalDownloadOptions
		want  int64
	}{
		"nothing there":     {want: 164 * kib},
		"one there":         {there: map[string]int64{"ep1.mkv": 40 * kib}, want: 124 * kib},
		"one of other size": {there: map[string]int64{"ep3.mkv": 20 * kib}, want: 160 * kib}, // the last one comes once that is gone
		"half of one":       {there: map[string]int64{"ep2.mkv.part": 60 * kib}, want: 104 * kib},
		"all of them again": {
			there: map[string]int64{"ep1.mkv": 40 * kib, "ep2.mkv": 80 * kib, "ep3.mkv": 40 * kib, "ep3.ass": 4 * kib},
			opts:  LocalDownloadOptions{Force: true}, want: 80 * kib},
		"re-encoded":           {opts: LocalDownloadOptions{Reencode: ReencodeOptions{Enabled: true}}, want: 80 * kib},
		"re-encoded over HTTP": {opts: LocalDownloadOptions{Reencode: ReencodeOptions{Enabled: true, HTTPInput: true}}, want: 4 * kib},
		"re-encoded, like others": {
			opts: LocalDownloadOptions{Reencode: ReencodeOptions{Enabled: true, Shrink: told}}, want: (8 + 80 + 16) * kib},
		"re-encoded over HTTP, like others": {
			opts: LocalDownloadOptions{Reencode: ReencodeOptions{Enabled: true, HTTPInput: true, Shrink: told}}, want: (8 + 16 + 8 + 4) * kib},
		"the original is there": {
			there: map[string]int64{"ep2.mkv": 80 * kib},
			opts:  LocalDownloadOptions{Reencode: ReencodeOptions{Enabled: true}}, want: 40 * kib},
	} {
		t.Run(name, func(t *testing.T) {
			tc.opts.DestDir = t.TempDir()
			for f, size := range tc.there {
				writeFile(t, filepath.Join(tc.opts.DestDir, "Show", f), size)
			}
			if got := tc.opts.Needs(plan); got != tc.want {
				t.Errorf("takes %s, want %s", FormatBytes(got), FormatBytes(tc.want))
			}
		})
	}

	// A copy of a file of this device, which may be the very one.
	src := filepath.Join(t.TempDir(), "ep.mkv")
	writeFile(t, src, 40*kib)
	it := paths.PlannedItem{RelPath: "ep.mkv", LocalPath: src, Size: 40 * kib}
	for dest, want := range map[string]int64{t.TempDir(): 40 * kib, filepath.Dir(src): 0} {
		if got := (LocalDownloadOptions{DestDir: dest, Force: true}).Needs(paths.Plan{Items: []paths.PlannedItem{it}}); got != want {
			t.Errorf("a copy takes %d, want %d", got, want)
		}
	}
}

// A file that doesn't fit doesn't keep the smaller ones after it from coming.
func TestWhatFits(t *testing.T) {
	size := func(n int64) Writing { return Writing{Part: "/nothing", Size: n} }
	for _, tc := range []struct {
		room    int64
		fit     string
		leftOut int64
	}{{10, "[3 5 2]", 0}, {6, "[3 2]", 5}, {2, "[2]", 8}, {1, "[]", 10}, {-1, "[3 5 2]", 0}} {
		fit, leftOut := WhatFits([]int64{3, 5, 2}, Room{Bytes: tc.room}, size)
		if fmt.Sprint(fit) != tc.fit || leftOut != tc.leftOut {
			t.Errorf("in %d fit %v, %d left out, want %s and %d", tc.room, fit, leftOut, tc.fit, tc.leftOut)
		}
	}
}

// episodes serves n files of 64 KiB, and notes which were asked for.
func episodes(t *testing.T, n int) (*anitsu.Client, paths.Plan, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Query().Get("path"))
		mu.Unlock()
		w.Header().Set("Content-Length", fmt.Sprint(64*kib))
		_, _ = w.Write(make([]byte, 64*kib))
	}))
	t.Cleanup(srv.Close)
	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}
	var plan paths.Plan
	for i := range n {
		name := fmt.Sprintf("Show/ep%d.mkv", i+1)
		plan.Items = append(plan.Items, paths.PlannedItem{RemotePath: name, RelPath: name, Size: 64 * kib})
	}
	return client, plan, func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := asked
		asked = nil
		return out
	}
}

// whole lists the files under dir, and fails if one isn't 64 KiB long.
func whole(t *testing.T, dir string) (names []string) {
	t.Helper()
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if st, serr := d.Info(); serr != nil || st.Size() != 64*kib {
			t.Errorf("%s was left cut short", p)
		}
		names = append(names, d.Name())
		return nil
	})
	return names
}

func TestDownloadThatDoesNotFit(t *testing.T) {
	client, plan, asked := episodes(t, 4)
	dir := t.TempDir()
	smallDisk(t, dir, 150*kib)
	opts := LocalDownloadOptions{DestDir: dir, Concurrency: 3}
	get := func() (*Tracker, *NoRoomError) {
		t.Helper()
		opts.Tracker = NewTracker("t", nil)
		err := DownloadLocal(t.Context(), client, plan, opts)
		var full *NoRoomError
		if err != nil && !errors.As(err, &full) {
			t.Fatalf("failed with %v", err)
		}
		return opts.Tracker, full
	}

	// Nothing is asked for, and the message has the numbers.
	tr, full := get()
	if full == nil || full.Begun || full.Need != 256*kib || tr.Snapshot().Stage != StageError {
		t.Fatalf("got %+v at stage %v", full, tr.Snapshot().Stage)
	}
	if want := "it doesn't fit in " + dir + ": it takes 256.0 KiB, and there are 150.0 KiB free"; full.Error() != want {
		t.Errorf("says %q, want %q", full, want)
	}
	if got := asked(); len(got) != 0 || len(whole(t, dir)) != 0 {
		t.Errorf("asked for %q", got)
	}

	// What fits comes whole, and what doesn't isn't asked for.
	opts.WhatFits = true
	if _, full = get(); full == nil || !full.Begun || full.Need != 128*kib {
		t.Errorf("got %+v, want 128 KiB left", full)
	}
	if got, names := asked(), whole(t, dir); len(got) != 2 || len(names) != 2 {
		t.Errorf("asked for %q, has %q", got, names)
	}

	// With more room, the others.
	smallDisk(t, dir, 256*kib)
	if tr, full = get(); full != nil || len(asked()) != 2 || len(whole(t, dir)) != 4 || tr.Snapshot().Stage != StageDone {
		t.Errorf("then got %+v with %q", full, whole(t, dir))
	}
}

// Files that replace others only take room meanwhile, so they come one by one
// when there isn't enough for several.
func TestDownloadWaitsForTheRoomOthersLeave(t *testing.T) {
	client, plan, _ := episodes(t, 6)
	dir := t.TempDir()
	for _, it := range plan.Items {
		writeFile(t, filepath.Join(dir, it.RelPath), 60*kib)
	}
	smallDisk(t, dir, 6*60*kib+100*kib)
	if err := DownloadLocal(t.Context(), client, plan, LocalDownloadOptions{DestDir: dir, Concurrency: 6}); err != nil {
		t.Fatal(err)
	}
	if got := whole(t, dir); len(got) != 6 {
		t.Errorf("has %q", got)
	}
}

// Which videos the codec rules keep as they are is known only once each of
// them is looked at: those come whole or not at all too.
func TestDownloadOfKeptVideosThatDoNotFit(t *testing.T) {
	bin, err := ResolveFFmpeg("")
	if err != nil {
		t.Skip("ffmpeg isn't available")
	}
	sample := filepath.Join(t.TempDir(), "ep.mkv")
	if out, err := exec.Command(bin, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=320x240:d=3", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", sample).CombinedOutput(); err != nil {
		t.Skipf("no sample: %v (%s)", err, out)
	}
	data, err := os.ReadFile(sample)
	if err != nil || len(data) < 64*kib {
		t.Fatalf("a sample of %d bytes: %v", len(data), err)
	}
	size := int64(len(data))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "ep.mkv", time.Time{}, bytes.NewReader(data))
	}))
	t.Cleanup(srv.Close)
	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		local, httpInput bool
	}{"read from the site": {httpInput: true}, "downloaded first": {}, "of this device": {local: true}} {
		for _, whatFits := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, what fits: %t", name, whatFits), func(t *testing.T) {
				var plan paths.Plan
				for _, ep := range []string{"ep1", "ep2", "ep3"} {
					it := paths.PlannedItem{RemotePath: ep + ".mkv", RelPath: "Show/" + ep + "/ep.mkv", Size: size}
					if tc.local {
						it.RemotePath, it.LocalPath = "", sample
					}
					plan.Items = append(plan.Items, it)
				}
				dir := t.TempDir()
				smallDisk(t, dir, size*5/2)
				err := DownloadLocal(t.Context(), client, plan, LocalDownloadOptions{
					DestDir: dir, WhatFits: whatFits,
					Reencode: ReencodeOptions{Enabled: true, HTTPInput: tc.httpInput, SkipCodecs: []string{"h264"}, VideoCodec: "libx265"},
				})
				var full *NoRoomError
				if !errors.As(err, &full) || !full.Begun || full.Need != size {
					t.Errorf("got %v, want that %d bytes don't fit", err, size)
				}
				got, _ := filepath.Glob(filepath.Join(dir, "Show", "*", "*"))
				if folders, _ := os.ReadDir(filepath.Join(dir, "Show")); len(got) != 2 || len(folders) != 2 {
					t.Errorf("has %q in %d folders", got, len(folders))
				}
				for _, p := range got {
					if b, err := os.ReadFile(p); err != nil || !bytes.Equal(b, data) {
						t.Errorf("%s isn't the original: %d bytes, %v", p, len(b), err)
					}
				}
			})
		}
	}
}

// Something else may fill the disk after the start.
func TestDownloadStopsWhenTheDiskFillsUp(t *testing.T) {
	client, plan, asked := episodes(t, 5)
	dir := t.TempDir()
	setRoom(t, func(string) Room {
		if _, err := os.Stat(filepath.Join(dir, "Show", "ep2.mkv")); err == nil {
			return Room{Bytes: 10 * kib}
		}
		return Room{Bytes: 1 << 30}
	})
	err := DownloadLocal(t.Context(), client, plan, LocalDownloadOptions{DestDir: dir, Concurrency: 1})
	var full *NoRoomError
	if !errors.As(err, &full) || !full.Begun || full.Need != 192*kib {
		t.Fatalf("got %v", err)
	}
	if want := "it doesn't fit in " + dir + " any more: 192.0 KiB are missing, and there are 10.0 KiB free. What is complete already stays"; err.Error() != want {
		t.Errorf("says %q, want %q", err, want)
	}
	if got := asked(); len(got) != 2 || len(whole(t, dir)) != 2 {
		t.Errorf("asked for %q", got)
	}
}

func TestADiskThatDoesNotTellIsTrusted(t *testing.T) {
	client, plan, _ := episodes(t, 2)
	setRoom(t, func(string) Room { return Room{Bytes: -1} })
	dir := t.TempDir()
	if err := DownloadLocal(t.Context(), client, plan, LocalDownloadOptions{DestDir: dir}); err != nil || len(whole(t, dir)) != 2 {
		t.Errorf("got %v", err)
	}
	for _, gone := range []string{filepath.Join(dir, "a", "b", "c"), dir} {
		if r, _ := diskRoom(gone); r.Bytes <= 0 {
			t.Errorf("%s: %v", gone, r)
		}
	}
}

// How large a re-encode gets isn't known: it ends before it takes what has to
// be left to Windows.
func TestReencodeSparesTheWindowsDrive(t *testing.T) {
	for _, tc := range []struct {
		room Room
		want bool
	}{
		{Room{Bytes: 511 << 20, Host: "C:"}, true},
		{Room{Bytes: 513 << 20, Host: "C:"}, false},
		{Room{Bytes: 1 << 20}, false},
		{Room{Bytes: -1}, false},
	} {
		if tc.room.Scarce() != tc.want {
			t.Errorf("%v: scarce is %t", tc.room, !tc.want)
		}
	}

	bin, err := ResolveFFmpeg("")
	if err != nil {
		t.Skip("ffmpeg isn't available")
	}
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "ep.mkv"), filepath.Join(dir, "new.mkv")
	if out, err := exec.Command(bin, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=320x240:d=60", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", src).CombinedOutput(); err != nil {
		t.Skipf("no sample: %v (%s)", err, out)
	}
	setRoom(t, func(string) Room { return Room{Bytes: 100 << 20, Host: "C:", HostFree: 400 << 20} })
	err = ReencodeFile(t.Context(), src, dst, ReencodeOptions{Enabled: true, VideoCodec: "libx265", Preset: "slow"}, nil, "ep.mkv")
	want := "ffmpeg (ep.mkv): no disk space in " + dir + " (only 100.0 MiB fit (Linux's disk is on Windows' C:, with 400.0 MiB free, minus a reserve)): no space left on device"
	if err == nil || err.Error() != want || !IsNoSpaceError(err) {
		t.Errorf("got %v, want %s", err, want)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Errorf("left what it had written: %v", err)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { return len(p), nil }

func TestStreamStopsOnceTheRestDoesNotFit(t *testing.T) {
	const size = 1 << 20
	looks, room := 0, int64(size)
	setRoom(t, func(string) Room { looks++; return Room{Bytes: room} })
	read := func(after int64) (int64, error) {
		looks, room = 0, size
		r := RoomReader(io.LimitReader(zeros{}, size), "/d", size)
		n, err := io.CopyN(io.Discard, r, after)
		if err != nil {
			t.Fatal(err)
		}
		room = 100 * kib
		m, err := io.Copy(io.Discard, r)
		return n + m, err
	}
	n, err := read(size / 2)
	var full *NoRoomError
	if !errors.As(err, &full) || !full.Begun || full.Need != size-n || n > size*3/4 {
		t.Errorf("read %d of %d: %v", n, size, err)
	}
	if n, err := read(size - 90*kib); err != nil || n != size || looks > 8 {
		t.Errorf("read %d of %d after %d looks: %v", n, size, looks, err)
	}
}

func TestRoomIsWaitedForUntilCancelled(t *testing.T) {
	setRoom(t, func(string) Room { return Room{Bytes: 100} })
	g := roomGate{dir: "/d"}
	if err := g.enter(t.Context(), "a", Writing{Part: "/d/a.part", Size: 80}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := g.enter(ctx, "b", Writing{Part: "/d/b.part", Size: 80}); !errors.Is(err, context.Canceled) {
		t.Errorf("a second one got %v", err)
	}
	if err := g.enter(t.Context(), "a", Writing{Part: "/d/a2.part", Size: 90}); err != nil {
		t.Errorf("another file of the first: %v", err)
	}
	g.leave("a")
	if err := g.enter(t.Context(), "b", Writing{Part: "/d/b.part", Size: 80}); err != nil {
		t.Errorf("after the first left: %v", err)
	}
	if err := (&roomGate{}).enter(t.Context(), "c", Writing{Part: "/d/c.part", Size: 101}); err == nil || !strings.Contains(err.Error(), "doesn't fit") {
		t.Errorf("one that never fits got %v", err)
	}
}
