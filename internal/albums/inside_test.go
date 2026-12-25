package albums

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

// drawing is a picture that takes about as much room as a real one: grain is
// how rough it is.
func drawing(w, h, grain int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	r := rand.New(rand.NewPCG(1, 2))
	for y := range h {
		for x := range w {
			n := r.IntN(grain + 1)
			img.SetRGBA(x, y, color.RGBA{uint8(255*x/w ^ n), uint8(255*y/h ^ n), uint8(n * 3), 255})
		}
	}
	return img
}

func jpegOf(t testing.TB, w, h, grain int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, drawing(w, h, grain), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func pngOf(t testing.TB, w, h, grain int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, drawing(w, h, grain)); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// file is a song in memory that counts how it is read.
type file struct {
	*bytes.Reader
	seeks  int
	closed bool
}

func (f *file) Seek(off int64, whence int) (int64, error) {
	f.seeks++
	return f.Reader.Seek(off, whence)
}

func (f *file) Close() error { f.closed = true; return nil }

func open(song []byte) *file { return &file{Reader: bytes.NewReader(song)} }

func with(cover []byte) func() []byte { return func() []byte { return cover } }

func covering(t testing.TB, song, cover []byte) []byte {
	t.Helper()
	out, err := io.ReadAll(WithCover(open(song), int64(len(song)), with(cover)))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != len(song)+Room {
		t.Fatalf("a song of %d bytes has %d with its cover", len(song), len(out))
	}
	return out
}

// sounds are a few seconds of music, made once: an MP3 without any tag, and a
// FLAC.
func sounds(t *testing.T) (mp3, flac []byte) {
	t.Helper()
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg não está instalado")
	}
	dir := t.TempDir()
	make := func(name string, args ...string) []byte {
		p := filepath.Join(dir, name)
		args = slices.Concat([]string{"-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=3"}, args, []string{p})
		if out, err := exec.Command(bin, args...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	return make("a.mp3", "-b:a", "128k", "-id3v2_version", "0", "-write_id3v1", "0"),
		make("a.flac", "-metadata", "title=A Song", "-metadata", "album=An Album")
}

// probe is what ffmpeg, which players like mpv read songs with, tells of one.
type probe struct {
	title, album  string
	codec, md5    string // of the sound
	pictures      int
	picture       []byte
	about, format string // of the picture
	said          string // what ffmpeg finds wrong
}

var reWhere = regexp.MustCompile(` @ 0x[0-9a-f]+`)

func probed(t *testing.T, name string, song []byte) (out probe) {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, song, 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(bin string, args ...string) []byte {
		cmd := exec.Command(bin, args...)
		var said bytes.Buffer
		cmd.Stderr = &said
		data, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v %s", bin, err, said.String())
		}
		out.said += reWhere.ReplaceAllString(said.String(), "")
		return data
	}
	var is struct {
		Streams []struct {
			Codec       string         `json:"codec_name"`
			Type        string         `json:"codec_type"`
			Disposition map[string]int `json:"disposition"`
			Tags        map[string]string
		}
		Format struct {
			Name string `json:"format_name"`
			Tags map[string]string
		}
	}
	if err := json.Unmarshal(run("ffprobe", "-v", "warning", "-of", "json", "-show_streams", "-show_format", p), &is); err != nil {
		t.Fatal(err)
	}
	tags := make(map[string]string)
	for k, v := range is.Format.Tags {
		tags[strings.ToLower(k)] = v
	}
	out.title, out.album, out.format = tags["title"], tags["album"], is.Format.Name
	for _, s := range is.Streams {
		if s.Type == "audio" {
			out.codec = s.Codec
		} else if s.Disposition["attached_pic"] == 1 {
			out.pictures++
			out.about = s.Tags["comment"]
		}
	}
	out.md5 = string(run("ffmpeg", "-v", "error", "-i", p, "-map", "0:a", "-f", "md5", "-"))
	if out.pictures > 0 {
		out.picture = run("ffmpeg", "-v", "error", "-i", p, "-map", "0:v:0", "-c", "copy", "-f", "image2pipe", "-")
	}
	return out
}

// songCase is a song and how it is laid out. text is there if its tag tells
// its title and album, which ffmpeg reads wrong if misread.
type songCase struct {
	name, file string
	song       []byte
	text       bool
}

func (c songCase) misread() bool {
	return strings.Contains(c.name, "stuffed") && !strings.Contains(c.name, "2.4")
}

func songCases(mp3, flac []byte) []songCase {
	about := func(version byte, flags byte, change func([]byte) []byte) [][]byte {
		title, album := "TIT2", "TALB"
		if version == 2 {
			title, album = "TT2", "TAL"
		}
		if change == nil {
			change = func(b []byte) []byte { return b }
		}
		return [][]byte{
			frame(version, title, flags, change(utf16Text("A Song", binary.LittleEndian, true))),
			frame(version, album, flags, change(latin("An Album"))),
		}
	}
	whole := bytes.Join(about(3, 0, nil), nil)
	short := slices.Clone(flac[:flacStart])
	short[4] |= 0x80 // no block but the first
	sound := flac[4:]
	for last := false; !last; {
		last = sound[0]&0x80 != 0
		sound = sound[4+int(sound[1])<<16+int(sound[2])<<8+int(sound[3]):]
	}
	join := func(b ...[]byte) []byte { return slices.Concat(b...) }
	old := append([]byte("TAGA Song"), make([]byte, 119)...)
	copy(old[63:], "An Album")
	old[127] = 255
	return []songCase{
		{"bare", "a.mp3", mp3, false},
		{"zeros first", "a.mp3", join(make([]byte, 700), mp3), false},
		{"only the old tag, at its end", "a.mp3", join(mp3, old), true},
		{"ID3 2.2", "a.mp3", join(tag(2, 0, about(2, 0, nil)...), mp3), true},
		{"ID3 2.3", "a.mp3", join(tag(3, 0, about(3, 0, nil)...), mp3), true},
		{"ID3 2.4", "a.mp3", join(tag(4, 0, about(4, 0, nil)...), mp3), true},
		{"room in the tag", "a.mp3", join(tag(3, 0, append(about(3, 0, nil), make([]byte, 2000))...), mp3), true},
		{"room in the tag, 2.2", "a.mp3", join(tag(2, 0, append(about(2, 0, nil), make([]byte, 300))...), mp3), true},
		{"an empty tag", "a.mp3", join(tag(3, 0), mp3), false},
		{"stuffed, 2.3", "a.mp3", join(tag(3, 0x80, stuffed(whole)), mp3), true},
		{"stuffed, 2.2", "a.mp3", join(tag(2, 0x80, stuffed(bytes.Join(about(2, 0, nil), nil))), mp3), true},
		{"stuffed, 2.4", "a.mp3", join(tag(4, 0x80, about(4, 2, stuffed)...), mp3), true},
		{"extended, 2.3", "a.mp3", join(tag(3, 0x40, append([][]byte{{0, 0, 0, 6, 0, 0, 0, 0, 0, 0}}, about(3, 0, nil)...)...), mp3), true},
		{"extended, 2.4", "a.mp3", join(tag(4, 0x40, append([][]byte{{0, 0, 0, 6, 1, 0}}, about(4, 0, nil)...)...), mp3), true},
		{"extended and stuffed, 2.3", "a.mp3", join(tag(3, 0xc0, stuffed(join([]byte{0, 0, 0, 6, 0, 0, 0, 0, 0, 0}, whole))), mp3), true},
		{"FLAC", "a.flac", flac, true},
		{"FLAC of one block", "a.flac", join(short, sound), false},
		{"FLAC after a tag", "a.flac", join(tag(3, 0, about(3, 0, nil)...), flac), true},
	}
}

// What players show, hear and call a song with a cover put inside.
func TestWithCover(t *testing.T) {
	mp3, flac := sounds(t)
	cover := jpegOf(t, 600, 600, 60)
	if len(cover) < 60<<10 || len(cover) > CoverMost {
		t.Fatalf("a cover of %d bytes is unlike a real one", len(cover))
	}
	drawn := pngOf(t, 200, 180, 3)
	for _, c := range songCases(mp3, flac) {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			before := probed(t, c.file, c.song)
			right := before.title == "A Song" && before.album == "An Album"
			if before.pictures != 0 || right != (c.text && !c.misread()) {
				t.Fatalf("the song itself: %+v", before)
			}
			for kind, pic := range map[string][]byte{"JPEG": cover, "PNG": drawn, "none": nil} {
				out := covering(t, c.song, pic)
				got := probed(t, c.file, out)
				want := before
				if c.misread() && pic != nil { // it is put right
					want.title, want.album, want.said = "A Song", "An Album", ""
				}
				if got.md5 != want.md5 || got.codec != want.codec || got.format != want.format || got.title != want.title || got.album != want.album || got.said != want.said {
					t.Errorf("%s: %+v, was %+v", kind, got, before)
				}
				if pic == nil {
					if got.pictures != 0 {
						t.Errorf("a picture out of nothing")
					}
				} else if got.pictures != 1 || !bytes.Equal(got.picture, pic) || got.about != "Cover (front)" {
					t.Errorf("%s: %d pictures of %d bytes, %q; the cover has %d", kind, got.pictures, len(got.picture), got.about, len(pic))
				}
				if tags := ReadTags(out); tags.Picture != (pic != nil) && c.name != "FLAC after a tag" {
					t.Errorf("%s: %+v", kind, tags)
				}
			}
		})
	}
}

