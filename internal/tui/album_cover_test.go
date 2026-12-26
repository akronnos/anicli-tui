package tui

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"image/color"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/termimg"
)

const animeWide = 60 // the cover of the anime here

// albumCoverModel is a window with an anime called Show, and its real searches.
func albumCoverModel(t *testing.T, w, h int) *Model {
	t.Helper()
	m, _ := newCoverTestModel(t, w, h)
	poster := testCoverPNG(t, animeWide, 90, color.RGBA{200, 0, 0, 255})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(poster) }))
	t.Cleanup(srv.Close)
	m.coverFetch = fetchCoverData
	m.catAll = []catalog.Entry{{ID: 7, Name: "Show", Path: "Animes/Letra S", Title: "Show", Image: srv.URL + "/anime.png"}}
	return m
}

func square(t *testing.T, side int) []byte {
	t.Helper()
	return testCoverPNG(t, side, side, color.RGBA{0, 0, 200, 255})
}

// drawn is how wide the cover is that the item in focus shows now, 0 if none.
func drawn(m *Model) int {
	if it := m.cover.items[m.shownCoverRef().key]; it != nil && it.img != nil {
		return it.img.Bounds().Dx()
	}
	return 0
}

// findCovers does the searches for the item in focus, one after the other.
func findCovers(t *testing.T, m *Model) {
	t.Helper()
	for range 4 {
		m.syncCover()
		if m.cover.want.key == "" || m.cover.items[m.cover.want.key] != nil {
			return
		}
		loadFocusedCover(t, m)
	}
	t.Fatalf("no end to the searches: %s", m.cover.want.key)
}

func browse(m *Model, dir string, names ...string) {
	var files []anitsu.FileInfo
	for _, n := range names {
		files = append(files, anitsu.FileInfo{Name: strings.TrimSuffix(n, "/"), IsDirectory: strings.HasSuffix(n, "/")})
	}
	m.applyListing(&anitsu.DirectoryListing{Path: dir, Files: files})
}

func focusFile(t *testing.T, m *Model, name string) {
	t.Helper()
	m.browserCur = slices.IndexFunc(m.visFiles, func(f anitsu.FileInfo) bool { return f.Name == name })
	if m.browserCur < 0 {
		t.Fatalf("%s isn't listed", name)
	}
}

