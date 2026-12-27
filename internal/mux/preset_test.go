package mux

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/config"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

// makeDub writes a video with audio tracks in langs and the subtitles
// makeSubbed takes.
func makeDub(t *testing.T, p string, langs []string, subs ...string) {
	t.Helper()
	tmp := t.TempDir()
	audio, text := makeVideo(t, filepath.Join(tmp, "a.mkv"), "4", langs...), filepath.Join(tmp, "s.mkv")
	if len(subs) == 0 {
		subs = []string{"eng/x"}
		defer ffmpeg(t, "-i", audio, "-map", "0:v", "-map", "0:a", "-c", "copy", p)
	}
	makeSubbed(t, text, subs...)
	write(t, p, "")
	ffmpeg(t, "-i", audio, "-i", text, "-map", "0:v", "-map", "0:a", "-map", "1:s", "-c", "copy", p)
}

// Japanese audio of the video and Portuguese of the other source, with the
// subtitles of both, without choosing anything.
func TestDualPreset(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dir := t.TempDir()
	video, other := filepath.Join(dir, "v"), filepath.Join(dir, "o")
	for i, o := range []struct {
		langs []string
		subs  []string
	}{
		{[]string{"jpn", "por"}, []string{"!por/Placas", "por/Completa"}},
		{[]string{"eng"}, []string{"por/Completa"}},
		{[]string{"und"}, []string{"por/Completa"}}, // may well be Japanese
		{[]string{"eng"}, nil},
	} {
		n := fmt.Sprintf("Show - 0%d.mkv", i+1)
		makeDub(t, filepath.Join(video, n), []string{"eng", "jpn"}, "eng/Full", "!eng/Signs")
		makeDub(t, filepath.Join(other, n), o.langs, o.subs...)
	}
	preset, ok := config.Settings{}.FindMuxPreset("dual")
	if !ok {
		t.Fatal("no dual preset")
	}
	audio, subs := PresetSources(preset, nil, []string{other}) // one source is enough
	p := prepared(t, ctx, Options{Video: []string{video}, Audio: audio, Subs: subs, Resolve: player.ResolveOptions{TempDir: t.TempDir()}})
	if len(p.Jobs) != 4 {
		t.Fatalf("%d jobs", len(p.Jobs))
	}
	for i, want := range []string{
		"audio jpn FLAC (of the video) · audio por FLAC · subtitle por “Placas” SRT · subtitle por “Completa” SRT · subtitle eng “Full” SRT (of the video) · subtitle eng “Signs” SRT (of the video)",
		"audio jpn FLAC (of the video) · subtitle por SRT · subtitle eng “Full” SRT (of the video) · subtitle eng “Signs” SRT (of the video)",
		"audio jpn FLAC (of the video) · subtitle por SRT · subtitle eng “Full” SRT (of the video) · subtitle eng “Signs” SRT (of the video)",
	} {
		if j := p.Jobs[i]; j.Err != nil || j.Tracks() != "video H.264 90p · "+want {
			t.Errorf("episode %d: %v\n%s\nwant\n%s", i+1, j.Err, j.Tracks(), want)
		}
		if n := strings.Join(p.Jobs[i].Notes(), "; "); (n == "") != (i == 0) || i > 0 && !strings.Contains(n, "por") {
			t.Errorf("episode %d: notes %q", i+1, n)
		}
	}
	if err := p.Jobs[3].Err; err == nil || !strings.Contains(err.Error(), "have nothing of what was asked for") {
		t.Errorf("a source with nothing to take: %v", err)
	}

	p.Jobs = p.Jobs[:1]
	res, err := p.Download(ctx, DownloadOptions{DestDir: t.TempDir()})
	if err != nil || len(res.Files) != 1 {
		t.Fatalf("Download = %+v, %v", res, err)
	}
	info := probe(t, res.Files[0])
	var got []string
	for _, a := range info.Audio {
		got = append(got, fmt.Sprintf("%s %v", normLang(a.Language), a.Default))
	}
	for _, s := range info.Subtitles {
		got = append(got, fmt.Sprintf("%s %s %v", normLang(s.Language), s.Title, s.Default))
	}
	if want := []string{"jpn true", "por false", "por Placas false", "por Completa true", "eng Full false", "eng Signs false"}; !slices.Equal(got, want) {
		t.Errorf("tracks = %q\nwant %q", got, want)
	}
	if streamMD5(t, res.Files[0], "a:0") != streamMD5(t, filepath.Join(video, "Show - 01.mkv"), "a:1") ||
		streamMD5(t, res.Files[0], "a:1") != streamMD5(t, filepath.Join(other, "Show - 01.mkv"), "a:1") {
		t.Error("wrong audio tracks")
	}

	// Picked by hand, tracks of the video's own that are not kept stay out,
	// unless they are named. Asking for something else starts the choice over.
	for pick, want := range map[string]string{"por": "audio por FLAC · audio jpn FLAC (of the video) · subtitle", "eng": "audio eng FLAC (of the video) · audio jpn FLAC (of the video) · subtitle"} {
		if err := p.SelectTracks(transfer.MuxAudio, []string{pick}); err != nil || !strings.Contains(p.Jobs[0].Tracks(), "90p · "+want) {
			t.Errorf("picking %s: %v, %s", pick, err, p.Jobs[0].Tracks())
		}
	}
	if audio.Default = "por"; p.Retrack(audio, subs) != nil || !strings.Contains(p.Jobs[0].Tracks(), "90p · audio por FLAC · audio jpn FLAC") {
		t.Errorf("with por by default: %s", p.Jobs[0].Tracks())
	}
	// None of the video's own in that language: said, and the rest goes on.
	if audio.KeepLangs = []string{"fra"}; p.Retrack(audio, subs) != nil || strings.Contains(p.Jobs[0].Tracks(), "áudio jpn") || !strings.Contains(strings.Join(p.Jobs[0].Notes(), ";"), "fre") {
		t.Errorf("keeping fra: %s, %q", p.Jobs[0].Tracks(), p.Jobs[0].Notes())
	}
}

func TestPresetSources(t *testing.T) {
	dual, _ := config.Settings{}.FindMuxPreset("dual")
	audio, subs := PresetSources(dual, []string{"a"}, []string{"s"})
	if !slices.Equal(audio.Targets, []string{"a"}) || !slices.Equal(subs.Targets, []string{"s"}) {
		t.Errorf("sources given apart were joined: %q, %q", audio.Targets, subs.Targets)
	}
	// Without a source for the audio, the languages are about the video's own.
	dual.SameSource = false
	if audio, _ = PresetSources(dual, nil, []string{"s"}); !slices.Equal(audio.Langs, []string{"jpn"}) || audio.Keep || len(audio.Targets) != 0 {
		t.Errorf("audio = %+v", audio)
	}
	if got, want := DescribePreset(dual), "Audio: por from the source + the video's jpn (default jpn). Subtitles: all from the source + the video's all (default por)."; got != want {
		t.Errorf("DescribePreset = %q", got)
	}
}
