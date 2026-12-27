package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/compare"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/releases"
	"anicli-tui/internal/releases/releasestest"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seadex/seadextest"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
)

func seaDexHas(malID int64, group string, n int, tags ...string) seadex.Entry {
	r := seadex.Release{Group: group, Best: true, Tracker: "Nyaa", URL: "https://nyaa.si/view/" + group, Hash: strings.Repeat("ab", 20), Tags: tags}
	for i := range n {
		r.Files = append(r.Files, seadex.File{Name: fmt.Sprintf("[%s] Show - %02d (BD 1080p HEVC FLAC).mkv", group, i+1), Size: 1 << 30})
	}
	return seadex.Entry{AniList: seasonstest.AniList(malID), Releases: []seadex.Release{r}}
}

// poorBackup has K-ON! from DVD and Re:Zero's third season compressed a lot.
func poorBackup() []backup.Container {
	const rz = "Re-Zero kara Hajimeru Isekai Seikatsu/[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season/"
	return []backup.Container{
		backupBox("dropbox:Animes/Letra R/RZ.tar.enc", 14*200<<20, backupEpisodes(rz+"Re Zero S3 - %02d [BD 1080p x265].mkv", 14)...),
		backupBox("gdrive:Animes/Letra K/KON.tar.enc", 13*300<<20, backupEpisodes("K-ON!/K-ON! - %02d [DVD 480p].mkv", 13)...),
	}
}

func upgradesModel(t *testing.T, w, h int, has ...seadex.Entry) (*Model, *seadextest.Server) {
	t.Helper()
	m := backupModel(t, w, h)
	m.backupScan = func(context.Context, backup.Options) ([]backup.Container, string, error) {
		return poorBackup(), "", nil
	}
	knowsKON(m)
	m.releases.store = releases.New(filepath.Join(t.TempDir(), "releases.json"))
	return m, seadextest.Serve(t, has...)
}

// seaDexLater has SeaDex be asked again about everything.
func seaDexLater(t *testing.T) {
	t.Helper()
	file := filepath.Join(config.CacheDir(), "seadex.json")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]map[string]any{}
	if err := json.Unmarshal(raw, &known); err != nil {
		t.Fatal(err)
	}
	for _, k := range known {
		k["at"] = time.Now().Add(-100 * time.Hour)
	}
	raw, _ = json.Marshal(known)
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// knowsKON puts K-ON! into the catalog and on the user's list.
func knowsKON(m *Model) {
	year, eps := int64(2009), int64(13)
	m.catAll = append(slices.Clone(m.catAll), catalog.Entry{ID: 5, MALID: 5680, Name: "K-ON!", Path: "Animes/Letra K", Title: "K-ON!", Year: &year, Episodes: &eps})
	m.malRaw = append(slices.Clone(m.malRaw), mal.UserAnimeItem{Node: mal.AnimeNode{ID: 5680, Title: "K-ON!", NumEpisodes: 13, MediaType: "tv"}, ListStatus: mal.ListStatus{Status: mal.StatusCompleted, Score: 10}})
	m.rematchMAL()
}

func toUpgrades(m *Model) {
	for m.backup.section != backupUpgrades {
		follow(m, keys(m, "right"))
	}
}

