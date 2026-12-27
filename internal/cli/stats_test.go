package cli

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/tally"
	"anicli-tui/internal/watch"
)

func TestStatsCommand(t *testing.T) {
	for _, env := range []string{"ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR", "ANICLI_CACHE_DIR"} {
		t.Setenv(env, t.TempDir())
	}
	if err := catalog.SaveCache([]catalog.Entry{{ID: 1, Name: "Frieren", Path: "Animes/Letra F", Title: "Frieren"}}); err != nil {
		t.Fatal(err)
	}
	asked := 0
	list, listErr := []mal.MatchedAnime(nil), error(mal.ErrNoSession)
	old := statsList
	statsList = func(context.Context) ([]mal.MatchedAnime, error) { asked++; return list, listErr }
	t.Cleanup(func() { statsList = old })
	run := func(wantErr string, args ...string) (out, beside string) {
		t.Helper()
		var o, e strings.Builder
		cmd := NewRootCmd(nil)
		cmd.SetArgs(append([]string{"stats"}, args...))
		cmd.SetOut(&o)
		cmd.SetErr(&e)
		if err := cmd.ExecuteContext(t.Context()); (err != nil) != (wantErr != "") || err != nil && !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("%q: %v, want %q", args, err, wantErr)
		}
		return o.String(), e.String()
	}
	has := func(out string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("no %q in\n%s", w, out)
			}
		}
	}

	// With nothing, it says what it takes.
	out, beside := run("")
	has(out, "Your list on MyAnimeList\n\nYour MyAnimeList list is missing", "`anicli mal login`", "\n\nMore: anicli stats list, tastes, watched, backup, transfers or all\n")
	if beside != "" {
		t.Errorf("warns %q", beside)
	}
	run(`there is no page "nothing": use summary, list,`, "nothing")
	run(`there is no page ""`, "")
	run("accepts at most 1 arg", "list", "tastes")

	listErr = errors.New("MAL is down")
	if _, beside = run(""); beside != "Warning: without the MyAnimeList list: MAL is down\n" {
		t.Errorf("warns %q", beside)
	}
	asked = 0
	out, _ = run("", "watched")
	has(out, "Nothing was watched with aniCLI yet.")
	out, _ = run("", "transfers")
	has(out, "Nothing was transferred since")
	if asked != 0 {
		t.Error("asks for a list that it has no use for")
	}

	listErr = nil
	list = []mal.MatchedAnime{{Item: mal.UserAnimeItem{
		Node:       mal.AnimeNode{ID: 1, Title: "Frieren", NumEpisodes: 28, Mean: 9.1, MediaType: "tv", EpisodeSeconds: 1440, Genres: []mal.Tag{{Name: "Fantasy"}}, StartSeason: mal.StartSeason{Year: 2023}},
		ListStatus: mal.ListStatus{Status: mal.StatusCompleted, Score: 10, NumEpisodesWatched: 28},
	}}}
	store := watch.Open()
	store.Put(watch.Episode{Anime: "Frieren", Rel: "Frieren - 01.mkv", Number: "1", Watched: true, WatchedAt: time.Now(), At: time.Now(), Seen: 1440, Duration: 1440})
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := tally.Open().Add(tally.Day{Done: 2, Received: tally.Flow{Bytes: 3 << 30}}); err != nil {
		t.Fatal(err)
	}
	out, _ = run("")
	has(strings.Join(strings.Fields(out), " "), "1 28 11 h anime episodes of video Mean score 10.0. Most watched: Fantasy. Watched with aniCLI 1 24 min 1 episode watching day Transferred since", " 3.0 GiB 0 B 2 downloaded sent finished")
	out, _ = run("", "transf")
	has(out, "Since "+time.Now().Format("2006-01-02")+"\n3.0 GiB")
	if strings.Contains(out, "Most: ") || !strings.HasPrefix(out, "Since ") {
		t.Errorf("one page is more than what was asked for:\n%s", out)
	}
	out, _ = run("", "all")
	has(out, "SUMMARY\n\n", "\n\nMYANIMELIST LIST\n\n", "\n\nTASTES\n\nThe genres you watch most\nFantasy  ━", "\n\nWATCHED WITH ANICLI\n\n", "\n\nBACKUP\n\nThe backup wasn't read yet.", "\n\nTRANSFERS\n\nSince ")
	if strings.Contains(out, "\x1b") {
		t.Error("colours where there is no terminal")
	}

	var got struct {
		List struct {
			Episodes int
			Scores   []int
		}
		Watched struct {
			Days []struct{ Episodes int }
		}
		Backup    any
		Transfers struct {
			Received struct{ Bytes int64 }
			Done     int
		}
	}
	out, _ = run("", "--json", "watched")
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.List.Episodes != 28 || got.List.Scores[9] != 1 || got.Watched.Days[0].Episodes != 1 || got.Transfers.Received.Bytes != 3<<30 || got.Transfers.Done != 2 || got.Backup != nil {
		t.Errorf("%+v (%v) of\n%s", got, err, out)
	}
}
