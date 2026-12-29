package mux

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/config"
	"anicli-tui/internal/player"
)

func testFiles(names ...string) []*file {
	var out []*file
	for _, n := range names {
		f := &file{item: player.Item{Name: path.Base(n), Title: n, Path: n}}
		f.describe()
		out = append(out, f)
	}
	return out
}

// testRole makes a role of one source, or of several set apart by "|".
func testRole(name string, files []string) role {
	r := role{name: name}
	for len(files) > 0 {
		n := slices.Index(files, "|")
		if n < 0 {
			n = len(files)
		}
		r.sources = append(r.sources, source{"source " + string(rune('1'+len(r.sources))), testFiles(files[:n]...)})
		files = files[min(n+1, len(files)):]
	}
	return r
}

// pairing renders what pairFiles did, one line per pair or leftover.
func pairing(videos, audio, subs []string) []string {
	pairs, left := pairFiles(testFiles(videos...), testRole("audio", audio), testRole("subtitle", subs))
	var out []string
	for _, p := range pairs {
		parts := []string{p.video.item.Title}
		for _, a := range p.audio {
			parts = append(parts, "a:"+a.item.Title)
		}
		for _, s := range p.subs {
			parts = append(parts, "s:"+s.item.Title)
		}
		line := strings.Join(parts, " ")
		if len(p.notes) > 0 {
			line += " !" + strings.Join(p.notes, "; ")
		}
		out = append(out, line)
	}
	for _, u := range left {
		out = append(out, "- "+u.Name+": "+u.Reason)
	}
	return out
}

