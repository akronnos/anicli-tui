package tui

import (
	"context"
	"image/color"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
)

// The folders of the OSTs aren't in the catalog. They show the cover of their
// anime, or that of the season they are of.
func TestOSTFoldersShowACover(t *testing.T) {
	m, _ := newCoverTestModel(t, 120, 40)
	srv, _ := serveSeasons(t)
	m.coverFetch = fetchCoverData
	all := []catalog.Entry{
		reZeroEntry(srv.URL + "/anime.png"),
		{Name: "K", Path: "Animes/Letra K", Title: "K", Image: srv.URL + "/anime.png"},
		{Name: "Down Load Namu Amida Butsu wa Ai no Uta", Path: "Animes/Letra D", Title: "Down Load", Image: srv.URL + "/season3.png"},
		{Name: "White Album", Path: "Animes/Letra W", Title: "White Album", Image: srv.URL + "/other.png"},
		{Name: "Singles", Path: "Animes/Letra S", Title: "Singles", Image: srv.URL + "/other.png"},
		{Name: "Re-Zero kara Hajimeru Isekai Seikatsu", Title: "without a cover"},
	}
	const anime, season, other = 20, 40, 50 // how wide their covers are
	width := func(what string) int {
		t.Helper()
		m.cover.want = coverRef{}
		m.syncCover()
		if a := m.cover.want; a.album != nil { // which has none here
			m.onAlbumBare(a.key, errNoCover)
			m.syncCover()
		}
		if m.cover.want.key == "" {
			return 0
		}
		if m.cover.items[m.cover.want.key] == nil {
			loadFocusedCover(t, m)
		}
		it := m.cover.items[m.cover.want.key]
		if it == nil {
			t.Fatalf("%s: nothing was loaded", what)
		}
		if it.err != nil {
			return 0
		}
		return it.img.Bounds().Dx()
	}
	const rz = "OSTs/Animes/R/Re-Zero kara Hajimeru Isekai Seikatsu"
	const s3 = rz + "/Re-Zero kara Hajimeru Isekai Seikatsu 3rd Season"
	const album = "[Nipponsei] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season OP Single - Reweave [Suzuki Konomi]"
	onCloud := []struct {
		dir, name string
		isDir     bool
		want      int
	}{
		{"OSTs", "Animes", true, 0},
		{"OSTs/Animes", "R", true, 0},
		{"OSTs/Animes/R", "Re-Zero kara Hajimeru Isekai Seikatsu", true, anime},
		{"OSTs/Animes/R", "Re-Zero kara Hajimeru Isekai Seikatsu (+ Isekai Quartet)", true, anime},
		{"OSTs/Animes/R", "Rzyzx", true, 0},
		{"OSTs/Animes/K", "K", true, anime},
		{"OSTs/Animes/S", "Singles", true, other},
		{"OSTs/Animes/W/White Album", "Some Single", true, other},
		{rz, "Singles", true, anime}, // which is no anime there
		{rz, "Re-Zero kara Hajimeru Isekai Seikatsu", true, anime},
		{rz, "Re-Zero kara Hajimeru Isekai Seikatsu 3rd Season", true, season},
		{rz, "[Nipponsei] Re Zero kara Hajimeru Isekai Seikatsu OP Single - Redo [Suzuki Konomi]", true, anime},
		{rz, album, true, season},
		{s3, album, true, season},
		{s3 + "/" + album, "01 - Reweave.mp3", false, season},
		{s3 + "/" + album, "Nipponsei - Re Zero.txt", false, season},
	}
	// Until the catalog is there, they have none.
	m.tab, m.catAll = TabSearch, all[1:2]
	m.gSearchHits = []catalog.UnifiedHit{{Path: s3 + "/" + album, Name: album}}
	if w := width("no catalog"); w != 0 {
		t.Errorf("without the catalog: %d wide", w)
	}
	m.catAll = all
	m.tab = TabBrowser
	for _, c := range onCloud {
		m.applyListing(&anitsu.DirectoryListing{Path: c.dir, Files: []anitsu.FileInfo{{Name: c.name, IsDirectory: c.isDir}}})
		m.browserCur = 0
		if w := width(c.name); w != c.want {
			t.Errorf("Browse, %s in %s: %d wide, not %d", c.name, c.dir, w, c.want)
		}
	}
	m.tab = TabSearch
	for _, c := range onCloud {
		m.gSearchHits, m.gSearchCur = []catalog.UnifiedHit{{Path: c.dir + "/" + c.name, Name: c.name}}, 0
		if w := width(c.name); w != c.want {
			t.Errorf("Search, %s in %s: %d wide, not %d", c.name, c.dir, w, c.want)
		}
	}

	// On a remote, by the names over them.
	m.tab, m.settings.DefaultRemote = TabRemote, "gdrive:Animes"
	const onRemote = "gdrive:Animes/Letra R/Re-Zero kara Hajimeru Isekai Seikatsu"
	for _, c := range []struct {
		path string
		want int
	}{
		{onRemote + "/OST", anime},
		{onRemote + "/OST/CD1", anime},
		{onRemote + "/OST/Extras", anime},
		{onRemote + "/OST/Season 3", season},
		{onRemote + "/OST/Season 3/Reweave Single", season},
		{onRemote + "/Season 3/OST", season},
		{onRemote + "/OST/Extras/01.mp3", anime},
		{onRemote + "/OST/Season 3/Reweave Single/01.mp3", season},
		{onRemote + "/OST/Concert.mkv", anime},
		{onRemote + "/OST/Extras/list.txt", 0},
		{"gdrive:Animes/Letra W/White Album/OST", other}, // called like the other's
		{"gdrive:Animes/Letra W/White Album/OST/CD1", other},
		{"gdrive:Animes/Letra W/White Album/Some Single/CD1", other},
		{"gdrive:Animes/Letra W/White Album/01.mp3", other},
		{"gdrive:Animes/White Album.mp3", 0},
		{"gdrive:Animes/Letra W/White Album", other},
		{"gdrive:Animes/Letra W/White Album/Some Single", other},
		{"gdrive:Animes/OST", 0},
		{"gdrive:Animes/Letra R/OST", 0},
	} {
		m.remoteEntries = []archive.RemoteEntry{{Name: filepath.Base(c.path), RemotePath: c.path, IsDir: filepath.Ext(c.path) == ""}}
		m.filterRemoteEntries()
		m.remoteCur = 0
		if w := width(c.path); w != c.want {
			t.Errorf("Remote, %s: %d wide, not %d", c.path, w, c.want)
		}
	}

	// On this device, an album's own cover comes first, and then the cover in
	// the anime's folder.
	home := filepath.Join(t.TempDir(), "Downloads")
	write := func(rel string, wide int) {
		t.Helper()
		p := filepath.Join(home, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		data := []byte("sound")
		if wide > 0 {
			data = testCoverPNG(t, wide, wide, color.RGBA{0, 200, 0, 255})
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("Show/cover.jpg", 25)
	write("Show/OST/With One/cover.jpg", 30)
	write("Show/OST/With One/01.mp3", 0)
	write("Show/OST/Season 2/Without One/CD1/01.mp3", 0)
	write("Show/Season 2/OST/Other Album/01.mp3", 0)
	write("Re-Zero kara Hajimeru Isekai Seikatsu/OST/Some Album/01.mp3", 0) // whose cover is only on the net
	write("Nobody Knows/OST/Some Album/01.mp3", 0)
	write("Loose Album/01.mp3", 0)
	write("White Album/Some Single/01.mp3", 0)
	m.tab = TabLocal
	for _, c := range []struct {
		dir, name string
		want      int
	}{
		{"Show", "OST", 25},
		{"Show/OST", "With One", 30},
		{"Show/OST/With One", "01.mp3", 30},
		{"Show/OST", "Season 2", 25},
		{"Show/OST/Season 2", "Without One", 25},
		{"Show/OST/Season 2/Without One", "CD1", 25},
		{"Show/OST/Season 2/Without One/CD1", "01.mp3", 25},
		{"Show/Season 2", "OST", 25},
		{"Show/Season 2/OST", "Other Album", 25},
		{"Re-Zero kara Hajimeru Isekai Seikatsu", "OST", anime},
		{"Re-Zero kara Hajimeru Isekai Seikatsu/OST", "Some Album", anime},
		{"Re-Zero kara Hajimeru Isekai Seikatsu/OST/Some Album", "01.mp3", anime},
		// "Downloads" is no anime, though one has it in its name.
		{"Nobody Knows/OST", "Some Album", 0},
		{"", "Loose Album", 0},
		{"", "White Album", other},
		{"White Album", "Some Single", other},
	} {
		m.loadLocalDir(filepath.Join(home, filepath.FromSlash(c.dir)), c.name)
		if w := width(c.name); w != c.want {
			t.Errorf("Local, %s in %s: %d wide, not %d", c.name, c.dir, w, c.want)
		}
	}

	// One that comes later is shown as soon as the transfer that brought it
	// ended, or "u" was pressed.
	m.loadLocalDir(filepath.Join(home, "Show", "Season 2", "OST"), "Other Album")
	write("Show/Season 2/OST/Other Album/cover.jpg", 35)
	if w := width("before"); w != 25 {
		t.Errorf("before the transfer ended: %d wide", w)
	}
	m.jobsFinished.Add(1)
	m.relistLocal()
	if w := width("after"); w != 35 {
		t.Errorf("after the transfer: %d wide", w)
	}
	write("Show/Season 2/OST/Other Album/cover.jpg", 45)
	pressKey(m, 'u')
	if w := width("u"); w != 45 {
		t.Errorf("after u: %d wide", w)
	}
}

// What is shown for want of anything closer comes as large as it was asked for.
func TestCoverAboveIsAsLarge(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(r.URL.Path)) }))
	defer srv.Close()
	for _, large := range []bool{false, true} {
		ref := coverRef{hints: []string{"nothing"}, large: large, up: &coverRef{url: srv.URL + "/small.jpg", urlLarge: srv.URL + "/large.jpg"}}
		want := map[bool]string{false: "/small.jpg", true: "/large.jpg"}[large]
		if data, _, err := fetchCoverData(context.Background(), ref, nil); err != nil || string(data) != want {
			t.Errorf("large %v: got %q, %v", large, data, err)
		}
	}
}
