package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/releases"
)

// relSuggesting is what the user may want to wait for, going by the backup and
// their list. It is worked out while the window of the releases is open.
type relSuggesting struct {
	found  []releases.Suggestion
	of     *backup.Report // what found goes by; nil until it was worked out
	busy   bool
	stale  bool // something was decided since
	cur    int
	marked map[int64]bool // some of found, by MAL number
	adding int            // how many are being put on the list
	err    string
}

type msgSuggestions struct {
	of    *backup.Report
	found []releases.Suggestion
	err   error
}

type msgSuggestedAdded struct {
	added []releases.Wait
	err   error
}

// suggestTick works the suggestions out again once there is reason to. While
// the backup is being read, much would seem not to be in it.
func (m *Model) suggestTick() tea.Cmd {
	s := &m.releases.suggest
	if m.modal != ModalReleases || s.busy || !s.stale && s.of == m.backup.marks {
		return nil
	}
	return m.cmdSuggest()
}

func (m *Model) cmdSuggest() tea.Cmd {
	s, of, store := &m.releases.suggest, m.backup.marks, m.releases.store
	s.stale = true
	if s.busy || store == nil || of == nil || m.backup.feed != nil {
		return nil
	}
	s.busy, s.stale = true, false
	return func() tea.Msg {
		known, err := store.All()
		if err != nil {
			return msgSuggestions{of: of, err: err}
		}
		return msgSuggestions{of: of, found: releases.Suggest(of, known, time.Now())}
	}
}

func (m *Model) onSuggestions(msg msgSuggestions) {
	s := &m.releases.suggest
	s.busy, s.of = false, msg.of
	if msg.err != nil { // the list says so, too
		s.err = msg.err.Error()
		return
	}
	on := int64(0)
	if s.cur < len(s.found) {
		on = s.found[s.cur].MAL
	}
	s.found = msg.found
	if i := slices.IndexFunc(s.found, func(f releases.Suggestion) bool { return f.MAL == on }); i >= 0 {
		s.cur = i
	}
	s.cur = max(0, min(s.cur, len(s.found)-1))
}

// openSuggestions shows them. What the backup has may not be known by its
// name alone: AniList is asked, as the window of the backup does.
func (m *Model) openSuggestions() tea.Cmd {
	r := &m.releases
	r.view, r.help, m.modalScroll = relSuggest, false, 0
	r.suggest.cur, r.suggest.marked, r.suggest.err = 0, nil, ""
	if m.backup.marks == nil {
		return nil
	}
	return tea.Batch(m.askSeasons(), m.cmdSuggest())
}

// picked are the marked ones, or the one in focus.
func (s *relSuggesting) picked() []releases.Suggestion {
	var out []releases.Suggestion
	for _, f := range s.found {
		if s.marked[f.MAL] {
			out = append(out, f)
		}
	}
	if len(out) == 0 && s.cur < len(s.found) {
		out = append(out, s.found[s.cur])
	}
	return out
}

// handleRelSuggestKey does what key is for. The keys that move, and those
// that close the window, are the same in all of its lists: it leaves them.
func (m *Model) handleRelSuggestKey(key string) (cmd tea.Cmd, done bool) {
	r := &m.releases
	s := &r.suggest
	switch key {
	case "esc", "backspace", "left", "h", "s":
		r.view, m.modalScroll = relList, 0
	case "D": // they go by it
		return m.openBackup(), true
	case " ":
		if s.cur < len(s.found) {
			s.mark(s.found[s.cur:s.cur+1], !s.marked[s.found[s.cur].MAL])
			r.move(1)
		}
	case "a", "A":
		s.mark(s.found, slices.ContainsFunc(s.found, func(f releases.Suggestion) bool { return !s.marked[f.MAL] }))
	case "enter":
		some := s.picked()
		if len(some) == 0 || s.adding > 0 {
			break
		}
		s.adding, s.err = len(some), ""
		ctx, store := m.ctx, r.store
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			added, err := store.AddSuggested(ctx, some)
			return msgSuggestedAdded{added, err}
		}, true
	case "x", "delete":
		return m.refuseSuggested(), true
	default:
		return nil, false
	}
	return nil, true
}

func (s *relSuggesting) mark(some []releases.Suggestion, on bool) {
	if s.marked == nil {
		s.marked = make(map[int64]bool)
	}
	for _, f := range some {
		s.marked[f.MAL] = on
	}
}

func (m *Model) refuseSuggested() tea.Cmd {
	r := &m.releases
	s := &r.suggest
	some := s.picked()
	if len(some) == 0 || s.adding > 0 {
		return nil
	}
	if err := r.store.Refuse(some); err != nil {
		m.setToast(err.Error(), true)
		return nil
	}
	s.found = slices.DeleteFunc(slices.Clone(s.found), func(f releases.Suggestion) bool {
		return slices.ContainsFunc(some, func(p releases.Suggestion) bool { return p.MAL == f.MAL })
	})
	s.cur, s.marked = max(0, min(s.cur, len(s.found)-1)), nil
	what := some[0].Name + " não será mais sugerido"
	if len(some) > 1 {
		what = fmt.Sprintf("%d animes não serão mais sugeridos", len(some))
	}
	m.setToast(what, false)
	return m.cmdSuggest()
}

