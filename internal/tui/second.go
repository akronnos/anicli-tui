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
	"anicli-tui/internal/backup"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

// secondState is the window that asks whether to copy containers to the second
// place, or only to read them to see whether they are whole (C).
type secondState struct {
	seq     int
	stop    context.CancelFunc // of the looking up
	targets []string           // containers and folders; nil: all that has no second copy
	found   *secondFound       // nil while it is looked up
	replace bool               // what has more there too
	through bool               // what Google could copy by itself comes by here
}

// secondFound is what a copy would be about.
type secondFound struct {
	items   []archive.Found
	targets []string // what to copy, in this order
	outside bool     // some of it isn't of the backup, so it can only be checked

	containers, lacks int   // those that are there otherwise lack too
	size, need        int64 // of all of them, and what would be copied

	// What earlier checks told. Files that changed since don't count.
	whole   int       // containers
	oldest  time.Time // when the first of them was checked
	defects []string

	err     error // why nothing can be copied there now
	gone    bool  // because what was there isn't any more
	space   archive.Space
	late    bool // it didn't answer about its space
	byDrive bool // Google may copy by itself
}

type msgSecondFound struct {
	seq   int
	found *secondFound
}

// msgSecondSeen comes once the second place was listed.
type msgSecondSeen struct {
	root string
	err  error
}

// secondLasts is how long what is known of the second place is good for: other
// devices may copy to it too.
const secondLasts = 10 * time.Minute

// --- Asking ---

// openSecond asks whether to copy targets to the second place, or all that
// isn't there (nil).
func (m *Model) openSecond(targets []string) tea.Cmd {
	s, root := &m.second, m.settings.SecondCopy
	if s.stop != nil {
		s.stop()
	}
	ctx, stop := context.WithCancel(m.ctx)
	*s = secondState{seq: s.seq + 1, stop: stop, targets: targets}
	m.modal, m.modalScroll = ModalSecond, 0
	seq, ask, opts := s.seq, m.spaceFn(), queue.DeleteOptions(m.settings, false)
	rep := m.backup.rep
	return func() tea.Msg {
		defer stop()
		return msgSecondFound{seq, findSecond(ctx, targets, rep, root, ask, opts)}
	}
}

func findSecond(ctx context.Context, targets []string, rep *backup.Report, root string, ask func(context.Context, string) (archive.Space, error), opts archive.DeleteOptions) *secondFound {
	f := &secondFound{targets: targets, space: archive.Space{Free: -1, Total: -1, Used: -1, Trashed: -1}}
	var (
		wg    sync.WaitGroup
		place *archive.SecondPlace
	)
	if root != "" {
		wg.Go(func() { place, f.err = archive.LookAtSecond(ctx, root, false, opts) })
		wg.Go(func() {
			if !archive.IsRcloneRemotePath(root) {
				f.space.Free = transfer.RoomAt(root).Bytes
				return
			}
			ctx, cancel := context.WithTimeout(ctx, moveSpaceWait)
			defer cancel()
			if space, err := ask(ctx, root); err == nil {
				f.space = space
			} else {
				f.late = errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil
			}
		})
	}
	if targets != nil {
		wg.Go(func() { f.items = archive.FindCopies(ctx, targets, opts) })
	}
	wg.Wait()
	var gone *archive.SecondGoneError
	f.gone = errors.As(f.err, &gone)
	if targets == nil {
		s := rep.Second(root)
		f.containers, f.size, f.lacks, f.need = len(s.Lacks), s.Need, len(s.Lacks), s.Need
		f.targets = append(s.Targets(), archive.BackupRemotes()[:1]...) // and what came since it was read
	}
	checked := archive.CheckedFiles()
	for _, it := range f.items {
		if it.Err != nil {
			continue
		}
		f.outside = f.outside || !inBackup(it.Entry.RemotePath)
		for _, c := range archive.ContainersOf(it) {
			f.containers++
			f.size += c.TotalSize()
			lacks, whole := append([]archive.RemoteEntry{c}, c.Parts...), 1
			for _, p := range lacks {
				was, ok := checked(p)
				if !ok || was.Defect != "" {
					whole = 0
				} else if f.oldest.IsZero() || was.At.Before(f.oldest) {
					f.oldest = was.At
				}
				if was.Defect != "" {
					f.defects = append(f.defects, p.Name+": "+was.Defect)
				}
			}
			f.whole += whole
			if place != nil {
				lacks = place.Lacks(c)
			}
			if len(lacks) > 0 {
				f.lacks++
			}
			for _, p := range lacks {
				f.need += p.Size
			}
		}
	}
	for _, r := range archive.BackupRemotes() {
		f.byDrive = f.byDrive || root != "" && archive.GoogleMayCopy(ctx, r, root, opts.RcloneBin, opts.RcloneFlags)
	}
	return f
}

