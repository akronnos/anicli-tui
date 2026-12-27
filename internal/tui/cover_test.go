package tui

import (
	"anicli-tui/internal/i18n"

	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/termimg"
)

func testCoverPNG(t testing.TB, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// newCoverTestModel is a logged-in model whose terminal "supports" truecolor
// and whose cover fetches are served from memory (counted).
func newCoverTestModel(t *testing.T, w, h int) (*Model, *atomic.Int32) {
	t.Helper()
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true
	m.userName = "tester"
	m.cover.mode = termimg.ModeTrueColor
	// Half blocks draw even a flat test poster as visible ▀ cells (Blocks
	// would draw it as colored spaces); Blocks have their own tests.
	m.settings.CoverHalfBlocks = true
	poster := testCoverPNG(t, 225, 318, color.RGBA{200, 60, 90, 255})
	var calls atomic.Int32
	m.coverFetch = func(ctx context.Context, ref coverRef, _ [][]catalog.Entry) ([]byte, string, error) {
		calls.Add(1)
		return poster, "", nil
	}
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return m, &calls
}

func coverCatalog(m *Model) {
	yr, sc, eps := int64(2023), 9.1, int64(28)
	m.catLoaded = true
	m.catAll = []catalog.Entry{
		{ID: 1, MALID: 52991, Name: "Frieren", Path: "Animes/Letra F", Title: "Frieren: Beyond Journey's End", Year: &yr, Score: &sc, Episodes: &eps, Image: "https://cdn.example/frieren.jpg"},
		{ID: 2, MALID: 31240, Name: "Re-Zero", Path: "Animes/Letra R", Title: "Re:Zero kara Hajimeru Isekai Seikatsu", Image: "https://cdn.example/rezero.jpg"},
		{ID: 3, Name: "No Cover", Path: "Animes/Letra S", Title: "No Cover"},
	}
	m.filterCatalog()
}

// loadFocusedCover runs the pending debounced load the way Bubble Tea would,
// without waiting for the debounce timer.
func loadFocusedCover(t *testing.T, m *Model) {
	t.Helper()
	key := m.cover.want.key
	if key == "" {
		t.Fatal("no cover wanted for the focused item")
	}
	cmd := m.onCoverDebounce(msgCoverDebounce{key: key})
	if cmd == nil {
		t.Fatalf("expected a cover load for %q", key)
	}
	m.Update(cmd())
}

func focusCatalog(m *Model, title string) {
	for i, e := range m.catVis {
		if e.Title == title {
			m.catCur = i
			return
		}
	}
}

// cellAt returns the glyph drawn at screen column col of a plain line.
func cellAt(line string, col int) string {
	x := 0
	for _, r := range line {
		w := runewidth.RuneWidth(r)
		if x == col {
			return string(r)
		}
		x += w
		if x > col {
			return ""
		}
	}
	return ""
}

func TestFocusedCoverRefPerTab(t *testing.T) {
	m, _ := newCoverTestModel(t, 120, 35)
	coverCatalog(m)

	// Catalog: entries with artwork are likely covers; entries without none.
	m.tab = TabCatalog
	focusCatalog(m, "Frieren: Beyond Journey's End")
	if ref := m.focusedCoverRef(); ref.key != "url:https://cdn.example/frieren.jpg" || !ref.likely || ref.entry.ID != 1 {
		t.Fatalf("catalog ref = %+v", ref)
	}
	focusCatalog(m, "No Cover")
	if ref := m.focusedCoverRef(); ref.key != "" {
		t.Fatalf("entry without image must have no cover, got %+v", ref)
	}

	// Browse: the anime folder and anything inside it share the anime cover.
	m.tab = TabBrowser
	m.applyListing(&anitsu.DirectoryListing{Path: "Animes/Letra F", Files: []anitsu.FileInfo{{Name: "Frieren", IsDirectory: true}}})
	m.browserCur = 0
	if ref := m.focusedCoverRef(); ref.entry.ID != 1 {
		t.Fatalf("browser folder ref = %+v", ref)
	}
	m.applyListing(&anitsu.DirectoryListing{Path: "Animes/Letra F/Frieren/Season 1", Files: []anitsu.FileInfo{{Name: "ep01.mkv", Size: 1}}})
	m.browserCur = 0
	if ref := m.focusedCoverRef(); ref.entry.ID != 1 {
		t.Fatalf("episode inside anime folder must use the anime cover, got %+v", ref)
	}
	m.applyListing(&anitsu.DirectoryListing{Path: "Animes", Files: []anitsu.FileInfo{{Name: "Letra F", IsDirectory: true}}})
	m.browserCur = 0
	if ref := m.focusedCoverRef(); ref.key != "" {
		t.Fatalf("bucket folder must have no cover, got %+v", ref)
	}

	// Search: by folder, then by MAL ID.
	m.tab = TabSearch
	m.gSearchHits = []catalog.UnifiedHit{
		{Name: "Re:Zero", Path: "Animes/Letra R/Re-Zero/Season 2"},
		{Name: "Frieren (another path)", Path: "Others/Frieren", MALID: 52991},
		{Name: "Unknown", Path: "Others/X"},
	}
	m.gSearchCur = 0
	if ref := m.focusedCoverRef(); ref.entry.ID != 2 {
		t.Fatalf("search folder ref = %+v", ref)
	}
	m.gSearchCur = 1
	if ref := m.focusedCoverRef(); ref.entry.ID != 1 {
		t.Fatalf("search MAL-ID ref = %+v", ref)
	}
	m.gSearchCur = 2
	if ref := m.focusedCoverRef(); ref.key != "" {
		t.Fatalf("unknown search hit must have no cover, got %+v", ref)
	}

	// Nyaa: the clean release title is matched against the catalog later.
	m.searchSource = 1
	m.nyaaItems = []nyaa.TorrentItem{{Title: "[SubsPlease] Sousou no Frieren - 01 (1080p) [ABCD1234].mkv"}}
	m.nyaaCur = 0
	if ref := m.focusedCoverRef(); !strings.HasPrefix(ref.key, "hint:") || len(ref.hints) != 1 || ref.likely {
		t.Fatalf("nyaa ref = %+v", ref)
	}
	m.searchSource = 0

	// MAL: catalog artwork first, then MAL's own main_picture.
	m.tab = TabMAL
	m.malConnected = true
	m.malRaw = []mal.UserAnimeItem{
		{Node: mal.AnimeNode{ID: 52991, Title: "Sousou no Frieren"}, ListStatus: mal.ListStatus{Status: mal.StatusWatching}},
		{Node: mal.AnimeNode{ID: 777, Title: "Só no MAL", MainPicture: mal.Picture{Medium: "https://cdn.myanimelist.net/777.jpg"}}, ListStatus: mal.ListStatus{Status: mal.StatusWatching}},
	}
	m.rematchMAL()
	for i, it := range m.malVis {
		ref := func() coverRef { m.malCur = i; return m.focusedCoverRef() }()
		switch it.Item.Node.ID {
		case 52991:
			if ref.entry.ID != 1 {
				t.Fatalf("MAL item matched to catalog must use catalog art, got %+v", ref)
			}
		case 777:
			if ref.key != "url:https://cdn.myanimelist.net/777.jpg" || ref.url == "" || !ref.likely {
				t.Fatalf("MAL-only item must use main_picture, got %+v", ref)
			}
		}
	}

	// Remote: containers/folders are matched by name; buckets are skipped.
	m.tab = TabRemote
	m.remoteEntries = []archive.RemoteEntry{
		{Name: "Letra N", RemotePath: "gdrive:Animes/Letra N", IsDir: true},
		{Name: "No_Game_No_Life.tar.enc", RemotePath: "gdrive:Animes/No_Game_No_Life.tar.enc", IsArchive: true},
	}
	m.filterRemoteEntries()
	m.remoteCur = 0
	if ref := m.focusedCoverRef(); ref.key != "" {
		t.Fatalf("remote bucket folder must have no cover, got %+v", ref)
	}
	m.remoteCur = 1
	if ref := m.focusedCoverRef(); ref.key != "hint:no_game_no_life.tar.enc" || ref.hints[0] != "No_Game_No_Life.tar.enc" {
		t.Fatalf("remote archive ref = %+v", ref)
	}
	// Seasons/episodes of an uploaded anime folder also try the folder name;
	// buckets and the configured remote root are never used as names.
	m.settings.DefaultRemote = "gdrive:Animes/"
	m.remoteEntries = []archive.RemoteEntry{
		{Name: "Season 1", RemotePath: "gdrive:Animes/Letra F/Frieren/Season 1", IsDir: true},
		{Name: "ep01.mkv", RemotePath: "gdrive:Animes/Letra F/ep01.mkv"},
		{Name: "Frieren", RemotePath: "gdrive:Animes/Frieren", IsDir: true},
	}
	m.filterRemoteEntries()
	for i, want := range []string{"Season 1|Frieren", "ep01.mkv", "Frieren"} {
		m.remoteCur = i
		if ref := m.focusedCoverRef(); strings.Join(ref.hints, "|") != want {
			t.Fatalf("remote item %d hints = %q, want %q", i, ref.hints, want)
		}
	}
	for p, want := range map[string][2]string{
		"gdrive:A/B/c":  {"gdrive:A/B", "B"},
		"gdrive:A/c/":   {"gdrive:A", "A"},
		"gdrive:c":      {"", ""},
		"/mnt/x/y/file": {"/mnt/x/y", "y"},
	} {
		if dir, name := remoteParent(p); dir != want[0] || name != want[1] {
			t.Fatalf("remoteParent(%q) = %q, %q; want %q", p, dir, name, want)
		}
	}

	// Local: folders probe themselves, images show themselves, episodes
	// probe their folder and two ancestors.
	root := t.TempDir()
	season := filepath.Join(root, "Frieren", "Season 1")
	if err := os.MkdirAll(season, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"ep01.mkv", "shot.png"} {
		if err := os.WriteFile(filepath.Join(season, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m.tab = TabLocal
	m.loadLocalDir(season, "ep01.mkv")
	ref := m.focusedCoverRef()
	wantDirs := []string{season, filepath.Join(root, "Frieren"), root}
	if ref.key != "dir:"+season+"|up" || strings.Join(ref.dirs, "|") != strings.Join(wantDirs, "|") ||
		strings.Join(ref.hints, "|") != "Season 1|Frieren" {
		t.Fatalf("local episode ref = %+v", ref)
	}
	m.loadLocalDir(season, "shot.png")
	if ref := m.focusedCoverRef(); ref.file != filepath.Join(season, "shot.png") || !ref.likely {
		t.Fatalf("local image ref = %+v", ref)
	}
	m.loadLocalDir(root, "Frieren")
	if ref := m.focusedCoverRef(); ref.key != "dir:"+filepath.Join(root, "Frieren") || ref.hints[0] != "Frieren" {
		t.Fatalf("local folder ref = %+v", ref)
	}

	// Tabs without artwork.
	for _, tab := range []Tab{TabLists, TabTransfers, TabSettings} {
		m.tab = tab
		if ref := m.focusedCoverRef(); ref.key != "" {
			t.Fatalf("tab %d must have no cover, got %+v", tab, ref)
		}
	}
}

func TestCoverDebouncedLoadRendersInDetailsPanel(t *testing.T) {
	m, calls := newCoverTestModel(t, 120, 35)
	coverCatalog(m)
	m.tab = TabCatalog
	focusCatalog(m, "Frieren: Beyond Journey's End")

	// Focus change schedules a debounced load; nothing is fetched yet.
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	if cmd == nil || m.cover.want.key != "url:https://cdn.example/frieren.jpg" {
		t.Fatalf("expected a scheduled cover load, want=%q", m.cover.want.key)
	}
	if calls.Load() != 0 {
		t.Fatal("cover fetched before the debounce elapsed")
	}

	// While loading, a poster-shaped placeholder holds the space so the
	// details do not jump when the image arrives.
	before := strings.Split(ansi.Strip(m.View()), "\n")
	loadFocusedCover(t, m)
	if calls.Load() != 1 {
		t.Fatalf("fetch calls = %d, want 1", calls.Load())
	}
	out := m.View()
	assertFits(t, out, 120, 35, "details panel with cover")
	after := strings.Split(ansi.Strip(out), "\n")
	titleRow := func(lines []string) int {
		for i, l := range lines {
			if strings.Contains(l, "Frieren: Beyond Journey's") && strings.Contains(l, "│") && strings.Index(l, "Frieren: Beyond") > 70 {
				return i
			}
		}
		return -1
	}
	if rb, ra := titleRow(before), titleRow(after); rb < 0 || rb != ra {
		t.Fatalf("details title moved when the cover loaded: before=%d after=%d\n%s", rb, ra, strings.Join(after, "\n"))
	}
	if !strings.Contains(strings.Join(before, "\n"), glyphImage) {
		t.Fatalf("expected a placeholder while loading:\n%s", strings.Join(before, "\n"))
	}

	// The cover is drawn where the tap zone says, inside the panel.
	hit := m.frame.coverHit
	if hit[2] == 0 || hit[0] <= m.frame.inspX || hit[1] != m.frame.bodyY+1 {
		t.Fatalf("unexpected cover zone %v (inspX=%d)", hit, m.frame.inspX)
	}
	for y := hit[1]; y < hit[3]; y++ {
		if g := cellAt(after[y], hit[0]); g != "▀" {
			t.Fatalf("row %d col %d = %q, want cover pixels:\n%s", y, hit[0], g, strings.Join(after, "\n"))
		}
	}
	if !strings.Contains(out, "\x1b[38;2;") {
		t.Fatal("truecolor cover must emit 24-bit colors")
	}

	// Coming back to a cached cover does not fetch again.
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m.Update(tea.KeyMsg{Type: tea.KeyUp})
	if m.cover.want.key != "url:https://cdn.example/frieren.jpg" {
		t.Fatalf("focus did not return to Frieren: %q", m.cover.want.key)
	}
	if cmd := m.onCoverDebounce(msgCoverDebounce{key: m.cover.want.key}); cmd != nil || calls.Load() != 1 {
		t.Fatalf("cached cover must not load again (calls=%d)", calls.Load())
	}

	// Fast scrolling only loads where the cursor stops.
	m.cover.want = coverRef{}
	m.Update(tea.KeyMsg{Type: tea.KeyDown}) // Re:Zero
	stale := m.cover.want.key
	m.Update(tea.KeyMsg{Type: tea.KeyDown}) // No cover
	if cmd := m.onCoverDebounce(msgCoverDebounce{key: stale}); cmd != nil {
		t.Fatal("a load for an item the cursor already left must be dropped")
	}

	// 256-color terminals get palette colors.
	m.cover.mode = termimg.Mode256
	m.Update(tea.KeyMsg{Type: tea.KeyUp})
	m.Update(tea.KeyMsg{Type: tea.KeyUp})
	if out := m.View(); !strings.Contains(out, "\x1b[38;5;") {
		t.Fatal("256-color cover must emit palette colors")
	}
}

func TestNarrowPreviewCardShowsCoverBesideTitle(t *testing.T) {
	m, _ := newCoverTestModel(t, 40, 50)
	coverCatalog(m)
	m.tab = TabCatalog
	focusCatalog(m, "Frieren: Beyond Journey's End")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	loadFocusedCover(t, m)

	out := m.View()
	assertFits(t, out, 40, 50, "narrow card")
	lines := strings.Split(ansi.Strip(out), "\n")
	hit := m.frame.coverHit
	if hit[2] == 0 || hit[0] != 1 {
		t.Fatalf("narrow card cover zone = %v", hit)
	}
	if g := cellAt(lines[hit[1]], hit[0]); g != "▀" {
		t.Fatalf("expected cover pixels at %v:\n%s", hit, strings.Join(lines, "\n"))
	}
	if !strings.Contains(lines[hit[1]], "Frieren") {
		t.Fatalf("title must sit beside the cover, got %q", lines[hit[1]])
	}
	if hit[3] > 50-2 { // status + footer rows stay below the card
		t.Fatalf("card overlaps the footer: %v", hit)
	}

	// Below coverCardMinH rows even a cached cover stays hidden, so covers
	// never appear for some items and not for others at the same size.
	m.Update(tea.WindowSizeMsg{Width: 40, Height: coverCardMinH - 1})
	if m.cover.want.key != "" || strings.Contains(ansi.Strip(m.View()), "▀") {
		t.Fatalf("no card below %d rows (want=%q)", coverCardMinH, m.cover.want.key)
	}

	// Phone keyboard open (36×14): no room — nothing drawn, nothing fetched.
	m.Update(tea.WindowSizeMsg{Width: 36, Height: 14})
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.cover.want.key != "" {
		t.Fatalf("covers must not load without room, want=%q", m.cover.want.key)
	}
	small := m.View()
	assertFits(t, small, 36, 14, "keyboard open")
	if strings.Contains(ansi.Strip(small), "▀") {
		t.Fatalf("no cover expected at 36x14:\n%s", ansi.Strip(small))
	}
}

func TestCoverViewerModalOpenNavigateAndClose(t *testing.T) {
	m, calls := newCoverTestModel(t, 120, 35)
	coverCatalog(m)
	m.tab = TabCatalog
	focusCatalog(m, "Frieren: Beyond Journey's End")

	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'V'}})
	if m.modal != ModalCover {
		t.Fatalf("V must open the cover viewer, modal=%d", m.modal)
	}
	loadFocusedCover(t, m)
	out := m.View()
	assertFits(t, out, 120, 35, "viewer")
	plain := ansi.Strip(out)
	for _, want := range []string{"Cover", "1/3", "Frieren: Beyond Journey's End", "2023", "▀"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("viewer missing %q:\n%s", want, plain)
		}
	}

	// ↓ walks the list like a gallery and loads the next cover.
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.catVis[m.catCur].ID != 2 || m.modal != ModalCover {
		t.Fatalf("↓ in viewer must focus the next anime, cur=%d modal=%d", m.catCur, m.modal)
	}
	loadFocusedCover(t, m)
	if calls.Load() != 2 || !strings.Contains(ansi.Strip(m.View()), "2/3") {
		t.Fatalf("expected Re:Zero cover loaded (calls=%d)", calls.Load())
	}
	// Mouse wheel moves too.
	m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	if m.catVis[m.catCur].ID != 1 {
		t.Fatalf("wheel up in viewer must focus the previous anime, cur=%d", m.catCur)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.modal != ModalNone {
		t.Fatalf("Esc must close the viewer, modal=%d", m.modal)
	}

	// Every size keeps the viewer inside the terminal (incl. 36×14 keyboard).
	for _, dim := range [][2]int{{36, 14}, {36, 60}, {48, 28}, {60, 24}, {80, 24}, {200, 60}} {
		m.Update(tea.WindowSizeMsg{Width: dim[0], Height: dim[1]})
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'V'}})
		if m.modal != ModalCover {
			t.Fatalf("%v: V did not open the viewer", dim)
		}
		assertFits(t, m.View(), dim[0], dim[1], "viewer")
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'V'}})
		if m.modal != ModalNone {
			t.Fatalf("%v: V must toggle the viewer closed", dim)
		}
	}

	// No artwork, disabled setting, or a colorless terminal: a toast, no modal.
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 35})
	focusCatalog(m, "No Cover")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'V'}})
	if m.modal != ModalNone || !strings.Contains(m.statusMsg, "No cover") {
		t.Fatalf("V without artwork: modal=%d toast=%q", m.modal, m.statusMsg)
	}
	focusCatalog(m, "Frieren: Beyond Journey's End")
	m.settings.ShowCovers = false
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'V'}})
	if m.modal != ModalNone || !strings.Contains(m.statusMsg, "9 Settings") {
		t.Fatalf("V with covers disabled: modal=%d toast=%q", m.modal, m.statusMsg)
	}
	m.settings.ShowCovers = true
	m.cover.mode = termimg.ModeOff
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'V'}})
	if m.modal != ModalNone || !strings.Contains(m.statusMsg, "colours") {
		t.Fatalf("V on a colorless terminal: modal=%d toast=%q", m.modal, m.statusMsg)
	}
}

