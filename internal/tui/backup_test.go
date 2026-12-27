package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
)

func backupBox(target string, size int64, files ...string) backup.Container {
	c := backup.Container{Target: target, Name: target[strings.LastIndex(target, "/")+1:], Size: size, Read: true}
	for i, f := range files {
		c.Files = append(c.Files, backup.File{Path: f, Size: size/int64(len(files)) + int64(i)})
	}
	return c
}

func backupEpisodes(format string, n int) (out []string) {
	for i := 1; i <= n; i++ {
		out = append(out, fmt.Sprintf(format, i))
	}
	return out
}

// testBackup has Re:Zero's third season and Memory Snow, 86 twice, and a
// container of another password.
func testBackup() []backup.Container {
	const rz = "Re-Zero kara Hajimeru Isekai Seikatsu/"
	return []backup.Container{
		backupBox("dropbox:Animes/Letra R/RZ[MISSING].tar.enc", 40<<30, append(backupEpisodes(rz+"[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season/Re Zero S3 - %02d.mkv", 14),
			rz+"[2018] Re Zero kara Hajimeru Isekai Seikatsu - Memory Snow/Memory Snow.mkv")...),
		backupBox("gdrive:Animes/0-9/86.tar.enc", 20<<30, backupEpisodes("86/86 - %02d.mkv", 11)...),
		backupBox("gdrive:Animes/0-9/Eight.tar.enc", 20<<30, backupEpisodes("86/86 - %02d.mkv", 11)...),
		{Target: "gdrive:Animes/Letra V/Old.tar.enc", Name: "Old.tar.enc", Size: 1 << 30, Err: "another password, or the file is incomplete"},
	}
}

func backupCatalog() []catalog.Entry {
	year, eps := int64(2021), int64(11)
	return []catalog.Entry{
		reZeroEntry("x.jpg"),
		{ID: 1, MALID: 41457, Name: "86", Path: "Animes/0-9", Title: "86", Year: &year, Episodes: &eps},
		{ID: 2, MALID: 9253, Name: "Steins;Gate", Path: "Animes/Letra S", Title: "Steins;Gate"},
	}
}

func backupList() []mal.UserAnimeItem {
	item := func(id int64, title, status string, eps, year, score int) mal.UserAnimeItem {
		return mal.UserAnimeItem{Node: mal.AnimeNode{ID: id, Title: title, NumEpisodes: eps, MediaType: "tv", StartSeason: mal.StartSeason{Year: year}}, ListStatus: mal.ListStatus{Status: status, Score: score}}
	}
	return []mal.UserAnimeItem{
		item(31240, "Re:Zero kara Hajimeru Isekai Seikatsu", mal.StatusCompleted, 25, 2016, 9),
		item(54857, "Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season", mal.StatusCompleted, 16, 2024, 9),
		item(41457, "86", mal.StatusCompleted, 11, 2021, 10),
		item(9253, "Steins;Gate", mal.StatusCompleted, 24, 2011, 10),
		item(777, "One That Anitsu Has Not", mal.StatusCompleted, 12, 2020, 6),
		item(888, "Other Just Planned", mal.StatusPlanToWatch, 12, 2020, 0),
	}
}

// backupModel has the list, the catalog and a backup to read.
func backupModel(t *testing.T, w, h int) *Model {
	t.Helper()
	m := muxTestModel(t, w, h)
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seasonstest.Serve(t, &seasons.APIURL)
	m.settings.DefaultRemote, m.settings.ExtraRemotes, m.settings.DefaultPassword = "gdrive:Animes", []string{"dropbox:Animes"}, "x"
	m.catAll, m.catLoaded = backupCatalog(), true
	m.malConnected, m.malRaw = true, backupList()
	m.rematchMAL()
	m.backupScan = func(_ context.Context, opts backup.Options) ([]backup.Container, string, error) {
		cs := testBackup()
		some := slices.Clone(cs)
		some[1].Read, some[1].Files = false, nil
		opts.OnRead(0, 1, some)
		opts.OnRead(1, 1, cs)
		return cs, "", nil
	}
	return m
}