// In the clouds an album shows the picture that is in its folder, and its anime's
// if there is none. Only folders that may be albums are looked into, once.
func TestAlbumsOfTheCloudShowTheirOwnCover(t *testing.T) {
	m := albumCoverModel(t, 120, 40)
	mp3 := []byte("ID3")
	cloud := anitsutest.Serve(t, map[string][]byte{
		"OSTs/Animes/S/Show/A/1.mp3":           mp3,
		"OSTs/Animes/S/Show/A/folder.jpg":      square(t, 100),
		"OSTs/Animes/S/Show/B/1.mp3":           mp3,
		"OSTs/Animes/S/Show/C/cover.jpg":       square(t, 110),
		"OSTs/Animes/S/Show/C/CD1/1.mp3":       mp3,
		"Animes/Letra S/Show/1.mkv":            mp3,
		"Animes/Letra S/Show/Season 2/1.mkv":   mp3,
		"Animes/Letra S/Show/OST/D/1.mp3":      mp3,
		"Animes/Letra S/Show/OST/D/capa.png":   square(t, 120),
		"Animes/Letra S/Show/Extras/theme.mp3": mp3,
		"Animes/Letra S/Show/Extras/Front.jpg": square(t, 130),
	})
	m.client, m.tab = cloud.Client, TabBrowser
	const ost, show = "OSTs/Animes/S/Show", "Animes/Letra S/Show"
	listed := 0
	want := func(what string, wide int, dirs ...string) {
		t.Helper()
		findCovers(t, m)
		if w := drawn(m); w != wide {
			t.Errorf("%s: %d wide, not %d", what, w, wide)
		}
		if now := cloud.Listed(); !slices.Equal(now[listed:], dirs) {
			t.Errorf("%s: listed %q, not %q", what, now[listed:], dirs)
		}
		listed = len(cloud.Listed())
	}
	browse(m, "OSTs/Animes/S", "Show/")
	want("the anime", animeWide)

	browse(m, ost, "A/", "B/", "C/")
	m.syncCover()
	if w := drawn(m); w != animeWide {
		t.Errorf("while it is looked for: %d wide", w)
	}
	want("an album", 100, ost+"/A")
	focusFile(t, m, "B")
	want("one without a picture", animeWide, ost+"/B")
	focusFile(t, m, "A")
	want("again", 100)
	focusFile(t, m, "B")
	want("again, without", animeWide)
	focusFile(t, m, "C")
	want("one of discs", 110, ost+"/C")

	browse(m, ost+"/A", "1.mp3", "folder.jpg", "notes.txt")
	want("a picture in it", 100)
	focusFile(t, m, "1.mp3")
	want("a song of it", 100)
	browse(m, ost+"/C", "CD1/", "cover.jpg")
	want("a disc", 110, ost+"/C/CD1", ost+"/C")

	browse(m, show, "Season 2/", "OST/", "Extras/", "1.mkv")
	want("a season", animeWide)
	focusFile(t, m, "1.mkv")
	want("an episode", animeWide)
	focusFile(t, m, "Extras")
	want("some folder", animeWide)
	focusFile(t, m, "OST")
	want("where the albums are", animeWide, show+"/OST")
	browse(m, show+"/Blue Sky Single", "Bonus/")
	want("what isn't a part of an album", animeWide)
	browse(m, show+"/OST", "D/")
	want("an album beside episodes", 120, show+"/OST/D")
	browse(m, show+"/Extras", "theme.mp3", "Front.jpg")
	want("songs anywhere", 130, show+"/Extras")

	if e, ok := m.focusedAnime(); !ok || e.ID != 7 {
		t.Errorf("the anime of an album is %+v", e)
	}

	// They are kept for the next time, and only what is of an album is.
	was := cloud.Reads.Load()
	m.cover.items, m.cover.lru = make(map[string]*coverItem), nil
	browse(m, ost, "A/", "B/", "C/")
	want("later", 100)
	if cloud.Reads.Load() != was {
		t.Error("it was fetched again")
	}
	m.client = nil
	focusFile(t, m, "C")
	want("without a session", animeWide)
}

