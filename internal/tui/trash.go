package tui

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/transfer"
)

// trashState is the window that shows what is in the trash of a remote of the
// backup, and empties it: e in the window with them.
type trashState struct {
	seq    int
	remote string
	ctx    context.Context // of the looking
	stop   context.CancelFunc
	found  *trashFound // nil while it is listed
	yes    bool        // the button in focus
	going  bool        // it is being emptied
	failed string      // why it wasn't
}

// trashFound is what there is in a trash.
type trashFound struct {
	err        error
	trash      archive.Trash
	hidden     int64                 // what the account counts and the listing doesn't have
	containers []archive.RemoteEntry // the biggest first
	ours, rest []trashPlace          // aniCLI's own files, and whatever else
	stage      trashStage
	unread     string   // why the containers aren't compared with the backup
	missing    []string // containers of the backup that couldn't be read
	fates      atomic.Pointer[backup.TrashFates]
}

// trashStage is how far the comparing with the backup went.
type trashStage int

const (
	trashWaits trashStage = iota // for the backup to be read again
	trashReads                   // the containers in the trash
	trashTold
)

// trashPlace is a folder at the top of a trash, or a file on its own.
type trashPlace struct {
	name  string
	files int
	size  int64
}

type msgTrashFound struct {
	seq   int
	found *trashFound
}

type msgTrashRead struct{ seq int }

type msgTrashEmptied struct {
	remote string
	size   int64
	err    error
}

// --- Looking ---

func (m *Model) openTrash(remote string) tea.Cmd {
	t := &m.trash
	m.modal, m.modalScroll = ModalTrash, 0
	if t.going { // that is what it shows
		return nil
	}
	if t.stop != nil {
		t.stop()
	}
	ctx, stop := context.WithCancel(m.ctx)
	*t = trashState{seq: t.seq + 1, remote: remote, ctx: ctx, stop: stop}
	seq, bin, flags, space := t.seq, m.settings.RcloneBin, slices.Clone(m.settings.RcloneFlags), m.spaceFn()
	list := func() tea.Msg {
		f := new(trashFound)
		var says archive.Space
		var unsaid error
		var wg sync.WaitGroup
		wg.Go(func() { says, unsaid = space(ctx, remote) })
		f.trash, f.err = archive.ListTrash(ctx, remote, bin, flags)
		wg.Wait()
		f.sort()
		if hidden := says.Trashed - f.trash.Size(); unsaid == nil && f.trash.Whole && hidden > says.Trashed/50 && hidden > 100<<20 {
			f.hidden = hidden
		}
		return msgTrashFound{seq, f}
	}
	// What was sent since the backup was last read counts too.
	return tea.Batch(list, m.startBackupScan())
}

func (f *trashFound) sort() {
	put := func(to *[]trashPlace, e archive.RemoteEntry) {
		top, _, inside := strings.Cut(e.RelPath, "/")
		if inside {
			top += "/"
		}
		at := slices.IndexFunc(*to, func(p trashPlace) bool { return p.name == top })
		if at < 0 {
			at = len(*to)
			*to = append(*to, trashPlace{name: top})
		}
		(*to)[at].files++
		(*to)[at].size += max(0, e.Size)
	}
	for _, e := range f.trash.Files {
		switch {
		case archive.IsOwnFile(e.RelPath):
			put(&f.ours, e)
		case e.IsArchive:
			f.containers = append(f.containers, e)
		default:
			put(&f.rest, e)
		}
	}
	slices.SortStableFunc(f.containers, func(a, b archive.RemoteEntry) int { return cmp.Compare(b.Size, a.Size) })
	slices.SortStableFunc(f.rest, func(a, b trashPlace) int { return cmp.Compare(b.size, a.size) })
}

func (m *Model) handleTrashFound(msg msgTrashFound) tea.Cmd {
	t := &m.trash
	if msg.seq != t.seq {
		return nil
	}
	if t.found = msg.found; len(t.found.containers) == 0 {
		t.found.stage = trashTold
	}
	return m.judgeTrash()
}