// Walking a long list inside the viewer must leave the list scrolled to the
// focused item once the viewer closes.
func TestCoverViewerNavigationKeepsListCursorVisible(t *testing.T) {
	m, _ := newCoverTestModel(t, 120, 35)
	var files []anitsu.FileInfo
	for i := 0; i < 120; i++ {
		name := "Anime " + strings.Repeat("x", i%3) + string(rune('A'+i%26)) + "-" + time.Duration(i).String()
		m.catAll = append(m.catAll, catalog.Entry{ID: int64(i + 1), Name: name, Path: "Animes/Letra A", Title: name, Image: "https://cdn.example/" + name + ".jpg"})
		files = append(files, anitsu.FileInfo{Name: name, IsDirectory: true})
	}
	m.catLoaded = true
	m.filterCatalog()
	m.applyListing(&anitsu.DirectoryListing{Path: "Animes/Letra A", Files: files})
	m.gSearchQuery = "anime"
	m.rebuildGlobalSearch()

	for _, tab := range []Tab{TabCatalog, TabBrowser, TabSearch} {
		m.tab = tab
		for _, key := range []string{"G", "pgup", "g", "pgdown"} {
			m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'V'}})
			if m.modal != ModalCover {
				t.Fatalf("tab %s: viewer did not open", tabNames[tab])
			}
			switch key {
			case "pgup":
				m.Update(tea.KeyMsg{Type: tea.KeyPgUp})
			case "pgdown":
				m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
			default:
				m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
			}
			m.Update(tea.KeyMsg{Type: tea.KeyEsc})
			if cur, total := m.focusedPosition(); total != 120 || (key == "G" && cur != 119) || (key == "g" && cur != 0) {
				t.Fatalf("tab %s after %s: cursor %d of %d", tabNames[tab], key, cur, total)
			}
			name, _, _ := m.focusedItemDetails()
			// Only the list pane: the details panel always shows the name.
			var list []string
			for _, l := range strings.Split(ansi.Strip(m.View()), "\n") {
				list = append(list, cutPlain(l, 0, m.frame.inspX))
			}
			if out := strings.Join(list, "\n"); !strings.Contains(out, name) {
				t.Fatalf("tab %s after %s: focused %q not visible in the list:\n%s", tabNames[tab], key, name, out)
			}
		}
	}
}

