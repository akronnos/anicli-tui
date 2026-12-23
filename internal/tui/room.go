package tui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"anicli-tui/internal/archive"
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
	return fmt.Sprintf("%s\n%d\n%p\n%v\n%s", a.dir, a.bytes, a.idx, a.opts.Force, strings.Join(a.opts.SelectPaths, "\n"))
}

func (a roomAsk) look() roomSeen {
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
		return roomAsk{dir: m.downloadDest(), bytes: m.dlBytes}, true
	case m.modal == ModalRemoteRestore:
		sel, idx := m.restoreChosen(), m.restoreIndex
		a := roomAsk{dir: m.restoreDest()}
		switch {
		case idx == nil && len(sel) == 0:
			a.bytes = m.restoreTotal
		case idx != nil && m.restoreReencode:
			for _, e := range archive.FilterEntries(idx.Entries, sel) {
				a.bytes += e.Size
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

// line says whether it fits.
func (s *roomSeen) line() (string, lipgloss.Style) {
	need := "são "
	switch {
	case s.about:
		need += "cerca de "
	case s.upTo:
		need += "até "
	}
	need += transfer.FormatBytes(s.need)
	place := "há lugar para " + transfer.FormatBytes(s.room.Bytes)
	switch {
	case !s.upTo && s.files == 0:
		return "✓ Já está tudo lá", styleGreen
	case s.room.Bytes < 0 && s.need == 0:
		return "? Espaço livre desconhecido", styleMuted
	case s.room.Bytes < 0:
		return "? Espaço livre desconhecido: " + need, styleMuted
	case s.need == 0:
		return "Lá " + place, styleMuted
	case s.room.Fits(s.need):
		return "✓ Cabe: " + need + " e " + place, styleGreen
	case s.upTo:
		return fmt.Sprintf("! Pode não caber tudo: %s e %s. Vem o que couber", need, s.room), styleAmber
	case s.fit == 0:
		return fmt.Sprintf("✗ Não cabe: %s e %s", need, s.room), styleRed
	case s.fit == 1:
		return fmt.Sprintf("! Não cabe tudo: %s e %s. Só vem 1 arquivo, de %d", need, s.room, s.files), styleAmber
	}
	return fmt.Sprintf("! Não cabe tudo: %s e %s. Só vêm %d arquivos, de %d", need, s.room, s.fit, s.files), styleAmber
}

// roomLines is that, for the open window.
func (m *Model) roomLines(innerW int) []string {
	if m.room.seen == nil {
		return []string{styleMuted.Render(m.spin() + " Vendo o espaço livre")}
	}
	text, st := m.room.seen.line()
	if m.modal == ModalDownload && m.dlSizing {
		text = m.spin() + " Somando o tamanho. " + text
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
		return false, "Nada cabe lá: libere espaço ou escolha outra pasta"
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
			if m.peekIsTorrent && m.nyaaPeekSource == pt.NyaaSource {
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
