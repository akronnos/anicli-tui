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
				"- Show - 02.mkv: 2 files of audio for the same episode in a single source (A - 02.mkv, B - 02.mkv); give each folder or file as a source",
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
