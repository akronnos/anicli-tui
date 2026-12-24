package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
)

func catModel(t *testing.T, w, h int) *Model {
	t.Helper()
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	m := muxTestModel(t, w, h)
	n := func(v int64) *int64 { return &v }
	f := func(v float64) *float64 { return &v }
	m.Update(msgWorldsubCatalogLoaded{entries: []catalog.Entry{{ID: -1, Name: "Air [BD]", Title: "Air", Path: "worldsub:/0:"}}})
	m.Update(msgCatalogLoaded{entries: []catalog.Entry{
		{ID: 1, Name: "Frieren", Path: "Animes/Letra F", Title: "Frieren", AltTitles: []string{"Sousou no Frieren"}, Year: n(2023), Score: f(9.3), Type: "TV", Genres: []string{"Adventure", "Drama"}, Studios: []string{"Madhouse"}, Fame: 1},
		{ID: 2, Name: "Air", Path: "Animes/Letra A", Title: "Air", Year: n(2005), Score: f(7.2), Type: "TV", Genres: []string{"Drama", "Romance"}, Studios: []string{"Kyoto Animation"}, Fame: 3},
		{ID: 3, Name: "K-On", Path: "Animes/Letra K", Title: "K-On!", Year: n(2009), Score: f(7.9), Type: "TV", Genres: []string{"Comedy", "School"}, Studios: []string{"Kyoto Animation"}, Fame: 2},
	}})
	m.Update(msgSynopses{map[int64]string{1: "After the party's quest has ended, the elf goes on.\nYears pass.", 2: "A boy arrives in a small town."}})
	m.tab = TabCatalog
	return m
}

func listed(m *Model) string {
	var out []string
	for _, e := range m.catVis {
		out = append(out, e.Name)
	}
	return strings.Join(out, ", ")
}

func TestCatalogFilterWindow(t *testing.T) {
	m := catModel(t, 42, 37)
	keys(m, "f")
	if m.modal != ModalCatFilter {
		t.Fatal("no window")
	}
	see := func(want ...string) {
		t.Helper()
		v := screen(m)
		for _, w := range want {
			if !strings.Contains(v, w) {
				t.Errorf("no %q in\n%s", w, v)
			}
		}
	}
	see("› Gênero  tanto faz", "Ordem   Título", "Ver 4 animes")
	keys(m, "enter")
	see("Gênero · 4 animes", "› [ ] Drama")
	keys(m, "r", "o", "m")
	see("› [ ] Romance")
	if v := screen(m); strings.Contains(v, "Drama") {
		t.Errorf("typing doesn't look for it:\n%s", v)
	}
	keys(m, "enter")
	if listed(m) != "Air, Air [BD]" { // World Cloud's too
		t.Errorf("lists %q", listed(m))
	}
	see("Gênero · 2 animes", "› [✓] Romance", "[ ] Drama", "[ ] Comédia                      0")
	keys(m, " ", "up", "up", "up", "up", "up", " ")
	if listed(m) != "Air, Frieren, Air [BD]" {
		t.Errorf("Space takes one away and marks the first: %q", listed(m))
	}
	keys(m, "esc")
	see("› Gênero  Drama", "Ver 3 animes")
	keys(m, "down", "down", "down", "down", "enter", "down", "down", "enter") // 8 or more: only one can be asked for
	see("› Nota    8 ou mais", "Ver 1 anime")
	keys(m, "down", "enter", "down", "enter")
	see("› Ordem   Nota")
	keys(m, "down", "enter")
	if m.modal != ModalNone || listed(m) != "Frieren" {
		t.Errorf("window %v, lists %q", m.modal, listed(m))
	}
	see("Drama · nota 8 ou mais · por nota", "Esc limpa")
	m.catFilter = "x"
	m.filterCatalog()
	if keys(m, "esc"); m.catPicked.Empty() || m.catFilter != "" {
		t.Error("Esc takes the text away first")
	}
	if keys(m, "esc"); !m.catPicked.Empty() || len(m.catVis) != 4 || m.catPicked.Order != catalog.AsGiven {
		t.Errorf("then the rest: %+v, %q", m.catPicked, listed(m))
	}
	keys(m, "f", "down", "enter", "k", "y", "o", "enter", "esc", "c", "esc")
	if !m.catPicked.Empty() || m.modal != ModalNone || listed(m) != "Air, Frieren, K-On, Air [BD]" {
		t.Errorf("cleared: %+v, %q", m.catPicked, listed(m))
	}
	keys(m, "f", "enter", "z", "z")
	see("Nada com esse nome.")
	keys(m, "enter", "esc")
	m.handleMouse(tea.MouseMsg{Button: tea.MouseButtonWheelDown})
	if m.catPick.cur != 1 {
		t.Error("the wheel doesn't move it")
	}
	keys(m, "esc")

	// By name and by genre together.
	m.catFilter = "frieren"
	m.filterCatalog()
	keys(m, "f", "enter")
	see("[ ] Aventura", "[ ] Drama")
	if v := screen(m); strings.Contains(v, "Romance") {
		t.Errorf("it offers what no anime listed has:\n%s", v)
	}
}