func TestCoverTapOpensViewerAndPaletteHasCommand(t *testing.T) {
	m, _ := newCoverTestModel(t, 120, 35)
	coverCatalog(m)
	m.tab = TabCatalog
	focusCatalog(m, "Frieren: Beyond Journey's End")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	loadFocusedCover(t, m)
	_ = m.View()
	hit := m.frame.coverHit
	m.Update(tea.MouseMsg{X: hit[0] + 1, Y: hit[1] + 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.modal != ModalCover {
		t.Fatalf("tapping the cover must open the viewer, modal=%d", m.modal)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	found := false
	for _, e := range m.paletteEntries() {
		if e.bind.key == "V" {
			found = true
		}
	}
	if !found {
		t.Fatal("command palette must offer the cover viewer (V)")
	}
}

func TestCoverFailuresAndHintMatchesInDetails(t *testing.T) {
	m, _ := newCoverTestModel(t, 120, 35)
	coverCatalog(m)
	poster := testCoverPNG(t, 100, 141, color.RGBA{20, 120, 200, 255})
	m.coverFetch = func(ctx context.Context, ref coverRef, _ [][]catalog.Entry) ([]byte, string, error) {
		if strings.Contains(ref.key, "no_game") {
			return poster, "No Game No Life", nil
		}
		return nil, "", errNoCover
	}
	m.tab = TabRemote
	m.remoteEntries = []archive.RemoteEntry{
		{Name: "NGNL_Backup.tar.enc", RemotePath: "gdrive:Animes/NGNL_Backup.tar.enc", IsArchive: true, Size: 1 << 30},
		{Name: "No_Game_No_Life.tar.enc", RemotePath: "gdrive:Animes/No_Game_No_Life.tar.enc", IsArchive: true, Size: 1 << 30},
	}
	m.filterRemoteEntries()
	m.remoteLoaded = true
	m.remoteCur = 0
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 35}) // any update re-syncs focus

	// Name matching found nothing: no cover, no placeholder, viewer explains.
	if m.cover.want.key == "" {
		t.Fatal("remote archive should request a name-matched cover")
	}
	loadFocusedCover(t, m)
	plain := ansi.Strip(m.View())
	if strings.Contains(plain, "▀") || strings.Contains(plain, glyphImage) {
		t.Fatalf("failed cover must leave the panel as text only:\n%s", plain)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'V'}})
	if m.modal != ModalCover || !strings.Contains(ansi.Strip(m.View()), "Cover not available") {
		t.Fatalf("viewer must explain the missing cover:\n%s", ansi.Strip(m.View()))
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Failures are retried only after coverRetryAfter, when refocused.
	failedKey := m.cover.want.key
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	loadFocusedCover(t, m) // No_Game_No_Life: matched by name
	plain = ansi.Strip(m.View())
	if !strings.Contains(plain, "▀") || !strings.Contains(plain, "Anime") || !strings.Contains(plain, "No Game No Life") {
		t.Fatalf("name-matched cover must show with its anime title:\n%s", plain)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyUp})
	if cmd := m.onCoverDebounce(msgCoverDebounce{key: failedKey}); cmd != nil {
		t.Fatal("a recent failure must not be refetched")
	}
	m.cover.items[failedKey].at = time.Now().Add(-coverRetryAfter - time.Second)
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m.Update(tea.KeyMsg{Type: tea.KeyUp})
	if cmd := m.onCoverDebounce(msgCoverDebounce{key: failedKey}); cmd == nil {
		t.Fatal("an old failure must be retried when refocused")
	}
}