// The tools of those who made FLAC, where they are installed, find nothing
// wrong with one.
func TestWithCoverFLAC(t *testing.T) {
	for _, bin := range []string{"flac", "metaflac"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " não está instalado")
		}
	}
	mp3, flac := sounds(t)
	cover := jpegOf(t, 600, 600, 60)
	for _, c := range songCases(mp3, flac) {
		if !strings.HasPrefix(c.name, "FLAC") || strings.Contains(c.name, "after") {
			continue
		}
		p := filepath.Join(t.TempDir(), "a.flac")
		if err := os.WriteFile(p, covering(t, c.song, cover), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("flac", "--test", "--silent", p).CombinedOutput(); err != nil {
			t.Errorf("%s: %v %s", c.name, err, out)
		}
		pic, err := exec.Command("metaflac", "--export-picture-to=-", p).Output()
		if err != nil || !bytes.Equal(pic, cover) {
			t.Errorf("%s: %v, %d bytes of picture", c.name, err, len(pic))
		}
		said, err := exec.Command("metaflac", "--list", "--block-type=PICTURE,PADDING", p).Output()
		if s := string(said); err != nil || !strings.Contains(s, "width: 600") || !strings.Contains(s, "height: 600") || !strings.Contains(s, "type: 3 ") || !strings.Contains(s, "depth: 24") {
			t.Errorf("%s: %v %s", c.name, err, said)
		}
	}
}