func TestCatalogWindowsFit(t *testing.T) {
	for _, size := range [][2]int{{36, 14}, {42, 21}, {42, 37}, {120, 35}} {
		m := catModel(t, size[0], size[1])
		for _, step := range [][]string{{"f"}, {"enter"}, {"enter", "esc", "down", "enter"}, {"enter", "esc", "esc"}, {"I"}} {
			keys(m, step...)
			for l := range strings.Lines(screen(m)) {
				if ansi.StringWidth(strings.TrimRight(l, "\n")) > size[0] {
					t.Errorf("%v, %q: too wide: %q", size, step, l)
				}
			}
			if n := strings.Count(screen(m), "\n") + 1; n != size[1] {
				t.Errorf("%v, %q: %d lines", size, step, n)
			}
			if m.modal == ModalCatFilter && !strings.Contains(screen(m), "›") {
				t.Errorf("%v, %q: what is in focus isn't on the screen:\n%s", size, step, screen(m))
			}
		}
	}
}

// Both catalogs come in any order, and the synopses after them.
func TestWorldCloudHasWhatTheCatalogKnows(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	ours := []catalog.Entry{{ID: 2, Name: "Air", Path: "Animes/Letra A", Title: "Air", Type: "TV", Genres: []string{"Drama"}, Image: "https://example.org/air.jpg"}, {ID: 3, Name: "Extra", Path: "Animes/Letra A/Air", Title: "Extra"}}
	world := []catalog.Entry{{ID: -1, Name: "Air [BD]", Title: "Air", Path: "worldsub:/0:"}}
	for what, load := range map[string]func(*Model){
		"first": func(m *Model) {
			m.Update(msgWorldsubCatalogLoaded{entries: world})
			m.Update(msgCatalogLoaded{entries: ours})
		},
		"second": func(m *Model) {
			m.Update(msgCatalogLoaded{entries: ours})
			m.Update(msgWorldsubCatalogLoaded{entries: world})
		},
		"with a folder": func(m *Model) {
			m.Update(msgCatalogLoaded{entries: ours})
			m.Update(msgDirLoaded{path: "worldsub:/0:", listing: &anitsu.DirectoryListing{}, wsLoaded: true, wsEntries: world})
		},
	} {
		m := muxTestModel(t, 42, 37)
		load(m)
		if len(m.wsAll) != 1 || m.wsAll[0].About != 2 || len(m.wsAll[0].Genres) != 1 {
			t.Errorf("%s: %+v", what, m.wsAll)
		}
		// One without a cover shows that of the folder it is in.
		if e, ok := m.coverEntryForPath("Animes/Letra A/Air/Extra/01.mkv"); !ok || e.ID != 2 {
			t.Errorf("%s: the cover of %+v, %v", what, e, ok)
		}
	}

	if err := config.WriteFileSecure(config.SynopsesCachePath(), []byte(`{"2":"By the sea."}`)); err != nil {
		t.Fatal(err)
	}
	m := muxTestModel(t, 42, 60)
	_, cmd := m.Update(msgCatalogLoaded{entries: ours})
	follow(m, cmd)
	m.tab = TabCatalog
	keys(m, "I")
	wantOnScreen(t, m, "By the sea.")
}

// What an anime is about shows for its folder, its episodes and its
// containers too.
func TestSynopsisOfTheItemInFocus(t *testing.T) {
	m := catModel(t, 42, 60)
	m.catCur = 1
	keys(m, "I")
	v := screen(m)
	for _, want := range []string{"TV · 2023 · ★9.3", "Outros nomes:", "Sousou no Frieren", "Aventura, Drama", "Madhouse", "Sinopse (em inglês):", "After the party's quest", "│ Years pass."} {
		if !strings.Contains(v, want) {
			t.Errorf("no %q in\n%s", want, v)
		}
	}
	if strings.Contains(v, "Anime:") {
		t.Errorf("it tells the title twice:\n%s", v)
	}
	keys(m, "esc")

	about := func(what string, want bool) {
		t.Helper()
		keys(m, "I")
		if v := screen(m); strings.Contains(v, "After the party's quest") != want {
			t.Errorf("%s: the synopsis is there: %v\n%s", what, !want, v)
		}
		keys(m, "esc")
	}
	m.tab, m.remoteDir, m.remoteLoaded = TabRemote, "x:Animes", true
	m.remoteEntries = []archive.RemoteEntry{
		{Name: "Sousou_no_Frieren.tar.enc", RemotePath: "x:Animes/Sousou_no_Frieren.tar.enc", IsArchive: true},
		{Name: "Whatever.tar.enc", RemotePath: "x:Animes/Whatever.tar.enc", IsArchive: true},
	}
	m.filterRemoteEntries()
	about("a container", true)
	m.remoteCur = 1
	about("an unknown container", false)

	m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m.tab, m.catCur = TabCatalog, 1
	if v := screen(m); !strings.Contains(v, "After the party's quest") || !strings.Contains(v, "Estúdio Madhouse") || !strings.Contains(v, "Gêneros Aventura, Drama") {
		t.Errorf("the panel doesn't tell:\n%s", v)
	}
	m.catCur = 3 // World Cloud's
	if v := screen(m); !strings.Contains(v, "A boy arrives") {
		t.Errorf("World Cloud's has nothing:\n%s", v)
	}
	m.synopses[1] = strings.Repeat("word ", 900)
	m.catCur = 1
	if v := screen(m); !strings.Contains(v, "… (I mostra tudo)") {
		t.Errorf("a long one isn't cut:\n%s", v)
	}
}
