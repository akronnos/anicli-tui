package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/paths"
)

const (
	mib = 1 << 20
	gib = 1 << 30
)

func TestShrink(t *testing.T) {
	var none *Shrink
	none.Add(100, 50)
	s := new(Shrink)
	if none.Expect(1000) != 0 || none.Least(1000) != 0 || s.Expect(1000) != 0 {
		t.Error("it guesses without anything to go by")
	}
	s.Add(100, 50)
	s.Add(300, 50)
	s.Add(0, 50) // of a source that doesn't tell
	s.Add(50, 0)
	if e, l := s.Expect(1000), s.Least(1000); e != 250 || l != 125 {
		t.Errorf("expects %d and at least %d, want 250 and 125", e, l)
	}
}

// batchOf has n files to make of videos of 1 GiB, after some that were made.
func batchOf(b Batch, n int, m Making, made ...int64) *Batch {
	m.Of = gib
	b.Dir = "/disk/anicli-1"
	b.todo = slices.Repeat([]Making{m}, n+len(made))
	for _, size := range made {
		b.Now(size/2, 0.5) // on the way
		b.Made(size)
	}
	return &b
}

func TestWhatABatchTakes(t *testing.T) {
	const tempRemote = "temp_remote (--temp-remote) keeps the finished ones on the remote, and "
	raw := Making{Beside: gib}
	torrent := Making{Beside: gib, Stays: true, There: func() int64 { return gib / 4 }}
	for _, tc := range []struct {
		name  string
		batch *Batch
		// The least room without a warning, and without an error.
		quiet, enough int64
		says          string // with 1 KiB free
	}{
		{"nothing tells yet", batchOf(Batch{}, 12, Making{}), 64 * mib, 64 * mib,
			"the re-encode takes at least 64.0 MiB of temporary files in /disk, and there are 1.0 KiB free; temp_dir (--temp-dir) changes the disk"},
		{"downloaded first", batchOf(Batch{}, 12, raw), 1088 * mib, 1088 * mib,
			"the re-encode takes at least 1.1 GiB of temporary files in /disk, and there are 1.0 KiB free; temp_dir (--temp-dir) changes the disk"},
		{"torrents", batchOf(Batch{}, 4, torrent), 3*gib + 64*mib, 3*gib + 64*mib,
			"the re-encode takes at least 3.1 GiB of temporary files in /disk, and there are 1.0 KiB free; temp_dir (--temp-dir) changes the disk"},
		{"after two", batchOf(Batch{}, 10, Making{}, 256*mib, 768*mib), 5*gib + gib/4, 5 * gib / 2,
			"the re-encode still takes about 5.0 GiB of temporary files in /disk, and there are 1.0 KiB free; " + tempRemote + "temp_dir (--temp-dir) changes the disk"},
		{"after two, downloaded first", batchOf(Batch{}, 10, raw, 256*mib, 768*mib), 6*gib + gib/4, 7 * gib / 2,
			"the re-encode still takes about 6.0 GiB of temporary files in /disk, and there are 1.0 KiB free; " + tempRemote + "temp_dir (--temp-dir) changes the disk"},
		{"after two, on temp_remote", batchOf(Batch{Moved: true}, 10, Making{}, 256*mib, 768*mib), 5376 * mib / 10, 256 * mib,
			"the re-encode still takes about 512.0 MiB of temporary files in /disk, and there are 1.0 KiB free; temp_dir (--temp-dir) changes the disk"},
		{"merges", batchOf(Batch{Merge: true}, 4, Making{}), 4*gib + gib/5, 2 * gib,
			"the merge takes about 4.0 GiB of temporary files in /disk, and there are 1.0 KiB free; " + tempRemote + "temp_dir (--temp-dir) changes the disk"},
		{"merges, after one", batchOf(Batch{Merge: true}, 4, Making{}, gib/2), 2*gib + gib/10, 9 * gib / 5,
			"the merge still takes about 2.0 GiB of temporary files in /disk, and there are 1.0 KiB free; " + tempRemote + "temp_dir (--temp-dir) changes the disk"},
		{"merges of torrents", batchOf(Batch{Merge: true}, 2, Making{Beside: gib, Stays: true}), 4*gib + gib/10, gib,
			"the merge takes about 4.0 GiB of temporary files in /disk, and there are 1.0 KiB free; " + tempRemote + "temp_dir (--temp-dir) changes the disk"},
		{"merges that stay", batchOf(Batch{Merge: true, Final: true}, 2, Making{}), 2*gib + gib/10, gib,
			"the merge takes about 2.0 GiB in /disk/anicli-1, and there are 1.0 KiB free"},
	} {
		check := func(free int64) (string, error) { return tc.batch.CheckIn(Room{Bytes: free}) }
		if warning, err := check(tc.quiet + mib); warning != "" || err != nil {
			t.Errorf("%s: with %s, says %q and %v", tc.name, FormatBytes(tc.quiet), warning, err)
		}
		if tc.quiet > tc.enough {
			for _, free := range []int64{tc.quiet - mib, tc.enough + mib} {
				if warning, err := check(free); !strings.HasPrefix(warning, "maybe it doesn't fit: "+strings.Split(tc.says, ", and there are ")[0]) || err != nil {
					t.Errorf("%s: with %s, warns %q and says %v", tc.name, FormatBytes(free), warning, err)
				}
			}
		}
		for _, free := range []int64{tc.enough - mib, kib} {
			warning, err := check(free)
			if warning != "" || !errors.Is(err, syscall.ENOSPC) {
				t.Errorf("%s: with %s, warns %q and says %v", tc.name, FormatBytes(free), warning, err)
			} else if free == kib && err.Error() != "it doesn't fit: "+tc.says {
				t.Errorf("%s: says\n%v, want\nit doesn't fit: %s", tc.name, err, tc.says)
			}
		}
		if warning, err := check(-1); warning != "" || err != nil {
			t.Errorf("%s: a disk that doesn't tell gets %q and %v", tc.name, warning, err)
		}
	}
}

