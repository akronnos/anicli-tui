package tui

import (
	"cmp"
	"path"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/compare"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
)

// What a release has, looked at from the comparison: its files, in the window that
// containers and torrents have for theirs, and the video of one that isn't being
// compared.

// openRelease lists the files of what targets name, which are of one source. Esc
// leads back to the comparison.
func (m *Model) openRelease(name string, targets []string) tea.Cmd {
	c := &m.compare
	kind, at, _, ok := player.Locate(targets[0])
	if !ok {
		return nil
	}
	var cmd tea.Cmd
	switch kind {
	case player.SourceTorrent:
		cmd = m.startTorrentPeek(c.ctx, at, cmp.Or(m.compareTitleOf(paths.FormatNyaaTarget(at, "")), name), 0)
	case player.SourceArchive:
		cmd = m.openRemotePeekModal(m.listedContainer(at))
	default:
		cmd = m.startFolderPeek(c.ctx, name, targets)
	}
	m.peekFor = targets
	if m.peekIndex != nil { // it was read before
		m.goInPeek()
	}
	c.back, m.backTo = m.backTo, ModalCompare
	return cmd
}

// listedContainer is a container as it was listed. Of one that wasn't, what is
// remembered may be old, and the window can change what it has: it is read again.
func (m *Model) listedContainer(target string) archive.RemoteEntry {
	is := func(e archive.RemoteEntry) bool { return e.RemotePath == target }
	if i := slices.IndexFunc(m.remoteEntries, is); i >= 0 {
		return m.remoteEntries[i]
	}
	dir, name := archive.SplitRemoteParent(target)
	if l, ok := m.remoteLists.get(dir); ok {
		if i := slices.IndexFunc(l.entries, is); i >= 0 {
			return l.entries[i]
		}
	}
	delete(m.peekCache, target)
	return archive.RemoteEntry{Name: cmp.Or(name, path.Base(target)), RemotePath: target, IsArchive: true}
}

// releaseName is what a row is called, without where it is from.
func (m *Model) releaseName(r compareRow) string {
	label := m.compareLabel(r, false)
	if badge, name, ok := strings.Cut(label, "] "); ok && strings.HasPrefix(badge, "[") {
		return name
	}
	return label
}

// overCompare tells whether the comparison is on the screen, or under a window that
// leads back to it.
func (m *Model) overCompare() bool {
	return m.modal == ModalCompare || m.modal != ModalNone && (m.backTo == ModalCompare || m.inspectReturnModal == ModalCompare)
}

// inspectRelease shows the video of a release that isn't being compared. What is
// read of it is kept: comparing it doesn't read it again.
func (m *Model) inspectRelease(target string, rel compare.Release) tea.Cmd {
	c := &m.compare
	choice := compare.Join([]compare.Release{rel})[0]
	if src := c.cache[compare.ID(target, choice.Targets)]; src.OK() {
		m.inspectSource(target, src)
		return nil
	}
	m.openInspection(choice.Targets[0])
	m.inspectLoading = true
	seq, inspect, ctx, read, wg := c.seq, m.inspectSeq, c.ctx, m.compareReader(), &m.playWG
	wg.Add(1)
	return func() tea.Msg {
		defer wg.Done()
		src := read(ctx, target, &choice, false)
		if ctx.Err() != nil {
			return nil
		}
		return msgCompareRead{seq: seq, src: src, inspect: inspect}
	}
}

// openInspection opens the window of the inspection over the comparison.
func (m *Model) openInspection(target string) {
	m.inspectSeq++
	m.inspectReturnModal, m.inspectTarget = ModalCompare, target
	m.inspectLoading, m.inspectErr, m.inspectInfo = false, "", nil
	m.modal, m.modalScroll = ModalInspect, 0
}

func (m *Model) inspectSource(target string, src compare.Source) {
	m.openInspection(target)
	m.inspectInfo = &src.Info
}

// showInspection has what was read for the inspection, if it is still wanted.
func (m *Model) showInspection(msg msgCompareRead) {
	if msg.inspect != m.inspectSeq {
		return
	}
	m.inspectLoading, m.inspectErr = false, msg.src.Err
	if msg.src.OK() {
		m.inspectInfo = &msg.src.Info
	}
}
