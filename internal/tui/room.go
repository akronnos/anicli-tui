package tui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// The windows that start a transfer to this device say whether it fits. The
// disk is asked in the background: under WSL, that starts a Windows program
// the first time.

// roomFresh is how long an answer stands: other transfers use the disk too.
const roomFresh = 5 * time.Second

// roomAsk is what the open window wants to know.
type roomAsk struct {
	dir   string
	bytes int64 // what comes at most, or 0 if that is unknown
	// A restore whose files are known tells it exactly instead.
	idx  *archive.ArchiveIndex
	opts archive.RestoreOptions
	// What an upload re-encodes waits in the temporary folder that temp says.
	temp *transfer.ReencodeOptions
}

// roomSeen is the answer.
type roomSeen struct {
	room transfer.Room
	need int64 // 0 if unknown
	upTo bool  // it may take less: some of it may be there, or get smaller
	// With upTo: need is a guess, and it may take a little more, too.
	about bool
	// If not upTo: the files still to be written, and those of them that fit.
	files, fit int
	temp       string // the folder, if this is about temporary files
}

type msgRoom struct {
	key  string
	seen roomSeen
}

type roomState struct {
	key  string    // the question of the open window
	seen *roomSeen // nil until its answer comes
	at   time.Time
	busy bool
}

func (a roomAsk) key() string {
	return fmt.Sprintf("%s\n%d\n%p\n%v\n%v\n%s", a.dir, a.bytes, a.idx, a.opts.Force, a.temp != nil, strings.Join(a.opts.SelectPaths, "\n"))
}

func (a roomAsk) look() roomSeen {
	if a.temp != nil {
		dir := transfer.ReencodeTempParent(*a.temp)
		return roomSeen{room: transfer.RoomAt(dir), need: a.bytes, upTo: true, temp: dir}
	}
	s := roomSeen{room: transfer.RoomAt(a.dir), need: a.bytes, upTo: true}
	if a.idx != nil {
		s.upTo = false
		s.need, s.files, s.fit = a.idx.Fit(a.opts, s.room)
	}
	return s
}

// roomAsk is what the open window wants to know, if it wants anything.
func (m *Model) roomAsk() (a roomAsk, ok bool) {
	switch s := &m.mux; {
	case m.modal == ModalDownload:
		a := roomAsk{dir: m.downloadDest(), bytes: m.dlBytes}
		if m.dlReencode && !m.settings.FFmpegHTTPInput {
			a.bytes += m.dlLargest // it is there beside what is made of it
		}
		return a, true
	case m.modal == ModalStream && m.streamReencode:
		re := transfer.ReencodeOptionsFromSettings(m.settings)
		return roomAsk{temp: &re, bytes: m.streamTempBytes()}, true
	case m.modal == ModalRemoteRestore:
		sel, idx := m.restoreChosen(), m.restoreIndex
		a := roomAsk{dir: m.restoreDest()}
		switch {
		case idx == nil && len(sel) == 0:
			a.bytes = m.restoreTotal
		case idx != nil && m.restoreReencode:
			largest := int64(0)
			for _, e := range archive.FilterEntries(idx.Entries, sel) {
				a.bytes += e.Size
				if transfer.IsVideoFile(e.Path) {
					largest = max(largest, e.Size)
				}
			}
			if !m.settings.FFmpegHTTPInput {
				a.bytes += largest
			}
		case idx != nil:
			a.idx, a.opts = idx, archive.RestoreOptions{DestDir: a.dir, SelectPaths: sel, Force: m.restoreForce}
		}
		return a, true
	case m.modal == ModalMux && s.phase == muxReview && s.hold != nil:
		if s.req.stream {
			return roomAsk{dir: s.hold.plan.TempDir()}, true
		}
		return roomAsk{dir: s.req.dest}, true
	}
	return roomAsk{}, false
}

// syncRoom asks about the disk of the open window, if what is known of it is
// old or was about something else.
func (m *Model) syncRoom() tea.Cmd {
	ask, ok := m.roomAsk()
	if !ok {
		m.room = roomState{busy: m.room.busy}
		return nil
	}
	if key := ask.key(); key != m.room.key {
		m.room = roomState{key: key, busy: m.room.busy}
	}
	if m.room.busy || m.room.seen != nil && time.Since(m.room.at) < roomFresh {
		return nil
	}
	m.room.busy = true
	key := m.room.key
	return func() tea.Msg { return msgRoom{key: key, seen: ask.look()} }
}

func (m *Model) onRoom(msg msgRoom) {
	m.room.busy = false
	if msg.key == m.room.key {
		m.room.seen, m.room.at = &msg.seen, time.Now()
	}
}

// streamTempBytes is the most that re-encoding for the upload window takes of
// the temporary folder, or 0 if that isn't known: no video gets larger than its
// original, and an upload starts once all of them are ready.
func (m *Model) streamTempBytes() int64 {
	sum := m.streamSizeSum
	if sum == nil {
		return 0
	}
	n := sum.VideoBytes
	if m.settings.TempRemote != "" {
		n = sum.MaxVideoBytes
	}
	switch {
	case m.streamHasNyaa: // torrents stay there until the end
		n += sum.TotalBytes
	case !m.settings.FFmpegHTTPInput:
		n += sum.MaxVideoBytes
	}
	return n
}

