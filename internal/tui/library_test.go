package tui

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	if m.modal != ModalLibrary || !strings.Contains(screen(m), "Ligar") {
		t.Fatalf("B:\n%s", screen(m))
	}
	keys(m, "y")
	if !m.statusIsErr {
		t.Error("y with the library off should say so")
	}
	keys(m, "enter")
	pass := m.settings.LibraryPassword
	view := screen(m)
	for _, want := range []string{"Ligada", "127.0.0.1", fmt.Sprint(m.settings.LibraryPort), library.User, "SMB", library.Share, pass} {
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
	if err := os.WriteFile(filepath.Join(dir, "novo.mkv"), []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.applySettingEdit("download_dir", dir); err != nil {
		t.Fatal(err)
	}
	m.Update(msgToast{text: "x"})
	if code, body := libraryPage(t, m, "/Baixados/", pass); code != http.StatusOK || !strings.Contains(body, "novo.mkv") {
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
	if other.library.srv != nil || !other.statusIsErr || !strings.Contains(other.statusMsg, "já está em uso") {
		t.Errorf("toast %q", other.statusMsg)
	}
	keys(other, "B")
	if !strings.Contains(screen(other), "já está em uso") {
		t.Errorf("window:\n%s", screen(other))
	}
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
