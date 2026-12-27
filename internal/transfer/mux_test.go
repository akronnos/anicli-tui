package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"anicli-tui/internal/anitsu"
)

func TestMuxSourceArgs(t *testing.T) {
	spec := MuxSpec{
		Inputs: []MuxInput{
			{Src: "/v.mkv"},
			{Src: "http://127.0.0.1:1/a.ts", Delay: 200 * time.Millisecond, StartSec: 1.4},
			{Src: "/s.mp4", Delay: -500 * time.Millisecond},
		},
		Tracks: []MuxTrack{
			{Kind: MuxAudio, Input: 1, Index: 2, Codec: "AAC", Language: "jpn", SetDefault: true, Default: true},
			{Kind: MuxAudio, Input: 0, Index: 0, Codec: "AAC", SetDefault: true},
			{Kind: MuxSubtitle, Input: 2, Index: 1, Codec: "MOV_TEXT"},
		},
		Attachments: []int{2},
	}
	for i, wants := range [][]string{
		// no -reconnect for a local file: ffmpeg refuses it
		{"-copyts -i /v.mkv -map 0:V -map 0:a:0 -map_chapters 0 -c copy", "-disposition:a:0 -default"},
		{"-reconnect 1 -reconnect_delay_max 7 -itsoffset -1.200000 -i http://127.0.0.1:1/a.ts -map 0:a:2 -map_chapters -1", "-metadata:s:a:0 language=jpn -disposition:a:0 +default"},
		{"-itsoffset -0.500000 -i /s.mp4 -map 0:s:1 -map 0:t? -map_chapters -1", "-c:s:0 subrip", "-bsf:s:0 noise=drop="},
	} {
		got := strings.Join(muxSourceArgs(spec, i), " ")
		for _, want := range wants {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q in\n%s", want, got)
			}
		}
		if strings.Contains(got, "-bsf:a") {
			t.Errorf("only tracks moved earlier need a filter: %s", got)
		}
	}
}

