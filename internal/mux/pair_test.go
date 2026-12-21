package mux

import (
	"path"
	"slices"
	"strings"
	"testing"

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

// pairing renders what pairFiles did, one line per pair or leftover.
func pairing(videos, audio, subs []string) []string {
	pairs, left := pairFiles(testFiles(videos...), role{"áudio", testFiles(audio...)}, role{"legenda", testFiles(subs...)})
	var out []string
	for _, p := range pairs {
		parts := []string{p.video.item.Title}
		if p.audio != nil {
			parts = append(parts, "a:"+p.audio.item.Title)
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
				"- Show - 02.mkv: 2 fontes de áudio para o mesmo episódio (A - 02.mkv, B - 02.mkv); indique uma só",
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
	} {
		if got := pairing(tc.videos, tc.audio, tc.subs); !slices.Equal(got, tc.want) {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, strings.Join(got, "\n     "), strings.Join(tc.want, "\n     "))
		}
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
