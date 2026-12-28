package compare

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/player"
)

// listing makes the videos of a source. A name with {01-12} is a file for each
// of these numbers, 1 MiB big.
func listing(names ...string) []player.Item {
	var out []player.Item
	add := func(rel string) {
		out = append(out, player.Item{Name: filepath.Base(rel), Rel: rel, Path: rel, Size: 1 << 20})
	}
	for _, n := range names {
		before, rest, ok := strings.Cut(n, "{")
		span, after, closed := strings.Cut(rest, "}")
		var from, to int
		if _, err := fmt.Sscanf(span, "%d-%d", &from, &to); !ok || !closed || err != nil {
			add(n)
			continue
		}
		for i := from; i <= to; i++ {
			add(fmt.Sprintf("%s%02d%s", before, i, after))
		}
	}
	return out
}

// told is what was found in a source: its releases, and what is compared of it.
func told(target, title string, items []player.Item) []string {
	rels := releasesOf(target, title, items)
	var out []string
	for _, r := range rels {
		where := strings.Join(r.Targets, " + ")
		if len(r.Targets) > 2 {
			where = fmt.Sprintf("%s + %d", r.Targets[0], len(r.Targets)-1)
		}
		out = append(out, fmt.Sprintf("%d %s | %s | %d ep %d videos %d MiB | %s", r.SeasonNo, r.Season, r.Name, r.Episodes, r.Videos, r.Size>>20, where))
	}
	for _, c := range Join(rels) {
		out = append(out, fmt.Sprintf("= %s %v in %d", c.Name, c.seasons, len(c.Targets)))
	}
	return out
}