func TestBackupUpgrades(t *testing.T) {
	m, srv := upgradesModel(t, 42, 60, seaDexHas(5680, "koala", 13), seaDexHas(54857, "smol", 16, "Broken"))
	follow(m, keys(m, "D"))
	follow(m, m.backupTick())
	if wantOnScreen(t, m, "Upgrades –"); len(srv.Asked()) != 0 {
		t.Fatal("asked SeaDex for a section that nobody looks at")
	}
	toUpgrades(m)
	if n := len(srv.Asked()); n != 1 || m.isAnimating() {
		t.Fatalf("asked %d times; still turning: %v", n, m.isAnimating())
	}
	wantOnScreen(t, m, "› Upgrades 2", "2 of the 2 seasons in the backup have a clearly better release on SeaDex",
		"› K-ON!", "480p → 1080p · DVD → BD · 300.0 MiB → 1.0 GiB per ep.", "★ koala · 1080p HEVC · 13.0 GiB", "Your score: 10", "gdrive:Animes/Letra K/ KON.tar.enc", "200.0 MiB → 1.0 GiB per ep.")
	if strings.Contains(screen(m), "smol") {
		t.Errorf("only the row in focus says it all:\n%s", screen(m))
	}
	keys(m, "down")
	wantOnScreen(t, m, "› Re:Zero", "★ smol", "something in it is broken", "RZ.tar.enc")

	// What is the same as it was isn't looked for again.
	follow(m, m.backupTick())
	follow(m, keys(m, "right"))
	follow(m, keys(m, "left"))
	if m.backup.ups.busy || len(srv.Asked()) != 0 {
		t.Error("looked for them again")
	}
	// Nothing here is about sending, downloading, marking or deleting.
	for _, k := range []string{"x", "delete", " ", "s", "d"} {
		if follow(m, keys(m, k)); m.modal != ModalBackup || m.backup.section != backupUpgrades || len(m.backup.marked) != 0 {
			t.Fatalf("%q did something: window %d", k, m.modal)
		}
	}

	keys(m, "f")
	if m.modal != ModalNone || m.tab != TabSearch || !strings.Contains(m.gSearchInput.Value(), "3rd Season") {
		t.Errorf("f: window %d, tab %d, %q", m.modal, m.tab, m.gSearchInput.Value())
	}
	follow(m, keys(m, "esc", "D"))
	if m.modal != ModalBackup {
		follow(m, m.openBackup())
	}
	if toUpgrades(m); len(m.backup.ups.found.List) != 2 {
		t.Fatal("they are gone")
	}
	keys(m, "home", "c")
	if m.modal != ModalNone || m.tab != TabRemote || m.remoteDir != "gdrive:Animes/Letra K" {
		t.Errorf("c: window %d, tab %d, folder %q", m.modal, m.tab, m.remoteDir)
	}
}

func TestBackupUpgradesAreCompared(t *testing.T) {
	const mine, theirs = "remote:gdrive:Animes/Letra K/KON.tar.enc|K-ON!", "nyaa:https://nyaa.si/view/koala"
	for _, key := range []string{"enter", "F"} {
		m, _ := upgradesModel(t, 42, 60, seaDexHas(5680, "koala", 13))
		var read []string
		m.compareRead = func(_ context.Context, target string, _ compare.Options) compare.Source {
			read = append(read, target)
			return compare.Source{Target: target, Err: "it took too long"}
		}
		follow(m, m.openBackup())
		toUpgrades(m)
		settle(m, keys(m, key))
		if m.modal != ModalCompare || !slices.Equal(read, []string{mine, theirs}) {
			t.Fatalf("%s: window %d, read %q", key, m.modal, read)
		}
		wantOnScreen(t, m, "[koala] K-ON!")
	}
}

func TestBackupUpgradesWithoutSeaDex(t *testing.T) {
	m, srv := upgradesModel(t, 42, 60, seaDexHas(5680, "koala", 13))
	srv.Fail(true)
	follow(m, keys(m, "D"))
	toUpgrades(m)
	wantOnScreen(t, m, "Upgrades –", "! Couldn't look for better releases: SeaDex: HTTP 502")
	if strings.Contains(screen(m), "Nothing in the backup") {
		t.Errorf("says that nothing is there:\n%s", screen(m))
	}
	srv.Asked()
	for range 3 {
		follow(m, m.backupTick())
	}
	if n := len(srv.Asked()); n != 0 {
		t.Errorf("asked it %d more times by itself", n)
	}
	srv.Fail(false)
	follow(m, keys(m, "r"))
	wantOnScreen(t, m, "Upgrades 1", "★ koala")
	if strings.Contains(screen(m), "Couldn't look") {
		t.Errorf("the error stays:\n%s", screen(m))
	}

	// What was found stays when it can't be asked again, and it says so, also
	// after the backup was read once more.
	srv.Fail(true)
	follow(m, keys(m, "r"))
	follow(m, m.backupTick())
	wantOnScreen(t, m, "Upgrades 1", "★ koala", "! Couldn't look for better releases")
	srv.Asked()
	srv.Fail(false)
	follow(m, keys(m, "r"))
	if n := len(srv.Asked()); n == 0 || strings.Contains(screen(m), "Couldn't look") {
		t.Errorf("asked %d times:\n%s", n, screen(m))
	}
	// Not even with nothing kept from before do those on screen go.
	was := seasons.APIURL
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	srv.Fail(true)
	m.backup.ups.of = nil
	follow(m, m.backupTick())
	wantOnScreen(t, m, "Upgrades 1", "★ koala", "! Couldn't look for better releases")
	// Both sites may be away, which is still one line.
	m.handleUpgrades(msgUpgrades{of: m.backup.marks, err: errors.Join(errors.New("AniList: away"), errors.New("SeaDex: away"))})
	if e := m.backup.ups.err; !strings.HasSuffix(e, ": AniList: away · SeaDex: away") {
		t.Errorf("both are away: %q", e)
	}
	seasons.APIURL = "http://127.0.0.1:1"
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	m.backup.ups = upgradesState{}
	follow(m, m.backupTick())
	if e := m.backup.ups.err; !strings.Contains(e, "AniList") {
		t.Errorf("AniList is away: %q", e)
	}
	seasons.APIURL = was
	srv.Fail(false)
	follow(m, keys(m, "r"))
	wantOnScreen(t, m, "Upgrades 1")
	srv.Asked()
	// In another section r only reads the backup.
	follow(m, keys(m, "left"))
	follow(m, keys(m, "r"))
	follow(m, keys(m, "right"))
	if n := len(srv.Asked()); n != 0 {
		t.Errorf("asked it %d times for what is known", n)
	}
}