// The start of an episode says little about its size, unless others are there.
func TestBatchGoesByWhatIsThere(t *testing.T) {
	b := batchOf(Batch{}, 4, Making{})
	for _, tc := range []struct {
		size  int64
		share float64
		want  int64
	}{{100 * mib, 0.1, 0}, {256 * mib, 0.25, 4 * gib}, {256 * mib, 0.5, 2 * gib}} {
		b.Now(tc.size, tc.share)
		if _, made := b.Need(); max(made, 0) != max(tc.want, 100*mib) {
			t.Errorf("at %.2f it expects %s, want %s", tc.share, FormatBytes(made), FormatBytes(tc.want))
		}
	}
	b.Made(512 * mib)
	b.Now(100*mib, 0.1)
	if got := b.Expect(); got < 550*mib || got > 560*mib { // 612 MiB of 1.1 GiB
		t.Errorf("then it expects %s for the next", FormatBytes(got))
	}
	b.Now(0, 0)
	b.Next().Beside, b.Next().There = gib, func() int64 { return gib / 4 }
	// 0.75 GiB of the original, 0.5 of it made, then that goes: two more need less.
	if n, _ := b.Need(); n != 5*gib/4 {
		t.Errorf("with an original on its way, it wants %s", FormatBytes(n))
	}
	b.Next().There = func() int64 { return gib }
	if n, _ := b.Need(); n != gib/2 {
		t.Errorf("with the original there, it wants %s", FormatBytes(n))
	}
	b.Leave()
	if _, made := b.Need(); made != 3*gib/2 || b.AsIs != gib {
		t.Errorf("with one left out, it expects %s and %s", FormatBytes(made), FormatBytes(b.AsIs))
	}
	b.Made(0)
	b.Made(0)
	if n, made := b.Need(); n != 0 || made != 512*mib || b.Expect() != 0 {
		t.Errorf("once done, it still wants %d", n)
	}
	b.Next().Beside = kib // one more than it was told of
	if n, _ := b.Need(); n != kib {
		t.Errorf("then it wants %d", n)
	}
	b.Made(gib)
}

