package cli

import (
	"strings"
	"testing"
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
