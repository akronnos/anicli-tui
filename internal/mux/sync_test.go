package mux

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/avsync"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// soundtrack is 80 s of noise whose loudness wanders: the same seed is the
// same audio in every release.
const soundtrack = "anoisesrc=d=80:c=pink:r=48000:a=0.5:s=7,volume='0.2+0.8*abs(sin(t*1.7)*sin(t*0.31))':eval=frame"

// makeRelease writes an 80 s episode whose audio is the soundtrack after
// filter (Japanese) and a dub over it (Portuguese), with a Portuguese
// subtitle. extra are more options of ffmpeg.
func makeRelease(t *testing.T, p, filter string, extra ...string) {
	t.Helper()
	sub := write(t, filepath.Join(t.TempDir(), "s.srt"), strings.ReplaceAll(srt, "%", "subtitle"))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	args := append([]string{"-f", "lavfi", "-i", "testsrc2=s=64x36:r=5:d=80", "-f", "lavfi", "-i", soundtrack, "-i", sub,
		"-filter_complex", "[1:a]" + filter + ",asplit[jpn][m];[m]volume=-12dB[under];anoisesrc=d=80:c=white:a=0.2:s=3[voices];[voices][under]amix=inputs=2:normalize=0[por]",
		"-map", "0:v", "-map", "[jpn]", "-map", "[por]", "-map", "2:s",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "flac", "-c:s", "srt",
		"-metadata:s:a:0", "language=jpn", "-metadata:s:a:1", "language=por", "-metadata:s:s:0", "language=por"}, extra...)
	ffmpeg(t, append(args, p)...)
}

