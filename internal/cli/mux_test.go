package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"anicli-tui/internal/config"
	"anicli-tui/internal/mux"
)

func TestFormatRanges(t *testing.T) {
	for want, in := range map[string][]int{"1": {1}, "1–3, 5": {1, 2, 3, 5}, "2, 4, 6–7": {2, 4, 6, 7}} {
		if got := formatRanges(in); got != want {
			t.Errorf("formatRanges(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestMuxFlagsThatWouldDoNothing(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	for args, want := range map[string]string{
		"mux download --audio x":                          "video",
		"mux download --video x":                          "--audio",
		"mux download --video x --subs y --keep-audio":    "--keep-audio",
		"mux download --video x --audio y --subs-delay 5": "--subs-delay",
		"mux stream --video x --audio y":                  "--remote",
		"mux download --video local:x --audio local:y --audio local:z --audio-delay 1,2,3": "3 delays for 2",
		"mux download --video x --subs y --subs-lang por --subs-track signs":               "--subs-track",
	} {
		root := NewRootCmd(nil)
		root.SetArgs(strings.Fields(args))
		root.SetOut(&strings.Builder{})
		root.SetErr(&strings.Builder{})
		if err := root.Execute(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("anicli %s: %v, want an error about %s", args, err, want)
		}
	}
}

func TestMuxPresetFlags(t *testing.T) {
	src := func(targets, langs, keep, def string, kept, optional bool) mux.TrackSource {
		return mux.TrackSource{Targets: strings.Fields(targets), Langs: strings.Fields(langs), KeepLangs: strings.Fields(keep), Default: def, Keep: kept, Optional: optional}
	}
	show := func(s mux.TrackSource) string { return fmt.Sprintf("%q %v %s", s.Targets, s.Delays, s.Rules()) }
	for args, want := range map[string][2]mux.TrackSource{
		"--subs s --preset dual":                                      {src("s", "por", "jpn", "jpn", true, true), src("s", "", "", "por", true, true)},
		"--audio a --subs s --preset Dual":                            {src("a", "por", "jpn", "jpn", true, true), src("s", "", "", "por", true, true)},
		"--subs s --preset dual --audio-lang eng --audio-default eng": {src("s", "eng", "jpn", "eng", true, true), src("s", "", "", "por", true, true)},
		"--subs s --preset dual --keep-subs=false --keep-audio":       {src("s", "por", "", "jpn", true, true), src("s", "", "", "por", false, true)},
		"--subs s --keep-subs=eng,por --audio-lang jpn":               {src("", "jpn", "", "", false, false), src("s", "", "eng por", "", true, false)},
		"--audio a --audio b --audio-lang por --keep-audio":           {src("a b", "por", "", "", true, false), src("", "", "", "", false, false)},
	} {
		cmd := &cobra.Command{}
		var f cliMuxFlags
		f.register(cmd)
		if err := cmd.ParseFlags(append([]string{"--video", "v"}, strings.Fields(args)...)); err != nil {
			t.Fatal(err)
		}
		audio, subs, err := f.sources(cmd, config.Settings{})
		if err != nil || show(audio) != show(want[0]) || show(subs) != show(want[1]) {
			t.Errorf("%s: %v\naudio %s\nwant  %s\nsubs  %s\nwant  %s", args, err, show(audio), show(want[0]), show(subs), show(want[1]))
		}
	}
	// One delay is enough for a file that gives both.
	cmd := &cobra.Command{}
	var f cliMuxFlags
	f.register(cmd)
	_ = cmd.ParseFlags(strings.Fields("--video v --subs s --subs-delay -250 --preset dual"))
	if audio, subs, err := f.sources(cmd, config.Settings{}); err != nil || len(audio.Delays) != 1 || audio.Delays[0] != -250*time.Millisecond || subs.Delays[0] != audio.Delays[0] {
		t.Errorf("delays: %v, %v, %v", audio.Delays, subs.Delays, err)
	}
}

func TestMuxPresetsCommands(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	anicli := func(args ...string) (string, error) {
		var out strings.Builder
		root := NewRootCmd(nil)
		root.SetArgs(append([]string{"mux"}, args...))
		root.SetOut(&out)
		root.SetErr(&strings.Builder{})
		err := root.Execute()
		return out.String(), err
	}
	expect := func(want string, args ...string) {
		t.Helper()
		if out, err := anicli(args...); err != nil || !strings.Contains(out, want) {
			t.Errorf("anicli mux %q: %v, %q, want %q", args, err, out, want)
		}
	}
	expect("dual\n    Audio: por from the same source + the video's jpn (default jpn).", "presets")
	expect("(default por)", "presets", "save", "dual", "--audio-default", "por")
	expect("+ the video's jpn (default por)", "presets") // the rest stays as it was
	expect("saved", "presets", "save", "subs only", "--subs-lang", "por,eng", "--keep-subs")
	expect("Subtitles: por/eng from the source + the video's all", "presets")
	expect("original", "presets", "rm", "dual")
	expect("the video's jpn (default jpn)", "presets")
	expect("removed", "presets", "rm", "Subs Only")
	if out, _ := anicli("presets"); strings.Contains(out, "subs only") {
		t.Errorf("still there:\n%s", out)
	}
	for want, args := range map[string][]string{
		"there is no saved preset":    {"presets", "rm", "dual"},
		`"nothing" (there are: dual)`: {"download", "--video", "v", "--subs", "s", "--preset", "nothing"},
	} {
		if _, err := anicli(args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("anicli mux %q: %v, want %q", args, err, want)
		}
	}
}

// A dub that no episode has is a note for all of them. If only some lack it, that
// is a warning, also a single one. The rest is about one episode.
func TestMuxTellsWhatIsWrongFromWhatIsMissing(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg isn't available")
	}
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	dir := t.TempDir()
	episode := func(folder string, n int, lang string) {
		p := filepath.Join(dir, folder, "Show", fmt.Sprintf("Show - 0%d.mkv", n))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		args := []string{"-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=64x36:r=5:d=1", "-f", "lavfi", "-i", "sine=d=1", "-i", filepath.Join(dir, "s.srt"),
			"-map", "0", "-map", "1", "-map", "2", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "flac", "-metadata:s:s:0", "language=por"}
		if lang != "" {
			args = append(args, "-metadata:s:a:0", "language="+lang)
		}
		if out, err := exec.Command("ffmpeg", append(args, p)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg: %v\n%s", err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "s.srt"), []byte("1\n00:00:00,100 --> 00:00:00,900\nOi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 3; n++ {
		episode("bd", n, map[bool]string{true: "eng", false: "jpn"}[n == 3])
		episode("raw", n, "jpn")
		episode("dub", n, map[bool]string{true: "por", false: "jpn"}[n == 1])
	}
	said := func(other string) (out []string) {
		var err error
		all := printed(t, func() {
			root := NewRootCmd(nil)
			root.SetArgs([]string{"mux", "download", "--preset", "dual", "--video", "local:" + filepath.Join(dir, "bd"), "--subs", "local:" + filepath.Join(dir, other), "--audio-delay", "0", "--subs-delay", "0", "--dry-run", "--no-covers"})
			root.SetOut(&strings.Builder{})
			root.SetErr(&strings.Builder{})
			err = root.Execute()
		})
		if err != nil {
			t.Fatalf("%v\n%s", err, all)
		}
		for l := range strings.Lines(all) {
			if strings.HasPrefix(l, "Note") || strings.HasPrefix(l, "Warning") {
				out = append(out, strings.TrimSpace(l))
			}
		}
		return out
	}
	lost := "Warning (3): Show - 03.mkv has no audio in jpn (it has: eng). The merged file won't have audio in jpn"
	if got := said("raw"); !slices.Equal(got, []string{"Note: no audio in por to add: the video's own stays", lost}) {
		t.Errorf("without a dub: %q", got)
	}
	if got := said("dub"); !slices.Equal(got, []string{"Warning: 1 of 3 episodes have audio in por to add. Missing in: 2–3", lost}) {
		t.Errorf("with one in the first episode: %q", got)
	}
}

// What the names don't match is matched with --match, and the command says so.
func TestMuxMatchFlag(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg isn't available")
	}
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	dir := t.TempDir()
	videos, subs := filepath.Join(dir, "BD", "Show"), filepath.Join(dir, "Subs", "Show")
	for _, d := range []string{videos, subs} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"Show - 01.mkv", "Show - 02.mkv", "Show - 07.5.mkv"} {
		if out, err := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=64x36:r=5:d=1", "-c:v", "libx264", "-preset", "ultrafast", filepath.Join(videos, name)).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg: %v\n%s", err, out)
		}
	}
	for _, name := range []string{"Show - 01.por.srt", "Show - 02.por.srt", "Recap.por.srt"} {
		if err := os.WriteFile(filepath.Join(subs, name), []byte("1\n00:00:00,100 --> 00:00:00,900\nOi\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	anicli := func(args ...string) (string, error) {
		var err error
		out := printed(t, func() {
			root := NewRootCmd(nil)
			root.SetArgs(append([]string{"mux", "download", "--video", "local:" + videos, "--subs", "local:" + subs, "--dry-run", "--no-covers"}, args...))
			root.SetOut(&strings.Builder{})
			root.SetErr(&strings.Builder{})
			err = root.Execute()
		})
		return out, err
	}
	out, err := anicli()
	if err != nil || !strings.Contains(out, "Show - 07.5.mkv: no subtitle") || !strings.Contains(out, "--match 'video => file' matches them by hand") {
		t.Errorf("without --match: %v\n%s", err, out)
	}
	out, err = anicli("--match", "Show - 07.5 => Recap", "--match", "E01 => E02")
	if err != nil || strings.Contains(out, "07.5.mkv: no subtitle") {
		t.Errorf("with --match: %v\n%s", err, out)
	}
	if out := strings.Join(strings.Fields(out), " "); !strings.Contains(out, "Recap.por.srt") || !strings.Contains(out, "Show - 02.mkv: no subtitle") {
		t.Errorf("with --match:\n%s", out)
	}
	if out, _ := anicli("--match", "Show - 07.5 => Recap"); strings.Contains(out, "Without a match") || strings.Contains(out, "--match") {
		t.Errorf("nothing is left to match:\n%s", out)
	}
	for _, bad := range []string{"E01", "E33 => Recap", "Show => Recap"} {
		if _, err := anicli("--match", bad); err == nil || !strings.HasPrefix(err.Error(), "--match: ") {
			t.Errorf("--match %q: %v", bad, err)
		}
	}
}