// However it is read, it is the same, and the sound is what the song has.
func TestWithCoverReads(t *testing.T) {
	mp3, flac := sounds(t)
	cover := jpegOf(t, 300, 300, 40)
	r := rand.New(rand.NewPCG(3, 4))
	for _, c := range songCases(mp3, flac) {
		whole := covering(t, c.song, cover)
		src := open(c.song)
		s := WithCover(src, int64(len(c.song)), with(cover)).(*covered)
		if _, err := io.Copy(io.Discard, s); err != nil {
			t.Fatal(err)
		}
		if src.seeks != 0 {
			t.Errorf("%s: played from its beginning, the source is asked to jump %d times", c.name, src.seeks)
		}
		if s.kind == otherKind || !bytes.Equal(whole[s.from+Room:], c.song[s.from:]) {
			t.Errorf("%s: the sound isn't where it should be (%d, %d)", c.name, s.kind, s.from)
		}
		if end, err := s.Seek(0, io.SeekEnd); err != nil || end != int64(len(whole)) {
			t.Errorf("%s: ends at %d: %v", c.name, end, err)
		}
		if err := iotest.TestReader(WithCover(open(c.song), int64(len(c.song)), with(cover)), whole); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		for range 200 {
			off := r.IntN(len(whole))
			if r.IntN(2) == 0 { // where it is laid out
				off = r.IntN(min(len(whole), 5000))
			}
			p := make([]byte, 1+r.IntN(min(len(whole)-off, 9000)))
			if _, err := s.Seek(int64(off), io.SeekStart); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadFull(s, p); err != nil || !bytes.Equal(p, whole[off:off+len(p)]) {
				t.Fatalf("%s: %d bytes from %d on aren't those of the whole: %v", c.name, len(p), off, err)
			}
		}
		if err := s.Close(); err != nil || !src.closed {
			t.Errorf("%s: left open", c.name)
		}
	}
	if _, err := WithCover(open(mp3), 1, nil).Seek(-1, io.SeekStart); err == nil {
		t.Error("goes before the beginning")
	}
}

