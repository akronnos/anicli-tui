package tui

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/albums/albumstest"
	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/config"
	"anicli-tui/internal/library"
	"anicli-tui/internal/player"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// testLibrary has the library of m listen on this device only, on a port of
// its own.
func testLibrary(t *testing.T, m *Model) {
	t.Helper()
	m.libraryBind, m.settings.LibraryPort = "local", freePort(t)
	m.playLANAddrs = func() []player.ShareAddr {
		return []player.ShareAddr{{IP: "192.0.2.10", Iface: "eth0"}, {IP: "198.51.100.7", Iface: "tailscale0"}}
	}
}

func libraryPage(t *testing.T, m *Model, p, password string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%s%s", libraryPortLabel(m.settings.LibraryPort), p), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(library.User, password)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestLibraryWindow(t *testing.T) {
	m := muxTestModel(t, 42, 44)
	testLibrary(t, m)
	keys(m, "B")
	if m.modal != ModalLibrary || !strings.Contains(screen(m), "Turn on") {
		t.Fatalf("B:\n%s", screen(m))
	}
	keys(m, "y")
	if !m.statusIsErr {
		t.Error("y with the library off should say so")
	}
	keys(m, "enter")
	pass := m.settings.LibraryPassword
	view := screen(m)
	for _, want := range []string{"On", "127.0.0.1", fmt.Sprint(m.settings.LibraryPort), library.User, "SMB", library.Share, pass} {
		if want == "" || !strings.Contains(view, want) {
			t.Errorf("no %q in\n%s", want, view)
		}
	}
	if saved, err := config.Load(); err != nil || saved.LibraryPassword != pass {
		t.Errorf("saved password %q, %v", saved.LibraryPassword, err)
	}
	if code, _ := libraryPage(t, m, "/", pass); code != http.StatusOK {
		t.Errorf("GET / = %d", code)
	}

	// It shows what the settings say now, not when it was turned on.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "new.mkv"), []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.applySettingEdit("download_dir", dir); err != nil {
		t.Fatal(err)
	}
	m.Update(msgToast{text: "x"})
	if code, body := libraryPage(t, m, "/Downloads/", pass); code != http.StatusOK || !strings.Contains(body, "new.mkv") {
		t.Errorf("downloads = %d %s", code, body)
	}

	keys(m, "n", "y") // a new password
	if m.settings.LibraryPassword == pass || m.modal != ModalLibrary {
		t.Fatalf("password %q, modal %v", m.settings.LibraryPassword, m.modal)
	}
	if code, _ := libraryPage(t, m, "/", pass); code != http.StatusUnauthorized {
		t.Errorf("old password = %d", code)
	}
	if code, _ := libraryPage(t, m, "/", m.settings.LibraryPassword); code != http.StatusOK {
		t.Errorf("new password = %d", code)
	}

	keys(m, "esc")
	if m.modal != ModalNone || m.library.srv == nil {
		t.Error("Esc should leave the library on")
	}
	keys(m, "B", "enter")
	if m.library.srv != nil {
		t.Error("still on")
	}
	if code, _ := libraryPage(t, m, "/", m.settings.LibraryPassword); code != 0 {
		t.Errorf("answers after it was turned off: %d", code)
	}
}

func TestLibraryStartsWithTheApp(t *testing.T) {
	m := muxTestModel(t, 42, 44)
	testLibrary(t, m)
	keys(m, "B", "a")
	if saved, err := config.Load(); err != nil || !saved.LibraryEnabled {
		t.Fatalf("saved %v, %v", saved.LibraryEnabled, err)
	}
	m.Init()
	if m.library.srv == nil {
		t.Fatalf("off: %s", m.library.err)
	}

	// A second window of the app finds the port taken, and says so.
	other := muxTestModel(t, 42, 44)
	other.libraryBind, other.settings.LibraryPort, other.settings.LibraryEnabled = "local", m.settings.LibraryPort, true
	other.Init()
	if other.library.srv != nil || !other.statusIsErr || !strings.Contains(other.statusMsg, "is taken") {
		t.Errorf("toast %q", other.statusMsg)
	}
	keys(other, "B")
	if !strings.Contains(screen(other), "is taken") {
		t.Errorf("window:\n%s", screen(other))
	}
}

