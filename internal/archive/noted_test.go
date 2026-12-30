package archive

import (
	"slices"
	"testing"

	"anicli-tui/internal/crypto"
	"anicli-tui/internal/paths"
)

// A release that a container has goes on there in the folder that it has, with
// the note of paths.Note or without it, so that nothing is sent twice.
func TestCompareWithAReleaseThatIsThere(t *testing.T) {
	const with, without = "Show/[A] Show [Deband]/", "Show/[A] Show/"
	plan := paths.Plan{Items: []paths.PlannedItem{
		{RelPath: with + "01.mkv", Plain: without + "01.mkv", Size: 10},
		{RelPath: with + "02.mkv", Plain: without + "02.mkv", Size: 20},
		{RelPath: with + "03.mp4", Plain: without + "03.mp4", Size: 30},
	}}
	for name, c := range map[string]struct {
		has      []crypto.TarEntryMeta
		reencode bool
		missing  []string
		lost     int
	}{
		"another anime":       {[]crypto.TarEntryMeta{{Path: "Other/01.mkv", Size: 10}}, false, []string{with + "01.mkv", with + "02.mkv", with + "03.mp4"}, 1},
		"without the note":    {[]crypto.TarEntryMeta{{Path: without + "01.mkv", Size: 10}}, false, []string{without + "02.mkv", without + "03.mp4"}, 0},
		"with the note":       {[]crypto.TarEntryMeta{{Path: with + "01.mkv", Size: 10}}, false, []string{with + "02.mkv", with + "03.mp4"}, 0},
		"moved in there":      {[]crypto.TarEntryMeta{{Path: "Show/Season 1/01.mkv", Was: without + "01.mkv", Size: 10}}, false, []string{without + "02.mkv", without + "03.mp4"}, 0},
		"re-encoded in there": {[]crypto.TarEntryMeta{{Path: without + "03.mkv", Size: 5}}, true, []string{without + "01.mkv", without + "02.mkv"}, 0},
	} {
		got := compare(plan, RemoteEntry{}, &ArchiveIndex{Entries: c.has}, c.reencode)
		var missing []string
		for _, it := range got.Missing {
			missing = append(missing, it.RelPath)
		}
		if !slices.Equal(missing, c.missing) || len(got.Lost) != c.lost {
			t.Errorf("%s: %q are missing, want %q; lost %q", name, missing, c.missing, got.Lost)
		}
	}
	if plan.Items[0].RelPath != with+"01.mkv" {
		t.Error("the plan was changed")
	}
}
