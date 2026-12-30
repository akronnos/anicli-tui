package backup

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/catalog"
)

// apart tells how targets are sorted, one container a line: which of them go there,
// by their number, and whose it is, with the name that it is given, if it is.
func apart(titles map[string]string, targets ...string) string {
	entries := func() []catalog.Entry {
		e := func(dir, name, title string) catalog.Entry { return catalog.Entry{Path: dir, Name: name, Title: title} }
		return []catalog.Entry{
			e("Animes/Letra S", "Sousou no Frieren", "Frieren: Beyond Journey's End"),
			e("Animes/Letra B", "Bocchi the Rock", "Bocchi the Rock!"),
			e("Animes/Letra H/Hack (Franquia)", "[2002] .hack - Sign", ".hack//Sign"),
			e("Animes/Letra H/Hack (Franquia)", "[2006] .hack - Roots", ".hack//Roots"),
			e("worldsub:/0:", "Sousou no Frieren", "Sousou no Frieren"),
			e("worldsub:/0:/Sousou no Frieren", "2. Sousou no Frieren 2nd Season [BD]", "Sousou no Frieren 2nd Season"),
		}
	}
	var out []string
	for _, b := range Apart(targets, entries, func(t string) string { return titles[t] }) {
		var of []string
		for _, t := range b.Targets {
			of = append(of, fmt.Sprint(slices.Index(targets, t)+1))
		}
		line := strings.Join(of, " ") + ": " + b.Anime
		if b.Container != "" {
			line += " > " + b.Container
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// What is of one anime goes to one container, wherever it comes from, and two anime
// never go to the same.
func TestApart(t *testing.T) {
	const cloud = "Animes/Letra S/Sousou no Frieren"
	home := t.TempDir()
	t.Setenv("HOME", home)
	disk := func(p string) string {
		at := filepath.Join(home, p)
		dir := at
		if strings.HasSuffix(p, ".mkv") {
			dir = filepath.Dir(at)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if dir != at {
			if err := os.WriteFile(at, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return "local:" + at
	}
	titles := map[string]string{
		"nyaa:1": "[SubsPlease] Sousou no Frieren S2 - 03 (1080p) [ABCD1234].mkv",
		"nyaa:2": "[SubsPlease] Sousou no Frieren S2 - 04 (1080p) [ABCD1234].mkv",
		"nyaa:3": "[Group] Frieren - Beyond Journey's End (BD 1080p)",
		"nyaa:4": "[Group] New Show S1 (BD 1080p)", "nyaa:5": "[Group] New Show S2 (BD 1080p)",
		"nyaa:6": "[Group] Odd/late night S1 (BD 1080p)", "nyaa:7": "[Group] Odd late night S2 (BD 1080p)",
	}
	for name, tc := range map[string]struct {
		targets []string
		want    string
	}{
		"one":     {[]string{cloud}, "1: Sousou no Frieren"},
		"nothing": {nil, ": "},
		"two anime": {[]string{cloud, "Animes/Letra B/Bocchi the Rock"},
			"1: Sousou no Frieren\n2: Bocchi the Rock"},
		"seasons and episodes": {[]string{cloud + "/S1", "Animes/Letra B/Bocchi the Rock/01.mkv", cloud + "/S2/Frieren - 01.mkv", "Animes/Letra B/Bocchi the Rock/02.mkv"},
			"1 3: Sousou no Frieren\n2 4: Bocchi the Rock"},
		"not in the catalog": {[]string{"Animes/Letra N/New/S1", "Animes/Letra N/New/S2", "Animes/Letra N/Newer"},
			"1 2: New\n3: Newer"},
		"anime of one franchise": {[]string{"Animes/Letra H/Hack (Franquia)/[2002] .hack - Sign", "Animes/Letra H/Hack (Franquia)/[2006] .hack - Roots/01.mkv", "Animes/Letra H/Hack (Franquia)/[2002] .hack - Sign/Extras"},
			"1 3: [2002] .hack - Sign\n2: [2006] .hack - Roots"},
		"a folder on the disk":                      {[]string{disk("a/Sousou no Frieren")}, "1: Sousou no Frieren"},
		"a release on the disk":                     {[]string{disk("a/[G] New Show S1 [BD]")}, "1: New Show"}, // as paths.ContainerTitle has it
		"a season on the disk":                      {[]string{disk("a/New Show/Season 1")}, "1: New Show > New_Show"},
		"an episode of a season":                    {[]string{disk("a/New Show/Season 1/01.mkv")}, "1: New Show > New_Show"},
		"a folder of many":                          {[]string{disk("Backup of mine/Videos")}, "1: "},
		"extras of an anime":                        {[]string{disk("New Show/Extras")}, "1: New Show > New_Show"},
		"one of many":                               {[]string{disk("Backup of mine/Others/[G] New Show - 01.mkv")}, "1: New Show"},
		"who knows what":                            {[]string{disk("a/Season 1")}, "1: "},
		"a release of one that is called otherwise": {[]string{disk("a/[G] Frieren - Beyond Journey's End S1 [BD]")}, "1: Sousou no Frieren > Sousou_no_Frieren"},
		"the user's own name for one":               {[]string{disk("a/Frieren - Beyond Journey's End")}, "1: Sousou no Frieren"},
		"a season of the World Cloud":               {[]string{"worldsub:/0:/Sousou no Frieren/2. Sousou no Frieren 2nd Season [BD]"}, "1: Sousou no Frieren > Sousou_no_Frieren"},
		"both clouds": {[]string{cloud + "/S1", "worldsub:/0:/Sousou no Frieren/2. Sousou no Frieren 2nd Season [BD]", "worldsub:/0:/Bocchi the Rock! [BD]"},
			"1 2: Sousou no Frieren > Sousou_no_Frieren\n3: Bocchi the Rock > Bocchi_the_Rock"}, // "Bocchi the Rock!" there
		"called the same": {[]string{"worldsub:/0:/Bocchi the Rock/01.mkv", "Animes/Letra B/Bocchi the Rock", "Animes/Letra N/New/S1", "Animes/Filmes/New"},
			"1 2: Bocchi the Rock > Bocchi_the_Rock\n3 4: New > New"},
		"torrents": {[]string{"nyaa:1", "nyaa:2", "nyaa:4", "nyaa:99", "nyaa:98", "nyaa:99|01.mkv"},
			"1 2: Sousou no Frieren\n3: New Show\n4 6: \n5: "},
		"torrents that call it differently": {[]string{"nyaa:1", "nyaa:3", "nyaa:4", "nyaa:5"},
			"1 2: Sousou no Frieren\n3 4: New Show > New_Show"},
		"torrents with a slash": {[]string{"nyaa:6", "nyaa:7", "nyaa:1"},
			"1 2: Odd/late night > Odd_late_night\n3: Sousou no Frieren"},
		"where the user has them go": {[]string{"nyaa:99 => Frieren X/S1", "nyaa:98 => Frieren X/S2", cloud + " => Mine/S1", "mkdir:Mine/Empty", "nyaa:97 => Bocchi the Rock"},
			"1 2: Frieren X\n3 4: Mine\n5: Bocchi the Rock"},
		"loose, where the user has them go": {[]string{"nyaa:99|a.mkv => Frieren - 01.mkv", "Animes/Letra B/Bocchi the Rock"},
			"1: Sousou no Frieren > Sousou_no_Frieren\n2: Bocchi the Rock"},
		"of containers": {[]string{"remote:x:A/TNK.tar.enc|Sousou no Frieren/S1", "remote:x:B/Bocchi_the_Rock!.tar.enc", "remote:x:C/C.tar.enc|Unheard Of/S1/01.mkv", "remote:x:C/C.tar.enc|Unheard Of/S1/02.mkv", "remote:x:B/Bocchi_the_Rock!.tar.enc|Extras"},
			"1: Sousou no Frieren\n2 5: Bocchi the Rock > Bocchi_the_Rock\n3 4: Unheard Of"},
		"extras of one": {[]string{cloud + "/S1", cloud + "/S2", "remote:x:C/Misc.tar.enc|Extras", "mkdir:Scans", disk("Downloads/Season 3")},
			"1 2 3 4 5: Sousou no Frieren > Sousou_no_Frieren"},
		"extras of who knows": {[]string{cloud, "Animes/Letra B/Bocchi the Rock", "remote:x:C/Misc.tar.enc|Extras/a", "remote:x:C/Misc.tar.enc|Extras/b"},
			"1: Sousou no Frieren\n2: Bocchi the Rock\n3 4:  > Misc"},
		"extras of a container with a name": {[]string{"remote:x:C/Frieren_Extras.tar.enc|Extras", "Animes/Letra B/Bocchi the Rock"},
			"1: Sousou no Frieren > Sousou_no_Frieren\n2: Bocchi the Rock"},
		"extras only": {[]string{"remote:x:C/Misc.tar.enc|Extras", "remote:x:C/More.tar.enc|Extras"},
			"1:  > Misc\n2:  > More"},
		"folders on the disk": {[]string{disk("Downloads/Sousou no Frieren"), disk("Downloads/Bocchi the Rock"), disk("Downloads/[G] New Show S1 [BD]"), disk("Downloads/[G] New Show S2 [BD]")},
			"1: Sousou no Frieren\n2: Bocchi the Rock\n3 4: New Show > New_Show"},
		"seasons on the disk": {[]string{disk("a/Sousou no Frieren/S1"), disk("a/Sousou no Frieren/S2/[x] BD"), disk("a/Bocchi the Rock/Movie"), disk("a/Unknown/Movie")},
			"1 2: Sousou no Frieren\n3: Bocchi the Rock > Bocchi_the_Rock\n4: Unknown > Unknown"},
		"with the cloud's": {[]string{cloud + "/S1", disk("a/Sousou no Frieren/[2026] Frieren 2nd Season"), disk("a/Bocchi the Rock")},
			"1 2: Sousou no Frieren\n3: Bocchi the Rock"},
		"loose episodes": {[]string{disk("Videos/[G] Frieren - 01.mkv"), disk("Videos/[G] Frieren - 02.mkv"), disk("Videos/[G] Bocchi the Rock! - 01.mkv"), disk("Bocchi the Rock/01.mkv")},
			"1 2: Sousou no Frieren > Sousou_no_Frieren\n3 4: Bocchi the Rock > Bocchi_the_Rock"},
		"episodes with a folder": {[]string{disk("a/New Show/Season 1/01.mkv"), disk("a/New Show/Season 1/02.mkv"), disk("a/Older Show/The beginning.mkv")},
			"1 2: New Show > New_Show\n3: Older Show > Older_Show"},
	} {
		if got := apart(titles, tc.targets...); got != tc.want {
			t.Errorf("%s:\n%s\nwant\n%s", name, got, tc.want)
		}
	}
}

// What a container gets called is known before anything is looked up, if the targets
// tell.
func TestApartTellsTheName(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	entries := func() []catalog.Entry {
		return []catalog.Entry{
			{Path: "Animes/Letra S", Name: "Sousou no Frieren", Title: "Frieren: Beyond Journey's End"},
			{Path: "Animes/Letra H/Hack (Franquia)", Name: "[2002] .hack - Sign", Title: ".hack//Sign"},
			{Path: "Animes/Letra K", Name: "Kimi 2nd Season", Title: "Kimi 2nd Season"},
		}
	}
	titles := map[string]string{"nyaa:1": "[G] Frieren - Beyond Journey's End S2 - 03 (1080p).mkv", "nyaa:2": "New.Show.S02.1080p.BluRay.x265-G"}
	for target, want := range map[string]string{
		"Animes/Letra S/Sousou no Frieren/S1/01.mkv":         "Sousou_no_Frieren",
		"Animes/Letra H/Hack (Franquia)/[2002] .hack - Sign": "[2002]_.hack_-_Sign",
		"Animes/Letra K/Kimi 2nd Season":                     "Kimi_2nd_Season",
		"nyaa:1":                                             "Sousou_no_Frieren",
		"nyaa:2":                                             "New_Show",
		"nyaa:3":                                             "", // what is it called?
		"nyaa:3 => Mine/S1":                                  "Mine",
		"remote:x:A/B.tar.enc|[G] Frieren S2/01.mkv":         "Sousou_no_Frieren",
		"remote:x:A/B.tar.enc":                               "", // it depends on what is in there
		"local:" + home + "/v/[G] New Show S1 [BD]":          "New_Show",
		"local:" + home + "/v/New Show/Season 1":             "New_Show",
		"local:" + home + "/v/Season 1":                      "",
	} {
		if got := Apart([]string{target}, entries, func(t string) string { return titles[t] }); len(got) != 1 || got[0].Name != want {
			t.Errorf("%s: %+v, want %q", target, got, want)
		}
	}
}

// The user's own folder isn't an anime, whatever it is called.
func TestApartUnderAHomeCalledAsAnAnime(t *testing.T) {
	home := filepath.Join(t.TempDir(), "Bocchi the Rock")
	t.Setenv("HOME", home)
	if got, want := apart(nil, "local:"+home+"/One", "local:"+home+"/Two"), "1: One\n2: Two"; got != want {
		t.Errorf("%s\nwant\n%s", got, want)
	}
}
