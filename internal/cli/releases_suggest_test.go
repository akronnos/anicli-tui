package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/releases"
	"anicli-tui/internal/releases/releasestest"
)

func TestReleasesSuggest(t *testing.T) {
	r := newRelCLI(t)
	entry := catalog.Entry{ID: 9, MALID: 31240, Name: "Re-Zero kara Hajimeru Isekai Seikatsu", Path: "Animes/Letra R", Title: "Re:ZERO", AltTitles: []string{"Re:Zero kara Hajimeru Isekai Seikatsu"}}
	if err := catalog.SaveCache([]catalog.Entry{entry}); err != nil {
		t.Fatal(err)
	}
	ended := time.Now().AddDate(0, -3, 0)
	item := func(id int64, title string, eps, year, score int) mal.MatchedAnime {
		return mal.MatchedAnime{AnitsuEntry: &entry, MatchKind: mal.MatchTitle, Item: mal.UserAnimeItem{
			Node:       mal.AnimeNode{ID: id, Title: title, NumEpisodes: eps, MediaType: "tv", StartSeason: mal.StartSeason{Year: year}, Airing: mal.AiringFinished, EndDate: ended.Format(time.DateOnly)},
			ListStatus: mal.ListStatus{Status: mal.StatusCompleted, Score: score}}}
	}
	const third, fourth = "Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season", "Re:Zero kara Hajimeru Isekai Seikatsu 4th Season"
	list, listErr := []mal.MatchedAnime{item(54857, third, 16, 2024, 9), item(61316, fourth, 19, 2026, 0)}, error(nil)
	old := statsList
	statsList = func(context.Context) ([]mal.MatchedAnime, error) { return list, listErr }
	t.Cleanup(func() { statsList = old })

	r.run("o backup ainda não foi lido neste aparelho", "", "suggest")
	files := []backup.File{}
	for i := 1; i <= 16; i++ {
		files = append(files, backup.File{Path: fmt.Sprintf("Re-Zero kara Hajimeru Isekai Seikatsu/[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season/[X] Re Zero S3 - %02d [WEB 1080p].mkv", i), Size: 1 << 30})
	}
	raw, _ := json.Marshal(map[string]any{"gdrive:RZ3.tar.enc": map[string]any{"sign": "x", "name": "RZ3.tar.enc", "size": 16 << 30, "files": files}})
	if err := os.WriteFile(filepath.Join(os.Getenv("ANICLI_CACHE_DIR"), "backup.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	month := ended.Format("01/2006")
	const how = "\nPara esperar: anicli releases suggest add 1 (ou 1 3-5, ou all)\nPara não sugerir mais: anicli releases suggest rm 1\n"
	r.says("No backup, sem BD:\n 1. "+third+"\n    só em WEB, 16 ep. · nota 9\n\nFora do backup:\n 2. "+fourth+"\n    acabou em "+month+"\n"+how, "suggest")
	out, _ := r.run("", "", "suggest", "--json")
	var told []map[string]any
	if err := json.Unmarshal([]byte(out), &told); err != nil || len(told) != 2 || told[0]["backup"] != "web" || told[0]["episodes"] != 16.0 || told[1]["mal"] != 61316.0 || told[1]["ended"] != ended.Format(time.DateOnly) {
		t.Errorf("%s, err %v", out, err)
	}
	for _, bad := range []string{"3", "0", "2-1", "1-3", "x", "mal:7"} {
		r.run("", "", "suggest")
		r.run("sugestões", "", "suggest", "add", bad)
	}

	// The list of the user is needed, but for what is in the backup.
	listErr = errors.New("MAL fora do ar")
	r.run("a sua lista do MyAnimeList não veio: MAL fora do ar", "", "suggest")
	was := list
	list, listErr = nil, mal.ErrNoSession
	out, beside := r.run("", "", "suggest")
	if !strings.Contains(out, "só em WEB, 16 ep.") || strings.Contains(out, "Fora do backup") || !strings.Contains(beside, "anicli mal login") {
		t.Errorf("%s\n%s", out, beside)
	}
	list, listErr = was, nil

	r.says(fourth+": não será mais sugerido\n", "suggest", "rm", "mal:61316")
	r.says("No backup, sem BD:\n 1. "+third+"\n    só em WEB, 16 ep. · nota 9\n"+how, "suggest")
	r.says("Nada ainda. Exemplo: anicli releases add mushoku tensei 3\n")
	r.sites.Post(releasestest.Torrent{Title: "[DB] Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season [Dual Audio 10bit BD1080p][HEVC-x265]", Files: 16, Size: 20 << 30, Seeders: 5, At: time.Now().Add(-50 * time.Hour)})
	out, _ = r.run("", "", "suggest", "add", "1")
	if !strings.HasPrefix(out, "Esperando: "+third+"\nSaiu: "+third+"\n  [DB] Re:Zero") || strings.Count(out, third) != 3 {
		t.Errorf("says\n%s", out)
	}
	if len(r.rang) != 0 { // it was out already
		t.Errorf("rang %q", r.rang)
	}
	r.says("Nada a sugerir: tudo o que acabou nos últimos 2 anos está no backup, em BD, ou você já decidiu.\n", "suggest")
	r.run("nada a sugerir", "", "suggest", "add", "all")
	out, _ = r.run("", "", "suggest", "--json")
	if out != "[]\n" {
		t.Errorf("%q", out)
	}
}

// Of several, each is told about.
func TestReleasesSuggestAddsAll(t *testing.T) {
	r := newRelCLI(t)
	old := statsList
	statsList = func(context.Context) ([]mal.MatchedAnime, error) {
		var out []mal.MatchedAnime
		for id, title := range map[int64]string{54857: "Re:Zero 3", 61316: "Re:Zero 4"} {
			out = append(out, mal.MatchedAnime{Item: mal.UserAnimeItem{Node: mal.AnimeNode{ID: id, Title: title, MediaType: "tv", NumEpisodes: 12, Airing: mal.AiringFinished, EndDate: time.Now().AddDate(0, -2, 0).Format(time.DateOnly)}}})
		}
		return out, nil
	}
	t.Cleanup(func() { statsList = old })
	raw := []byte(`{"gdrive:a.tar.enc":{"sign":"x","name":"a.tar.enc","size":1,"files":[]}}`)
	if err := os.WriteFile(filepath.Join(os.Getenv("ANICLI_CACHE_DIR"), "backup.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out, _ := r.run("", "", "suggest")
	if !strings.HasPrefix(out, "Fora do backup:\n 1. ") || strings.Count(out, "backup:") != 1 {
		t.Errorf("says\n%s", out)
	}
	r.sites.Post(releasestest.Torrent{Title: "[DB] Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season [Dual Audio 10bit BD1080p][HEVC-x265]", Files: 16, Size: 20 << 30, Seeders: 5, At: time.Now().Add(-50 * time.Hour)})
	out, _ = r.run("", "", "suggest", "add", "all")
	for _, want := range []string{"Esperando: Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season\n", "Esperando: Re:Zero kara Hajimeru Isekai Seikatsu 4th Season\n", "Saiu: Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season\n", "4th Season: Nada ainda\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "3rd Season: ") {
		t.Errorf("tells twice of what came out:\n%s", out)
	}
	if list, err := releases.Open().List(); err != nil || len(list) != 2 {
		t.Errorf("%+v, err %v", list, err)
	}
}

func TestPickAmong(t *testing.T) {
	found := []releases.Suggestion{{MAL: 11}, {MAL: 12}, {MAL: 13}, {MAL: 14}}
	for args, want := range map[string][]int64{
		"1":                    {11},
		"3 1":                  {11, 13},
		"2-4":                  {12, 13, 14},
		"1,3-4":                {11, 13, 14},
		"all":                  {11, 12, 13, 14},
		"mal:13 1 1":           {11, 13},
		"5":                    nil,
		"0":                    nil,
		"1-9":                  nil,
		"3-2":                  nil,
		"mal:99":               nil,
		"dois":                 nil,
		" ":                    nil,
		"99999999999999999999": nil,
	} {
		some, err := pickAmong(found, []string{args})
		var got []int64
		for _, s := range some {
			got = append(got, s.MAL)
		}
		if !slices.Equal(got, want) || (err != nil) != (want == nil) {
			t.Errorf("%q: %v, err %v", args, got, err)
		}
	}
}
