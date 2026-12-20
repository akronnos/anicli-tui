package tui

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
)

// fakeRemote stands in for the rclone listings of a remote.
type fakeRemote struct {
	mu    sync.Mutex
	dirs  map[string][]archive.RemoteEntry
	calls []string // folders listed; "!" marks a listing that forgot paths first
}

func (f *fakeRemote) list(_ context.Context, dir string, forget bool) ([]archive.RemoteEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := dir
	if forget {
		call = "!" + dir
	}
	f.calls = append(f.calls, call)
	entries, ok := f.dirs[dir]
	if !ok {
		return nil, errors.New("directory not found")
	}
	return append([]archive.RemoteEntry(nil), entries...), nil
}

func (f *fakeRemote) set(dir string, entries ...archive.RemoteEntry) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dirs[dir] = entries
}

func (f *fakeRemote) callLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func remoteDirEntry(parent, name string) archive.RemoteEntry {
	return archive.RemoteEntry{Name: name, RelPath: name, RemotePath: parent + "/" + name, IsDir: true}
}

func remoteArchEntry(parent, name string) archive.RemoteEntry {
	return archive.RemoteEntry{Name: name, RelPath: name, RemotePath: parent + "/" + name, IsArchive: true, Size: 1024}
}

func newRemoteBrowserModel(t *testing.T, f *fakeRemote) *Model {
	t.Helper()
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	m := NewModel(context.Background())
	t.Cleanup(m.cancelAllJobs)
	m.width, m.height = 100, 30
	m.authLoading = false
	m.tab = TabRemote
	m.remoteListFn = f.list
	return m
}

// deliver runs a command and hands its message to the model, as Bubble Tea
// would.
func deliver(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		t.Fatal("expected a command")
	}
	if msg := cmd(); msg != nil {
		m.Update(msg)
	}
}

func shownNames(m *Model) []string {
	names := make([]string, 0, len(m.remoteVis))
	for _, e := range m.remoteVis {
		names = append(names, e.Name)
	}
	return names
}

// A folder listed ahead before a change (here a finished upload) does not
// serve an opening after it: the folder is listed again, and the older
// answer, arriving late, neither shows nor replaces the newer one.
func TestRemoteBrowserRelistsFolderListedAheadBeforeAChange(t *testing.T) {
	f := &fakeRemote{dirs: map[string][]archive.RemoteEntry{}}
	f.set("gdrive:B", remoteDirEntry("gdrive:B", "Letra A"))
	f.set("gdrive:B/Letra A", remoteArchEntry("gdrive:B/Letra A", "A1.tar.enc"))
	m := newRemoteBrowserModel(t, f)
	deliver(t, m, m.loadRemoteDir("gdrive:B"))
	m.syncRemotePrefetch()
	ahead := m.onRemotePrefetchDwell(msgRemotePrefetchDwell{dir: "gdrive:B/Letra A"})
	if ahead == nil {
		t.Fatal("folder under the resting cursor not listed ahead")
	}
	early := ahead() // listed before the upload below finishes

	f.set("gdrive:B/Letra A", remoteArchEntry("gdrive:B/Letra A", "A1.tar.enc"), remoteArchEntry("gdrive:B/Letra A", "A2.tar.enc"))
	m.jobsFinished.Add(1)
	cmd := m.loadRemoteDir("gdrive:B/Letra A")
	if cmd == nil || m.remoteAwait != "" {
		t.Fatal("opening waited on a listing that started before the upload finished")
	}
	deliver(t, m, cmd)
	m.Update(early)
	if got := fmt.Sprint(shownNames(m)); got != "[A1.tar.enc A2.tar.enc]" {
		t.Fatalf("shown %s, want the listing made after the upload", got)
	}
	if l, _ := m.remoteLists.get("gdrive:B/Letra A"); len(l.entries) != 2 || !m.remoteLists.fresh("gdrive:B/Letra A", time.Now()) {
		t.Fatalf("the late answer replaced the newer listing: %d entries", len(l.entries))
	}
}