// Songs go to players with their cover inside, unless the setting says
// otherwise. Who listens to the library isn't cut for that.
func TestSongCoversSetting(t *testing.T) {
	m := muxTestModel(t, 42, 44)
	testLibrary(t, m)
	song := append(albumstest.MP3("TIT2", "Title"), make([]byte, 32<<20)...) // more than fits on the way
	name := filepath.Join(m.settings.DownloadDir, "01.mp3")
	if err := errors.Join(os.MkdirAll(m.settings.DownloadDir, 0o755), os.WriteFile(name, song, 0o644)); err != nil {
		t.Fatal(err)
	}
	ask := func(method, u string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth(library.User, m.settings.LibraryPassword)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}
	inLibrary := func() string {
		return fmt.Sprintf("http://127.0.0.1:%d/Downloads/01.mp3", m.settings.LibraryPort)
	}
	want := func(when string, library, played int) {
		t.Helper()
		if got := ask(http.MethodHead, inLibrary()).ContentLength; got != int64(len(song)+library) {
			t.Errorf("%s: %d bytes more in the library, not %d", when, got-int64(len(song)), library)
		}
		ready := readyFrom(t, m.startPlay(playRequest{targets: []string{"local:" + name}}))
		if ready.err != nil {
			t.Fatal(ready.err)
		}
		defer ready.sess.Close()
		if got := ask(http.MethodHead, ready.sess.ItemURL(0)).ContentLength; got != int64(len(song)+played) {
			t.Errorf("%s: %d bytes more with P, not %d", when, got-int64(len(song)), played)
		}
	}
	toggle := func(says string) {
		t.Helper()
		m.tab = TabSettings
		m.cfgCur = slices.IndexFunc(m.configRows(), func(r cfgRow) bool { return r.key == "song_covers" })
		on := !m.settings.SongCovers
		m.handleSettingsKey("enter")
		if s, err := config.Load(); err != nil || s.SongCovers != on || m.settings.SongCovers != on || !strings.Contains(m.statusMsg, says) {
			t.Errorf("saved %v, now %v, not %v (%v): %q", s.SongCovers, m.settings.SongCovers, on, err, m.statusMsg)
		}
	}
	if !m.startLibrary() {
		t.Fatal(m.library.err)
	}
	want("at first", albums.Room, albums.Room)
	toggle("as they are (from the next P on)")
	want("off", 0, 0)
	listening := ask(http.MethodGet, inLibrary())
	toggle("with the album's cover (from the next P on, and once the library is turned on again)")
	want("while someone listens", 0, albums.Room)
	if n, err := io.Copy(io.Discard, listening.Body); err != nil || n != int64(len(song)) {
		t.Errorf("who listened got %d bytes, %v", n, err)
	}
	waitUntil(t, "nobody listens", func() bool { return m.library.srv.Stats().Active == 0 })
	m.toggleLibrary()
	m.toggleLibrary()
	want("on again", albums.Room, albums.Room)
}

func TestLibraryPortSetting(t *testing.T) {
	m := muxTestModel(t, 42, 44)
	testLibrary(t, m)
	if !m.startLibrary() {
		t.Fatal(m.library.err)
	}
	old, next := m.settings.LibraryPort, freePort(t)
	for _, bad := range []string{"abc", "70000", "-1", "80x"} {
		if err := m.applySettingEdit("library_port", bad); err == nil {
			t.Errorf("took %q", bad)
		}
	}
	if err := m.applySettingEdit("library_port", fmt.Sprint(next)); err != nil {
		t.Fatal(err)
	}
	if code, body := libraryPage(t, m, "/", m.settings.LibraryPassword); code != http.StatusOK {
		t.Errorf("on the new port: %d %s", code, body)
	}

	if m.library.srv.Port() == fmt.Sprint(old) {
		t.Error("still on the old port")
	}
	// The old port is free now, unless another program was given it already,
	// which makes it just as busy.
	if busy, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", old)); err == nil {
		defer busy.Close()
	}
	if err := m.applySettingEdit("library_port", fmt.Sprint(old)); err == nil {
		t.Error("took a port in use")
	}
	if m.settings.LibraryPort != next || m.library.srv == nil {
		t.Errorf("port %d, on %v: want the one that worked", m.settings.LibraryPort, m.library.srv != nil)
	}
}

