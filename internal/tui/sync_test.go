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
	opts.RemoteOverride, opts.Password = folder, "password"
	if _, err := appsync.Run(context.Background(), opts); err != nil {
		t.Fatal(err)
	}

	device()
	m := muxTestModel(t, 42, 37)
	m.watch = watch.Open()
	m.settings.SyncRemote, m.settings.DefaultPassword = folder, "password"
	if err := config.Save(m.settings); err != nil {
		t.Fatal(err)
	}
	m.watch.Put(watch.Episode{Anime: "Monster", Rel: "Monster - 01.mkv", Number: "1", Target: "Animes/Letra M/Monster/Monster - 01.mkv", Dir: "Animes/Letra M/Monster", Watched: true, At: now.Add(-5 * time.Hour)})

	m.tab = TabLists
	keys(m, "Y")
	wantOnScreen(t, m, "[✓] What you watched (Space)")
	keys(m, "down", " ", "down", " ", "down", " ", "down", " ", "down", " ", "down", " ")
	wantOnScreen(t, m, "› [ ] Statistics (Space)", "[ ] Awaited releases (Space)", "[ ] What you watched (Space)", "[ ] Saved lists (Space)")
	if cmd := keys(m, "enter"); cmd != nil {
		t.Error("synced nothing")
	}
	wantOnScreen(t, m, "Mark at least one of the items", "› [ ] Saved lists")
	keys(m, "down", "down", "down", " ", "down", "down", "down")
	wantOnScreen(t, m, "[✓] What you watched (Space)", "› Conflicts: Merge lists + fields")
	keys(m, "right")
	wantOnScreen(t, m, "› Conflicts: Local wins")
	keys(m, "left", "down")
	wantOnScreen(t, m, "› Sync remote")
	keys(m, "up")

	follow(m, keys(m, "enter"))
	if m.syncErr != "" || m.syncReport == nil || len(m.syncReport.Items) != 1 {
		t.Fatalf("error %q, report %+v", m.syncErr, m.syncReport)
	}
	wantOnScreen(t, m, "[⇄] watched · episodes: 2 from other devices, 1 from this one")
	if m.statusMsg != "Sync ok (↑0 ↓0 ⇄1 -0 =0). From now on it happens by itself" {
		t.Errorf("toast %q", m.statusMsg)
	}
	if len(m.watchUI.rows) != 2 {
		t.Errorf("the list has %+v", m.watchUI.rows)
	}
	m.syncModeIdx, m.syncFocus = 1, 9
	keys(m, " ")
	wantOnScreen(t, m, "› [✓] Force overwriting (--force)")

	// One is on Anitsu, the other only there.
	m.modal = ModalNone
	keys(m, "W")
	wantOnScreen(t, m, "› Akira Next: ep 2 · 1 h ago · not here", "Monster Next: ep 4 · 3 h ago")
	if v := flat(m); strings.Count(v, "not here") != 1 {
		t.Errorf("not here:\n%s", v)
	}
	for _, key := range []string{"enter", "b"} {
		m.statusMsg = ""
		if cmd := keys(m, key); m.modal != ModalWatch || !strings.HasPrefix(m.statusMsg, "It is neither on this device nor on Anitsu") {
			t.Errorf("%s: %v, window %d, toast %q", key, cmd, m.modal, m.statusMsg)
		}
	}
	if m.watchUI.looking != "" || m.play.job != nil {
		t.Error("looks for it, or plays it")
	}
	keys(m, "u") // that needs no file
	if m.statusMsg != "Not watched: Akira ep 1" {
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
	st := newWatch(t, nil)
	raw, err := appsync.NewRcloneBackend(m.settings, "", nil, "").Download(context.Background(), filepath.Join(folder, "anicli-sync.tar.enc"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := appsync.DecodeBundle(raw, "password")
	if err == nil {
		err = st.Import(b.Sums[appsync.KindWatched])
	}
	if n := len(st.Pending()); err != nil || n != 2 {
		t.Errorf("%d watched in the remote, %v", n, err)
	}
}