// judgeTrash has the containers in the trash compared with the backup, if the
// window waits only for that.
func (m *Model) judgeTrash() tea.Cmd {
	t, b := &m.trash, &m.backup
	f := t.found
	if f == nil || f.stage != trashWaits || b.feed != nil || t.ctx.Err() != nil {
		return nil
	}
	f.stage = trashTold
	opts := backup.Options{Password: m.effectiveRemotePassword(""), RcloneBin: m.settings.RcloneBin, RcloneFlags: slices.Clone(m.settings.RcloneFlags)}
	switch {
	case opts.Password == "":
		f.unread = "Falta a senha dos contêineres, então não sei o que há neles."
		return nil
	case b.inv == nil:
		f.unread = strings.TrimSpace("Não sei se o backup tem o que há nestes contêineres. " + b.err)
		return nil
	}
	for _, c := range b.inv.Containers {
		if !c.Read {
			f.missing = append(f.missing, c.Target)
		}
	}
	f.stage = trashReads
	ctx, seq, cs, entries := t.ctx, t.seq, b.inv.Containers, m.backupEntries()
	return func() tea.Msg {
		look := lookRemote(ctx, archive.DeleteOptions{RcloneBin: opts.RcloneBin, RcloneFlags: opts.RcloneFlags})
		all := backup.Emptied(ctx, cs, f.trash, f.containers, entries(), look, opts, func(sofar backup.TrashFates) { f.fates.Store(&sofar) })
		if ctx.Err() == nil {
			f.fates.Store(&all)
		}
		return msgTrashRead{seq}
	}
}

func (m *Model) handleTrashRead(msg msgTrashRead) {
	if t := &m.trash; msg.seq == t.seq && t.ctx.Err() == nil {
		t.found.stage = trashTold
	}
}

// --- Emptying ---

func (m *Model) handleTrashKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	t := &m.trash
	key := msg.String()
	if m.scrollModal(key) {
		return m, nil
	}
	asking := !t.going && t.failed == "" && t.found != nil && t.found.err == nil && len(t.found.trash.Files) > 0
	leave := func() {
		if t.going {
			m.setToast("Ainda esvaziando; o aniCLI avisa quando terminar", false)
		} else {
			t.stop()
		}
		m.modal, m.modalScroll = ModalRemotes, 0
	}
	switch key {
	case "esc", "q", "n", "N":
		leave()
	case "enter", " ":
		switch {
		case asking && t.yes:
			m.askEmptyTrash()
		case t.found != nil && !t.going:
			leave()
		}
	case "y", "Y", "s", "S":
		if asking {
			m.askEmptyTrash()
		}
	case "left", "right", "tab", "shift+tab", "h", "l":
		t.yes = asking && !t.yes
	}
	return m, nil
}

// askEmptyTrash asks again, with what goes for good: the window is also there
// just to look at, and one key by mistake must not do it.
func (m *Model) askEmptyTrash() {
	t := &m.trash
	lines := []string{fmt.Sprintf("Some de vez tudo o que há na lixeira de %s: %s, %s. Não tem volta.", shortRemote(t.remote, m.settings.Remotes()), nArquivos(len(t.found.trash.Files)), transfer.FormatBytes(t.found.trash.Size())), ""}
	_, kinds := m.trashSorted()
	for _, l := range m.trashTally(kinds) {
		if !strings.HasPrefix(l, "✓") {
			lines = append(lines, l)
		}
	}
	if t.found.stage != trashTold {
		lines = append(lines, "? Ainda não vi tudo o que há nela")
	}
	if len(lines) > 2 {
		lines = append(lines, "")
	}
	m.openConfirm(confirmState{
		title:    "Esvaziar mesmo?",
		lines:    append(lines, "O Google libera o espaço aos poucos: de minutos a alguns dias."),
		yesLabel: "Esvaziar",
		danger:   true,
		onYes:    m.emptyTrash,
	})
}

func (m *Model) emptyTrash() tea.Cmd {
	t := &m.trash
	t.stop() // the looking, which is of no use now
	t.going = true
	m.deleting++
	remote, trash, bin, flags, ctx := t.remote, t.found.trash, m.settings.RcloneBin, slices.Clone(m.settings.RcloneFlags), m.ctx
	return func() tea.Msg {
		return msgTrashEmptied{remote, trash.Size(), archive.EmptyTrash(ctx, trash, bin, flags)}
	}
}

func (m *Model) handleTrashEmptied(msg msgTrashEmptied) tea.Cmd {
	m.deleting--
	t := &m.trash
	t.going = false
	name := shortRemote(msg.remote, m.settings.Remotes())
	if msg.err != nil {
		t.failed = "Não deu para esvaziar: " + msg.err.Error()
		if m.modal == ModalTrash {
			m.modalScroll = 0
		} else {
			m.setToast("Lixeira de "+name+": "+msg.err.Error(), true)
		}
		return nil
	}
	if m.remotes.emptied == nil {
		m.remotes.emptied = make(map[string]time.Time)
	}
	m.remotes.emptied[msg.remote] = time.Now()
	m.setToast(fmt.Sprintf("Lixeira de %s esvaziada: %s", name, transfer.FormatBytes(msg.size)), false)
	switch { // there is nothing left to show in the window
	case m.modal == ModalTrash:
		m.modal, m.modalScroll = ModalRemotes, 0
	case m.modal == ModalConfirm && m.confirm.returnTo == ModalTrash:
		m.confirm.returnTo = ModalRemotes
	}
	return m.cmdRemoteRoom()
}