func TestSyncFromTheAudio(t *testing.T) {
	dir := t.TempDir()
	videos, dubs := filepath.Join(dir, "BD"), filepath.Join(dir, "TV")
	for _, ep := range []string{"01", "02"} {
		makeRelease(t, filepath.Join(videos, "[BD] Show - "+ep+".mkv"), "anull")
	}
	// The TV release starts 0.75 s into the episode: it must play that much
	// later.
	makeRelease(t, filepath.Join(dubs, "[TV] Show - 01.mkv"), "atrim=0.75,asetpts=PTS-STARTPTS")
	// Episode 2 lacks the first second and 2 s at 40 s, as a TV cut would.
	makeRelease(t, filepath.Join(dubs, "[TV] Show - 02.mkv"), "atrim=1:40,asetpts=PTS-STARTPTS[a];[1:a]atrim=42,asetpts=PTS-STARTPTS[b];[a][b]concat=n=2:v=0:a=1",
		"-c:a", "aac", "-metadata:s:a:1", "title=Dub")

	opts := Options{
		Video: []string{paths.FormatLocalTarget(videos)},
		Audio: TrackSource{Targets: []string{paths.FormatLocalTarget(dubs)}, Langs: []string{"por"}, Keep: true},
		Subs:  TrackSource{Targets: []string{paths.FormatLocalTarget(dubs)}},
		Sync:  true,
	}
	ctx := context.Background()
	p := prepared(t, ctx, opts)
	if len(p.Jobs) != 2 {
		t.Fatalf("%d jobs", len(p.Jobs))
	}
	one, two := p.Jobs[0], p.Jobs[1]
	if one.Err != nil || one.DifferentCut() != "" || one.Sync() != "+0.75 s" || strings.Contains(one.Tracks(), " ms") || len(one.Notes()) != 0 {
		t.Errorf("episode 1: err %v, cut %q, sync %q, tracks %q, notes %q", one.Err, one.DifferentCut(), one.Sync(), one.Tracks(), one.Notes())
	}
	for _, in := range one.spec.Inputs[1:] {
		if d := in.Delay; d < 748*time.Millisecond || d > 752*time.Millisecond {
			t.Errorf("episode 1 plays %s %s later", in.Name, d)
		}
	}
	if two.Err != nil || two.DifferentCut() != "" || two.Sync() != "+1.00 s from 00:01 on, +3.00 s from 00:42 on" || !strings.Contains(two.Tracks(), "audio por “Dub” AAC → Opus") {
		t.Errorf("episode 2: err %v, cut %q, sync %q, tracks %q", two.Err, two.DifferentCut(), two.Sync(), two.Tracks())
	}
	if n := two.Notes(); len(n) != 2 || n[0] != "[TV] Show - 02.mkv was cut differently, and is put in step part by part: at 00:00 it lacks 1.0 s; at 00:40 it lacks 2.0 s" || n[1] != "the video's own audio plays where the source has nothing" {
		t.Errorf("episode 2 notes %q", n)
	}
	for _, tr := range two.spec.Tracks {
		if tr.Input != 0 && tr.Kind == transfer.MuxAudio && (tr.Language != "por" || tr.Title != "Dub" || tr.Channels != 1 || tr.SampleRate != 48000) {
			t.Errorf("episode 2 is given the dub %+v", tr)
		}
	}
	// Its subtitles alone need no sound to fill in.
	alone := prepared(t, ctx, Options{
		Video: []string{paths.FormatLocalTarget(filepath.Join(videos, "[BD] Show - 02.mkv"))},
		Subs:  TrackSource{Targets: []string{paths.FormatLocalTarget(filepath.Join(dubs, "[TV] Show - 02.mkv"))}},
		Sync:  true,
	})
	if j := alone.Jobs[0]; j.Err != nil || len(j.Notes()) != 1 || !strings.Contains(j.Notes()[0], "part by part") {
		t.Errorf("subtitles alone: %v, notes %q", j.Err, j.Notes())
	}

	// The merged file plays the dub and its subtitle 0.75 s later.
	res, err := p.Download(ctx, DownloadOptions{DestDir: filepath.Join(dir, "out")})
	if err != nil || len(res.Files) != 2 {
		t.Fatalf("download: %v %+v", err, res)
	}
	if got := ffprobeStart(t, res.Files[0], "a:0"); got != "0.750000" {
		t.Errorf("the dub starts at %s", got)
	}
	// That of episode 2 is in step all through, and so are its subtitles.
	whole := avsync.Options{FFmpeg: "ffmpeg", Ref: avsync.Track{Src: filepath.Join(videos, "[BD] Show - 02.mkv"), Duration: 80}, Other: avsync.Track{Src: res.Files[1], Duration: 80}}
	if r, err := avsync.Measure(ctx, whole); err != nil || len(r.Points) != 3 || r.Change != nil || math.Abs(r.Delay) > 0.002 {
		t.Errorf("merged episode 2: %+v, %v", r, err)
	}

	// A typed delay is used as it is; the subtitles are still measured.
	opts.Audio.Delays = []time.Duration{500 * time.Millisecond}
	opts.Video = []string{paths.FormatLocalTarget(filepath.Join(videos, "[BD] Show - 01.mkv"))}
	p = prepared(t, ctx, opts)
	j := p.Jobs[0]
	if !strings.Contains(j.Tracks(), "audio por “TV” FLAC +500 ms") || j.Sync() != "+0.75 s" {
		t.Errorf("typed delay: tracks %q, sync %q", j.Tracks(), j.Sync())
	}
	var kinds []transfer.MuxTrackKind
	for _, tr := range j.tracks {
		if tr.synced {
			kinds = append(kinds, tr.kind)
		}
	}
	if len(kinds) != 1 || kinds[0] != transfer.MuxSubtitle {
		t.Errorf("measured: %v", kinds)
	}

	// Without Sync, nothing is measured.
	opts.Sync, opts.Audio.Delays = false, nil
	p = prepared(t, ctx, opts)
	if j := p.Jobs[0]; j.Sync() != "" || len(j.synced) != 0 {
		t.Errorf("measured without Sync: %q", j.Sync())
	}
}

