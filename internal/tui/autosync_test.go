package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/appsync"
	"anicli-tui/internal/config"
	"anicli-tui/internal/watch"
)

// devices sync by themselves through a folder.
type devices struct {
	t      *testing.T
	folder string
}

func (d *devices) on(dev string) {
	d.t.Helper()
	d.t.Setenv("ANICLI_CONFIG_DIR", filepath.Join(dev, "config"))
	d.t.Setenv("ANICLI_DATA_DIR", filepath.Join(dev, "data"))
}

func (d *devices) add() string {
	d.t.Helper()
	dev := d.t.TempDir()
	d.on(dev)
	d.t.Setenv("ANICLI_PASSWORD", "")
	c := config.DefaultSettings()
	c.SyncRemote, c.DefaultPassword, c.DownloadDir = d.folder, "segredo", filepath.Join(dev, "Downloads")
	if err := config.Save(c); err != nil {
		d.t.Fatal(err)
	}
	if _, err := appsync.Run(d.t.Context(), appsync.DefaultOptions()); err != nil {
		d.t.Fatal(err)
	}
	return dev
}

// open opens aniCLI on the device that is on, which was synced ago.
func (d *devices) open(ago time.Duration) *Model {
	d.t.Helper()
	raw, err := os.ReadFile(config.SyncStatePath())
	var st map[string]any
	if err != nil || json.Unmarshal(raw, &st) != nil {
		d.t.Fatalf("%s, %v", raw, err)
	}
	st["last_sync_at"] = time.Now().Add(-ago)
	if raw, err = json.Marshal(st); err != nil {
		d.t.Fatal(err)
	}
	if err := os.WriteFile(config.SyncStatePath(), raw, 0o600); err != nil {
		d.t.Fatal(err)
	}
	m := NewModel(d.t.Context())
	m.authLoading, m.loggedIn = false, true
	m.Update(tea.WindowSizeMsg{Width: 42, Height: 37})
	d.t.Cleanup(func() { m.shutdown(5 * time.Second) })
	return m
}

func (d *devices) write(name, text string) {
	d.t.Helper()
	if err := config.WriteFileSecure(filepath.Join(config.ListsDir(), name+".txt"), []byte(text)); err != nil {
		d.t.Fatal(err)
	}
}

// has tells whether the remote has the list name by now.
func (d *devices) has(name string) bool {
	d.t.Helper()
	raw, err := os.ReadFile(filepath.Join(d.folder, appsync.SyncArchiveFilename))
	if err != nil {
		d.t.Fatal(err)
	}
	b, err := appsync.DecodeBundle(raw, "segredo")
	if err != nil {
		d.t.Fatal(err)
	}
	return b.Lists["lists/"+name+".txt"] != nil
}

// quits runs cmd, and tells whether it closes aniCLI.
func quits(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	switch msg := cmd().(type) {
	case tea.QuitMsg:
		return true
	case tea.BatchMsg:
		return slices.ContainsFunc(msg, quits)
	}
	return false
}

