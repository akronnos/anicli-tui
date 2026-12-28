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
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// trashState is the window that shows what is in the trash of a remote of the
// backup, and empties it, or takes some containers out of it: e in the window
// with the remotes.
type trashState struct {
	seq    int
	remote string
	ctx    context.Context // of the looking
	stop   context.CancelFunc
	found  *trashFound // nil while it is listed
	going  i18n.Text   // what is being done
	failed string      // why it wasn't emptied
	note   string      // what else didn't go well

	cur    string          // the container in focus, by ID; "" while only reading
	follow bool            // it stays on screen
	marked map[string]bool // by ID
	button string          // in focus, by its key
	rows   []trashRow      // the containers, from top to bottom
	lines  int             // of all there is to read
	room   int             // of which this many are on screen
}

// trashRow is a container and the lines that it takes.
type trashRow struct {
	id          string
	first, last int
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
	gone       map[string]bool // containers that were deleted from here, by ID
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

type msgUntrashFound struct {
	seq   int
	found *archive.Untrash
	err   error
}

// msgTrashTaken is how it went with some containers of a trash: back to where
// they were, or gone for good.
type msgTrashTaken struct {
	remote string
	trash  archive.Trash
	files  []archive.RemoteEntry
	errs   []error
	back   bool
}

type msgTrashEmptied struct {
	remote string
	size   int64
	err    error
}

// --- Looking ---

func (m *Model) openTrash(remote string) tea.Cmd {
	t := &m.trash
	m.modal, m.modalScroll = ModalTrash, 0
	if t.going != "" { // that is what it shows
		return nil
	}
	if t.stop != nil {
		t.stop()
	}
	ctx, stop := context.WithCancel(m.ctx)
	*t = trashState{seq: t.seq + 1, remote: remote, ctx: ctx, stop: stop, marked: make(map[string]bool)}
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
		f.unread = i18n.T("The containers' password is missing, so I don't know what is in them.")
		return nil
	case b.inv == nil:
		f.unread = strings.TrimSpace(i18n.F("I don't know whether the backup has what is in these containers. %s", b.err))
		return nil
	}
	for _, c := range b.inv.Containers {
		if !c.Read {
			f.missing = append(f.missing, c.Target)
		}
	}
	f.stage = trashReads
	ctx, seq, cs, entries, trash, containers := t.ctx, t.seq, b.inv.Containers, m.backupEntries(), f.trash, f.containers
	return func() tea.Msg {
		look := lookRemote(ctx, archive.DeleteOptions{RcloneBin: opts.RcloneBin, RcloneFlags: opts.RcloneFlags})
		all := backup.Emptied(ctx, cs, trash, containers, entries(), look, opts, func(sofar backup.TrashFates) { f.fates.Store(&sofar) })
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

// --- Choosing ---

func (m *Model) handleTrashKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	t := &m.trash
	key := msg.String()
	buttons := m.trashButtons()
	switch key {
	case "up", "k":
		m.moveTrash(-1)
		return m, nil
	case "down", "j":
		m.moveTrash(1)
		return m, nil
	case "enter":
		if len(buttons) == 0 {
			return m, nil
		}
		return m, buttons[t.focused(buttons)].do()
	case "left", "h", "shift+tab", "right", "l", "tab":
		step := 1
		if key == "left" || key == "h" || key == "shift+tab" {
			step = len(buttons) - 1
		}
		if len(buttons) > 0 {
			t.button = buttons[(t.focused(buttons)+step)%len(buttons)].key
		}
		return m, nil
	case "esc", "q", "n", "N":
		return m, m.leaveTrash()
	case "y", "Y", "s", "S":
		if !i18n.Yes(key) {
			return m, nil
		}
		key = "s"
	case "R":
		key = "r"
	case "X", "delete":
		key = "x"
	case " ", "space":
		m.markTrash()
		return m, nil
	case "a", "A":
		m.markKept()
		return m, nil
	}
	if m.scrollModal(key) {
		m.seatTrash()
		return m, nil
	}
	for _, b := range buttons {
		if b.key == key {
			return m, b.do()
		}
	}
	return m, nil
}

// trashButton is something that the window does, by its key too.
type trashButton struct {
	key, label string
	danger     bool
	do         func() tea.Cmd
}

func (t *trashState) focused(buttons []trashButton) int {
	at := slices.IndexFunc(buttons, func(b trashButton) bool { return b.key == t.button })
	if at < 0 { // the way out is the last
		at = len(buttons) - 1
	}
	return at
}

// trashButtons are those that there is something for: none while the window
// only waits.
func (m *Model) trashButtons() (out []trashButton) {
	t := &m.trash
	if t.going != "" || t.failed == "" && t.found == nil {
		return nil
	}
	if t.failed == "" && t.found.err == nil && len(t.found.trash.Files) > 0 {
		if len(t.rows) > 0 {
			out = append(out, trashButton{"r", i18n.T("R · Restore"), false, m.askUntrash}, trashButton{"x", i18n.T("X · Delete"), true, m.askTrashDelete})
		}
		out = append(out, trashButton{"s", i18n.T("Y · Empty"), true, m.askEmptyTrash})
	}
	return append(out, trashButton{"n", i18n.T("N · Back"), false, m.leaveTrash})
}

func (m *Model) leaveTrash() tea.Cmd {
	t := &m.trash
	if t.going != "" && t.going != trashAsks {
		m.setToast(i18n.F("Still %s; aniCLI tells you when it is done", t.doing()), false)
	} else {
		t.stop()
		t.going = ""
	}
	m.modal, m.modalScroll = ModalRemotes, 0
	return nil
}

// row is the container in focus among those on the list, or -1.
func (t *trashState) row() int {
	return slices.IndexFunc(t.rows, func(r trashRow) bool { return r.id == t.cur })
}

// trashOnScreen tells if a container is on screen, even if only in part.
func (m *Model) trashOnScreen(r trashRow) bool {
	return r.first < m.modalScroll+m.trash.room && r.last >= m.modalScroll
}

// moveTrash goes to the next container, or else through the text by a line:
// there is more to read than their names.
func (m *Model) moveTrash(step int) {
	t := &m.trash
	next := t.row()
	if next >= 0 {
		next += step
	} else if step > 0 {
		next = slices.IndexFunc(t.rows, m.trashOnScreen)
	}
	if next >= 0 && next < len(t.rows) && m.trashOnScreen(t.rows[next]) {
		t.cur, t.follow = t.rows[next].id, true
		return
	}
	m.modalScroll += step
	m.seatTrash()
}

// seatTrash keeps the focus on a container that is on screen, once the text
// was moved: the edge takes it along.
func (m *Model) seatTrash() {
	t := &m.trash
	t.follow = false
	m.modalScroll = max(0, min(m.modalScroll, t.lines-t.room))
	at := t.row()
	if at < 0 || m.trashOnScreen(t.rows[at]) {
		return
	}
	above := t.rows[at].last < m.modalScroll
	for _, r := range t.rows {
		if m.trashOnScreen(r) {
			if t.cur = r.id; above {
				return
			}
		}
	}
}

// pickTrash puts a container in focus, on screen, if none is.
func (m *Model) pickTrash() (was bool) {
	t := &m.trash
	at := t.row()
	switch {
	case at >= 0 && m.trashOnScreen(t.rows[at]):
		return true
	case len(t.rows) == 0:
		return false
	case at < 0:
		at = max(0, slices.IndexFunc(t.rows, m.trashOnScreen))
	}
	t.cur, t.follow = t.rows[at].id, true
	return false
}

func (m *Model) markTrash() {
	t := &m.trash
	if t.going != "" || !m.pickTrash() {
		return
	}
	if t.marked[t.cur] {
		delete(t.marked, t.cur)
	} else {
		t.marked[t.cur] = true
	}
	if at := t.row(); at+1 < len(t.rows) {
		t.cur, t.follow = t.rows[at+1].id, true
	}
}

// markKept marks the containers whose episodes the backup has, or takes the
// marks off them.
func (m *Model) markKept() {
	t := &m.trash
	if t.going != "" || t.found == nil {
		return
	}
	_, kinds := m.trashSorted()
	kept := slices.Concat(kinds[trashVersion], kinds[trashSame])
	if len(kept) == 0 {
		m.setToast(i18n.T("None of those I have seen is all in the backup"), false)
		return
	}
	id := func(i int) string { return t.found.containers[i].ID }
	all := !slices.ContainsFunc(kept, func(i int) bool { return !t.marked[id(i)] })
	for _, i := range kept {
		if all {
			delete(t.marked, id(i))
		} else {
			t.marked[id(i)] = true
		}
	}
}

// chosen are the containers that were marked, or else the one in focus.
func (t *trashState) chosen() (out []archive.RemoteEntry) {
	for _, c := range t.found.containers {
		if t.marked[c.ID] || len(t.marked) == 0 && t.cur != "" && c.ID == t.cur {
			out = append(out, c)
		}
	}
	return out
}

// chooseTrash is what was chosen, for something that is done to it: without
// anything, it says how to choose.
func (m *Model) chooseTrash() []archive.RemoteEntry {
	files := m.trash.chosen()
	if len(files) == 0 {
		m.pickTrash()
		m.setToast(i18n.T("Choose a container with ↑↓, or mark several with ␣"), false)
	}
	return files
}

// drop takes what was deleted for good out of the list.
func (t *trashState) drop(done []archive.RemoteEntry) {
	f := t.found
	if f.gone == nil {
		f.gone = make(map[string]bool)
	}
	for _, d := range done {
		f.gone[d.ID] = true
		delete(t.marked, d.ID)
	}
	left := func(r trashRow) bool { return !f.gone[r.id] }
	if at := t.row(); at >= 0 && !left(t.rows[at]) { // the next one, or else the one before
		t.cur = ""
		if next := slices.IndexFunc(t.rows[at:], left); next >= 0 {
			t.cur = t.rows[at+next].id
		} else if before := slices.DeleteFunc(slices.Clone(t.rows[:at]), func(r trashRow) bool { return !left(r) }); len(before) > 0 {
			t.cur = before[len(before)-1].id
		}
	}
	f.trash.Files = slices.DeleteFunc(slices.Clone(f.trash.Files), func(e archive.RemoteEntry) bool { return e.ID != "" && f.gone[e.ID] })
}

// --- Some of it ---

func (m *Model) trashOptions() archive.DeleteOptions {
	return archive.DeleteOptions{RcloneBin: m.settings.RcloneBin, RcloneFlags: slices.Clone(m.settings.RcloneFlags)}
}

// trashAsks is what goes on before the question, and stops with the window.
const trashAsks i18n.Text = "Looking at how to restore…"

// doing is what is being done, to go in a sentence.
func (t *trashState) doing() string {
	return strings.ToLower(strings.TrimSuffix(i18n.T(t.going), "…"))
}

// askUntrash asks before bringing back what was chosen, once it is known what
// that takes.
func (m *Model) askUntrash() tea.Cmd {
	t := &m.trash
	files := m.chooseTrash()
	if len(files) == 0 {
		return nil
	}
	t.going, t.note = trashAsks, ""
	seq, trash, opts, ctx := t.seq, t.found.trash, m.trashOptions(), t.ctx
	return func() tea.Msg {
		u, err := trash.FindUntrash(ctx, files, opts)
		return msgUntrashFound{seq, u, err}
	}
}

func (m *Model) handleUntrashFound(msg msgUntrashFound) {
	t := &m.trash
	if msg.seq != t.seq || t.ctx.Err() != nil { // it was left meanwhile
		return
	}
	if t.going = ""; m.modal != ModalTrash { // something else was opened over it
		return
	}
	u := msg.found
	var cant []string
	if msg.err != nil {
		cant = append(cant, msg.err.Error())
	} else {
		cant = trashErrors(u.Files, u.Errs)
	}
	if msg.err != nil || u.Can() == 0 {
		t.note, t.follow, m.modalScroll = i18n.F("Couldn't restore. %s", strings.Join(cant, ". ")), false, 0
		return
	}
	var size, more int64
	for i, f := range u.Files {
		if u.Errs[i] == nil {
			size += f.Size
		}
	}
	for _, f := range u.Along {
		more += max(0, f.Size)
	}
	text := i18n.T("Goes back to where it was: 1 container")
	if n := u.Can(); n > 1 {
		text = i18n.F("Go back to where they were: %d containers", n)
	}
	lines := []string{text + ", " + transfer.FormatBytes(size) + ".", ""}
	// What to know before comes first: the names may not fit on the screen.
	if len(u.Along) > 0 {
		lines = append(lines, i18n.F("! The folder %s was deleted whole, so it comes back with all it had: %s more, %s.", strings.Join(u.Dirs, i18n.T(" and ")), nArquivos(len(u.Along)), transfer.FormatBytes(more)))
	}
	switch stay := t.partsThatStay(u); len(stay) {
	case 0:
	case 1:
		lines = append(lines, i18n.F("! Another part stays in the trash: %s. To have it back whole, mark that too.", stay[0]))
	default:
		lines = append(lines, i18n.F("! Other parts stay in the trash: %s. To have it back whole, mark those too.", strings.Join(stay, ", ")))
	}
	for _, l := range cant {
		lines = append(lines, i18n.F("✗ Can't restore %s", l))
	}
	if len(lines) > 2 {
		lines = append(lines, "")
	}
	for i, f := range u.Files {
		if u.Errs[i] == nil {
			lines = append(lines, f.Name+" · "+transfer.FormatBytes(f.Size), "  "+placeOf(t.found.trash, f))
		}
	}
	m.openConfirm(confirmState{title: i18n.T("Restore?"), lines: lines, yesLabel: i18n.T("Restore"), onYes: func() tea.Cmd { return m.takeFromTrash(u.Files, u) }})
}

// partsThatStay are the files in the trash that belong together with some of
// those that go back to where they were.
func (t *trashState) partsThatStay(u *archive.Untrash) (out []string) {
	for _, c := range t.found.containers {
		of, _ := paths.SplitContainerPart(c.RelPath)
		part := false
		for i, f := range u.Files {
			if f.RelPath == c.RelPath { // it, or another in its place
				part = false
				break
			}
			whole, _ := paths.SplitContainerPart(f.RelPath)
			part = part || u.Errs[i] == nil && whole == of
		}
		if part && !t.found.gone[c.ID] && !slices.ContainsFunc(u.Along, func(e archive.RemoteEntry) bool { return e.ID == c.ID }) {
			out = append(out, c.Name)
		}
	}
	return out
}

func trashErrors(files []archive.RemoteEntry, errs []error) (out []string) {
	for i, err := range errs {
		if err != nil {
			out = append(out, files[i].Name+": "+err.Error())
		}
	}
	return out
}

// placeOf is the folder that a file of a trash was in.
func placeOf(t archive.Trash, f archive.RemoteEntry) string {
	if dir := path.Dir(f.RelPath); dir != "." {
		return dir
	}
	return t.Root
}

// takeFromTrash brings files back, as u found how to, or deletes them for good
// without it.
func (m *Model) takeFromTrash(files []archive.RemoteEntry, u *archive.Untrash) tea.Cmd {
	t := &m.trash
	t.going = "Deleting…"
	if u != nil {
		t.going = "Restoring…"
	}
	t.note = ""
	m.deleting++
	out := msgTrashTaken{remote: t.remote, trash: t.found.trash, files: files, back: u != nil}
	opts, ctx := m.trashOptions(), m.ctx
	return func() tea.Msg {
		if u != nil {
			out.errs = u.Run(ctx, opts)
		} else {
			out.errs = out.trash.Delete(ctx, files, opts)
		}
		return out
	}
}

func (m *Model) askTrashDelete() tea.Cmd {
	t := &m.trash
	files := m.chooseTrash()
	if len(files) == 0 {
		return nil
	}
	size, what := int64(0), i18n.T("1 container")
	for _, f := range files {
		size += f.Size
	}
	if len(files) > 1 {
		what = i18n.F("%d containers", len(files))
	}
	lines := []string{i18n.F("Goes for good, with no way back: %s, %s. The rest of the trash stays as it is.", what, transfer.FormatBytes(size)), ""}
	known, _ := m.trashSorted()
	for _, f := range files {
		lines = append(lines, f.Name+" · "+transfer.FormatBytes(f.Size))
		at := slices.IndexFunc(t.found.containers, func(c archive.RemoteEntry) bool { return c.ID == f.ID })
		switch {
		case at >= len(known.Fates) || known.Fates[at].Pending():
			lines = append(lines, i18n.T("  ? I don't know what is in it"))
		case trashKindOf(known.Fates[at]) == trashSame:
			lines = append(lines, i18n.T("  ✓ The same as what is in the backup"))
		default:
			for _, l := range known.Fates[at].Lines() {
				lines = append(lines, "  "+l)
			}
		}
	}
	lines = append(lines, "", i18n.T(trashSpace))
	m.openConfirm(confirmState{title: i18n.T("Delete for good?"), lines: lines, yesLabel: i18n.T("Delete"), danger: true, onYes: func() tea.Cmd { return m.takeFromTrash(files, nil) }})
	return nil
}

func (m *Model) handleTrashTaken(msg msgTrashTaken) tea.Cmd {
	m.deleting--
	t := &m.trash
	t.going = ""
	var done []archive.RemoteEntry
	var size int64
	for i, f := range msg.files {
		if msg.errs[i] == nil {
			done = append(done, f)
			size += f.Size
		}
	}
	failed := trashErrors(msg.files, msg.errs)
	verb := i18n.T("Couldn't delete")
	text := i18n.F("%d containers deleted for good · %s", len(done), transfer.FormatBytes(size))
	if len(done) == 1 {
		text = i18n.F("%s deleted for good · %s", done[0].Name, transfer.FormatBytes(size))
	}
	if msg.back {
		verb = i18n.T("Couldn't restore")
		if text = i18n.F("%d containers went back to where they were", len(done)); len(done) == 1 {
			text = i18n.F("%s went back to %s", done[0].Name, placeOf(msg.trash, done[0]))
		}
	}
	if len(failed) > 0 {
		m.setToast(verb+": "+failed[0], true)
	} else {
		m.setToast(text, false)
	}

	cmds := []tea.Cmd{m.cmdRemoteRoom()}
	if msg.back && len(done) > 0 {
		m.uploadsDone.Add(1) // has the backup read again, and the folder on screen listed
		m.remoteLists.forget()
	}
	over := m.modal == ModalConfirm && m.confirm.returnTo == ModalTrash // the question whether to quit
	switch {
	case !msg.back: // the backup is the same, and so is what the rest of the trash has
		t.drop(done)
		t.button = ""
	case m.modal == ModalTrash || over:
		confirm, scroll := m.confirm, m.modalScroll
		cmds = append(cmds, m.openTrash(msg.remote))
		if over {
			m.modal, m.confirm, m.modalScroll = ModalConfirm, confirm, scroll
		}
	default:
		t.stop()
	}
	if len(failed) > 0 {
		m.trash.note = verb + ". " + strings.Join(failed, ". ")
		if t.follow = false; m.modal == ModalTrash {
			m.modalScroll = 0
		}
	}
	return tea.Batch(cmds...)
}

// trashSpace is what to expect of the space.
const trashSpace i18n.Text = "Google frees the space little by little: from minutes to a few days."

// --- All of it ---

// askEmptyTrash asks again, with what goes for good: the window is also there
// just to look at, and one key by mistake must not do it.
func (m *Model) askEmptyTrash() tea.Cmd {
	t := &m.trash
	lines := []string{i18n.F("All that is in the trash of %s goes for good: %s, %s. It can't be undone.", shortRemote(t.remote, m.settings.Remotes()), nArquivos(len(t.found.trash.Files)), transfer.FormatBytes(t.found.trash.Size())), ""}
	_, kinds := m.trashSorted()
	for _, l := range m.trashTally(kinds) {
		if !strings.HasPrefix(l, "✓") {
			lines = append(lines, l)
		}
	}
	if t.found.stage != trashTold {
		lines = append(lines, i18n.T("? I haven't seen all that is in it yet"))
	}
	if len(lines) > 2 {
		lines = append(lines, "")
	}
	m.openConfirm(confirmState{
		title:    i18n.T("Really empty it?"),
		lines:    append(lines, i18n.T(trashSpace)),
		yesLabel: i18n.T("Empty##verb"),
		danger:   true,
		onYes:    m.emptyTrash,
	})
	return nil
}

func (m *Model) emptyTrash() tea.Cmd {
	t := &m.trash
	t.stop() // the looking, which is of no use now
	t.going = "Emptying…"
	m.deleting++
	remote, trash, bin, flags, ctx := t.remote, t.found.trash, m.settings.RcloneBin, slices.Clone(m.settings.RcloneFlags), m.ctx
	return func() tea.Msg {
		return msgTrashEmptied{remote, trash.Size(), archive.EmptyTrash(ctx, trash, bin, flags)}
	}
}

func (m *Model) handleTrashEmptied(msg msgTrashEmptied) tea.Cmd {
	m.deleting--
	t := &m.trash
	t.going = ""
	name := shortRemote(msg.remote, m.settings.Remotes())
	if msg.err != nil {
		t.failed = i18n.F("Couldn't empty it: %s", msg.err)
		if m.modal == ModalTrash {
			m.modalScroll = 0
		} else {
			m.setToast(i18n.F("Trash of %s: %s", name, msg.err), true)
		}
		return nil
	}
	if m.remotes.emptied == nil {
		m.remotes.emptied = make(map[string]time.Time)
	}
	m.remotes.emptied[msg.remote] = time.Now()
	m.setToast(i18n.F("Trash of %s emptied: %s", name, transfer.FormatBytes(msg.size)), false)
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
var trashTexts = [trashKinds]struct{ one, more, title i18n.Text }{
	trashOnly:    {"✗ 1 container has episodes that aren't in the backup", "✗ %d containers have episodes that aren't in the backup", "Missing from the backup"},
	trashUnknown: {"? I don't know what is in 1 container", "? I don't know what is in %d containers", "Couldn't be seen"},
	trashExtras:  {"! 1 container has extras or music that may not be in the backup", "! %d containers have extras or music that may not be in the backup", "Just more extras or music"},
	trashVersion: {"✓ 1 container is another version of what is in the backup", "✓ %d containers are another version of what is in the backup", "In another version"},
	trashSame:    {"✓ 1 container is the same as what is in the backup", "✓ %d containers are the same as what is in the backup", "The same"},
}

func nArquivos(n int) string {
	if n == 1 {
		return i18n.T("1 file")
	}
	return i18n.F("%d files", n)
}

func (m *Model) viewTrashModal(w, h, boxW, innerW int) string {
	title := i18n.T("Trash")
	t := &m.trash
	f := t.found
	back := buttonRow([]button{{i18n.T("Enter · Back"), true, false, "esc"}}, innerW)
	switch {
	case t.failed != "":
		return m.renderPinnedModal(w, h, boxW, title, []string{styleRed.Render(glyphErr + " " + t.failed)}, back, i18n.T("Esc Back"))
	case f == nil:
		return m.renderScrollableModal(w, h, boxW, title, []string{"", styleCyan.Render(m.spin()) + styleMuted.Render(i18n.T(" Looking at what is in the trash…")), ""}, i18n.T("Esc Back"), -1)
	case f.err != nil:
		return m.renderPinnedModal(w, h, boxW, title, []string{styleRed.Render(glyphErr + " " + f.err.Error())}, back, i18n.T("Esc Back"))
	case len(f.trash.Files) == 0:
		return m.renderPinnedModal(w, h, boxW, title, []string{styleMuted.Render(i18n.F("There is nothing in the trash of %s.", shortRemote(t.remote, m.settings.Remotes())))}, back, i18n.T("Esc Back"))
	}
	body := m.trashBody(innerW)
	var end []string
	hint := i18n.T("␣ Mark · A Mark the ✓ · Esc")
	switch t.going {
	case "":
		end = m.trashEnd(h, innerW)
	case trashAsks:
		end, hint = []string{styleCyan.Render(m.spin()) + styleMuted.Render(" "+i18n.T(t.going))}, i18n.T("Esc Back")
	default:
		end, hint = []string{styleCyan.Render(m.spin()) + styleMuted.Render(" "+i18n.T(t.going))}, i18n.F("Esc Leave it %s", t.doing())
	}
	if len(t.rows) == 0 && t.going == "" {
		hint = i18n.T("←→ Choose · Esc")
	}
	keep := inView{first: -1}
	if at := t.row(); at >= 0 && t.follow {
		keep.first, keep.last = t.rows[at].first, t.rows[at].last
	}
	t.lines = len(body)
	out, room := m.renderPinnedList(w, h, boxW, title, body, end, hint, keep)
	t.room = room
	return out
}

// trashEnd is what the window ends with: how much was marked, and what can be
// done.
func (m *Model) trashEnd(h, innerW int) []string {
	t := &m.trash
	says := styleRed.Render(i18n.T("Emptying deletes for good, with no way back."))
	if n := len(t.marked); n > 0 {
		size := int64(0)
		for _, f := range t.chosen() {
			size += f.Size
		}
		text := i18n.F("%s %d marked · %s", glyphChecked, n, transfer.FormatBytes(size))
		if n == 1 {
			text = i18n.F("%s 1 marked · %s", glyphChecked, transfer.FormatBytes(size))
		}
		says = styleGreen.Render(text)
	}
	end := []string{says}
	if h >= 24 {
		end = append(end, "")
	}
	buttons := m.trashButtons()
	row := make([]button, len(buttons))
	for i, b := range buttons {
		key := b.key
		if key == "s" { // which is only a yes in Portuguese
			key = "y"
		}
		row[i] = button{b.label, i == t.focused(buttons), b.danger, key}
	}
	if all := buttonRow(row, innerW); len(all) == 1 || len(row) < 4 {
		return append(end, all...)
	}
	return append(append(end, buttonRow(row[:2], innerW)...), buttonRow(row[2:], innerW)...)
}

// trashSorted is what is known of the containers, and which of them are of
// each kind.
func (m *Model) trashSorted() (known backup.TrashFates, kinds [trashKinds][]int) {
	f := m.trash.found
	if p := f.fates.Load(); p != nil {
		known = *p
	}
	for i, c := range f.containers {
		switch {
		case f.gone[c.ID]:
		case f.unread != "":
			kinds[trashUnknown] = append(kinds[trashUnknown], i)
		case i < len(known.Fates) && !known.Fates[i].Pending():
			k := trashKindOf(known.Fates[i])
			kinds[k] = append(kinds[k], i)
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
			out = append(out, i18n.T(trashTexts[k].one))
		default:
			out = append(out, fmt.Sprintf(i18n.T(trashTexts[k].more), len(is)))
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
		sum(f.rest, i18n.T("? %s with names encrypted by rclone (crypt): they may be the backup's · %s"))
	} else {
		sum(f.rest, i18n.T("! %s from outside aniCLI · %s"))
	}
	if f.hidden > 0 {
		out = append(out, i18n.F("! The account says there are %s more, which don't show here: see drive.google.com", transfer.FormatBytes(f.hidden)))
	}
	sum(f.ours, i18n.T("✓ %s of aniCLI itself (temporary, tests, sync) · %s"))
	return out
}

// trashBody says what is in the trash: how much of each kind, then which.
func (m *Model) trashBody(innerW int) (body []string) {
	t, b := &m.trash, &m.backup
	f := t.found
	put := func(line string) { body = append(body, wrapStyled(line, innerW)...) }
	add := func(st lipgloss.Style, text string) { put(st.Render(text)) }
	wait := func(text string) {
		put(styleCyan.Render(m.spin()) + styleMuted.Render(" "+text))
	}
	if t.note != "" {
		add(styleRed, glyphErr+" "+t.note)
		body = append(body, "")
	}
	add(styleAccent, fmt.Sprintf("%s · %s · %s", shortRemote(t.remote, m.settings.Remotes()), nArquivos(len(f.trash.Files)), transfer.FormatBytes(f.trash.Size())))
	if f.trash.Whole {
		add(styleMuted, i18n.T("It is the trash of the whole account: it also has what was deleted outside aniCLI."))
	} else {
		add(styleMuted, i18n.F("It is what was deleted from this folder of a shared drive: %s", f.trash.Root))
	}
	body = append(body, "")

	known, kinds := m.trashSorted()
	slow := known.Slow
	switch {
	case t.going != "" || f.stage == trashTold:
		slow = ""
	case f.stage == trashReads:
		wait(i18n.F("Looking at what is in the containers… %d of %d", known.Read, len(f.containers)))
	case b.total > 0:
		wait(i18n.F("First reading what changed in the backup… %d of %d", b.done, b.total))
		if b.inv != nil {
			slow = backup.Slow(b.inv.Containers)
		}
	default:
		wait(i18n.T("First looking at what changed in the backup…"))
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
		add(styleAmber, i18n.F("! I didn't count on %s: it went or changed after the backup was read, or the remote didn't answer.", backup.ShortTargets(known.Doubt)))
	}
	switch n := len(f.missing); {
	case n == 1:
		add(styleAmber, i18n.F("! Couldn't read %s, of the backup: what is in it counts here as if it were missing.", backup.ShortTargets(f.missing)))
	case n > 1:
		add(styleAmber, i18n.F("! Couldn't read %d containers of the backup: what is in them counts here as if it were missing.", n))
	}

	t.rows = t.rows[:0]
	seen := make([]bool, len(f.containers))
	for i, c := range f.containers {
		seen[i] = f.gone[c.ID]
	}
	container := func(i int, lines []string) {
		seen[i] = true
		e := f.containers[i]
		row := trashRow{id: e.ID, first: len(body)}
		mark := glyphUnchecked
		if t.marked[e.ID] {
			mark = glyphChecked
		}
		name := mark + " " + e.Name + " · " + transfer.FormatBytes(e.Size)
		if e.ID != "" && e.ID == t.cur {
			add(styleAccent, "› "+name)
		} else {
			add(styleRowNormal, "  "+name)
		}
		if e.ID != "" {
			body[row.first] = tapRow(len(t.rows), " ") + body[row.first]
		}
		where := placeOf(f.trash, e)
		if !e.ModTime.IsZero() {
			where += i18n.F(" · from %s##date", e.ModTime.Local().Format(i18n.T("2006-01-02")))
		}
		add(styleDim, "    "+where)
		for _, l := range lines {
			add(fateStyle(l), "    "+l)
		}
		if row.last = len(body) - 1; e.ID != "" { // Google Drive's always have one
			t.rows = append(t.rows, row)
		}
	}
	for k, is := range kinds {
		if len(is) == 0 {
			continue
		}
		body = append(body, rowsEnd)
		add(styleKey, i18n.T(trashTexts[k].title))
		if trashKind(k) == trashOnly {
			add(styleMuted, i18n.T("To keep one, choose it with ↑↓ and restore it with R."))
		}
		for _, i := range is {
			var lines []string
			if f.unread == "" && trashKind(k) != trashSame {
				lines = known.Fates[i].Lines()
			}
			container(i, lines)
		}
	}
	if slices.Contains(seen, false) {
		body = append(body, rowsEnd)
		add(styleKey, i18n.T("Not seen yet"))
		for i, was := range seen {
			if !was {
				container(i, nil)
			}
		}
	}
	if len(f.rest) > 0 {
		body = append(body, rowsEnd)
		if f.trash.Crypt {
			add(styleKey, i18n.T("With their names encrypted"))
		} else {
			add(styleKey, i18n.T("From outside aniCLI"))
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