func TestInParts(t *testing.T) {
	video := func(from, to float64) transfer.MuxPart { return transfer.MuxPart{Start: from, End: to, Video: true} }
	sec := func(from, to, delay float64) avsync.Section {
		return avsync.Section{Start: from, End: to, Delay: delay}
	}
	part := func(from, to, later float64) transfer.MuxPart {
		return transfer.MuxPart{Start: from, End: to, Later: later}
	}
	for _, c := range []struct {
		name          string
		sections      []avsync.Section
		video, source float64
		start, shift  float64
		want          []transfer.MuxPart
		says          string
	}{
		{"it lacks the opening", []avsync.Section{sec(0, 190, 0), sec(280, 1400, 90)}, 1400, 1310, 0, 0,
			[]transfer.MuxPart{part(0, 190, 0), video(190, 280), part(280, 1400, 90)}, "at 03:10 it lacks 1 min 30 s"},
		{"it has more", []avsync.Section{sec(0, 600, 0), sec(600, 1400, -12.3)}, 1400, 1412.3, 0, 0,
			[]transfer.MuxPart{part(0, 600, 0), part(600, 1400, -12.3)}, "at 10:00 it has 12.3 s more, which are cut out"},
		{"it lacks both ends", []avsync.Section{sec(0, 100, 5), sec(103, 1400, 8)}, 1400, 1380, 0, 0,
			[]transfer.MuxPart{video(0, 5), part(5, 100, 5), video(100, 103), part(103, 1388, 8), video(1388, 1400)},
			"at 00:00 it lacks 5.0 s; at 01:40 it lacks 3.0 s; at 23:08 it lacks 12.0 s"},
		{"hardly anything at the ends", []avsync.Section{sec(0, 100, 0.05), sec(103, 1400, 3.05)}, 1400, 1396.5, 0, 0,
			[]transfer.MuxPart{part(0, 100, 0.05), video(100, 103), part(103, 1400, 3.05)}, "at 01:40 it lacks 3.0 s"},
		{"two frames less", []avsync.Section{sec(0, 163, 0), sec(163.0834, 1400, 0.0834)}, 1400, 1399.9166, 0, 0,
			[]transfer.MuxPart{part(0, 163, 0), part(163, 1400, 0.0834)}, "at 02:43 it lacks 0.08 s"},
		{"other clocks", []avsync.Section{sec(0, 100, 0), sec(102, 1400, 2)}, 1400, 1398, 0.5, 0.2,
			[]transfer.MuxPart{part(0, 100.5, 0.2), video(100.5, 102.5), part(102.5, 1400.5, 2.2)}, "at 01:41 it lacks 2.0 s"},
		{"a section that it hasn't", []avsync.Section{sec(0, 100, 0), sec(100, 200, -3), sec(200, 1400, 0)}, 1400, 150, 0, 0,
			[]transfer.MuxPart{part(0, 100, 0), part(100, 147, -3), video(147, 1400)}, "at 01:40 it has 3.0 s more, which are cut out; at 02:27 it lacks 20 min 53 s"},
	} {
		m := measured{res: avsync.Result{Sections: c.sections}, shift: c.shift, videoStart: c.start}
		m.parts = m.inParts(c.video, c.source)
		same := len(m.parts) == len(c.want)
		for i := range min(len(m.parts), len(c.want)) {
			g, w := m.parts[i], c.want[i]
			same = same && g.Video == w.Video && math.Abs(g.Start-w.Start) < 1e-6 && math.Abs(g.End-w.End) < 1e-6 && math.Abs(g.Later-w.Later) < 1e-6
		}
		if says := "x was cut differently, and is put in step part by part: " + c.says; !same || m.describeParts("x") != says {
			t.Errorf("%s:\n%+v\nwant\n%+v\n%s", c.name, m.parts, c.want, m.describeParts("x"))
		}
	}
}