func (m *Model) onSuggestedAdded(msg msgSuggestedAdded) tea.Cmd {
	r := &m.releases
	s := &r.suggest
	s.adding, s.marked = 0, nil
	if msg.err != nil {
		s.err = "O AniList não respondeu: " + strings.TrimPrefix(msg.err.Error(), "AniList: ")
	} else if r.view == relSuggest {
		r.view, m.modalScroll = relList, 0
	}
	m.refreshReleases()
	cmds := []tea.Cmd{m.cmdSuggest()}
	ids := make([]string, len(msg.added))
	for i, w := range msg.added {
		ids[i] = w.ID
	}
	switch len(ids) {
	case 0:
	case 1:
		m.setToast("Esperando o BD de "+msg.added[0].Name()+" · e muda o que serve", false)
	default:
		m.setToast(fmt.Sprintf("Esperando o BD de %d animes · e muda o que serve", len(ids)), false)
	}
	if len(ids) > 0 {
		r.cur = max(0, slices.IndexFunc(r.waits, func(w releases.Wait) bool { return w.ID == ids[0] }))
		cmds = append(cmds, m.searchReleases(ids, true))
	}
	return tea.Batch(cmds...)
}

// suggestLine tells that there are suggestions. It stays above the list,
// whatever part of that is on screen.
func (r *releasesState) suggestLine() []string {
	n := len(r.suggest.found)
	if n == 0 {
		return nil
	}
	text := " uma sugestão do que esperar"
	if n > 1 {
		text = fmt.Sprintf(" %d sugestões do que esperar", n)
	}
	line := []string{styleKey.Render("s") + styleCyan.Render(text)}
	if !r.short {
		line = append(line, "")
	}
	return line
}

const suggestWhat = "O que o seu backup só tem em WEB ou em DVD, e o que acabou nos últimos 2 anos e não está nele."

func (m *Model) viewRelSuggest(w, h, boxW int) string {
	r := &m.releases
	s := &r.suggest
	title := "Sugestões"
	if s.busy && s.of == nil || s.adding > 0 {
		title = m.spin() + " " + title
	}
	if r.help {
		return m.renderListModal(w, h, boxW, title, append(keyLines(r.keys()), "", styleMuted.Render(suggestWhat)), "? Voltar · Esc", inView{first: -1})
	}
	var lines []string
	if s.err != "" {
		lines = append(lines, styleRed.Render(glyphErr+" "+s.err), "")
	}
	say := func(text string) string {
		return m.renderListModal(w, h, boxW, title, append(lines, styleRowNormal.Render(text)), "Esc Voltar", inView{first: -1})
	}
	switch {
	case len(s.found) > 0:
	case m.backup.feed != nil && s.of == nil:
		return say("Lendo o backup…")
	case m.backup.marks == nil:
		return say("As sugestões saem da comparação do backup com a sua lista do MAL, e o backup ainda não foi lido neste aparelho: D o lê.")
	case s.of == nil:
		return say("Comparando…")
	case !m.malConnected:
		return say("Nada por enquanto. Com o MyAnimeList conectado (4), aparece também o que acabou há pouco e não está no backup.")
	default:
		return say("Nada a sugerir: tudo o que acabou nos últimos 2 anos está no backup, em BD, ou você já decidiu.")
	}
	if !r.short {
		lines = append(lines, keyLine(r.keys()), "", styleMuted.Render(suggestWhat), "")
	}
	there := slices.IndexFunc(s.found, func(f releases.Suggestion) bool { return f.From == releases.Untold })
	if there < 0 {
		there = len(s.found)
	}
	keep := inView{first: -1, top: s.cur == 0}
	for i, f := range s.found {
		switch {
		case i == there:
			if i > 0 {
				lines = append(lines, "")
			}
			lines = append(lines, styleSection.Render(fmt.Sprintf("Fora do backup (%d)", len(s.found)-there)))
		case i == 0:
			lines = append(lines, styleSection.Render(fmt.Sprintf("No backup, sem BD (%d)", there)))
		}
		name := f.Name
		if s.marked[f.MAL] {
			name = glyphChecked + " " + name
		}
		mark, st := "  ", styleRowNormal
		if i == s.cur {
			keep.first = len(lines)
			mark, st = "› ", styleAccent
		}
		lines = append(lines, st.Render(mark+name), styleMuted.Render("  "+f.Why()))
		if i == s.cur {
			keep.last = len(lines) - 1
		}
	}
	n := 0
	for _, on := range s.marked {
		if on {
			n++
		}
	}
	act := "↵ Esperar"
	switch {
	case s.adding > 0:
		act = "Adicionando…"
	case n > 0:
		act = fmt.Sprintf("↵ Esperar os %d", n)
		if n == 1 {
			act = "↵ Esperar o marcado"
		}
	}
	acts := []string{act}
	if !r.short { // else there is room for how to see the keys, or for this
		acts = append(acts, "␣ Marcar")
	}
	return m.renderListModal(w, h, boxW, title, lines, r.hint(acts...), keep)
}