func TestBatchAsksTheRemotes(t *testing.T) {
	var got []Load
	free := int64(10 * gib)
	fits := func(l Load) string {
		got = append(got, l)
		if l.Made+l.AsIs > free {
			return "on x: " + FormatBytes(l.Made+l.AsIs)
		}
		return ""
	}
	room := Room{Bytes: 100 * gib}

	// Nothing tells yet how large they get.
	b := batchOf(Batch{Fits: fits, AsIs: gib}, 4, Making{})
	if w, err := b.CheckIn(room); w != "" || err != nil || got[0] != (Load{AsIs: gib, More: true}) {
		t.Errorf("says %q and %v, asked %+v", w, err, got[0])
	}
	free = gib / 2
	if _, err := b.CheckIn(room); err == nil || err.Error() != "it doesn't fit on x: 1.0 GiB" || !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("without room for the rest, says %v", err)
	}

	// Once one is there.
	b = batchOf(Batch{Fits: fits, AsIs: gib, Moved: true, More: true}, 4, Making{}, gib/2)
	got, free = nil, 10*gib
	if w, err := b.CheckIn(room); w != "" || err != nil || !slices.Contains(got, Load{Made: 5*gib/2 - gib, Staged: gib / 2, AsIs: gib, More: true}) {
		t.Errorf("says %q and %v, asked %+v", w, err, got)
	}
	free = 3 * gib // of 3.5
	if w, err := b.CheckIn(room); w != "maybe it doesn't fit on x: 3.6 GiB" || err != nil {
		t.Errorf("says %q and %v", w, err)
	}
	free = 2 * gib
	if w, err := b.CheckIn(room); w != "" || err == nil || err.Error() != "it doesn't fit on x: 3.5 GiB" {
		t.Errorf("says %q and %v", w, err)
	}
	// The disk comes first.
	if _, err := b.CheckIn(Room{Bytes: kib}); err == nil || !strings.Contains(err.Error(), "the re-encode still takes") {
		t.Errorf("says %v", err)
	}
}

// encoder is a made-up ffmpeg, with its ffprobe. It takes any file for a video
// of 100 s in H.264, and makes one of size bytes of it, 10 s at a time.
func encoder(t *testing.T, size int64) string {
	t.Helper()
	dir := t.TempDir()
	ffmpeg := fmt.Sprintf(`#!/bin/sh
echo run >> "$(dirname "$0")/runs"
for out; do :; done
i=0
while [ $i -lt 10 ]; do
	i=$((i+1))
	head -c %[1]d /dev/zero >> "$out"
	printf 'out_time_us=%%d\ntotal_size=%%d\nprogress=continue\n' $((i*10000000)) $((i*%[1]d))
	sleep 0.02
done
echo progress=end
`, size/10)
	probe := `#!/bin/sh
echo '{"format": {"duration": "100", "size": "102400"}, "streams": [{"codec_type": "video", "codec_name": "h264"}]}'
`
	for name, script := range map[string]string{"ffmpeg": ffmpeg, "ffprobe": probe} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old := lookEvery
	lookEvery = 0
	t.Cleanup(func() { lookEvery = old })
	return filepath.Join(dir, "ffmpeg")
}

// sink is a made-up rclone that takes what it is sent, and calls lists what it
// was asked for.
func sink(t *testing.T) (bin string, calls func() []string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := fmt.Sprintf(`#!/bin/sh
[ $1 = version ] && { echo rclone v1.76.1; exit; }
echo "$1" >> '%s'
for last; do :; done
file=%s/$(echo "$last" | tr /: __)
case $1 in
rcat) cat > "$file";;
cat) cat "$file";;
esac
`, log, dir)
	if err := os.WriteFile(filepath.Join(dir, "rclone"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "rclone"), func() []string {
		b, _ := os.ReadFile(log)
		return strings.Fields(string(b))
	}
}

func TestReencodeEndsOnceTheRestDoesNotFit(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "ep.mkv"), filepath.Join(dir, "out", "new.mkv")
	writeFile(t, src, 100*kib)
	opts := ReencodeOptions{Enabled: true, Bin: encoder(t, 40*kib), Shrink: new(Shrink)}

	if err := ReencodeFile(t.Context(), src, dst, opts, nil, "ep.mkv"); err != nil {
		t.Fatal(err)
	}
	if got := opts.Shrink.Expect(gib); got != gib*2/5 {
		t.Errorf("then it expects %s of 1 GiB", FormatBytes(got))
	}

	// With 12 KiB, it has to end after 20 KiB at the latest, but not before it
	// can tell.
	opts.Shrink = new(Shrink)
	os.Remove(dst)
	smallDisk(t, filepath.Dir(dst), 18*kib)
	err := ReencodeFile(t.Context(), src, dst, opts, nil, "ep.mkv")
	var full *NoRoomError
	if !errors.As(err, &full) || full.Need < 20*kib || full.Need > 28*kib {
		t.Errorf("got %v", err)
	}
	if got := opts.Shrink.Expect(gib); got < gib*39/100 || got > gib*41/100 {
		t.Errorf("what it did says that 1 GiB gets to %s", FormatBytes(got))
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Errorf("left what it had written: %v", err)
	}
}