// follow runs cmd and whatever comes of it, but the clock and the cursor's
// blinking.
func follow(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case nil, msgTick: // the clock goes on for ever
	case tea.BatchMsg:
		for _, c := range msg {
			follow(m, c)
		}
	default:
		if strings.HasPrefix(fmt.Sprintf("%T", msg), "cursor.") {
			return
		}
		_, next := m.Update(msg)
		follow(m, next)
	}
}

func openTestBackup(t *testing.T, m *Model, s backupSection) {
	t.Helper()
	full := backupModel(t, 42, 60)
	m.settings, m.catAll, m.catLoaded, m.malConnected, m.malRaw, m.backupScan = full.settings, full.catAll, true, true, full.malRaw, full.backupScan
	m.rematchMAL()
	follow(m, m.openBackup())
	m.backup.section, m.backup.picked = s, true
}

func wantOnScreen(t *testing.T, m *Model, want ...string) {
	t.Helper()
	view := strings.Join(strings.Fields(strings.NewReplacer("│", " ", "┃", " ").Replace(screen(m))), " ")
	for _, w := range want {
		if !strings.Contains(view, w) {
			t.Fatalf("no %q in:\n%s", w, screen(m))
		}
	}
}

func TestBackupWindow(t *testing.T) {
	m := backupModel(t, 42, 60)
	follow(m, keys(m, "D"))
	if m.modal != ModalBackup || m.backup.feed != nil || m.backup.err != "" {
		t.Fatalf("modal %d, %+v", m.modal, m.backup)
	}
	// By the user's score; what isn't on Anitsu is told apart.
	wantOnScreen(t, m, "2 anime in the backup · 81.0 GiB · gdrive + dropbox", "› Missing 2 · Incomplete 1 In the backup 1 · Repeated 1 Upgrades – · 2nd copy – Not read 1",
		"› ○ Steins;Gate ★10 · 24 ep", "○ One That Anitsu Has Not ★6 · 12 ep · not on Anitsu")

	keys(m, "right")
	wantOnScreen(t, m, "› Incomplete 1", "✗ Re:Zero kara Hajimeru Isekai Seikatsu (25 ep)",
		"… Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season: 14 of 16 ep, missing 15, 16", "◈ dropbox:Animes/Letra")
	keys(m, "right")
	wantOnScreen(t, m, "› In the backup 1", "› 86 ★10 · 11 ep")
	keys(m, "right")
	wantOnScreen(t, m, "Equal copies: 20.0 GiB for nothing", "2 identical copies", "› ○ gdrive:Animes/0-9/86.tar.enc", "○ gdrive:Animes/0-9/Eight.tar.enc")
	keys(m, "right", "right") // past the upgrades
	wantOnScreen(t, m, "› 2nd copy –", "There is no second copy of the backup yet")
	keys(m, "right")
	wantOnScreen(t, m, "Old.tar.enc", "another password")

	// The other statuses, and the section stays.
	keys(m, "right", "tab", "tab")
	wantOnScreen(t, m, "› Missing 1", "Other Just Planned")
	keys(m, "shift+tab")
	wantOnScreen(t, m, "› Missing 0", "Everything that you are watching is in the backup.")

	// Closed and opened again, it is as it was.
	keys(m, "esc")
	if m.modal != ModalNone {
		t.Fatal("still open")
	}
	m.openBackup()
	wantOnScreen(t, m, "› Missing 0")
}