func TestOpeningBringsWhatOtherDevicesChanged(t *testing.T) {
	d := &devices{t: t, folder: t.TempDir()}
	pc, phone := d.add(), d.add()
	d.write("Assistir", "Animes/Letra F/Frieren\n")
	w := watch.Open()
	w.Put(watch.Episode{Anime: "Frieren", Rel: "ep1.mkv", Number: "1", Target: "Animes/Letra F/Frieren/ep1.mkv", Dir: "Animes/Letra F/Frieren", Watched: true, At: time.Now()})
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	c, _ := config.Load()
	c.MuxTag, c.PlayerPort = "phone", 4321
	if err := config.Save(c); err != nil {
		t.Fatal(err)
	}
	if rep, err := appsync.Automatic(t.Context(), appsync.Never); err != nil || !rep.Pushed {
		t.Fatalf("%+v, %v", rep, err)
	}

	d.on(pc)
	m := d.open(time.Hour)
	if v := m.autoSyncLabel(); v != "Sim (último: há 1 h)" {
		t.Errorf("says %q", v)
	}
	now := time.Now()
	cmd := m.autoSyncTick(now)
	if cmd == nil || m.autoSyncTick(now.Add(time.Hour)) != nil {
		t.Fatal("aniCLI is to look once as it opens")
	}
	_, reload := m.Update(cmd())
	if v := screen(m); !strings.Contains(v, "Veio de outro aparelho") {
		t.Errorf("nothing told:\n%s", v)
	}
	m.Update(m.cmdLoadLists()())
	if reload == nil || len(m.savedLists) != 1 || m.settings.MuxTag != "phone" || m.settings.PlayerPort == 4321 || len(m.watchUI.rows) != 1 {
		t.Errorf("the TUI has %d list(s), tag %q, port %d, %d anime being watched", len(m.savedLists), m.settings.MuxTag, m.settings.PlayerPort, len(m.watchUI.rows))
	}
	if v := m.autoSyncLabel(); v != "Sim (último: agora)" {
		t.Errorf("says %q", v)
	}

	// It looks by itself, and notices who uses it.
	m.Update(msgTick{t: now.Add(30 * time.Second), gen: m.tickGen})
	if m.auto.busy {
		t.Error("looks again so soon")
	}
	m.auto.touched = time.Now().Add(-time.Hour)
	if keys(m, "down"); !m.auto.back {
		t.Error("a key isn't noticed")
	}
	m.Update(msgTick{t: now.Add(30 * time.Second), gen: m.tickGen})
	if !m.auto.busy {
		t.Error("someone is back, and it doesn't look")
	}
	m.Update(msgAutoSynced{})

	// It looks again a minute later, and at once when someone is back.
	now = m.auto.next.Add(-time.Minute)
	if m.autoSyncTick(now.Add(59*time.Second)) != nil {
		t.Error("looks too often")
	}
	if cmd = m.autoSyncTick(now.Add(61 * time.Second)); cmd == nil {
		t.Fatal("doesn't look again")
	}
	m.Update(cmd())
	m.touch(now)
	m.touch(now.Add(9 * time.Minute))
	next := m.auto.next
	if m.autoSyncTick(next.Add(-time.Second)) != nil {
		t.Error("nobody was away")
	}
	m.touch(now.Add(20 * time.Minute))
	d.on(phone)
	d.write("Outra", "x\n")
	if rep, err := appsync.Automatic(t.Context(), appsync.Never); err != nil || !rep.Pushed {
		t.Fatalf("%+v, %v", rep, err)
	}
	d.on(pc)
	m.statusMsg = ""
	if cmd = m.autoSyncTick(next.Add(-time.Second)); cmd == nil {
		t.Fatal("someone is back, but it doesn't look")
	}
	if msg := cmd().(msgAutoSynced); msg.err != nil || msg.report != nil {
		t.Errorf("synced again so soon: %+v, %v", msg.report, msg.err)
	}
}