// uploads serves n videos of 100 KiB as source says, as an upload has them.
func uploads(t *testing.T, source string, n int, tempDir string) (*anitsu.Client, paths.Plan) {
	t.Helper()
	data := make([]byte, 100*kib)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "ep.mkv", time.Time{}, strings.NewReader(string(data)))
	}))
	t.Cleanup(srv.Close)
	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var items []paths.PlannedItem
	for i := range n {
		it := paths.PlannedItem{RelPath: fmt.Sprintf("Show/ep%d.mkv", i+1), Size: int64(len(data))}
		switch source {
		case "local":
			it.LocalPath = filepath.Join(dir, fmt.Sprintf("ep%d.mkv", i+1))
			writeFile(t, it.LocalPath, it.Size)
		case "cloud":
			it.RemotePath = it.RelPath
		case "torrent": // which are fetched to the temporary folder, and stay
			file := filepath.Join(tempDir, fmt.Sprintf("torrent-%d", i))
			it.OpenStream = func(context.Context) (io.ReadCloser, error) {
				if _, err := os.Stat(file); err != nil {
					writeFile(t, file, it.Size)
				}
				return os.Open(file)
			}
			it.Stage = &paths.Stage{Dir: tempDir, Have: func() int64 { return OnDisk(file) }}
		}
		items = append(items, it)
	}
	return client, paths.Plan{CommonDirName: "Show", Items: items}
}

// An upload whose videos don't all fit while it waits to start ends long
// before the disk is full, and sends nothing.
func TestUploadWhoseVideosDoNotFit(t *testing.T) {
	for name, tc := range map[string]struct {
		source    string
		httpInput bool
		free      int64
		want      string // "" if it goes
	}{
		"local":                       {"local", true, 110 * kib, "it doesn't fit: the re-encode still takes about "},
		"local, no room":              {"local", true, 90 * kib, "it doesn't fit: the re-encode takes at least 100.0 KiB of temporary files in "},
		"local, with room":            {"local", true, 220 * kib, ""},
		"read from the site":          {"cloud", true, 110 * kib, "it doesn't fit: the re-encode still takes about "},
		"read from the site, fits":    {"cloud", true, 220 * kib, ""},
		"downloaded first":            {"cloud", false, 210 * kib, "it doesn't fit: the re-encode still takes about "},
		"downloaded first, no room":   {"cloud", false, 150 * kib, "it doesn't fit: the re-encode takes at least 200.0 KiB of temporary files in "},
		"downloaded first, with room": {"cloud", false, 320 * kib, ""},
		"torrents, no room":           {"torrent", true, 550 * kib, "it doesn't fit: the re-encode takes at least 600.0 KiB of temporary files in "},
		"torrents":                    {"torrent", true, 610 * kib, "it doesn't fit: the re-encode still takes about "},
		"torrents, with room":         {"torrent", true, 720 * kib, ""},
	} {
		t.Run(name, func(t *testing.T) {
			temp := t.TempDir()
			client, plan := uploads(t, tc.source, 5, temp)
			smallDisk(t, temp, tc.free)
			rclone, calls := sink(t)
			tracker := NewTracker("t", nil)
			bin := encoder(t, 40*kib)
			_, err := StreamToRemote(t.Context(), client, plan, StreamOptions{
				RemoteDir: "x:", Password: "p", RcloneBin: rclone, Tracker: tracker,
				Reencode: ReencodeOptions{Enabled: true, Bin: bin, HTTPInput: tc.httpInput, TempDir: temp},
			})
			snap := tracker.Snapshot()
			if _, never := os.Stat(filepath.Join(filepath.Dir(bin), "runs")); (never != nil) != strings.Contains(tc.want, "at least") {
				t.Errorf("ffmpeg ran: %t", never == nil)
			}
			if tc.want == "" {
				if err != nil || !slices.Equal(calls(), []string{"rcat"}) || snap.Caution != "" {
					t.Fatalf("got %v, rclone %q, %q", err, calls(), snap.Caution)
				}
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) || !IsNoSpaceError(err) || !strings.Contains(err.Error(), " in "+temp+", and there are ") {
				t.Errorf("got %v", err)
			}
			if len(calls()) != 0 || snap.Stage != StageError || snap.Caution != "" {
				t.Errorf("rclone %q at stage %v with %q", calls(), snap.Stage, snap.Caution)
			}
			if left, _ := filepath.Glob(filepath.Join(temp, "anicli-*")); len(left) != 0 {
				t.Errorf("left %q", left)
			}
		})
	}
}