func TestBackupMarksInLists(t *testing.T) {
	m := backupModel(t, 42, 60)
	row := func(name string) string {
		t.Helper()
		lines := strings.Split(screen(m), "\n")
		for i, l := range lines {
			if strings.Contains(l, name) && i+1 < len(lines) {
				return l + lines[i+1]
			}
		}
		t.Fatalf("no %q in:\n%s", name, screen(m))
		return ""
	}
	mark := func(name string) string {
		switch r := row(name); {
		case strings.Contains(r, "☁½"):
			return "☁½"
		case strings.Contains(r, "☁"):
			return "☁"
		}
		return ""
	}
	want := func(name, k string) {
		t.Helper()
		if got := mark(name); got != k {
			t.Errorf("%s has the mark %q, want %q:\n%s", name, got, k, row(name))
		}
	}
	m.tab = TabMAL
	m.filterMAL()
	want("Steins;Gate", "")
	follow(m, m.startBackupScan()) // in the background: no window
	want("Steins;Gate", "")
	want("0/16", "☁½")
	want("86", "☁")

	m.tab = TabCatalog
	m.filterCatalog()
	want("Steins;Gate", "")
	want("Re:ZERO", "☁½")
	want("86", "☁")

	m.tab = TabBrowser
	m.applyListing(&anitsu.DirectoryListing{Path: "Animes/Letra R", Files: []anitsu.FileInfo{{Name: "Re-Zero kara Hajimeru Isekai Seikatsu", IsDirectory: true}, {Name: "Re-Kan", IsDirectory: true}}})
	want("Re-Zero", "☁½")
	want("Re-Kan", "")
	m.applyListing(&anitsu.DirectoryListing{Path: reZeroFolder, Files: []anitsu.FileInfo{{Name: "[2016.1] Re Zero", IsDirectory: true},
		{Name: "[2018] Re Zero kara Hajimeru Isekai Seikatsu - Memory Snow", IsDirectory: true}, {Name: "[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season", IsDirectory: true}}})
	want("[2016.1]", "")
	want("[2018]", "☁")
	want("[2024]", "☁½")

	// Known from the last time, before anything is read; and the catalog may
	// come after.
	m = backupModel(t, 42, 60)
	cat := m.catAll
	m.catAll = nil
	m.backup.inv = &backup.Inventory{Containers: testBackup()}
	_, early := m.Update(msgCatalogLoaded{entries: cat})
	_, cmd := m.Update(msgCloudFoldersLoaded{entries: cat[:1]})
	m.tab = TabCatalog
	follow(m, early) // another came after it: that one's turn
	want("86", "")
	follow(m, cmd)
	want("86", "☁")
}