// line says whether it fits.
func (s *roomSeen) line() (string, lipgloss.Style) {
	if s.temp != "" {
		return s.tempLine()
	}
	need := i18n.T("it takes ")
	switch {
	case s.about:
		need += i18n.T("about ")
	case s.upTo:
		need += i18n.T("up to ")
	}
	need += transfer.FormatBytes(s.need)
	place := i18n.F("there is room for %s", transfer.FormatBytes(s.room.Bytes))
	switch {
	case !s.upTo && s.files == 0:
		return i18n.T("✓ It is all there already"), styleGreen
	case s.room.Bytes < 0 && s.need == 0:
		return i18n.T("? Unknown free space"), styleMuted
	case s.room.Bytes < 0:
		return i18n.F("? Unknown free space: %s", need), styleMuted
	case s.need == 0:
		return i18n.F("There is room for %s there", transfer.FormatBytes(s.room.Bytes)), styleMuted
	case s.room.Fits(s.need):
		return i18n.F("✓ It fits: %s and %s", need, place), styleGreen
	case s.upTo:
		return i18n.F("! Maybe not everything fits: %s and %s. What fits comes", need, s.room), styleAmber
	case s.fit == 0:
		return i18n.F("✗ It doesn't fit: %s and %s", need, s.room), styleRed
	case s.fit == 1:
		return i18n.F("! Not everything fits: %s and %s. Only 1 file comes, of %d", need, s.room, s.files), styleAmber
	}
	return i18n.F("! Not everything fits: %s and %s. Only %d files come, of %d", need, s.room, s.fit, s.files), styleAmber
}

// tempLine is line for temporary files, without which nothing is sent.
func (s *roomSeen) tempLine() (string, lipgloss.Style) {
	switch free := transfer.FormatBytes(s.room.Bytes); {
	case s.room.Bytes < 0 && s.need == 0:
		return i18n.F("Temporary files in %s", s.temp), styleMuted
	case s.room.Bytes < 0:
		return i18n.F("Temporary files: up to %s in %s", transfer.FormatBytes(s.need), s.temp), styleMuted
	case s.need == 0:
		return i18n.F("Temporary files: there is room for %s", free), styleMuted
	case s.room.Fits(s.need):
		return i18n.F("✓ Temporary files: up to %s, and there is room for %s", transfer.FormatBytes(s.need), free), styleGreen
	}
	return i18n.F("! Temporary files: up to %s in %s, and %s. If they don't fit, nothing is sent", transfer.FormatBytes(s.need), s.temp, s.room), styleAmber
}

// roomLines is that, for the open window.
func (m *Model) roomLines(innerW int) []string {
	if m.room.seen == nil {
		return []string{styleMuted.Render(i18n.F("%s Looking at the free space", m.spin()))}
	}
	text, st := m.room.seen.line()
	if m.modal == ModalDownload && m.dlSizing || m.modal == ModalStream && m.streamSizeLoading {
		text = m.spin() + " " + m.orCloudWait(i18n.T("Adding up the size.")) + " " + text
	}
	return wrapped(st, text, innerW, 0)
}

// roomVerdict tells how to start what the open window is about: to bring only
// what fits, when the window says so. no is why there is nothing to start.
func (m *Model) roomVerdict() (whatFits bool, no string) {
	s := m.room.seen
	if ask, ok := m.roomAsk(); !ok || s == nil || ask.key() != m.room.key || s.room.Fits(s.need) {
		return false, "" // the job looks for itself
	}
	if !s.upTo && s.fit == 0 {
		return false, i18n.T("Nothing fits there: free some space or choose another folder")
	}
	return true, ""
}

// knownBytes is how much targets have in all, or 0 if that isn't known of any
// of them. Nothing is asked of where they are: that is sizeDownload's to do.
func (m *Model) knownBytes(targets []string) int64 {
	var all int64
	for _, raw := range targets {
		pt := paths.ParseTarget(raw)
		var n int64
		var idx *archive.ArchiveIndex
		switch pt.Kind {
		case paths.TargetAnitsu:
			at := strings.Trim(pt.AnitsuPath, "/")
			n = m.folderSizes[at].Bytes
			for _, f := range m.allFiles {
				if !f.IsDirectory && strings.Trim(paths.JoinRemote(m.curPath, f.Name), "/") == at {
					n = f.Size
				}
			}
		case paths.TargetRemotePartial:
			idx = m.peekCache[pt.RemoteArchive]
		case paths.TargetNyaa:
			if m.peekOf == peekTorrent && m.nyaaPeekSource == pt.NyaaSource {
				idx = m.peekIndex
			} else if pt.InnerPath == "" {
				n = m.listedTorrentBytes(pt.Raw)
			}
		}
		if idx != nil {
			for _, e := range archive.FilterEntries(idx.Entries, []string{pt.InnerPath}) {
				n += e.Size
			}
		}
		if n <= 0 {
			return 0
		}
		all += n
	}
	return all
}

// listedTorrentBytes is what the search results say of the torrent target.
func (m *Model) listedTorrentBytes(target string) int64 {
	for _, it := range m.nyaaItems {
		if torrentItemTarget(it) == target {
			return it.SizeBytes
		}
	}
	for _, it := range m.tosho.items {
		if toshoItemTarget(it) == target {
			return it.SizeBytes
		}
	}
	return 0
}