// A folder listed before shows at once; a fresh listing is not asked for
// again, a stale one is, and the answer replaces it with the cursor kept on
// its entry. "u" always lists again, after the listing daemon forgets the
// paths it resolved.
func TestRemoteBrowserShowsListedFolderAtOnceAndRefreshesIt(t *testing.T) {
	f := &fakeRemote{dirs: map[string][]archive.RemoteEntry{}}
	f.set("gdrive:B", remoteDirEntry("gdrive:B", "Letra A"), remoteDirEntry("gdrive:B", "Letra B"))
	f.set("gdrive:B/Letra A", remoteArchEntry("gdrive:B/Letra A", "A1.tar.enc"), remoteArchEntry("gdrive:B/Letra A", "A2.tar.enc"))
	m := newRemoteBrowserModel(t, f)

	cmd := m.loadRemoteDir("gdrive:B")
	if !m.remoteLoading {
		t.Fatal("an unlisted folder should load")
	}
	deliver(t, m, cmd)
	deliver(t, m, m.loadRemoteDir("gdrive:B/Letra A"))
	if got := fmt.Sprint(shownNames(m)); got != "[A1.tar.enc A2.tar.enc]" {
		t.Fatalf("shown %s", got)
	}

	// Back up: the parent shows at once, focused on the folder just left.
	calls := len(f.callLog())
	if cmd := m.loadRemoteDirFocus("gdrive:B", "Letra A"); cmd != nil {
		t.Fatal("a fresh listing should not be listed again")
	}
	if m.remoteLoading || m.remoteVis[m.remoteCur].Name != "Letra A" || len(f.callLog()) != calls {
		t.Fatalf("parent not shown from cache: loading=%v cursor=%d calls=%v", m.remoteLoading, m.remoteCur, f.callLog())
	}

	// A finished transfer makes listings stale: shown at once, listed again.
	m.jobsFinished.Add(1)
	cmd = m.loadRemoteDir("gdrive:B/Letra A")
	if cmd == nil || !m.remoteLoading {
		t.Fatal("a stale listing should be listed again")
	}
	if got := fmt.Sprint(shownNames(m)); got != "[A1.tar.enc A2.tar.enc]" {
		t.Fatalf("stale listing not shown while listing again: %s", got)
	}
	m.remoteCur = 1 // the user moves on meanwhile
	f.set("gdrive:B/Letra A", remoteArchEntry("gdrive:B/Letra A", "A0.tar.enc"), remoteArchEntry("gdrive:B/Letra A", "A1.tar.enc"), remoteArchEntry("gdrive:B/Letra A", "A2.tar.enc"))
	deliver(t, m, cmd)
	if got := fmt.Sprint(shownNames(m)); got != "[A0.tar.enc A1.tar.enc A2.tar.enc]" {
		t.Fatalf("fresh listing not shown: %s", got)
	}
	if m.remoteLoading || m.remoteVis[m.remoteCur].Name != "A2.tar.enc" {
		t.Fatalf("cursor left its entry: on %q", m.remoteVis[m.remoteCur].Name)
	}

	// "u" lists the fresh folder again, forgetting resolved paths first.
	_, cmd = m.handleRemoteKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'u'}})
	deliver(t, m, cmd)
	log := f.callLog()
	if last := log[len(log)-1]; last != "!gdrive:B/Letra A" {
		t.Fatalf("u listed %q, want a listing that forgets paths first; calls %v", last, log)
	}
	if m.remoteVis[m.remoteCur].Name != "A2.tar.enc" {
		t.Fatalf("u moved the cursor to %q", m.remoteVis[m.remoteCur].Name)
	}
}