// The World Cloud has a folder for each season, and nothing but their names to
// know them by. In the window an anime is still one, by its folder on Anitsu.
func TestBackupAndTheWorldCloud(t *testing.T) {
	m := backupModel(t, 80, 60)
	m.wsAll = []catalog.Entry{
		{ID: -1, Name: "3. Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season [BD]", Path: "worldsub:/0:/Re Zero", Title: "Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season"},
		{ID: -2, Name: "2. Re:Zero kara Hajimeru Isekai Seikatsu 2nd Season [BD]", Path: "worldsub:/0:/Re Zero", Title: "Re:Zero kara Hajimeru Isekai Seikatsu 2nd Season"},
		{ID: -3, Name: "86 [BD]", Path: "worldsub:/0:", Title: "86"},
	}
	year := int64(2015)
	m.catAll = append(m.catAll, catalog.Entry{ID: 5, Name: "86 (2015)", Path: "Animes/0-9", Title: "86", Year: &year})
	m.backup.inv = nil
	m.rematchMAL()
	if f := m.malMatched[1].AnitsuFolder(); !strings.HasPrefix(f, "worldsub:") {
		t.Fatalf("the third season isn't matched to the World Cloud: %q", f)
	}
	follow(m, m.openBackup())
	m.backup.section = backupPartial
	if p := m.backup.rep.Partial; len(p) != 1 || p[0].Folder != reZeroFolder || len(p[0].Items) != 2 || len(m.backup.rep.Missing) != 2 {
		t.Fatalf("not one anime: %+v", p)
	}
	m.modal = ModalNone
	mark := func(e catalog.Entry) string { return m.animeMark(e.Folder(), e.MALID, e.Title, e.Year).String() }
	for i, want := range []string{"☁½", "", "☁"} {
		if got := mark(m.wsAll[i]); got != want {
			t.Errorf("%s has the mark %q, want %q", m.wsAll[i].Name, got, want)
		}
	}
	if got := mark(m.catAll[len(m.catAll)-1]); got != "" {
		t.Errorf("another anime of the same name has %q", got)
	}
	for _, h := range []struct {
		catalog.UnifiedHit
		want backup.Mark
	}{
		{catalog.UnifiedHit{Name: "86", Path: "worldsub:/0:/86 [BD]", Kind: "anime"}, backup.Whole},
		{catalog.UnifiedHit{Name: "86", Path: "Mangas/86", Kind: "manga"}, backup.None},
		{catalog.UnifiedHit{Name: "86", Path: "Animes/0-9/86", Kind: "dir"}, backup.Whole},
	} {
		if got := m.hitMark(h.UnifiedHit); got != h.want {
			t.Errorf("found %s: %v, want %v", h.Path, got, h.want)
		}
	}
	m.tab = TabBrowser
	m.applyListing(&anitsu.DirectoryListing{Path: "worldsub:/0:/Re Zero", Files: []anitsu.FileInfo{{Name: m.wsAll[0].Name, IsDirectory: true}, {Name: m.wsAll[1].Name, IsDirectory: true}}})
	if a, b := m.folderMark(m.wsAll[0].Name), m.folderMark(m.wsAll[1].Name); a != backup.Part || b != backup.None {
		t.Errorf("in the World Cloud's folder: %v and %v", a, b)
	}
	m.applyListing(catalog.WorldsubListing(m.wsAll, "worldsub:/0:"))
	if a, b := m.folderMark("Re Zero/"+m.wsAll[0].Name), m.folderMark("86 [BD]"); a != backup.Part || b != backup.Whole {
		t.Errorf("at the top of the World Cloud: %v and %v in %+v", a, b, m.allFiles)
	}

	// Without the list, only what the backup itself has is known.
	m.malRaw = nil
	m.rematchMAL()
	if got := mark(m.catAll[0]); got != "☁½" || m.backup.rep == nil || len(m.backup.rep.Missing) != 0 {
		t.Errorf("without the list: %q", got)
	}
}

// One container may take many minutes to read. What the others have is known
// meanwhile, seasons included, without asking AniList again and again.
func TestBackupKnowsSeasonsWhileItReads(t *testing.T) {
	m := backupModel(t, 42, 60)
	srv := seasonstest.Serve(t, &seasons.APIURL)
	listed, more, end := make(chan struct{}), make(chan struct{}), make(chan struct{})
	m.backup.inv = &backup.Inventory{Containers: testBackup()} // from the last time
	m.backupScan = func(_ context.Context, opts backup.Options) ([]backup.Container, string, error) {
		cs := testBackup()
		<-listed
		opts.OnRead(0, 1, cs)
		for n := 1; ; n++ {
			select {
			case <-more:
				slow := slices.Clone(cs)
				slow[3].Found = n
				opts.OnRead(0, 1, slow)
			case <-end:
				return cs, "", nil
			}
		}
	}
	msgs := make(chan tea.Msg, 10)
	var run func(tea.Cmd)
	run = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		go func() {
			switch msg := cmd().(type) {
			case nil, msgTick:
			case tea.BatchMsg:
				for _, c := range msg {
					run(c)
				}
			default:
				msgs <- msg
			}
		}()
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for late := time.After(20 * time.Second); !ok(); {
			select {
			case msg := <-msgs:
				_, next := m.Update(msg)
				run(next)
			case <-late:
				t.Fatalf("not %s:\n%s", what, screen(m))
			}
		}
	}
	m.malRaw = m.malRaw[2:] // the seasons are told by AniList alone
	m.rematchMAL()
	run(keys(m, "D"))
	short := func() bool { return m.backup.rep != nil && len(m.backup.rep.Partial) == 1 }
	until("recognised before the remotes answer", short)
	asked := srv.Requests.Load()
	close(listed)
	until("read", func() bool { return m.backup.total == 1 })
	if !short() || m.backup.feed == nil {
		t.Fatal("the reading was over, or forgot the seasons")
	}
	for i := 1; i <= 3; i++ {
		more <- struct{}{}
		until("told of the slow one", func() bool { return m.backup.inv.Containers[3].Found == i })
		if !short() {
			t.Error("forgot the seasons")
		}
	}
	wantOnScreen(t, m, fmt.Sprintf("Old.tar.enc is old and has no index: %d files", 3))
	close(end)
	until("done", func() bool { return m.backup.feed == nil && !m.backup.asking })
	if n := srv.Requests.Load(); !short() || asked == 0 || n != asked {
		t.Errorf("%d requests, then %d more", asked, n-asked)
	}
}

