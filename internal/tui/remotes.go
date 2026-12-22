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
)

// remotesState is the window with the remotes the backup is spread over.
type remotesState struct {
	cur    int
	adding bool
	in     textinput.Model
	room   map[string]remoteRoom
	seq    int

	emptied map[string]time.Time // remotes whose trash was emptied, and when
}

// remoteRoom is what a remote says of its space.
type remoteRoom struct {
	said  string
	trash int64 // in the trash
}

type msgRemoteRoom struct {
	seq  int
	room map[string]remoteRoom
}

func (m *Model) openRemotes() tea.Cmd {
	m.modal = ModalRemotes
	m.modalScroll = 0
	r := &m.remotes
	r.cur, r.adding = 0, false
	if r.in.Placeholder == "" {
		r.in = textinput.New()
		r.in.Prompt = ""
		r.in.Placeholder = "ex.: gdrive2:Animes"
		r.in.CharLimit = 256
	}
	if len(m.settings.Remotes()) == 0 {
		m.addRemoteInput()
		return nil
	}
	return m.cmdRemoteRoom()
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
	ctx, ask := m.ctx, m.spaceFn()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		said := make([]remoteRoom, len(remotes))
		var wg sync.WaitGroup
		for i, r := range remotes {
			wg.Go(func() { said[i] = roomOf(ask(ctx, r)) })
		}
		wg.Wait()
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
		return remoteRoom{said: "não respondeu"}
	case err != nil:
		return remoteRoom{said: "espaço livre desconhecido"}
	}
	return remoteRoom{s.String(), s.Trashed}
}

// changeRemotes saves a change to the remotes and has the browser start over.
func (m *Model) changeRemotes(change func(*config.Settings, string) error, r, done string) bool {
	next := m.settings
	if err := change(&next, r); err != nil {
		m.setToast(err.Error(), true)
		return false
	}
	if next.SyncRemote != "" && next.SyncRemote != m.settings.SyncRemote {
		done += " · o sync continua em " + next.SyncRemote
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
			if len(all) == 0 {
				m.modal = ModalNone
			}
		case "enter":
			val := strings.TrimSpace(r.in.Value())
			if m.changeRemotes((*config.Settings).AddRemote, val, val+" agora faz parte do backup") {
				r.adding, r.cur = false, len(all)
				return m, m.cmdRemoteRoom()
			}
		default:
			var cmd tea.Cmd
			r.in, cmd = r.in.Update(msg)
			return m, cmd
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
		r.cur = min(len(all), r.cur+1)
	case "a", "+":
		m.addRemoteInput()
	case "u":
		r.room = nil
		return m, m.cmdRemoteRoom()
	case "enter", " ":
		if focused == "" {
			m.addRemoteInput()
		} else if r.cur > 0 && m.changeRemotes((*config.Settings).SetDefaultRemote, focused, "Os animes novos vão para "+focused) {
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
			title:    "Tirar do backup?",
			lines:    []string{focused, "Os arquivos continuam lá, mas deixam de aparecer no Remoto e na biblioteca."},
			yesLabel: "Tirar",
			danger:   true,
			onYes: func() tea.Cmd {
				if m.changeRemotes((*config.Settings).RemoveRemote, focused, focused+" saiu do backup") {
					r.cur = min(r.cur, len(m.settings.Remotes()))
				}
				return nil
			},
		})
	}
	return m, nil
}

func (m *Model) viewRemotesModal(w, h, boxW, innerW int) string {
	r := &m.remotes
	all := m.settings.Remotes()
	lines := []string{
		styleMuted.Render("Os remotos em que o backup está. Mais de um soma o espaço, e eles aparecem juntos no Remoto e na biblioteca."),
		"",
	}
	keep := inView{first: -1, top: r.cur == 0 && !r.adding}
	row := func(i int, text string) {
		if !r.adding && r.cur == i {
			keep.first, keep.last = len(lines), len(lines)
			lines = append(lines, styleAccent.Render("› "+text))
		} else {
			lines = append(lines, styleRowNormal.Render("  "+text))
		}
	}
	for i, remote := range all {
		star := "  "
		if i == 0 {
			star = "★ "
		}
		row(i, star+remote)
		room := r.room[remote]
		lines = append(lines, styleDim.Render("    "+nonEmptyStr(room.said, "vendo o espaço…")))
		if at, ok := r.emptied[remote]; ok && room.trash > 0 {
			lines = append(lines, styleDim.Render("    lixeira esvaziada às "+at.Format("15:04")+": o Google libera o espaço aos poucos"))
		}
		if !r.adding && r.cur == i {
			if room.trash > 0 {
				lines = append(lines, "    "+styleKey.Render("e")+styleMuted.Render(" Ver e esvaziar a lixeira"))
			}
			keep.last = len(lines) - 1
		}
	}
	hint := "↵ Padrão · a Novo · x Tirar · Esc"
	if r.adding {
		r.in.Width = max(12, innerW-3)
		lines = append(lines, "", styleAccent.Render("› Novo remoto (remoto:pasta):"))
		keep.first, keep.last = len(lines), len(lines)+1
		lines = append(lines, inputView(r.in), styleDim.Render("Ele precisa existir no rclone (rclone config). A pasta é criada no primeiro envio."))
		hint = "↵ Adicionar · Esc Voltar"
	} else {
		row(len(all), "＋ Adicionar remoto")
	}
	if len(all) > 1 {
		lines = append(lines, "", styleMuted.Render("★ recebe os animes novos. O que falta de um anime que já está no backup vai para onde ele está. Ao enviar, dá para escolher outro."))
	}
	return m.renderListModal(w, h, boxW, "Remotos do backup", lines, hint, keep)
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
	in.Placeholder = "(automático: " + m.settings.DefaultRemote + ")"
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

// cycleDestination has ←→ go through the remotes. It reports whether it did:
// with one remote, or a path that was typed, they move the cursor.
func (m *Model) cycleDestination(in *textinput.Model, key string) bool {
	choices := append([]string{""}, m.settings.Remotes()...)
	at := slices.Index(choices, strings.TrimSpace(in.Value()))
	if !m.spread() || at < 0 {
		return false
	}
	step := 1
	if key == "left" {
		step = -1
	}
	in.SetValue(choices[(at+step+len(choices))%len(choices)])
	in.CursorEnd()
	return true
}

func (m *Model) destinationLabel() string {
	if m.spread() {
		return "Destino (←→ escolhe):"
	}
	return "Destino rclone (remote:pasta):"
}

// destinationHint explains the choice made, when there is one.
func (m *Model) destinationHint(in textinput.Model) string {
	if !m.spread() {
		return ""
	}
	if _, chosen := m.destination(in); chosen {
		return "Vai para este, mesmo que o anime esteja em outro"
	}
	return "Anime que já está no backup vai para onde ele está"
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
