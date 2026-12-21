package cli

import (
	"fmt"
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
		"mux download --audio x":                                             "video",
		"mux download --video x":                                             "--audio",
		"mux download --video x --subs y --keep-audio":                       "--keep-audio",
		"mux download --video x --audio y --subs-delay 5":                    "--subs-delay",
		"mux stream --video x --audio y":                                     "--remote",
		"mux download --video x --audio y --audio z --audio-delay 1,2,3":     "3 atrasos para 2",
		"mux download --video x --subs y --subs-lang por --subs-track signs": "--subs-track",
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
	expect("dual\n    Áudio: por da mesma fonte + jpn do vídeo (padrão jpn).", "presets")
	expect("(padrão por)", "presets", "save", "dual", "--audio-default", "por")
	expect("+ jpn do vídeo (padrão por)", "presets") // the rest stays as it was
	expect("salva", "presets", "save", "só legendas", "--subs-lang", "por,eng", "--keep-subs")
	expect("Legendas: por/eng da fonte + todas do vídeo", "presets")
	expect("original", "presets", "rm", "dual")
	expect("jpn do vídeo (padrão jpn)", "presets")
	expect("removida", "presets", "rm", "Só Legendas")
	if out, _ := anicli("presets"); strings.Contains(out, "só legendas") {
		t.Errorf("still there:\n%s", out)
	}
	for want, args := range map[string][]string{
		"não há predefinição salva": {"presets", "rm", "dual"},
		`"nada" (há: dual)`:         {"download", "--video", "v", "--subs", "s", "--preset", "nada"},
	} {
		if _, err := anicli(args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("anicli mux %q: %v, want %q", args, err, want)
		}
	}
}