func TestBackupIsReadAgainAfterUploads(t *testing.T) {
	m := backupModel(t, 42, 60)
	reads := 0
	scan := m.backupScan
	m.backupScan = func(ctx context.Context, opts backup.Options) ([]backup.Container, string, error) {
		reads++
		return scan(ctx, opts)
	}
	m.uploadsDone.Add(1)
	if cmd := m.backupTick(); cmd != nil {
		t.Fatal("read without the user ever asking")
	}
	follow(m, m.openBackup())
	if cmd := m.backupTick(); cmd != nil || reads != 1 {
		t.Fatalf("read %d times", reads)
	}
	m.uploadsDone.Add(1)
	follow(m, m.backupTick())
	if cmd := m.backupTick(); cmd != nil || reads != 2 {
		t.Fatalf("read %d times", reads)
	}

	// An error keeps what was known.
	m.backupScan = func(context.Context, backup.Options) ([]backup.Container, string, error) {
		return nil, "", errors.New("no network")
	}
	follow(m, keys(m, "r"))
	wantOnScreen(t, m, "✗ Couldn't read the backup: no network", "› Missing 2")

	m.settings.DefaultPassword, m.remotePass = "", ""
	follow(m, keys(m, "r"))
	wantOnScreen(t, m, "The containers' password is missing")
}

