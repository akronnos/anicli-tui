package cli

import (
	"bytes"
	"strings"
	"testing"

	"anicli-tui/internal/compare"
	"anicli-tui/internal/inspect"
)

func comparedSource(target, label string, picture, total int, audio, subs string) compare.Source {
	s := compare.Source{Target: target, Label: label, Badge: "[Local]", Episodes: 12, Videos: 12, Size: 12 << 30, Sample: "01.mkv"}
	s.Info.Video = []inspect.VideoStream{{Codec: "hevc", Height: 1080}}
	for _, l := range strings.Fields(audio) {
		s.Info.Audio = append(s.Info.Audio, inspect.AudioStream{Codec: "aac", Language: l, Channels: 2})
	}
	for _, l := range strings.Fields(subs) {
		s.Info.Subtitles = append(s.Info.Subtitles, inspect.SubtitleStream{Language: l})
	}
	s.Info.DurationSec = 24 * 60
	s.Info.Score.Total, s.Info.Score.Grade, s.Info.Score.Breakdown.Resolution = total, "A", picture
	return s
}

func TestPrintComparison(t *testing.T) {
	sources := []compare.Source{
		comparedSource("local:/a/It's BD", "BD", 25, 80, "jpn", "eng"),
		{Target: "nyaa:1", Label: "Morto", Badge: "[Nyaa]", Err: "demorou demais (torrent sem peers?)"},
		comparedSource("local:/a/Dub", "Dub", 20, 70, "jpn por", "por"),
	}
	var wide, narrow bytes.Buffer
	printComparison(&wide, sources, 160)
	printComparison(&narrow, sources, 80)
	rows := strings.Split(strings.TrimSpace(wide.String()), "\n")
	if len(rows) != 4 || !strings.Contains(rows[1], "★") || strings.Contains(rows[3], "★") || !strings.Contains(rows[2], "demorou demais") {
		t.Errorf("table:\n%s", wide.String())
	}
	for _, want := range []string{"1. [Local] BD", "12 episódio(s) de 24 min · 1.0 GiB/ep · 12.0 GiB", "áudio:    jpn AAC 2.0 · por AAC 2.0", "80/100 (A) ★", "não lida: demorou demais"} {
		if !strings.Contains(narrow.String(), want) {
			t.Errorf("no %q in\n%s", want, narrow.String())
		}
	}

	cut := append([]compare.Source(nil), sources...)
	cut[2].Info.DurationSec = 50 * 60
	for _, width := range []int{80, 160} {
		var out bytes.Buffer
		printComparison(&out, cut, width)
		printSuggestion(&out, cut, compare.Suggest(cut))
		if !strings.Contains(out.String(), "Outra edição: episódios de 50 min, os da 1 têm 24") || !strings.Contains(out.String(), "cada fonte é de uma edição diferente") || strings.Contains(out.String(), "Sugestão") {
			t.Errorf("%d columns:\n%s", width, out.String())
		}
	}

	var sug bytes.Buffer
	printSuggestion(&sug, sources, compare.Suggest(sources))
	want := `anicli mux download --video 'local:/a/It'\''s BD' --audio local:/a/Dub --audio-lang por --keep-audio --subs local:/a/Dub --subs-lang por`
	if !strings.Contains(sug.String(), want) || !strings.Contains(sug.String(), "vídeo da 1, áudio em português da 3, legendas em português da 3") {
		t.Errorf("suggestion:\n%s", sug.String())
	}
	sug.Reset()
	printSuggestion(&sug, sources[2:], compare.Suggest(sources[2:]))
	if sug.Len() != 0 {
		t.Errorf("one source and a suggestion: %s", sug.String())
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"nyaa:123":                         "nyaa:123",
		"Animes/Letra S/Sousou no Frieren": "'Animes/Letra S/Sousou no Frieren'",
		"magnet:?xt=urn:btih:ab&dn=x":      "'magnet:?xt=urn:btih:ab&dn=x'",
		"":                                 "''",
		"$(rm)`x`":                         "'$(rm)`x`'",
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}
