package mux

import (
	"os"
	"path"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// What is merged is called in one way, whatever way the release of its video is.
func TestMergedNamesOfReleasesWithDots(t *testing.T) {
	for _, tc := range []struct {
		rel, tag string
		langs    int
		want     string
	}{
		{"Dr. Stone/Dr.STONE.S01.1080p.BluRay.Opus2.0.x265-FLE/Dr.STONE.S01E01.1080p.BluRay.Opus2.0.x265-FLE.mkv", "Me", 1,
			"Dr. Stone/[Me] Dr. Stone S01 (1080p BluRay Opus2.0 x265)/[Me] Dr. Stone - S01E01 (1080p BluRay Opus2.0 x265).mkv"},
		{"Dr. Stone/Dr.STONE.S01.1080p.BluRay.Opus2.0.x265-FLE/Extras/Dr.STONE.S01NCED1.1080p.BluRay.Opus2.0.x265-FLE.mkv", "Me", 1,
			"Dr. Stone/[Me] Dr. Stone S01 (1080p BluRay Opus2.0 x265)/Extras/[Me] Dr. Stone - S01NCED1 (1080p BluRay Opus2.0 x265).mkv"},
		// The other seasons are called like this already.
		{"Dr. Stone/[sam] Dr. STONE - Stone Wars [BD 1080p FLAC]/[sam] Dr. STONE - Stone Wars - 01 [BD 1080p FLAC] [ABCDEF12].mkv", "Me", 1,
			"Dr. Stone/[Me] Dr. STONE - Stone Wars [BD 1080p FLAC]/[Me] Dr. STONE - Stone Wars - 01 [BD 1080p FLAC] [CRC32].mkv"},
		{"Elfen Lied/Elfen.Lied.S00E01.1080p.BluRay.Dual-Audio.Opus2.0.x265-BlackRose.mkv", "Me", 1, "Elfen Lied/[Me] Elfen Lied - S00E01 (1080p BluRay Opus2.0 x265).mkv"},
		{"Elfen Lied/Elfen.Lied.S01E01.1080p.BluRay.Dual-Audio.Opus2.0.x265-BlackRose.mkv", "Me", 2, "Elfen Lied/[Me] Elfen Lied - S01E01 (1080p BluRay Dual-Audio Opus2.0 x265).mkv"},
		{"Elfen Lied/Elfen.Lied.S01E01.1080p.BluRay.Opus2.0.x265-BlackRose.mkv", "Me", 2, "Elfen Lied/[Me] Elfen Lied - S01E01 (1080p BluRay Opus2.0 x265) [Dual-Audio].mkv"},
		{"Frieren/Frieren.S01E05v2.1080p.CR.WEB-DL.DUAL.AAC2.0.H.264-VARYG.mkv", "", 1, "Frieren/Frieren - S01E05 (1080p CR WEB-DL AAC2.0 H.264).mkv"},
		{"Frieren/Frieren.S01E05.1080p.DUAL.x264-VARYG.mkv", "Me", 3, "Frieren/[Me] Frieren - S01E05 (1080p Multi-Audio x264).mkv"},
		{"Frieren/Frieren.S01E05.DUAL.1080p.x264-VARYG.mkv", "Me", 1, "Frieren/[Me] Frieren - S01E05 (1080p x264).mkv"},
		{"Frieren/Frieren S01E05 1080p CR WEB-DL AAC2.0 H 264-VARYG.mkv", "My Tag", 1, "Frieren/[My Tag] Frieren - S01E05 (1080p CR WEB-DL AAC2.0 H 264).mkv"},
		{"Higurashi no Naku Koro Ni/When.They.Cry.Higurashi.S03E02.BluRay.1080p.AVC.Opus2.0-G.mkv", "Me", 1, "Higurashi no Naku Koro Ni/[Me] When They Cry Higurashi - S03E02 (BluRay 1080p AVC Opus2.0).mkv"},
		{"91 Days/91.Days.S01E07.A.Poor.Player.1080p.BluRay.Remux.FLAC2.0.H.264-G.mkv", "Me", 1, "91 Days/[Me] 91 Days - S01E07 - A Poor Player (1080p BluRay Remux FLAC2.0 H.264).mkv"},
		{"x/Clannad.2007.S02E10.5.REPACK.1080p.BluRay.DDP5.1.H.265-G.mkv", "Me", 1, "x/[Me] Clannad (2007) - S02E10.5 (REPACK 1080p BluRay DDP5.1 H.265).mkv"},
		{"[2012] Show/Show.S01E01-E02.1080p.x265-G.mkv", "Me", 1, "[2012] Show/[Me] Show - S01E01-E02 (1080p x265).mkv"},
		{"x/Weathering.With.You.2019.2160p.WEB-DL.x265-G/Weathering.With.You.2019.2160p.WEB-DL.x265-G.mkv", "Me", 1,
			"x/[Me] Weathering With You (2019) (2160p WEB-DL x265)/[Me] Weathering With You (2019) (2160p WEB-DL x265).mkv"},
		{"x/86.S01E01.1080p.x265-G.mkv", "Me", 1, "x/[Me] 86 - S01E01 (1080p x265).mkv"},
		{"x/Show.S01E01.1080p.WEB-DL.mkv", "Me", 1, "x/[Me] Show - S01E01 (1080p WEB-DL).mkv"},
		{"x/Show.S01.1080p.WEB-DL/Show.S01E01.1080p.WEB-DL.mkv", "Me", 1, "x/Show S01 (1080p WEB-DL)/[Me] Show - S01E01 (1080p WEB-DL).mkv"}, // no group to take the place of
		{"x/Show.S01.1080p.x265-G [Deband]/Show.S01E01.1080p.x265-G.mkv", "Me", 1, "x/[Me] Show S01 (1080p x265) [Deband]/[Me] Show - S01E01 (1080p x265).mkv"},
		// They say little of a release, or mix both ways.
		{"Dr.STONE/S01/Dr.STONE.S01E01.mkv", "Me", 1, "Dr.STONE/S01/[Me] Dr.STONE - S01E01.mkv"},
		{"x/Show.S01.Extras/Show.One.mkv", "Me", 1, "x/Show.S01.Extras/[Me] Show.One.mkv"},
		{"A.I.C.O. Incarnation/A.I.C.O. Incarnation - 01.mkv", "Me", 1, "A.I.C.O. Incarnation/[Me] A.I.C.O. Incarnation - 01.mkv"},
		{"x/[G] Show - 01 [BD.1080p.x265].mkv", "Me", 1, "x/[Me] Show - 01 [BD.1080p.x265].mkv"},
		{"x/Show.S01E01.1080p.x265-G.[ABCDEF12].mkv", "Me", 1, "x/Show.S01E01.1080p.x265-G.[CRC32]-Me.mkv"},
		{"x/1080p.x265.10bit.mkv", "Me", 1, "x/1080p.x265.10bit-Me.mkv"},
	} {
		of := func(string) audio { return audio{languages: tc.langs} }
		got := mergedRel(tc.rel, 1, tc.tag, naming{}, of)
		if got != tc.want {
			t.Errorf("%s:\n%s\nwant\n%s", tc.rel, got, tc.want)
		}
		// It is still the same episode, and a merge of it is called the same.
		if a, b := parseEpisode(tc.rel), parseEpisode(got); a.season != b.season || a.ep != b.ep || a.kind != b.kind {
			t.Errorf("%s: %v became %v", tc.rel, a, b)
		}
		if again := mergedRel(got, 1, tc.tag, naming{}, of); again != got && !strings.Contains(got, "1080p.") {
			t.Errorf("%s: then %s", got, again)
		}
		if a, b := showIn(path.Base(tc.rel)), showIn(path.Base(got)); a != b && !strings.HasPrefix(tc.rel, "x/") {
			t.Errorf("%s: of %q became of %q", tc.rel, a, b)
		}
	}
}

// The name of an episode goes before the end of what tells how it was made.
func TestLongNamesOfReleasesWithDots(t *testing.T) {
	got := bracketed("Show.S01E01."+strings.Repeat("Long.", 25)+"1080p.x265-G.mkv", nil, false)
	if got != "[-] Show - S01E01 (1080p x265).mkv" {
		t.Error(got)
	}
}

// dottedPlan merges two episodes of a release with dots, and one of the next season.
func dottedPlan() *Plan {
	p := &Plan{opts: Options{Tag: "Me"}}
	for _, rel := range []string{"Show/Show.S01.1080p.x265-G/Show.S01E01.1080p.x265-G.mkv", "Show/Show.S01.1080p.x265-G/Show.S01E02.1080p.x265-G.mkv", "Show/Show.S02E01.1080p.x265-H.mkv", "Show/Show.S03E01.1080p.x265-H.mkv"} {
		f := &file{rel: rel}
		f.key = parseEpisode(rel)
		p.Jobs = append(p.Jobs, &Job{pair: pair{video: f}, tracks: []foundTrack{{kind: transfer.MuxAudio, lang: "jpn"}}})
	}
	p.rename()
	return p
}

// A season that was begun under the names that merges had before goes on under them,
// and nothing is merged twice.
func TestMergeGoesOnUnderFormerNames(t *testing.T) {
	const (
		was1, was2 = "Show/Show.S01.1080p.x265-Me/Show.S01E01.1080p.x265-Me.mkv", "Show/Show.S01.1080p.x265-Me/Show.S01E02.1080p.x265-Me.mkv"
		now1, now2 = "Show/[Me] Show S01 (1080p x265)/[Me] Show - S01E01 (1080p x265).mkv", "Show/[Me] Show S01 (1080p x265)/[Me] Show - S01E02 (1080p x265).mkv"
		wasS2      = "Show/Show.S02E01.1080p.x265-Me.mkv"
		nowS2      = "Show/[Me] Show - S02E01 (1080p x265).mkv"
		nowS3      = "Show/[Me] Show - S03E01 (1080p x265).mkv"
	)
	for name, tc := range map[string]struct{ there, want, earlier []string }{
		"nothing is there": {nil, []string{now1, now2, nowS2, nowS3}, []string{"", "", "", ""}},
		"the first":        {[]string{was1}, []string{was1, was2, nowS2, nowS3}, []string{was1, "", "", ""}},
		"a loose one":      {[]string{wasS2}, []string{now1, now2, wasS2, nowS3}, []string{"", "", wasS2, ""}},
		"one of each":      {[]string{was1, now2}, []string{now1, now2, nowS2, nowS3}, []string{was1, now2, "", ""}},
	} {
		p := dottedPlan()
		idx := &archive.ArchiveIndex{}
		dir := t.TempDir()
		for _, f := range tc.there {
			idx.Entries = append(idx.Entries, crypto.TarEntryMeta{Path: f, Size: 5})
			write(t, paths.LocalPath(dir, f), "12345")
		}
		var earlier []string
		for _, j := range p.Jobs {
			j.pair.video.item.Size = 99
			earlier = append(earlier, j.UploadedAs(idx))
			want := ""
			if at := earlier[len(earlier)-1]; at != "" {
				want = paths.LocalPath(dir, at)
			}
			if _, got := j.destination(dir); got != want {
				t.Errorf("%s: in a folder %q, want %q", name, got, want)
			}
		}
		if !slices.Equal(earlier, tc.earlier) {
			t.Errorf("%s: found %q, want %q", name, earlier, tc.earlier)
		}
		p.settle(func(rel string) bool {
			_, err := os.Stat(paths.LocalPath(dir, rel))
			return err == nil
		})
		if got := relsOf(p); !slices.Equal(got, tc.want) {
			t.Errorf("%s:\n%s\nwant\n%s", name, strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
		}
		for i, j := range p.Jobs {
			if got := j.UploadedAs(idx); got != tc.earlier[i] {
				t.Errorf("%s: then found %q, want %q", name, got, tc.earlier[i])
			}
		}
	}
}

// What was renamed in the container is found by the path that it had, unless something
// has the path that is looked for.
func TestMergeFindsWhatWasRenamed(t *testing.T) {
	const at, was = "Show/Season 1/One.mkv", "Show/[Me] Show S01 (1080p x265)/[Me] Show - S01E01 (1080p x265).mkv"
	const dots = "Show/Show.S01.1080p.x265-Me/Show.S01E01.1080p.x265-Me.mkv"
	for _, tc := range []struct {
		there []crypto.TarEntryMeta
		want  string
	}{
		{[]crypto.TarEntryMeta{{Path: at, Was: was}}, at},
		{[]crypto.TarEntryMeta{{Path: at, Was: dots}}, at},
		{[]crypto.TarEntryMeta{{Path: at, Was: was}, {Path: dots}}, dots},
		{[]crypto.TarEntryMeta{{Path: at, Was: was, IsDir: true}, {Path: "Show/Two.mkv"}}, ""},
	} {
		j := dottedPlan().Jobs[0]
		if got := j.UploadedAs(&archive.ArchiveIndex{Entries: tc.there}); got != tc.want {
			t.Errorf("%+v: found %q, want %q", tc.there, got, tc.want)
		}
	}
}

// What was merged into the folder of its source is no source, called as merges do now
// or as they did.
func TestOwnOutputsOfReleasesWithDots(t *testing.T) {
	const in, src = "/v/Dr. Stone/", "Dr.STONE.S01.1080p.x265-G/Dr.STONE.S01E01.1080p.x265-G.mkv"
	files := map[string]bool{
		in + src: false,
		in + "Dr.STONE.S01.1080p.x265-Me/Dr.STONE.S01E01.1080p.x265-Me.mkv":                        true,
		in + "[Me] Dr. Stone S01 (1080p x265)/[Me] Dr. Stone - S01E01 (1080p x265).mkv":            true,
		in + "[Me] Dr STONE S01 (1080p x265) [Dual-Audio]/[Me] Dr STONE - S01E01 (1080p x265).mkv": true,
		in + "[Me] Dr. Stone S01 (1080p x265)/[Me] Dr. Stone - S01E02 (1080p x265).mkv":            false,
		in + "[Me] Dr. Stone S01 (1080p x265)/[Me] Dr. Stone - S01E01 (1080p x265) [mux].mkv":      true,
		in + "[H] Dr. Stone S01 (1080p x265)/[H] Dr. Stone - S01E01 (1080p x265).mkv":              false,
	}
	var all []string
	for f := range files {
		all = append(all, f)
	}
	own := ownOutputs(all, "Me")
	for f, want := range files {
		if own[f] != want {
			t.Errorf("%s: own result = %v", strings.TrimPrefix(f, in), own[f])
		}
	}
}