func TestClosingSyncsFirst(t *testing.T) {
	d := &devices{t: t, folder: t.TempDir()}
	d.add()
	m := d.open(0)
	if !quits(keys(m, "q")) || m.modal != ModalNone {
		t.Error("nothing was changed, but it doesn't close at once")
	}

	d.write("a", "x\n")
	m = d.open(0)
	cmd := keys(m, "q")
	if m.modal != ModalLeaving || cmd == nil || d.has("a") {
		t.Fatalf("window %v", m.modal)
	}
	for _, size := range [][2]int{{36, 14}, {42, 21}, {42, 37}, {120, 35}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		v := screen(m)
		for _, want := range []string{"Sincronizando", "Fechar já"} {
			if !strings.Contains(v, want) {
				t.Errorf("%v: no %q:\n%s", size, want, v)
			}
		}
		for l := range strings.Lines(v) {
			if ansi.StringWidth(strings.TrimRight(l, "\n")) > size[0] {
				t.Errorf("%v: too wide: %q", size, l)
			}
		}
	}
	if quits(keys(m, "x")) || quits(keys(m, "down")) {
		t.Error("any key closes it")
	}
	if !quits(cmd) || !d.has("a") {
		t.Error("it is to close once the list was sent")
	}

	for _, key := range []string{"enter", "esc", "q", "ctrl+c"} { // who doesn't want to wait
		d.write("b", key+"\n")
		m = d.open(0)
		keys(m, "ctrl+c")
		if m.modal != ModalLeaving || !quits(keys(m, key)) {
			t.Errorf("%s doesn't close it", key)
		}
	}
	if d.has("b") {
		t.Error("sent anyway")
	}

	// A sync that is under way may be the one that sends it.
	m = d.open(0)
	cmd = m.autoSyncTick(time.Now())
	if quits(keys(m, "q")) || m.modal != ModalLeaving {
		t.Error("doesn't wait for the sync that is under way")
	}
	msg := cmd()
	if !d.has("b") {
		t.Error("the sync that was under way didn't send it")
	}
	d.write("meanwhile", "x\n")
	_, last := m.Update(msg)
	if !quits(last) || !d.has("meanwhile") {
		t.Error("the last sync didn't send what came after that one")
	}

	// No wait when it is known not to work, nor for one that only looks what
	// others changed.
	d.write("c", "x\n")
	if err := os.WriteFile(filepath.Join(d.folder, appsync.SyncArchiveFilename), []byte("something else"), 0o600); err != nil {
		t.Fatal(err)
	}
	m = d.open(time.Hour)
	m.Update(m.autoSyncTick(time.Now())())
	if cmd = keys(m, "q"); m.modal == ModalLeaving || !quits(cmd) {
		t.Error("waits for what just failed")
	}
	if err := os.Remove(filepath.Join(config.ListsDir(), "c.txt")); err != nil {
		t.Fatal(err)
	}
	m = d.open(time.Hour)
	if m.autoSyncTick(time.Now()) == nil || !quits(keys(m, "q")) {
		t.Error("waits, though nothing was changed here")
	}
}

// What keeps it from syncing is told once.
func TestAutomaticSyncTroubleIsToldOnce(t *testing.T) {
	d := &devices{t: t, folder: t.TempDir()}
	d.add()
	c, _ := config.Load()
	c.DefaultPassword = "outra"
	if err := config.Save(c); err != nil {
		t.Fatal(err)
	}
	m := d.open(time.Hour)
	m.Update(m.autoSyncTick(time.Now())())
	if !m.statusIsErr || !strings.Contains(m.statusMsg, "Sync automático: senha incorreta") {
		t.Errorf("told %q", m.statusMsg)
	}
	m.statusMsg = ""
	m.auto.looks = appsync.Auto{} // it would wait before the next try
	m.Update(m.autoSyncTick(time.Now().Add(time.Hour))())
	if m.statusMsg != "" {
		t.Errorf("told again: %q", m.statusMsg)
	}

	m.tab = TabSettings
	m.cfgCur = slices.IndexFunc(m.configRows(), func(r cfgRow) bool { return r.key == "auto_sync" })
	m.handleSettingsKey("enter")
	if c, _ := config.Load(); c.AutoSync || m.autoSyncLabel() != "Não" {
		t.Errorf("turned off: %v, %q", c.AutoSync, m.autoSyncLabel())
	}
	m.handleSettingsKey("enter")
	if c, _ := config.Load(); !c.AutoSync || !strings.HasPrefix(m.autoSyncLabel(), "Sim (último: ") {
		t.Errorf("turned on: %v, %q", c.AutoSync, m.autoSyncLabel())
	}
	keys(m, "Y")
	m.openAppSyncModal(false)
	if v := screen(m); !strings.Contains(v, "Automático: Sim (último:") {
		t.Errorf("the sync window doesn't tell:\n%s", v)
	}
}

