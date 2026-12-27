package releases

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/releases/releasestest"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seadex/seadextest"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
)

const lookPass = "right"

// stored puts the last anime of o into a container of this device. how is what
// begins the file in the middle, and the episodes are of about mib MiB each.
func (o *owner) stored(t *testing.T, mib int, how []byte) *backup.Container {
	t.Helper()
	c := &o.containers[len(o.containers)-1]
	o.sized(mib)
	files := map[string][]byte{}
	for _, f := range c.Files {
		files[f.Path] = []byte("not this one: " + f.Path)
	}
	files[middle(c.Files).Path] = how
	c.Target = releasestest.Container(t, fmt.Sprintf("box%d", len(o.containers)), lookPass, files).Target
	return c
}

func TestLookInside(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seasonstest.Serve(t, &seasons.APIURL)
	const hevc, avc = "V_MPEGH/ISO/HEVC", "V_MPEG4/ISO/AVC"
	var o owner
	var there []seadex.Entry
	has := func(id int64, title string, mib int, name string, how []byte) *backup.Container {
		o.has(id, title, "2015-03-30", 0, 12, "[G] "+title+" - %02d "+name+".mkv")
		there = append(there, recommended(id, torrent("*", strings.ToLower(title), 12, 1500, "[X] A - %02d (BD 1080p HEVC FLAC).mkv")))
		return o.stored(t, mib, how)
	}
	has(934, "Alpha", 450, "[BD 1080p]", releasestest.MKV(avc, 1080, 0)) // it was compressed more than it seems
	has(1889, "Bravo", 700, "[BD]", releasestest.MKV(hevc, 720, 0))
	has(2167, "Charlie", 450, "[BD 1080p]", releasestest.MKV(hevc, 1036, 0)) // as good as it seems
	has(4181, "Delta", 700, "[BD 1080p]", []byte("no matter how: it is fine in any codec but the worst"))
	has(5680, "Echo", 700, "[BD 1080p HVEC]", []byte("its name says it all"))
	far := has(7791, "Foxtrot", 450, "[BD 1080p]", releasestest.MKV(avc, 1080, 200<<10)) // its tracks come later
	bad := has(14741, "Golf", 450, "[BD 1080p]", []byte("nothing that anyone can read"))
	has(18671, "Hotel", 300, "[BD 1080p]", releasestest.MKV(hevc, 1080, 0)) // listed all the same
	has(21273, "India", 700, "[BD x265]", releasestest.MKV(hevc, 720, 0))
	// With nothing to gain, it doesn't matter how it is.
	has(29787, "Juliett", 450, "[BD 1080p]", []byte("the only better one asks for an account"))
	there[len(there)-1].Releases[0].Hash = ""
	there = slices.DeleteFunc(there, func(e seadex.Entry) bool { return e.AniList == seasonstest.AniList(4181) })
	seadextest.Serve(t, there...)

	names := func(u *Upgrades) (out []string) {
		for _, x := range u.List {
			out = append(out, x.Group.Name()+": "+x.Gain())
		}
		return out
	}
	u, err := FindUpgrades(t.Context(), o.report(), false)
	if err != nil || u.Unsure() != 7 || !slices.Equal(names(u), []string{"Hotel: 300.0 MiB → 1.5 GiB per ep."}) {
		t.Fatalf("by the names: %d unsure, %q, %v", u.Unsure(), names(u), err)
	}
	var seen []string
	opts := LookOptions{Password: lookPass, On: func(done, total int) { seen = append(seen, fmt.Sprint(done, "/", total)) }}
	u, err = LookInside(t.Context(), o.report(), u, opts)
	want := []string{ // the poorest first
		"Alpha: 450.0 MiB → 1.5 GiB per ep.",
		"Foxtrot: 450.0 MiB → 1.5 GiB per ep.",
		"Hotel: 300.0 MiB → 1.5 GiB per ep.",
		"Bravo: 720p → 1080p · 700.0 MiB → 1.5 GiB per ep.",
		"India: 720p → 1080p · 700.0 MiB → 1.5 GiB per ep.",
	}
	if g := names(u); !slices.Equal(g, want) {
		t.Errorf("found\n%s\nwant\n%s", strings.Join(g, "\n"), strings.Join(want, "\n"))
	}
	if m := u.List[0].Mine; m.Codec != "AVC" || m.Height != 1080 {
		t.Errorf("Alpha is %+v", m)
	}
	if err == nil || !strings.HasPrefix(err.Error(), "1 file couldn't be read, and goes by its name: ") {
		t.Errorf("told of what failed: %v", err)
	}
	if u.Unsure() != 1 || !slices.Equal(seen, []string{"1/7", "2/7", "3/7", "4/7", "5/7", "6/7", "7/7"}) {
		t.Errorf("%d unsure, told %q", u.Unsure(), seen)
	}

	// Each is only read once, wherever it goes: these containers are gone.
	for i := range o.containers {
		if c := &o.containers[i]; c.Target != bad.Target {
			c.Target = "gdrive:moved" + fmt.Sprint(i) + ".tar.enc"
		}
	}
	if u, err = FindUpgrades(t.Context(), o.report(), false); err != nil || u.Unsure() != 1 || !slices.Equal(names(u), want) {
		t.Errorf("later: %d unsure, %q, %v", u.Unsure(), names(u), err)
	}
	// Another file in its place isn't that one.
	far.Files[6].Size++
	if u, err = FindUpgrades(t.Context(), o.report(), false); err != nil || u.Unsure() != 2 {
		t.Errorf("one was replaced: %d unsure, %v", u.Unsure(), err)
	}
}