func TestShowCoversSettingAndLRU(t *testing.T) {
	m, _ := newCoverTestModel(t, 120, 35)
	coverCatalog(m)
	m.tab = TabCatalog
	focusCatalog(m, "Frieren: Beyond Journey's End")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	loadFocusedCover(t, m)
	if !strings.Contains(ansi.Strip(m.View()), "▀") {
		t.Fatal("cover expected before disabling")
	}

	m.tab = TabSettings
	rows := m.configRows()
	idx := -1
	for i, r := range rows {
		if r.key == "show_covers" {
			idx = i
		}
	}
	if idx < 0 || rows[idx].label != "Show covers" || rows[idx].value != "Yes" {
		t.Fatalf("show_covers row missing or wrong: %+v", rows)
	}
	m.cfgCur = idx
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.settings.ShowCovers {
		t.Fatal("Enter must toggle show_covers off")
	}
	m.tab = TabCatalog
	if strings.Contains(ansi.Strip(m.View()), "▀") {
		t.Fatal("cover must disappear when show_covers is off")
	}

	// The memory cache keeps the most recent coverCacheCap covers.
	for i := 0; i < coverCacheCap+8; i++ {
		m.cover.put(string(rune('a'+i%26))+strings.Repeat("x", i), &coverItem{at: time.Now()})
	}
	if len(m.cover.items) != coverCacheCap || len(m.cover.lru) != coverCacheCap {
		t.Fatalf("LRU holds %d/%d entries, want %d", len(m.cover.items), len(m.cover.lru), coverCacheCap)
	}
}

