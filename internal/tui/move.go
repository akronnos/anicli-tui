package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

// moveState is the window that asks to which remote of the backup to move what
// is in the Remoto tab (m).
type moveState struct {
	seq     int
	stop    context.CancelFunc // of the looking up
	found   *moveFound         // nil while it is looked up
	cur     int                // in found.to
	forever bool               // the originals go past the trash
}

// moveFound is what was asked to be moved, and where it can go.
type moveFound struct {
	items []archive.Found
	to    []moveTo
}

// moveTo is a remote that something would go to.
type moveTo struct {
	remote  string
	going   []archive.Going // of each item
	errs    []error         // why an item can't go there
	all     archive.Going   // of those that can
	space   archive.Space
	late    bool // it didn't answer about its space
	trash   bool // originals go to a trash, unless told otherwise
	mixed   bool // but not all of them
	byDrive bool // Google could copy by itself
}

type msgMoveFound struct {
	seq   int
	found *moveFound
}

// moveSpaceWait bounds the question of how much space there is: without the
// answer it can be moved too.
const moveSpaceWait = 12 * time.Second

// --- Asking ---

// openMove asks where to move the marked containers, or else what is under the
// cursor.
func (m *Model) openMove() tea.Cmd {
	targets := m.remoteTargets()
	if len(targets) == 0 {
		return nil
	}
	if !m.spread() {
		m.setToast("O backup está em um remoto só: para mover, adicione outro (o, depois a)", true)
		return nil
	}
	s := &m.move
	if s.stop != nil {
		s.stop()
	}
	ctx, stop := context.WithCancel(m.ctx)
	*s = moveState{seq: s.seq + 1, stop: stop}
	m.modal, m.modalScroll = ModalMove, 0
	seq, ask, opts := s.seq, m.spaceFn(), queue.DeleteOptions(m.settings, false)
	return func() tea.Msg {
		defer stop()
		return msgMoveFound{seq, findMoves(ctx, targets, ask, opts)}
	}
}

func findMoves(ctx context.Context, targets []string, ask func(context.Context, string) (archive.Space, error), opts archive.DeleteOptions) *moveFound {
	remotes := archive.BackupRemotes()
	to := make([]moveTo, len(remotes))
	var wg sync.WaitGroup
	for i, r := range remotes {
		to[i].remote = r
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, moveSpaceWait)
			defer cancel()
			s, err := ask(ctx, r)
			if err != nil {
				s = archive.Space{Free: -1, Total: -1, Used: -1, Trashed: -1}
			}
			to[i].space, to[i].late = s, errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil
		})
	}
	f := &moveFound{items: archive.FindMoves(ctx, targets, opts)}
	wg.Wait()
	for _, t := range to {
		could := false
		for _, it := range f.items {
			var g archive.Going
			err := it.Err
			if err == nil {
				g, err = it.To(t.remote)
				could = could || err != nil || g.Files > 0
			}
			t.going, t.errs = append(t.going, g), append(t.errs, err)
			t.all.Files += g.Files
			t.all.Bytes += g.Bytes
			t.all.Room += g.Room
			for _, r := range g.From {
				if !slices.Contains(t.all.From, r) {
					t.all.From = append(t.all.From, r)
				}
			}
		}
		if !could {
			continue
		}
		gone := false // past any trash
		for _, r := range t.all.From {
			has := archive.HasTrash(ctx, r, opts.RcloneBin, opts.RcloneFlags)
			t.trash, gone = t.trash || has, gone || !has
			t.byDrive = t.byDrive || archive.GoogleMayCopy(ctx, r, t.remote, opts.RcloneBin, opts.RcloneFlags)
		}
		t.mixed = t.trash && gone
		f.to = append(f.to, t)
	}
	return f
}

func (m *Model) handleMoveFound(msg msgMoveFound) {
	s := &m.move
	if msg.seq != s.seq {
		return
	}
	s.found, s.cur = msg.found, 0
	// The first that has room for all of it, or else for some.
	for _, good := range []func(moveTo) bool{moveTo.fits, func(t moveTo) bool { return t.can() > 0 }} {
		if i := slices.IndexFunc(s.found.to, good); i >= 0 {
			s.cur = i
			return
		}
	}
}

// has reports whether there is room for g, as far as it is known.
func (t moveTo) has(g archive.Going) bool {
	return g.Room == 0 || t.space.Free < 0 && !t.space.Over() || t.space.Free >= g.Room
}

// can is how many of the items can go there by themselves.
func (t moveTo) can() (n int) {
	for i, g := range t.going {
		if t.errs[i] == nil && g.Files > 0 && t.has(g) {
			n++
		}
	}
	return n
}

func (t moveTo) fits() bool { return t.can() > 0 && t.has(t.all) }

// remoteTargets are the marked containers of the Remoto tab, or else what is
// under its cursor.
func (m *Model) remoteTargets() (out []string) {
	for _, t := range m.selectedList() {
		if pt := paths.ParseTarget(t); pt.Kind == paths.TargetRemotePartial && pt.InnerPath == "" {
			out = append(out, pt.RemoteArchive)
		}
	}
	if len(out) == 0 && m.remoteCur < len(m.remoteVis) {
		out = append(out, m.remoteVis[m.remoteCur].RemotePath)
	}
	return out
}

