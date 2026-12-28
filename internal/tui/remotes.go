package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/gdrive"
	"anicli-tui/internal/i18n"
)

// remotesState is the window with the remotes the backup is spread over.
type remotesState struct {
	cur    int
	adding bool
	in     textinput.Model
	room   map[string]remoteRoom
	seq    int

	emptied map[string]time.Time // remotes whose trash was emptied, and when
	doubts  map[string]string    // what may be wrong with one that was just made
}

// remoteRoom is what a remote says of its space.
type remoteRoom struct {
	said    string
	trash   int64 // in the trash
	missing bool  // rclone doesn't know it on this device
}

type msgRemoteRoom struct {
	seq  int
	room map[string]remoteRoom
}

func (m *Model) openRemotes() tea.Cmd {
	m.modal = ModalRemotes
	m.modalScroll = 0
	r := &m.remotes
	r.cur, r.adding, r.doubts = 0, false, nil
	if r.in.Placeholder == "" {
		r.in = textinput.New()
		r.in.Prompt = ""
		r.in.CharLimit = 256
	}
	r.in.Placeholder = i18n.T("e.g. gdrive2:Animes")
	if len(m.settings.Remotes()) == 0 {
		return nil // there is no space to look at, only one to add
	}
	return m.cmdRemoteRoom()
}

// openRemotesAt shows the window again, with the remote at i in focus.
func (m *Model) openRemotesAt(i int) {
	m.modal, m.modalScroll = ModalRemotes, 0
	m.remotes.adding, m.remotes.cur = false, i
}

func (m *Model) addRemoteInput() {
	m.remotes.adding = true
	m.remotes.in.SetValue("")
	m.remotes.in.Focus()
}

// cmdRemoteRoom asks the remotes for their free space, all at once.
func (m *Model) cmdRemoteRoom() tea.Cmd {
	m.remotes.seq++
	seq, remotes := m.remotes.seq, m.settings.Remotes()
	ctx, ask, r := m.ctx, m.spaceFn(), m.rclone()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		said, failed := make([]remoteRoom, len(remotes)), make([]bool, len(remotes))
		var wg sync.WaitGroup
		for i, r := range remotes {
			wg.Go(func() {
				room, err := ask(ctx, r)
				said[i], failed[i] = roomOf(room, err), err != nil
			})
		}
		wg.Wait()
		if slices.Contains(failed, true) {
			known, err := r.Remotes(ctx)
			for i, r := range remotes {
				said[i].missing = failed[i] && err == nil && gdrive.Missing(r, known)
			}
		}
		room := make(map[string]remoteRoom)
		for i, r := range remotes {
			room[r] = said[i]
		}
		return msgRemoteRoom{seq: seq, room: room}
	}
}

// spaceFn asks a remote for its space.
func (m *Model) spaceFn() func(ctx context.Context, remote string) (archive.Space, error) {
	if m.remoteSpaceFn != nil {
		return m.remoteSpaceFn
	}
	bin, flags := m.settings.RcloneBin, slices.Clone(m.settings.RcloneFlags)
	return func(ctx context.Context, remote string) (archive.Space, error) {
		return archive.RemoteSpace(ctx, remote, bin, flags)
	}
}

func roomOf(s archive.Space, err error) remoteRoom {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return remoteRoom{said: i18n.T("didn't answer")}
	case err != nil:
		return remoteRoom{said: i18n.T("the free space is unknown")}
	}
	return remoteRoom{said: s.String(), trash: s.Trashed}
}

// changeRemotes saves a change to the remotes and has the browser start over.
func (m *Model) changeRemotes(change func(*config.Settings, string) error, r, done string) bool {
	next := m.settings
	if err := change(&next, r); err != nil {
		m.setToast(err.Error(), true)
		return false
	}
	if next.SyncRemote != "" && next.SyncRemote != m.settings.SyncRemote {
		done += i18n.F(" · the sync stays on %s", next.SyncRemote)
	}
	m.settings = next
	m.saveSettings(done)
	m.remotesChanged()
	return true
}

// remotesChanged goes back to the top of the backup, wherever that is now.
func (m *Model) remotesChanged() {
	archive.SetBackupRemotes(m.settings.Remotes())
	m.remoteLists.clear()
	m.remoteDir = m.settings.DefaultRemote
	m.remoteLoaded = false
}