// Settings that came while the TUI was open aren't undone by its next save.
func TestSettingsFromElsewhereStay(t *testing.T) {
	m := muxTestModel(t, 42, 37)
	if err := m.storeSettings(); err != nil {
		t.Fatal(err)
	}
	c, _ := config.Load()
	c.MuxTag, c.NyaaFilter, c.PlayerFirst = "other", "2", !c.PlayerFirst
	if err := config.Save(c); err != nil {
		t.Fatal(err)
	}
	m.toggleAutoSync()
	m.tab = TabSettings
	m.cfgCur = slices.IndexFunc(m.configRows(), func(r cfgRow) bool { return r.key == "nyaa_base_url" })
	keys(m, "enter")
	m.editSettingIn.SetValue("https://mine.example")
	keys(m, "enter")
	got, _ := config.Load()
	if got.AutoSync == c.AutoSync || got.NyaaBaseURL != "https://mine.example" || got.MuxTag != "other" || got.NyaaFilter != "2" || got.PlayerFirst != c.PlayerFirst {
		t.Errorf("the file has sync %v, site %q, tag %q, filter %q, player first %v", got.AutoSync, got.NyaaBaseURL, got.MuxTag, got.NyaaFilter, got.PlayerFirst)
	}
	if m.settings.NyaaFilter != "2" || m.settings.PlayerFirst != c.PlayerFirst {
		t.Error("the TUI goes on with the old ones")
	}
}

// The window starts with what the last sync by hand left out.
func TestSyncWindowRemembersWhatWasLeftOut(t *testing.T) {
	d := &devices{t: t, folder: t.TempDir()}
	d.add()
	m := d.open(0)
	m.openAppSyncModal(false)
	if !m.syncLists || !m.syncSettings || !m.syncSessions || !m.syncWatched || !m.syncReleases || !m.syncStats {
		t.Error("leaves something out by itself")
	}
	m.syncSessions, m.syncWatched, m.syncReleases, m.syncStats = false, false, false, false
	m.Update(m.startAppSyncCmd("", "segredo")())
	if strings.Contains(m.statusMsg, "sozinho") {
		t.Errorf("it did so before, but says %q", m.statusMsg)
	}
	m.openAppSyncModal(false)
	if !m.syncLists || !m.syncSettings || m.syncSessions || m.syncWatched || m.syncReleases || m.syncStats {
		t.Error("forgot what was left out")
	}
}

// The first sync by hand says that the next ones happen by themselves.
func TestFirstSyncByHandStartsTheOthers(t *testing.T) {
	d := &devices{t: t, folder: t.TempDir()}
	d.on(t.TempDir())
	c := config.DefaultSettings()
	c.SyncRemote, c.DefaultPassword = d.folder, "segredo"
	if err := config.Save(c); err != nil {
		t.Fatal(err)
	}
	m := NewModel(t.Context())
	m.authLoading, m.loggedIn = false, true
	m.Update(tea.WindowSizeMsg{Width: 42, Height: 37})
	t.Cleanup(func() { m.shutdown(5 * time.Second) })
	if v := m.autoSyncLabel(); v != "Sim (começa depois do primeiro sync feito à mão)" {
		t.Errorf("says %q", v)
	}
	if cmd := m.autoSyncTick(time.Now()); cmd().(msgAutoSynced) != (msgAutoSynced{}) {
		t.Error("synced by itself first")
	}
	m.Update(msgAutoSynced{})
	m.openAppSyncModal(false)
	m.Update(m.startAppSyncCmd("", "segredo")())
	if !strings.Contains(m.statusMsg, "Daqui em diante ele acontece sozinho") || m.autoSyncLabel() != "Sim (último: agora)" {
		t.Errorf("says %q and %q", m.statusMsg, m.autoSyncLabel())
	}
}