// It takes time to find a cover: it is asked for only when it is of use.
func TestWithCoverAsksOnlyIfItMust(t *testing.T) {
	asked := 0
	ask := func() []byte { asked++; return nil }
	sound := bytes.Repeat([]byte("\xff\xfb\x90\x00sound"), 5000)
	covering := func(b []byte) []byte {
		out, err := io.ReadAll(WithCover(open(b), int64(len(b)), ask))
		if err != nil || len(out) != len(b)+Room {
			t.Fatalf("%d: %v", len(out), err)
		}
		return out
	}
	pic := append(latin("image/jpeg\x00\x03\x00"), make([]byte, 5000)...)
	for name, song := range map[string][]byte{
		"MP3 with a picture":        append(tag(3, 0, frame(3, "TIT2", 0, latin("A")), frame(3, "APIC", 0, pic)), sound...),
		"MP3 with a large one":      append(tag(4, 0, frame(4, "APIC", 0, append(pic, make([]byte, 100<<10)...))), sound...),
		"MP3 with a stuffed one":    append(tag(3, 0x80, frame(3, "APIC", 0, pic)), sound...),
		"FLAC with a picture":       append(realFLAC(5000), sound...),
		"what isn't a song":         []byte("<html>not found</html>, and so on"),
		"an MP4":                    append([]byte("\x00\x00\x00\x20ftypM4A "), make([]byte, 90<<10)...),
		"only zeros":                make([]byte, 100<<10),
		"next to nothing":           []byte("ID3"),
		"nothing":                   {},
		"a tag longer than all":     append([]byte("ID3\x03\x00\x00\x7f\x7f\x7f\x7f"), sound...),
		"a tag with something last": append(tag(4, 0x10, frame(4, "TIT2", 0, latin("A"))), sound...),
		"a tag of the future":       append(tag(5, 0), sound...),
		"a tag that is compressed":  append(tag(2, 0x40), sound...),
		"AAC":                       append([]byte{0xff, 0xf1, 0x50, 0x80}, sound...),
	} {
		asked = 0
		out := covering(song)
		if asked != 0 {
			t.Errorf("%s: a cover was asked for", name)
		}
		if !strings.Contains(name, "picture") && !strings.Contains(name, " one") && !bytes.Equal(out[:len(song)], song) {
			t.Errorf("%s: doesn't stay as it is", name)
		}
		if want := ReadTags(song).Picture; ReadTags(out).Picture != want {
			t.Errorf("%s: its picture: want %v", name, want)
		}
	}

	song := append(tag(3, 0, frame(3, "TIT2", 0, latin("A"))), sound...)
	s := WithCover(open(song), int64(len(song)), ask)
	asked = 0
	if _, err := s.Seek(-1000, io.SeekEnd); err != nil {
		t.Fatal(err)
	}
	if last, err := io.ReadAll(s); err != nil || !bytes.Equal(last, song[len(song)-1000:]) || asked != 0 {
		t.Errorf("the end of a song: %d bytes, %v, asked %d times", len(last), err, asked)
	}
	for range 3 {
		_, _ = s.Seek(0, io.SeekStart)
		_, _ = io.Copy(io.Discard, s)
	}
	if asked != 1 {
		t.Errorf("while it is open it was asked for %d times: it could be another each time", asked)
	}
}

