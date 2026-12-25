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
	has(out, "Sua lista no MyAnimeList\n\nFalta a sua lista do MyAnimeList", "`anicli mal login`", "\n\nMais: anicli stats lista, gostos, vistos, backup, transferencias ou tudo\n")
	if beside != "" {
		t.Errorf("warns %q", beside)
	}
	run(`não há a página "nada": use resumo, lista,`, "nada")
	run(`não há a página ""`, "")
	run("accepts at most 1 arg", "lista", "gostos")

	listErr = errors.New("MAL fora do ar")
	if _, beside = run(""); beside != "Aviso: sem a lista do MyAnimeList: MAL fora do ar\n" {
		t.Errorf("warns %q", beside)
	}
	asked = 0
	out, _ = run("", "vistos")
	has(out, "Nada foi assistido com o aniCLI ainda.")
	out, _ = run("", "transferências")
	has(out, "Nada foi transferido desde que")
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
	has(strings.Join(strings.Fields(out), " "), "1 28 11 h anime episódios de vídeo Nota média 10,0. Mais vistos: Fantasia. Assistido com o aniCLI 1 24 min 1 episódio assistindo dia Transferido desde", " 3,0 GiB 0 B 2 baixados enviados concluídas Mais: ")
	out, _ = run("", "transf")
	has(out, "Desde "+time.Now().Format("02/01/06")+"\n3,0 GiB")
	if strings.Contains(out, "Mais: ") || !strings.HasPrefix(out, "Desde ") {
		t.Errorf("one page is more than what was asked for:\n%s", out)
	}
	out, _ = run("", "tudo")
	has(out, "RESUMO\n\n", "\n\nLISTA DO MYANIMELIST\n\n", "\n\nGOSTOS\n\nGêneros que você mais vê\nFantasia  ━", "\n\nVISTOS COM O ANICLI\n\n", "\n\nBACKUP\n\nO backup ainda não foi lido.", "\n\nTRANSFERÊNCIAS\n\nDesde ")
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
	out, _ = run("", "--json", "vistos")
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.List.Episodes != 28 || got.List.Scores[9] != 1 || got.Watched.Days[0].Episodes != 1 || got.Transfers.Received.Bytes != 3<<30 || got.Transfers.Done != 2 || got.Backup != nil {
		t.Errorf("%+v (%v) of\n%s", got, err, out)
	}
}
