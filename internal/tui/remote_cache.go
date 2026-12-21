package tui

import (
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
)

// Folder listings for the remote browser. A folder the browser has listed
// shows at once when it is opened again, and unless that listing is fresh
// the folder is listed again in the background, the answer replacing it.
// The folder under a cursor that rests on it is listed ahead, so opening it
// is usually instant too. Every listing is an rclone call that takes up to
// a second or more on Drive.

const (
	// remoteListFresh is how long a listing is shown without listing the
	// folder again. A finished transfer job or a change made through the
	// browser makes every listing stale at once.
	remoteListFresh = 15 * time.Second
	// remoteListCacheMax bounds the number of folders kept.
	remoteListCacheMax = 128
	// remotePrefetchDwell is how long the cursor rests on a folder before
	// that folder is listed ahead.
	remotePrefetchDwell = 300 * time.Millisecond
	// remotePrefetchMax bounds the folders listed ahead at once.
	remotePrefetchMax = 2
)

type remoteListing struct {
	entries []archive.RemoteEntry
	fetched time.Time
	gen     int64 // remoteListCache.gen when fetched
}

type remoteListCache struct {
	byDir    map[string]remoteListing
	inFlight map[string]int64 // folders being listed ahead, with gen when each listing started
	want     string           // the folder the dwell timer waits on
	gen      int64            // bumped when every listing turns stale
	jobsSeen int64            // finished transfer jobs already accounted for
	// forgetPaths asks the next listing to make the listing daemon forget
	// the folder paths it has resolved (archive.RefreshRemoteListings).
	forgetPaths bool
}

type msgRemotePrefetchDwell struct{ dir string }

type msgRemotePrefetchDone struct {
	dir     string
	gen     int64
	entries []archive.RemoteEntry
	err     error
}

// remoteDirKey is the cache key for a remote folder path.
func remoteDirKey(dir string) string {
	dir = strings.TrimSpace(dir)
	for len(dir) > 1 && strings.HasSuffix(dir, "/") && !strings.HasSuffix(dir, ":/") {
		dir = strings.TrimSuffix(dir, "/")
	}
	return dir
}

func (c *remoteListCache) get(dir string) (remoteListing, bool) {
	l, ok := c.byDir[remoteDirKey(dir)]
	return l, ok
}

// fresh reports whether dir has a listing recent enough to show without
// listing the folder again.
func (c *remoteListCache) fresh(dir string, now time.Time) bool {
	l, ok := c.get(dir)
	return ok && l.gen == c.gen && now.Sub(l.fetched) < remoteListFresh
}

// put keeps dir's listing; gen is c.gen when the listing started, so a
// listing that a change may have overtaken counts as stale, and does not
// replace one that started after the change.
func (c *remoteListCache) put(dir string, entries []archive.RemoteEntry, now time.Time, gen int64) {
	if c.byDir == nil {
		c.byDir = make(map[string]remoteListing)
	}
	key := remoteDirKey(dir)
	old, ok := c.byDir[key]
	if ok && old.gen > gen {
		return
	}
	if !ok && len(c.byDir) >= remoteListCacheMax {
		oldest, oldestAt := "", now
		for k, l := range c.byDir {
			if !l.fetched.After(oldestAt) {
				oldest, oldestAt = k, l.fetched
			}
		}
		delete(c.byDir, oldest)
	}
	c.byDir[key] = remoteListing{entries: entries, fetched: now, gen: gen}
}

// staleAll marks every listing stale: they still show at once, but their
// folders are listed again.
func (c *remoteListCache) staleAll() {
	c.gen++
}

// clear drops every listing, for a change to the remotes they are of.
func (c *remoteListCache) clear() {
	c.staleAll()
	c.byDir = nil
}

// forget marks every listing stale, and has the next listing start from
// fresh folder paths too: for an explicit refresh, and after folders were
// created, renamed or deleted.
func (c *remoteListCache) forget() {
	c.staleAll()
	c.forgetPaths = true
}