func TestReleasesOfASource(t *testing.T) {
	ubw := "Animes/Letra F/Fate (Franquia)/[2014] Fate-stay night - Unlimited Blade Works"
	for _, c := range []struct {
		what, target, title string
		names               []string
		want                []string
	}{
		{"seasons in folders of their own, two releases in each", ubw, "", []string{
			"[2014.1] Fate-stay night Unlimited Blade Works Prologue/[#AnimeNSK]_Fate_Stay_Night_-_Unlimited_Blade_Works_-_00_[Blu-Ray_1920x1080]_[HEVC_10Bit]_(7988BC5A).mkv",
			"[2014.1] Fate-stay night Unlimited Blade Works Prologue/[Anitsu-EA] Fate stay night - Unlimited Blade Works - 00 [BD 1080p x265 FLAC] [CCF7D36C].mkv",
			"[2014.2] Fate-stay night Unlimited Blade Works/[#AnimeNSK]_Fate_Stay_Night_-_Unlimited_Blade_Works_- [Blu-Ray_1920x1080]_[HEVC_10Bit]/[#AnimeNSK]_Fate_Stay_Night_-_Unlimited_Blade_Works_-_{01-12}_[Blu-Ray_1920x1080]_[HEVC_10Bit]_(0A3F1D27).mkv",
			"[2014.2] Fate-stay night Unlimited Blade Works/[Anitsu-EA] Fate stay night - Unlimited Blade Works - [BD 1080p x265 FLAC]/[Anitsu-EA] Fate stay night - Unlimited Blade Works - {01-12} [BD 1080p x265 FLAC] [B1D2C3E4].mkv",
			"[2015.1] Fate-stay night Unlimited Blade Works 2nd Season/[#AnimeNSK]_Fate_Stay_Night_-_Unlimited_Blade_Works_- [Blu-Ray_1920x1080]_[HEVC_10Bit]/[#AnimeNSK]_Fate_Stay_Night_-_Unlimited_Blade_Works_-_{13-25}_[Blu-Ray_1920x1080]_[HEVC_10Bit]_(1D3EFC9D).mkv",
			"[2015.1] Fate-stay night Unlimited Blade Works 2nd Season/[Anitsu-EA] Fate stay night - Unlimited Blade Works - [BD 1080p x265 FLAC]/[Anitsu-EA] Fate stay night - Unlimited Blade Works - {13-25} [BD 1080p x265 FLAC] [BEBEED19].mkv",
			"[2015.2] Fate-stay night Unlimited Blade Works 2nd Season - Sunny Day/[Anitsu-EA] Fate stay night - Unlimited Blade Works - OVA Sunny Day [BD 1080p x265 FLAC] [0C1D2E3F].mkv",
		}, []string{
			"0 [2014.1] Fate-stay night Unlimited Blade Works Prologue | [#AnimeNSK] [Blu-Ray 1920x1080] [HEVC 10Bit] | 1 ep 1 videos 1 MiB | " + ubw + "/[2014.1] Fate-stay night Unlimited Blade Works Prologue/[#AnimeNSK]_Fate_Stay_Night_-_Unlimited_Blade_Works_-_00_[Blu-Ray_1920x1080]_[HEVC_10Bit]_(7988BC5A).mkv",
			"0 [2014.1] Fate-stay night Unlimited Blade Works Prologue | [Anitsu-EA] [BD 1080p x265 FLAC] | 1 ep 1 videos 1 MiB | " + ubw + "/[2014.1] Fate-stay night Unlimited Blade Works Prologue/[Anitsu-EA] Fate stay night - Unlimited Blade Works - 00 [BD 1080p x265 FLAC] [CCF7D36C].mkv",
			"1 [2014.2] Fate-stay night Unlimited Blade Works | [#AnimeNSK] [Blu-Ray 1920x1080] [HEVC 10Bit] | 12 ep 12 videos 12 MiB | " + ubw + "/[2014.2] Fate-stay night Unlimited Blade Works/[#AnimeNSK]_Fate_Stay_Night_-_Unlimited_Blade_Works_- [Blu-Ray_1920x1080]_[HEVC_10Bit]",
			"1 [2014.2] Fate-stay night Unlimited Blade Works | [Anitsu-EA] [BD 1080p x265 FLAC] | 12 ep 12 videos 12 MiB | " + ubw + "/[2014.2] Fate-stay night Unlimited Blade Works/[Anitsu-EA] Fate stay night - Unlimited Blade Works - [BD 1080p x265 FLAC]",
			"2 [2015.1] Fate-stay night Unlimited Blade Works 2nd Season | [#AnimeNSK] [Blu-Ray 1920x1080] [HEVC 10Bit] | 13 ep 13 videos 13 MiB | " + ubw + "/[2015.1] Fate-stay night Unlimited Blade Works 2nd Season/[#AnimeNSK]_Fate_Stay_Night_-_Unlimited_Blade_Works_- [Blu-Ray_1920x1080]_[HEVC_10Bit]",
			"2 [2015.1] Fate-stay night Unlimited Blade Works 2nd Season | [Anitsu-EA] [BD 1080p x265 FLAC] | 13 ep 13 videos 13 MiB | " + ubw + "/[2015.1] Fate-stay night Unlimited Blade Works 2nd Season/[Anitsu-EA] Fate stay night - Unlimited Blade Works - [BD 1080p x265 FLAC]",
			"3 [2015.2] Fate-stay night Unlimited Blade Works 2nd Season - Sunny Day | [Anitsu-EA] [BD 1080p x265 FLAC] | 0 ep 1 videos 1 MiB | " + ubw + "/[2015.2] Fate-stay night Unlimited Blade Works 2nd Season - Sunny Day",
			"= [#AnimeNSK] [Blu-Ray 1920x1080] [HEVC 10Bit] [0 1 2] in 3",
			"= [Anitsu-EA] [BD 1080p x265 FLAC] [0 1 2 3] in 4",
		}},
		{"two releases of the only season", "local:/a/Show", "Show", []string{
			"[A] Show [BD 1080p]/[A] Show - {01-03} [BD 1080p][12AB34CD].mkv", "[A] Show [BD 1080p]/Extras/NCOP.mkv",
			"[B] Show [WEB 1080p]/Show - S01E{01-03} [B].mkv",
		}, []string{
			"0  | [A] [BD 1080p] | 3 ep 4 videos 4 MiB | local:/a/Show/[A] Show [BD 1080p]",
			"0  | [B] [WEB 1080p] | 3 ep 3 videos 3 MiB | local:/a/Show/[B] Show [WEB 1080p]",
			"= [A] [BD 1080p] [0] in 1", "= [B] [WEB 1080p] [0] in 1",
		}},
		{"loose files of two groups and seasons, in a torrent", "nyaa:12", "Show pack", []string{
			"[A] Show S01E{01-02} [1080p].mkv", "[B] Show S01E{01-02} [720p].mkv", "[A] Show S02E{01-02} [1080p].mkv",
		}, []string{
			"0 Season 1 | [A] [1080p] | 2 ep 2 videos 2 MiB | nyaa:12|[A] Show S01E01 [1080p].mkv + nyaa:12|[A] Show S01E02 [1080p].mkv",
			"0 Season 1 | [B] [720p] | 2 ep 2 videos 2 MiB | nyaa:12|[B] Show S01E01 [720p].mkv + nyaa:12|[B] Show S01E02 [720p].mkv",
			"1 Season 2 | [A] [1080p] | 2 ep 2 videos 2 MiB | nyaa:12|[A] Show S02E01 [1080p].mkv + nyaa:12|[A] Show S02E02 [1080p].mkv",
			"= [A] [1080p] [0 1] in 4", "= [B] [720p] [0] in 2",
		}},
		{"one release of three seasons, in a container", "remote:x:Animes/Show.tar.enc", "Show.tar.enc", []string{
			"Show/Show [BD 1080p][Ani]/Show - {01-02} [BD 1080p][Ani].mkv", "Show/Show 2nd Season [BD 1080p][Ani]/Show 2nd Season - {01-02} [BD 1080p][Ani].mkv",
			"Show/Show 3rd Season [BD 1080p HEVC][Ani]/Show 3rd Season - {01-02} [BD 1080p HEVC][Ani].mkv",
		}, []string{
			"0 Show | [BD 1080p] [Ani] | 2 ep 2 videos 2 MiB | remote:x:Animes/Show.tar.enc|Show/Show [BD 1080p][Ani]",
			"1 Show 2nd Season | [BD 1080p] [Ani] | 2 ep 2 videos 2 MiB | remote:x:Animes/Show.tar.enc|Show/Show 2nd Season [BD 1080p][Ani]",
			"2 Show 3rd Season | [BD 1080p HEVC] [Ani] | 2 ep 2 videos 2 MiB | remote:x:Animes/Show.tar.enc|Show/Show 3rd Season [BD 1080p HEVC][Ani]",
			"= [BD 1080p] [Ani] [0 1 2] in 3",
		}},
		{"the first season is listed after the second", "local:/a/Show", "Show", []string{
			"Show 2nd Season [BD]/[A] Show 2nd Season - {01-02}.mkv", "Show 3rd Season [BD]/[A] Show 3rd Season - {01-02}.mkv", "Show [BD]/[A] Show - {01-02}.mkv",
		}, []string{
			"0 Show | [BD] | 2 ep 2 videos 2 MiB | local:/a/Show/Show [BD]", "1 Show 2nd Season | [BD] | 2 ep 2 videos 2 MiB | local:/a/Show/Show 2nd Season [BD]",
			"2 Show 3rd Season | [BD] | 2 ep 2 videos 2 MiB | local:/a/Show/Show 3rd Season [BD]", "= [BD] [0 1 2] in 3",
		}},
		{"two releases of a group stay apart in the seasons that have both", "local:/a/Show", "Show", []string{
			"Season 1/[A] Show [BD 1080p]/[A] Show - {01-02} [BD 1080p].mkv", "Season 1/[A] Show [WEB 720p]/[A] Show - {01-02} [WEB 720p].mkv",
			"Season 2/[A] Show [WEB 720p]/[A] Show - {01-02} [WEB 720p].mkv",
		}, []string{
			"0 Season 1 | [A] [BD 1080p] | 2 ep 2 videos 2 MiB | local:/a/Show/Season 1/[A] Show [BD 1080p]",
			"0 Season 1 | [A] [WEB 720p] | 2 ep 2 videos 2 MiB | local:/a/Show/Season 1/[A] Show [WEB 720p]",
			"1 Season 2 | [A] [WEB 720p] | 2 ep 2 videos 2 MiB | local:/a/Show/Season 2",
			"= [A] [BD 1080p] [0] in 1", "= [A] [WEB 720p] [0 1] in 2",
		}},
		{"which of the second season's goes on from the first isn't known", "local:/a/Show", "Show", []string{
			"Season 1/[A] Show [BD]/[A] Show - 01 [BD].mkv", "Season 2/[A] Show [DVD]/[A] Show - 01 [DVD].mkv", "Season 2/[A] Show [WEB]/[A] Show - 01 [WEB].mkv",
		}, []string{
			"0 Season 1 | [A] [BD] | 1 ep 1 videos 1 MiB | local:/a/Show/Season 1", "1 Season 2 | [A] [DVD] | 1 ep 1 videos 1 MiB | local:/a/Show/Season 2/[A] Show [DVD]",
			"1 Season 2 | [A] [WEB] | 1 ep 1 videos 1 MiB | local:/a/Show/Season 2/[A] Show [WEB]", "= [A] [BD] [0] in 1", "= [A] [DVD] [1] in 1", "= [A] [WEB] [1] in 1",
		}},
		{"two folders that are called the same but for a number", "local:/a/Show", "Show", []string{"Show [BD]/Show - 01.mkv", "Show [BD] (2)/Show - 01.mkv"}, []string{
			"0  | Show [BD] | 1 ep 1 videos 1 MiB | local:/a/Show/Show [BD]", "0  | Show [BD] (2) | 1 ep 1 videos 1 MiB | local:/a/Show/Show [BD] (2)", "= Show [BD] [0] in 1", "= Show [BD] (2) [0] in 1",
		}},
		{"a corrected episode, OVAs and an opening are of the release", "local:/a/[A] Show [BD]", "[A] Show [BD]", []string{
			"[A] Show - {01-03} [BD].mkv", "[A] Show - 02v2 [BD].mkv", "[A] Show - OP 04.mkv", "OVAs/[A] Show OVA - 01 [BD].mkv",
		}, []string{"0  | [A] [BD] | 3 ep 6 videos 6 MiB | local:/a/[A] Show [BD]", "= [A] [BD] [0] in 1"}},
	} {
		got := told(c.target, c.title, listing(c.names...))
		if !slices.Equal(got, c.want) {
			t.Errorf("%s:\n got %s\nwant %s", c.what, strings.Join(got, "\n     "), strings.Join(c.want, "\n     "))
		}
	}
	if releasesOf("local:/a", "a", nil) != nil {
		t.Error("a source without videos has releases")
	}
}

