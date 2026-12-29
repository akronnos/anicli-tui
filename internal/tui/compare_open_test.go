package tui

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/compare"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/player"
)

// The files of a folder with a prologue, whose two releases share its folder, and
// two seasons with a folder for each release.
var ubwFiles = []string{
	"[2014.1] UBW Prologue/[A] UBW - 00 [BD 1080p].mkv", "[2014.1] UBW Prologue/[B] UBW - 00 [WEB 720p].mkv",
	"[2014.2] UBW/[A] UBW [BD 1080p]/[A] UBW - 01 [BD 1080p].mkv", "[2014.2] UBW/[A] UBW [BD 1080p]/[A] UBW - 02 [BD 1080p].mkv",
	"[2014.2] UBW/[A] UBW [BD 1080p]/[A] UBW - 01 [BD 1080p].ass", "[2014.2] UBW/[A] UBW [BD 1080p]/Fonts/x.ttf",
	"[2014.2] UBW/[B] UBW [WEB 720p]/[B] UBW - 01 [WEB 720p].mkv", "[2014.2] UBW/[B] UBW [WEB 720p]/[B] UBW - 02 [WEB 720p].mkv",
	"[2015.1] UBW 2nd Season/[A] UBW [BD 1080p]/[A] UBW - 13 [BD 1080p].mkv", "[2015.1] UBW 2nd Season/[A] UBW [BD 1080p]/[A] UBW - 14 [BD 1080p].mkv",
	"[2015.1] UBW 2nd Season/[B] UBW [WEB 720p]/[B] UBW - 13 [WEB 720p].mkv", "[2015.1] UBW 2nd Season/[B] UBW [WEB 720p]/[B] UBW - 14 [WEB 720p].mkv",
}

const seasonA, secondA = "[2014.2] UBW/[A] UBW [BD 1080p]", "[2015.1] UBW 2nd Season/[A] UBW [BD 1080p]"

// openModel compares what is made up here. Which releases a source has is really
// looked up, and of what is read of one only the names are.
func openModel(t *testing.T, w, h int) (m *Model, read func() []string) {
	t.Helper()
	m = muxTestModel(t, w, h)
	var (
		mu   sync.Mutex
		done []string
	)
	m.compareRead = func(ctx context.Context, target string, opts compare.Options) compare.Source {
		if opts.Choice == nil && !strings.HasPrefix(target, "nyaa:") {
			return compare.Read(ctx, target, opts)
		}
		mu.Lock()
		defer mu.Unlock()
		s := compareSource(target, "[C] UBW", 26, 20, 60, "jpn", "por")
		if c := opts.Choice; c != nil {
			s = compareSource(target, c.Name, 26, 25, 80, "jpn", "")
			s.Badge, s.Release, s.Seasons, s.Targets, s.Sample = "[Anitsu]", c.Name, c.Seasons, c.Targets, "sample of "+c.Name+".mkv"
			s.Info.Target = s.Sample
		}
		done = append(done, s.Label)
		return s
	}
	m.compareSearch = func(context.Context, string, compare.SearchOptions) ([]compare.Found, []string, error) {
		return []compare.Found{{Target: "nyaa:https://nyaa.si/view/5", Title: "[C] UBW [1080p]", Site: "Nyaa", Seeders: 60}}, nil, nil
	}
	return m, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(done)
	}
}

// ubwOnCloud opens the comparison on the folder, in the cloud.
func ubwOnCloud(t *testing.T, w, h int) (*Model, *anitsutest.Server, func() []string) {
	t.Helper()
	m, read := openModel(t, w, h)
	files := make(map[string][]byte)
	for i, f := range ubwFiles {
		files[ubw+"/"+f] = make([]byte, 1000+i)
	}
	cloud := anitsutest.Serve(t, files)
	m.client, m.tab = cloud.Client, TabBrowser
	m.applyListing(&anitsu.DirectoryListing{Path: path.Dir(ubw), Files: []anitsu.FileInfo{{Name: path.Base(ubw), IsDirectory: true}}})
	follow(m, keys(m, "F"))
	if m.compare.pick == nil {
		t.Fatalf("nothing to choose from:\n%s", screen(m))
	}
	return m, cloud, read
}