func TestBackupUpgradesWhileTheyAreLookedFor(t *testing.T) {
	m, _ := upgradesModel(t, 42, 37)
	follow(m, keys(m, "D"))
	m.backup.section = backupUpgrades
	cmd := m.backupTick()
	if cmd == nil || m.backupTick() != nil || !m.isAnimating() {
		t.Fatal("asks once, and shows it")
	}
	wantOnScreen(t, m, "Asking SeaDex for the best releases…")
	follow(m, cmd)
	wantOnScreen(t, m, "Upgrades 0", "SeaDex has nothing clearly better than what is in the backup · 2 aren't on SeaDex")
	for _, k := range []string{"enter", "F", "c", "f", "x"} {
		if keys(m, k); m.modal != ModalBackup {
			t.Fatalf("%s did something with nothing there", k)
		}
	}
	m.backup.ups.of = nil
	if m.modal = ModalNone; m.cmdUpgrades() != nil {
		t.Error("asks with the window closed")
	}
}

func TestUpgradesKeepTheirFocus(t *testing.T) {
	list := func(ids ...int64) *releases.Upgrades {
		u := &releases.Upgrades{}
		for _, id := range ids {
			u.List = append(u.List, releases.Upgrade{Group: &backup.Group{MALID: id}})
		}
		return u
	}
	var b backupState
	for _, step := range []struct {
		at    int
		found *releases.Upgrades
		want  int
	}{
		{0, list(1, 2, 3), 0}, {2, list(9, 3, 1), 1}, {0, list(4, 9), 0}, // at the top still
		{1, list(5, 6, 7, 8), 1}, {3, list(5), 0}, {0, nil, 0}, {0, list(), 0}, {0, list(1), 0},
	} {
		b.cur[backupUpgrades] = step.at
		if b.setUpgrades(step.found); b.cur[backupUpgrades] != step.want || b.ups.found == nil {
			t.Fatalf("%+v: row %d", step, b.cur[backupUpgrades])
		}
	}
}