// realFLAC is the beginning of a FLAC as it has to be, with a picture of n
// bytes.
func realFLAC(n int) []byte {
	b := append([]byte("fLaC\x00\x00\x00\x22"), make([]byte, 34)...)
	return append(append(b, 0x86, byte(n>>16), byte(n>>8), byte(n)), make([]byte, n)...)
}

// A picture that has no room is left out, as if there were none.
func TestWithCoverTooLarge(t *testing.T) {
	sound := bytes.Repeat([]byte("\xff\xfb\x90\x00sound"), 5000)
	flac := append(realFLAC(0), sound...)
	for name, song := range map[string][]byte{
		"tagged": append(tag(3, 0, frame(3, "TIT2", 0, latin("A"))), sound...),
		"bare":   sound,
		"FLAC":   flac,
	} {
		most := append([]byte("\xff\xd8\xff"), bytes.Repeat([]byte{7}, CoverMost-3)...)
		if out := covering(t, song, most); !ReadTags(out).Picture || !bytes.Contains(out, most) {
			t.Errorf("%s: the largest picture isn't there", name)
		}
		if out := covering(t, song, append(most, make([]byte, 4<<10)...)); ReadTags(out).Picture {
			t.Errorf("%s: a picture without room for it", name)
		}
	}
	// A long tag that is stuffed isn't written anew.
	long := append(tag(3, 0x80, frame(3, "COMM", 0, bytes.Repeat([]byte("x"), HeadSize))), sound...)
	if out := covering(t, long, []byte("\xff\xd8\xff")); ReadTags(out).Picture || out[5] != 0x80 {
		t.Error("a long tag was changed")
	}
}

type failing struct {
	file
	left int // bytes until it fails, once
}

func (f *failing) Read(p []byte) (int, error) {
	if f.left >= 0 {
		n, _ := f.file.Read(p[:min(len(p), f.left)])
		if f.left -= n; f.left == 0 {
			f.left = -1
			return n, errors.New("the network is gone")
		}
		return n, nil
	}
	return f.file.Read(p)
}

// What goes wrong while it is read is told, and reading goes on from there.
func TestWithCoverFails(t *testing.T) {
	song := append(tag(3, 0, frame(3, "TIT2", 0, latin("A")), make([]byte, 100)), bytes.Repeat([]byte("\xff\xfb\x90\x00sound"), 5000)...)
	cover := jpegOf(t, 100, 100, 9)
	want := covering(t, song, cover)
	for _, left := range []int{1, 7, 10, 60, 121, 20000} {
		s := WithCover(&failing{file{Reader: bytes.NewReader(song)}, left}, int64(len(song)), with(cover))
		first, err := io.ReadAll(s)
		if (err == nil) != (left == 10) { // just as it had what it wanted
			t.Fatalf("%d: %v", left, err)
		}
		rest, err := io.ReadAll(s)
		if err != nil || !bytes.Equal(append(first, rest...), want) {
			t.Errorf("%d: %d and %d bytes: %v", left, len(first), len(rest), err)
		}
	}
	// One that is shorter than it was said to be ends, and with an error where
	// its beginning is missing.
	if out, err := io.ReadAll(WithCover(open(song), int64(len(song))+500, with(cover))); err != nil || len(out) != len(want) {
		t.Errorf("a short one: %d bytes, %v", len(out), err)
	}
	if _, err := io.ReadAll(WithCover(open(song[:50]), 5000, with(cover))); err == nil {
		t.Error("a song without its beginning")
	}
}