func in(base string, names ...string) (out []string) {
	for _, n := range names {
		out = append(out, base+"/"+n)
	}
	return out
}

// toRow goes to the row of the list of releases that is called so, in a season.
func toRow(t *testing.T, m *Model, season, name string) {
	t.Helper()
	p := m.compare.pick
	at := slices.IndexFunc(p.rows, func(r pickRow) bool {
		rel := p.rels[p.of(r)[0]]
		return rel.Season == season && (r.rel < 0) == (name == "") && strings.Contains(rel.Name, name)
	})
	if at < 0 {
		t.Fatalf("no %q in %q: %+v", name, season, p.rels)
	}
	keys(m, "g")
	for range at {
		keys(m, "down")
	}
}

func labels(m *Model) (out []string) {
	for _, r := range m.peekRows {
		out = append(out, r.Label)
	}
	return out
}

// From the list of releases, o shows the files of the one in focus, and Esc leads
// back to the list as it was. The cloud isn't asked again for what it just told.
func TestOpenOneOfTheReleases(t *testing.T) {
	m, cloud, _ := ubwOnCloud(t, 42, 60)
	asked := len(cloud.Listed())
	toRow(t, m, "[2014.2] UBW", "[A]")
	keys(m, " ")
	cur, marked := m.compare.pick.cur, slices.Clone(m.compare.pick.marked)
	for _, key := range []string{"o", "right"} {
		follow(m, keys(m, key))
		if m.modal != ModalRemotePeek || m.peekErr != "" || m.peekLoading {
			t.Fatalf("%s: modal %d, %q", key, m.modal, m.peekErr)
		}
		if got, want := labels(m), []string{"Fonts/", "[A] UBW - 01 [BD 1080p].ass", "[A] UBW - 01 [BD 1080p].mkv", "[A] UBW - 02 [BD 1080p].mkv"}; !slices.Equal(got, want) {
			t.Fatalf("%s shows %q", key, got)
		}
		wantOnScreen(t, m, "Anitsu: [A] [BD 1080p]", "4 files")
		keys(m, "esc")
		if m.modal != ModalCompare || m.compare.pick == nil || m.compare.pick.cur != cur || !slices.Equal(m.compare.pick.marked, marked) {
			t.Fatalf("Esc after %s: modal %d, list %+v", key, m.modal, m.compare.pick)
		}
	}
	if again := cloud.Listed()[asked:]; len(again) > 0 {
		t.Errorf("the cloud was asked again for %q", again)
	}

	// Releases that share a folder show their own files only.
	toRow(t, m, "[2015.1] UBW 2nd Season", "[A]")
	follow(m, keys(m, "o"))
	keys(m, "esc")
	if again := cloud.Listed()[asked:]; len(again) > 0 {
		t.Errorf("the cloud was asked again for %q", again)
	}
	toRow(t, m, "[2014.1] UBW Prologue", "[B]")
	follow(m, keys(m, "o"))
	asked = len(cloud.Listed()) // about a single file, the cloud is asked again
	if got := labels(m); !slices.Equal(got, []string{"[B] UBW - 00 [WEB 720p].mkv"}) {
		t.Fatalf("one that shares its folder: %q", got)
	}
	keys(m, "esc")

	// The name of a season is all of its releases.
	toRow(t, m, "[2015.1] UBW 2nd Season", "")
	follow(m, keys(m, "o"))
	wantOnScreen(t, m, "Anitsu: [2015.1] UBW 2nd Season")
	if got := labels(m); !slices.Equal(got, []string{"[A] UBW [BD 1080p]/", "[B] UBW [WEB 720p]/"}) {
		t.Fatalf("a season: %q", got)
	}
	if again := cloud.Listed()[asked:]; len(again) > 0 {
		t.Errorf("the cloud was asked again for %q", again)
	}

	// u does ask, and finds what is new.
	cloud.Put(ubw+"/"+secondA+"/[A] UBW - 15 [BD 1080p].mkv", []byte("new"))
	follow(m, keys(m, "u"))
	if keys(m, "enter"); len(m.peekRows) != 3 || len(cloud.Listed()) == asked {
		t.Fatalf("u shows %q, asked %d", labels(m), len(cloud.Listed())-asked)
	}

	// Esc from the comparison goes to the tab, as ever.
	keys(m, "esc", "esc", "esc")
	if m.modal != ModalNone {
		t.Fatalf("left at modal %d", m.modal)
	}
}