func TestFetchCoverDataLocalFilesHintsAndMALCache(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	png1 := testCoverPNG(t, 30, 40, color.RGBA{1, 2, 3, 255})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(png1)
	}))
	defer srv.Close()
	ctx := context.Background()

	root := t.TempDir()
	anime := filepath.Join(root, "Frieren")
	season := filepath.Join(anime, "Season 1")
	if err := os.MkdirAll(season, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(anime, "Cover.PNG"), png1, 0o644); err != nil {
		t.Fatal(err)
	}

	// cover file found case-insensitively two levels up from an episode.
	data, _, err := fetchCoverData(ctx, coverRef{dirs: []string{season, anime, root}}, nil)
	if err != nil || !bytes.Equal(data, png1) {
		t.Fatalf("local cover lookup: err=%v len=%d", err, len(data))
	}
	// Direct image file.
	data, _, err = fetchCoverData(ctx, coverRef{file: filepath.Join(anime, "Cover.PNG")}, nil)
	if err != nil || !bytes.Equal(data, png1) {
		t.Fatalf("local image: err=%v", err)
	}
	// No file: the folder name is matched against the catalog.
	entries := []catalog.Entry{{ID: 9, Name: "Tenki no Ko", Path: "Animes/Letra T", Title: "Tenki no Ko", Image: srv.URL + "/tenki.png"}}
	data, title, err := fetchCoverData(ctx, coverRef{dirs: []string{root}, hints: []string{"[Group] Tenki no Ko (BD 1080p)"}}, [][]catalog.Entry{nil, entries})
	if err != nil || title != "Tenki no Ko" || !bytes.Equal(data, png1) {
		t.Fatalf("hint match: title=%q err=%v", title, err)
	}
	if _, _, err := fetchCoverData(ctx, coverRef{dirs: []string{season}, hints: []string{"Nothing Alike"}}, [][]catalog.Entry{entries}); !errors.Is(err, errNoCover) {
		t.Fatalf("no match err = %v, want errNoCover", err)
	}

	// MAL pictures go through the on-disk cover cache keyed by URL.
	before := hits.Load()
	for i := 0; i < 2; i++ {
		data, _, err = fetchCoverData(ctx, coverRef{url: srv.URL + "/mal/777.jpg"}, nil)
		if err != nil || !bytes.Equal(data, png1) {
			t.Fatalf("MAL picture: err=%v", err)
		}
	}
	if got := hits.Load() - before; got != 1 {
		t.Fatalf("MAL picture fetched %d times, want 1 (cached)", got)
	}
}