func TestPairFiles(t *testing.T) {
	for _, tc := range []struct {
		name                string
		videos, audio, subs []string
		want                []string
	}{
		{
			name:   "different naming, extras and gaps are reported",
			videos: []string{"Show S01E01.mkv", "Show S01E02.mkv", "Show S01E03.mkv", "Show NCOP1.mkv"},
			audio:  []string{"[A] Show - 01.mkv", "[A] Show - 02.mkv", "[A] Show - 03.mkv"},
			subs:   []string{"S/ep01.mkv", "S/ep02.mkv", "S/ep04.mkv"},
			want: []string{
				"Show S01E01.mkv a:[A] Show - 01.mkv s:S/ep01.mkv",
				"Show S01E02.mkv a:[A] Show - 02.mkv s:S/ep02.mkv",
				"- Show S01E03.mkv: no subtitle for S01E03",
				"- Show NCOP1.mkv: no audio for NCOP1; no subtitle for NCOP1",
				"- [A] Show - 03.mkv: source of audio without a matching video",
				"- S/ep04.mkv: source of subtitle without a matching video",
			},
		},
		{
			name:   "seasons stay apart, and the unnumbered one is the first",
			videos: []string{"Show - 01.mkv", "Show S2 - 01.mkv"},
			audio:  []string{"Show/Season 1/01.mkv", "Show/Season 2/01.mkv"},
			want: []string{
				"Show - 01.mkv a:Show/Season 1/01.mkv",
				"Show S2 - 01.mkv a:Show/Season 2/01.mkv",
			},
		},
		{
			name:   "a source without seasons does not serve two of them",
			videos: []string{"S01E01.mkv", "S02E01.mkv"},
			audio:  []string{"Show - 01.mkv", "Show - 02.mkv"},
			want: []string{
				"- S01E01.mkv: no audio for S01E01",
				"- S02E01.mkv: no audio for S02E01",
				"- Show - 01.mkv: source of audio without a matching video",
				"- Show - 02.mkv: source of audio without a matching video",
			},
		},
		{
			name:   "v2 replaces v1, other duplicates are ambiguous",
			videos: []string{"Show - 01.mkv", "Show - 02.mkv"},
			audio:  []string{"A - 01.mkv", "A - 01v2.mkv", "A - 02.mkv", "B - 02.mkv"},
			want: []string{
				"Show - 01.mkv a:A - 01v2.mkv",
				"- Show - 02.mkv: 2 files of audio for the same episode in a single source (A - 02.mkv, B - 02.mkv)",
				"- A - 01.mkv: source of audio without a matching video",
				"- A - 02.mkv: source of audio without a matching video",
				"- B - 02.mkv: source of audio without a matching video",
			},
		},
		{
			name:   "bare subtitles: one per language, before the tracks of a video",
			videos: []string{"Show - 01.mkv", "Show - 02.mkv"},
			subs:   []string{"01.por.ass", "01.eng.ass", "01.mkv", "02.mkv"},
			want: []string{
				"Show - 01.mkv s:01.por.ass s:01.eng.ass",
				"Show - 02.mkv s:02.mkv",
				"- 01.mkv: source of subtitle without a matching video",
			},
		},
		{
			name:   "one of each needs no numbers",
			videos: []string{"Kimi no Na wa (2016).mkv"},
			audio:  []string{"Your Name.mkv"},
			subs:   []string{"subtitle.srt"},
			want:   []string{"Kimi no Na wa (2016).mkv a:Your Name.mkv s:subtitle.srt"},
		},
		{
			name:   "one of each that disagree get a note",
			videos: []string{"Show - 05.mkv"},
			audio:  []string{"Show - 06.mkv"},
			want:   []string{"Show - 05.mkv a:Show - 06.mkv !the names say different episodes (video E05, audio E06)"},
		},
		{
			name:   "a film takes all its subtitle files",
			videos: []string{"Film.mkv"},
			subs:   []string{"Film.por.srt", "Film.eng.srt"},
			want:   []string{"Film.mkv s:Film.por.srt s:Film.eng.srt"},
		},
		{
			name:   "every source adds its own, and one that lacks an episode is noted",
			videos: []string{"Show - 01.mkv", "Show - 02.mkv", "Show NCOP1.mkv"},
			audio:  []string{"PT/01.mkv", "PT/02.mkv", "|", "EN/01.mkv", "EN/03.mkv", "EN/NCOP1.mkv"},
			subs:   []string{"A/01.mkv", "A/02.mkv", "|", "B/01.por.ass", "B/01.eng.ass", "B/02.por.ass", "|", "C/01.mkv"},
			want: []string{
				"Show - 01.mkv a:PT/01.mkv a:EN/01.mkv s:A/01.mkv s:B/01.por.ass s:B/01.eng.ass s:C/01.mkv",
				"Show - 02.mkv a:PT/02.mkv s:A/02.mkv s:B/02.por.ass !no audio for E02 in source 2",
				"- Show NCOP1.mkv: no subtitle for NCOP1",
				"- EN/03.mkv: source of audio without a matching video",
				"- EN/NCOP1.mkv: source of audio without a matching video",
			},
		},
		{
			name:   "a source for each season, the first one unnumbered",
			videos: []string{"S01E01.mkv", "S01E02.mkv", "S02E01.mkv", "S02E02.mkv"},
			audio:  []string{"X/Show - 01.mkv", "X/Show - 02.mkv", "|", "Y/Show S2 - 01.mkv", "Y/Show S2 - 02.mkv"},
			want: []string{
				"S01E01.mkv a:X/Show - 01.mkv",
				"S01E02.mkv a:X/Show - 02.mkv",
				"S02E01.mkv a:Y/Show S2 - 01.mkv",
				"S02E02.mkv a:Y/Show S2 - 02.mkv",
			},
		},
		{
			name:   "releases of the only season, one of which does not say which it is",
			videos: []string{"S02E01.mkv", "S02E02.mkv"},
			audio:  []string{"X/Show - 01.mkv", "X/Show - 02.mkv", "|", "Y/S02E01.mkv", "Y/S02E02.mkv"},
			want:   []string{"S02E01.mkv a:X/Show - 01.mkv a:Y/S02E01.mkv", "S02E02.mkv a:X/Show - 02.mkv a:Y/S02E02.mkv"},
		},
		{
			name:   "seasons of the sources are not mixed up in a video that states none",
			videos: []string{"Show - 01.mkv"},
			audio:  []string{"S01E01.mkv", "S01E02.mkv", "|", "S02E01.mkv", "S02E02.mkv"},
			want: []string{
				"- Show - 01.mkv: no audio for E01",
				"- S01E01.mkv: source of audio without a matching video",
				"- S01E02.mkv: source of audio without a matching video",
				"- S02E01.mkv: source of audio without a matching video",
				"- S02E02.mkv: source of audio without a matching video",
			},
		},
		{
			name:   "a folder for each season, which count on, for a video that states none",
			videos: []string{"[A] Fate - 00.mkv", "[A] Fate - 01.mkv", "[A] Fate - 13.mkv", "[A] Fate - 26.mkv", "[A] Fate - 27.mkv"},
			audio: []string{"[2014.1] Fate/X - 00.mkv", "|", "[2014.2] Fate/X - 01.mkv", "[2014.2] Fate/X - 02.mkv", "|", "[2015] Fate 2nd Season/X - 13.mkv",
				"[2015] Fate 2nd Season/X - 14.mkv", "|", "[2016] Fate 3rd Season/X - 26.mkv", "[2016] Fate 3rd Season/X - 28.mkv"},
			want: []string{
				"[A] Fate - 00.mkv a:[2014.1] Fate/X - 00.mkv",
				"[A] Fate - 01.mkv a:[2014.2] Fate/X - 01.mkv",
				"[A] Fate - 13.mkv a:[2015] Fate 2nd Season/X - 13.mkv",
				"[A] Fate - 26.mkv a:[2016] Fate 3rd Season/X - 26.mkv",
				"- [A] Fate - 27.mkv: no audio for E27",
				"- [2014.2] Fate/X - 02.mkv: source of audio without a matching video",
				"- [2015] Fate 2nd Season/X - 14.mkv: source of audio without a matching video",
				"- [2016] Fate 3rd Season/X - 28.mkv: source of audio without a matching video",
			},
		},
		{
			name:   "tracks that state no season, for videos of seasons that count on",
			videos: []string{"Fate S01E01.mkv", "Fate S01E02.mkv", "Fate S02E03.mkv"},
			audio:  []string{"X - 01.mkv", "X - 02.mkv", "X - 03.mkv"},
			want:   []string{"Fate S01E01.mkv a:X - 01.mkv", "Fate S01E02.mkv a:X - 02.mkv", "Fate S02E03.mkv a:X - 03.mkv"},
		},
		{
			name:   "a film with a file from each of several sources",
			videos: []string{"Your Name.mkv"},
			audio:  []string{"dub pt.mka", "|", "dub en.mka"},
			want:   []string{"Your Name.mkv a:dub pt.mka a:dub en.mka"},
		},
		{
			name:   "overlapping sources give a file once",
			videos: []string{"Show - 01.mkv", "Show - 02.mkv"},
			audio:  []string{"D/01.mkv", "D/02.mkv", "|", "D/01.mkv"},
			want:   []string{"Show - 01.mkv a:D/01.mkv", "Show - 02.mkv a:D/02.mkv"},
		},
	} {
		if got := pairing(tc.videos, tc.audio, tc.subs); !slices.Equal(got, tc.want) {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, strings.Join(got, "\n     "), strings.Join(tc.want, "\n     "))
		}
	}
}