func (m *Model) handleSecondFound(msg msgSecondFound) {
	if s := &m.second; msg.seq == s.seq {
		s.found = msg.found
	}
	m.seeSecond() // it was looked at
}

// canCopy reports whether a copy is worth a try.
func (f *secondFound) canCopy() bool {
	return !f.outside && (f.err == nil || f.gone) && f.lacks > 0 && !f.space.Over()
}

// known tells what earlier checks said of all this: "" if there were none.
func (f *secondFound) known() string {
	switch {
	case f.whole == 0:
		return ""
	case f.whole < f.containers:
		return fmt.Sprintf("%d já conferido(s) antes: v lê só o resto.", f.whole)
	case f.containers == 1:
		return "✓ Conferido " + ago(time.Since(f.oldest)) + ": está inteiro."
	}
	return "✓ Já conferidos, o primeiro " + ago(time.Since(f.oldest)) + ": estão inteiros."
}

func (m *Model) handleSecondKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	s, f := &m.second, m.second.found
	key := msg.String()
	if m.scrollModal(key) {
		return m, nil
	}
	switch {
	case key == "esc", key == "q", key == "n", key == "N", key == "C":
		s.stop()
		m.modal, m.modalScroll = ModalNone, 0
	case f == nil:
	case key == "v" || key == "V":
		if f.containers == 0 || s.targets == nil {
			break
		}
		m.startSecond(queue.Check)
	case (key == "t" || key == "T") && f.canCopy():
		s.replace = !s.replace
	case (key == "p" || key == "P") && f.canCopy() && f.byDrive:
		s.through = !s.through
	case key == "enter", key == "s", key == "S", key == "y", key == "Y":
		switch {
		case m.settings.SecondCopy == "" && !f.outside:
			return m, m.editSetting("second_copy")
		case f.canCopy():
			m.startSecond(queue.Copy)
		default:
			m.modal, m.modalScroll = ModalNone, 0
		}
	}
	return m, nil
}

// startSecond queues the copy, or the check, as one transfer: it lets others go
// first, and goes on where it stopped.
func (m *Model) startSecond(kind string) {
	s, f := &m.second, m.second.found
	what := "tudo o que falta"
	if s.targets != nil {
		what = fmt.Sprintf("%d contêineres", f.containers)
		if len(f.items) == 1 {
			what = strings.TrimSuffix(f.items[0].Entry.Name, ".tar.enc")
		}
	}
	j := queue.Job{Kind: kind, Label: "Conferir " + what, Targets: f.targets}
	if kind == queue.Check { // all of them were, so this is about reading them again
		j.Again = f.whole == f.containers
	}
	why := "Para conferir, os contêineres são abertos. Digite a senha deles:"
	if kind == queue.Copy {
		j.Label = "Copiar " + what + " → " + shortPlace(m.settings.SecondCopy)
		j.RemoteDir, j.Replace, j.Through, j.Anew = m.settings.SecondCopy, s.replace, s.through, f.gone
		why = "No caminho, os contêineres são abertos para conferir. Digite a senha deles:"
	}
	m.queueLong(j, why)
	for t := range m.selected {
		if pt := paths.ParseTarget(t); pt.Kind == paths.TargetRemotePartial && pt.InnerPath == "" && slices.Contains(f.targets, pt.RemoteArchive) {
			delete(m.selected, t)
		}
	}
	m.backup.unmarkContainers(f.targets)
}

// queueLong queues j and shows it, after asking for the password if there is
// none.
func (m *Model) queueLong(j queue.Job, why string) {
	m.modal, m.modalScroll = ModalNone, 0
	m.tab = TabTransfers
	if pass := m.effectiveRemotePassword(""); pass != "" {
		m.enqueueSaved(j, pass, "", nil)
		return
	}
	m.openQueuePass([]*TransferJob{m.shelve(j)})
	m.queuePass.why = why
}

