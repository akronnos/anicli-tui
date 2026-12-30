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

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/releases"
	"anicli-tui/internal/releases/releasestest"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seadex/seadextest"
	"anicli-tui/internal/seasons/seasonstest"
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

	r.run("the backup wasn't read on this device yet", "", "suggest")
	files := []backup.File{}
	for i := 1; i <= 16; i++ {
		files = append(files, backup.File{Path: fmt.Sprintf("Re-Zero kara Hajimeru Isekai Seikatsu/[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season/[X] Re Zero S3 - %02d [WEB 1080p].mkv", i), Size: 1 << 30})
	}
	raw, _ := json.Marshal(map[string]any{"gdrive:RZ3.tar.enc": map[string]any{"sign": "x", "name": "RZ3.tar.enc", "size": 16 << 30, "files": files}})
	if err := os.WriteFile(filepath.Join(os.Getenv("ANICLI_CACHE_DIR"), "backup.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	month := ended.Format("01/2006")
	const how = "\nTo wait: anicli releases suggest add 1 (or 1 3-5, or all)\nNot to suggest any more: anicli releases suggest rm 1\n"
	r.says("In the backup, without BD:\n 1. "+third+"\n    only in WEB, 16 ep. · score 9\n\nNot in the backup:\n 2. "+fourth+"\n    ended in "+month+"\n"+how, "suggest")
	out, _ := r.run("", "", "suggest", "--json")
	var told []map[string]any
	if err := json.Unmarshal([]byte(out), &told); err != nil || len(told) != 2 || told[0]["backup"] != "web" || told[0]["episodes"] != 16.0 || told[1]["mal"] != 61316.0 || told[1]["ended"] != ended.Format(time.DateOnly) {
		t.Errorf("%s, err %v", out, err)
	}
	for _, bad := range []string{"3", "0", "2-1", "1-3", "x", "mal:7"} {
		r.run("", "", "suggest")
		r.run("suggestions", "", "suggest", "add", bad)
	}

	// The list of the user is needed, but for what is in the backup.
	listErr = errors.New("MAL is down")
	r.run("your MyAnimeList list didn't come: MAL is down", "", "suggest")
	was := list
	list, listErr = nil, mal.ErrNoSession
	out, beside := r.run("", "", "suggest")
	if !strings.Contains(out, "only in WEB, 16 ep.") || strings.Contains(out, "Not in the backup") || !strings.Contains(beside, "anicli mal login") {
		t.Errorf("%s\n%s", out, beside)
	}
	list, listErr = was, nil

	r.says(fourth+": won't be suggested any more\n", "suggest", "rm", "mal:61316")
	r.says("In the backup, without BD:\n 1. "+third+"\n    only in WEB, 16 ep. · score 9\n"+how, "suggest")
	r.says("Nothing yet. Example: anicli releases add mushoku tensei 3\n")
	r.sites.Post(releasestest.Torrent{Title: "[DB] Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season [Dual Audio 10bit BD1080p][HEVC-x265]", Files: 16, Size: 20 << 30, Seeders: 5, At: time.Now().Add(-50 * time.Hour)})
	out, _ = r.run("", "", "suggest", "add", "1")
	if !strings.HasPrefix(out, "Waiting for: "+third+"\nOut: "+third+"\n  [DB] Re:Zero") || strings.Count(out, third) != 3 {
		t.Errorf("says\n%s", out)
	}
	if len(r.rang) != 0 { // it was out already
		t.Errorf("rang %q", r.rang)
	}
	r.says("Nothing to suggest: all that ended in the last 2 years is in the backup, in BD, or you have decided already.\n", "suggest")
	r.run("nothing to suggest", "", "suggest", "add", "all")
	out, _ = r.run("", "", "suggest", "--json")
	if out != "[]\n" {
		t.Errorf("%q", out)
	}
}

// What SeaDex gets for the backup is told with what is waited for, once.
func TestReleasesCheckTellsOfBetterOnes(t *testing.T) {
	r := newRelCLI(t)
	const third = "Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season"
	entry := catalog.Entry{ID: 9, MALID: 31240, Name: "Re-Zero kara Hajimeru Isekai Seikatsu", Path: "Animes/Letra R", Title: "Re:ZERO", AltTitles: []string{"Re:Zero kara Hajimeru Isekai Seikatsu"}}
	if err := catalog.SaveCache([]catalog.Entry{entry}); err != nil {
		t.Fatal(err)
	}
	status, listErr := mal.StatusCompleted, error(nil)
	old := statsList
	statsList = func(context.Context) ([]mal.MatchedAnime, error) {
		return []mal.MatchedAnime{{AnitsuEntry: &entry, MatchKind: mal.MatchTitle, Item: mal.UserAnimeItem{
			Node:       mal.AnimeNode{ID: 54857, Title: third, NumEpisodes: 16, MediaType: "tv", StartSeason: mal.StartSeason{Year: 2024}, Airing: mal.AiringFinished},
			ListStatus: mal.ListStatus{Status: status, Score: 9}}}}, listErr
	}
	t.Cleanup(func() { statsList = old; archive.EnableRemoteListDaemon(false) })
	has := func(groups ...string) *seadextest.Server {
		e := seadex.Entry{AniList: seasonstest.AniList(54857)}
		for i, g := range groups {
			rel := seadex.Release{Group: g, Best: i == 0, Tracker: "Nyaa", URL: fmt.Sprint("https://nyaa.si/view/", i+1), Hash: strings.Repeat("ab", 20)}
			for _, f := range numbered("Re.Zero.S03E%02d.1080p.BluRay.x265.mkv", 16) {
				rel.Files = append(rel.Files, seadex.File{Name: f, Size: 1 << 30})
			}
			e.Releases = append(e.Releases, rel)
		}
		return seadextest.Serve(t, e)
	}
	later := func() { // SeaDex is asked again
		file := filepath.Join(os.Getenv("ANICLI_CACHE_DIR"), "seadex.json")
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		year := fmt.Sprintf(`"at":"%d-`, time.Now().UTC().Year())
		if !strings.Contains(string(raw), year) {
			year = fmt.Sprintf(`"at":"%d-`, time.Now().Year())
		}
		if err := os.WriteFile(file, []byte(strings.ReplaceAll(string(raw), year, `"at":"2020-`)), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	srv := has("koala")
	if r.says("", "check"); len(srv.Asked()) != 0 {
		t.Error("asked for a backup that isn't there")
	}
	files := []backup.File{}
	for i := 1; i <= 16; i++ {
		files = append(files, backup.File{Path: fmt.Sprintf("Re-Zero kara Hajimeru Isekai Seikatsu/[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season/[X] Re Zero S3 - %02d [BD 720p x265].mkv", i), Size: 400 << 20})
	}
	raw, _ := json.Marshal(map[string]any{"gdrive:RZ3.tar.enc": map[string]any{"sign": "x", "name": "RZ3.tar.enc", "size": 6 << 30, "files": files}})
	if err := os.WriteFile(filepath.Join(os.Getenv("ANICLI_CACHE_DIR"), "backup.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if r.says("", "check"); len(srv.Asked()) != 1 {
		t.Error("the first look")
	}

	has("koala", "newer")
	later()
	// Without the list, what was dropped isn't known. Nothing is missed.
	listErr = errors.New("MAL is down")
	r.run("your MyAnimeList list didn't come: MAL is down", "", "check")
	listErr, status = nil, mal.StatusDropped
	r.says("", "check")
	status = mal.StatusCompleted
	r.says("[]\n", "check", "--json") // which is about what is waited for
	if len(r.rang) != 0 {
		t.Errorf("rang %q", r.rang)
	}
	r.says("Better release: "+third+"\n  720p → 1080p · 400.0 MiB → 1.0 GiB per ep.\n  newer (Alt) · 1080p HEVC · 16.0 GiB\n  anicli download \"nyaa:https://nyaa.si/view/2\"\n", "check")
	r.says("", "check")
	if len(r.rang) != 1 || r.rang[0] != "Better release: "+third {
		t.Errorf("rang %q", r.rang)
	}
	srv = has("koala", "newer")
	later()
	srv.Fail(true)
	r.run("couldn't look for better releases: SeaDex: HTTP 502", "", "check")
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
	if !strings.HasPrefix(out, "Not in the backup:\n 1. ") || strings.Count(out, "backup:") != 1 {
		t.Errorf("says\n%s", out)
	}
	r.sites.Post(releasestest.Torrent{Title: "[DB] Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season [Dual Audio 10bit BD1080p][HEVC-x265]", Files: 16, Size: 20 << 30, Seeders: 5, At: time.Now().Add(-50 * time.Hour)})
	out, _ = r.run("", "", "suggest", "add", "all")
	for _, want := range []string{"Waiting for: Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season\n", "Waiting for: Re:Zero kara Hajimeru Isekai Seikatsu 4th Season\n", "Out: Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season\n", "4th Season: Nothing yet\n"} {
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
		"two":                  nil,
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