// Files whose names don't tell are read, with what the names tell on screen
// meanwhile.
func TestBackupUpgradesLooksInside(t *testing.T) {
	const pass = "right"
	name := func(i int) string { return fmt.Sprintf("K-ON!/[G] K-ON! - %02d.mkv", i) }
	store := func(how []byte) backup.Container {
		files := map[string][]byte{}
		for i := range 13 {
			files[name(i+1)] = []byte("not this one")
		}
		files[name(7)] = how
		c := releasestest.Container(t, "KON", pass, files)
		for i := range c.Files {
			c.Files[i].Size = 700<<20 + int64(i)
		}
		return c
	}
	open := func(kon backup.Container) (*Model, tea.Cmd) {
		t.Helper()
		m, _ := upgradesModel(t, 42, 60, seaDexHas(5680, "koala", 13), seaDexHas(54857, "smol", 16))
		m.settings.DefaultPassword = pass
		m.backupScan = func(context.Context, backup.Options) ([]backup.Container, string, error) {
			return []backup.Container{poorBackup()[0], kon}, "", nil
		}
		follow(m, keys(m, "D"))
		m.backup.section, m.backup.picked = backupUpgrades, true
		_, look := m.Update(m.backupTick()())
		return m, look
	}

	kon := store(releasestest.MKV("V_MPEG4/ISO/AVC", 480, 0))
	m, look := open(kon)
	wantOnScreen(t, m, "Upgrades 1", "› Re:Zero", "Reading the files whose names don't say how they were made: 0 of 1")
	if look == nil || !m.isAnimating() || m.backupTick() != nil {
		t.Fatal("reads them once, and shows it")
	}
	follow(m, look)
	wantOnScreen(t, m, "Upgrades 2", "› K-ON! 480p → 1080p")
	if strings.Contains(screen(m), "Reading the files") || m.isAnimating() {
		t.Errorf("still reading:\n%s", screen(m))
	}

	// What can't be read goes by its name, and isn't tried again by itself.
	bad := kon
	bad.Target += ".gone.tar.enc"
	m, look = open(bad)
	follow(m, look)
	wantOnScreen(t, m, "Upgrades 1", "! 1 file couldn't be read, and goes by its name:")
	if m.backupTick() != nil || m.cmdLookInside() != nil {
		t.Error("tries again by itself")
	}

	// The backup changes meanwhile: what was learned is about what is there now.
	m, look = open(kon)
	m.backupScan = func(context.Context, backup.Options) ([]backup.Container, string, error) {
		return []backup.Container{kon}, "", nil
	}
	follow(m, m.startBackupScan())
	follow(m, m.backupTick())
	wantOnScreen(t, m, "Upgrades 0", "Reading the files whose names")
	if m.backup.ups.looked == m.backup.ups.of || m.cmdLookInside() != nil {
		t.Error("reads them twice at the same time")
	}
	follow(m, look)
	wantOnScreen(t, m, "Upgrades 1", "K-ON! 480p → 1080p")

	// Without the password there is nothing to be read.
	m, _ = open(kon)
	m.settings.DefaultPassword, m.backup.ups.look, m.backup.ups.looked = "", nil, nil
	if m.cmdLookInside() != nil {
		t.Error("reads without the password")
	}
}