// checkSecond asks whether to read all that is at the second place.
func (m *Model) checkSecond() {
	root, s := m.settings.SecondCopy, m.backup.second
	if root == "" || s == nil || s.Have+len(s.Lacks) == 0 {
		return
	}
	from := "são baixados sem guardar nada"
	if !archive.IsRcloneRemotePath(root) {
		from = "são lidos do disco"
	}
	m.openConfirm(confirmState{
		title: "Conferir a segunda cópia?",
		lines: []string{
			fmt.Sprintf("Os contêineres de %s (%s) %s até o fim, para ver se ainda estão inteiros e iguais aos do backup.", root, transfer.FormatBytes(s.Size), from),
			"", "O que já foi conferido e não mudou de data também é lido de novo: discos perdem dados sem avisar.",
			"", "Pode demorar. Outras transferências passam na frente, e dá para parar e continuar depois.",
		},
		yesLabel: "Conferir",
		onYes: func() tea.Cmd {
			m.queueLong(queue.Job{Kind: queue.Check, Label: "Conferir a segunda cópia", Targets: []string{root}, Again: true}, "Para conferir, os contêineres são abertos. Digite a senha deles:")
			return nil
		},
	})
}

// --- What is known of it ---

// lookAtSecond lists the second place, unless that was done just now.
func (m *Model) lookAtSecond() tea.Cmd {
	b, root := &m.backup, m.settings.SecondCopy
	if root == "" || b.looked == root && time.Since(b.lookedAt) < secondLasts {
		return nil
	}
	b.looked, b.lookedAt = root, time.Now()
	look, ctx, opts := m.lookSecond, m.ctx, queue.DeleteOptions(m.settings, false)
	if look == nil {
		look = archive.LookAtSecond
	}
	return func() tea.Msg {
		_, err := look(ctx, root, false, opts)
		return msgSecondSeen{root, err}
	}
}

func (m *Model) handleSecondSeen(msg msgSecondSeen) {
	if b := &m.backup; msg.root == m.settings.SecondCopy {
		if b.secondErr = ""; msg.err != nil && !errors.Is(msg.err, context.Canceled) {
			b.secondErr, b.looked = msg.err.Error(), "" // it may be plugged in by the next time
		}
		m.seeSecond()
	}
}

// seeSecond compares the backup with what is known of the second place.
func (m *Model) seeSecond() {
	b := &m.backup
	b.seen, b.seenAt = m.secondsDone.Load(), time.Now()
	if b.rep == nil {
		return
	}
	b.second = b.rep.Second(m.settings.SecondCopy)
	b.cur[backupSecond] = max(0, min(b.cur[backupSecond], b.rows(backupSecond)-1))
}

// secondTick has the window follow a copy that is going on, or that ended.
func (m *Model) secondTick() {
	b := &m.backup
	if m.secondsDone.Load() != b.seen || m.modal == ModalBackup && b.section == backupSecond && time.Since(b.seenAt) > 5*time.Second && m.runsLong() {
		m.seeSecond()
	}
}

// runsLong reports whether a copy to the second place, or a check, is running.
func (m *Model) runsLong() bool {
	m.jobsMu.Lock()
	defer m.jobsMu.Unlock()
	return slices.ContainsFunc(m.jobs, func(j *TransferJob) bool { return j.Running && queue.Long(j.Kind) })
}

// othersWait reports whether a transfer that isn't long waits for its turn.
func (m *Model) othersWait() bool {
	m.jobsMu.Lock()
	defer m.jobsMu.Unlock()
	return slices.ContainsFunc(m.jobQueue, func(q *queuedTransferJob) bool {
		return !queue.Long(q.job.Kind) && !q.job.Done && q.ctx.Err() == nil
	})
}

// --- Drawing ---

// shortPlace is what to call the second place where there is little room.
func shortPlace(root string) string {
	if archive.IsRcloneRemotePath(root) {
		return shortRemote(root, nil)
	}
	return root
}

// room says whether what is copied fits, with the sign it starts with.
func (f *secondFound) room() string {
	goes, free := "vão "+transfer.FormatBytes(f.need), transfer.FormatBytes(f.space.Free)
	switch {
	case f.lacks == 0:
		return "✓ Já está tudo lá"
	case f.space.Over():
		return fmt.Sprintf("✗ Não aceita envios: está acima do limite (%s em uso de %s)", transfer.FormatBytes(f.space.Used), transfer.FormatBytes(f.space.Total))
	case f.space.Free < 0 && f.late:
		return "? Não respondeu quanto espaço tem: " + goes
	case f.space.Free < 0:
		return "? Espaço livre desconhecido: " + goes
	case f.space.Free >= f.need:
		return "✓ Cabe: " + goes + " e há " + free + " livres"
	}
	return "! Não cabe tudo: " + goes + " e há " + free + " livres. Vai o que couber"
}