func ffmpegGen(t *testing.T, args ...string) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg isn't available")
	}
	out, err := exec.Command("ffmpeg", append([]string{"-nostdin", "-v", "error", "-y"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg %v: %v\n%s", args, err, out)
	}
}

func firstPacket(t *testing.T, file, stream string) float64 {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", stream, "-show_entries", "packet=pts_time", "-read_intervals", "%+#1", "-of", "csv=p=0", file).Output()
	if err != nil {
		t.Fatalf("ffprobe: %v", err)
	}
	f, err := strconv.ParseFloat(strings.Trim(strings.TrimSpace(string(out)), ","), 64)
	if err != nil {
		t.Fatalf("ffprobe %s: %q", stream, out)
	}
	return f
}

func TestMuxFileKeepsTracksInTime(t *testing.T) {
	dir := t.TempDir()
	video, late, ts := filepath.Join(dir, "v.mkv"), filepath.Join(dir, "late.mka"), filepath.Join(dir, "a.ts")
	ffmpegGen(t, "-f", "lavfi", "-i", "testsrc2=s=160x90:r=25:d=4", "-c:v", "libx264", "-preset", "ultrafast", video)
	// A dub whose only track starts half a second in must not start at 0.
	ffmpegGen(t, "-itsoffset", "0.5", "-f", "lavfi", "-i", "sine=d=3", "-c:a", "flac", "-copyts", late)
	// MPEG-TS clocks start at 1.4 s; that is not a delay.
	ffmpegGen(t, "-f", "lavfi", "-i", "sine=d=4", "-c:a", "mp2", ts)
	info, err := ProbeMedia(context.Background(), ts, "", time.Minute)
	if err != nil || info.StartSec < 1 {
		t.Fatalf("TS start = %v, %v", info.StartSec, err)
	}

	out := filepath.Join(dir, "sub", "out.mkv")
	err = MuxFile(context.Background(), "", MuxSpec{
		Inputs: []MuxInput{
			{Src: video},
			{Src: late},
			{Src: ts, StartSec: info.StartSec},
			{Src: late, Delay: -time.Second},
		},
		Tracks: []MuxTrack{
			{Kind: MuxAudio, Input: 1, Codec: "FLAC"},
			{Kind: MuxAudio, Input: 2, Codec: "MP2"},
			{Kind: MuxAudio, Input: 3, Codec: "FLAC"},
		},
		DurationSec: 4,
	}, out, nil, "Show/out.mkv", nil)
	if err != nil {
		t.Fatal(err)
	}
	for stream, want := range map[string]float64{"v:0": 0, "a:0": 0.5, "a:1": 0, "a:2": 0} {
		if got := firstPacket(t, out, stream); got < want-0.03 || got > want+0.11 {
			t.Errorf("%s starts at %.3f, want %.3f", stream, got, want)
		}
	}
}

// What joining rewrites must not cost the tracks anything.
func TestMuxFileKeepsWhatTheSourcesSay(t *testing.T) {
	dir := t.TempDir()
	sub, font := filepath.Join(dir, "s.ass"), filepath.Join(dir, "f.ttf")
	if err := os.WriteFile(sub, []byte("[Script Info]\nScriptType: v4.00+\n\n[V4+ Styles]\nFormat: Name, Fontname, Fontsize\nStyle: Default,F,20\n\n[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\nDialogue: 0,0:00:01.00,0:00:02.00,Default,,0,0,0,,one\nDialogue: 0,0:00:07.00,0:00:08.00,Default,,0,0,0,,two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(font, bytes.Repeat([]byte("source"), 60000), 0o600); err != nil {
		t.Fatal(err)
	}
	meta := filepath.Join(dir, "meta")
	if err := os.WriteFile(meta, []byte(";FFMETADATA1\ntitle=Arquivo\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=5000\ntitle=Abertura\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	video, other := filepath.Join(dir, "v.mkv"), filepath.Join(dir, "o.mkv")
	gen := func(out, title string) {
		ffmpegGen(t, "-f", "lavfi", "-i", "testsrc2=s=160x90:r=24:d=10", "-f", "lavfi", "-i", "sine=d=10", "-i", sub, "-i", meta,
			"-map", "0", "-map", "1", "-map", "1", "-map", "2", "-map", "2", "-map_metadata", "3", "-map_chapters", "3",
			"-c:v", "libx264", "-preset", "ultrafast", "-bf", "2", "-c:a", "flac", "-c:s", "ass", "-disposition:a", "0", "-disposition:s:0", "0", "-disposition:s:1", "forced",
			"-metadata:s:a:0", "title="+title, "-metadata:s:a:0", "BPS=1234", "-metadata:s:s:1", "language=por",
			"-attach", font, "-metadata:s:t", "mimetype=font/ttf", "-metadata:s:t", "filename="+title+".ttf", out)
	}
	gen(video, "One")
	gen(other, "Other")
	out := filepath.Join(dir, "out.mkv")
	err := MuxFile(context.Background(), "", MuxSpec{
		Inputs: []MuxInput{{Src: video}, {Src: other}},
		Tracks: []MuxTrack{
			{Kind: MuxAudio, Input: 1}, {Kind: MuxAudio, Input: 1, Index: 1}, {Kind: MuxAudio},
			{Kind: MuxSubtitle, Index: 1}, {Kind: MuxSubtitle, Input: 1}, {Kind: MuxSubtitle, Input: 1, Index: 1},
		},
		Attachments: []int{0, 1},
		DurationSec: 10,
	}, out, nil, "out.mkv", nil)
	if err != nil {
		t.Fatal(err)
	}
	probe := func(args ...string) string {
		t.Helper()
		b, err := exec.Command("ffprobe", append([]string{"-v", "error", "-of", "csv=p=0"}, args...)...).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	// Every track, with all its packets, is as in its source.
	for to, from := range map[string][2]string{"v:0": {video, "v:0"}, "a:0": {other, "a:0"}, "a:1": {other, "a:1"}, "a:2": {video, "a:0"},
		"s:0": {video, "s:1"}, "s:1": {other, "s:0"}, "s:2": {other, "s:1"}, "t:0": {video, "t:0"}, "t:1": {other, "t:0"}} {
		for _, show := range []string{"packet=pts,duration,size,flags,data_hash", "stream=codec_name,avg_frame_rate,extradata_size,extradata_hash:stream_disposition=forced:stream_tags=title,language,BPS,filename,mimetype"} {
			got, want := probe("-show_data_hash", "md5", "-select_streams", to, "-show_entries", show, out), probe("-show_data_hash", "md5", "-select_streams", from[1], "-show_entries", show, from[0])
			if got != want {
				t.Errorf("%s (%s):\n%.300s\nwant\n%.300s", to, show, got, want)
			}
		}
	}
	// No track had the default flag: like any muxer, ffmpeg gives it to the
	// first of each kind, not to the first from each source.
	if got := strings.Fields(probe("-select_streams", "a", "-show_entries", "stream_disposition=default", out)); !slices.Equal(got, []string{"1", "0", "0"}) {
		t.Errorf("audio default flags = %v", got)
	}
	if got := probe("-show_entries", "format_tags=title:chapter=start_time,end_time:chapter_tags=title", out); got != "0.000000,5.000000,Abertura\nArquivo" {
		t.Errorf("chapters and title = %q", got)
	}
}

// A source that dies partway leaves ffmpeg with a full-length video and exit
// code 0, only with the rest of that source's tracks missing.
func TestMuxFileFailsWhenASourceDies(t *testing.T) {
	defer func(d int) { httpInputReconnectDelayMax = d }(httpInputReconnectDelayMax)
	httpInputReconnectDelayMax = 0 // one immediate retry, then give up
	dir := t.TempDir()
	video, audio := filepath.Join(dir, "v.mkv"), filepath.Join(dir, "a.mkv")
	ffmpegGen(t, "-f", "lavfi", "-i", "testsrc2=s=160x90:r=25:d=20", "-c:v", "libx264", "-preset", "ultrafast", video)
	ffmpegGen(t, "-f", "lavfi", "-i", "anoisesrc=d=20", "-c:a", "flac", audio)
	data, err := os.ReadFile(audio)
	if err != nil {
		t.Fatal(err)
	}
	half := int64(len(data) / 2)
	var died atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if died.Load() {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var off int64
		if s, ok := strings.CutPrefix(r.Header.Get("Range"), "bytes="); ok {
			off, _ = strconv.ParseInt(strings.TrimSuffix(s, "-"), 10, 64)
		}
		if off >= half { // the index at the end, read when opening
			http.ServeContent(w, r, "a.mkv", time.Time{}, bytes.NewReader(data))
			return
		}
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", strconv.FormatInt(int64(len(data))-off, 10))
		if off > 0 {
			w.Header().Set("Content-Range", "bytes "+strconv.FormatInt(off, 10)+"-"+strconv.Itoa(len(data)-1)+"/"+strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusPartialContent)
		}
		if _, err := w.Write(data[off:half]); err == nil {
			died.Store(true)
		}
		panic(http.ErrAbortHandler)
	}))
	defer srv.Close()

	out := filepath.Join(dir, "out.mkv")
	err = MuxFile(context.Background(), "", MuxSpec{
		Inputs:      []MuxInput{{Src: video, Name: "v.mkv"}, {Src: srv.URL + "/a.mkv", Name: "dub.mkv"}},
		Tracks:      []MuxTrack{{Kind: MuxAudio, Input: 1, Codec: "FLAC"}},
		DurationSec: 20,
	}, out, nil, "out.mkv", nil)
	if !errors.Is(err, ErrMergeSource) || !strings.Contains(err.Error(), "dub.mkv") {
		t.Fatalf("err = %v, want ErrMergeSource naming the source", err)
	}
	if _, serr := os.Stat(out); !os.IsNotExist(serr) {
		t.Fatalf("the cut file was kept: %v", serr)
	}
}

func TestRemoteOpener(t *testing.T) {
	data := make([]byte, 9<<20+123)
	for i := range data {
		data[i] = byte(i*7 + i>>11)
	}
	var ranged atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rng := r.Header.Get("Range"); rng != "" && !strings.HasSuffix(rng, "-") {
			ranged.Add(1)
		}
		http.ServeContent(w, r, "f.mkv", time.Time{}, bytes.NewReader(data))
	}))
	defer srv.Close()
	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}
	o := &RemoteOpener{Client: client, RemotePath: "Show/f.mkv", Size: int64(len(data)), Threads: 3, ChunkBytes: 1 << 20, RAMBytes: 8 << 20}
	read := func(off int64) {
		t.Helper()
		rc, err := o.Open(context.Background(), off)
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		got, err := io.ReadAll(rc)
		if err != nil || !bytes.Equal(got, data[off:]) {
			t.Fatalf("from %d: %d of %d bytes, %v", off, len(got), int64(len(data))-off, err)
		}
	}
	read(int64(len(data)) - 10) // the index at a file's end
	if n := ranged.Load(); n != 0 {
		t.Errorf("a short read opened %d extra connections", n)
	}
	read(0)
	read(1_000_003)
	if n := ranged.Load(); n < 10 {
		t.Errorf("only %d ranged requests: long reads should go parallel", n)
	}
}