func TestLibraryAddressFollowsTheChosenIP(t *testing.T) {
	m := muxTestModel(t, 42, 44)
	testLibrary(t, m)
	m.libraryBind = "" // every address
	keys(m, "B", "enter")
	if m.library.srv == nil || !strings.Contains(screen(m), "192.0.2.10") {
		t.Fatalf("%s\n%s", m.library.err, screen(m))
	}
	keys(m, "i")
	if view := screen(m); m.library.srv.Host() != "198.51.100.7" || !strings.Contains(view, "198.51.100.7") || strings.Contains(view, "192.0.2.10") {
		t.Errorf("after i:\n%s", view)
	}
	if m.settings.PlayerShareIface != "tailscale0" {
		t.Errorf("saved interface %q", m.settings.PlayerShareIface)
	}
}

// The cover of the album that P begins with is looked for as the window opens, and
// that of another once the cursor is there.
func TestPlayLooksForCoversAhead(t *testing.T) {
	m := muxTestModel(t, 42, 37)
	var pic bytes.Buffer
	if err := jpeg.Encode(&pic, image.NewGray(image.Rect(0, 0, 200, 200)), nil); err != nil {
		t.Fatal(err)
	}
	files := make(map[string][]byte)
	for _, a := range []string{"A", "B", "C", "D"} {
		files["Show/OST/"+a+"/1.mp3"] = append(albumstest.MP3("TIT2", "Title"), make([]byte, 90_000)...)
		files["Show/OST/"+a+"/cover.jpg"] = pic.Bytes()
	}
	cloud := anitsutest.Serve(t, files)
	m.client, m.loggedIn = cloud.Client, true
	m.playLauncher = func(string) (player.Launcher, error) { return player.Launcher{Name: "none"}, nil }
	want := func(albums ...string) {
		t.Helper()
		var all []string
		for _, a := range albums {
			all = append(all, "Show/OST/"+a+"/1.mp3", "Show/OST/"+a+"/cover.jpg")
		}
		for start := time.Now(); !slices.Equal(cloud.Read(), all); time.Sleep(5 * time.Millisecond) {
			if time.Since(start) > 5*time.Second {
				t.Fatalf("read %q, not %q", cloud.Read(), all)
			}
		}
	}
	m.Update(readyFrom(t, m.startPlay(playRequest{targets: []string{"Show/OST"}, focus: "Show/OST/B/1.mp3"})))
	if m.play.sess == nil || m.play.cur != 1 {
		t.Fatalf("no session, or it begins with item %d: %s", m.play.cur, m.play.err)
	}
	t.Cleanup(m.play.sess.Close)
	m.modal = ModalPlay
	want("B")
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	want("B", "C")
	m.Update(tea.KeyMsg{Type: tea.KeyHome})
	want("A", "B", "C")
	m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	want("A", "B", "C", "D")
	for i, k := range []tea.KeyMsg{{Type: tea.KeyDown}, {Type: tea.KeyUp}, {Type: tea.KeyPgUp}, {Type: tea.KeyUp}, {Type: tea.KeyEnd}} {
		if m.Update(k); m.play.cur != []int{3, 2, 0, 0, 3}[i] {
			t.Errorf("after %s the cursor is on %d", k, m.play.cur)
		}
	}
	for i, b := range []tea.MouseButton{tea.MouseButtonWheelUp, tea.MouseButtonWheelUp, tea.MouseButtonWheelDown} {
		_ = m.View()
		if m.Update(tea.MouseMsg{Button: b, Action: tea.MouseActionPress}); m.play.cur != []int{2, 1, 2}[i] {
			t.Errorf("the wheel leads to %d", m.play.cur)
		}
	}
}