// --- Drawing ---

// trashKind sorts the containers of a trash by what goes with them.
type trashKind int

const (
	trashOnly    trashKind = iota // episodes that are nowhere else
	trashUnknown                  // what it has isn't known
	trashExtras                   // just extras, or music
	trashVersion                  // another version of what stays in the backup
	trashSame                     // nothing
	trashKinds
)

func trashKindOf(f backup.Fate) trashKind {
	switch {
	case f.Loses():
		return trashOnly
	case !f.Container.Read, len(f.Seasons) == 0 && f.Extras == 0 && f.Kept == 0 && f.Other == 0:
		return trashUnknown
	case f.Extras > 0, f.Other > 0:
		return trashExtras
	case slices.ContainsFunc(f.Seasons, func(s backup.SeasonFate) bool { return s.Other != nil }):
		return trashVersion
	}
	return trashSame
}

// trashTexts are, for each kind, the summary for one container and for more,
// and the title of the list with what it tells of them.
var trashTexts = [trashKinds]struct{ one, more, title string }{
	trashOnly:    {"✗ 1 contêiner tem episódios que não estão no backup", "✗ %d contêineres têm episódios que não estão no backup", "Faltam no backup"},
	trashUnknown: {"? Não sei o que há em 1 contêiner", "? Não sei o que há em %d contêineres", "Não deu para ver"},
	trashExtras:  {"! 1 contêiner tem extras ou músicas que podem não estar no backup", "! %d contêineres têm extras ou músicas que podem não estar no backup", "Só extras ou músicas a mais"},
	trashVersion: {"✓ 1 contêiner é outra versão do que está no backup", "✓ %d contêineres são outra versão do que está no backup", "Em outra versão"},
	trashSame:    {"✓ 1 contêiner é igual ao que está no backup", "✓ %d contêineres são iguais ao que está no backup", "Iguais"},
}

func nArquivos(n int) string {
	if n == 1 {
		return "1 arquivo"
	}
	return fmt.Sprintf("%d arquivos", n)
}

func (m *Model) viewTrashModal(w, h, boxW, innerW int) string {
	const title = "Lixeira"
	t := &m.trash
	f := t.found
	back := buttonRow([]button{{"Enter · Voltar", true, false}}, innerW)
	switch {
	case t.failed != "":
		return m.renderPinnedModal(w, h, boxW, title, []string{styleRed.Render(glyphErr + " " + t.failed)}, back, "Esc Voltar")
	case f == nil:
		return m.renderScrollableModal(w, h, boxW, title, []string{"", styleCyan.Render(m.spin()) + styleMuted.Render(" Vendo o que há na lixeira…"), ""}, "Esc Voltar", -1)
	case f.err != nil:
		return m.renderPinnedModal(w, h, boxW, title, []string{styleRed.Render(glyphErr + " " + f.err.Error())}, back, "Esc Voltar")
	case len(f.trash.Files) == 0:
		return m.renderPinnedModal(w, h, boxW, title, []string{styleMuted.Render("Não há nada na lixeira de " + shortRemote(t.remote, m.settings.Remotes()) + ".")}, back, "Esc Voltar")
	}
	body := m.trashBody()
	if t.going {
		return m.renderPinnedModal(w, h, boxW, title, body, []string{styleCyan.Render(m.spin()) + styleMuted.Render(" Esvaziando…")}, "Esc Deixar esvaziando")
	}
	end := append([]string{styleRed.Render("Esvaziar apaga de vez, sem volta."), ""},
		buttonRow([]button{{"S · Esvaziar", t.yes, true}, {"N · Voltar", !t.yes, false}}, innerW)...)
	return m.renderPinnedModal(w, h, boxW, title, body, end, "←→ Escolher · Esc")
}

// trashSorted is what is known of the containers, and which of them are of
// each kind.
func (m *Model) trashSorted() (known backup.TrashFates, kinds [trashKinds][]int) {
	f := m.trash.found
	if p := f.fates.Load(); p != nil {
		known = *p
	}
	for i, fate := range known.Fates {
		if !fate.Pending() {
			k := trashKindOf(fate)
			kinds[k] = append(kinds[k], i)
		}
	}
	if f.unread != "" {
		for i := range f.containers {
			kinds[trashUnknown] = append(kinds[trashUnknown], i)
		}
	}
	return known, kinds
}