// tones returns the pitch heard in each second of an audio track of file.
func tones(t *testing.T, file, stream string) (out []int) {
	t.Helper()
	const rate = 8000
	raw, err := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-i", file, "-map", "0:"+stream, "-af", "aresample=async=1:first_pts=0", "-ac", "1", "-ar", strconv.Itoa(rate), "-f", "s16le", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	for at := 0; at+rate*2 <= len(raw); at += rate * 2 {
		crossings, last, loud := 0, int16(0), false
		for i := at + rate/5*2; i < at+rate/5*8; i += 2 { // its middle
			v := int16(uint16(raw[i]) | uint16(raw[i+1])<<8)
			if last < 0 && v >= 0 {
				crossings++
			}
			loud = loud || v > 500
			last = v
		}
		if !loud {
			crossings = 0
		}
		out = append(out, int(float64(crossings)/0.6/100+0.5))
	}
	return out
}

// A source cut differently is put together again: its parts where they belong,
// the video's sound where it has nothing, and nothing of what is left out.
func TestMuxFileInParts(t *testing.T) {
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	// The video's own sound is at 400 Hz, and from its 10th second on at 600.
	video := func(name string, args ...string) {
		ffmpegGen(t, append(append([]string{"-f", "lavfi", "-i", "testsrc2=s=64x36:r=5:d=20", "-f", "lavfi", "-i", "sine=f=400:r=48000:d=10", "-f", "lavfi", "-i", "sine=f=600:r=48000:d=10",
			"-filter_complex", "[1:a][2:a]concat=n=2:v=0:a=1[a]", "-map", "0:v", "-map", "[a]", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac"}, args...), at(name))...)
	}
	video("v.mkv")
	video("late.mkv", "-output_ts_offset", "1")
	// The source has 6 s at 800 Hz, 3 s at 1200 Hz that the video lacks, and 6 s
	// at 1600 Hz. A line begins at each second.
	var lines strings.Builder
	for i := range 15 {
		fmt.Fprintf(&lines, "%d\n00:00:%02d,200 --> 00:00:%02d,800\nline %d\n\n", i+1, i, i, i)
	}
	lines.WriteString("16\n00:00:08,300 --> 00:00:09,300\nline 8.3\n\n") // most of it is cut out
	lines.WriteString("17\n00:00:08,900 --> 00:00:10,500\nline 8.9\n\n") // most of it is of the next part
	if err := os.WriteFile(at("s.srt"), []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	hole := ""
	source := func(name, layout string, rate int, codec ...string) string {
		var in []string
		for _, s := range []string{"f=800:d=6", "f=1200:d=3", "f=1600:d=6"} {
			in = append(in, "-f", "lavfi", "-i", "sine="+s+":r="+strconv.Itoa(rate))
		}
		in = append(in, "-i", at("s.srt"), "-filter_complex", "[0:a][1:a][2:a]concat=n=3:v=0:a=1,"+hole+"aformat=channel_layouts="+layout+"[a]", "-map", "[a]")
		if !strings.HasSuffix(name, ".ts") {
			in = append(in, "-map", "3", "-c:s", "srt")
		}
		ffmpegGen(t, append(append(in, codec...), at(name))...)
		return at(name)
	}
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer srv.Close()
	source("s.ts", "stereo", 48000, "-c:a", "aac")
	source("ac3.mkv", "5.1(side)", 48000, "-c:a", "ac3")
	hole = "aselect='not(between(t,2,4))',"
	source("hole.mkv", "stereo", 48000, "-c:a", "flac")
	hole = ""
	parts := []MuxPart{{Start: 0, End: 2, Video: true}, {Start: 2, End: 8, Later: 2}, {Start: 8, End: 12, Video: true}, {Start: 12, End: 18, Later: 3}, {Start: 18, End: 20, Video: true}}
	const usual = "[4 4 8 8 8 8 8 8 4 4 6 6 16 16 16 16 16 16 6 6]"
	for _, c := range []struct {
		name, codec    string
		in             MuxInput
		channels, rate int
		want           string
		heard          string
	}{
		{"flac", "FLAC", MuxInput{Src: source("flac.mkv", "mono", 44100, "-c:a", "flac")}, 1, 44100, "flac,44100,1", usual},
		{"5.1", "AC3", MuxInput{Src: srv.URL + "/ac3.mkv"}, 6, 48000, "opus,48000,6", usual},
		{"ts", "AAC", MuxInput{Src: srv.URL + "/s.ts", StartSec: firstPacket(t, at("s.ts"), "a:0")}, 2, 48000, "opus,48000,2", usual},
		{"hole", "FLAC", MuxInput{Src: at("hole.mkv")}, 2, 48000, "flac,48000,2", "[4 4 8 8 0 0 8 8 4 4 6 6 16 16 16 16 16 16 6 6]"},
		{"late", "FLAC", MuxInput{Src: at("flac.mkv"), VideoStartSec: 1}, 1, 44100, "flac,44100,1", "[0 4 8 8 8 8 8 8 4 4 4 6 16 16 16 16 16 16 6 6]"},
	} {
		c.in.Name, c.in.Parts = c.name, parts
		film, own := "/v.mkv", "[4 4 4 4 4 4 4 4 4 4 6 6 6 6 6 6 6 6 6 6]"
		if c.in.VideoStartSec > 0 {
			film, own = "/late.mkv", "[0 4 4 4 4 4 4 4 4 4 4 6 6 6 6 6 6 6 6 6 6]"
		}
		spec := MuxSpec{DurationSec: 20, Inputs: []MuxInput{{Src: srv.URL + film, Name: "video"}, c.in}, Tracks: []MuxTrack{
			{Kind: MuxAudio, Input: 1, Codec: c.codec, Channels: c.channels, SampleRate: c.rate, Language: "por", Title: "Dub", SetDefault: true, Default: true},
			{Kind: MuxAudio, Input: 0, Codec: "AAC", SetDefault: true},
		}}
		if c.name != "ts" {
			spec.Tracks = append(spec.Tracks, MuxTrack{Kind: MuxSubtitle, Input: 1, Codec: "SRT"}, MuxTrack{Kind: MuxSubtitle, Input: 1, Codec: "PGS"})
		}
		out := at(c.name + ".out.mkv")
		if err := MuxFile(t.Context(), "", spec, out, nil, "x", nil); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := fmt.Sprint(tones(t, out, "a:0")); got != c.heard {
			t.Errorf("%s: heard %s, want %s", c.name, got, c.heard)
		}
		if got := fmt.Sprint(tones(t, out, "a:1")); got != own {
			t.Errorf("%s: of the video itself %s", c.name, got)
		}
		probe := func(args ...string) string {
			b, err := exec.Command("ffprobe", append(append([]string{"-v", "error", "-of", "csv=p=0"}, args...), out)...).Output()
			if err != nil {
				t.Fatal(err)
			}
			return strings.Join(strings.Fields(string(b)), " ")
		}
		if got := probe("-select_streams", "a:0", "-show_entries", "stream=codec_name,sample_rate,channels:stream_tags=language,title:stream_disposition=default"); got != c.want+",1,por,Dub" {
			t.Errorf("%s: the track is %s", c.name, got)
		}
		if c.name == "ts" {
			continue
		}
		if got, want := probe("-select_streams", "s:0", "-show_entries", "packet=pts_time,duration_time"),
			"2.200000,0.600000 3.200000,0.600000 4.200000,0.600000 5.200000,0.600000 6.200000,0.600000 7.200000,0.600000 12.000000,1.500000 12.200000,0.600000 13.200000,0.600000 14.200000,0.600000 15.200000,0.600000 16.200000,0.600000 17.200000,0.600000"; got != want {
			t.Errorf("%s: lines at\n%s\nwant\n%s", c.name, got, want)
		}
		// Of pictures, all go on: one may be what takes another off the screen.
		if got := strings.Fields(probe("-select_streams", "s:1", "-show_entries", "packet=pts_time")); len(got) != 17 || !slices.IsSorted(got[6:]) || got[6] != "12.000000" || got[10] != "12.000000" || got[11] != "12.200000" {
			t.Errorf("%s: pictures at %s", c.name, got)
		}
	}
}