func (m *Model) handleMoveKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := &m.move
	key := msg.String()
	var to *moveTo
	if s.found != nil && len(s.found.to) > 0 {
		to = &s.found.to[s.cur]
	}
	step := map[string]int{"left": -1, "h": -1, "shift+tab": -1, "right": 1, "l": 1, "tab": 1}[key]
	if !m.modalMore { // there is nothing to scroll
		step += map[string]int{"up": -1, "k": -1, "down": 1, "j": 1}[key]
	}
	if step == 0 && m.scrollModal(key) {
		return m, nil
	}
	switch {
	case step != 0 && to != nil:
		n := len(s.found.to)
		s.cur = (s.cur + step + n) % n
	case key == "esc", key == "q", key == "n", key == "N", key == "m":
		s.stop()
		m.modal, m.modalScroll = ModalNone, 0
	case to == nil:
		if key == "enter" && s.found != nil {
			m.modal, m.modalScroll = ModalNone, 0
		}
	case (key == "t" || key == "T") && to.trash:
		s.forever = !s.forever
	case key == "enter", key == "s", key == "S", key == "y", key == "Y":
		if to.can() == 0 {
			m.setToast("Não dá para mover para "+to.remote+": escolha outro remoto, ou Esc", true)
			break
		}
		m.startMove(*to)
	}
	return m, nil
}

// startMove queues a move for each item, so that they can be stopped, and
// fail, one by one.
func (m *Model) startMove(to moveTo) {
	s := &m.move
	short := shortRemote(to.remote, m.settings.Remotes())
	for i, it := range s.found.items {
		if to.errs[i] != nil || to.going[i].Files == 0 {
			continue
		}
		m.enqueueSaved(queue.Job{
			Kind:      queue.Move,
			Label:     "Mover " + strings.TrimSuffix(it.Entry.Name, ".tar.enc") + " → " + short,
			Targets:   []string{it.Entry.RemotePath},
			RemoteDir: to.remote,
			Forever:   s.forever,
		}, "", "", nil)
		for t := range m.selected {
			if pt := paths.ParseTarget(t); pt.Kind == paths.TargetRemotePartial && it.Has(pt.RemoteArchive) {
				delete(m.selected, t) // it won't be there
			}
		}
	}
	m.modal, m.modalScroll = ModalNone, 0
	m.tab = TabTransfers
}

// --- Drawing ---

// room says whether what goes there fits, with the sign it starts with.
func (t moveTo) room() string {
	g, free := t.all, transfer.FormatBytes(t.space.Free)
	goes := "vão " + transfer.FormatBytes(g.Bytes)
	empty := ""
	if !t.fits() && t.space.Trashed >= 1<<30 {
		empty = ". Na lixeira de lá há " + transfer.FormatBytes(t.space.Trashed) + ": o, depois e, esvazia"
	}
	switch {
	case g.Files == 0:
		return "✗ Nada pode ir para lá"
	case g.Bytes == 0:
		return "✓ A cópia já está lá: falta apagar os originais"
	case g.Room == 0:
		return "✓ É a mesma conta: só muda de pasta, sem baixar nem enviar"
	case t.space.Over():
		return fmt.Sprintf("✗ Não aceita envios: está acima do limite (%s em uso de %s)%s", transfer.FormatBytes(t.space.Used), transfer.FormatBytes(t.space.Total), empty)
	case t.space.Free < 0 && t.late:
		return "? Não respondeu quanto espaço tem: " + goes
	case t.space.Free < 0:
		return "? Espaço livre desconhecido: " + goes
	case t.fits():
		return "✓ Cabe: " + goes + " e há " + free + " livres"
	case t.can() > 0:
		return "! Não cabe tudo: " + goes + " e há " + free + " livres. Vai o que couber" + empty
	}
	return "✗ Não cabe: " + goes + " e há " + free + " livres" + empty
}

// free is what a remote that isn't in focus says of its space.
func (t moveTo) free() string {
	switch {
	case t.space.Over():
		return "acima do limite"
	case t.space.Free < 0:
		return "espaço desconhecido"
	}
	return transfer.FormatBytes(t.space.Free) + " livres"
}

