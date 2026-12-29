package tui

import (
	"context"
	"path"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/compare"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
)

// peekKind is what the window with the contents of something (ModalRemotePeek) is
// open on. Only in a container are files restored, moved and deleted: from the
// others they are downloaded and sent.
type peekKind int

const (
	peekContainer peekKind = iota
	peekTorrent
	peekFolder // folders and files of a cloud, of this device or of a remote
)

type msgFolderPeek struct {
	seq  int
	what compare.Contents
	err  error
}

// startFolderPeek opens the window on what targets have, which are of one source.
func (m *Model) startFolderPeek(ctx context.Context, name string, targets []string) tea.Cmd {
	if len(targets) == 0 {
		return nil
	}
	if m.peekCancel != nil {
		m.peekCancel()
	}
	m.peekSeq++
	m.peekOf, m.peekFor, m.peekFolder, m.nyaaPeekSource = peekFolder, targets, compare.ContentsOf(targets), ""
	m.peekTarget, m.peekName, m.peekSize = m.peekFolder.Base, name, 0
	m.peekLoose = areLoose(targets)
	m.peekLoading, m.peekErr, m.peekNeedPass = true, "", false
	m.peekIndex, m.peekRows, m.peekSelected = nil, nil, make(map[string]bool)
	m.peekCurDir, m.peekPendingFocus, m.peekCur = "", "", 0
	m.stopEditTyping()
	m.peekFilter, m.peekFilterMode = "", false
	m.peekFilterIn.SetValue("")
	m.peekFilterIn.Blur()
	m.peekStartedAt, m.peekDiscovered = time.Now(), nil
	m.modal, m.modalScroll = ModalRemotePeek, 0

	ctx, m.peekCancel = context.WithCancel(ctx)
	seq, what, opts := m.peekSeq, m.peekFolder, m.resolveOptions()
	return func() tea.Msg {
		what, err := what.List(ctx, opts)
		return msgFolderPeek{seq: seq, what: what, err: err}
	}
}

func (m *Model) handleFolderPeek(msg msgFolderPeek) {
	if msg.seq != m.peekSeq || m.peekOf != peekFolder {
		return
	}
	m.peekLoading, m.peekFolder = false, msg.what
	if m.peekCancel != nil {
		m.peekCancel()
		m.peekCancel = nil
	}
	if msg.err != nil {
		m.peekErr = msg.err.Error()
		return
	}
	idx := &archive.ArchiveIndex{Target: msg.what.Base, Name: m.peekName, TotalFiles: len(msg.what.Files)}
	for _, f := range msg.what.Files {
		idx.Entries = append(idx.Entries, crypto.TarEntryMeta{Path: f.Path, Size: f.Size})
		idx.TotalBytes += f.Size
	}
	m.peekSize, m.peekIndex = idx.TotalBytes, idx
	m.rebuildPeekRows()
	m.goInPeek()
}

// areLoose tells whether targets are on a remote without being in a container.
// These are watched, inspected and merged, but a transfer doesn't take them.
func areLoose(targets []string) bool {
	return slices.ContainsFunc(targets, func(t string) bool {
		kind, _, _, ok := player.Locate(t)
		return ok && kind == player.SourceRclone
	})
}

// tellLoose says why nothing is downloaded or sent.
func (m *Model) tellLoose() {
	m.setToast(i18n.T("Only what is in a .tar.enc can be downloaded or sent from a remote"), true)
}

// peekPlace is where a torrent or a folder is.
func (m *Model) peekPlace() string {
	if m.peekOf == peekTorrent {
		return torrentSiteName(m.nyaaPeekSource)
	}
	if m.peekLoose {
		return "rclone" // as the comparison says
	}
	badge, _, _ := paths.FormatTargetDisplay(m.peekTarget)
	return strings.Trim(badge, "[]")
}

// goInPeek goes to the files that the window was opened for: into the folder that
// they share, and to the first of them.
func (m *Model) goInPeek() {
	targets := m.peekFor
	m.peekFor = nil
	if len(targets) == 0 || m.peekIndex == nil {
		return
	}
	var want []string
	for _, e := range m.peekIndex.Entries {
		if e.IsDir {
			continue
		}
		it := m.peekFile(e.Path, e.Size)
		if m.peekOf == peekTorrent { // targets may do without the torrent's own folder
			it.Rel = strings.TrimPrefix(e.Path, m.peekIndex.Name+"/")
		}
		if m.peekOf == peekFolder || slices.ContainsFunc(targets, func(t string) bool { return player.Selects(t, it) }) {
			want = append(want, e.Path)
		}
	}
	if len(want) == 0 {
		return
	}
	dir := path.Dir(want[0])
	for _, p := range want {
		for dir != "." && !strings.HasPrefix(p, dir+"/") {
			dir = path.Dir(dir)
		}
	}
	if dir != "." {
		m.peekCurDir = dir
		m.rebuildPeekRows()
	}
	m.peekCur = max(0, slices.IndexFunc(m.peekRows, func(r peekRow) bool {
		return slices.ContainsFunc(want, func(p string) bool { return p == r.Path || strings.HasPrefix(p, r.Path+"/") })
	}))
}

// peekTargetOf names what is at p in the window: "" is all of it.
func (m *Model) peekTargetOf(p string) string { return m.peekTargets([]string{p})[0] }

// peekTargets names what is at the paths of sel, or all that there is.
func (m *Model) peekTargets(sel []string) (out []string) {
	if len(sel) == 0 {
		sel = []string{""}
	}
	if m.peekOf == peekFolder {
		sel = m.wholeFolders(sel)
	}
	for _, p := range sel {
		switch m.peekOf {
		case peekTorrent:
			t, title := paths.FormatNyaaTarget(m.nyaaPeekSource, p), m.peekName
			if p != "" {
				title += " › " + p
			}
			m.cacheNyaaTitle(t, title)
			out = append(out, t)
		case peekFolder:
			out = append(out, m.peekFolder.Targets(p)...)
		default:
			out = append(out, paths.FormatRemotePartialTarget(m.peekTarget, p))
		}
	}
	return out
}

// wholeFolders puts a folder in the place of its files where all of them are
// there. A cloud is asked about each target, and refuses who asks too much.
func (m *Model) wholeFolders(files []string) (out []string) {
	if len(files) < 2 || m.peekIndex == nil {
		return files
	}
	if len(files) == len(m.peekIndex.Entries) {
		return []string{""}
	}
	count := func(files []string) map[string]int {
		n := make(map[string]int)
		for _, p := range files {
			for d := path.Dir(p); d != "."; d = path.Dir(d) {
				n[d]++
			}
		}
		return n
	}
	all := make([]string, len(m.peekIndex.Entries))
	for i, e := range m.peekIndex.Entries {
		all[i] = e.Path
	}
	in, of := count(files), count(all)
	for _, p := range files {
		for d := path.Dir(p); d != "." && in[d] == of[d]; d = path.Dir(d) {
			p = d
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}
