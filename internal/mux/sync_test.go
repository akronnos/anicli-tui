package mux

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// soundtrack is 80 s of noise whose loudness wanders: the same seed is the
// same audio in every release.
const soundtrack = "anoisesrc=d=80:c=pink:r=48000:a=0.5:s=7,volume='0.2+0.8*abs(sin(t*1.7)*sin(t*0.31))':eval=frame"

// makeRelease writes an 80 s episode whose audio is the soundtrack after
// filter (Japanese) and a dub over it (Portuguese), with a Portuguese
// subtitle.
func makeRelease(t *testing.T, p, filter string) {
	t.Helper()
	sub := write(t, filepath.Join(t.TempDir(), "s.srt"), strings.ReplaceAll(srt, "%", "subtitle"))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	ffmpeg(t, "-f", "lavfi", "-i", "testsrc2=s=64x36:r=5:d=80", "-f", "lavfi", "-i", soundtrack, "-i", sub,
		"-filter_complex", "[1:a]"+filter+",asplit[jpn][m];[m]volume=-12dB[under];anoisesrc=d=80:c=white:a=0.2:s=3[voices];[voices][under]amix=inputs=2:normalize=0[por]",
		"-map", "0:v", "-map", "[jpn]", "-map", "[por]", "-map", "2:s",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "flac", "-c:s", "srt",
		"-metadata:s:a:0", "language=jpn", "-metadata:s:a:1", "language=por", "-metadata:s:s:0", "language=por", p)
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
	// Episode 2 lacks 2 s at 40 s, as a TV cut would.
	makeRelease(t, filepath.Join(dubs, "[TV] Show - 02.mkv"), "atrim=0:40,asetpts=PTS-STARTPTS[a];[1:a]atrim=42,asetpts=PTS-STARTPTS[b];[a][b]concat=n=2:v=0:a=1")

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
	if cut := two.DifferentCut(); !strings.Contains(cut, "[TV] Show - 02.mkv changes between 00:15 and 00:47 (from +0.00 s to +2.00 s)") || two.Sync() != "same as the video (up to the change)" {
		t.Errorf("episode 2: cut %q, sync %q", cut, two.Sync())
	}

	// The merged file plays the dub and its subtitle 0.75 s later.
	res, err := p.Download(ctx, DownloadOptions{DestDir: filepath.Join(dir, "out")})
	if err != nil || len(res.Files) != 2 {
		t.Fatalf("download: %v %+v", err, res)
	}
	if got := ffprobeStart(t, res.Files[0], "a:0"); got != "0.750000" {
		t.Errorf("the dub starts at %s", got)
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