// Going on to another item gives up a search, which begins anew when one comes
// back. What fails is tried again after a while.
func TestSearchForAnAlbumsCover(t *testing.T) {
	m := albumCoverModel(t, 120, 40)
	m.tab, m.client = TabBrowser, anitsutest.Serve(t, nil).Client
	pic := square(t, 100)
	var ctx context.Context
	fail := error(nil)
	m.coverFetch = func(c context.Context, ref coverRef, all [][]catalog.Entry) ([]byte, string, error) {
		if ref.album == nil {
			return fetchCoverData(c, ref, all)
		}
		ctx = c
		if c.Err() != nil {
			return nil, "", c.Err()
		}
		return pic, "", fail
	}
	browse(m, "OSTs/Animes/S/Show", "A/", "B/")
	m.syncCover()
	first := m.cover.want.key
	load := m.onCoverDebounce(msgCoverDebounce{key: first})
	focusFile(t, m, "B")
	m.syncCover()
	if m.onCoverDebounce(msgCoverDebounce{key: first}) != nil {
		t.Error("looks for what isn't in focus")
	}
	focusFile(t, m, "A") // back before the search has ended
	m.syncCover()
	_, again := m.Update(load())
	if ctx == nil || ctx.Err() == nil {
		t.Fatal("the search wasn't given up")
	}
	if again == nil {
		t.Error("it doesn't begin anew")
	}
	if m.cover.want.key != first || len(m.cover.bare) != 0 {
		t.Fatalf("wants %q, without a picture: %v", m.cover.want.key, m.cover.bare)
	}
	findCovers(t, m)
	if drawn(m) != 100 {
		t.Errorf("%d wide after coming back", drawn(m))
	}

	for name, c := range map[string]struct {
		err  error
		data []byte
		soon bool
	}{
		"the network is gone": {errors.New("no network"), nil, true},
		"it has none":         {errNoCover, nil, false},
		"it can't be read":    {nil, []byte("\xff\xd8\xff no picture"), true},
	} {
		m.cover.bare = nil
		pic, fail = c.data, c.err
		focusFile(t, m, "B")
		findCovers(t, m)
		if drawn(m) != animeWide {
			t.Errorf("%s: %d wide", name, drawn(m))
		}
		if len(m.cover.bare) != 1 {
			t.Fatalf("%s: %v", name, m.cover.bare)
		}
		for key, until := range m.cover.bare {
			if in := time.Until(until); (in < 5*time.Minute) != c.soon {
				t.Errorf("%s: looked for again in %v", name, in)
			}
			m.cover.bare[key] = time.Now()
		}
		pic, fail = square(t, 90), nil
		findCovers(t, m)
		if drawn(m) != 90 {
			t.Errorf("%s: %d wide once it is there", name, drawn(m))
		}
		delete(m.cover.items, "album:cloud:OSTs/Animes/S/Show/B")
	}
}

// What goes wrong is told as it is: only what has no picture is without one.
func TestFetchAlbumCover(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	broken := errors.New("no network")
	ctx, cancel := context.WithCancel(t.Context())
	for _, c := range []struct {
		pic       []byte
		err, want error
	}{{nil, broken, broken}, {nil, nil, errNoCover}, {[]byte("text"), nil, errNoCover}, {square(t, 100), nil, nil}} {
		ref := coverRef{key: "album:x", album: &albumCover{find: func(context.Context) ([]byte, error) { return c.pic, c.err }}}
		if pic, err := fetchAlbumCover(ctx, ref); err != c.want || (pic != nil) != (err == nil) {
			t.Errorf("%d bytes and %v became %d bytes and %v", len(c.pic), c.err, len(pic), err)
		}
	}
	cancel()
	ref := coverRef{key: "album:y", album: &albumCover{find: func(context.Context) ([]byte, error) { return nil, broken }}}
	if _, err := fetchAlbumCover(ctx, ref); !errors.Is(err, context.Canceled) {
		t.Errorf("given up: %v", err)
	}
}