// In the comparison, o shows what a source has, also of two seasons, and what is
// done there is done with its files.
func TestOpenAComparedRelease(t *testing.T) {
	m, cloud, _ := ubwOnCloud(t, 42, 60)
	asked := len(cloud.Listed())
	toRow(t, m, "[2014.2] UBW", "[A]")
	keys(m, " ")
	toRow(t, m, "[2015.1] UBW 2nd Season", "[A]")
	keys(m, " ")
	follow(m, keys(m, "enter"))
	if m.compare.pick != nil || len(m.compare.rows) != 1 {
		t.Fatalf("%d rows", len(m.compare.rows))
	}
	open := func() {
		t.Helper()
		m.modal = ModalCompare
		follow(m, keys(m, "g", "o"))
		if got := labels(m); m.modal != ModalRemotePeek || !slices.Equal(got, []string{"[2014.2] UBW/", "[2015.1] UBW 2nd Season/"}) {
			t.Fatalf("modal %d shows %q", m.modal, got)
		}
	}
	open()
	wantOnScreen(t, m, "Anitsu: [A] [BD 1080p]", "6 files")

	// The folder of a season has the other release too, which isn't to come along.
	both, first, second := in(ubw, seasonA, secondA), in(ubw, seasonA), in(ubw, secondA)
	episode := in(ubw, secondA+"/[A] UBW - 13 [BD 1080p].mkv")
	var played playRequest
	m.playLauncher = func(string) (player.Launcher, error) { return player.Launcher{Name: "none"}, nil }
	m.playResolve = func(_ context.Context, targets []string, opts player.ResolveOptions) (*player.Library, error) {
		played.targets, played.sizes = targets, opts.KnownSizes
		return nil, context.Canceled
	}
	for _, c := range []struct {
		what string
		keys []string
		want []string
	}{
		{"the season in focus", nil, first},
		{"both, marked", []string{"a"}, both},
		{"the second, marked", []string{"down", " ", "up"}, second},
		{"an episode", []string{"down", "enter", "enter"}, episode},
		{"some of each", []string{" ", "down", "enter", "enter", " "}, append(slices.Clone(first), episode...)},
	} {
		for key, got := range map[string]func() []string{
			"d": func() []string { return m.dlTargets }, "s": func() []string { return m.streamTargets }, "r": func() []string { return m.dlTargets },
			"M": func() []string { return m.mux.hand }, "+": func() []string { return m.selectedList() },
		} {
			open()
			m.selected = nil
			keys(m, c.keys...)
			keys(m, key)
			if !slices.Equal(got(), c.want) {
				t.Errorf("%s of %s takes\n %q, not\n %q", key, c.what, got(), c.want)
			}
			if keys(m, "esc"); key == "d" && m.modal != ModalCompare {
				t.Errorf("Esc after %s leads to modal %d", key, m.modal)
			}
		}
	}
	open()
	keys(m, "R")
	if !slices.Equal(m.dlTargets, both) {
		t.Errorf("R takes %q", m.dlTargets)
	}

	// The player gets the episode in focus with those next to it, whose sizes are known.
	open()
	keys(m, "enter", "enter", "down", "down")
	follow(m, keys(m, "P"))
	if want := in(ubw, seasonA+"/[A] UBW - 01 [BD 1080p].mkv", seasonA+"/[A] UBW - 02 [BD 1080p].mkv"); !slices.Equal(played.targets, want) || played.sizes[want[0]] != 1002 {
		t.Errorf("plays %q, sizes %v", played.targets, played.sizes)
	}
	if again := cloud.Listed()[asked:]; len(again) > 0 {
		t.Errorf("the cloud was asked again for %q", again)
	}

	// Nothing in there is moved, deleted, joined or restored.
	open()
	for _, key := range []string{"m", "x", "Z", "J", "p", "V"} {
		if keys(m, key); m.modal != ModalRemotePeek || m.edit.typing || m.peekNeedPass {
			t.Errorf("%s does something in a folder: modal %d", key, m.modal)
		}
	}
	for _, k := range m.peekKeys() {
		if slices.Contains([]string{"m", "x", "Z", "J", "p", "V"}, k[0]) {
			t.Errorf("%s is offered: %s", k[0], k[1])
		}
	}
}