// takeForget reports, once, whether a listing should first make the listing
// daemon forget the folder paths it has resolved.
func (c *remoteListCache) takeForget() bool {
	f := c.forgetPaths
	c.forgetPaths = false
	return f
}

// syncJobs marks every listing stale when a transfer job finished since the
// last call: an upload or a sync may have changed any folder.
func (c *remoteListCache) syncJobs(finished int64) {
	if finished != c.jobsSeen {
		c.jobsSeen = finished
		c.staleAll()
	}
}

// focusedRemoteFolder is the folder under the remote browser's cursor, or
// "" when the browser is not in view or the cursor is not on a folder.
func (m *Model) focusedRemoteFolder() string {
	if m.tab != TabRemote || m.modal != ModalNone || m.remoteCur < 0 || m.remoteCur >= len(m.remoteVis) {
		return ""
	}
	e := m.remoteVis[m.remoteCur]
	if !e.IsDir {
		return ""
	}
	return remoteDirKey(e.RemotePath)
}

// syncRemotePrefetch starts the dwell timer when the cursor comes to rest
// on a folder whose listing the browser lacks.
func (m *Model) syncRemotePrefetch() tea.Cmd {
	dir := m.focusedRemoteFolder()
	if dir == m.remoteLists.want {
		return nil
	}
	m.remoteLists.want = dir
	if _, busy := m.remoteLists.inFlight[dir]; dir == "" || busy {
		return nil
	}
	m.remoteLists.syncJobs(m.jobsFinished.Load())
	if m.remoteLists.fresh(dir, time.Now()) {
		return nil
	}
	return tea.Tick(remotePrefetchDwell, func(time.Time) tea.Msg { return msgRemotePrefetchDwell{dir: dir} })
}

func (m *Model) onRemotePrefetchDwell(msg msgRemotePrefetchDwell) tea.Cmd {
	c := &m.remoteLists
	if _, busy := c.inFlight[msg.dir]; msg.dir == "" || msg.dir != c.want || busy || len(c.inFlight) >= remotePrefetchMax {
		return nil
	}
	c.syncJobs(m.jobsFinished.Load())
	if c.fresh(msg.dir, time.Now()) {
		return nil
	}
	if c.inFlight == nil {
		c.inFlight = make(map[string]int64)
	}
	c.inFlight[msg.dir] = c.gen
	dir, gen := msg.dir, c.gen
	list := m.remoteLister(c.takeForget())
	return func() tea.Msg {
		entries, err := list(dir)
		return msgRemotePrefetchDone{dir: dir, gen: gen, entries: entries, err: err}
	}
}

func (m *Model) onRemotePrefetchDone(msg msgRemotePrefetchDone) {
	delete(m.remoteLists.inFlight, msg.dir)
	if msg.err == nil {
		m.remoteLists.put(msg.dir, msg.entries, time.Now(), msg.gen)
	}
	// The browser opened this folder while it was being listed ahead, and
	// waits for this answer instead of asking again.
	if m.remoteAwait != "" && m.remoteAwait == msg.dir {
		m.remoteAwait = ""
		m.handleRemoteListMsg(msgRemoteListDone{seq: m.remoteSeq, gen: msg.gen, dir: m.remoteDir, entries: msg.entries, err: msg.err})
	}
}

// remoteLister returns a function listing a remote folder with the current
// settings, safe to run off the UI goroutine. With forget, the listing daemon
// first drops the folder paths it has resolved.
func (m *Model) remoteLister(forget bool) func(dir string) ([]archive.RemoteEntry, error) {
	ctx := m.ctx
	if fn := m.remoteListFn; fn != nil {
		return func(dir string) ([]archive.RemoteEntry, error) { return fn(ctx, dir, forget) }
	}
	bin := m.settings.RcloneBin
	flags := append([]string(nil), m.settings.RcloneFlags...)
	return func(dir string) ([]archive.RemoteEntry, error) {
		if forget {
			archive.RefreshRemoteListings(ctx)
		}
		return archive.ListRemote(ctx, archive.ListOptions{
			RemoteDir:   dir,
			RcloneBin:   bin,
			RcloneFlags: flags,
		})
	}
}
