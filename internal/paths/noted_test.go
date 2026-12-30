package paths

import (
	"slices"
	"strings"
	"testing"
)

func TestNote(t *testing.T) {
	long := strings.Repeat("Long name ", 20)
	for folder, want := range map[string]string{
		"[uba] Show S2":          "[uba] Show S2 [Deband]",
		"[uba] Show S2 [Deband]": "[uba] Show S2 [Deband]",
		"[uba] Show S2 [DEBAND]": "[uba] Show S2 [DEBAND]",
		"Show: The Film.":        "Show_ The Film [Deband]",
	} {
		got := Note(folder)
		if got != want {
			t.Errorf("%q gets %q, want %q", folder, got, want)
		}
		if bare, ok := Unnoted(got); !ok || strings.HasSuffix(strings.ToLower(bare), "]") {
			t.Errorf("%q without the note is %q", got, bare)
		}
	}
	if got := Note(long); SafeName(got) != got || !strings.HasSuffix(got, " [Deband]") {
		t.Errorf("a long name became %q", got)
	}
	for _, folder := range []string{"Show", "[Deband]"} {
		if bare, ok := Unnoted(folder); ok || bare != folder && folder == "Show" {
			t.Errorf("%q became %q", folder, bare)
		}
	}
}

func TestSettled(t *testing.T) {
	plan := []PlannedItem{
		{RelPath: "Show/[A] Show [Deband]/01.mkv", Plain: "Show/[A] Show/01.mkv"},
		{RelPath: "Show/[A] Show [Deband]/02.mkv", Plain: "Show/[A] Show/02.mkv"},
		{RelPath: "Show/Film [Deband]/Film.mkv", Plain: "Show/Film.mkv"},
		{RelPath: "Show/cover.jpg"},
	}
	for name, c := range map[string]struct {
		there []string
		want  []string // of the first three
	}{
		"nothing is there":        {nil, []string{"Show/[A] Show [Deband]/01.mkv", "Show/[A] Show [Deband]/02.mkv", "Show/Film [Deband]/Film.mkv"}},
		"one episode without it":  {[]string{"Show/[A] Show/02.mkv"}, []string{"Show/[A] Show/01.mkv", "Show/[A] Show/02.mkv", "Show/Film [Deband]/Film.mkv"}},
		"one episode with it":     {[]string{"Show/[A] Show [Deband]/02.mkv"}, []string{"Show/[A] Show [Deband]/01.mkv", "Show/[A] Show [Deband]/02.mkv", "Show/Film [Deband]/Film.mkv"}},
		"some of both":            {[]string{"Show/[A] Show/01.mkv", "Show/[A] Show [Deband]/02.mkv"}, []string{"Show/[A] Show [Deband]/01.mkv", "Show/[A] Show [Deband]/02.mkv", "Show/Film [Deband]/Film.mkv"}},
		"the film without it":     {[]string{"Show/Film.mkv"}, []string{"Show/[A] Show [Deband]/01.mkv", "Show/[A] Show [Deband]/02.mkv", "Show/Film.mkv"}},
		"something else is there": {[]string{"Show/cover.jpg"}, []string{"Show/[A] Show [Deband]/01.mkv", "Show/[A] Show [Deband]/02.mkv", "Show/Film [Deband]/Film.mkv"}},
	} {
		before := slices.Clone(plan)
		got := Settled(plan, func(p string) bool { return slices.Contains(c.there, p) })
		for i, want := range c.want {
			if got[i].RelPath != want {
				t.Errorf("%s: %q, want %q", name, got[i].RelPath, want)
			}
		}
		if plan[0].RelPath != before[0].RelPath || got[3].RelPath != "Show/cover.jpg" {
			t.Errorf("%s: changed what it was given: %+v", name, plan)
		}
	}
}
