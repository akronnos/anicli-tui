package compare

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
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
	if note := EditionNote(all, 1); note != "Other episodes than 1" {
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

// The user's case: the episodes of "91 Days" in one folder, its special in
// another, and a release that has them all.
func TestSourcesThatCompleteEachOther(t *testing.T) {
	const folder = "Animes/0-9/91 Days"
	of := func(target string, picture, total int, audio, subs string, seasons []int, minutes float64, names ...string) Source {
		s := src(1080, picture, total, audio, subs)
		s.Target, s.seasons, s.Info.DurationSec, s.Files = target, seasons, minutes*60, listing(names...)
		return s
	}
	days := of(folder, 22, 83, "jpn", "por", []int{0}, 24, "91 Days/91 Days/91 Days [Valar e Leonardo] [BD 1080p]/[VF] 91Days {01-12} [BD 10bits 1920x1080].mkv")
	special := of(folder, 22, 83, "jpn", "por", []int{1}, 25, "91 Days/91 Days - Especial/[Anirrent] 91 Days - 13 Especial [BDRip][1920x1080][AV1][Opus][B34F14DF][PT-BR].mkv")
	udf := of("nyaa:1319208", 25, 90, "eng jpn", "eng", nil, 24, "[UDF] 91 Days (BDRip 1080p)/[UDF] 91 Days - NCOP.mkv", "[UDF] 91 Days (BDRip 1080p)/[UDF] 91 Days - {01-13}v2 (BDRip 1080p x264 FLACx2) [dual-audio].mkv")

	all := []Source{days, special, udf}
	if got, want := Suggest(all), (Pick{Video: 2, Audio: -1, Subs: 0, MoreSubs: []int{1}}); !reflect.DeepEqual(got, want) {
		t.Errorf("suggests %+v, want %+v", got, want)
	}
	if got := Suggest(all).SubsFrom(); !slices.Equal(got, []int{0, 1}) || Suggest(all).AudioFrom() != nil {
		t.Errorf("subtitles from %v", got)
	}
	if a, b := days.Covers(udf), special.Covers(udf); len(a) != 13 || a.Count() != 12 || a[12] || b.Count() != 1 || !b[12] {
		t.Errorf("covers %v and %v", a, b)
	}
	if note := EditionNote(all, 1); note != "Other episodes than 1" {
		t.Errorf("note %q", note)
	}
	// In whatever order they were opened.
	if got, want := Suggest([]Source{udf, special, days}), (Pick{Video: 0, Audio: -1, Subs: 2, MoreSubs: []int{1}}); !reflect.DeepEqual(got, want) {
		t.Errorf("the other way round: %+v, want %+v", got, want)
	}
	// A better score doesn't make a special stand for the episodes.
	better := special
	better.Info.Score.Total = 95
	if got := Suggest([]Source{udf, better, days}); got.Subs != 2 || !slices.Equal(got.MoreSubs, []int{1}) {
		t.Errorf("a special scored higher: %+v", got)
	}

	// What has episodes that another gives already would only repeat them.
	most := of("nyaa:2", 22, 80, "jpn", "por", nil, 24, "[X] 91 Days - {10-13}.mkv")
	if got := Suggest([]Source{days, most, udf}); got.Subs != 0 || got.MoreSubs != nil {
		t.Errorf("a source that repeats some: %+v", got)
	}
	// Nor does one without Portuguese, one that failed, or another edition.
	foreign, failed, long := special, Source{Target: folder, Err: "x", Files: special.Files}, special
	foreign.Info.Subtitles = nil
	long.Target, long.seasons, long.Info.DurationSec = "nyaa:3", nil, 50*60
	for what, s := range map[string]Source{"no Portuguese": foreign, "failed": failed, "another edition": long} {
		if got := Suggest([]Source{days, s, udf}); got.Subs != 0 || got.MoreSubs != nil {
			t.Errorf("%s: %+v", what, got)
		}
	}
	// A special of the same folder may be short.
	short := special
	short.Info.DurationSec = 8 * 60
	if got := Suggest([]Source{days, short, udf}); !slices.Equal(got.MoreSubs, []int{1}) {
		t.Errorf("a short special: %+v", got)
	}
	cut := days
	cut.Info.DurationSec = 50 * 60
	if Fits(udf, cut, short) {
		t.Error("it completes what doesn't go with the video")
	}
	if !Fits(udf, days, short) || Fits(udf, short, short) || Fits(udf, days, long) || !Fits(udf, days, days) {
		t.Error("what goes with the video isn't told")
	}

	// Both audio and subtitles, for two seasons by different groups.
	first := of("local:/a", 20, 70, "por", "por", []int{0}, 24, "Show/[A] Show - {01-12}.mkv")
	second := of("local:/a", 20, 75, "por", "por", []int{1}, 24, "Show 2nd Season/[B] Show 2nd Season - {13-24}.mkv")
	whole := of("nyaa:4", 25, 90, "jpn", "eng", nil, 24, "[C] Show/[C] Show - {01-24}.mkv")
	if got, want := Suggest([]Source{first, second, whole}), (Pick{Video: 2, Audio: 0, Subs: 0, MoreAudio: []int{1}, MoreSubs: []int{1}}); !reflect.DeepEqual(got, want) {
		t.Errorf("two seasons: %+v, want %+v", got, want)
	}

	for what, c := range map[string]struct {
		a, b Source
		want bool
	}{
		"episodes and special": {days, special, true}, "the same": {days, days, false}, "all of them": {days, udf, false}, "nothing told": {src(1080, 1, 1, "jpn", ""), src(1080, 1, 1, "jpn", ""), false},
		"seasons that number alike": {of("local:/a", 1, 1, "jpn", "", []int{0}, 24, "Show/[A] Show - {01-02}.mkv"), of("local:/a", 1, 1, "jpn", "", []int{1}, 24, "Sequel/[A] Show - {01-02}.mkv"), true},
		"special of another site":   {days, of("nyaa:5", 1, 1, "jpn", "", nil, 24, "[Y] 91 Days - 13.mkv"), true},
	} {
		if Apart([]Source{c.a, c.b}, 0, 1) != c.want || Apart([]Source{c.b, c.a}, 0, 1) != c.want {
			t.Errorf("%s: apart isn't %v", what, c.want)
		}
	}
	// Films have no numbers: all the videos count.
	film := of("local:/f", 1, 1, "jpn", "", nil, 90, "[A] Film [BD].mkv")
	if got := film.Covers(of("nyaa:6", 1, 1, "jpn", "", nil, 90, "[B] Film (1080p).mkv")); len(got) != 1 || got.Count() != 1 {
		t.Errorf("a film: %v", got)
	}
	if days.Covers(src(1080, 1, 1, "jpn", "")) != nil {
		t.Error("a source without names has episodes")
	}
}

// The user's case, "Elfen Lied": the best release has the episodes and the OVA in
// a torrent each, and the subtitles are in one folder with all of them.
func TestVideoOfSourcesThatCompleteEachOther(t *testing.T) {
	of := func(target string, picture, total int, audio, subs string, names ...string) Source {
		s := src(1080, picture, total, audio, subs)
		s.Target, s.Info.DurationSec, s.Files = target, 25*60, listing(names...)
		s.Videos = len(s.Files)
		s.Episodes = len(regular(s.parsed().clips))
		return s
	}
	const tail = ".1080p.BluRay.Dual-Audio.Opus2.0.x265-BlackRose"
	rem := of("remote:a:Elfen_Lied.tar.enc", 20, 79, "jpn", "por eng", "Elfen Lied + OVA [Mattmurdock] [BD 1080p]/Elfen Lied - {01-13} [BD 1080p x265 AAC 5.1][Mattmurdock].mkv",
		"Elfen Lied + OVA [Mattmurdock] [BD 1080p]/Elfen Lied - 10.5 [BD 1080p x265 AAC 5.1][Mattmurdock].mkv")
	episodes := of("nyaa:2085213", 25, 88, "jpn eng", "eng", "Elfen.Lied.S01"+tail+"/Elfen.Lied.S01E{01-13}"+tail+".mkv")
	ova := of("nyaa:2085214", 25, 88, "jpn eng", "eng", "Elfen.Lied.S00E01"+tail+".mkv")

	suggests := func(what string, all []Source, want Pick) {
		t.Helper()
		if got := Suggest(all); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: suggests %+v, want %+v", what, got, want)
		}
	}
	both := Pick{Video: 1, MoreVideo: []int{2}, Audio: -1, Subs: 0}
	suggests("as compared", []Source{rem, episodes, ova}, both)
	suggests("the OVA before", []Source{ova, rem, episodes}, Pick{Video: 2, MoreVideo: []int{0}, Audio: -1, Subs: 1})
	if got := Suggest([]Source{rem, episodes, ova}).VideoFrom(); !slices.Equal(got, []int{1, 2}) || noPick().VideoFrom() != nil {
		t.Errorf("the video comes from %v", got)
	}
	better := ova
	better.Info.Score.Total, better.Info.Score.Breakdown.Resolution = 95, 30
	suggests("the OVA looks better", []Source{rem, episodes, better}, both)
	if a, b := rem.Covers(episodes, ova), rem.Covers(ova); len(a) != 14 || a.Count() != 14 || len(b) != 1 || b.Count() != 1 {
		t.Errorf("covers %v and %v", a, b)
	}

	// The OVA of another group, no better than what has the subtitles.
	worse := ova
	worse.Info.Score.Total, worse.Info.Score.Breakdown.Resolution = 70, 15
	one := Pick{Video: 1, Audio: -1, Subs: 0}
	suggests("a worse OVA", []Source{rem, episodes, worse}, one)
	whole := of("nyaa:3", 24, 85, "jpn", "eng", "[X] Elfen Lied/[X] Elfen Lied - {01-13}.mkv", "[X] Elfen Lied/[X] Elfen Lied OVA.mkv")
	suggests("a better OVA in a release that has it all", []Source{rem, episodes, whole}, one)
	suggests("two of the same", []Source{rem, episodes, ova, whole}, both)

	long := ova
	long.Info.DurationSec = 50 * 60
	suggests("an OVA that may be another edition", []Source{rem, episodes, long}, one)

	// What has the Portuguese already isn't merged, nor what would get nothing.
	dubbed := ova
	dubbed.Info.Subtitles = rem.Info.Subtitles
	suggests("an OVA that lacks something else", []Source{rem, episodes, dubbed}, one)
	done, full := episodes, ova
	done.Info.Audio, done.Info.Subtitles = src(0, 0, 0, "por", "").Info.Audio, rem.Info.Subtitles
	suggests("episodes that lack nothing", []Source{rem, done, full}, Pick{Video: 2, Audio: -1, Subs: 0})
	short := of("remote:a:Elfen_Lied.tar.enc", 20, 79, "jpn", "por", "Elfen Lied - {01-13} [BD 1080p].mkv")
	suggests("subtitles without the OVA", []Source{short, episodes, ova}, one)
	only := of("remote:a:OVA.tar.enc", 20, 79, "jpn", "por", "Elfen Lied - 10.5 [BD 1080p].mkv", "Elfen Lied - NCOP.mkv")
	suggests("subtitles of the OVA alone", []Source{only, episodes, ova}, Pick{Video: 2, Audio: -1, Subs: 0})
	suggests("subtitles of each in a folder of its own", []Source{short, only, episodes, ova}, Pick{Video: 2, MoreVideo: []int{3}, Audio: -1, Subs: 0, MoreSubs: []int{1}})

	// Names that say nothing add nothing.
	unknown := ova
	unknown.Files = nil
	suggests("a source without names", []Source{rem, episodes, unknown}, one)
	strange := of("nyaa:4", 24, 87, "jpn", "eng", "[Y] Elfen Lied/Begegnung.mkv", "[Y] Elfen Lied/Vernichtung.mkv")
	suggests("episodes without numbers", []Source{rem, episodes, strange}, one)

	// Two seasons that begin with 1 each may be of anything.
	first := of("nyaa:5", 25, 90, "jpn", "eng", "[A] Show - {01-12}.mkv")
	sequel := of("nyaa:6", 25, 89, "jpn", "eng", "[A] Show Sequel - {01-12}.mkv")
	subbed := of("local:/s", 20, 70, "jpn", "por", "Show/[S] Show - {01-12}.mkv")
	suggests("two seasons from 1", []Source{subbed, first, sequel}, one)
	second := of("nyaa:7", 25, 89, "jpn", "eng", "[A] Show 2nd Season - {13-24}.mkv")
	all := of("local:/s", 20, 70, "jpn", "por", "Show/[S] Show - {01-24}.mkv")
	suggests("two seasons that go on", []Source{all, first, second}, both)

	// Folders of one anime complete each other too, in whatever order.
	days, special := of("Animes/Show", 25, 90, "jpn", "eng", "Show/[A] Show - {01-12}.mkv"), of("Animes/Show", 25, 90, "jpn", "eng", "Show - Special/[A] Show - 13.mkv")
	days.seasons, special.seasons = []int{0}, []int{1}
	thirteen := of("nyaa:8", 20, 70, "jpn", "por", "[S] Show - {01-13}.mkv")
	suggests("two folders", []Source{thirteen, days, special}, both)
	suggests("two folders, the other way round", []Source{special, days, thirteen}, Pick{Video: 1, MoreVideo: []int{0}, Audio: -1, Subs: 2})

	for what, c := range map[string]struct {
		a, b Source
		want bool
	}{
		"episodes and OVA": {episodes, ova, true}, "all and OVA": {rem, ova, false}, "OVA by a name without a number": {whole, ova, false},
		"loose episodes":     {of("nyaa:8", 1, 1, "", "", "[L] Show - 05.mkv"), of("nyaa:9", 1, 1, "", "", "[L] Show - 06.mkv"), true},
		"each episode twice": {of("nyaa:8", 1, 1, "", "", "[L] Show - {05-06}.mkv"), of("nyaa:9", 1, 1, "", "", "[M] Show - {05-06}.mkv", "[N] Show - {05-06}.mkv"), false},
		"the same, loose":    {of("nyaa:8", 1, 1, "", "", "[L] Show - 05.mkv"), of("nyaa:9", 1, 1, "", "", "[M] Show - 05.mkv"), false},
		"openings of each":   {of("nyaa:8", 1, 1, "", "", "[L] Show - {01-03}.mkv", "[L] Show - NCOP1.mkv"), of("nyaa:9", 1, 1, "", "", "[L] Show - {04-06}.mkv", "[L] Show - NCOP1.mkv"), true},
	} {
		if Apart([]Source{c.a, c.b}, 0, 1) != c.want || Apart([]Source{c.b, c.a}, 0, 1) != c.want {
			t.Errorf("%s: apart isn't %v", what, c.want)
		}
	}
}

