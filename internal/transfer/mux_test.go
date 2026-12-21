package transfer

import (
	"bytes"
	"context"
	"errors"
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
		t.Skip("ffmpeg indisponível")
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
	if err := os.WriteFile(sub, []byte("[Script Info]\nScriptType: v4.00+\n\n[V4+ Styles]\nFormat: Name, Fontname, Fontsize\nStyle: Default,F,20\n\n[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\nDialogue: 0,0:00:01.00,0:00:02.00,Default,,0,0,0,,um\nDialogue: 0,0:00:07.00,0:00:08.00,Default,,0,0,0,,dois\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(font, bytes.Repeat([]byte("fonte"), 60000), 0o600); err != nil {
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
	gen(video, "Um")
	gen(other, "Outro")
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
		Inputs:      []MuxInput{{Src: video, Name: "v.mkv"}, {Src: srv.URL + "/a.mkv", Name: "dublagem.mkv"}},
		Tracks:      []MuxTrack{{Kind: MuxAudio, Input: 1, Codec: "FLAC"}},
		DurationSec: 20,
	}, out, nil, "out.mkv", nil)
	if !errors.Is(err, ErrMergeSource) || !strings.Contains(err.Error(), "dublagem.mkv") {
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