func (m *Model) viewMoveModal(w, h, boxW, innerW int) string {
	const title = "Mover para outro remoto"
	s := &m.move
	f := s.found
	if f == nil {
		lines := []string{"", styleCyan.Render(m.spin()) + styleMuted.Render(" Vendo o que há ali e o espaço de cada remoto…"), ""}
		return m.renderScrollableModal(w, h, boxW, title, lines, "Esc Voltar", -1)
	}
	var to moveTo
	if len(f.to) > 0 {
		to = f.to[s.cur]
	}

	var body []string
	add := func(st func(...string) string, text string) { body = append(body, st(text)) }
	if len(f.items) > 1 {
		var size int64
		for _, it := range f.items {
			if it.Err == nil {
				size += it.Size()
			}
		}
		add(styleRowNormal.Render, nItens(len(f.items))+" · "+transfer.FormatBytes(size))
	}
	for i, it := range f.items {
		if len(body) > 0 {
			body = append(body, "")
		}
		if it.Err != nil {
			add(styleAccent.Render, it.Entry.Name)
			add(styleRed.Render, "  "+glyphErr+" Não dá para mover: "+it.Err.Error())
			continue
		}
		add(styleAccent.Render, it.Entry.Name+" · "+transfer.FormatBytes(it.Size()))
		where := whereOf(it)
		if what := whatIn(it); what != "" {
			where += " · " + what
		}
		add(styleDim.Render, "  "+where)
		switch {
		case to.remote == "":
			add(styleMuted.Render, "  Não há arquivos para mover")
		case to.errs[i] != nil:
			add(styleRed.Render, "  "+glyphErr+" Não vai: "+to.errs[i].Error())
		case to.going[i].Files == 0:
			add(styleGreen.Render, "  "+glyphOK+" Já está em "+to.remote)
		case to.going[i].Bytes < it.Size():
			add(styleMuted.Render, "  Vão "+transfer.FormatBytes(to.going[i].Bytes)+": o resto já está lá")
		}
	}
	if to.remote == "" {
		return m.renderPinnedModal(w, h, boxW, title, body, buttonRow([]button{{"Enter · Voltar", true, false}}, innerW), "Esc Voltar")
	}
	if to.all.Room > 0 {
		body = append(body, "")
		how := "Passa por aqui: baixa de um e envia para o outro."
		if to.byDrive {
			how = "Passa por aqui: baixa de uma conta e envia para a outra. Se a outra conta puder ver a pasta do backup (compartilhe-a no drive.google.com), o Google copia direto, sem gastar sua internet."
		}
		add(styleMuted.Render, how)
	}

	hint := "Esc"
	if to.can() > 0 && to.trash {
		hint = "t De vez · Esc"
		if s.forever {
			hint = "t Lixeira · Esc"
		}
	}
	if len(f.to) > 1 {
		hint = "←→ Remoto · " + hint
	}
	// As tall for each remote, so that choosing doesn't make the window jump.
	short, tall := h < 28, 0 // short: the keyboard is open
	ends := make([][]string, len(f.to))
	for i := range f.to {
		ends[i], _ = wrapLines(s.choice(i, innerW, short), innerW, inView{first: -1})
		tall = max(tall, len(ends[i]))
	}
	end, buttons := ends[s.cur], buttonRow([]button{{"Esc · Voltar", false, false}}, innerW)
	for len(end) < tall {
		end = append(end, "")
	}
	if to.can() > 0 {
		buttons = buttonRow([]button{{"Enter · Mover", true, false}, {"Esc · Voltar", false, false}}, innerW)
	}
	return m.renderPinnedModal(w, h, boxW, title, body, append(end, buttons...), hint)
}

// choice draws where it goes and what becomes of the originals, with remote
// cur in focus: the only one shown when it has to be short.
func (s *moveState) choice(cur, innerW int, short bool) []string {
	to, n := s.found.to[cur], len(s.found.to)
	var end []string
	said := fateStyle(to.room()).Render("  " + to.room())
	if short {
		where := "Para " + to.remote
		if n > 1 {
			where += fmt.Sprintf(" (%d de %d)", cur+1, n)
		}
		end = append(end, styleAccent.Render(where), said)
	} else {
		const most = 4
		head := "Para onde?"
		if n > most {
			head += fmt.Sprintf(" (%d de %d)", cur+1, n)
		}
		end = append(end, styleRowNormal.Render(head))
		first := max(0, min(cur-1, n-most))
		for i := first; i < min(n, first+most); i++ {
			t := s.found.to[i]
			if i == cur {
				end = append(end, styleAccent.Render("› "+t.remote), said)
				continue
			}
			name, free := shortRemote(t.remote, archive.BackupRemotes()), " · "+t.free()
			end = append(end, styleRowNormal.Render("  "+truncW(name, innerW-2-len([]rune(free))))+styleDim.Render(free))
		}
		end = append(end, "")
	}

	if to.can() > 0 && len(to.all.From) > 0 {
		long, brief := "Conferida a cópia, os originais são apagados.", "Os originais são apagados."
		st := styleMuted
		switch {
		case to.trash && s.forever:
			long, brief, st = "Conferida a cópia, os originais são apagados de vez, e o espaço deles fica livre na hora. t manda para a lixeira.", "Os originais são apagados de vez.", styleAmber
		case to.mixed:
			long, brief = "Conferida a cópia, os originais do Google Drive vão para a lixeira dele, e os outros são apagados. t apaga todos de vez.", "Os originais do Google Drive vão para a lixeira; os outros são apagados."
		case to.trash:
			long, brief = "Conferida a cópia, os originais vão para a lixeira do Google Drive, e ainda ocupam espaço até ela ser esvaziada (o, depois e). t apaga de vez.", "Os originais vão para a lixeira do Google Drive."
		}
		if short {
			long = brief
		}
		end = append(end, st.Render(long))
	}
	return append(end, "")
}
