package tui

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/config"
	"anicli-tui/internal/gdrive"
	"anicli-tui/internal/i18n"
)

// rcloneRemotes are the remotes that rclone knows, to choose from wherever one
// is typed.
type rcloneRemotes struct {
	seq    int
	looked bool
	known  []gdrive.Remote
	err    string
}

type msgRcloneRemotes struct {
	seq   int
	known []gdrive.Remote
	err   error
}

// cmdRcloneRemotes looks at them again: some may have been made meanwhile.
func (m *Model) cmdRcloneRemotes() tea.Cmd {
	m.rcloneHas.seq++
	seq, ctx, r := m.rcloneHas.seq, m.ctx, m.rclone()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		known, err := r.Remotes(ctx)
		return msgRcloneRemotes{seq, known, err}
	}
}

func (m *Model) rcloneRemotesMsg(msg msgRcloneRemotes) {
	has := &m.rcloneHas
	if msg.seq != has.seq {
		return
	}
	has.looked, has.known, has.err = true, msg.known, ""
	if msg.err != nil {
		has.err = msg.err.Error()
	}
}

// remoteChoice is one that can be chosen instead of being typed.
type remoteChoice struct {
	target string
	about  string
}

// The fields where a remote is typed, besides those of the settings, which are
// called as these are.
const (
	fieldAdd         = "add"
	fieldDestination = "destination"
)

// remoteField is the field in focus, if a remote is typed there.
func (m *Model) remoteField() string {
	switch m.modal {
	case ModalEditSetting:
		switch m.editSettingKey {
		case "default_remote", "second_copy", "temp_remote", "sync_remote":
			return m.editSettingKey
		}
	case ModalRemotes:
		if m.remotes.adding {
			return fieldAdd
		}
	case ModalAppSync:
		if m.syncFocus == 0 {
			return "sync_remote"
		}
	case ModalStream:
		if m.streamFocus == 1 {
			return fieldDestination
		}
	case ModalMux:
		if m.mux.phase == muxForm && m.mux.focus == mfRemote {
			return fieldDestination
		}
	}
	return ""
}

// remoteChoices are those that make sense in a field, with the folder that they
// usually have there.
func (m *Model) remoteChoices(field string) (out []remoteChoice) {
	backup := m.settings.Remotes()
	if field == "default_remote" { // the backup's change places
		for _, r := range backup {
			out = append(out, remoteChoice{r, i18n.T("of the backup")})
		}
	}
	for _, r := range m.rcloneHas.known {
		target := r.Name + ":" + gdrive.FolderFor(m.settings)
		at := slices.IndexFunc(backup, func(b string) bool { return gdrive.NameOf(b) == r.Name })
		switch {
		case field == "temp_remote":
			target = r.Name + ":.anicli-tmp"
		case field == "sync_remote":
			if at == 0 {
				continue // where it is when nothing is said
			} else if at > 0 {
				target = backup[at]
			}
			target = config.SyncFolder(target)
		case at >= 0:
			continue
		}
		out = append(out, remoteChoice{target, r.Kind()})
	}
	return out
}

// wholeRemote is what was typed in a field, where the name of a remote is
// enough.
func (m *Model) wholeRemote(field, typed string) string {
	for _, c := range m.remoteChoices(field) {
		if typed != "" && gdrive.NameOf(c.target) == typed {
			return c.target
		}
	}
	return typed
}

// remotePick is where ↑↓ are, in the list below a field: at what was typed (0)
// or at a choice.
type remotePick struct {
	cur   int
	typed string
}

// pickRemote has a key change the field where a remote is typed: ↑↓ go through
// the choices and put them there, where they can still be changed.
func (m *Model) pickRemote(in *textinput.Model, msg tea.KeyMsg) tea.Cmd {
	p, all := &m.pick, m.remoteChoices(m.remoteField())
	to := p.cur
	switch msg.String() {
	case "up", "shift+tab":
		to = max(0, p.cur-1)
	case "down", "tab":
		to = min(p.cur+1, len(all))
	default:
		before := in.Value()
		next, cmd := in.Update(msg)
		if *in = next; in.Value() != before {
			p.cur = 0
		}
		return cmd
	}
	m.pickAt(in, to)
	return nil
}

// pickAt chooses one, counting from 1, or goes back to what was typed.
func (m *Model) pickAt(in *textinput.Model, to int) {
	p, all := &m.pick, m.remoteChoices(m.remoteField())
	if to == p.cur || to > len(all) {
		return
	}
	if p.cur == 0 {
		p.typed = in.Value()
	}
	if p.cur = to; to == 0 {
		in.SetValue(p.typed)
	} else {
		in.SetValue(all[to-1].target)
	}
	in.CursorEnd()
}

// pickLines draws the choices below the lines that the window has, and tells
// which of all of them the window has to show.
func (m *Model) pickLines(lines []string, innerW int) ([]string, inView) {
	has, all := &m.rcloneHas, m.remoteChoices(m.remoteField())
	at := inView{first: len(lines) - 1, last: len(lines) - 1} // the field
	lines[at.first] = tapRow(0, "") + lines[at.first]
	lines = append(lines, rowsEnd)
	if old := m.settings.DefaultRemote; old != "" && m.remoteField() == "default_remote" {
		to := m.wholeRemote("default_remote", strings.TrimSpace(m.editSettingIn.Value()))
		if to != "" && !slices.Contains(m.settings.Remotes(), to) {
			lines = append(lines, wrapped(styleAmber, i18n.F("⚠ It takes the place of %s, which is then no longer part of the backup. The window of the remotes (o in the Remote tab) adds one instead.", old), innerW, 0)...)
			at.last = len(lines) - 1
			lines = append(lines, "")
		}
	}
	switch {
	case has.err != "":
		return append(lines, wrapped(styleAmber, "⚠ "+has.err, innerW, 0)...), at
	case !has.looked:
		return append(lines, styleDim.Render(i18n.T("Looking at rclone's remotes…"))), at
	case len(all) == 0:
		return append(lines, wrapped(styleDim, i18n.T("rclone has no other remote. Sign in to a Google Drive with n in the window of the remotes (o in the Remote tab); rclone config makes those of other services."), innerW, 0)...), at
	}
	lines = append(lines, styleMuted.Render(i18n.T("Or choose it with ↑↓:")))
	for i, c := range all {
		head, style, first := "  ", styleRowNormal, len(lines)
		if m.pick.cur == i+1 {
			head, style = "› ", styleAccent
		}
		row, about := head+c.target, " · "+c.about
		if ansi.StringWidth(row+about) <= innerW {
			lines = append(lines, style.Render(row)+styleDim.Render(about))
		} else {
			lines = append(lines, wrapped(style, row, innerW, 0)...)
		}
		lines[first] = tapRow(i+1, "enter") + lines[first]
		if m.pick.cur == i+1 {
			at = inView{first: first, last: len(lines) - 1}
		}
	}
	return lines, at
}

// cycleRemote has ←→ go through choices, in a window where ↑↓ change the field.
// It reports whether it did: in what was typed, they move the cursor.
func cycleRemote(in *textinput.Model, key string, choices []string) bool {
	at := slices.Index(choices, strings.TrimSpace(in.Value()))
	if len(choices) < 2 || at < 0 {
		return false
	}
	step := 1
	if key == "left" {
		step = len(choices) - 1
	}
	in.SetValue(choices[(at+step)%len(choices)])
	in.CursorEnd()
	return true
}

// targets are the choices of a field alone.
func (m *Model) targets(field string) (out []string) {
	for _, c := range m.remoteChoices(field) {
		out = append(out, c.target)
	}
	return out
}
