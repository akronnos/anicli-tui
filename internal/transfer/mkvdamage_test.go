package transfer

import (
	"bytes"
	"context"
	"encoding/binary"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/transfer/mkvtest"
)

func lookAt(t *testing.T, p string) VideoLook {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	v := LookThrough(f)
	if n, _ := f.Read(make([]byte, 1)); n > 0 {
		t.Errorf("%s wasn't read to its end", p)
	}
	return v
}

const (
	noisy  = "testsrc2=s=640x360:r=24000/1001:d=20,noise=alls=30:allf=t" // some 25 KB a picture
	sounds = "anoisesrc=d=20:c=pink:a=0.3:r=48000,aformat=channel_layouts=stereo"
)

// What has nothing wrong with it has to stay quiet, or nobody believes the rest.
func TestGoodVideosLookGood(t *testing.T) {
	still := "testsrc2=s=160x90:r=24:d=20,select=not(between(mod(n\\,150)\\,30\\,120))" // no picture for 4 s, again and again
	black, silence := "color=black:s=640x360:r=24:d=20", "anullsrc=r=48000:cl=stereo:d=20"
	srt := filepath.Join(t.TempDir(), "s.srt")
	if err := os.WriteFile(srt, []byte("1\n00:00:01,000 --> 00:00:02,000\na\n\n2\n00:00:18,000 --> 00:00:19,000\nb\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	x264 := []string{"-c:v", "libx264", "-preset", "ultrafast", "-bf", "3"}
	for name, args := range map[string][]string{
		"H.264, FLAC and few subtitles": append([]string{"-f", "lavfi", "-i", noisy, "-f", "lavfi", "-i", sounds, "-i", srt, "-c:a", "flac"}, x264...),
		"HEVC and AAC":                  {"-f", "lavfi", "-i", "testsrc2=s=320x180:r=24:d=20", "-f", "lavfi", "-i", sounds, "-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "log-level=error:bframes=4", "-c:a", "aac"},
		"pictures that last":            append([]string{"-f", "lavfi", "-i", still, "-f", "lavfi", "-i", sounds, "-fps_mode", "vfr", "-c:a", "libopus"}, x264...),
		"black and silent":              append([]string{"-f", "lavfi", "-i", black, "-f", "lavfi", "-i", silence, "-c:a", "ac3", "-b:a", "640k"}, x264...),
		"black in VP9":                  {"-f", "lavfi", "-i", black, "-f", "lavfi", "-i", silence, "-c:v", "libvpx-vp9", "-deadline", "realtime", "-cpu-used", "8", "-c:a", "libopus"},
		"silence in FLAC and PCM":       append([]string{"-f", "lavfi", "-i", black, "-f", "lavfi", "-i", silence, "-map", "0", "-map", "1", "-map", "1", "-c:a:0", "flac", "-c:a:1", "pcm_s16le"}, x264...),
		"one sound for two languages":   append([]string{"-f", "lavfi", "-i", black, "-f", "lavfi", "-i", sounds, "-map", "0", "-map", "1", "-map", "1", "-metadata:s:a:0", "language=jpn", "-metadata:s:a:1", "language=por", "-c:a", "aac"}, x264...),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := filepath.Join(t.TempDir(), "v.mkv")
			ffmpegGen(t, append(args, p)...)
			files := []string{p}
			if _, err := exec.LookPath("mkvmerge"); err == nil { // puts several sounds into a block, and pictures into groups
				again := filepath.Join(t.TempDir(), "m.mkv")
				if out, err := exec.Command("mkvmerge", "-q", "-o", again, p).CombinedOutput(); err != nil {
					t.Fatalf("mkvmerge: %v\n%s", err, out)
				}
				files = append(files, again)
			}
			for _, p := range files {
				v := lookAt(t, p)
				if says := v.Wrong(); !v.Known || len(v.Tracks) < 2 || v.Length < 18*time.Second || says != "" {
					t.Errorf("%s: %q: %+v", filepath.Base(p), says, v)
				}
			}
		})
	}
	if v := LookThrough(strings.NewReader("RIFF, or whatever else isn't Matroska")); v.Known || v.Wrong() != "" {
		t.Errorf("another format: %+v", v)
	}
}

// Chunks of a torrent that came as zeros leave a merged file that can be read to
// its end without an error. It says where, whichever source they were in.
func TestWhatADamagedSourceLeaves(t *testing.T) {
	dir := t.TempDir()
	video, dub := filepath.Join(dir, "video.mkv"), filepath.Join(dir, "dub.mkv")
	ffmpegGen(t, "-f", "lavfi", "-i", noisy, "-f", "lavfi", "-i", sounds, "-c:v", "libx264", "-preset", "ultrafast", "-bf", "2", "-c:a", "flac", "-metadata:s:a:0", "language=jpn", video)
	ffmpegGen(t, "-i", video, "-map", "0", "-c:v", "copy", "-c:a", "aac", "-b:a", "192k", "-metadata:s:a:0", "language=por", dub)
	merge := func(video, dub string) VideoLook {
		out := filepath.Join(dir, "merged.mkv")
		err := MuxFile(context.Background(), "", MuxSpec{
			Inputs: []MuxInput{{Src: video, Name: "video.mkv"}, {Src: dub, Name: "dub.mkv"}},
			Tracks: []MuxTrack{{Kind: MuxAudio, Codec: "FLAC"}, {Kind: MuxAudio, Input: 1, Codec: "AAC"}},
		}, out, nil, "v.mkv", nil)
		if err != nil {
			t.Fatal(err)
		}
		return lookAt(t, out)
	}
	if v := merge(video, dub); v.Wrong() != "" || len(v.Tracks) != 3 || v.Tracks[1].name() != "audio jpn" || v.Tracks[2].name() != "audio por" {
		t.Fatalf("undamaged: %q, %+v", v.Wrong(), v)
	}
	holes := func(p string, share float64, chunks int) string {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		at := int(share*float64(len(raw))) &^ (16<<10 - 1)
		clear(raw[at : at+chunks*16<<10])
		out := filepath.Join(dir, "holes.mkv")
		if err := os.WriteFile(out, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return out
	}
	where := regexp.MustCompile(`^damaged at 00:(\d\d)( \(\d s\))?: (.*)$`)
	for _, c := range []struct {
		share  float64
		chunks int
	}{{0.2, 1}, {0.41, 1}, {0.5, 2}, {0.63, 8}, {0.8, 1}} {
		for _, side := range []string{"video", "dub"} {
			v := VideoLook{}
			if side == "video" {
				v = merge(holes(video, c.share, c.chunks), dub)
			} else if v = merge(video, holes(dub, c.share, c.chunks)); c.chunks < 8 && v.Wrong() == "" {
				continue // only its picture was hit, which the merge didn't take
			}
			m := where.FindStringSubmatch(v.Wrong())
			if m == nil {
				t.Errorf("%d chunk(s) at %.2f of the %s: %q", c.chunks, c.share, side, v.Wrong())
				continue
			}
			sec, _ := strconv.Atoi(m[1])
			if got, want := float64(sec)/20, c.share; got < want-0.12 || got > want+0.12 || side == "video" && !strings.Contains(m[3], "video") || side == "dub" && m[3] != "audio por" {
				t.Errorf("%d chunk(s) at %.2f of the %s: %q", c.chunks, c.share, side, v.Wrong())
			}
		}
	}
}

// What is wrong in other ways.
func TestWhatIsWrongWithAVideo(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.mkv")
	ffmpegGen(t, "-f", "lavfi", "-i", "testsrc2=s=160x90:r=24:d=20", "-f", "lavfi", "-i", sounds, "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", "-metadata:s:a:0", "language=jpn", good)
	font := madeUpFont()
	for name, data := range map[string][]byte{"Whole.ttf": font, "Holes.ttf": append(append(bytes.Clone(font[:8000]), make([]byte, 16<<10)...), font[8000+16<<10:]...), "Gone.otf": make([]byte, 9000), "Changed.ttf": append(bytes.Clone(font[:9000]), append([]byte("x"), font[9001:]...)...)} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	attach := func(name string) []string {
		return []string{"-attach", filepath.Join(dir, name), "-metadata:s:t", "mimetype=font/ttf"}
	}
	still := []string{"-bsf:v", "noise=drop='between(mod(n,100),40,60)'"} // so many pictures miss that a hole could be one that lasts
	for _, c := range []struct {
		what string
		args []string
		says string
	}{
		{"copied", nil, ""},
		{"0.1 s without sound", []string{"-bsf:a", "noise=drop='between(pts,8000,8100)'"}, "damaged at 00:08: audio jpn"},
		{"3 s without sound, twice", []string{"-bsf:a", "noise=drop='between(pts,3000,6000)+between(pts,12000,15000)'"}, "damaged at 00:03 (3 s), 00:12 (3 s): audio jpn"},
		{"no picture", []string{"-bsf:v", "noise=drop='between(pts,8000,9000)'"}, "damaged at 00:07 (1 s): video"},
		{"pictures that last", still, ""},
		{"pictures that last, and nothing at all", append(slices.Clone(still), "-bsf:a", "noise=drop='between(pts,10000,10400)'"), "damaged at 00:09: video, audio jpn"},
		{"twice the same", []string{"-map", "0", "-map", "0:a"}, "audio jpn is there twice"},
		{"the same under two names", []string{"-map", "0", "-map", "0:a", "-metadata:s:a:0", "title=Signs (A)", "-metadata:s:a:1", "title=Signs (B)"}, ""}, // two groups may have the same signs
		{"a font that is whole", attach("Whole.ttf"), ""},
		{"a font that was changed", attach("Changed.ttf"), ""},
		{"a font with holes", attach("Holes.ttf"), "damaged fonts: Holes.ttf"},
		{"a font without anything", attach("Gone.otf"), "damaged fonts: Gone.otf"},
	} {
		p := filepath.Join(dir, "v.mkv")
		ffmpegGen(t, append(append([]string{"-copyts", "-i", good, "-c", "copy"}, c.args...), p)...)
		if says := lookAt(t, p).Wrong(); says != c.says {
			t.Errorf("%s: %q, want %q", c.what, says, c.says)
		}
	}

	raw, err := os.ReadFile(good)
	if err != nil {
		t.Fatal(err)
	}
	if v := LookThrough(bytes.NewReader(raw[:len(raw)/2])); !v.Broken || !strings.HasPrefix(v.Wrong(), "it is cut or broken after 00:") {
		t.Errorf("half of it: %q", v.Wrong())
	}
	flac := filepath.Join(dir, "a.mka")
	ffmpegGen(t, "-f", "lavfi", "-i", sounds, "-c:a", "flac", "-metadata:s:a:0", "language=jpn", flac)
	if raw, err = os.ReadFile(flac); err != nil {
		t.Fatal(err)
	}
	raw[len(raw)/2] ^= 4
	if says := LookThrough(bytes.NewReader(raw)).Wrong(); says != "damaged at 00:10: audio jpn" && says != "damaged at 00:09: audio jpn" {
		t.Errorf("a single bit of a FLAC: %q", says)
	}
}

// madeUpFont has one table, with its sum.
func madeUpFont() []byte {
	table := make([]byte, 60<<10)
	rand.New(rand.NewSource(1)).Read(table)
	font := []byte("\x00\x01\x00\x00\x00\x01\x00\x10\x00\x00\x00\x00glyf")
	font = binary.BigEndian.AppendUint32(font, fontSum(table))
	font = binary.BigEndian.AppendUint32(font, 28)
	font = binary.BigEndian.AppendUint32(font, uint32(len(table)))
	return append(font, table...)
}

func TestLaced(t *testing.T) {
	long := bytes.Repeat([]byte("l"), 300)
	for name, c := range map[string]struct {
		block string
		want  []string
	}{
		"none":     {"\x81\x00\x00\x80abc", []string{"abc"}},
		"Xiph":     {"\x81\x00\x00\x82\x02\xff\x2d\x02" + string(long) + "bbccc", []string{string(long), "bb", "ccc"}},
		"EBML":     {"\x81\x00\x00\x86\x03\x41\x2c\x5e\xd5\xc0" + string(long) + "bb" + "ccc" + "d", []string{string(long), "bb", "ccc", "d"}},
		"the same": {"\x81\x00\x00\x84\x01abcd", []string{"ab", "cd"}},
		"cut":      {"\x81\x00\x00\x82\x02\xff", nil},
		"too long": {"\x81\x00\x00\x82\x01\x09abc", nil},
	} {
		if name == "EBML" { // sizes after the first are differences: 2-300, 3-2
			c.block = "\x81\x00\x00\x86\x03" + "\x41\x2c" + "\x5e\xd5" + "\xc0" + string(long) + "bb" + "ccc" + "d"
		}
		got, ok := laced([]byte(c.block))
		var text []string
		for _, f := range got {
			text = append(text, string(f))
		}
		if ok != (c.want != nil) || ok && !slices.Equal(text, c.want) {
			t.Errorf("%s: %v %q", name, ok, text)
		}
	}
}

// Whatever is wrong with a file, it is read to its end, without using more memory
// than a few pictures take.
func TestLookThroughAnything(t *testing.T) {
	p := filepath.Join(t.TempDir(), "v.mkv")
	ffmpegGen(t, "-f", "lavfi", "-i", "testsrc2=s=160x90:r=24:d=4", "-f", "lavfi", "-i", sounds, "-t", "4", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "flac", p)
	real, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewSource(5))
	for _, good := range [][]byte{real, mkvtest.Episode(3, 1)} {
		for i := range 600 {
			raw := bytes.Clone(good)
			for range 1 + r.Intn(4) {
				at := r.Intn(len(raw))
				if r.Intn(2) == 0 { // where the headers are
					at = r.Intn(min(len(raw), 2000))
				}
				switch r.Intn(4) {
				case 0:
					raw[at] = byte(r.Intn(256))
				case 1:
					clear(raw[at:min(len(raw), at+r.Intn(3000))])
				case 2:
					raw = slices.Delete(raw, at, min(len(raw), at+r.Intn(40)))
				case 3:
					for j := at; j < min(len(raw), at+9); j++ {
						raw[j] = 0xff
					}
				}
			}
			in := bytes.NewReader(raw)
			v := LookThrough(in)
			if in.Len() != 0 {
				t.Fatalf("%d: %d bytes weren't read", i, in.Len())
			}
			_ = v.Wrong()
		}
	}
	// A block of two bytes, in a group that has more after it.
	short := append(bytes.Clone(mkvtest.Episode(1)), 0x1F, 0x43, 0xB6, 0x75, 0x8C, 0xA0, 0x8A, 0xA1, 0x82, 0x81, 0, 0x9B, 0x84, 0, 0, 0, 20)
	if v := LookThrough(bytes.NewReader(short)); v.Broken || len(v.Tracks) != 1 {
		t.Errorf("a file with too short a block: %+v", v)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	huge := append(bytes.Clone(mkvtest.Episode(1)), 0x1F, 0x43, 0xB6, 0x75, 0x01, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xA3, 0x08, 0x7f, 0xff, 0xff, 0xff) // a block of 34 GB
	if v := LookThrough(bytes.NewReader(huge)); !v.Broken {
		t.Errorf("a file that ends in a block of 34 GB: %+v", v)
	}
	if runtime.ReadMemStats(&after); after.TotalAlloc-before.TotalAlloc > 200<<20 {
		t.Errorf("it took %d MB", (after.TotalAlloc-before.TotalAlloc)>>20)
	}
}

func TestAmongOthers(t *testing.T) {
	video := func(min int, tracks ...string) VideoLook {
		v := VideoLook{Known: true, Length: time.Duration(min) * time.Minute}
		for _, tr := range tracks {
			kind, lang, _ := strings.Cut(tr, " ")
			v.Tracks = append(v.Tracks, LookedTrack{Kind: kind, Lang: lang})
		}
		return v
	}
	full := []string{"video ", "audio jpn", "audio por", "subtitle por", "subtitle eng"}
	folder := func(others int, videos ...VideoLook) []VideoLook {
		for range others {
			videos = append(videos, video(24, full...))
		}
		return videos
	}
	lost, opening := video(24, "video ", "audio por", "subtitle por"), video(2, "video ", "audio jpn")
	for name, c := range map[string]struct {
		videos []VideoLook
		first  string
	}{
		"like the others":          {folder(5, video(25, full...)), ""},
		"without the original":     {folder(5, lost), "no audio in jpn, which the others of its folder have"},
		"without the dub":          {folder(5, video(24, "video ", "audio jpn", "subtitle por")), ""}, // which is common
		"with fewer subtitles":     {folder(5, video(24, "audio jpn", "audio por", "subtitle por")), ""},
		"without any":              {folder(5, video(24, "audio jpn", "audio por")), "no subtitles, which the others of its folder have"},
		"an opening":               {folder(5, opening), ""},
		"half of them":             {folder(3, lost, lost, lost), ""},
		"too few to compare":       {folder(2, lost), ""},
		"one that nobody can read": {folder(5, VideoLook{}), ""},
	} {
		says := AmongOthers(c.videos)
		if says[0] != c.first || len(says) != len(c.videos) || strings.Join(says[1:], "") != "" && name != "half of them" {
			t.Errorf("%s: %q", name, says)
		}
	}
}

func BenchmarkLookThrough(b *testing.B) {
	p := filepath.Join(b.TempDir(), "v.mkv")
	if out, err := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", noisy, "-f", "lavfi", "-i", sounds, "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "flac", p).CombinedOutput(); err != nil {
		b.Skipf("%v: %s", err, out)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(raw)))
	for b.Loop() {
		LookThrough(bytes.NewReader(raw))
	}
}
