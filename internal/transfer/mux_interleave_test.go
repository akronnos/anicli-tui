package transfer

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// slowFile serves a file at about rate bytes a second.
func slowFile(t *testing.T, p string, rate int) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, err := os.Open(p)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer f.Close()
		http.ServeContent(w, r, "x.mkv", time.Time{}, throttled{f, rate})
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/x.mkv"
}

type throttled struct {
	*os.File
	rate int
}

func (s throttled) Read(p []byte) (int, error) {
	n, err := s.File.Read(p[:min(len(p), max(1, s.rate/50))])
	time.Sleep(time.Duration(n) * time.Second / time.Duration(s.rate))
	return n, err
}

// WriterTo of *os.File would skip Read.
func (s throttled) WriteTo(w io.Writer) (int64, error) {
	return io.Copy(w, struct{ io.Reader }{s})
}

// trackLag returns how far, at most, the packets of a stream are written
// before and after the video they play with, in seconds.
func trackLag(t *testing.T, file, stream string) (early, late float64) {
	t.Helper()
	read := func(sel string) (pts, pos []float64) {
		out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", sel, "-show_entries", "packet=pts_time,pos", "-of", "csv=p=0", file).Output()
		if err != nil {
			t.Skip("ffprobe isn't available")
		}
		for _, l := range strings.Fields(string(out)) {
			f := strings.Split(l, ",")
			a, err1 := strconv.ParseFloat(f[0], 64)
			b, err2 := strconv.ParseFloat(f[1], 64)
			if err1 == nil && err2 == nil {
				pts, pos = append(pts, a), append(pos, b)
			}
		}
		return pts, pos
	}
	vpts, vpos := read("v:0")
	pts, pos := read(stream)
	if len(pts) == 0 || len(vpts) == 0 {
		t.Fatalf("no packets in %s of %s", stream, file)
	}
	for i := range pts {
		k := max(0, sort.SearchFloat64s(vpos, pos[i])-1)
		early, late = max(early, pts[i]-vpts[k]), max(late, vpts[k]-pts[i])
	}
	return early, late
}

func TestMuxKeepsTracksNextToTheVideo(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg isn't available")
	}
	dir := t.TempDir()
	const seconds = 600
	var srt strings.Builder
	at := func(s int) string { return fmt.Sprintf("00:%02d:%02d,000", s/60, s%60) }
	for i, s := 1, 2; s < seconds-5; i++ {
		fmt.Fprintf(&srt, "%d\n%s --> %s\nline %d\n\n", i, at(s), at(s+2), i)
		if s += 4; s == 202 {
			s = 380 // a long silence
		}
	}
	sub := filepath.Join(dir, "s.srt")
	if err := os.WriteFile(sub, []byte(srt.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	signs := filepath.Join(dir, "signs.srt")
	if err := os.WriteFile(signs, []byte("1\n00:00:05,000 --> 00:00:06,000\nsign\n\n2\n00:08:20,000 --> 00:08:21,000\nsign\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	video, other := filepath.Join(dir, "v.mkv"), filepath.Join(dir, "o.mkv")
	d := strconv.Itoa(seconds)
	for out, size := range map[string]string{video: "160x90", other: "64x36"} {
		if b, err := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s="+size+":r=2:d="+d, "-f", "lavfi", "-i", "sine=r=8000:d="+d, "-i", sub, "-i", signs,
			"-map", "0", "-map", "1", "-map", "2", "-map", "3", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "flac", "-c:s", "srt", out).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, b)
		}
	}
	size := func(p string) int { st, _ := os.Stat(p); return int(st.Size()) }
	for name, tc := range map[string]struct {
		videoIn, otherIn string
		tracks           []MuxTrack
		check            []string
	}{
		"slow subtitles":            {video, slowFile(t, other, size(other)/3), []MuxTrack{{Kind: MuxAudio}, {Kind: MuxSubtitle, Input: 1}}, []string{"a:0", "s:0"}},
		"slow dub":                  {video, slowFile(t, other, size(other)/3), []MuxTrack{{Kind: MuxAudio, Input: 1}}, []string{"a:0"}},
		"subtitles of both":         {video, other, []MuxTrack{{Kind: MuxAudio}, {Kind: MuxSubtitle, Input: 1}, {Kind: MuxSubtitle}, {Kind: MuxSubtitle, Index: 1}}, []string{"a:0", "s:0", "s:1", "s:2"}},
		"slow dub and subtitles":    {video, slowFile(t, other, size(other)/3), []MuxTrack{{Kind: MuxAudio, Input: 1}, {Kind: MuxSubtitle, Input: 1}}, []string{"a:0", "s:0"}},
		"slow video":                {slowFile(t, video, size(video)/3), other, []MuxTrack{{Kind: MuxAudio}, {Kind: MuxSubtitle, Input: 1}}, []string{"a:0", "s:0"}},
		"slow video, bare subtitle": {slowFile(t, video, size(video)/3), sub, []MuxTrack{{Kind: MuxAudio}, {Kind: MuxSubtitle, Input: 1}}, []string{"a:0", "s:0"}},
		"all local":                 {video, other, []MuxTrack{{Kind: MuxAudio}, {Kind: MuxSubtitle, Input: 1}}, []string{"a:0", "s:0"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "out.mkv")
			spec := MuxSpec{Inputs: []MuxInput{{Src: tc.videoIn, Name: "v"}, {Src: tc.otherIn, Name: "o"}}, Tracks: tc.tracks, DurationSec: seconds}
			began := time.Now()
			if err := MuxFile(context.Background(), "", spec, out, nil, "x", nil); err != nil {
				t.Fatal(err)
			}
			for _, s := range tc.check {
				early, late := trackLag(t, out, s)
				t.Logf("%s: early %.1f s, late %.1f s (%.1f s to merge)", s, early, late, time.Since(began).Seconds())
				if early > 5 || late > 5 {
					t.Errorf("%s is written up to %.0f s before and %.0f s after its video", s, early, late)
				}
			}
		})
	}
}
