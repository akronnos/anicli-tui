package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/player"
	"anicli-tui/internal/watch"
)

func TestMarkEpisodesByHand(t *testing.T) {
	m := muxTestModel(t, 42, 37)
	m.watch = watch.New(filepath.Join(t.TempDir(), "watch.json"), func() []string { return []string{"Frieren"} })
	t.Cleanup(func() { _ = m.watch.Flush() })
	m.tab, m.curPath = TabBrowser, "Animes/Letra F/Frieren/S1"
	var all []player.Item
	for _, n := range []string{"01", "02", "03", "04", "NCED"} {
		name := fmt.Sprintf("Frieren - %s.mkv", n)
		m.visFiles = append(m.visFiles, anitsu.FileInfo{Name: name, Size: 10})
		all = append(all, player.CloudFile(m.curPath+"/"+name, 10))
	}
	m.visFiles = append(m.visFiles, anitsu.FileInfo{Name: "Extras", IsDirectory: true})
	want := func(watched, toast string) {
		t.Helper()
		var got []string
		for i, it := range all {
			if m.watch.Watched(it) {
				got = append(got, fmt.Sprint(i+1))
			}
		}
		if s := strings.Join(got, " "); s != watched || m.statusMsg != toast {
			t.Errorf("watched %q, toast %q; want %q, %q", s, m.statusMsg, watched, toast)
		}
	}
	keys(m, " ", " ", "b") // the marked ones, whose marks go away
	want("1 2", "Vistos: 2 episódios de Frieren")
	if len(m.selected) != 0 || strings.Count(screen(m), "✓ Frieren") != 2 || strings.Contains(screen(m), "✓ VISTO") {
		t.Errorf("selected %v\n%s", m.selected, screen(m))
	}
	keys(m, "b") // the one in focus, and back
	want("1 2 3", "Visto: Frieren ep 3")
	wantOnScreen(t, m, "✓ VISTO · 10 B")
	keys(m, "b")
	want("1 2", "Não visto: Frieren ep 3")
	keys(m, "k", " ", " ", "b") // of those marked, only what wasn't
	want("1 2 3", "Visto: Frieren ep 3")
	keys(m, "k", "b")
	want("1 2", "Não visto: Frieren ep 3")
	keys(m, "G", "b") // a folder
	want("1 2", "Abra e marque os episódios: b marca o que está em foco, ou os marcados com Espaço")
	keys(m, " ", "g", "b") // only it is marked
	want("1 2", "Não há vídeo entre os marcados daqui")
	m.selected = map[string]bool{}

	// In "Continuar assistindo" the next one is looked up in the folder.
	m.playResolve = func(_ context.Context, targets []string, opts player.ResolveOptions) (*player.Library, error) {
		if len(targets) != 1 || targets[0] != m.curPath || !opts.ListOnly {
			t.Errorf("looked in %q, list only %v", targets, opts.ListOnly)
		}
		return &player.Library{Items: all}, nil
	}
	keys(m, "W")
	follow(m, keys(m, "b"))
	want("1 2 3", "Visto: Frieren ep 3")
	follow(m, keys(m, "b"))
	want("1 2 3 4", "Visto: Frieren ep 4")
	follow(m, keys(m, "b")) // the ending isn't an episode
	want("1 2 3 4", "Frieren: ep 4 é o último da pasta")
	keys(m, "u")
	want("1 2 3", "Não visto: Frieren ep 4")
	wantOnScreen(t, m, "› Frieren Próximo: ep 4 · agora")
}

// torrentOf writes a .torrent of files called title.
func torrentOf(t *testing.T, title string, files ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), title)
	for _, f := range files {
		p := filepath.Join(dir, f)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(f), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	info := metainfo.Info{PieceLength: 16 << 10}
	if err := info.BuildFromFilePath(dir); err != nil {
		t.Fatal(err)
	}
	var mi metainfo.MetaInfo
	var err error
	if mi.InfoBytes, err = bencode.Marshal(info); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	out := filepath.Join(t.TempDir(), "a.torrent")
	if err := errors.Join(mi.Write(&buf), os.WriteFile(out, buf.Bytes(), 0o644)); err != nil {
		t.Fatal(err)
	}
	return out
}

