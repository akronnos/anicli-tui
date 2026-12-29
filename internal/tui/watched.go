package tui

import (
	"context"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/watch"
)

// The ✓ of the episodes that were watched, and b, which says by hand that
// they were, or that they weren't.

// listedFile is a row of a list as b sees it.
type listedFile struct {
	key string      // what it is called among the marked ones
	it  player.Item // zero for a folder
}

// fileIcon is the icon of the file it on a list.
func (m *Model) fileIcon(it player.Item) string {
	icon := fileIcon(it.Name, false)
	if icon == glyphVideo && m.watch.Watched(it) {
		return glyphOK
	}
	return icon
}

// seenTag is what the preview says of the file it.
func (m *Model) seenTag(it player.Item, tag string) string {
	if m.watch.Watched(it) {
		return i18n.F("✓ WATCHED · %s", tag)
	}
	return tag
}

// toggleWatched is b on a list: for the marked videos of files, or the one
// in focus where nothing is marked. The marks of those it was for go away.
func (m *Model) toggleWatched(files []listedFile, cur int, marked map[string]bool) {
	var its []player.Item
	var keys []string
	any := false
	for _, f := range files {
		if marked[f.key] {
			any = true
			if player.IsVideo(f.it.Name) {
				its, keys = append(its, f.it), append(keys, f.key)
			}
		}
	}
	if !any {
		if cur < 0 || cur >= len(files) {
			return
		}
		switch f := files[cur]; {
		case f.it.Name == "":
			m.setToast(i18n.T("Open it and mark the episodes: b marks the one in focus, or those marked with Space"), false)
			return
		case !player.IsVideo(f.it.Name):
			m.setToast(i18n.T("It isn't a video"), true)
			return
		default:
			its = append(its, f.it)
		}
	}
	if len(its) == 0 {
		m.setToast(i18n.T("There is no video among the marked ones here"), true)
		return
	}
	for _, k := range keys {
		delete(marked, k)
	}
	m.setWatched(its...)
}

// setWatched has its taken as watched, or as not watched when all of them
// were.
func (m *Model) setWatched(its ...player.Item) {
	if m.watch == nil {
		return
	}
	eps := m.watch.Of(its...)
	if slices.ContainsFunc(eps, func(e watch.Episode) bool { return !e.Watched }) {
		m.markWatched(eps...)
	} else {
		m.unmarkWatched(eps...)
	}
}

func (m *Model) markWatched(eps ...watch.Episode) {
	eps = slices.DeleteFunc(eps, func(e watch.Episode) bool { return e.Watched })
	m.watch.Mark(eps...)
	msg := i18n.T("Watched: ##one")
	if len(eps) > 1 {
		msg = i18n.T("Watched: ##many")
	}
	msg += episodesOf(eps)
	if slices.ContainsFunc(eps, func(e watch.Episode) bool { return len(m.proposalsFor(e.Anime)) > 0 }) {
		if m.modal == ModalWatch {
			msg += i18n.T(" · m updates MAL")
		} else {
			msg += i18n.T(" · W updates MAL")
		}
	}
	m.setToast(msg, false)
}

func (m *Model) unmarkWatched(eps ...watch.Episode) {
	m.watch.Unmark(eps...)
	msg := i18n.T("Not watched: ##one")
	if len(eps) > 1 {
		msg = i18n.T("Not watched: ##many")
	}
	msg += episodesOf(eps)
	if slices.ContainsFunc(eps, func(e watch.Episode) bool { return e.MAL == watch.MALDone }) {
		msg += i18n.T(" · MAL stays as it is")
	}
	m.setToast(msg, false)
}

// episodesOf names eps: "Frieren ep 5", "3 episodes of Frieren".
func episodesOf(eps []watch.Episode) string {
	if len(eps) == 1 {
		return eps[0].Anime + " " + eps[0].Label()
	}
	animes := make(map[string]bool)
	for _, e := range eps {
		animes[strings.ToLower(e.Anime)] = true
	}
	if len(animes) == 1 {
		return i18n.F("%d episodes of %s", len(eps), eps[0].Anime)
	}
	return i18n.F("%d episodes of %d anime", len(eps), len(animes))
}

func (m *Model) watchedFromBrowser() {
	files := make([]listedFile, len(m.visFiles))
	for i, f := range m.visFiles {
		files[i].key = paths.JoinRemote(m.curPath, f.Name)
		if !f.IsDirectory {
			files[i].it = player.CloudFile(files[i].key, f.Size)
		}
	}
	m.toggleWatched(files, m.browserCur, m.selected)
}

func (m *Model) watchedFromSearch() {
	files := make([]listedFile, len(m.gSearchHits))
	for i, h := range m.gSearchHits {
		files[i].key = h.Path
		if looksLikeFilePath(h.Path) {
			files[i].it = player.CloudFile(h.Path, 0)
		}
	}
	m.toggleWatched(files, m.gSearchCur, m.selected)
}

func (m *Model) watchedFromLocal() {
	files := make([]listedFile, len(m.localVis))
	for i, e := range m.localVis {
		files[i].key = paths.FormatLocalTarget(e.Path)
		if !e.IsDir && !archive.IsArchiveName(e.Name) {
			files[i].it = player.LocalFile(e.Path, e.Size)
		}
	}
	m.toggleWatched(files, m.localCur, m.selected)
}