// The user's case, "Dr. Stone": the subtitles are in a release of both seasons, the
// best video is in one torrent for each, and the second doesn't say that it is.
func TestVideoOfTwoSeasons(t *testing.T) {
	of := func(target string, total int, subs string, names ...string) Source {
		s := src(1080, total/4, total, "jpn eng", subs)
		s.Target, s.Info.DurationSec, s.Files = target, 24*60, listing(names...)
		s.Videos, s.Episodes = len(s.Files), len(regular(s.parsed().clips))
		return s
	}
	judas := of("nyaa:1655039", 84, "eng por", "[Judas] Dr. Stone S1/[Judas] Dr. Stone - S01E{01-24}.mkv", "[Judas] Dr. Stone S1/Extras/[Judas] Dr. Stone - S01 NCED 01.mkv", "[Judas] Dr. Stone S2/[Judas] Dr. Stone - S02E{01-11}.mkv")
	fle := of("tosho:525802", 93, "eng", "Dr.STONE.S01E{01-24}.1080p.BluRay.Opus2.0.x265-FLE.mkv", "Extras/Dr.STONE.S01NCED1.1080p.BluRay.Opus2.0.x265-FLE.mkv")
	sam := of("nyaa:1634504", 93, "eng", "[sam] Dr. STONE - Stone Wars - {01-11} [BD 1080p FLAC] [610F31C0].mkv", "Extras/[sam] Dr. STONE - Stone Wars - NCED [BD 1080p FLAC] [4F953F26].mkv")

	for _, c := range []struct {
		what string
		in   []Source
		want Pick
	}{
		{"as compared", []Source{judas, fle, sam}, Pick{Video: 1, MoreVideo: []int{2}, Audio: -1, Subs: 0}},
		{"in another order", []Source{sam, judas, fle}, Pick{Video: 2, MoreVideo: []int{0}, Audio: -1, Subs: 1}},
		{"only the second", []Source{judas, sam}, Pick{Video: 1, Audio: -1, Subs: 0}},
		{"nothing tells the seasons", []Source{of("nyaa:2", 84, "por", "[P] Dr. Stone - S01E{01-24}.mkv"), fle, sam}, Pick{Video: 1, Audio: -1, Subs: 0}},
	} {
		if got := Suggest(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: suggests %+v, want %+v", c.what, got, c.want)
		}
	}
	if c := judas.Covers(fle, sam); len(c) != 35 || c.Count() != 35 {
		t.Errorf("subtitles for %d of %d", c.Count(), len(c))
	}
	failed := judas
	failed.Err = "x"
	if all := []Source{judas, fle, sam}; !Apart(all, 1, 2) || !Apart(all, 2, 1) || Apart(all, 0, 2) || Apart([]Source{fle, sam}, 0, 1) || Apart([]Source{failed, fle, sam}, 1, 2) {
		t.Error("what the third source tells of the two isn't used, or it is without it")
	}
	if got := judas.Stated(); !slices.Equal(got, []int{1, 2}) || sam.Stated() != nil {
		t.Errorf("seasons %v and %v", got, sam.Stated())
	}
	// The other way round: the subtitles are in two, and one has the video of both.
	first, second := of("nyaa:5", 70, "por", "[Erai] Dr. Stone - {01-24}.mkv"), of("nyaa:6", 71, "por", "[Erai] Dr. Stone - Stone Wars - {01-11}.mkv")
	best := of("nyaa:7", 95, "eng", "[B] Dr. STONE - S01E{01-24}.mkv", "[B] Dr. STONE - S02E{01-11}.mkv")
	if got, want := Suggest([]Source{best, first, second}), (Pick{Video: 0, Audio: -1, Subs: 1, MoreSubs: []int{2}}); !reflect.DeepEqual(got, want) {
		t.Errorf("subtitles of two: %+v, want %+v", got, want)
	}
}