// b and the ✓ are for the very file that the player opens, whatever list it
// is on.
func TestMarkedInAnyList(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	m := muxTestModel(t, 42, 37)
	m.watch = watch.New(filepath.Join(t.TempDir(), "watch.json"), nil)
	t.Cleanup(func() { _ = m.watch.Flush() })
	marks := func(m *Model) int { return strings.Count(strings.ReplaceAll(screen(m), "b:"+glyphOK, ""), glyphOK+" ") }
	// The file that target plays is watched, or it isn't.
	want := func(target string, watched bool) {
		t.Helper()
		opts := player.ResolveOptions{Password: roomPass, ListOnly: true}
		lib, err := player.Resolve(t.Context(), []string{target}, opts)
		if err != nil {
			t.Fatal(err)
		}
		defer lib.Close()
		if it := lib.Items[0]; m.watch.Watched(it) != watched {
			t.Errorf("%s (%s): watched should be %v; toast %q", it.Name, it.Origin, watched, m.statusMsg)
		}
		if shown := marks(m); (shown > 0) != watched {
			t.Errorf("%s: %d marks are shown\n%s", target, shown, screen(m))
		}
	}
	toggle := func(name, target string) {
		t.Helper()
		want(target, false)
		keys(m, "b")
		if m.statusMsg != "Visto: "+name {
			t.Errorf("toast %q, want %q", m.statusMsg, name)
		}
		want(target, true)
		keys(m, "b")
		want(target, false)
	}

	// This device.
	dir := filepath.Join(t.TempDir(), "Akira")
	if err := errors.Join(os.Mkdir(dir, 0o755), os.WriteFile(filepath.Join(dir, "Akira - 01.mkv"), []byte("x"), 0o644), os.WriteFile(filepath.Join(dir, "Akira.tar.enc"), []byte("x"), 0o644)); err != nil {
		t.Fatal(err)
	}
	m.tab = TabLocal
	follow(m, m.openLocalLocation(dir, true))
	if len(m.localVis) != 2 {
		t.Fatalf("the folder has %+v", m.localVis)
	}
	toggle("Akira ep 1", "local:"+filepath.Join(dir, "Akira - 01.mkv"))

	// The same in the player's window.
	m.playLauncher = func(string) (player.Launcher, error) { return player.Launcher{Name: "none"}, nil }
	ready, ok := next[msgPlayReady](runCmd(keys(m, "P")), 10*time.Second)
	if !ok || ready.err != nil {
		t.Fatalf("not played: %v", ready.err)
	}
	m.Update(ready)
	if m.modal != ModalPlay {
		t.Fatalf("no window:\n%s", screen(m))
	}
	toggle("Akira ep 1", "local:"+filepath.Join(dir, "Akira - 01.mkv"))
	keys(m, "b")
	wantOnScreen(t, m, glyphOK+" 1 Akira - 01.mkv")
	keys(m, "b")
	wantOnScreen(t, m, glyphUnchecked+" 1 Akira - 01.mkv")
	keys(m, "x")
	m.modal = ModalNone
	keys(m, " ", "b") // by its mark
	want("local:"+filepath.Join(dir, "Akira - 01.mkv"), true)
	keys(m, "up")
	wantOnScreen(t, m, "✓ VISTO · 1 B")
	if len(m.selected) != 0 {
		t.Errorf("still marked: %v", m.selected)
	}
	keys(m, "down", "b")
	if !strings.HasPrefix(m.statusMsg, "Abra e marque os episódios") {
		t.Errorf("on a container: %q", m.statusMsg)
	}

	// A container, by its rows and by its marks.
	box, idx := boxOf(t, 3)
	m.tab, m.peekCache = TabRemote, map[string]*archive.ArchiveIndex{box: idx}
	m.openRemotePeekModal(archive.RemoteEntry{Name: "Show.tar.enc", RemotePath: box, IsArchive: true, Size: idx.CipherSize})
	if m.peekIndex == nil {
		t.Fatal("the container isn't open")
	}
	keys(m, "b")
	if !strings.HasPrefix(m.statusMsg, "Abra e marque os episódios") {
		t.Errorf("on its folder: %q", m.statusMsg)
	}
	keys(m, "enter")
	toggle("Show ep 1", "remote:"+box+"|Show/ep1.mkv")
	keys(m, " ", "down", " ", "b")
	if m.statusMsg != "Vistos: 2 episódios de Show" || len(m.peekSelected) != 0 {
		t.Errorf("toast %q, still marked: %v", m.statusMsg, m.peekSelected)
	}
	want("remote:"+box+"|Show/ep2.mkv", true)
	if n := marks(m); n != 2 {
		t.Errorf("%d are marked as watched\n%s", n, screen(m))
	}

	// A torrent.
	src := torrentOf(t, "[Grp] Bocchi the Rock! (01-12) [1080p]", "Bocchi - 01.mkv", "Bocchi - 02.mkv", "Fonts/a.ttf")
	follow(m, m.startNyaaPeek(src, "", 0))
	if m.peekIndex == nil {
		t.Fatalf("the torrent isn't open: %s", m.peekErr)
	}
	keys(m, "enter", "down") // its folder; Fonts comes first
	toggle("Bocchi the Rock! ep 1", "nyaa:"+src+"|Bocchi - 01.mkv")
	keys(m, "esc")
	m.modal = ModalNone

	// A video of the backup outside of containers, and what the cloud finds.
	m.remoteDir, m.remoteLoaded = "g:Animes/Letra M/Mushishi", true
	m.remoteEntries = []archive.RemoteEntry{{Name: "Mushishi - 01.mkv", RemotePath: "g:Animes/Letra M/Mushishi/Mushishi - 01.mkv", Size: 10}, {Name: "Extras", RemotePath: "g:Animes/Letra M/Mushishi/Extras", IsDir: true}}
	m.remoteVis, m.remoteCur = m.remoteEntries, 0
	keys(m, "b")
	if it := player.RemoteFile(m.remoteEntries[0].RemotePath, 10); !m.watch.Watched(it) || m.statusMsg != "Visto: Mushishi ep 1" || !strings.Contains(screen(m), glyphOK+" Mushishi") {
		t.Errorf("toast %q\n%s", m.statusMsg, screen(m))
	}
	folder := func(where string) {
		t.Helper()
		if keys(m, "b"); !strings.HasPrefix(m.statusMsg, "Abra e marque os episódios") {
			t.Errorf("on a folder of %s: %q", where, m.statusMsg)
		}
	}
	keys(m, "down")
	folder("the backup")
	m.tab, m.searchSource, m.gSearchFocused, m.gSearchQuery = TabSearch, searchAnitsu, false, "mushishi"
	m.gSearchHits = []catalog.UnifiedHit{{Path: "Animes/Letra M/Mushishi/Mushishi - 01.mkv"}, {Path: "Animes/Letra M/Mushishi/Mushishi - 02.mkv"}, {Path: "Animes/Letra M/Mushishi"}, {Path: "Animes/Letra M/Monster/Monster - 01.mkv"}}
	m.gSearchCur = 1
	if marks(m) != 1 { // the same file as in the backup
		t.Errorf("found:\n%s", screen(m))
	}
	keys(m, "b")
	if m.statusMsg != "Visto: Mushishi ep 2" || marks(m) != 2 {
		t.Errorf("toast %q\n%s", m.statusMsg, screen(m))
	}
	keys(m, "down")
	folder("what was found")
	keys(m, "b")
	for _, i := range []int{0, 1, 3} {
		m.selected[m.gSearchHits[i].Path] = true
	}
	keys(m, "b") // the one that wasn't
	if m.statusMsg != "Visto: Monster ep 1" {
		t.Errorf("toast %q", m.statusMsg)
	}
	for _, i := range []int{0, 1, 3} {
		m.selected[m.gSearchHits[i].Path] = true
	}
	keys(m, "b")
	if m.statusMsg != "Não vistos: 3 episódios de 2 animes" || marks(m) != 0 {
		t.Errorf("toast %q\n%s", m.statusMsg, screen(m))
	}
}

