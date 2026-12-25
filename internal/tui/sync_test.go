package tui

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/appsync"
	"anicli-tui/internal/config"
	"anicli-tui/internal/watch"
)

// What was watched on another device arrives with the sync, and is gone on
// with from here.
func TestSyncWhatWasWatched(t *testing.T) {
	folder := t.TempDir()
	device := func() {
		t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
		t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	}
	now := time.Now()
	device() // the other one
	there := watch.Open()
	there.Put(watch.Episode{Anime: "Akira", Rel: "Akira - 01.mkv", Number: "1", Target: "/home/other/Akira/Akira - 01.mkv", Dir: "/home/other/Akira", Watched: true, At: now.Add(-time.Hour)})
	there.Put(watch.Episode{Anime: "Monster", Rel: "Monster - 03.mkv", Number: "3", Target: "Animes/Letra M/Monster/Monster - 03.mkv", Dir: "Animes/Letra M/Monster", Watched: true, At: now.Add(-3 * time.Hour)})
	if err := there.Flush(); err != nil {
		t.Fatal(err)
	}
	opts := appsync.DefaultOptions()
	opts.RemoteOverride, opts.Password = folder, "senha"
	if _, err := appsync.Run(context.Background(), opts); err != nil {
		t.Fatal(err)
	}

	device()
	m := muxTestModel(t, 42, 37)
	m.watch = watch.Open()
	m.settings.SyncRemote, m.settings.DefaultPassword = folder, "senha"
	if err := config.Save(m.settings); err != nil {
		t.Fatal(err)
	}
	m.watch.Put(watch.Episode{Anime: "Monster", Rel: "Monster - 01.mkv", Number: "1", Target: "Animes/Letra M/Monster/Monster - 01.mkv", Dir: "Animes/Letra M/Monster", Watched: true, At: now.Add(-5 * time.Hour)})

	m.tab = TabLists
	keys(m, "Y")
	wantOnScreen(t, m, "[✓] O que você assistiu (Espaço)")
	keys(m, "down", " ", "down", " ", "down", " ", "down", " ", "down", " ", "down", " ")
	wantOnScreen(t, m, "› [ ] Estatísticas (Espaço)", "[ ] Lançamentos esperados (Espaço)", "[ ] O que você assistiu (Espaço)", "[ ] Listas salvas (Espaço)")
	if cmd := keys(m, "enter"); cmd != nil {
		t.Error("synced nothing")
	}
	wantOnScreen(t, m, "Marque ao menos um dos itens", "› [ ] Listas salvas")
	keys(m, "down", "down", "down", " ", "down", "down", "down")
	wantOnScreen(t, m, "[✓] O que você assistiu (Espaço)", "› Conflitos: Mesclar listas + campos")
	keys(m, "right")
	wantOnScreen(t, m, "› Conflitos: Local vence")
	keys(m, "left", "down")
	wantOnScreen(t, m, "› Remoto sync")
	keys(m, "up")

	follow(m, keys(m, "enter"))
	if m.syncErr != "" || m.syncReport == nil || len(m.syncReport.Items) != 1 {
		t.Fatalf("error %q, report %+v", m.syncErr, m.syncReport)
	}
	wantOnScreen(t, m, "[⇄] watched · episódios: 2 de outros dispositivos, 1 deste")
	if m.statusMsg != "Sync ok (↑0 ↓0 ⇄1 -0 =0). Daqui em diante ele acontece sozinho" {
		t.Errorf("toast %q", m.statusMsg)
	}
	if len(m.watchUI.rows) != 2 {
		t.Errorf("the list has %+v", m.watchUI.rows)
	}
	m.syncModeIdx, m.syncFocus = 1, 9
	keys(m, " ")
	wantOnScreen(t, m, "› [✓] Forçar sobrescrita (--force)")

	// One is on Anitsu, the other only there.
	m.modal = ModalNone
	keys(m, "W")
	wantOnScreen(t, m, "› Akira Próximo: ep 2 · há 1 h · não está aqui", "Monster Próximo: ep 4 · há 3 h")
	if v := flat(m); strings.Count(v, "não está aqui") != 1 {
		t.Errorf("not here:\n%s", v)
	}
	for _, key := range []string{"enter", "b"} {
		m.statusMsg = ""
		if cmd := keys(m, key); m.modal != ModalWatch || !strings.HasPrefix(m.statusMsg, "Não está neste dispositivo nem no Anitsu") {
			t.Errorf("%s: %v, window %d, toast %q", key, cmd, m.modal, m.statusMsg)
		}
	}
	if m.watchUI.looking != "" || m.play.job != nil {
		t.Error("looks for it, or plays it")
	}
	keys(m, "u") // that needs no file
	if m.statusMsg != "Não visto: Akira ep 1" {
		t.Errorf("toast %q", m.statusMsg)
	}

	// Sent, and known there.
	opts.IncludeSettings, opts.IncludeLists, opts.IncludeSessions = false, false, false
	if err := m.watch.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, err := appsync.Run(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	st := watch.New(filepath.Join(t.TempDir(), "watch.json"), nil)
	raw, err := appsync.NewRcloneBackend(m.settings, "", nil, "").Download(context.Background(), filepath.Join(folder, "anicli-sync.tar.enc"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := appsync.DecodeBundle(raw, "senha")
	if err == nil {
		err = st.Import(b.Sums[appsync.KindWatched])
	}
	if n := len(st.Pending()); err != nil || n != 2 {
		t.Errorf("%d watched in the remote, %v", n, err)
	}
}