func (m *Model) viewSecondModal(w, h, boxW, innerW int) string {
	const title = "Segunda cópia"
	s, f, root := &m.second, m.second.found, m.settings.SecondCopy
	if f == nil {
		lines := []string{"", styleCyan.Render(m.spin()) + styleMuted.Render(" Vendo o que há ali, e o que já tem segunda cópia…"), ""}
		return m.renderScrollableModal(w, h, boxW, title, lines, "Esc Voltar", -1)
	}
	short := h < 28 // the keyboard is open
	var body []string
	add := func(st func(...string) string, text string) { body = append(body, st(text)) }
	blank := func() {
		if len(body) > 0 {
			body = append(body, "")
		}
	}
	if s.targets == nil {
		add(styleAccent.Render, fmt.Sprintf("Tudo o que não tem segunda cópia: %d contêiner(es) · %s", f.containers, transfer.FormatBytes(f.size)))
		add(styleDim.Render, "  Primeiro os dos animes com a sua maior nota.")
	} else if len(f.items) > 1 {
		add(styleRowNormal.Render, fmt.Sprintf("%d contêiner(es) · %s", f.containers, transfer.FormatBytes(f.size)))
	}
	for _, it := range f.items {
		if it.Err != nil {
			add(styleAccent.Render, it.Entry.Name)
			add(styleRed.Render, "  "+glyphErr+" "+it.Err.Error())
			continue
		}
		size := int64(0)
		for _, c := range archive.ContainersOf(it) {
			size += c.TotalSize()
		}
		add(styleAccent.Render, it.Entry.Name+" · "+transfer.FormatBytes(size))
		if where := whereOf(it); len(f.items) == 1 {
			if what := whatIn(it); what != "" {
				where += " · " + what
			}
			add(styleDim.Render, "  "+where)
		}
	}

	if s.targets != nil {
		for i, d := range f.defects {
			if i == 3 && len(f.defects) > 4 {
				add(styleRed.Render, fmt.Sprintf("✗ e mais %d com defeito", len(f.defects)-i))
				break
			}
			add(styleRed.Render, "✗ "+d)
		}
		if known := f.known(); known != "" {
			add(fateStyle(known).Render, known)
		}
	}

	var end []string
	say := func(text string) { end = append(end, fateStyle(text).Render(text)) }
	copies := f.canCopy()
	hint, buttons := "Esc", []button{}
	check := button{map[bool]string{false: "v · Só conferir", true: "v · Conferir de novo"}[f.whole == f.containers], false, false}
	switch {
	case f.containers == 0 && s.targets != nil:
		add(styleMuted.Render, "Não há contêineres aí.")
	case f.outside:
		blank()
		add(styleMuted.Render, "Isto não é do backup, então só dá para conferir: ler até o fim e ver se tudo está inteiro.")
		buttons = append(buttons, check)
	case root == "":
		blank()
		add(styleRowNormal.Render, "Ainda não há onde pôr uma segunda cópia. Pode ser um disco externo, ou outro serviço. Se algo acontecer com a conta do backup, é ela que fica.")
		buttons = append(buttons, button{"Enter · Escolher onde", true, false}, check)
	default:
		say(styleAccent.Render("Para " + root))
		switch {
		case f.gone:
			say("! " + f.err.Error() + " Se a pasta foi mesmo esvaziada, Enter copia tudo outra vez.")
		case f.err != nil:
			say("✗ " + f.err.Error())
		default:
			say(f.room())
		}
		for _, note := range [][2]string{
			{m.settings.SecondCopyNote(), "É da mesma conta que o backup: se algo acontecer com ela, vão os dois."},
			{archive.SecondNote(root), "Fica no mesmo disco que o sistema. O disco externo está montado?"},
		} {
			switch {
			case note[0] == "" || !copies:
			case short:
				say("! " + note[1])
			default:
				say("! " + note[0])
			}
		}
		if copies {
			blank()
			how := "Cada um é lido até o fim no caminho, para ver se está inteiro."
			if !archive.IsRcloneRemotePath(root) {
				how += " O que vai para o disco é relido dele."
			}
			if f.byDrive {
				how = "O Google pode copiar direto de uma conta para a outra, sem gastar sua internet. Só que aí ninguém olha se está inteiro por dentro."
				if s.through {
					how = "Tudo passa por aqui, para ver se está inteiro: baixa de uma conta e envia para a outra."
				}
			}
			add(styleMuted.Render, how)
			if s.replace {
				say("! Se lá um tiver mais coisa do que no backup, é trocado assim mesmo.")
			} else {
				add(styleMuted.Render, "Se lá um tiver mais coisa do que no backup, fica como está.")
			}
			add(styleMuted.Render, "Dá para parar e continuar depois. Outras transferências passam na frente.")
			does, toggles := "Enter · Copiar", "t Trocar tudo"
			if f.gone {
				does = "Enter · Copiar tudo"
			}
			if s.replace {
				toggles = "t Manter"
			}
			if f.byDrive {
				toggles += map[bool]string{false: " · p Por aqui", true: " · p Direto"}[s.through]
			}
			hint = toggles + " · Esc"
			buttons = append(buttons, button{does, true, false})
		}
		if s.targets != nil {
			buttons = append(buttons, check)
		}
		end = append(end, "")
	}
	buttons = append(buttons, button{"Esc · Voltar", len(buttons) == 0, false})
	return m.renderPinnedModal(w, h, boxW, title, body, append(end, buttonRow(buttons, innerW)...), hint)
}