// season names the episodes from..to of one season, ## being the number.
func season(name string, from, to int) []string {
	var out []string
	for i := from; i <= to; i++ {
		out = append(out, strings.Replace(name, "##", fmt.Sprintf("%02d", i), 1))
	}
	return out
}

// Releases of two seasons, numbered as real ones of Unlimited Blade Works are.
func TestPairSeasonsHoweverTheyAreNumbered(t *testing.T) {
	extras := []string{"NC/[B] UBW (Creditless ED_ep0).mkv", "NC/[B] UBW (Creditless OP).mkv", "NC/[B] UBW S2 (Creditless ED_ep15).mkv", "NC/[B] UBW S2 (Creditless OP).mkv"}
	straight := append(season("[Arid] UBW - ## - Title.mkv", 0, 25), extras...)
	asFirst := season("Season 1/UBW - S01E## - Title.mkv", 1, 25)
	each := append(season("UBW - S01E##.mkv", 1, 12), season("UBW - S02E##.mkv", 1, 13)...)
	folders := append(append(season("[2014.2] UBW/[EA] UBW - ##.mkv", 1, 12), "|"), season("[2015.1] UBW 2nd Season/[EA] UBW - ##.mkv", 13, 25)...)
	again := append(append(season("[2014.2] UBW/[EA] UBW - ##.mkv", 1, 12), "|"), season("[2015.1] UBW 2nd Season/[EA] UBW - ##.mkv", 1, 13)...)
	for _, c := range []struct {
		what           string
		videos, tracks []string
		pairs          int
	}{
		{"straight, folders", straight, folders, 25},
		{"as the first, folders", asFirst, folders, 25},
		{"each from 1, folders", each, folders, 25},
		{"straight, folders from 1", straight, again, 25},
		{"as the first, folders from 1", asFirst, again, 25},
		{"folders, straight", append(season("S1/UBW - ##.mkv", 1, 12), season("UBW 2nd Season/UBW - ##.mkv", 13, 25)...), straight, 25},
		{"each from 1, as the first", each, asFirst, 25},
		{"each from 1, straight", each, straight, 25},
		{"folders, each from 1", append(season("UBW/UBW - ##.mkv", 1, 12), season("UBW 2nd Season/UBW - ##.mkv", 13, 25)...), each, 25},
		{"only the second season, each its way", season("UBW - S02E##.mkv", 1, 13), season("UBW 2nd Season/UBW - ##.mkv", 13, 25), 13},
		{"some of the second season", append(season("UBW - S01E##.mkv", 1, 12), season("UBW - S02E##.mkv", 3, 5)...), folders, 15},
		{"straight, only the folder of the second season", straight, season("UBW 2nd Season/UBW - ##.mkv", 13, 25), 13},
		{"some of the second season alone, folders", season("UBW - S02E##.mkv", 3, 5), folders, 3},
		{"part of the second season, only its folder", append(season("UBW - S01E##.mkv", 1, 12), season("UBW - S02E##.mkv", 1, 5)...), season("UBW 2nd Season/UBW - ##.mkv", 13, 25), 5},
		{"another count of episodes, folders from 1", season("UBW - ##.mkv", 1, 13), again, 12},
		// Nothing tells how many came before, so nothing is guessed.
		{"some of the second season, without the last of the first", season("UBW - S02E##.mkv", 3, 5), append(append(season("UBW/UBW - ##.mkv", 1, 11), "|"), season("UBW 2nd Season/UBW - ##.mkv", 13, 25)...), 0},
		{"some of the second season alone", season("UBW - S02E##.mkv", 1, 4), season("UBW 2nd Season/UBW - ##.mkv", 13, 25), 0},
		{"only the first season, of both from 1", season("UBW - ##.mkv", 1, 12), again, 12},
	} {
		pairs, _ := pairFiles(testFiles(c.videos...), testRole("audio", c.tracks), role{name: "subtitle"})
		regular := 0
		at := func(f *file) int { // counted from the first season
			n := whole(f.key.ep)
			if f.key.season == 2 && n < 14 && !(n == 13 && strings.Contains(f.item.Path, "2nd Season") && !slices.Contains(c.tracks, "[2015.1] UBW 2nd Season/[EA] UBW - 01.mkv")) {
				n += 12
			}
			return n
		}
		for _, p := range pairs {
			if p.video.key.kind != "" {
				continue
			}
			regular++
			if len(p.audio) != 1 || at(p.video) != at(p.audio[0].file) || len(p.notes) != 0 {
				t.Errorf("%s: %s with %s, notes %q", c.what, p.video.item.Path, p.audio[0].item.Path, p.notes)
			}
		}
		if regular != c.pairs {
			t.Errorf("%s: %d episodes matched, want %d", c.what, regular, c.pairs)
		}
	}
}

