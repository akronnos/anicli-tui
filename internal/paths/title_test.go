package paths

import (
	"slices"
	"testing"
)

// A container has all the seasons of an anime, from any release: it is called after
// the anime alone.
func TestContainerTitle(t *testing.T) {
	for name, want := range map[string]string{
		"When They Cry Higurashi S03":                                "When They Cry Higurashi",
		"[Me] When They Cry Higurashi S03 (BD 1080p AVC Opus 2.0)":   "When They Cry Higurashi",
		"When.They.Cry.Higurashi.S03E02.BluRay.1080p.AVC.Opus2.0-Me": "When They Cry Higurashi",
		"Dr.STONE.S01.1080p.BluRay.Opus2.0.x265-Me":                  "Dr STONE",
		"Show 2nd Season [BD]":                                       "Show",
		"Show Season 2":                                              "Show",
		"[G] Show - 05 (1080p) [ABCD1234]":                           "Show",
		"[G] Show S2 [Deband]":                                       "Show",
		"86 S2":                                                      "86",
		"[SubsPlease] 86 - 03 (1080p)":                               "86",
		"91 Days [BD 1080p]":                                         "91 Days",
		"Bocchi the Rock! [BD]":                                      "Bocchi the Rock!",
		"Yosuga_no_Sora_- [Anonimos][BD-1080P]":                      "Yosuga_no_Sora",
		"[Anitsu] Tenki no Ko [BD 2160p HDR x265 DTS-HDMA] [DUAL][8F952B42]": "Tenki no Ko",
		// Nothing here tells a season or a release.
		"No Game No Life":         "No Game No Life",
		"Seitokai no Ana! [TV]":   "Seitokai no Ana! [TV]",
		"Mine [SOURCE] [backup]":  "Mine [SOURCE] [backup]",
		"No_Game_No_Life[SOURCE]": "No_Game_No_Life[SOURCE]",
		"Mob Psycho 100":          "Mob Psycho 100",
		"Dr.Stone":                "Dr.Stone",
		"S.H.E.":                  "S.H.E.",
		"A.I.C.O.Incarnation":     "A.I.C.O.Incarnation",
		"[Oshi no Ko]":            "[Oshi no Ko]",
		// What is left wouldn't tell the anime.
		"Season 1":                "Season 1",
		"S2":                      "S2",
		"[Oshi no Ko] 2nd Season": "[Oshi no Ko] 2nd Season",
		"[G] 01 [1080p]":          "[G] 01 [1080p]",
		"ep01":                    "ep01",
		"[2006] Show S1 [TV]":     "[2006] Show S1 [TV]", // Anitsu's own name for it
		"[2023.1] Show - Part 2":  "[2023.1] Show - Part 2",
		"  ":                      "",
		"[BD 1080p]":              "[BD 1080p]",
		"Animes":                  "Animes",
		"進撃の巨人 S02 [BD 1080p]":    "進撃の巨人",
	} {
		if got := ContainerTitle(name); got != want {
			t.Errorf("ContainerTitle(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestDefaultContainerNames(t *testing.T) {
	one := func(rel string) []PlannedItem { return []PlannedItem{{RelPath: rel}} }
	for what, c := range map[string]struct {
		plan   Plan
		want   string
		former []string
	}{
		"a release":        {Plan{CommonDirName: "[Me] Show Time S03 (BD 1080p)"}, "Show_Time.tar.enc", []string{"[Me]_Show_Time_S03_(BD_1080p).tar.enc", "[Me] Show Time S03 (BD 1080p).tar.enc"}},
		"one that is said": {Plan{CommonDirName: "Show Time"}, "Show_Time.tar.enc", []string{"Show Time.tar.enc"}},
		"one of a merge": {Plan{CommonDirName: "[Me] Show Time (BD FLAC)", FormerDirNames: []string{"[Me] Show Time (BD FLACx2)", "Show"}}, "Show_Time.tar.enc",
			[]string{"[Me]_Show_Time_(BD_FLAC).tar.enc", "[Me] Show Time (BD FLAC).tar.enc", "[Me]_Show_Time_(BD_FLACx2).tar.enc", "[Me] Show Time (BD FLACx2).tar.enc", "Show.tar.enc"}},
		"one word": {Plan{CommonDirName: "Show"}, "Show.tar.enc", []string{"Show.tar.enc"}},
		"a file":   {Plan{Items: one("[G] Show Time - 01 (1080p).mkv")}, "Show_Time.tar.enc", []string{"[G]_Show_Time_-_01_(1080p).tar.enc", "[G] Show Time - 01 (1080p).tar.enc"}},
		// A folder of Anitsu's is one anime, and others are called almost the same.
		"of Anitsu's":          {Plan{CommonDirPath: "Animes/Letra S/Show 2nd Season", CommonDirName: "Show 2nd Season"}, "Show_2nd_Season.tar.enc", []string{"Show 2nd Season.tar.enc"}},
		"of the World Cloud":   {Plan{CommonDirPath: "Show/Show 2nd Season [BD]", CommonDirName: "Show 2nd Season [BD]"}, "Show.tar.enc", []string{"Show_2nd_Season_[BD].tar.enc", "Show 2nd Season [BD].tar.enc"}},
		"nothing in common":    {Plan{}, "anitsu-archive.tar.enc", []string{"anitsu-archive.tar.enc"}},
		"files of two folders": {Plan{Items: append(one("A/1.mkv"), one("B/1.mkv")...)}, "anitsu-archive.tar.enc", []string{"anitsu-archive.tar.enc"}},
	} {
		if got := c.plan.DefaultContainerName(); got != c.want {
			t.Errorf("%s: %q, want %q", what, got, c.want)
		}
		if got := c.plan.FormerContainerNames(); !slices.Equal(got, c.former) {
			t.Errorf("%s: formerly %q, want %q", what, got, c.former)
		}
	}
}

// The window of the folders says the same.
func TestLayoutTreeNamesTheContainer(t *testing.T) {
	tree := BuildLayoutTree([]string{"local:/v/x => Show Time S03/01.mkv"})
	if tree.ContainerName != "Show_Time.tar.enc" || tree.Bucket != "Letra S" {
		t.Errorf("%q in %q", tree.ContainerName, tree.Bucket)
	}
}