// secondRow is a line of the window "Backup" about the second copy: something
// damaged, or a container that isn't there.
type secondRow struct {
	backup.Container
	damaged string // what is wrong with it
	there   bool   // at the second place
	lacks   *backup.Lacking
}

func (b *backupState) secondRows() (out []secondRow) {
	if b.second == nil {
		return nil
	}
	for _, d := range b.second.Damaged {
		out = append(out, secondRow{Container: d.Container, damaged: d.Defect, there: d.Second})
	}
	if b.second.Root == "" {
		return out
	}
	for i := range b.second.Lacks {
		l := &b.second.Lacks[i]
		out = append(out, secondRow{Container: l.Container, lacks: l})
	}
	return out
}

// drawSecond draws that section. row draws the start of a row, and done ends it.
func (m *Model) drawSecond(add func(...string), row func(focused bool, c backup.Container, text string), done func(focused bool)) {
	b, s := &m.backup, m.backup.second
	root := m.settings.SecondCopy
	switch {
	case s == nil:
		return
	case root == "":
		add(styleMuted.Render("Ainda não há uma segunda cópia do backup. Enter escolhe onde: um disco externo, ou outro serviço."))
	case b.secondErr != "":
		add(styleAmber.Render("! " + b.secondErr))
	}
	if root != "" {
		what := "nada ainda"
		if s.Have > 0 {
			what = fmt.Sprintf("%d contêiner(es) · %s", s.Have, transfer.FormatBytes(s.Size))
		}
		if !s.At.IsZero() {
			what += " · visto " + ago(time.Since(s.At))
		}
		add(styleMuted.Render(root + ": " + what))
		if len(s.Lacks) > 0 {
			add(styleMuted.Render(fmt.Sprintf("Faltam %d · %s", len(s.Lacks), transfer.FormatBytes(s.Need))))
		}
	}
	add("")
	cur, rows, parted := b.cur[backupSecond], b.secondRows(), false
	for i, r := range rows {
		name := strings.TrimSuffix(r.Name, ".tar.enc")
		if r.damaged != "" {
			where := "No backup"
			if r.there {
				where = "Na segunda cópia"
			}
			row(i == cur, r.Container, glyphErr+" "+name)
			add(styleRed.Render("    " + where + ": " + r.damaged))
			done(i == cur)
			continue
		}
		if !parted && i > 0 {
			add("")
		}
		parted = true
		if r.lacks.Score > 0 {
			name = fmt.Sprintf("★%d %s", r.lacks.Score, name)
		}
		row(i == cur, r.Container, name)
		what := transfer.FormatBytes(r.lacks.Need)
		if r.lacks.Old {
			what += " · lá há outra versão, ou só uma parte"
		}
		add(styleDim.Render("    " + what))
		if i == cur {
			add(styleMuted.Render("    " + glyphArchive + " " + r.Target))
		}
		done(i == cur)
	}
	if root != "" && len(rows) == 0 && s.Have > 0 {
		add(styleGreen.Render(glyphOK + " Todo o backup tem uma segunda cópia."))
	}
}

// ago tells how long since something was.
func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "agora"
	case d < time.Hour:
		return fmt.Sprintf("há %d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("há %d h", int(d.Hours()))
	}
	return fmt.Sprintf("há %d dias", int(d.Hours()/24))
}

// unmarkContainers takes the marks off targets.
func (b *backupState) unmarkContainers(targets []string) {
	for _, t := range targets {
		delete(b.marked, t)
	}
}

// editSetting shows a setting in its tab, to be typed.
func (m *Model) editSetting(key string) tea.Cmd {
	m.modal, m.modalScroll, m.tab = ModalNone, 0, TabSettings
	m.cfgCur = max(0, slices.IndexFunc(m.configRows(), func(r cfgRow) bool { return r.key == key }))
	_, cmd := m.handleSettingsKey("enter")
	return cmd
}
