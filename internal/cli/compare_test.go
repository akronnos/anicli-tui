package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"anicli-tui/internal/compare"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/player"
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
		{Target: "nyaa:1", Label: "Dead", Badge: "[Nyaa]", Err: "it took too long (a torrent without peers?)"},
		comparedSource("local:/a/Dub", "Dub", 20, 70, "jpn por", "por"),
	}
	var wide, narrow bytes.Buffer
	printComparison(&wide, sources, 160)
	printComparison(&narrow, sources, 80)
	rows := strings.Split(strings.TrimSpace(wide.String()), "\n")
	if len(rows) != 4 || !strings.Contains(rows[1], "★") || strings.Contains(rows[3], "★") || !strings.Contains(rows[2], "it took too long") {
		t.Errorf("table:\n%s", wide.String())
	}
	for _, want := range []string{"1. [Local] BD", "12 episode(s) of 24 min · 1.0 GiB/ep · 12.0 GiB", "audio:     jpn AAC 2.0 · por AAC 2.0", "80/100 (A) ★", "not read: it took too long"} {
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
		if !strings.Contains(out.String(), "Another edition: episodes of 50 min, those of 1 have 24") || !strings.Contains(out.String(), "each source is of a different edition") || strings.Contains(out.String(), "Suggested") {
			t.Errorf("%d columns:\n%s", width, out.String())
		}
	}

	var sug bytes.Buffer
	printSuggestion(&sug, sources, compare.Suggest(sources))
	want := `anicli mux download --video 'local:/a/It'\''s BD' --audio local:/a/Dub --audio-lang por --keep-audio --subs local:/a/Dub --subs-lang por`
	if !strings.Contains(sug.String(), want) || !strings.Contains(sug.String(), "video of 1, Portuguese audio of 3, Portuguese subtitles of 3") {
		t.Errorf("suggestion:\n%s", sug.String())
	}
	sug.Reset()
	printSuggestion(&sug, sources[2:], compare.Suggest(sources[2:]))
	if sug.Len() != 0 {
		t.Errorf("one source and a suggestion: %s", sug.String())
	}
}

// The releases of one folder are told apart, and a merge gets all of the folders
// that each has.
func TestPrintComparisonOfReleases(t *testing.T) {
	a := comparedSource("Show", "[A] [BD]", 25, 80, "jpn", "")
	a.Targets, a.Seasons = []string{"Show/S1/[A]", "Show/S2/[A]"}, []string{"Season 1", "Season 2"}
	b := comparedSource("Show", "[B] [WEB]", 20, 70, "jpn por", "por")
	b.Targets, b.Seasons = []string{"Show/S1/[B]"}, []string{"Season 1"}
	sources := []compare.Source{a, b}
	var wide, narrow, sug bytes.Buffer
	printComparison(&wide, sources, 160)
	printComparison(&narrow, sources, 80)
	printSuggestion(&sug, sources, compare.Suggest(sources))
	for out, want := range map[*bytes.Buffer]string{
		&wide: "1: seasons: Season 1, Season 2\n2: seasons: Season 1\n", &narrow: "   seasons:   Season 1, Season 2\n",
		&sug: "anicli mux download --video 'Show/S1/[A]' --video 'Show/S2/[A]' --audio 'Show/S1/[B]' --audio-lang por --keep-audio --subs 'Show/S1/[B]' --subs-lang por",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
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

// The special in a folder of its own goes along with the episodes.
func TestSuggestionOfSourcesThatCompleteEachOther(t *testing.T) {
	of := func(target string, picture int, subs string, names ...string) compare.Source {
		s := compare.Source{Target: target, Label: target}
		s.Info.Video = []inspect.VideoStream{{Codec: "hevc", Height: 1080}}
		s.Info.Subtitles = []inspect.SubtitleStream{{Language: subs}}
		s.Info.Score.Breakdown.Resolution = picture
		for _, n := range names {
			s.Files = append(s.Files, player.Item{Name: n, Path: n, Rel: n})
		}
		return s
	}
	sources := []compare.Source{of("Animes/91 Days/91 Days", 10, "por", "91 Days - 11.mkv", "91 Days - 12.mkv"), of("Animes/91 Days/Especial", 10, "por", "91 Days - 13.mkv"),
		of("nyaa:12", 20, "eng", "[U] 91 Days - 11.mkv", "[U] 91 Days - 12.mkv", "[U] 91 Days - 13.mkv")}
	var out bytes.Buffer
	printSuggestion(&out, sources, compare.Suggest(sources))
	for _, want := range []string{"video of 3, Portuguese subtitles of 1 + 2\n", "--video nyaa:12 --subs 'Animes/91 Days/91 Days' --subs 'Animes/91 Days/Especial' --subs-lang por"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
}

// The video comes from two torrents, that of the episodes and that of the OVA.
func TestSuggestionOfVideosThatCompleteEachOther(t *testing.T) {
	of := func(target string, picture int, subs string, names ...string) compare.Source {
		s := comparedSource(target, target, picture, picture, "jpn", subs)
		s.Episodes, s.Videos = len(names), len(names)
		for _, n := range names {
			s.Files = append(s.Files, player.Item{Name: n, Path: n, Rel: n})
		}
		return s
	}
	sources := []compare.Source{of("local:/a", 10, "por", "Elfen Lied - 01.mkv", "Elfen Lied - 02.mkv", "Elfen Lied - 10.5.mkv"),
		of("nyaa:14", 20, "eng", "Elfen.Lied.S00E01.mkv"), of("nyaa:13", 20, "eng", "Elfen.Lied.S01E01.mkv", "Elfen.Lied.S01E02.mkv")}
	pick := compare.Suggest(sources)
	var out bytes.Buffer
	printSuggestion(&out, sources, pick)
	for _, want := range []string{"video of 3 + 2, Portuguese subtitles of 1\n", "anicli mux download --video nyaa:13 --video nyaa:14 --subs local:/a --subs-lang por"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
	if js, err := json.Marshal(pick); err != nil || string(js) != `{"video":2,"audio":-1,"subs":0,"more_video":[1]}` {
		t.Errorf("as JSON: %s, %v", js, err)
	}
}