func FuzzWithCover(f *testing.F) {
	for _, c := range [][]byte{
		append(tag(3, 0, frame(3, "TIT2", 0, latin("A"))), "\xff\xfb\x90\x00sound"...),
		append(tag(3, 0xc0, []byte{0, 0, 0, 6, 0, 0, 0, 0, 0, 0}, frame(3, "TIT2", 0, latin("A"))), "\xff\xfb\x90\x00sound"...),
		append(tag(4, 0xc0, []byte{0, 0, 0, 6, 0, 0}, frame(4, "TIT2", 2, latin("A"))), "\xff\xfb\x90\x00sound"...),
		append(tag(2, 0x80, frame(2, "TT2", 0, latin("A"))), "\xff\xfb\x90\x00sound"...),
		append(realFLAC(0), "sound"...),
		append(tag(3, 0), realFLAC(0)...),
		[]byte("\x00\x00\xff\xfb\x90\x00sound"),
	} {
		f.Add(c, uint16(700))
	}
	f.Fuzz(func(t *testing.T, song []byte, size uint16) {
		cover := append([]byte("\xff\xd8\xff"), make([]byte, size)...)
		s := WithCover(open(song), int64(len(song)), with(cover)).(*covered)
		out, err := io.ReadAll(s)
		if err != nil || len(out) != len(song)+Room {
			t.Fatalf("%d bytes became %d: %v", len(song), len(out), err)
		}
		if s.kind == otherKind {
			if !bytes.HasPrefix(out, song) {
				t.Fatal("what isn't a song changed")
			}
		} else if !bytes.Equal(out[s.from+Room:], song[s.from:]) {
			t.Fatal("the sound changed")
		}
	})
}

func TestFit(t *testing.T) {
	small := jpegOf(t, 600, 600, 60)
	if got := Fit(small); !bytes.Equal(got, small) {
		t.Errorf("one that fits was changed: %d bytes from %d", len(got), len(small))
	}
	if p := pngOf(t, 100, 100, 1); !bytes.Equal(Fit(p), p) {
		t.Error("a small PNG was changed")
	}
	var g bytes.Buffer
	if err := gif.Encode(&g, drawing(50, 50, 1), nil); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		pic         []byte
		w, h, least int
	}{
		"a large one":       {jpegOf(t, 1600, 1500, 40), 1000, 938, 0},
		"a rough PNG":       {pngOf(t, 1200, 1200, 255), 0, 0, 200},
		"one that is a GIF": {g.Bytes(), 50, 50, 0},
	} {
		got := Fit(c.pic)
		cfg, kind, err := image.DecodeConfig(bytes.NewReader(got))
		if err != nil || kind != "jpeg" || len(got) > CoverMost {
			t.Fatalf("%s: %q of %d bytes: %v", name, kind, len(got), err)
		}
		if c.w > 0 && (cfg.Width != c.w || cfg.Height != c.h) || cfg.Width < c.least {
			t.Errorf("%s: %dx%d", name, cfg.Width, cfg.Height)
		}
	}
	for _, no := range [][]byte{nil, []byte("RIFF....WEBP"), []byte("\xff\xd8\xff\xe0 not really")} {
		if Fit(no) != nil {
			t.Errorf("%q is taken for a picture", no)
		}
	}
}

func TestTakesCover(t *testing.T) {
	for name, want := range map[string]bool{
		"01 - Redo.mp3": true, "a.FLAC": true, "a.Mp3 ": true,
		"a.m4a": false, "a.ogg": false, "mp3": false, "a.mp3.txt": false, "": false, "cover.jpg": false,
	} {
		if TakesCover(name) != want {
			t.Errorf("TakesCover(%q) = %v", name, !want)
		}
	}
}
