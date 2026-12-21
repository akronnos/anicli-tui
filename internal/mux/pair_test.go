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
		r.sources = append(r.sources, source{"fonte " + string(rune('1'+len(r.sources))), testFiles(files[:n]...)})
		files = files[min(n+1, len(files)):]
	}
	return r
}

// pairing renders what pairFiles did, one line per pair or leftover.
func pairing(videos, audio, subs []string) []string {
	pairs, left := pairFiles(testFiles(videos...), testRole("áudio", audio), testRole("legenda", subs))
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
				"- Show S01E03.mkv: sem legenda para S01E03",
				"- Show NCOP1.mkv: sem áudio para NCOP1; sem legenda para NCOP1",
				"- [A] Show - 03.mkv: fonte de áudio sem vídeo correspondente",
				"- S/ep04.mkv: fonte de legenda sem vídeo correspondente",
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
				"- S01E01.mkv: sem áudio para S01E01",
				"- S02E01.mkv: sem áudio para S02E01",
				"- Show - 01.mkv: fonte de áudio sem vídeo correspondente",
				"- Show - 02.mkv: fonte de áudio sem vídeo correspondente",
			},
		},
		{
			name:   "v2 replaces v1, other duplicates are ambiguous",
			videos: []string{"Show - 01.mkv", "Show - 02.mkv"},
			audio:  []string{"A - 01.mkv", "A - 01v2.mkv", "A - 02.mkv", "B - 02.mkv"},
			want: []string{
				"Show - 01.mkv a:A - 01v2.mkv",
				"- Show - 02.mkv: 2 arquivos de áudio para o mesmo episódio em uma só fonte (A - 02.mkv, B - 02.mkv); indique cada pasta ou arquivo como uma fonte",
				"- A - 01.mkv: fonte de áudio sem vídeo correspondente",
				"- A - 02.mkv: fonte de áudio sem vídeo correspondente",
				"- B - 02.mkv: fonte de áudio sem vídeo correspondente",
			},
		},
		{
			name:   "bare subtitles: one per language, before the tracks of a video",
			videos: []string{"Show - 01.mkv", "Show - 02.mkv"},
			subs:   []string{"01.por.ass", "01.eng.ass", "01.mkv", "02.mkv"},
			want: []string{
				"Show - 01.mkv s:01.por.ass s:01.eng.ass",
				"Show - 02.mkv s:02.mkv",
				"- 01.mkv: fonte de legenda sem vídeo correspondente",
			},
		},
		{
			name:   "one of each needs no numbers",
			videos: []string{"Kimi no Na wa (2016).mkv"},
			audio:  []string{"Your Name.mkv"},
			subs:   []string{"legenda.srt"},
			want:   []string{"Kimi no Na wa (2016).mkv a:Your Name.mkv s:legenda.srt"},
		},
		{
			name:   "one of each that disagree get a note",
			videos: []string{"Show - 05.mkv"},
			audio:  []string{"Show - 06.mkv"},
			want:   []string{"Show - 05.mkv a:Show - 06.mkv !os nomes indicam episódios diferentes (vídeo E05, áudio E06)"},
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
				"Show - 02.mkv a:PT/02.mkv s:A/02.mkv s:B/02.por.ass !sem áudio para E02 em fonte 2",
				"- Show NCOP1.mkv: sem legenda para NCOP1",
				"- EN/03.mkv: fonte de áudio sem vídeo correspondente",
				"- EN/NCOP1.mkv: fonte de áudio sem vídeo correspondente",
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
				"- Show - 01.mkv: sem áudio para E01",
				"- S01E01.mkv: fonte de áudio sem vídeo correspondente",
				"- S01E02.mkv: fonte de áudio sem vídeo correspondente",
				"- S02E01.mkv: fonte de áudio sem vídeo correspondente",
				"- S02E02.mkv: fonte de áudio sem vídeo correspondente",
			},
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
	audio, subs := testRole("áudio", []string{"D - 01.mkv", "D - 02.mkv"}), testRole("legenda", []string{"L - 01.srt", "L - 03.srt"})
	audio.optional, subs.optional = true, true
	pairs, left := pairFiles(testFiles("Show - 01.mkv", "Show - 02.mkv", "Show - 03.mkv", "Show - 04.mkv"), audio, subs)
	var got []string
	for _, p := range pairs {
		got = append(got, fmt.Sprintf("%s %d %d %s", p.video.key, len(p.audio), len(p.subs), strings.Join(p.notes, "; ")))
	}
	for _, u := range left {
		got = append(got, "- "+u.Name+": "+u.Reason)
	}
	want := []string{"E01 1 1 ", "E02 1 0 sem legenda para E02", "E03 0 1 sem áudio para E03", "- Show - 04.mkv: sem áudio para E04; sem legenda para E04"}
	for i, g := range got { // a source that has other episodes says which one it lacks
		got[i] = strings.NewReplacer("sem áudio para E03 em fonte 1; ", "", "sem legenda para E02 em fonte 1; ", "", "sem áudio para E04 em fonte 1; ", "", "sem legenda para E04 em fonte 1; ", "").Replace(g)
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
	if err == nil || !strings.Contains(err.Error(), "nenhum vídeo ou áudio") {
		t.Errorf("err = %v", err)
	}
}