// Where a comparison was opened from is where Esc still leads after looking into a
// release, and what was read meanwhile isn't told of as if it were elsewhere.
func TestBackFromARelease(t *testing.T) {
	m, _, _ := ubwOnCloud(t, 42, 60)
	m.backTo = ModalReleases // as from the list of awaited ones
	follow(m, keys(m, "enter"))
	open := keys(m, "o")
	if m.modal != ModalRemotePeek || !m.overCompare() {
		t.Fatalf("modal %d", m.modal)
	}
	m.statusMsg = ""
	m.compare.rows[0].reading = true
	src := m.compare.rows[0].src
	m.Update(msgCompareRead{seq: m.compare.seq, src: src})
	if m.statusMsg != "" {
		t.Errorf("tells %q over the comparison", m.statusMsg)
	}
	follow(m, open)
	keys(m, "esc")
	if m.modal != ModalCompare {
		t.Fatalf("Esc leads to modal %d", m.modal)
	}
	keys(m, "esc")
	if m.modal != ModalReleases || m.overCompare() {
		t.Fatalf("Esc from the comparison leads to modal %d", m.modal)
	}

	// Leaving while it is listed gives up on it.
	m, _, _ = ubwOnCloud(t, 42, 60)
	cmd := keys(m, "o")
	keys(m, "esc")
	follow(m, cmd)
	if m.modal != ModalCompare || m.compare.pick == nil {
		t.Fatalf("a late list shows up: modal %d", m.modal)
	}
	keys(m, "o")
	other := keys(m, "esc", "down", "down", "o")
	follow(m, cmd) // that of the first one
	if !m.peekLoading {
		t.Fatal("the list of another release was taken")
	}
	follow(m, other)
	if m.peekLoading || m.peekErr != "" {
		t.Fatalf("not listed: %q", m.peekErr)
	}
}

// i in the list of releases reads the one in focus. Comparing it doesn't read it
// again.
func TestInspectOneOfTheReleases(t *testing.T) {
	m, _, read := ubwOnCloud(t, 42, 60)
	keys(m, "i") // on the name of a season
	if m.modal != ModalCompare || !m.statusIsErr || !strings.Contains(m.statusMsg, "Choose one of the releases") {
		t.Fatalf("modal %d, %q", m.modal, m.statusMsg)
	}
	toRow(t, m, "[2014.2] UBW", "[A]")
	cmd := keys(m, "i")
	if m.modal != ModalInspect || !m.inspectLoading {
		t.Fatalf("modal %d, loading %v", m.modal, m.inspectLoading)
	}
	follow(m, cmd)
	if m.inspectLoading || m.inspectErr != "" || m.compare.pick == nil || m.compare.pick.rels == nil {
		t.Fatalf("loading %v, %q", m.inspectLoading, m.inspectErr)
	}
	wantOnScreen(t, m, "sample of [A] [BD 1080p].mkv", "80/100")
	keys(m, "esc")
	if m.modal != ModalCompare || m.compare.pick == nil {
		t.Fatalf("Esc leads to modal %d", m.modal)
	}
	if again := keys(m, "i"); again != nil || m.inspectLoading || m.inspectInfo == nil {
		t.Error("it is read again to be shown again")
	}
	keys(m, "esc")
	follow(m, keys(m, "enter"))
	if got := read(); len(got) != 1 || len(m.compare.rows) != 1 || !m.compare.rows[0].src.OK() {
		t.Errorf("read %q, %d rows", got, len(m.compare.rows))
	}

	// One that can't be read says why, and what comes late isn't shown for another.
	m, _, _ = ubwOnCloud(t, 42, 60)
	whole := m.compareRead
	m.compareRead = func(ctx context.Context, target string, opts compare.Options) compare.Source {
		if strings.Contains(opts.Choice.Name, "[A]") {
			return compare.Source{Target: target, Targets: opts.Choice.Targets, Err: "it took too long"}
		}
		return whole(ctx, target, opts)
	}
	toRow(t, m, "[2014.2] UBW", "[A]")
	late := keys(m, "i")
	toRow(t, func() *Model { keys(m, "esc"); return m }(), "[2014.2] UBW", "[B]")
	cmd = keys(m, "i")
	follow(m, late)
	if !m.inspectLoading || m.inspectErr != "" {
		t.Fatalf("shows the other's: %q", m.inspectErr)
	}
	follow(m, cmd)
	wantOnScreen(t, m, "sample of [B] [WEB 720p].mkv")
	toRow(t, func() *Model { keys(m, "esc"); return m }(), "[2014.2] UBW", "[A]")
	follow(m, keys(m, "i"))
	wantOnScreen(t, m, "The inspection failed:", "it took too long")
}