// While it isn't certain, it goes on and says so; what waits for the upload may
// move to temp_remote.
func TestUploadThatMayNotFit(t *testing.T) {
	for name, tc := range map[string]struct {
		source     string
		tempRemote string
		free       int64
		warns      bool
	}{
		"it warns":                      {"local", "", 204 * kib, true},
		"on temp_remote, one at a time": {"cloud", "y:tmp", 110 * kib, false},
	} {
		t.Run(name, func(t *testing.T) {
			temp := t.TempDir()
			client, plan := uploads(t, tc.source, 5, temp)
			smallDisk(t, temp, tc.free)
			rclone, calls := sink(t)
			var mu sync.Mutex
			var said []string
			tracker := NewTracker("t", func(s Snapshot) {
				mu.Lock()
				defer mu.Unlock()
				if len(said) == 0 || said[len(said)-1] != s.Caution {
					said = append(said, s.Caution)
				}
			})
			if _, err := StreamToRemote(t.Context(), client, plan, StreamOptions{
				RemoteDir: "x:", Password: "p", RcloneBin: rclone, Tracker: tracker,
				Reencode: ReencodeOptions{Enabled: true, Bin: encoder(t, 40*kib), HTTPInput: true, TempDir: temp, TempRemote: tc.tempRemote},
			}); err != nil {
				t.Fatalf("got %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if warned := len(said) > 1; warned != tc.warns || said[0] != "" || said[len(said)-1] != "" {
				t.Errorf("said %q", said)
			}
			if tc.warns && len(said) > 1 && !strings.HasPrefix(said[1], "maybe it doesn't fit: the re-encode still takes about 1") {
				t.Errorf("warned with %q", said[1])
			}
			if want := map[bool]int{true: 5, false: 0}[tc.tempRemote != ""]; len(calls()) < want+1 {
				t.Errorf("rclone %q", calls())
			}
		})
	}
}

// The remotes are asked as soon as the size shows, and not once all is ready.
func TestUploadThatDoesNotFitTheRemote(t *testing.T) {
	for source, others := range map[string]int64{"local": 0, "cloud": 30 * kib} {
		temp := t.TempDir()
		client, plan := uploads(t, source, 5, temp)
		if others > 0 { // which are sent as they are
			extra := filepath.Join(t.TempDir(), "notes.txt")
			writeFile(t, extra, others)
			plan.Items = append(plan.Items, paths.PlannedItem{LocalPath: extra, RelPath: "Show/notes.txt", Size: others})
		}
		rclone, calls := sink(t)
		var mu sync.Mutex
		var most Load
		tracker := NewTracker("t", nil)
		_, err := StreamToRemote(t.Context(), client, plan, StreamOptions{
			RemoteDir: "x:", Password: "p", RcloneBin: rclone, Tracker: tracker,
			Reencode: ReencodeOptions{Enabled: true, Bin: encoder(t, 40*kib), HTTPInput: true, TempDir: temp},
			Fits: func(l Load) string {
				mu.Lock()
				defer mu.Unlock()
				if l.Made+l.AsIs > most.Made+most.AsIs {
					most = l
				}
				if l.Made+l.AsIs > 90*kib+others { // half of what it takes is 100
					return "on x"
				}
				return ""
			},
		})
		if err == nil || err.Error() != "it doesn't fit on x" || len(calls()) != 0 {
			t.Errorf("%s: got %v, rclone %q", source, err, calls())
		}
		if most.AsIs != others || most.Made < 195*kib || most.Made > 215*kib || tracker.Snapshot().DoneFiles > 1 {
			t.Errorf("%s: asked for %+v after %d", source, most, tracker.Snapshot().DoneFiles)
		}
	}
}

// Downloads start each episode that may fit, and say when not all will.
func TestDownloadOfReencodedVideosThatDoNotFit(t *testing.T) {
	bin := encoder(t, 40*kib)
	for name, tc := range map[string]struct {
		source    string
		httpInput bool
		there     int // from an earlier download
		free      int64
		whatFits  bool
		want      int // episodes there after it
		says      string
	}{
		"of this device":             {"local", true, 0, 130 * kib, false, 3, "maybe not everything fits: the re-encode still takes about "},
		"read from the site":         {"cloud", true, 0, 130 * kib, false, 3, "maybe not everything fits: the re-encode still takes about "},
		"downloaded first":           {"cloud", false, 0, 270 * kib, false, 4, "maybe not everything fits: the re-encode still takes about "},
		"certain from the start":     {"local", true, 2, 50 * kib, false, 2, ""},
		"certain, but what fits":     {"local", true, 2, 50 * kib, true, 3, "not everything fits: the re-encode still takes about "},
		"with room":                  {"cloud", true, 0, 210 * kib, false, 5, ""},
		"downloaded first, no room":  {"cloud", false, 0, 90 * kib, false, 0, ""},
		"with room for the original": {"cloud", false, 4, 150 * kib, false, 5, ""},
	} {
		t.Run(name, func(t *testing.T) {
			client, plan := uploads(t, tc.source, 5, "")
			dir := t.TempDir()
			for i := range tc.there {
				writeFile(t, filepath.Join(dir, plan.Items[i].RelPath), 40*kib)
			}
			smallDisk(t, dir, tc.free+int64(tc.there)*40*kib)
			var mu sync.Mutex
			said := make(map[string]bool)
			tracker := NewTracker("t", func(s Snapshot) {
				mu.Lock()
				defer mu.Unlock()
				if s.Caution != "" {
					said[strings.Split(s.Caution, " em ")[0]] = true
				}
			})
			err := DownloadLocal(t.Context(), client, plan, LocalDownloadOptions{
				DestDir: dir, Concurrency: 2, WhatFits: tc.whatFits, Tracker: tracker,
				Reencode: ReencodeOptions{Enabled: true, Bin: bin, HTTPInput: tc.httpInput},
			})
			var full *NoRoomError
			if want := tc.want < 5; errors.As(err, &full) != want || (err != nil) != want {
				t.Fatalf("got %v", err)
			}
			if full != nil && full.Begun != (tc.want > tc.there) {
				t.Errorf("begun is %t: %v", full.Begun, full)
			}
			if tc.there > 0 && full != nil && full.Need != int64(5-tc.want)*40*kib {
				t.Errorf("says %v", full)
			}
			files, _ := filepath.Glob(filepath.Join(dir, "Show", "*"))
			if len(files) != tc.want {
				t.Errorf("has %q", files)
			}
			for _, f := range files {
				if st, err := os.Stat(f); err != nil || st.Size() != 40*kib {
					t.Errorf("%s was left cut short", f)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			found := tc.says == "" && len(said) == 0
			for s := range said {
				found = found || tc.says != "" && strings.HasPrefix(s, tc.says)
			}
			if !found || tracker.Snapshot().Caution != "" {
				t.Errorf("said %v, then %q", said, tracker.Snapshot().Caution)
			}
		})
	}
}