// blockGlyphs are the characters covers are drawn with (both glyph sets).
const blockGlyphs = "▀▄█▌▐▖▗▘▝▚▞▙▛▜▟"

// The layer under a modal loses all colors; a cover there would be a block
// of gray glyphs, so it is drawn as blank space of the same size instead.
func TestModalBackdropBlanksCovers(t *testing.T) {
	m, _ := newCoverTestModel(t, 40, 50)
	coverCatalog(m)
	m.tab = TabCatalog
	focusCatalog(m, "Frieren: Beyond Journey's End")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	loadFocusedCover(t, m)
	before := strings.Split(ansi.Strip(m.View()), "\n")
	hit := m.frame.coverHit
	if hit[2] == 0 || !strings.ContainsAny(cutPlain(before[hit[1]], hit[0], hit[2]), blockGlyphs) {
		t.Fatalf("card cover expected before the modal opens:\n%s", strings.Join(before, "\n"))
	}
	for _, key := range []rune{'I', '?'} { // small and large modals
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{key}})
		if m.modal == ModalNone {
			t.Fatalf("%c must open a modal", key)
		}
		after := strings.Split(ansi.Strip(m.View()), "\n")
		for y := hit[1]; y < hit[3]; y++ {
			if cells := cutPlain(after[y], hit[0], hit[2]); strings.ContainsAny(cells, blockGlyphs) {
				t.Fatalf("%c: cover glyphs under the modal at row %d: %q", key, y, cells)
			}
		}
		m.Update(tea.KeyMsg{Type: tea.KeyEsc})
		if m.modal != ModalNone {
			t.Fatalf("Esc must close the %c modal", key)
		}
	}
	// Covers are drawn again once the modal closes.
	if out := strings.Split(ansi.Strip(m.View()), "\n"); !strings.ContainsAny(cutPlain(out[hit[1]], hit[0], hit[2]), blockGlyphs) {
		t.Fatal("cover must come back after the modal closes")
	}
}