func TestBackupFetchesWhatIsMissing(t *testing.T) {
	m := backupModel(t, 42, 60)
	dirs := []string{"[2016.1] Re Zero kara Hajimeru Isekai Seikatsu", "[2020] Re Zero kara Hajimeru Isekai Seikatsu 2nd Season", "[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season"}
	var listErr error
	m.backupList = func(_ context.Context, folder string) ([]string, error) {
		if folder == reZeroFolder {
			return dirs, listErr
		}
		return nil, listErr
	}
	follow(m, keys(m, "D"))

	// Of an incomplete one, only the seasons it lacks, to the container that
	// has the others.
	keys(m, "right")
	_, cmd := m.Update(keyMsgFromString("s"))
	if cmd == nil || !m.backup.finding {
		t.Fatal("nothing looked for")
	}
	m.Update(cmd())
	if want := []string{reZeroFolder + "/" + dirs[0], reZeroFolder + "/" + dirs[2]}; m.modal != ModalStream || !slices.Equal(m.streamTargets, want) {
		t.Fatalf("modal %d, targets %q (%s)", m.modal, m.streamTargets, m.statusMsg)
	}
	if c, r := m.streamContainerIn.Value(), m.streamRemoteIn.Value(); c != "RZ[MISSING]" || r != "dropbox:Animes/Letra R" {
		t.Errorf("goes to %q in %q", c, r)
	}

	// Several at once: those marked, each to its own.
	m.modal = ModalBackup
	keys(m, "left", " ", " ")
	if len(m.backup.marked) != 2 {
		t.Errorf("marked %v", m.backup.marked)
	}
	wantOnScreen(t, m, "● Steins;Gate", "● One That Anitsu Has Not")
	_, cmd = m.Update(keyMsgFromString("d"))
	m.Update(cmd())
	if m.modal != ModalDownload || !slices.Equal(m.dlTargets, []string{"Animes/Letra S/Steins;Gate"}) || !strings.Contains(m.statusMsg, "One That Anitsu Has Not") {
		t.Fatalf("modal %d, targets %q (%s)", m.modal, m.dlTargets, m.statusMsg)
	}

	// Not on Anitsu, or the folder isn't recognised.
	m.modal = ModalBackup
	keys(m, "end")
	_, cmd = m.Update(keyMsgFromString("s"))
	m.Update(cmd())
	if m.modal != ModalBackup || !m.statusIsErr {
		t.Fatalf("modal %d (%s)", m.modal, m.statusMsg)
	}
	dirs = dirs[1:2]
	keys(m, "right")
	_, cmd = m.Update(keyMsgFromString("s"))
	m.Update(cmd())
	if m.modal != ModalNone || m.tab != TabBrowser || !strings.Contains(m.statusMsg, "Choose it here") {
		t.Fatalf("modal %d, tab %d (%s)", m.modal, m.tab, m.statusMsg)
	}
	listErr = errors.New("no network")
	m.modal = ModalBackup
	_, cmd = m.Update(keyMsgFromString("d"))
	m.Update(cmd())
	if m.modal != ModalBackup || !strings.Contains(m.statusMsg, "no network") || m.backup.finding {
		t.Fatalf("modal %d (%s)", m.modal, m.statusMsg)
	}

	// Only episodes are missing, of a season with no folder there.
	listErr = nil
	m.modal = ModalBackup
	m.malRaw = m.malRaw[2:]
	m.rematchMAL()
	wantOnScreen(t, m, "3rd Season: 14 of 16 ep")
	_, cmd = m.Update(keyMsgFromString("s"))
	m.Update(cmd())
	if m.modal != ModalNone || !strings.Contains(m.statusMsg, "3rd Season. Choose it here") {
		t.Fatalf("modal %d (%s)", m.modal, m.statusMsg)
	}
	m.malRaw = backupList()
	m.rematchMAL()
	m.modal = ModalBackup

	// A window closed meanwhile stays closed.
	_, cmd = m.Update(keyMsgFromString("s"))
	keys(m, "esc")
	m.Update(cmd())
	if m.modal != ModalNone {
		t.Fatalf("opened modal %d over something else", m.modal)
	}

	// To Nyaa, by the title of the season; and to the container.
	m.modal = ModalBackup
	keys(m, "f")
	if m.modal != ModalNone || m.searchSource != searchNyaa || m.gSearchInput.Value() != "Re:Zero kara Hajimeru Isekai Seikatsu" {
		t.Fatalf("searched %q", m.gSearchInput.Value())
	}
	m.modal = ModalBackup
	keys(m, "c")
	if m.modal != ModalNone || m.tab != TabRemote || m.remoteDir != "dropbox:Animes/Letra R" {
		t.Fatalf("tab %d at %q", m.tab, m.remoteDir)
	}
}

func TestDOpensTheBackupFromEveryTab(t *testing.T) {
	for tab := TabBrowser; tab <= TabSettings; tab++ {
		m := backupModel(t, 80, 40)
		m.tab = tab
		if keys(m, "D"); m.modal != ModalBackup {
			t.Errorf("tab %d: modal %d", tab, m.modal)
		}
	}
}

