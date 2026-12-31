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
	"anicli-tui/internal/i18n"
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
	videos  []string // damaged ones in containers that are whole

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
	rep, pass := m.backup.rep, m.effectiveRemotePassword("")
	return func() tea.Msg {
		defer stop()
		return msgSecondFound{seq, findSecond(ctx, targets, rep, root, pass, ask, opts)}
	}
}

func findSecond(ctx context.Context, targets []string, rep *backup.Report, root, pass string, ask func(context.Context, string) (archive.Space, error), opts archive.DeleteOptions) *secondFound {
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
				if !ok || was.Defect != "" || !was.Looked {
					whole = 0
				} else if f.oldest.IsZero() || was.At.Before(f.oldest) {
					f.oldest = was.At
				}
				if was.Defect != "" {
					f.defects = append(f.defects, p.Name+": "+was.Defect)
				}
			}
			f.whole += whole
			for _, v := range archive.BadVideosIn(ctx, c, archive.PeekOptions{Password: pass, RcloneBin: opts.RcloneBin, RcloneFlags: opts.RcloneFlags, Once: true}) {
				f.videos = append(f.videos, v.String())
			}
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
		return i18n.F("%d checked before: v only reads the rest.", f.whole)
	case len(f.videos) > 0:
		return i18n.F("✓ Checked %s: apart from that, all is whole.", ago(time.Since(f.oldest)))
	case f.containers == 1:
		return i18n.F("✓ Checked %s: it is whole.", ago(time.Since(f.oldest)))
	}
	return i18n.F("✓ Checked already, the first %s: they are whole.", ago(time.Since(f.oldest)))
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
	case key == "enter", i18n.Yes(key):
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
	what := i18n.T("all that is missing")
	if s.targets != nil {
		what = i18n.F("%d containers", f.containers)
		if len(f.items) == 1 {
			what = strings.TrimSuffix(f.items[0].Entry.Name, ".tar.enc")
		}
	}
	j := queue.Job{Kind: kind, Label: i18n.F("Check %s", what), Targets: f.targets}
	if kind == queue.Check { // all of them were, so this is about reading them again
		j.Again = f.whole == f.containers
	}
	why := i18n.T("To check them, the containers are opened. Type their password:")
	if kind == queue.Copy {
		j.Label = i18n.F("Copy %s → %s", what, shortPlace(m.settings.SecondCopy))
		j.RemoteDir, j.Replace, j.Through, j.Anew = m.settings.SecondCopy, s.replace, s.through, f.gone
		why = i18n.T("On their way, the containers are opened to be checked. Type their password:")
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
	from := i18n.T("are downloaded without keeping anything")
	if !archive.IsRcloneRemotePath(root) {
		from = i18n.T("are read from the disk")
	}
	m.openConfirm(confirmState{
		title: i18n.T("Check the second copy?"),
		lines: []string{
			i18n.F("The containers of %s (%s) %s to their end, to see whether they are still whole and like those of the backup.", root, transfer.FormatBytes(s.Size), from),
			"", i18n.T("What was checked and has the same date is also read again: disks lose data without telling."),
			"", i18n.T("It may take long. Other transfers go first, and you can stop and go on later."),
		},
		yesLabel: i18n.T("Check##title"),
		onYes: func() tea.Cmd {
			m.queueLong(queue.Job{Kind: queue.Check, Label: i18n.T("Check the second copy"), Targets: []string{root}, Again: true}, i18n.T("To check them, the containers are opened. Type their password:"))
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
	goes, free := i18n.F("%s go", transfer.FormatBytes(f.need)), transfer.FormatBytes(f.space.Free)
	switch {
	case f.lacks == 0:
		return i18n.T("✓ It is all there already")
	case f.space.Over():
		return i18n.F("✗ It takes no uploads: it is over its limit (%s in use of %s)", transfer.FormatBytes(f.space.Used), transfer.FormatBytes(f.space.Total))
	case f.space.Free < 0 && f.late:
		return i18n.F("? It didn't answer about its free space: %s", goes)
	case f.space.Free < 0:
		return i18n.F("? Unknown free space: %s", goes)
	case f.space.Free >= f.need:
		return i18n.F("✓ It fits: %s and %s are free", goes, free)
	}
	return i18n.F("! Not everything fits: %s and %s are free. What fits goes", goes, free)
}

func (m *Model) viewSecondModal(w, h, boxW, innerW int) string {
	title := i18n.T("Second copy")
	s, f, root := &m.second, m.second.found, m.settings.SecondCopy
	if f == nil {
		lines := []string{"", styleCyan.Render(m.spin()) + styleMuted.Render(i18n.T(" Looking at what is there, and at what has a second copy already…")), ""}
		return m.renderScrollableModal(w, h, boxW, title, lines, i18n.T("Esc Back"), -1)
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
		add(styleAccent.Render, i18n.F("All that has no second copy: %d container(s) · %s", f.containers, transfer.FormatBytes(f.size)))
		add(styleDim.Render, i18n.T("  First those of the anime you rated highest."))
	} else if len(f.items) > 1 {
		add(styleRowNormal.Render, i18n.F("%d container(s) · %s", f.containers, transfer.FormatBytes(f.size)))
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
				add(styleRed.Render, i18n.F("✗ and %d more are damaged", len(f.defects)-i))
				break
			}
			add(styleRed.Render, "✗ "+d)
		}
		if len(f.videos) > 0 {
			add(styleAmber.Render, i18n.F("! %d damaged episode(s), which were like that when they came into the container. Merge or download them again:", len(f.videos)))
			for _, v := range f.videos {
				add(styleAmber.Render, "  "+v)
			}
		}
		if known := f.known(); known != "" {
			add(fateStyle(known).Render, known)
		}
	}

	var end []string
	say := func(text string) { end = append(end, fateStyle(text).Render(text)) }
	copies := f.canCopy()
	hint, buttons := "Esc", []button{}
	check := button{map[bool]string{false: i18n.T("v · Only check"), true: i18n.T("v · Check again")}[f.whole == f.containers], false, false, "v"}
	switch {
	case f.containers == 0 && s.targets != nil:
		add(styleMuted.Render, i18n.T("There are no containers there."))
	case f.outside:
		blank()
		add(styleMuted.Render, i18n.T("This isn't of the backup, so it can only be checked: read to its end to see whether all of it is whole."))
		buttons = append(buttons, check)
	case root == "":
		blank()
		add(styleRowNormal.Render, i18n.T("There is no place for a second copy yet. It can be an external disk, or another service. If something happens to the backup's account, this is what is left."))
		buttons = append(buttons, button{i18n.T("Enter · Choose where"), true, false, "enter"}, check)
	default:
		say(styleAccent.Render(i18n.F("To %s", root)))
		switch {
		case f.gone:
			say(i18n.F("! %s If the folder really was emptied, Enter copies everything again.", f.err))
		case f.err != nil:
			say("✗ " + f.err.Error())
		default:
			say(f.room())
		}
		for _, note := range [][2]string{
			{m.settings.SecondCopyNote(), i18n.T("It is of the same account as the backup: if something happens to that, both go.")},
			{archive.SecondNote(root), i18n.T("It is on the same disk as the system. Is the external disk mounted?")},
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
			how := i18n.T("Each one is read to its end on its way, to see whether it is whole.")
			if !archive.IsRcloneRemotePath(root) {
				how += i18n.T(" What goes to the disk is read back from it.")
			}
			if f.byDrive {
				how = i18n.T("Google can copy directly from one account to the other, without using your connection. But then nobody looks whether it is whole inside.")
				if s.through {
					how = i18n.T("All of it passes through here, to see whether it is whole: downloads from one account and sends to the other.")
				}
			}
			add(styleMuted.Render, how)
			if s.replace {
				say(i18n.T("! If one there has more than in the backup, it is replaced all the same."))
			} else {
				add(styleMuted.Render, i18n.T("If one there has more than in the backup, it stays as it is."))
			}
			add(styleMuted.Render, i18n.T("You can stop and go on later. Other transfers go first."))
			does, toggles := i18n.T("Enter · Copy"), i18n.T("t Replace")
			if f.gone {
				does = i18n.T("Enter · Copy everything")
			}
			if s.replace {
				toggles = i18n.T("t Keep")
			}
			if f.byDrive {
				toggles += map[bool]string{false: i18n.T(" · p Through here"), true: i18n.T(" · p Directly")}[s.through]
			}
			hint = toggles + " · Esc"
			buttons = append(buttons, button{does, true, false, "enter"})
		}
		if s.targets != nil {
			buttons = append(buttons, check)
		}
		end = append(end, "")
	}
	buttons = append(buttons, button{i18n.T("Esc · Back"), len(buttons) == 0, false, "esc"})
	return m.renderPinnedModal(w, h, boxW, title, body, append(end, buttonRow(buttons, innerW)...), hint)
}

// secondRow is a line of the window "Backup" about the second copy: something
// damaged, or a container that isn't there.
type secondRow struct {
	backup.Container
	damaged string   // what is wrong with it
	videos  []string // of it that are damaged, while it is whole
	there   bool     // at the second place
	lacks   *backup.Lacking
}

func (b *backupState) secondRows() (out []secondRow) {
	if b.second == nil {
		return nil
	}
	for _, d := range b.second.Damaged {
		out = append(out, secondRow{Container: d.Container, damaged: d.Defect, there: d.Second})
	}
	for _, v := range b.second.Videos {
		if n := len(out); n > 0 && len(out[n-1].videos) > 0 && out[n-1].Target == v.Target {
			out[n-1].videos = append(out[n-1].videos, v.Video.String())
		} else {
			out = append(out, secondRow{Container: v.Container, videos: []string{v.Video.String()}})
		}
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
		add(styleMuted.Render(i18n.T("There is no second copy of the backup yet. Enter chooses where: an external disk, or another service.")))
	case b.secondErr != "":
		add(styleAmber.Render("! " + b.secondErr))
	}
	if root != "" {
		what := i18n.T("nothing yet")
		if s.Have > 0 {
			what = i18n.F("%d container(s) · %s", s.Have, transfer.FormatBytes(s.Size))
		}
		if !s.At.IsZero() {
			what += i18n.F(" · seen %s", ago(time.Since(s.At)))
		}
		add(styleMuted.Render(root + ": " + what))
		if len(s.Lacks) > 0 {
			add(styleMuted.Render(i18n.F("%d missing · %s", len(s.Lacks), transfer.FormatBytes(s.Need))))
		}
	}
	add("")
	cur, rows, parted := b.cur[backupSecond], b.secondRows(), false
	for i, r := range rows {
		name := strings.TrimSuffix(r.Name, ".tar.enc")
		if r.damaged != "" {
			where := i18n.T("In the backup")
			if r.there {
				where = i18n.T("In the second copy")
			}
			row(i == cur, r.Container, glyphErr+" "+name)
			add(styleRed.Render("    " + where + ": " + r.damaged))
			done(i == cur)
			continue
		}
		if len(r.videos) > 0 {
			row(i == cur, r.Container, "! "+name)
			add(styleAmber.Render("    " + i18n.F("%d damaged episode(s): merge or download them again", len(r.videos))))
			for j, v := range r.videos {
				if i != cur && j == 2 && len(r.videos) > 3 {
					add(styleDim.Render("    " + i18n.F("… and %d more", len(r.videos)-j)))
					break
				}
				add(styleDim.Render("    " + v))
			}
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
			what += i18n.T(" · another version is there, or only a part")
		}
		add(styleDim.Render("    " + what))
		if i == cur {
			add(styleMuted.Render("    " + glyphArchive + " " + r.Target))
		}
		done(i == cur)
	}
	if root != "" && len(rows) == 0 && s.Have > 0 {
		add(styleGreen.Render(glyphOK + " " + i18n.T("All of the backup has a second copy.")))
	}
}

// ago tells how long since something was.
func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return i18n.T("now")
	case d < time.Hour:
		return i18n.F("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return i18n.F("%d h ago", int(d.Hours()))
	}
	return i18n.F("%d days ago", int(d.Hours()/24))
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