// Specials without a number, or with one that means something else in the other
// release, are told by their title.
func TestPairSpecialsByTitle(t *testing.T) {
	arid := []string{"[Arid] Fate - UBW - 01 - A Winter Day [8E7D2A91].mkv", "[Arid] Fate - UBW - 02 - The Curtain Rises.mkv", "NC/[B] Fate - UBW (Creditless OP).mkv", "SP/[Arid] Fate - UBW - Sunny Day [5E4FEBF2].mkv"}
	s1 := []string{"S1/[EA] Fate - UBW - 01 [BD 1080p x265 FLAC].mkv", "S1/[EA] Fate - UBW - 02 [BD 1080p x265 FLAC].mkv", "|"}
	sunny := "UBW 2nd Season - Sunny Day/[EA] Fate - UBW - OVA Sunny Day [BD 1080p x265 FLAC].mkv"
	for _, c := range []struct {
		what            string
		video           string // instead of Arid's Sunny Day
		special, reason string
	}{
		{"the same title", "", sunny, ""},
		{"a number that the other has not", "Fate - UBW - S00E02 - Sunny Day.mkv", sunny, ""},
		{"the kind at the end, in brackets", "[K] Fate - UBW - Sunny Day (OVA) (BD 1080p).mkv", sunny, ""},
		{"another title", "", "OVA/[EA] Fate - UBW - OVA Rainy Day.mkv", "no episode number in the name"},
		{"only the name of the anime", "[K] Fate - UBW.mkv", "OVA/[EA] Fate - UBW - OVA.mkv", "no episode number in the name"},
		{"a creditless one of that name", "[K] Fate - UBW - NCED Sunny Day.mkv", sunny, "no audio for NCED"},
		{"an episode of that title", "", "S2/[EA] Fate - UBW - S02E05 - Sunny Day.mkv", "no episode number in the name"},
	} {
		videos := slices.Clone(arid)
		if c.video != "" {
			videos[3] = c.video
		}
		got := strings.Join(pairing(videos, append(slices.Clone(s1), c.special), nil), "\n")
		want := videos[3] + " a:" + c.special
		if c.reason != "" {
			want = "- " + videos[3] + ": " + c.reason
		}
		if !strings.Contains(got, want) {
			t.Errorf("%s: no %q in\n%s", c.what, want, got)
		}
	}
	if got := strings.Join(pairing(arid, []string{sunny}, nil), "\n"); !strings.Contains(got, arid[3]+" a:"+sunny) {
		t.Errorf("a source with only the special:\n%s", got)
	}
	both := append(slices.Clone(arid), "[Arid] Fate - UBW - S02E05 - Sunny Day.mkv")
	if got := strings.Join(pairing(both, append(slices.Clone(s1), sunny), nil), "\n"); !strings.Contains(got, "- "+both[4]+": no audio for S02E05") || !strings.Contains(got, arid[3]+" a:"+sunny) {
		t.Errorf("an episode and a special of one title:\n%s", got)
	}
	// Each side writes the name of the anime in its way.
	for _, names := range [][]string{
		{"FateUBW - S01E01 - A Winter Day.mkv", "FateUBW - S01E02 - The Curtain Rises.mkv", "FateUBW - S00E02 - Sunny Day.mkv"},
		{"Fate [UBW] - S01E01 - A Winter Day.mkv", "Fate [UBW] - S01E02 - The Curtain Rises.mkv", "Fate [UBW] - S00E02 - Sunny Day.mkv"},
	} {
		if got := strings.Join(pairing(names, append(slices.Clone(s1), sunny), nil), "\n"); !strings.Contains(got, names[2]+" a:"+sunny) {
			t.Errorf("another name for the anime:\n%s", got)
		}
	}
	// A film without a number in another source has nothing to do with it.
	film := append(slices.Clone(s1), sunny, "|", "Films/Fate - UBW - The Film.mkv")
	if got := strings.Join(pairing(arid, film, nil), "\n"); !strings.Contains(got, "a:"+sunny+"\n") || strings.Contains(got, "a:Films") {
		t.Errorf("a special and a film:\n%s", got)
	}
	twice := append(slices.Clone(s1), sunny, "UBW 2nd Season - Sunny Day/[EA] Fate - UBW - Special Sunny Day.mkv")
	if got := strings.Join(pairing(arid, twice, nil), "\n"); strings.Contains(got, "Sunny Day [5E4FEBF2].mkv a:") {
		t.Errorf("one of two that are called the same was picked:\n%s", got)
	}
}