// From one section to another the eye has something to go by: which one it is
// stays in the same place, with the window around it, even with a phone's
// keyboard on.
func TestBackupSectionsStayPut(t *testing.T) {
	for _, dim := range [][2]int{{42, 60}, {42, 37}, {42, 30}, {42, 21}, {42, 16}, {36, 14}, {100, 14}, {120, 40}} {
		w, h := dim[0], dim[1]
		m := backupModel(t, w, h)
		follow(m, keys(m, "D"))
		at := map[string]int{} // what is seen -> its line
		seen := func(what string) {
			t.Helper()
			line := slices.IndexFunc(strings.Split(screen(m), "\n"), func(l string) bool { return strings.Contains(l, what) })
			key := what
			if strings.Contains(what, "‹") {
				key = "the section"
			}
			if was, ok := at[key]; line < 0 || ok && was != line {
				t.Fatalf("%dx%d: %q is on line %d, and was on %d:\n%s", w, h, what, line, was, screen(m))
			}
			at[key] = line
		}
		for i := range 2 * int(backupSections) {
			b := &m.backup
			if b.feed = nil; i > 2 && i < 6 { // it is being read again
				b.feed = &backupFeed{}
			}
			for _, move := range []string{"", "end", "home"} {
				if move != "" {
					keys(m, move)
				}
				assertFits(t, m.View(), w, h, "backup")
				seen("╭─ Backup")
				seen("Esc ─")
				if b.short {
					seen("‹ " + b.label(b.section) + " ›")
				} else {
					seen("Watching Planned")
					for s := range backupSections {
						seen(b.label(s))
					}
					wantOnScreen(t, m, "› "+b.label(b.section))
				}
				rows := strings.Join(strings.Split(screen(m), "\n")[at["╭─ Backup"]:], "\n")
				if b.rows(b.section) > 0 && !strings.Contains(rows, "│ › ") {
					t.Fatalf("%dx%d: no row in focus:\n%s", w, h, rows)
				}
			}
			keys(m, "right")
		}
	}
}

// With little room the keys are a page of their own.
func TestBackupKeysOnAShortScreen(t *testing.T) {
	m := backupModel(t, 42, 21)
	follow(m, keys(m, "D"))
	m.View()
	wantOnScreen(t, m, "s Send · d Download · ? More · Esc")
	if strings.Contains(screen(m), "changes the section") {
		t.Errorf("the keys take the room of the rows:\n%s", screen(m))
	}
	keys(m, "?")
	wantOnScreen(t, m, "s sends what is missing", "Space marks", "Enter opens the folder", "←→ changes the section", "Tab changes the MAL status", "? Back to the list")
	keys(m, "esc")
	if m.modal != ModalBackup || strings.Contains(screen(m), "changes the section") {
		t.Fatalf("Esc goes back to the list:\n%s", screen(m))
	}
	keys(m, "?", "right") // a key does what it says there
	wantOnScreen(t, m, "‹ Incomplete 1 ›", "✗ Re:Zero")
	keys(m, "?")
	m.height = 60 // the keyboard is gone: they are on screen anyway
	wantOnScreen(t, m, "s sends what is missing", "› Incomplete 1", "✗ Re:Zero")
	keys(m, "?")
	m.height = 21
	if wantOnScreen(t, m, "✗ Re:Zero"); m.backup.help {
		t.Error("? did something with the keys on screen")
	}
	keys(m, "esc")
	if m.modal != ModalNone {
		t.Error("Esc closes the window")
	}
}

// The row in focus stays on screen, whole, as the phone's keyboard comes and
// goes.
func TestBackupKeyboardComesAndGoes(t *testing.T) {
	m := backupModel(t, 42, 37)
	follow(m, keys(m, "D"))
	for range backupSections {
		b := &m.backup
		for row := range b.rows(b.section) {
			for _, h := range []int{21, 37, 14, 37} {
				m.Update(tea.WindowSizeMsg{Width: 42, Height: h})
				assertFits(t, m.View(), 42, h, "backup")
				var lines []string
				keep := m.backupRows(&lines, 36)
				wrapped, keep := wrapLines(lines, 36, keep)
				view := screen(m)
				for i := keep.first; i <= keep.last && i < keep.first+max(1, h-12); i++ { // the start of what is taller than the window
					if want := strings.TrimSpace(ansi.Strip(wrapped[i])); !strings.Contains(view, want) {
						t.Fatalf("%s, row %d, %d lines: no %q in:\n%s", b.label(b.section), row, h, want, view)
					}
				}
			}
			keys(m, "down")
		}
		keys(m, "right")
	}
}