func (m *Model) handleRemotesKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	r := &m.remotes
	all := m.settings.Remotes()
	if r.adding {
		switch msg.String() {
		case "esc":
			r.adding = false
		case "enter":
			val := m.wholeRemote(fieldAdd, strings.TrimSpace(r.in.Value()))
			if m.changeRemotes((*config.Settings).AddRemote, val, i18n.F("%s is now part of the backup", val)) {
				r.adding, r.cur = false, len(all)
				return m, m.cmdRemoteRoom()
			}
		default:
			return m, m.pickRemote(&r.in, msg)
		}
		return m, nil
	}
	focused := ""
	if r.cur < len(all) {
		focused = all[r.cur]
	}
	switch msg.String() {
	case "esc", "q", "o":
		m.modal = ModalNone
		if m.tab == TabRemote {
			return m, m.ensureRemoteLoaded()
		}
	case "up", "k":
		r.cur = max(0, r.cur-1)
	case "down", "j":
		r.cur = min(len(all)+1, r.cur+1)
	case "n":
		return m, m.openNewRemote(focused)
	case "a", "+":
		m.addRemoteInput()
	case "u":
		r.room = nil
		return m, m.cmdRemoteRoom()
	case "enter", " ":
		if r.cur > len(all) {
			return m, m.openNewRemote("")
		} else if focused == "" {
			m.addRemoteInput()
		} else if r.cur > 0 && m.changeRemotes((*config.Settings).SetDefaultRemote, focused, i18n.F("New anime go to %s", focused)) {
			r.cur = 0
		}
	case "e", "E":
		if focused != "" {
			return m, m.openTrash(focused)
		}
	case "x", "delete":
		if focused == "" {
			break
		}
		m.openConfirm(confirmState{
			title:    i18n.T("Take it off the backup?"),
			lines:    []string{focused, i18n.T("Its files stay there, but aren't shown in Remote and in the library any more.")},
			yesLabel: i18n.T("Take off"),
			danger:   true,
			onYes: func() tea.Cmd {
				if m.changeRemotes((*config.Settings).RemoveRemote, focused, i18n.F("%s is off the backup", focused)) {
					r.cur = min(r.cur, len(m.settings.Remotes()))
				}
				return nil
			},
		})
	}
	return m, nil
}

// remotesKeys says what can be done with the remote in focus, and to get another.
func (m *Model) remotesKeys() [][2]string {
	r := &m.remotes
	if r.adding {
		return nil
	}
	var out [][2]string
	switch n := len(m.settings.Remotes()); {
	case r.cur > n:
		out = [][2]string{{"Enter", i18n.T("signs in to a Google Drive")}}
	case r.cur == n:
		out = [][2]string{{"Enter", i18n.T("adds a remote")}}
	default:
		if r.cur > 0 {
			out = append(out, [2]string{"Enter", i18n.T("new anime go to it")})
		}
		out = append(out, [][2]string{{"e", i18n.T("opens its trash")}, {"x", i18n.T("takes it off the backup")}}...)
	}
	return append(out, [][2]string{{"a", i18n.T("adds a remote")}, {"n", i18n.T("signs in to a Google Drive")}, {"u", i18n.T("asks for the free space again")}}...)
}

func (m *Model) viewRemotesModal(w, h, boxW, innerW int) string {
	r := &m.remotes
	all := m.settings.Remotes()
	lines := []string{
		styleMuted.Render(i18n.T("The remotes that the backup is on. More than one adds up their space, and they are shown together in Remote and in the library.")),
		"",
	}
	keep := inView{first: -1, top: r.cur == 0 && !r.adding}
	row := func(i int, text string) {
		tap := tapRow(i, "enter")
		if r.adding { // the rows are those to choose from
			tap = ""
		}
		if !r.adding && r.cur == i {
			keep.first, keep.last = len(lines), len(lines)
			lines = append(lines, tap+styleAccent.Render("› "+text))
		} else {
			lines = append(lines, tap+styleRowNormal.Render("  "+text))
		}
	}
	for i, remote := range all {
		star := "  "
		if i == 0 {
			star = "★ "
		}
		row(i, star+remote)
		room := r.room[remote]
		if room.missing {
			lines = append(lines, wrapped(styleAmber, "    ⚠ "+i18n.T("rclone doesn't know it on this device: n signs in to it, if it is a Google Drive"), innerW, 0)...)
		} else {
			lines = append(lines, styleDim.Render("    "+nonEmptyStr(room.said, i18n.T("looking at the space…"))))
		}
		if doubts := r.doubts[remote]; doubts != "" {
			lines = append(lines, wrapped(styleAmber, "    ⚠ "+doubts, innerW, 0)...)
		}
		if at, ok := r.emptied[remote]; ok && room.trash > 0 {
			lines = append(lines, styleDim.Render(i18n.F("    trash emptied at %s: Google frees the space little by little", at.Format("15:04"))))
		}
		if !r.adding && r.cur == i {
			if room.trash > 0 {
				lines = append(lines, "    "+tapKey("e", styleKey.Render("e")+styleMuted.Render(i18n.T(" Opening the trash"))))
			}
			keep.last = len(lines) - 1
		}
	}
	hint := i18n.T("↵ Default · a New · x Take off · Esc")
	switch {
	case r.adding:
	case r.cur >= len(all):
		hint = i18n.T("↵ Open · Esc")
	case r.cur == 0: // it is the default already
		hint = i18n.T("a New · x Take off · Esc")
	}
	if r.adding {
		r.in.Width = max(12, innerW-3)
		lines = append(lines, "", styleAccent.Render(i18n.T("› New remote (remote:folder):")))
		lines, keep = m.pickLines(append(lines, inputView(r.in)), innerW)
		lines = append(lines, rowsEnd)
		lines = append(lines, wrapped(styleDim, i18n.T("The folder is created with the first upload."), innerW, 0)...)
		hint = i18n.T("↵ Add · Esc Back")
	} else {
		row(len(all), i18n.T("＋ Add a remote"))
		row(len(all)+1, i18n.T("＋ Sign in to a Google Drive (n)"))
	}
	if len(all) > 1 {
		lines = append(lines, rowsEnd, styleMuted.Render(i18n.T("★ gets the new anime. What an anime of the backup lacks goes to where it is. Another can be chosen when sending.")))
	}
	return m.renderListModal(w, h, boxW, i18n.T("Remotes of the backup"), lines, hint, keep)
}