// Of a season in two versions, the second is only looked at when the first
// turns out to be the worse one.
func TestLookInsideTheNextVersion(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seasonstest.Serve(t, &seasons.APIURL)
	seadextest.Serve(t, recommended(934, torrent("*", "alpha", 12, 1500, "[X] A - %02d (BD 1080p HEVC FLAC).mkv")))
	var o owner
	o.has(934, "Alpha", "2015-03-30", 0, 12, "[G] Alpha - %02d [BD 1080p].mkv", "[H] Alpha - %02d [BD 1080p].mkv")
	first := o.containers[0]
	o.containers = o.containers[1:]
	second := *o.stored(t, 450, releasestest.MKV("V_MPEGH/ISO/HEVC", 1080, 0))
	o.containers = []backup.Container{first}
	o.stored(t, 460, releasestest.MKV("V_MPEG4/ISO/AVC", 1080, 0))
	o.containers = append(o.containers, second)

	u, err := FindUpgrades(t.Context(), o.report(), false)
	if err != nil || u.Unsure() != 1 {
		t.Fatalf("%d unsure, %v", u.Unsure(), err)
	}
	told := ""
	u, err = LookInside(t.Context(), o.report(), u, LookOptions{Password: lookPass, On: func(done, total int) { told += fmt.Sprint(done, "/", total, " ") }})
	if err != nil || u.Unsure() != 0 || len(u.List) != 0 || told != "1/1 2/2 " {
		t.Errorf("%d unsure, %d listed, told %q, %v", u.Unsure(), len(u.List), told, err)
	}
}

func TestLookInsideWhatIsNotThere(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seasonstest.Serve(t, &seasons.APIURL)
	seadextest.Serve(t, recommended(934, torrent("*", "alpha", 12, 1500, "[X] A - %02d (BD 1080p HEVC FLAC).mkv")))
	var o owner
	o.has(934, "Alpha", "2015-03-30", 0, 12, "[G] Alpha - %02d [BD].mkv")
	at := o.stored(t, 450, releasestest.MKV("V_MPEG4/ISO/AVC", 720, 0)).Target
	u, err := FindUpgrades(t.Context(), o.report(), false)
	if err != nil || u.Unsure() != 1 {
		t.Fatalf("%d unsure, %v", u.Unsure(), err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if now, err := LookInside(ctx, o.report(), u, LookOptions{Password: lookPass}); err != context.Canceled || now != u {
		t.Errorf("given up: %v", err)
	}
	// Giving up while rclone doesn't answer isn't a file that can't be read.
	stuck := filepath.Join(t.TempDir(), "rclone")
	if err := os.WriteFile(stuck, []byte("#!/bin/sh\nexec sleep 20\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := LookInside(ctx, o.report(), u, LookOptions{Password: lookPass, RcloneBin: stuck}); err != context.DeadlineExceeded {
		t.Errorf("given up meanwhile: %v", err)
	}
	if err := os.Remove(strings.TrimPrefix(at, ":local:")); err != nil {
		t.Fatal(err)
	}
	if now, err := LookInside(t.Context(), o.report(), u, LookOptions{Password: lookPass}); err == nil || !strings.HasPrefix(err.Error(), "1 file couldn't be read") || strings.Contains(err.Error(), "\n") || now.Unsure() != 1 {
		t.Errorf("it is gone: %d unsure, %v", now.Unsure(), err)
	}
}

func TestHeaderOf(t *testing.T) {
	for _, c := range []struct {
		codecID string
		height  int
		want    header
	}{
		{"V_MPEG4/ISO/AVC", 1080, header{1080, "AVC"}},
		{"V_MPEGH/ISO/HEVC", 1036, header{1036, "HEVC"}},
		{"V_AV1", 720, header{720, "AV1"}},
		{"V_MPEG4/ISO/ASP", 480, header{480, "MPEG-4"}},
		{"V_MS/VFW/FOURCC", 480, header{}}, // which may be anything
		{"V_AV1", 0, header{}},
	} {
		info, err := inspect.ParseMKVHeader(releasestest.MKV(c.codecID, c.height, 10), 1)
		if got, ok := headerOf(info); err != nil || ok != (c.want != header{}) || ok && got != c.want {
			t.Errorf("%s: %+v, %v, %v", c.codecID, got, ok, err)
		}
	}
	if _, ok := headerOf(inspect.VideoInfo{}); ok {
		t.Error("without a video")
	}
	long := inOneLine{fmt.Errorf("one\n  two\r\n%s: %w", strings.Repeat("é", 300), context.Canceled)}
	if s := long.Error(); !strings.HasPrefix(s, "one two éé") || len([]rune(s)) != 161 || !errors.Is(long, context.Canceled) {
		t.Errorf("%q", s)
	}
}
