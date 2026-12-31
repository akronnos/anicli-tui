package mux

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/avsync"
	"anicli-tui/internal/inspect"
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
	if n := two.Remarks(); len(two.Notes()) != 0 || len(n) != 2 || n[0] != "[TV] Show - 02.mkv was cut differently, and is put in step part by part: at 00:00 it lacks 1.0 s; at 00:40 it lacks 2.0 s" || n[1] != "the video's own audio plays where the source has nothing" {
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
	if j := alone.Jobs[0]; j.Err != nil || len(j.Notes()) != 0 || len(j.Remarks()) != 1 || !strings.Contains(j.Remarks()[0], "part by part") {
		t.Errorf("subtitles alone: %v, notes %q, remarks %q", j.Err, j.Notes(), j.Remarks())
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

// A special that goes with the video only for being the one of its source has to
// sound like it.
func TestTheOnlySpecialHasToSoundTheSame(t *testing.T) {
	dir := t.TempDir()
	const ova = "Show.S00E01.1080p.mkv"
	of := func(name string) string { return filepath.Join(dir, name) }
	another := "anullsink;" + strings.Replace(soundtrack, "s=7", "s=99", 1)
	makeRelease(t, of("BD/"+ova), "anull")
	makeRelease(t, of("A/Show - 10.5.mkv"), "atrim=0.75,asetpts=PTS-STARTPTS")
	makeRelease(t, of("B/Show - 10.5.mkv"), another)
	for _, name := range []string{"A/Show - 01.mkv", "A/Show - 02.mkv", "B/Show - 01.mkv", "B/Show - 02.mkv"} { // never read
		write(t, of(name), "x")
	}
	opts := func(sync bool, from ...string) Options {
		o := Options{Video: []string{paths.FormatLocalTarget(of("BD"))}, Sync: sync}
		for _, f := range from {
			o.Subs.Targets = append(o.Subs.Targets, paths.FormatLocalTarget(of(f)))
		}
		return o
	}
	ctx := context.Background()

	p := prepared(t, ctx, opts(true, "A", "B"))
	if len(p.Jobs) != 1 || len(p.Jobs[0].pair.subs) != 1 || !strings.HasSuffix(p.Jobs[0].pair.subs[0].item.Path, "A/Show - 10.5.mkv") {
		t.Fatalf("with one that is the same and one that isn't: %q", pairsOf(p))
	}
	if j := p.Jobs[0]; j.Err != nil || !j.Checked() || j.Sync() != "+0.75 s" || len(j.Notes()) != 0 {
		t.Errorf("err %v, sync %q, notes %q", j.Err, j.Sync(), j.Notes())
	}

	p = prepared(t, ctx, opts(true, "B"))
	reason := ""
	for _, u := range p.Unpaired {
		if u.Video {
			reason = u.Reason
		}
	}
	if len(p.Jobs) != 0 || reason != "Show - 10.5.mkv is the only special of the source, but its audio is different: match them by hand if they are the same" {
		t.Fatalf("another special: %q, %q", pairsOf(p), reason)
	}
	// By hand it goes in, whatever it sounds like, and stays so.
	p.Match(give(t, p, ova, "10.5.mkv"))
	if err := p.Analyze(ctx); err != nil || len(p.Jobs) != 1 || p.Jobs[0].Err != nil || len(p.Jobs[0].Notes()) != 1 || !strings.Contains(p.Jobs[0].Notes()[0], "didn't match the video's anywhere") {
		t.Errorf("by hand: %v, %q", err, pairsOf(p))
	}

	// Without comparing them, it is told that they may not be the same.
	p = prepared(t, ctx, opts(false, "B"))
	if len(p.Jobs) != 1 || len(p.Jobs[0].Notes()) != 1 || !strings.Contains(p.Jobs[0].Notes()[0], "check that it is the same") {
		t.Errorf("not measured: %q", pairsOf(p))
	}
}

// Where the audio couldn't be read, it tells nothing: the special stays, with a
// warning.
func TestTheOnlySpecialWithoutAudioToCompare(t *testing.T) {
	for _, c := range []struct {
		m    measured
		drop bool
	}{{measured{err: errors.New("no audio")}, false}, {measured{}, true}} {
		p := planOf([]string{"Show.S00E01.mkv"}, role{name: "audio"}, testRole("subtitle", []string{"Show - 01.mkv", "Show - 10.5.mkv"}))
		j := p.Jobs[0]
		j.info = map[*file]inspect.VideoInfo{j.pair.video: {DurationSec: 1500}}
		j.synced = map[*file]measured{j.pair.subs[0].file: c.m}
		if p.dropUnlike() != c.drop || (len(p.Jobs) == 0) != c.drop {
			t.Errorf("%+v: %q", c.m, pairsOf(p))
		}
	}
}

func TestAlike(t *testing.T) {
	at := func(delays ...float64) (out []avsync.Point) { // at 10%, 50% and 90% of 1000 s
		for i, d := range delays {
			if !math.IsNaN(d) {
				out = append(out, avsync.Point{At: 100 + 400*float64(i), Delay: d})
			}
		}
		return out
	}
	no := math.NaN()
	for what, c := range map[string]struct {
		res  avsync.Result
		want bool
	}{
		"all of it":                          {avsync.Result{Points: at(1, 1, 1)}, true},
		"all but the end":                    {avsync.Result{Points: at(1, 1, no)}, true},
		"nothing":                            {avsync.Result{}, false},
		"the opening":                        {avsync.Result{Points: at(1, no, no)}, false},
		"the middle alone":                   {avsync.Result{Points: at(no, 1, no)}, false},
		"the opening and the ending":         {avsync.Result{Points: at(1, no, 1)}, false},
		"at another speed":                   {avsync.Result{Points: at(1, 21, 41), Change: &avsync.Change{Gradual: true}}, true},
		"a cut, all of it found":             {avsync.Result{Points: at(1, 1, 5), Change: &avsync.Change{}, Sections: make([]avsync.Section, 2)}, true},
		"delays that no cut can account for": {avsync.Result{Points: at(1, 7, 3), Change: &avsync.Change{}}, false},
	} {
		if got := (measured{res: c.res}).alike(1000); got != c.want {
			t.Errorf("%s: %v", what, got)
		}
	}
}