// trashTally says in a line how much there is of each kind of thing.
func (m *Model) trashTally(kinds [trashKinds][]int) (out []string) {
	f := m.trash.found
	for k, is := range kinds {
		switch len(is) {
		case 0:
		case 1:
			out = append(out, trashTexts[k].one)
		default:
			out = append(out, fmt.Sprintf(trashTexts[k].more, len(is)))
		}
	}
	sum := func(places []trashPlace, format string) {
		var all trashPlace
		for _, p := range places {
			all.files, all.size = all.files+p.files, all.size+p.size
		}
		if all.files > 0 {
			out = append(out, fmt.Sprintf(format, nArquivos(all.files), transfer.FormatBytes(all.size)))
		}
	}
	if f.trash.Crypt {
		sum(f.rest, "? %s com o nome cifrado pelo rclone (crypt): podem ser do backup · %s")
	} else {
		sum(f.rest, "! %s de fora do aniCLI · %s")
	}
	if f.hidden > 0 {
		out = append(out, "! A conta diz que há mais "+transfer.FormatBytes(f.hidden)+", que não aparecem aqui: veja em drive.google.com")
	}
	sum(f.ours, "✓ %s do próprio aniCLI (temporários, testes, sync) · %s")
	return out
}

// trashBody says what is in the trash: how much of each kind, then which.
func (m *Model) trashBody() (body []string) {
	t, b := &m.trash, &m.backup
	f := t.found
	add := func(st lipgloss.Style, text string) { body = append(body, st.Render(text)) }
	wait := func(format string, a ...any) {
		body = append(body, styleCyan.Render(m.spin())+styleMuted.Render(" "+fmt.Sprintf(format, a...)))
	}
	add(styleAccent, fmt.Sprintf("%s · %s · %s", shortRemote(t.remote, m.settings.Remotes()), nArquivos(len(f.trash.Files)), transfer.FormatBytes(f.trash.Size())))
	if f.trash.Whole {
		add(styleMuted, "É a lixeira da conta toda: tem também o que foi apagado fora do aniCLI.")
	} else {
		add(styleMuted, "É o que foi apagado desta pasta de um drive compartilhado: "+f.trash.Root)
	}
	body = append(body, "")

	known, kinds := m.trashSorted()
	slow := known.Slow
	switch {
	case t.going || f.stage == trashTold:
		slow = ""
	case f.stage == trashReads:
		wait("Vendo o que há nos contêineres… %d de %d", known.Read, len(f.containers))
	case b.total > 0:
		wait("Lendo antes o que mudou no backup… %d de %d", b.done, b.total)
		if b.inv != nil {
			slow = backup.Slow(b.inv.Containers)
		}
	default:
		wait("Vendo antes o que mudou no backup…")
	}
	if slow != "" {
		add(styleMuted, slow)
	}
	if f.unread != "" {
		add(styleAmber, "? "+f.unread)
	}
	for _, l := range m.trashTally(kinds) {
		add(fateStyle(l), l)
	}
	if len(known.Doubt) > 0 {
		add(styleAmber, "! Não contei com "+backup.ShortTargets(known.Doubt)+": sumiu ou mudou depois que o backup foi lido, ou o remoto não respondeu.")
	}
	switch n := len(f.missing); {
	case n == 1:
		add(styleAmber, "! Não deu para ler "+backup.ShortTargets(f.missing)+", do backup: o que há nele conta aqui como se faltasse.")
	case n > 1:
		add(styleAmber, fmt.Sprintf("! Não deu para ler %d contêineres do backup: o que há neles conta aqui como se faltasse.", n))
	}

	for k, is := range kinds {
		if len(is) == 0 {
			continue
		}
		body = append(body, "")
		add(styleKey, trashTexts[k].title)
		if trashKind(k) == trashOnly {
			add(styleMuted, "Para ficar com algum, restaure antes em drive.google.com, na Lixeira.")
		}
		for _, i := range is {
			e := f.containers[i]
			add(styleRowNormal, "  "+e.Name+" · "+transfer.FormatBytes(e.Size))
			where := path.Dir(e.RelPath)
			if where == "." {
				where = f.trash.Root
			}
			if !e.ModTime.IsZero() {
				where += " · de " + e.ModTime.Local().Format("02/01/2006")
			}
			add(styleDim, "    "+where)
			if f.unread != "" || trashKind(k) == trashSame {
				continue
			}
			for _, l := range known.Fates[i].Lines() {
				add(fateStyle(l), "    "+l)
			}
		}
	}
	if len(f.rest) > 0 {
		body = append(body, "")
		if f.trash.Crypt {
			add(styleKey, "Com o nome cifrado")
		} else {
			add(styleKey, "De fora do aniCLI")
		}
		for _, p := range f.rest {
			text := "  " + p.name
			if strings.HasSuffix(p.name, "/") {
				text += " · " + nArquivos(p.files)
			}
			add(styleRowNormal, text+" · "+transfer.FormatBytes(p.size))
		}
	}
	return body
}