// Folders of this device, and the files in them.
func TestOpenALocalRelease(t *testing.T) {
	m, _ := openModel(t, 42, 60)
	dir := filepath.Join(t.TempDir(), "UBW")
	for _, f := range ubwFiles {
		p := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	follow(m, m.openCompare([]string{"local:" + dir}))
	keys(m, "esc") // without choosing
	follow(m, keys(m, "o"))
	wantOnScreen(t, m, "Local: UBW", "12 files", "[2014.1] UBW Prologue/")
	keys(m, "enter", "s")
	if want := []string{"local:" + dir + "/" + ubwFiles[0]}; !slices.Equal(m.streamTargets, want) {
		t.Fatalf("s takes %q", m.streamTargets)
	}
	keys(m, "esc")
	if m.modal != ModalCompare {
		t.Fatalf("Esc leads to modal %d", m.modal)
	}
	follow(m, keys(m, "o"))
	keys(m, "enter", "i")
	if m.modal != ModalInspect || m.inspectTarget != "local:"+dir+"/"+ubwFiles[0] {
		t.Fatalf("i: modal %d on %q", m.modal, m.inspectTarget)
	}
	if keys(m, "esc"); m.modal != ModalRemotePeek {
		t.Fatalf("Esc from the inspection leads to modal %d", m.modal)
	}

	// Watched episodes are marked, as in the tab.
	m.watch = newWatch(t, nil)
	keys(m, "b")
	if !m.watch.Watched(player.LocalFile(filepath.Join(dir, filepath.FromSlash(ubwFiles[0])), 1)) {
		t.Error("b doesn't mark the file as the Local tab knows it")
	}
}

// A folder that is gone by now says so.
func TestOpenAReleaseThatIsGone(t *testing.T) {
	m, _ := openModel(t, 42, 60)
	dir := t.TempDir()
	m.modal, m.compare.rows = ModalCompare, []compareRow{{target: "local:" + dir + "/gone", src: compareSource("local:"+dir+"/gone", "Gone", 1, 20, 60, "jpn", "")}}
	m.compare.ctx = t.Context()
	follow(m, keys(m, "o"))
	if m.peekErr == "" || m.peekLoading {
		t.Fatalf("error %q", m.peekErr)
	}
	wantOnScreen(t, m, "Local — Files", "Error:", "Try again")
	if keys(m, "R"); !slices.Equal(m.dlTargets, []string{"local:" + dir + "/gone"}) {
		t.Errorf("R takes %q", m.dlTargets)
	}
}

// Torrents and containers have a window already: it opens where the release is.
func TestOpenATorrentOrAContainer(t *testing.T) {
	const torrent = "https://nyaa.si/view/5"
	m, _, _ := ubwOnCloud(t, 42, 60)
	keys(m, "esc", "down", "down") // to what the search found
	if _, found := m.compare.focus(); found == nil {
		t.Fatal("nothing was found")
	}
	keys(m, "o")
	if m.modal != ModalRemotePeek || m.peekOf != peekTorrent || m.nyaaPeekSource != torrent || m.peekName != "[C] UBW [1080p]" {
		t.Fatalf("modal %d, %q of %q", m.modal, m.peekName, m.nyaaPeekSource)
	}
	var meta nyaa.TorrentMeta
	meta.Title = "UBW pack"
	for i, f := range ubwFiles {
		meta.Files = append(meta.Files, nyaa.FileEntry{Index: i, Path: "UBW pack/" + f, DisplayPath: f, Size: 10})
	}
	m.Update(msgNyaaPeekDone{seq: m.peekSeq, source: torrent, meta: meta})
	if m.peekCurDir != "UBW pack" || len(m.peekRows) != 3 {
		t.Fatalf("all of it: in %q, %q", m.peekCurDir, labels(m))
	}
	keys(m, "esc")
	if m.modal != ModalCompare {
		t.Fatalf("Esc leads to modal %d", m.modal)
	}

	// Of a release in a torrent, the window is in its folder.
	m.compare.rows = []compareRow{{target: "nyaa:" + torrent, choice: &compare.Choice{Name: "[B]", Targets: []string{"nyaa:" + torrent + "|[2014.1] UBW Prologue/[B] UBW - 00 [WEB 720p].mkv"}}}}
	keys(m, "g", "o")
	m.Update(msgNyaaPeekDone{seq: m.peekSeq, source: torrent, meta: meta})
	if m.peekCurDir != "UBW pack/[2014.1] UBW Prologue" || m.peekCur != 1 {
		t.Fatalf("a release: in %q at %d", m.peekCurDir, m.peekCur)
	}
	keys(m, "esc")

	// The same in a container, which may be changed there: what is remembered of it
	// is only shown when it was listed.
	const box = "x:Animes/UBW.tar.enc"
	idx := &archive.ArchiveIndex{Target: box, Name: "UBW.tar.enc", CipherSize: 500, TotalFiles: len(ubwFiles)}
	for _, f := range ubwFiles {
		idx.Entries = append(idx.Entries, crypto.TarEntryMeta{Path: "UBW/" + f, Size: 10})
	}
	m.peekCache = map[string]*archive.ArchiveIndex{box: idx}
	m.settings.RcloneBin = "/bin/false"
	row := compareRow{target: "remote:" + box, choice: &compare.Choice{Name: "[A]", Targets: []string{"remote:" + box + "|UBW/" + seasonA, "remote:" + box + "|UBW/" + secondA}}}
	m.compare.rows = []compareRow{row}
	m.remoteEntries = []archive.RemoteEntry{{Name: "UBW.tar.enc", RemotePath: box, IsArchive: true, Size: 500}}
	keys(m, "g", "o")
	if m.peekOf != peekContainer || m.peekIndex != idx || m.peekCurDir != "UBW" || m.peekCur != 1 {
		t.Fatalf("a listed container: in %q at %d", m.peekCurDir, m.peekCur)
	}
	keys(m, "esc")
	m.remoteEntries = nil
	keys(m, "o")
	if m.peekIndex != nil || !m.peekNeedPass {
		t.Fatal("shows what is remembered of a container that wasn't listed")
	}
	m.handleRemotePeekMsg(msgRemotePeekDone{seq: m.peekSeq, index: idx})
	if m.peekCurDir != "UBW" || m.peekCur != 1 {
		t.Fatalf("a container that was read: in %q at %d", m.peekCurDir, m.peekCur)
	}
	keys(m, "esc")
	if m.modal != ModalCompare {
		t.Fatalf("Esc leads to modal %d", m.modal)
	}

	// Opened from its tab, it begins at the top again.
	m.modal, m.backTo = ModalNone, ModalNone
	m.openRemotePeekModal(archive.RemoteEntry{Name: "UBW.tar.enc", RemotePath: box, IsArchive: true, Size: 500})
	if m.peekCurDir != "" || m.peekFor != nil {
		t.Fatalf("from the tab: in %q", m.peekCurDir)
	}
}

// On a phone, what the edge says is enough to open a release.
func TestOpenAReleaseByTouch(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		for _, h := range []int{37, 21} {
			m, _, _ := ubwOnCloud(t, 42, h)
			open := i18n.T("↵ Compare · o Open · i Look · ␣ Mark · A All · Esc Back")
			open = strings.Split(open, " · ")[1] // "o Open"
			press := func(text string) {
				t.Helper()
				lines := strings.Split(screen(m), "\n")
				for y, l := range lines {
					if x := strings.Index(l, text); x >= 0 {
						rest(m)
						_, cmd := m.Update(tea.MouseMsg{X: len([]rune(l[:x])), Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
						follow(m, cmd)
						return
					}
				}
				t.Fatalf("no %q at 42x%d:\n%s", text, h, screen(m))
			}
			press(open)
			if m.modal != ModalRemotePeek || len(m.peekRows) == 0 {
				t.Fatalf("the list: modal %d at 42x%d", m.modal, h)
			}
			keys(m, "esc")
			follow(m, keys(m, "enter"))
			press(open)
			if m.modal != ModalRemotePeek || len(m.peekRows) == 0 {
				t.Fatalf("the comparison: modal %d at 42x%d", m.modal, h)
			}

			// What the edge has no room for is in the text.
			keys(m, "esc", "g", "v")
			before := slices.Clone(m.compare.role[muxVideo])
			_ = m.View()
			at := slices.IndexFunc(m.frame.win.lines, func(l tapLine) bool { return len(l.zones) == 3 && l.zones[0].key == "v" })
			if at < 0 && h == 37 {
				t.Fatalf("v, a and l can't be tapped:\n%s", screen(m))
			}
			if at >= 0 {
				rest(m)
				win := m.frame.win
				m.Update(tea.MouseMsg{X: win.x0 + win.lines[at].zones[0].x0, Y: win.y0 + at, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
				if slices.Equal(m.compare.role[muxVideo], before) {
					t.Errorf("v does nothing when tapped: %q", before)
				}
			}
		}
	})
}

// What both sites say when neither answers stays inside the window.
func TestNeitherSiteAnswers(t *testing.T) {
	m, _ := openModel(t, 42, 60)
	m.compareSearch = func(context.Context, string, compare.SearchOptions) ([]compare.Found, []string, error) {
		return nil, nil, errors.Join(errors.New("search Nyaa: refused"), errors.New("search AnimeTosho: refused"))
	}
	follow(m, m.openCompare([]string{"nyaa:https://nyaa.si/view/5"}))
	follow(m, keys(m, "U", "B", "W", "enter"))
	if got := m.compare.searchErr; got != "search Nyaa: refused · search AnimeTosho: refused" {
		t.Fatalf("says %q", got)
	}
	assertFits(t, m.View(), 42, 60, "both sites refuse")
}

// Loose files of a remote are watched and merged. A transfer would take their
// folder for one of the cloud, so nothing offers it.
func TestOpenAReleaseOnARemote(t *testing.T) {
	const at = "g:Animes/Letra F/UBW"
	m, _ := openModel(t, 42, 60)
	m.modal, m.compare.rows = ModalCompare, []compareRow{{target: at, src: compareSource(at, "UBW", 2, 20, 60, "jpn", "")}}
	m.compare.ctx = t.Context()
	refused := func(where string, tried ...string) {
		t.Helper()
		for _, key := range tried {
			was := m.modal
			m.statusMsg = ""
			if keys(m, key); m.modal != was || len(m.selected) > 0 || !strings.HasPrefix(m.statusMsg, "Only what is in a .tar.enc") {
				t.Errorf("%s in %s leads to modal %d, %d selected, and says %q", key, where, m.modal, len(m.selected), m.statusMsg)
			}
		}
	}
	refused("the comparison", "d", "s")

	releaseOnScreen(m, at)
	wantOnScreen(t, m, "rclone — Files")
	refused("the window", "d", "s", "r", "R", "+")
	keys(m, "enter", "enter")
	refused("the window, on an episode", "enter", "d", "s")
	for _, k := range m.peekKeys() {
		if slices.Contains([]string{"Enter", "d", "s", "r", "R", "+"}, k[0]) {
			t.Errorf("%s is offered: %s", k[0], k[1])
		}
	}
	episode := m.peekRows[m.peekCur].Path
	if keys(m, "M"); !slices.Equal(m.mux.hand, []string{at + "/" + episode}) {
		t.Errorf("M takes %q", m.mux.hand)
	}
	keys(m, "esc")

	// The next one that is opened isn't on a remote.
	releaseOnScreen(m, "Animes/Letra F/UBW")
	if keys(m, "R"); m.modal != ModalDownload {
		t.Errorf("a release of the cloud isn't downloaded: modal %d, %q", m.modal, m.statusMsg)
	}
}