// The folder under a cursor that rests on it is listed ahead, so opening it
// is instant; opened while that listing runs, the browser waits for it
// instead of listing the folder twice.
func TestRemoteBrowserListsFolderUnderRestingCursorAhead(t *testing.T) {
	f := &fakeRemote{dirs: map[string][]archive.RemoteEntry{}}
	f.set("gdrive:B", remoteDirEntry("gdrive:B", "Letra A"), remoteDirEntry("gdrive:B", "Letra B"))
	f.set("gdrive:B/Letra A", remoteArchEntry("gdrive:B/Letra A", "A1.tar.enc"))
	f.set("gdrive:B/Letra B", remoteArchEntry("gdrive:B/Letra B", "B1.tar.enc"))
	m := newRemoteBrowserModel(t, f)

	// Update starts the dwell timer for the folder the listing puts the cursor on.
	if _, cmd := m.Update(m.loadRemoteDir("gdrive:B")()); cmd == nil || m.remoteLists.want != "gdrive:B/Letra A" {
		t.Fatalf("no dwell timer for the folder under the cursor (waiting on %q)", m.remoteLists.want)
	}
	if m.syncRemotePrefetch() != nil {
		t.Fatal("a second timer for the same folder")
	}
	deliver(t, m, m.onRemotePrefetchDwell(msgRemotePrefetchDwell{dir: "gdrive:B/Letra A"}))
	calls := len(f.callLog())
	if cmd := m.loadRemoteDir("gdrive:B/Letra A"); cmd != nil {
		t.Fatal("a folder listed ahead was listed again on opening")
	}
	if got := fmt.Sprint(shownNames(m)); got != "[A1.tar.enc]" || m.remoteLoading || len(f.callLog()) != calls {
		t.Fatalf("folder listed ahead not shown at once: %s loading=%v", got, m.remoteLoading)
	}

	// Opened while its listing ahead still runs: wait for that answer.
	if m.loadRemoteDir("gdrive:B") != nil {
		t.Fatal("parent should be fresh")
	}
	m.remoteCur = 1
	if m.syncRemotePrefetch() == nil {
		t.Fatal("no dwell timer after the cursor moved to another folder")
	}
	ahead := m.onRemotePrefetchDwell(msgRemotePrefetchDwell{dir: "gdrive:B/Letra B"})
	if ahead == nil {
		t.Fatal("folder under the resting cursor not listed ahead")
	}
	if cmd := m.loadRemoteDir("gdrive:B/Letra B"); cmd != nil || !m.remoteLoading {
		t.Fatalf("opening a folder being listed ahead should wait for that listing (cmd=%v loading=%v)", cmd != nil, m.remoteLoading)
	}
	deliver(t, m, ahead)
	if got := fmt.Sprint(shownNames(m)); got != "[B1.tar.enc]" || m.remoteLoading {
		t.Fatalf("listing ahead did not reach the browser: %s loading=%v", got, m.remoteLoading)
	}
	n := 0
	for _, c := range f.callLog() {
		if c == "gdrive:B/Letra B" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("Letra B listed %d times, want once: %v", n, f.callLog())
	}

	// A timer for a folder the cursor has left lists nothing.
	if m.onRemotePrefetchDwell(msgRemotePrefetchDwell{dir: "gdrive:B/Letra A"}) != nil {
		t.Fatal("listed ahead a folder the cursor is no longer on")
	}
}

func TestRemoteListCacheBoundsAndStaleness(t *testing.T) {
	for in, want := range map[string]string{
		"gdrive:B/":        "gdrive:B",
		" gdrive:B/x// ":   "gdrive:B/x",
		"gdrive:/":         "gdrive:/",
		"/mnt/backup/":     "/mnt/backup",
		"gdrive:B/Letra A": "gdrive:B/Letra A",
	} {
		if got := remoteDirKey(in); got != want {
			t.Errorf("remoteDirKey(%q) = %q, want %q", in, got, want)
		}
	}

	var c remoteListCache
	now := time.Now()
	for i := 0; i <= remoteListCacheMax; i++ {
		c.put(fmt.Sprintf("r:%d", i), nil, now.Add(time.Duration(i)*time.Millisecond), c.gen)
	}
	if len(c.byDir) != remoteListCacheMax {
		t.Fatalf("cache holds %d folders, want %d", len(c.byDir), remoteListCacheMax)
	}
	if _, ok := c.get("r:0"); ok {
		t.Fatal("the oldest folder was not evicted")
	}
	if !c.fresh("r:5/", now) {
		t.Fatal("a just-listed folder is not fresh")
	}
	if c.fresh("r:5", now.Add(remoteListFresh+time.Second)) {
		t.Fatal("an old listing is still fresh")
	}
	gen := c.gen
	c.staleAll()
	if c.fresh("r:5", now) {
		t.Fatal("staleAll left a listing fresh")
	}
	c.put("r:new", nil, now, gen) // started before the change
	if c.fresh("r:new", now) {
		t.Fatal("a listing that started before a change counts as fresh")
	}
	c.put("r:5", []archive.RemoteEntry{{Name: "new"}}, now, c.gen)
	c.put("r:5", []archive.RemoteEntry{{Name: "old"}}, now.Add(time.Second), gen)
	if l, _ := c.get("r:5"); len(l.entries) != 1 || l.entries[0].Name != "new" || !c.fresh("r:5", now) {
		t.Fatalf("a listing from before a change replaced one from after it: %+v", l.entries)
	}
	c.syncJobs(0)
	g := c.gen
	c.syncJobs(1)
	if c.gen == g {
		t.Fatal("a finished job did not make listings stale")
	}
	c.forget()
	if !c.takeForget() || c.takeForget() {
		t.Fatal("forget must ask exactly one listing to forget resolved paths")
	}
}