func (m *Model) watchedFromRemote() {
	files := make([]listedFile, len(m.remoteVis))
	for i, e := range m.remoteVis {
		if !e.IsDir && !e.IsArchive { // only containers can be marked here
			files[i].it = player.RemoteFile(e.RemotePath, e.Size)
		}
	}
	m.toggleWatched(files, m.remoteCur, nil)
}

// peekFile is the entry p of the container, torrent or folder on screen.
func (m *Model) peekFile(p string, size int64) player.Item {
	switch m.peekOf {
	case peekTorrent:
		return player.TorrentFile(m.nyaaPeekSource, m.peekIndex.Name, p, size)
	case peekFolder:
		switch kind, at, _, _ := player.Locate(m.peekTargetOf(p)); kind {
		case player.SourceLocal:
			return player.LocalFile(at, size)
		case player.SourceRclone:
			return player.RemoteFile(at, size)
		default:
			return player.CloudFile(at, size)
		}
	}
	it := player.ContainerFile(m.peekTarget, p, size)
	it.Was = m.peekWas[p]
	return it
}

func (m *Model) watchedFromPeek() {
	if m.peekIndex == nil {
		return
	}
	if len(m.peekSelected) == 0 {
		if m.peekCur < len(m.peekRows) {
			f := listedFile{}
			if r := m.peekRows[m.peekCur]; !r.IsDir {
				f.it = m.peekFile(r.Path, r.Size)
			}
			m.toggleWatched([]listedFile{f}, 0, nil)
		}
		return
	}
	var files []listedFile
	for _, e := range m.peekIndex.Entries {
		if !e.IsDir {
			files = append(files, listedFile{e.Path, m.peekFile(e.Path, e.Size)})
		}
	}
	m.toggleWatched(files, -1, m.peekSelected)
}

// --- The window "Continue watching" ---

type msgWatchNext struct {
	c       watch.Continue
	after   []player.Item // what comes after c.Last in its folder
	indexes map[string]*archive.ArchiveIndex
	err     error
}

// watchedNext is b there: the episode that comes next was watched. The one
// after the last has to be looked up.
func (m *Model) watchedNext(c watch.Continue) tea.Cmd {
	w := &m.watchUI
	if !c.Next() {
		m.markWatched(c.Last)
		m.refreshWatch()
		return nil
	}
	if w.looking != "" {
		m.setToast(i18n.F("Still looking for the next of %s", w.looking), false)
		return nil
	}
	if c.Away {
		m.sayAway()
		return nil
	}
	if c.Last.Dir == "" {
		m.setToast(i18n.F("I don't know in which folder the next of %s is", c.Anime), true)
		return nil
	}
	pass := ""
	if player.NeedsFor([]string{c.Last.Dir}).Password {
		if pass = m.effectiveRemotePassword(""); pass == "" {
			m.setToast(i18n.T("The password of the .tar.enc is needed to find the next one: 9 Settings › Default password, ANICLI_PASSWORD, or peek into the container (6 Rem.)"), true)
			return nil
		}
	}
	w.looking = c.Anime
	resolve, opts := m.resolver(pass, nil)
	opts.ListOnly = true
	ctx := m.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		out := msgWatchNext{c: c, indexes: make(map[string]*archive.ArchiveIndex)}
		opts.OnIndex = func(t string, idx *archive.ArchiveIndex) { out.indexes[t] = idx }
		lib, err := resolve(ctx, []string{c.Last.Dir}, opts)
		if err != nil {
			out.err = err
			return out
		}
		defer lib.Close()
		i := player.FocusIndex(lib.Items, c.Last.Target)
		if i < 0 {
			out.err = i18n.Errorf("%s isn't in its folder any more", c.Last.Label())
			return out
		}
		out.after = lib.Items[i+1:]
		return out
	}
}

func (m *Model) handleWatchNext(msg msgWatchNext) {
	m.keepIndexes(msg.indexes)
	if m.watchUI.looking != msg.c.Anime {
		return // u or x came first
	}
	m.watchUI.looking = ""
	if msg.err != nil {
		m.setToast(i18n.F("Couldn't find the next of %s: %s", msg.c.Anime, msg.err), true)
		return
	}
	for _, e := range m.watch.Of(msg.after...) {
		if !e.Watched && !e.Extra() {
			m.markWatched(e)
			m.refreshWatch()
			return
		}
	}
	m.setToast(i18n.F("%s: %s is the last of its folder", msg.c.Anime, msg.c.Last.Label()), false)
}

// unwatchLast is u there: the last one that was watched wasn't. While b looks
// for the next one, it takes that back instead.
func (m *Model) unwatchLast(c watch.Continue) {
	if m.watchUI.looking == c.Anime {
		m.watchUI.looking = ""
		m.setToast(i18n.F("The next of %s stays as it is", c.Anime), false)
		return
	}
	e, ok := m.watch.Back(c)
	switch {
	case ok:
		m.unmarkWatched(e)
		m.refreshWatch()
	case c.InTheMiddle():
		m.setToast(i18n.F("%s %s was left midway: b marks it as watched", c.Anime, c.Last.Label()), false)
	default:
		m.setToast(i18n.F("No episode before this one was watched in %s", c.Anime), false)
	}
}