// A source with several releases is only read once it is known which one.
func TestReadOneOfTheReleases(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Extras", "Show")
	makeVideo(t, filepath.Join(dir, "Show", "[A] Show [BD]", "[A] Show - 01 [BD].mkv"), 1, "640x360", "jpn")
	makeVideo(t, filepath.Join(dir, "Show", "[B] Show [WEB]", "[B] Show - 01 [WEB].mkv"), 1, "320x180", "por")
	makeVideo(t, filepath.Join(dir, "Show 2nd Season", "[A] Show 2nd Season [BD]", "[A] Show 2nd Season - 01 [BD].mkv"), 1, "640x360", "jpn")
	target := "local:" + dir

	asked := Read(t.Context(), target, Options{Split: true})
	if !asked.Asks() || asked.Sample != "" || len(asked.Releases) != 3 || asked.Label != "Show" {
		t.Fatalf("not asked which: %+v", asked)
	}
	if whole := Read(t.Context(), target, Options{}); whole.Asks() || !whole.OK() || whole.Episodes != 3 || !slices.Equal(whole.From(), []string{target}) {
		t.Fatalf("all of it: %+v", whole)
	}

	type step struct{ read, all int }
	var steps []step
	got := ReadAll(t.Context(), []string{target, "local:" + dir + "/missing"}, Options{}, func(read, all int, _ Source) { steps = append(steps, step{read, all}) })
	if len(got) != 3 || got[2].Err == "" {
		t.Fatalf("%d sources: %+v", len(got), got)
	}
	a, b := got[0], got[1]
	if !a.OK() || a.Label != "[A] [BD]" || a.VideoLine() != "H.264 360p" || a.Episodes != 2 || !slices.Equal(a.Seasons, []string{"Show", "Show 2nd Season"}) ||
		!slices.Equal(a.From(), []string{target + "/Show/[A] Show [BD]", target + "/Show 2nd Season"}) {
		t.Errorf("the release of both seasons: %q %q %d %q %q", a.Label, a.VideoLine(), a.Episodes, a.Seasons, a.From())
	}
	if !b.OK() || b.Label != "[B] [WEB]" || b.VideoLine() != "H.264 180p" || b.AudioLine() != "por FLAC 1.0" || !slices.Equal(b.Seasons, []string{"Show"}) || a.ID() == b.ID() {
		t.Errorf("the other: %+v", b)
	}
	if last := steps[len(steps)-1]; len(steps) != 3 || last != (step{3, 3}) {
		t.Errorf("told of %v", steps)
	}

	if err := os.RemoveAll(filepath.Join(dir, "Show 2nd Season")); err != nil {
		t.Fatal(err)
	}
	gone := Read(t.Context(), target, Options{Choice: &Choice{Name: "[A]", Targets: []string{target + "/Show 2nd Season"}}})
	if gone.OK() || gone.Err == "" || gone.ID() != ID(target, []string{target + "/Show 2nd Season"}) {
		t.Errorf("a release that is gone: %+v", gone)
	}
}

// Two seasons of one folder can't be merged, nor is one better than the other.
func TestAnotherSeason(t *testing.T) {
	of := func(target string, total int, audio string, seasons ...int) Source {
		s := src(1080, 25, total, audio, audio)
		s.Target, s.seasons, s.Info.DurationSec = target, seasons, 24*60
		return s
	}
	all := []Source{of("a", 80, "jpn", 0, 1), of("a", 90, "por", 2), of("a", 70, "por", 1)}
	if note := EditionNote(all, 1); note != "Another season than 1" {
		t.Errorf("note %q", note)
	}
	if EditionNote(all, 2) != "" || Best(all) != 0 {
		t.Errorf("a source with one of the seasons is told apart: %q, best %d", EditionNote(all, 2), Best(all))
	}
	if p := Suggest(all); p.Video != 0 || p.Audio != 2 || p.Subs != 2 {
		t.Errorf("suggests %+v", p)
	}
	// What the seasons of another source are isn't known.
	other := []Source{of("a", 80, "jpn", 0), of("b", 90, "por", 1)}
	if EditionNote(other, 1) != "" || Best(other) != 1 {
		t.Errorf("sources of two folders: %q", EditionNote(other, 1))
	}
}