// halvesPoster is red left of 52% of its width, blue right of it: the edge
// falls inside a cell, which Blocks split vertically (▏▎▍▌▋▊▉▐) and half
// blocks cannot. (At exactly 50% it could fall between two cells.)
func halvesPoster(t testing.TB) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 226, 318))
	for y := 0; y < 318; y++ {
		for x := 0; x < 226; x++ {
			c := color.RGBA{220, 30, 40, 255}
			if x >= 226*52/100 {
				c = color.RGBA{30, 60, 220, 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCoverBlocksByDefaultAndHalfBlockSetting(t *testing.T) {
	m, _ := newCoverTestModel(t, 120, 35)
	m.settings.CoverHalfBlocks = false // the default
	poster := halvesPoster(t)
	m.coverFetch = func(context.Context, coverRef, [][]catalog.Entry) ([]byte, string, error) {
		return poster, "", nil
	}
	coverCatalog(m)
	m.tab = TabCatalog
	focusCatalog(m, "Frieren: Beyond Journey's End")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	loadFocusedCover(t, m)

	coverCells := func() string {
		lines := strings.Split(ansi.Strip(m.View()), "\n")
		hit := m.frame.coverHit
		var sb strings.Builder
		for y := hit[1]; y < hit[3]; y++ {
			sb.WriteString(cutPlain(lines[y], hit[0], hit[2]))
		}
		return sb.String()
	}
	if cells := coverCells(); !strings.ContainsAny(cells, "▏▎▍▌▋▊▉▐") || strings.ContainsAny(cells, "▀▄▁▂▃▅▆▇") {
		t.Fatalf("block cover must split the red|blue edge vertically and draw flat areas as color: %q", cells)
	}

	m.tab = TabSettings
	rows := m.configRows()
	for i, r := range rows {
		if r.key == "cover_half_blocks" {
			if r.label != "How covers are drawn" || r.value != "Sharp (blocks)" {
				t.Fatalf("cover style row = %+v", r)
			}
			m.cfgCur = i
		}
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !m.settings.CoverHalfBlocks {
		t.Fatal("Enter must switch covers to half blocks")
	}
	m.tab = TabCatalog
	if cells := coverCells(); strings.Trim(cells, "▀") != "" {
		t.Fatalf("half-block cover must use only ▀: %q", cells)
	}
}

// The narrow card grows with the screen (recognizable at its smallest) and
// steps aside when the phone keyboard leaves too little room.
func TestNarrowCardCoverSize(t *testing.T) {
	m, _ := newCoverTestModel(t, 40, 50)
	coverCatalog(m)
	m.tab = TabCatalog
	focusCatalog(m, "Frieren: Beyond Journey's End")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	loadFocusedCover(t, m)
	for _, tc := range []struct{ w, h, minRows, maxRows int }{
		{40, 50, coverCardMaxRows, coverCardMaxRows}, // tall phone: largest card
		{40, 37, 11, coverCardMaxRows},               // keyboard hidden
		{40, 30, 9, 11},
		{40, coverCardMinH, coverCardMinRows, coverCardMinRows}, // keyboard shown
		{40, coverCardMinH - 1, 0, 0},                           // too short: text-only preview
		{36, 60, 10, coverCardMaxRows},                          // 36 columns: width-bound
	} {
		m.Update(tea.WindowSizeMsg{Width: tc.w, Height: tc.h})
		out := m.View()
		assertFits(t, out, tc.w, tc.h, "card")
		hit := m.frame.coverHit
		rows := hit[3] - hit[1]
		if hit[2] == 0 {
			rows = 0
		}
		if rows < tc.minRows || rows > tc.maxRows {
			t.Fatalf("%dx%d: card cover has %d rows, want %d..%d\n%s", tc.w, tc.h, rows, tc.minRows, tc.maxRows, ansi.Strip(out))
		}
		if rows > 0 {
			// The list keeps at least four entries above the card.
			lines := strings.Split(ansi.Strip(out), "\n")
			if !strings.Contains(strings.Join(lines[:hit[1]], "\n"), "No Cover") {
				t.Fatalf("%dx%d: list squeezed out by the card:\n%s", tc.w, tc.h, ansi.Strip(out))
			}
		}
	}
}

// TestCoverLayoutsFitEveryTerminal renders every cover-capable tab with a
// loaded cover across phone and desktop sizes: nothing may overflow.
func TestCoverLayoutsFitEveryTerminal(t *testing.T) {
	m, _ := newCoverTestModel(t, 120, 35)
	coverCatalog(m)
	m.applyListing(&anitsu.DirectoryListing{Path: "Animes/Letra F", Files: []anitsu.FileInfo{{Name: "Frieren", IsDirectory: true}}})
	m.gSearchQuery = "frieren"
	m.rebuildGlobalSearch()
	m.malConnected = true
	m.malRaw = []mal.UserAnimeItem{{Node: mal.AnimeNode{ID: 52991, Title: "Sousou no Frieren"}, ListStatus: mal.ListStatus{Status: mal.StatusWatching}}}
	m.rematchMAL()
	m.tab = TabCatalog
	focusCatalog(m, "Frieren: Beyond Journey's End")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	loadFocusedCover(t, m)

	dims := [][2]int{{36, 14}, {36, 20}, {36, 60}, {48, 16}, {48, 28}, {60, 24}, {72, 20}, {80, 24}, {120, 35}, {132, 35}, {200, 60}}
	for _, dim := range dims {
		m.Update(tea.WindowSizeMsg{Width: dim[0], Height: dim[1]})
		for _, tab := range []Tab{TabBrowser, TabSearch, TabCatalog, TabMAL} {
			m.tab = tab
			assertFits(t, m.View(), dim[0], dim[1], "tab "+i18n.T(tabNames[tab]))
		}
	}
	// Tall phone portrait: the card shows on every tab that has the cover.
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 50})
	for _, tab := range []Tab{TabBrowser, TabSearch, TabCatalog, TabMAL} {
		m.tab = tab
		if !strings.Contains(ansi.Strip(m.View()), "▀") {
			t.Fatalf("40x50 tab %s: expected the cover card:\n%s", tabNames[tab], ansi.Strip(m.View()))
		}
	}
}

// TestCoverFollowsTheTermuxFontFill: where the terminal font's block glyphs
// fall in the cell (Termux, ~/.termux/font.ttf) reaches the renderer, with
// a cache entry of its own, and is measured again on every resize.
func TestCoverFollowsTheTermuxFontFill(t *testing.T) {
	m, _ := newCoverTestModel(t, 40, 50)
	m.settings.CoverHalfBlocks = false
	fill := termimg.Fill{Top: 0.21, Bottom: 0.13} // MesloLGL at 61 px rows
	queries := 0
	m.cover.queryFill = func() termimg.Fill { queries++; return fill }
	poster := halvesPoster(t)
	m.coverFetch = func(context.Context, coverRef, [][]catalog.Entry) ([]byte, string, error) {
		return poster, "", nil
	}
	coverCatalog(m)
	m.tab = TabCatalog
	focusCatalog(m, "Frieren: Beyond Journey's End")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 50})
	if queries != 1 || m.cover.fill != fill {
		t.Fatalf("a resize must measure the font fill: %d queries, fill %+v", queries, m.cover.fill)
	}
	loadFocusedCover(t, m)
	view := m.View()
	assertFits(t, view, 40, 50, "card with font fill")

	it := m.cover.items[m.cover.want.key]
	if it == nil || len(it.renders) != 1 {
		t.Fatalf("expected one cached render, got %+v", it)
	}
	for rk, lines := range it.renders {
		if rk.fill != fill {
			t.Fatalf("render key must carry the fill: %+v", rk)
		}
		want := termimg.Render(it.img, rk.cols, rk.rows, rk.mode, rk.sym, fill)
		if strings.Join(lines, "\n") != strings.Join(want, "\n") {
			t.Fatal("the card must be drawn for the font fill")
		}
		if plain := termimg.Render(it.img, rk.cols, rk.rows, rk.mode, rk.sym, termimg.Fill{}); strings.Join(plain, "\n") == strings.Join(want, "\n") {
			t.Fatal("the fill must change the drawing (strips are background only)")
		}
	}

	// A terminal without strips (font zoomed, font changed): re-measured, re-drawn.
	fill = termimg.Fill{}
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 50})
	m.View()
	if queries != 2 || len(it.renders) != 2 {
		t.Fatalf("resize must re-measure (%d queries) and render again (%d renders)", queries, len(it.renders))
	}
}