func box(t *testing.T, files ...string) *archive.ArchiveIndex {
	t.Helper()
	p := filepath.Join(t.TempDir(), "Show.tar.enc")
	var buf bytes.Buffer
	ew, err := crypto.NewEncryptWriter(&buf, "pw")
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(ew)
	for i, name := range files {
		data := []byte("ID3")
		if fileIcon(name, false) == glyphImage {
			data = square(t, 100+i)
			if strings.Contains(name, "wide") {
				data = testCoverPNG(t, 130, 100, color.RGBA{0, 0, 200, 255})
			}
		}
		if err := errors.Join(tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg, Format: tar.FormatPAX})); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), ew.Close(), os.WriteFile(p, buf.Bytes(), 0o600)); err != nil {
		t.Fatal(err)
	}
	idx, err := archive.Peek(t.Context(), p, archive.PeekOptions{Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func peekInto(m *Model, idx *archive.ArchiveIndex, dir string) {
	m.modal, m.peekName, m.peekTarget, m.peekIndex, m.remotePass = ModalRemotePeek, path.Base(idx.Target), idx.Target, idx, "pw"
	m.peekCurDir, m.peekCur = dir, 0
	m.rebuildPeekRows()
}

// The window with the contents of a container shows the cover of the album in
// focus over the list, which stays where it is.
func TestAlbumsOfAContainerShowTheirOwnCover(t *testing.T) {
	m := albumCoverModel(t, 42, 37)
	m.tab = TabRemote
	idx := box(t,
		"Show/1.mkv", "Show/cover.jpg", // the anime's
		"Show/OST/A/1.mp3", "Show/OST/A/2.mp3", "Show/OST/A/folder.jpg",
		"Show/OST/B with a name that takes more than one line/1.flac",
		"Show/OST/C/CD1/1.mp3", "Show/OST/C/CD2/1.mp3", "Show/OST/C/cover.png",
		"Show/OST/D is wide and long, so long that its name goes on beside all of its cover and also under, where the cover endeth at last/1.mp3",
		"Show/OST/D is wide and long, so long that its name goes on beside all of its cover and also under, where the cover endeth at last/front.jpg",
		"Show/OST/Notes/a.txt")
	pics := func() (n int) {
		for _, l := range strings.Split(ansi.Strip(m.View()), "\n") {
			if strings.Contains(l, "▀▀▀") {
				n++
			}
		}
		return n
	}
	listAt := func() int { // in the window, whose height is that of what it has
		lines := strings.Split(ansi.Strip(m.View()), "\n")
		at := func(what string) int {
			return slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, what) })
		}
		return at(" arq ·") - at("Espiar: ")
	}

	for _, dir := range []string{"", "Show"} { // no album in sight: nothing takes the room of the list
		peekInto(m, idx, dir)
		if m.syncCover(); m.cover.want.key != "" || pics() != 0 {
			t.Errorf("in %q: a cover is looked for: %q", dir, m.cover.want.key)
		}
	}

	peekInto(m, idx, "Show/OST")
	m.syncCover()
	if !m.cover.want.album.there || !strings.Contains(ansi.Strip(m.View()), "2 músicas") {
		t.Errorf("the first album: %+v\n%s", m.cover.want.album, ansi.Strip(m.View()))
	}
	where := listAt()
	if where < coverCardMinRows {
		t.Errorf("no room for a cover: the list is at %d", where)
	}
	for i, want := range []int{104, animeWide, 108, 130, animeWide} {
		m.peekCur = i
		if m.syncCover(); i == 2 && drawn(m) != 0 {
			t.Errorf("a cover of %d is shown while the one that is there comes", drawn(m))
		}
		findCovers(t, m)
		if drawn(m) != want {
			t.Errorf("%s: %d wide, not %d", m.peekRows[i].Label, drawn(m), want)
		}
		if n := pics(); n < coverCardMinRows-2 {
			t.Errorf("%s: only %d lines of it are drawn", m.peekRows[i].Label, n)
		}
		if listAt() != where {
			t.Errorf("%s: the list went from %d to %d", m.peekRows[i].Label, where, listAt())
		}
		assertFits(t, m.View(), 42, 37, m.peekRows[i].Label)
	}

	m.peekCur = 3 // whose name goes on in line, under its cover too
	card := ansi.Strip(strings.Join(m.peekCard(33, 38), "\n"))
	first, last := strings.Index(card, "D is"), strings.LastIndex(card, "\n")
	if lines := strings.Split(card, "\n"); first < 0 || last < 0 || !slices.ContainsFunc(lines, func(l string) bool {
		return strings.HasPrefix(l, "     ") && ansi.StringWidth(l) > 0 && strings.TrimSpace(l) != "" && ansi.StringWidth(l)-ansi.StringWidth(strings.TrimLeft(l, " ")) == ansi.StringWidth(card[:first])
	}) {
		t.Errorf("the name isn't in line:\n%s", card)
	}
	m.cover.backdrop = true
	if title, _, _ := m.focusedItemDetails(); strings.HasPrefix(title, "D is") {
		t.Error("what is behind the window tells of the album")
	}
	m.cover.backdrop = false

	peekInto(m, idx, "Show/OST/C")
	for i := range 3 { // two discs, and the picture
		m.peekCur = i
		if findCovers(t, m); drawn(m) != 108 {
			t.Errorf("%s: %d wide", m.peekRows[i].Label, drawn(m))
		}
	}
	peekInto(m, idx, "Show/OST/A")
	if findCovers(t, m); drawn(m) != 104 || !strings.Contains(ansi.Strip(m.View()), "2 músicas") {
		t.Errorf("a song: %d wide\n%s", drawn(m), ansi.Strip(m.View()))
	}

	// V shows it larger, walks through the list and goes back to it.
	m.peekFilter = "mp3"
	m.rebuildPeekRows()
	keys(m, "V", "down", "down")
	if !strings.Contains(ansi.Strip(m.View()), "Show/OST/C/CD1/1.mp3") {
		t.Errorf("it isn't told what is shown:\n%s", ansi.Strip(m.View()))
	}
	if m.modal != ModalCover || m.peekCur != 2 {
		t.Fatalf("window %d, row %d", m.modal, m.peekCur)
	}
	if findCovers(t, m); drawn(m) != 108 || !strings.Contains(ansi.Strip(m.View()), "3/5") {
		t.Errorf("%d wide\n%s", drawn(m), ansi.Strip(m.View()))
	}
	if m.Update(tea.KeyMsg{Type: tea.KeyEsc}); m.modal != ModalRemotePeek || m.peekFilter != "mp3" || m.peekCur != 2 {
		t.Errorf("back in window %d, row %d, looking for %q", m.modal, m.peekCur, m.peekFilter)
	}
	if m.Update(tea.KeyMsg{Type: tea.KeyEsc}); m.peekFilter != "" {
		t.Error("Esc doesn't take back the filter")
	}

	// With the keyboard of a phone open there is no room.
	peekInto(m, idx, "Show/OST")
	m.Update(tea.WindowSizeMsg{Width: 42, Height: 21})
	if m.cover.want.key != "" || pics() != 0 {
		t.Error("a cover takes the room of the list")
	}
	m.Update(tea.WindowSizeMsg{Width: 42, Height: 37})
	if pics() == 0 {
		t.Error("it doesn't come back")
	}
	m.settings.ShowCovers = false
	if m.syncCover(); m.cover.want.key != "" || listAt() >= where {
		t.Error("covers are off")
	}
	m.settings.ShowCovers = true

	// The container stays open for the next covers, while its window is there.
	was := m.peekBox
	peekInto(m, idx, "Show/OST/A")
	if was == nil || m.peekBox != was {
		t.Error("it is opened again for each folder")
	}
	peekInto(m, box(t, "Show/OST/A/1.mp3"), "Show/OST/A")
	if m.peekBox == nil || m.peekBox == was {
		t.Error("another container has the covers of the first")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.modal != ModalNone || m.peekBox != nil {
		t.Errorf("window %d: the container stays open", m.modal)
	}
	peekInto(m, idx, "Show/OST")
	if m.peekBox == nil {
		t.Error("it isn't opened when one comes back")
	}

	// A torrent isn't joined for this.
	m.peekIsTorrent = true
	m.rebuildPeekRows()
	keys(m, "V")
	if m.syncCover(); m.cover.want.key != "" || m.modal != ModalRemotePeek {
		t.Error("a torrent is asked for a cover")
	}
}