func TestSources(t *testing.T) {
	got := Sources([]string{
		"nyaa:1", "local:/a/ep01.mkv", "nyaa:2|Dub/ep01.mkv", "local:/a/ep02.mkv", "nyaa:2|Dub/ep02.mkv", "nyaa:2|Eng/ep01.mkv",
		"local:/a/ep01.por.srt", "Animes/Letra F/Frieren", "nyaa:1", "local:/a/ep02.por.srt", "remote:gdrive:X/Show.tar.enc", "nyaa:3|Dub/ep01.mkv",
	})
	want := [][]string{
		{"nyaa:1"}, {"local:/a/ep01.mkv", "local:/a/ep02.mkv"}, {"nyaa:2|Dub/ep01.mkv", "nyaa:2|Dub/ep02.mkv"}, {"nyaa:2|Eng/ep01.mkv"},
		{"local:/a/ep01.por.srt", "local:/a/ep02.por.srt"}, {"Animes/Letra F/Frieren"}, {"remote:gdrive:X/Show.tar.enc"}, {"nyaa:3|Dub/ep01.mkv"},
	}
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("Sources =\n%q, want\n%q", got, want)
	}
}

func TestLanguages(t *testing.T) {
	for in, want := range map[string]string{"pt-BR": "por", "JA": "jpn", "fra": "fre", "und": "", "Japanese": "jpn", "xyz": "xyz"} {
		if got := normLang(in); got != want {
			t.Errorf("normLang(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string][2]string{
		"Show - 05.pt-BR":   {"Show - 05", "por"},
		"Show - 05 [eng]":   {"Show - 05", "eng"},
		"ep05_en":           {"ep05", "eng"},
		"Show no Hi":        {"Show no Hi", ""}, // a word of the title, not Hindi
		"Show - 05 (1080p)": {"Show - 05 (1080p)", ""},
		"pt":                {"pt", ""},
	} {
		if rest, lang := splitLangSuffix(in); rest != want[0] || lang != want[1] {
			t.Errorf("splitLangSuffix(%q) = %q, %q, want %q", in, rest, lang, want)
		}
	}
}

// One source for both roles does not have to have both for every episode.
func TestPairFilesOptional(t *testing.T) {
	audio, subs := testRole("audio", []string{"D - 01.mkv", "D - 02.mkv"}), testRole("subtitle", []string{"L - 01.srt", "L - 03.srt"})
	audio.optional, subs.optional = true, true
	pairs, left := pairFiles(testFiles("Show - 01.mkv", "Show - 02.mkv", "Show - 03.mkv", "Show - 04.mkv"), audio, subs)
	var got []string
	for _, p := range pairs {
		got = append(got, fmt.Sprintf("%s %d %d %s", p.video.key, len(p.audio), len(p.subs), strings.Join(p.notes, "; ")))
	}
	for _, u := range left {
		got = append(got, "- "+u.Name+": "+u.Reason)
	}
	want := []string{"E01 1 1 ", "E02 1 0 no subtitle for E02", "E03 0 1 no audio for E03", "- Show - 04.mkv: no audio for E04; no subtitle for E04"}
	for i, g := range got { // a source that has other episodes says which one it lacks
		got[i] = strings.NewReplacer("no audio for E03 in source 1; ", "", "no subtitle for E02 in source 1; ", "", "no audio for E04 in source 1; ", "", "no subtitle for E04 in source 1; ", "").Replace(g)
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestSharedSourceWithNothingToTake(t *testing.T) {
	dir := t.TempDir()
	write(t, dir+"/v/Show - 01.mkv", "x")
	write(t, dir+"/o/leia.txt", "x")
	dual, _ := config.Settings{}.FindMuxPreset("dual")
	audio, subs := PresetSources(dual, nil, []string{dir + "/o"})
	_, err := Prepare(context.Background(), Options{Video: []string{dir + "/v"}, Audio: audio, Subs: subs, Resolve: player.ResolveOptions{TempDir: t.TempDir()}})
	if err == nil || !strings.Contains(err.Error(), "no video or audio") {
		t.Errorf("err = %v", err)
	}
}

// The user's case, "Elfen Lied": its OVA is "S00E01" in one release and "10.5" in
// the other. Each side has only that, so they go together, until the audio says
// otherwise.
func TestPairTheOnlySpecialOfEachSide(t *testing.T) {
	const ova = "Elfen.Lied.S00E01.1080p.BluRay.Dual-Audio.Opus2.0.x265-BlackRose.mkv"
	black := season("Elfen.Lied.S01.1080p.BluRay.Dual-Audio.Opus2.0.x265-BlackRose/Elfen.Lied.S01E##.1080p.BluRay.Dual-Audio.Opus2.0.x265-BlackRose.mkv", 1, 13)
	matt := season("Elfen Lied + OVA [Mattmurdock] [BD 1080p]/Elfen Lied - ## [BD 1080p x265 AAC 5.1][Mattmurdock].mkv", 1, 13)
	const half = "Elfen Lied + OVA [Mattmurdock] [BD 1080p]/Elfen Lied - 10.5 [BD 1080p x265 AAC 5.1][Mattmurdock].mkv"
	with := func(files []string, more ...string) []string { return append(slices.Clone(files), more...) }

	pairs, left := pairFiles(testFiles(with(black, ova)...), role{name: "audio"}, testRole("subtitle", with(matt, half)))
	if len(pairs) != 14 || len(left) != 0 {
		t.Fatalf("%d episodes matched, left out %+v", len(pairs), left)
	}
	for i, p := range pairs {
		if guess := i == 13; len(p.subs) != 1 || (len(p.guessed) == 1) != guess || !guess && p.video.key.ep != p.subs[0].key.ep || len(p.notes) != 0 {
			t.Errorf("%s: %d subtitles, guessed %d, notes %q", p.video.name(), len(p.subs), len(p.guessed), p.notes)
		}
	}

	for _, c := range []struct {
		what           string
		videos, tracks []string
		video, goes    string // "" when it is left out
	}{
		{"the other way round", with(matt, half), with(black, ova), half, ova},
		{"only the OVA", []string{ova}, with(matt, half), ova, half},
		{"without a number", with(black, ova), with(matt, "OVA/Elfen Lied OVA.mkv"), ova, "OVA/Elfen Lied OVA.mkv"},
		{"openings aren't specials", with(black, ova, "Elfen.Lied.NCOP1.mkv"), with(matt, half, "NC/Elfen Lied - NCED.mkv", "Elfen Lied - Menu.mkv"), ova, half},
		{"a newer version", with(black, ova), with(matt, half, strings.Replace(half, "10.5", "10.5v2", 1)), ova, strings.Replace(half, "10.5", "10.5v2", 1)},
		{"both with a half episode", with(matt, half), with(matt[:3], half), half, half},

		{"none in the source", with(black, ova), matt, ova, ""},
		{"two in the source", with(black, ova), with(matt, half, "Elfen Lied - 12.5.mkv"), ova, ""},
		{"the same in two releases", with(black, ova), with(matt, half, strings.ReplaceAll(half, "Mattmurdock", "Other")), ova, ""},
		{"two videos", with(black, ova, strings.Replace(ova, "S00E01", "S00E02", 1)), with(matt, half), ova, ""},
		{"a film in the source", with(black, ova), with(matt, half, "Elfen Lied Movie.mkv"), ova, ""},
		{"a film among the videos", with(black, ova, "Elfen Lied - The Film.mkv"), with(matt, half), ova, ""},
		{"only a film", with(black, ova), with(matt, "Elfen Lied Movie.mkv"), ova, ""},
		{"several seasons", with(black, ova, "Elfen.Lied.S02E01.mkv"), with(matt, half), ova, ""},
		{"of another season", with(season("Elfen.Lied.S02E##.mkv", 1, 5), ova), with(season("Elfen Lied S01E##.mkv", 1, 5), "Elfen Lied S01E03.5.mkv"), ova, ""},
		{"an episode for a special", append(slices.Clone(black), "Elfen.Lied.S01E14.mkv"), with(matt, half), "Elfen.Lied.S01E14.mkv", ""},
	} {
		got := strings.Join(pairing(c.videos, nil, c.tracks), "\n") + "\n"
		if want := c.video + " s:" + c.goes + "\n"; c.goes != "" && !strings.Contains(got, want) || c.goes == "" && !strings.Contains(got, "- "+c.video+": ") {
			t.Errorf("%s: no %q in\n%s", c.what, want, got)
		}
	}
	// Loose subtitles come one per language.
	bare := with(season("S/ep##.por.ass", 1, 13), "S/ep10.5.por.ass", "S/ep10.5.eng.ass")
	if got := strings.Join(pairing(with(black, ova), nil, bare), "\n"); !strings.Contains(got, ova+" s:S/ep10.5.por.ass s:S/ep10.5.eng.ass") {
		t.Errorf("loose subtitles:\n%s", got)
	}
	// Two specials of one number are still two.
	bare = with(season("S/ep##.por.ass", 1, 13), "S/OVA 1.por.ass", "S/SP 1.por.ass")
	if got := strings.Join(pairing(with(matt, half), nil, bare), "\n"); !strings.Contains(got, "- "+half+": ") {
		t.Errorf("an OVA and a special:\n%s", got)
	}
	// What was matched by hand is no guess, and stays.
	p := planOf(with(black, ova), role{name: "audio"}, testRole("subtitle", with(matt, half)))
	p.Match(give(t, p, ova, "10.5 [BD 1080p x265 AAC 5.1][Mattmurdock].mkv"))
	if j := p.Jobs[13]; len(j.pair.guessed) != 0 || len(j.pair.subs) != 1 {
		t.Errorf("by hand: guessed %d, subtitles %d", len(j.pair.guessed), len(j.pair.subs))
	}
}