// What b and u do in "Continuar assistindo" while the next episode is looked
// up, and what they say.
func TestMarkNextOnesByHand(t *testing.T) {
	m := muxTestModel(t, 42, 37)
	m.watch = watch.New(filepath.Join(t.TempDir(), "watch.json"), nil)
	t.Cleanup(func() { _ = m.watch.Flush() })
	const dir = "Animes/Letra S/Sousou no Frieren"
	file := func(n int) player.Item {
		return player.CloudFile(fmt.Sprintf("%s/Frieren - %02d.mkv", dir, n), 10)
	}
	now := time.Now()
	put := func(e watch.Episode, at time.Duration) {
		e.At = now.Add(-at)
		m.watch.Put(e)
	}
	last := m.watch.Of(file(5))[0]
	last.Watched, last.MAL, last.Duration, last.Position, last.Seen = true, watch.MALDone, 1440, 1440, 1400
	put(last, 2*time.Hour)
	akira := watch.Episode{Anime: "Akira", Rel: "Akira.mkv", Kind: "movie", Target: "Animes/Letra A/Akira/Akira.mkv", Dir: "Animes/Letra A/Akira", Duration: 7200, Position: 3000, Seen: 3000}
	put(akira, time.Hour)
	eps := int64(28)
	m.catAll = []catalog.Entry{{Name: "Sousou no Frieren", Path: "Animes/Letra S", MALID: 52991, Title: "Sousou no Frieren", Episodes: &eps}}
	m.malConnected = true
	m.malRaw = []mal.UserAnimeItem{{
		Node:       mal.AnimeNode{ID: 52991, Title: "Sousou no Frieren", NumEpisodes: 28, MediaType: "tv"},
		ListStatus: mal.ListStatus{Status: mal.StatusWatching, NumEpisodesWatched: 5},
	}}
	m.rematchMAL()
	var fails error
	m.playResolve = func(context.Context, []string, player.ResolveOptions) (*player.Library, error) {
		if fails != nil {
			return nil, fails
		}
		return &player.Library{Items: []player.Item{file(4), file(5), file(6), file(7)}}, nil
	}
	want := func(toast string, onScreen ...string) {
		t.Helper()
		if m.statusMsg != toast {
			t.Errorf("toast %q, want %q", m.statusMsg, toast)
		}
		wantOnScreen(t, m, onScreen...)
	}

	keys(m, "W", "u") // the one in the middle
	want("Akira Filme está pela metade: b marca como visto", "› Akira Parou no Filme, aos 50 de 120 min · há 1 h Sousou no Frieren")

	// What u or x says while the next one is looked up counts, not what is
	// found after.
	keys(m, "down")
	found := keys(m, "b")
	wantOnScreen(t, m, "› Sousou no Frieren Procurando o próximo…")
	if keys(m, "b") != nil {
		t.Error("looks for it twice")
	}
	want("Ainda procurando o próximo de Sousou no Frieren")
	keys(m, "u")
	want("O próximo de Sousou no Frieren fica como está", "› Sousou no Frieren Próximo: ep 6 · há 2 h")
	follow(m, found)
	if m.watch.Watched(file(6)) || !m.watch.Watched(file(5)) {
		t.Error("u didn't stop b")
	}
	// The row stays where it was, and MAL can be told.
	follow(m, keys(m, "b"))
	want("Visto: Sousou no Frieren ep 6 · m atualiza o MAL", "Akira Parou no Filme, aos 50 de 120 min · há 1 h › Sousou no Frieren Próximo: ep 7 · agora MAL: Sousou no Frieren: 5 → 6 de 28 m atualiza o MAL")
	keys(m, "up")
	if v := flat(m); strings.Contains(v, "n deixa como está") || !strings.Contains(v, "5 → 6") {
		t.Errorf("on the row above\n%s", screen(m))
	}
	keys(m, "down", "u")
	want("Não visto: Sousou no Frieren ep 6", "› Sousou no Frieren Próximo: ep 6 · ")
	if v := flat(m); strings.Contains(v, "5 → 6") {
		t.Errorf("still to tell MAL\n%s", screen(m))
	}
	keys(m, "u") // MAL was told of this one
	want("Não visto: Sousou no Frieren ep 5 · o MAL fica como está", "› Sousou no Frieren Próximo: ep 5 · ")
	keys(m, "u")
	want("Não há episódio visto antes deste em Sousou no Frieren")
	follow(m, keys(m, "b")) // nothing to look up, and MAL already has it
	want("Visto: Sousou no Frieren ep 5", "› Sousou no Frieren Próximo: ep 6 · agora ╰")

	fails = errors.New("sem rede")
	follow(m, keys(m, "b"))
	want("Não achei o próximo de Sousou no Frieren: sem rede", "› Sousou no Frieren Próximo: ep 6 · ")
	fails = nil
	there := m.playResolve
	m.playResolve = func(context.Context, []string, player.ResolveOptions) (*player.Library, error) {
		return &player.Library{Items: []player.Item{file(7), file(8)}}, nil
	}
	follow(m, keys(m, "b"))
	want("Não achei o próximo de Sousou no Frieren: ep 5 não está mais na pasta dele")
	m.playResolve = there

	// Another one begins to be played meanwhile: it comes on top, and the
	// cursor stays with its anime.
	put(watch.Episode{Anime: "Mushishi", Rel: "Mushishi - 01.mkv", Number: "1", Duration: 1440, Position: 60}, 0)
	m.Update(msgWatchEvent{})
	wantOnScreen(t, m, "Mushishi Parou no ep 1, aos 1 de 24 min · agora Akira", "› Sousou no Frieren")
	keys(m, "up", "up", "x", "down")
	wantOnScreen(t, m, "u volta um. Akira", "› Sousou no Frieren")
	found = keys(m, "b")
	keys(m, "x")
	follow(m, found)
	want("Sousou no Frieren saiu da lista; volta se você assistir de novo", "› Akira")
	if v := screen(m); strings.Contains(v, "Frieren ·") || m.watch.Watched(file(6)) {
		t.Errorf("it is back\n%s", v)
	}
	keys(m, "b") // the movie, to its end
	want("Visto: Akira Filme")

	// From the lists, it says where MAL can be told.
	m.modal, m.tab, m.curPath = ModalNone, TabBrowser, dir
	m.visFiles = []anitsu.FileInfo{{Name: "Frieren - 08.mkv", Size: 10}}
	keys(m, "b")
	want("Visto: Sousou no Frieren ep 8 · W atualiza o MAL")
	keys(m, "b")

	// Seen again, what comes next is the first one that wasn't watched.
	m.watch.Mark(m.watch.Of(file(6))...)
	put(last, -time.Minute)
	keys(m, "W")
	follow(m, keys(m, "b"))
	want("Visto: Sousou no Frieren ep 7 · m atualiza o MAL")
	m.watch.Unmark(m.watch.Of(file(6), file(7))...)

	// Opened again, the newest is first.
	put(last, -time.Minute)
	keys(m, "esc", "W")
	wantOnScreen(t, m, "› Sousou no Frieren Próximo: ep 6", "Akira")
}

// A container is only read with its password, which nobody is asked for.
func TestMarkNextInAContainer(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	m := muxTestModel(t, 42, 37)
	m.watch = watch.New(filepath.Join(t.TempDir(), "watch.json"), nil)
	t.Cleanup(func() { _ = m.watch.Flush() })
	box, _ := boxOf(t, 3)
	m.watch.Mark(m.watch.Of(player.ContainerFile(box, "Show/ep1.mkv", 8<<10))...)
	keys(m, "W")
	if keys(m, "b") != nil || !strings.HasPrefix(m.statusMsg, "Senha do .tar.enc necessária para achar o próximo") {
		t.Errorf("without the password: %q", m.statusMsg)
	}
	m.settings.DefaultPassword = roomPass
	follow(m, keys(m, "b"))
	if m.statusMsg != "Visto: Show ep 2" || m.peekCache[box] == nil {
		t.Errorf("toast %q, kept %v", m.statusMsg, m.peekCache)
	}
}