// Which folders of a container are albums.
func TestFindPeekAlbums(t *testing.T) {
	m := albumCoverModel(t, 42, 37)
	idx := &archive.ArchiveIndex{Target: "x:Show.tar.enc"}
	for _, p := range []string{
		"Show/1.mkv", "Show/cover.jpg", "Show/theme.mp3", "Show/Extras/poster.jpg", "Show/Extras/NCOP.mkv",
		"Show/OST/A/1.mp3", "Show/OST/A/Scans/1.jpg", "Show/OST/A/Text/a.txt",
		"Show/OST/B/CD 1/1.flac", "Show/OST/B/folder.jpg",
		"Show/OST/C/1.mp3", "Show/OST/C/PV.mkv",
		"Show/OST/D/CD 2/1.mp3", "Show/OST/D/CD 1/1.mp3", "Show/OST/D/CD 1/folder.jpg",
		"Loose/cover.jpg", "Loose/1.mkv", "Loose/Songs/1.mp3",
		"Show/Pictures/1.jpg", "root.mp3",
	} {
		idx.Entries = append(idx.Entries, crypto.TarEntryMeta{Path: p, Size: 1})
	}
	peekInto(m, idx, "")
	want := map[string]peekAlbum{
		"Show/OST/A": {1, false}, "Show/OST/A/Scans": {0, true},
		"Show/OST/B": {0, true}, "Show/OST/B/CD 1": {1, false},
		"Show/OST/D": {0, false}, "Show/OST/D/CD 1": {1, true}, "Show/OST/D/CD 2": {1, false},
		"Show/OST/C": {1, false}, "Loose/Songs": {1, false},
	}
	for dir, a := range want {
		if got, ok := m.peekAlbums[dir]; !ok || got != a {
			t.Errorf("%s: %+v, not %+v", dir, m.peekAlbums[dir], a)
		}
	}
	for dir := range m.peekAlbums {
		if _, ok := want[dir]; !ok {
			t.Errorf("%s is taken for an album", dir)
		}
	}
	idx = &archive.ArchiveIndex{Target: "x:Other.tar.enc", Entries: []crypto.TarEntryMeta{{Path: "Other/1.mkv", Size: 1}}}
	if peekInto(m, idx, ""); len(m.peekAlbums) != 0 || m.peekHasAlbums {
		t.Errorf("another container has %v", m.peekAlbums)
	}
}

