package tui

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/player"
	"anicli-tui/internal/watch"
)

// newWatch is a store that is done writing when its folder is deleted.
func newWatch(t *testing.T, anime func() []string) *watch.Store {
	t.Helper()
	s := watch.New(filepath.Join(t.TempDir(), "watch.json"), anime)
	t.Cleanup(func() { _ = s.Flush() })
	return s
}

func TestContinueWatchingWindow(t *testing.T) {
	m := muxTestModel(t, 42, 50)
	m.watch = newWatch(t, nil)
	now := time.Now()
	dir := "Animes/Letra S/Sousou no Frieren/S1"
	ep := func(n int) string { return fmt.Sprintf("%s/Frieren - %02d.mkv", dir, n) }
	played := func() {
		m.watch.Put(watch.Episode{Anime: "Sousou no Frieren", Rel: "S1/Frieren - 05.mkv", Season: 1, Number: "5", Target: ep(5), Dir: dir, Watched: true, At: now.Add(-2 * time.Hour)})
		m.watch.Put(watch.Episode{Anime: "Akira", Rel: "Akira - 01.mkv", Number: "1", Target: "Animes/Letra A/Akira/Akira - 01.mkv", Dir: "Animes/Letra A/Akira", Duration: 1440, Position: 730, At: now.Add(-3 * time.Hour)})
		m.watch.Put(watch.Episode{Anime: "Sousou no Frieren", Rel: "S1/Frieren - 04.mkv", Season: 1, Number: "4", Target: ep(4), Dir: dir, Watched: true, At: now.Add(-4 * time.Hour)})
	}
	played()

	eps := int64(28)
	m.catAll = []catalog.Entry{{Name: "Sousou no Frieren", Path: "Animes/Letra S", MALID: 52991, Title: "Sousou no Frieren", Episodes: &eps}}
	m.malConnected = true
	m.malRaw = []mal.UserAnimeItem{{
		Node:       mal.AnimeNode{ID: 52991, Title: "Sousou no Frieren", NumEpisodes: 28, MediaType: "tv"},
		ListStatus: mal.ListStatus{Status: mal.StatusWatching, NumEpisodesWatched: 4},
	}}
	m.rematchMAL()
	var mu sync.Mutex
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		sent = append(sent, r.Method+" "+r.URL.Path+" "+r.PostForm.Encode())
		mu.Unlock()
		_, _ = io.WriteString(w, `{"status":"watching","num_episodes_watched":5}`)
	}))
	defer srv.Close()
	m.malClient = mal.NewClientWithBases(srv.URL, srv.URL, "id", "", mal.Token{AccessToken: "x", ExpiresAt: now.Add(time.Hour).Unix()}, false)

	// MAL counts the first four, wherever they were watched.
	m.malRaw[0].ListStatus.NumEpisodesWatched = 5
	m.rematchMAL()
	keys(m, "W")
	if v := flat(m); strings.Contains(v, "não sei a que entrada") {
		t.Errorf("MAL has them all:\n%s", v)
	}
	m.modal = ModalNone
	m.malRaw[0].ListStatus.NumEpisodesWatched = 4
	m.watch = newWatch(t, nil) // what the other one was told stays told
	played()
	m.rematchMAL()

	keys(m, "W")
	view := screen(m)
	for _, want := range []string{"Continuar assistindo", "Sousou no Frieren", "Próximo: ep 6 · há 2 h", "4 → 5 de", "Parou no ep 1, aos 12 de", "há 2"} {
		if !strings.Contains(view, want) {
			t.Errorf("no %q in\n%s", want, view)
		}
	}

	deliver(t, m, keys(m, "m"))
	if len(sent) != 1 || sent[0] != "PUT /anime/52991/my_list_status num_watched_episodes=5&status=watching" {
		t.Errorf("sent to MAL: %q", sent)
	}
	if p := m.watch.Pending(); len(p) != 0 || strings.Contains(screen(m), "4 → 5") || !strings.Contains(m.statusMsg, "MAL atualizado") {
		t.Errorf("after MAL: pending %+v, toast %q\n%s", p, m.statusMsg, screen(m))
	}
	if m.malRaw[0].ListStatus.NumEpisodesWatched != 5 {
		t.Errorf("the list has %+v", m.malRaw[0].ListStatus)
	}

	// Enter plays on: from the episode after the one watched.
	var asked []string
	m.playResolve = func(_ context.Context, targets []string, _ player.ResolveOptions) (*player.Library, error) {
		asked = targets
		lib := &player.Library{}
		for n := 4; n <= 7; n++ {
			lib.Items = append(lib.Items, player.Item{Name: fmt.Sprintf("Frieren - %02d.mkv", n), Origin: ep(n), Size: 10,
				OpenAt: func(context.Context, int64) (io.ReadCloser, error) {
					return io.NopCloser(strings.NewReader("0123456789")), nil
				}})
		}
		return lib, nil
	}
	m.playLauncher = func(string) (player.Launcher, error) { return player.Launcher{Name: "none"}, nil }
	ready := readyFrom(t, keys(m, "enter"))
	m.Update(ready)
	if len(asked) != 1 || asked[0] != dir || m.play.cur != 2 {
		t.Errorf("played %q from item %d", asked, m.play.cur)
	}
	m.play.sess.Close()

	m.openWatch()
	keys(m, "down", "x")
	if got := m.watch.Continuing(); len(got) != 1 || got[0].Anime != "Sousou no Frieren" || len(m.watchUI.rows) != 1 {
		t.Errorf("after x: %+v", got)
	}
}

func TestToastWhenAnEpisodeEnds(t *testing.T) {
	m := muxTestModel(t, 42, 30)
	m.watch = newWatch(t, nil)
	m.handleWatchEvent(watch.Event{Finished: true, Episode: watch.Episode{Anime: "Akira", Number: "3"}})
	if m.statusMsg != "Assistido: Akira ep 3" {
		t.Errorf("toast %q", m.statusMsg)
	}
}