// --- The destination of an upload ---

// spread reports whether the backup is on more than one remote.
func (m *Model) spread() bool { return len(m.settings.Remotes()) > 1 }

// resetDestination prepares the destination of an upload window. With one
// remote it is filled in; with more, blank means automatic.
func (m *Model) resetDestination(in *textinput.Model) {
	if !m.spread() {
		in.Placeholder = "gdrive:Animes"
		in.SetValue(m.settings.DefaultRemote)
		return
	}
	in.Placeholder = i18n.F("(automatic: %s)", m.settings.DefaultRemote)
	in.SetValue("")
}

// destination is where an upload goes, and whether it was chosen for it.
func (m *Model) destination(in textinput.Model) (dir string, chosen bool) {
	dir = strings.TrimSpace(in.Value())
	if dir == "" && m.spread() {
		return m.settings.DefaultRemote, false
	}
	return dir, m.spread()
}

// destinations are what ←→ go through: what is automatic, the remotes of the
// backup and the others that rclone knows.
func (m *Model) destinations() []string {
	out := slices.Concat(m.settings.Remotes(), m.targets(fieldDestination))
	if m.spread() || m.settings.DefaultRemote == "" {
		out = slices.Insert(out, 0, "")
	}
	return out
}

func (m *Model) destinationLabel() string {
	if len(m.destinations()) > 1 {
		return i18n.T("Destination (←→ chooses):")
	}
	return i18n.T("rclone destination (remote:folder):")
}

// destinationHint explains the choice made, when there is one.
func (m *Model) destinationHint(in textinput.Model) string {
	dir, chosen := m.destination(in)
	backup := m.settings.Remotes()
	switch {
	case dir != "" && len(backup) > 0 && !slices.ContainsFunc(backup, func(r string) bool { return dir == r || strings.HasPrefix(dir, strings.TrimRight(r, "/")+"/") }):
		return i18n.T("Isn't part of the backup: Remote and the library won't show it")
	case !m.spread():
		return ""
	case chosen:
		return i18n.T("Goes to this one, even if the anime is on another")
	}
	return i18n.T("An anime of the backup goes to where it is")
}

// remoteTag names the remotes an entry is on, if that isn't obvious: when
// it isn't only on the default one.
func remoteTag(e archive.RemoteEntry) string {
	all := archive.BackupRemotes()
	on := e.Remotes()
	if len(all) < 2 || len(on) == 0 || len(on) == 1 && on[0] == all[0] {
		return ""
	}
	names := make([]string, len(on))
	for i, r := range on {
		names[i] = shortRemote(r, all)
		if strings.HasPrefix(r, ":") || strings.HasPrefix(r, "/") { // a local folder: its end tells more
			names[i] = truncLeft(names[i], 14)
		}
		names[i] = truncW(names[i], 14)
	}
	return strings.Join(names, "+")
}

// shortRemote is the name of a remote without its folder, unless another has
// the same.
func shortRemote(r string, all []string) string {
	name := func(r string) string {
		if i := strings.LastIndexByte(r, ':'); i > 0 && !strings.HasPrefix(r, ":") {
			return r[:i]
		}
		return r
	}
	for _, o := range all {
		if o != r && name(o) == name(r) {
			return r
		}
	}
	return name(r)
}