// A folder of a remote is an album like one of the cloud.
func TestAlbumsOfARemoteShowTheirOwnCover(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone não está instalado")
	}
	m := albumCoverModel(t, 120, 40)
	home := t.TempDir()
	for rel, data := range map[string][]byte{"A/1.mp3": []byte("ID3"), "A/folder.jpg": square(t, 100), "B/1.mp3": []byte("ID3")} {
		p := filepath.Join(home, "Letra S", "Show", "OST", filepath.FromSlash(rel))
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, data, 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	m.tab, m.settings.DefaultRemote = TabRemote, ":local:"+home
	ost := ":local:" + home + "/Letra S/Show/OST"
	for _, c := range []struct {
		name string
		dir  bool
		want int
	}{{"A", true, 100}, {"A/1.mp3", false, 100}, {"B", true, animeWide}} {
		m.remoteEntries = []archive.RemoteEntry{{Name: path.Base(c.name), RemotePath: ost + "/" + c.name, IsDir: c.dir}}
		m.filterRemoteEntries()
		m.remoteCur = 0
		if findCovers(t, m); drawn(m) != c.want {
			t.Errorf("%s: %d wide, not %d", c.name, drawn(m), c.want)
		}
	}
}

// The room of an album's cover is square while it comes.
func TestPlaceOfAnAlbumsCover(t *testing.T) {
	m := albumCoverModel(t, 42, 37)
	idx := box(t, "Show/OST/A/1.mp3", "Show/OST/A/folder.jpg")
	peekInto(m, idx, "Show/OST/A")
	m.syncCover()
	_, cols, rows, ok := m.coverBlock(m.shownCoverRef(), 30, 8)
	if w, h := termimg.FitCells(100, 100, 30, 8, m.cover.aspect); !ok || cols != w || rows != h {
		t.Errorf("%v: %dx%d, not %dx%d", ok, cols, rows, w, h)
	}
	findCovers(t, m)
	if pic := albums.Kept(m.cover.want.key); !bytes.Equal(pic, square(t, 101)) {
		t.Errorf("%d bytes are kept", len(pic))
	}
}