// What SeaDex gets is told once, and stays marked until it is seen.
func TestBetterReleasesAreTold(t *testing.T) {
	kon, third := seaDexHas(5680, "koala", 13), seaDexHas(54857, "smol", 16)
	m, srv := upgradesModel(t, 60, 40, kon)
	var sounds []string
	m.sound = func(title, text string) { sounds = append(sounds, title+"|"+text) }
	now := time.Now()
	tick := func() { // some hours later
		t.Helper()
		now = now.Add(releases.BetterEvery + time.Minute)
		cmd := m.betterTick(now)
		if cmd == nil {
			t.Fatal("it doesn't look")
		}
		m.statusMsg = ""
		follow(m, cmd)
	}
	if m.betterTick(now) != nil {
		t.Fatal("looks before it knows of a backup")
	}
	follow(m, keys(m, "D"))
	keys(m, "esc")
	if m.betterTick(now) != nil {
		t.Fatal("looks before the user's list came")
	}
	m.Update(msgMALInitDone{err: mal.ErrNoSession})

	// What is there at first isn't news.
	tick()
	if n := len(srv.Asked()); n != 1 || m.statusMsg != "" || m.backup.ups.news != 0 || len(sounds) != 0 || len(m.backup.ups.found.List) != 1 {
		t.Fatalf("asked %d times, says %q, %d new, sounds %q", n, m.statusMsg, m.backup.ups.news, sounds)
	}
	if m.betterTick(time.Now().Add(time.Hour)) != nil {
		t.Error("looks again too soon")
	}
	m.settings.ReleaseChecks = false
	if m.betterTick(now.Add(100*time.Hour)) != nil {
		t.Error("looks though that is off")
	}
	m.settings.ReleaseChecks = true

	// Then come two, of one season each.
	kon.Releases = append(kon.Releases, seaDexHas(5680, "newer", 13).Releases...)
	seadextest.Serve(t, kon, third)
	seaDexLater(t)
	tick()
	wantOnScreen(t, m, "2 seasons in the backup have a better release now · D shows it", " 2 better ")
	if len(sounds) != 1 || sounds[0] != "2 seasons in the backup have a better release now|K-ON!, Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season" {
		t.Errorf("sounds %q", sounds)
	}
	// Told once, and the mark stays, also when aniCLI is opened again.
	m.backup.ups = upgradesState{}
	tick()
	if m.statusMsg != "" || len(sounds) != 1 || m.backup.ups.news != 2 {
		t.Errorf("says %q, sounds %q, %d new", m.statusMsg, sounds, m.backup.ups.news)
	}
	_ = m.View()
	m.backup.section, m.backup.picked = backupCopies, true
	_, cmd := m.Update(tea.MouseMsg{X: m.frame.upsBadge[0], Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	follow(m, cmd)
	wantOnScreen(t, m, "› Upgrades 2", "› K-ON! · new", "★ newer · 1080p HEVC · 13.0 GiB · new", "★ koala · 1080p HEVC · 13.0 GiB", "3rd Season · new")
	if s := screen(m); strings.Contains(s, " better ") && m.backup.ups.news != 0 || strings.Contains(s, "koala · 1080p HEVC · 13.0 GiB · new") {
		t.Errorf("%d new:\n%s", m.backup.ups.news, s)
	}
	// They stay marked while the window is open, whatever is worked out again.
	follow(m, keys(m, "r"))
	follow(m, m.backupTick())
	wantOnScreen(t, m, "› K-ON! · new", "3rd Season · new")
	keys(m, "esc")
	follow(m, keys(m, "D"))
	wantOnScreen(t, m, "› Upgrades 2", "› K-ON!")
	if s := screen(m); strings.Contains(s, "new") && strings.Contains(s, "· new") {
		t.Errorf("they were seen:\n%s", s)
	}
	m.backup.ups = upgradesState{}
	keys(m, "esc")
	if tick(); m.backup.ups.news != 0 {
		t.Error("they are new once more")
	}

	// With the section on screen, it doesn't say where they are.
	follow(m, keys(m, "D"))
	toUpgrades(m)
	third.Releases = append(third.Releases, seaDexHas(54857, "newest", 16).Releases...)
	srv = seadextest.Serve(t, kon, third)
	seaDexLater(t)
	tick()
	if m.statusMsg != "Better release: Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season" || m.backup.ups.news != 0 || sounds[len(sounds)-1] != m.statusMsg+"|★ newest · 1080p HEVC · 16.0 GiB" {
		t.Errorf("says %q, sounds %q, %d new", m.statusMsg, sounds, m.backup.ups.news)
	}
	wantOnScreen(t, m, "3rd Season · new", "★ newest · 1080p HEVC · 16.0 GiB · new")

	// Without an answer it says nothing, but to who opens the section, and
	// looks again sooner.
	keys(m, "esc")
	srv.Fail(true)
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	m.backup.ups = upgradesState{}
	tick()
	if m.statusMsg != "" || m.backup.ups.found != nil || m.backup.ups.busy || m.betterTick(time.Now().Add(releases.BetterAgain+time.Minute)) == nil {
		t.Errorf("says %q", m.statusMsg)
	}
	m.backup.ups.busy = false
	follow(m, keys(m, "D"))
	toUpgrades(m)
	wantOnScreen(t, m, "Couldn't look for better releases: SeaDex: HTTP 502")
}

// upgradesOnScreen shows long ones, for the narrow screens.
func upgradesOnScreen(t *testing.T, m *Model) {
	openTestBackup(t, m, backupUpgrades)
	knowsKON(m)
	poor := poorBackup()
	poor[0].Target = "gdrive-second-account:Animes/Letra R/Re_Zero_kara_Hajimeru_Isekai_Seikatsu_3rd_Season.tar.enc"
	m.backupScan = func(context.Context, backup.Options) ([]backup.Container, string, error) { return poor, "", nil }
	third := seaDexHas(54857, "LostYears-And-Friends-Of-Theirs", 16, "Broken", "Deband Required", "YUV444P")
	third.Releases = append(third.Releases, seaDexHas(54857, "", 16, "Deband Recommended").Releases...)
	seadextest.Serve(t, seaDexHas(5680, "koala", 13), third)
	follow(m, m.startBackupScan())
	follow(m, m.backupTick())
	if m.backup.ups.found == nil || len(m.backup.ups.found.List) != 2 {
		t.Fatalf("%d of %d, %s", len(m.backup.ups.found.List), len(m.backup.inv.Containers), m.backup.ups.found.Summary())
	}
	m.backup.ups.fresh = map[string]bool{"nyaa:https://nyaa.si/view/koala": true, "nyaa:https://nyaa.si/view/LostYears-And-Friends-Of-Theirs": true}
	m.backup.ups.err = "Couldn't look for better releases: SeaDex: HTTP 502"
	m.backup.ups.lookErr = "12 " + i18n.T("files couldn't be read, and go by their names") + ": another password, or the file is incomplete"
}
