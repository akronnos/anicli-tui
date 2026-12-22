package tui

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/transfer"
)

// backupState is the window "Backup" (D), and what the ☁ in the lists say.
type backupState struct {
	inv   *backup.Inventory
	marks *backup.Report // against what the user has watched
	rep   *backup.Report // against the statuses the window asks for

	list, listOf []mal.MatchedAnime // see backupMatched

	feed        *backupFeed // the reading going on, if any
	done, total int
	warning     string
	err         string
	uploads     int64 // m.uploadsDone when it was last read

	// The catalog may change, and the backup too, while seasons are looked up.
	catalogs int // counts changes of the catalog
	version  int // counts readings of the backup

	asking bool // AniList is being asked while containers are read
	asked  time.Time

	status  int // of backupStatuses
	section backupSection
	picked  bool // the user chose the section
	cur     [backupSections]int
	marked  map[string]bool // anime, by backupKey
	finding bool            // folders are being looked for

	folder backupFolder
}

// backupFolder keeps the marks of the folder on screen.
type backupFolder struct {
	path  string
	files int
	of    *backup.Report
	marks map[string]backup.Mark
}

type backupSection int

const (
	backupMissing backupSection = iota
	backupPartial
	backupWhole
	backupCopies
	backupUnread
	backupSections
)

var backupStatuses = []struct {
	label, empty string
	want         func(status string) bool
}{
	{"Completos", "que você completou", func(s string) bool { return s == mal.StatusCompleted }},
	{"Vendo", "que você está vendo", func(s string) bool { return s == mal.StatusWatching }},
	{"Planejados", "que você planeja ver", func(s string) bool { return s == mal.StatusPlanToWatch }},
	{"Todos", "da sua lista", nil},
}

// backupSeen is what the ☁ go by: what the user has begun to watch.
func backupSeen(status string) bool {
	return status != mal.StatusPlanToWatch && status != mal.StatusDropped
}

const backupTitle = "Backup"

// backupFeed carries what is read to the window. Readings that come faster
// than they are sorted out are taken together.
type backupFeed struct {
	wake chan struct{}

	mu          sync.Mutex
	cs          []backup.Container
	done, total int
	finished    bool
	warning     string
	err         error
}

func (f *backupFeed) change(set func()) {
	f.mu.Lock()
	set()
	f.mu.Unlock()
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

type msgBackup struct {
	feed        *backupFeed // nil when nothing was read, only sorted out again
	inv         *backup.Inventory
	done, total int
	finished    bool
	warning     string
	err         error
	catalogs    int
	version     int
	asked       bool // with AniList
}

// msgSortBackup comes a moment after a catalog did.
type msgSortBackup struct{ catalogs int }

const (
	catalogSettles = 250 * time.Millisecond
	// asksEvery is how often AniList is asked while containers are being
	// read: it takes only so many requests a minute.
	asksEvery = 15 * time.Second
)

type msgBackupFolders struct {
	key     string
	anime   []backup.Anime
	targets []string
	lost    []string // titles whose folder wasn't found
	err     error
}

// --- Reading ---

// backupEntries is what the backup is recognised by. It is safe to call the
// result from another goroutine.
func (m *Model) backupEntries() func() []catalog.Entry {
	cat, ws, cloud := m.catAll, m.wsAll, m.cloudFolders
	return func() []catalog.Entry { return catalog.MergeEntries(catalog.MergeEntries(cat, ws), cloud) }
}

// catalogChanged has the backup recognised by the new catalog. Three come one
// after the other when the program starts, so it waits for the last.
func (m *Model) catalogChanged() tea.Cmd {
	m.backup.catalogs++
	out := msgSortBackup{m.backup.catalogs}
	return tea.Tick(catalogSettles, func(time.Time) tea.Msg { return out })
}

func (m *Model) handleSortBackup(msg msgSortBackup) tea.Cmd {
	if msg.catalogs != m.backup.catalogs {
		return nil
	}
	return m.cmdSortBackup(false)
}

// cmdSortBackup works out what is in the backup from what was read before.
// Unless ask, seasons go by what was looked up before.
func (m *Model) cmdSortBackup(ask bool) tea.Cmd {
	b, ctx, entries := &m.backup, m.ctx, m.backupEntries()
	out := msgBackup{catalogs: b.catalogs, version: b.version, asked: ask}
	known := backup.Known
	if b.inv != nil {
		cs := b.inv.Containers
		known = func() []backup.Container { return cs }
	}
	return func() tea.Msg {
		if cs := known(); len(cs) > 0 {
			out.inv = backup.Identify(ctx, cs, entries(), !ask)
		}
		return out
	}
}

// startBackupScan reads the backup, unless it is being read.
func (m *Model) startBackupScan() tea.Cmd {
	b := &m.backup
	if b.feed != nil {
		return nil
	}
	opts := backup.Options{Remote: m.settings.DefaultRemote, Password: m.effectiveRemotePassword(""), RcloneBin: m.settings.RcloneBin, RcloneFlags: m.settings.RcloneFlags}
	b.err, b.warning = "", ""
	switch {
	case opts.Remote == "":
		b.err = "Nenhum remoto configurado. Defina o destino padrão na aba " + tabNames[TabSettings] + "."
		return nil
	case opts.Password == "":
		b.err = "Falta a senha dos contêineres. Informe-a na aba " + tabNames[TabRemote] + " ou salve uma padrão em " + tabNames[TabSettings] + "."
		return nil
	}
	b.uploads = m.uploadsDone.Load()
	b.done, b.total = 0, 0
	f := &backupFeed{wake: make(chan struct{}, 1)}
	b.feed = f
	opts.OnRead = func(done, total int, sofar []backup.Container) {
		f.change(func() { f.cs, f.done, f.total = sofar, done, total })
	}
	scan, ctx := m.backupScan, m.ctx
	if scan == nil {
		scan = backup.Scan
	}
	go func() {
		cs, warning, err := scan(ctx, opts)
		f.change(func() {
			f.finished, f.warning, f.err = true, warning, err
			if err == nil {
				f.cs = cs
			}
		})
	}()
	return m.waitBackup(f)
}

// waitBackup sorts out what was read since the last time.
func (m *Model) waitBackup(f *backupFeed) tea.Cmd {
	ctx, entries, catalogs := m.ctx, m.backupEntries(), m.backup.catalogs
	return func() tea.Msg {
		select {
		case <-f.wake:
		case <-ctx.Done():
			return nil
		}
		f.mu.Lock()
		out := msgBackup{feed: f, done: f.done, total: f.total, finished: f.finished, warning: f.warning, err: f.err, catalogs: catalogs}
		cs := f.cs
		f.mu.Unlock()
		if out.err == nil {
			out.inv = backup.Identify(ctx, cs, entries(), !out.finished)
		}
		return out
	}
}

func (m *Model) handleBackup(msg msgBackup) tea.Cmd {
	b := &m.backup
	if msg.feed == nil {
		if msg.asked {
			b.asking = false
		}
		switch {
		case msg.version != b.version && msg.asked: // what was read meanwhile hasn't these answers
			return m.cmdSortBackup(false)
		case msg.version != b.version, msg.inv == nil:
			return nil
		}
		b.inv = msg.inv
		m.refreshBackup()
		return nil
	}
	if msg.feed != b.feed {
		return nil
	}
	b.version++
	b.done, b.total = msg.done, msg.total
	if msg.inv != nil {
		b.inv = msg.inv
		m.refreshBackup()
	}
	if !msg.finished {
		return tea.Batch(m.waitBackup(msg.feed), m.askSeasons())
	}
	b.feed = nil
	b.warning = msg.warning
	if msg.err != nil {
		b.err = "Não deu para ler o backup: " + msg.err.Error()
	}
	if msg.catalogs != b.catalogs {
		return m.cmdSortBackup(false)
	}
	return nil
}

// askSeasons asks AniList about what is known of the backup, unless it was
// asked just now. One container may take many minutes to read, and nobody
// should wait for it to know which seasons are in the others.
func (m *Model) askSeasons() tea.Cmd {
	b := &m.backup
	if b.asking || time.Since(b.asked) < asksEvery {
		return nil
	}
	b.asking, b.asked = true, time.Now()
	return m.cmdSortBackup(true)
}

// refreshBackup compares what is there with the user's list again.
func (m *Model) refreshBackup() {
	b := &m.backup
	if b.inv == nil {
		return
	}
	list := m.backupMatched()
	b.marks = b.inv.Report(list, backupSeen)
	b.rep = b.inv.Report(list, backupStatuses[b.status].want)
	if !b.picked {
		b.section = b.first()
	}
	for s := range b.cur {
		b.cur[s] = max(0, min(b.cur[s], b.rows(backupSection(s))-1))
	}
}

// backupMatched is the user's list by Anitsu's folders, where an anime is one
// with all its seasons. The World Cloud has a folder for each, which counts
// only for what Anitsu doesn't have.
func (m *Model) backupMatched() []mal.MatchedAnime {
	b := &m.backup
	all := m.malMatched
	if len(all) == len(b.listOf) && (len(all) == 0 || &all[0] == &b.listOf[0]) {
		return b.list
	}
	b.listOf, b.list = all, all
	if len(m.catAll) == 0 || len(m.malRaw) != len(all) || !slices.ContainsFunc(all, func(k mal.MatchedAnime) bool { return paths.IsWorldsubTarget(k.AnitsuFolder()) }) {
		return b.list
	}
	b.list = slices.Clone(all)
	for i, k := range mal.MatchAgainstCatalogWithRelations(m.malRaw, catalog.MergeEntries(m.catAll, m.cloudFolders), m.malRelations) {
		if k.AnitsuEntry != nil {
			b.list[i] = k
		}
	}
	return b.list
}

// backupTick reads the backup again after something was sent to it, if the
// user has looked at it before.
func (m *Model) backupTick() tea.Cmd {
	if b := &m.backup; b.inv != nil && b.feed == nil && m.uploadsDone.Load() != b.uploads {
		return m.startBackupScan()
	}
	return nil
}

// --- The marks ---

// withMark puts how much of something is in the backup before what a list
// says of it.
func withMark(k backup.Mark, meta string) string {
	return strings.TrimSpace(k.String() + " " + meta)
}

func (m *Model) animeMark(folder string, malID int64, title string, year *int64) backup.Mark {
	r := m.backup.marks
	if r == nil {
		return backup.None
	}
	if k := r.Anime(folder, malID); k != backup.None {
		return k
	}
	y := 0
	if year != nil {
		y = int(*year)
	}
	return r.Titled(title, y)
}

// hitMark is animeMark for what a search found. Only what is in the catalog
// goes by its title too: a manga may have the same.
func (m *Model) hitMark(h catalog.UnifiedHit) backup.Mark {
	title := ""
	if h.Kind == "anime" {
		title = h.Name
	}
	return m.animeMark(h.Path, h.MALID, title, h.Year)
}

func (m *Model) malMark(id int64) backup.Mark {
	if m.backup.marks == nil {
		return backup.None
	}
	return m.backup.marks.Item(id)
}

// folderMark is the mark of a folder in the Acervo tab: an anime's, or a
// season's inside it.
func (m *Model) folderMark(name string) backup.Mark {
	b := &m.backup
	if b.marks == nil {
		return backup.None
	}
	if k := b.marks.Anime(paths.JoinRemote(m.curPath, name), 0); k != backup.None {
		return k
	}
	if f := &b.folder; f.path != m.curPath || f.files != len(m.allFiles) || f.of != b.marks {
		*f = backupFolder{path: m.curPath, files: len(m.allFiles), of: b.marks}
		var dirs []string
		for _, e := range m.allFiles {
			if e.IsDirectory {
				dirs = append(dirs, e.Name)
			}
		}
		if f.marks = b.marks.Seasons(m.curPath, dirs); paths.IsWorldsubTarget(m.curPath) {
			f.marks = make(map[string]backup.Mark)
			for _, d := range dirs {
				f.marks[d] = b.marks.Titled(seasons.Title(path.Base(d))) // at the top, "Show/Show 2nd Season"
			}
		}
	}
	return b.folder.marks[name]
}

func markText(k backup.Mark) string {
	switch k {
	case backup.Whole:
		return k.String() + " completo"
	case backup.Part:
		return k.String() + " em parte (D mostra o que falta)"
	}
	return ""
}

// --- The window ---

// first is the section to begin with: one that has something.
func (b *backupState) first() backupSection {
	for _, s := range []backupSection{backupMissing, backupPartial} {
		if b.rows(s) > 0 {
			return s
		}
	}
	return backupWhole
}

func (b *backupState) anime(s backupSection) []backup.Anime {
	if b.rep == nil {
		return nil
	}
	switch s {
	case backupMissing:
		return b.rep.Missing
	case backupPartial:
		return b.rep.Partial
	case backupWhole:
		return b.rep.Whole
	}
	return nil
}

// containers are the rows of a section that is about containers. Those that
// are copies of each other follow one another.
func (b *backupState) containers(s backupSection) (out []backup.Container) {
	switch {
	case b.rep == nil:
	case s == backupUnread:
		return b.rep.Unread
	case s == backupCopies:
		for _, c := range b.rep.Copies {
			out = append(out, c.Containers...)
		}
	}
	return out
}

func (b *backupState) rows(s backupSection) int { return len(b.anime(s)) + len(b.containers(s)) }

func (b *backupState) move(by int) {
	b.cur[b.section] = max(0, min(b.cur[b.section]+by, b.rows(b.section)-1))
}

func (b *backupState) focused() *backup.Anime {
	if as, i := b.anime(b.section), b.cur[b.section]; i < len(as) {
		return &as[i]
	}
	return nil
}

func backupKey(a backup.Anime) string { return a.Folder + "\x00" + a.Name }

// chosen are the anime marked in this section, or else the one in focus.
func (b *backupState) chosen() (out []backup.Anime) {
	for _, a := range b.anime(b.section) {
		if b.marked[backupKey(a)] {
			out = append(out, a)
		}
	}
	if a := b.focused(); len(out) == 0 && a != nil {
		out = append(out, *a)
	}
	return out
}

func (m *Model) openBackup() tea.Cmd {
	m.modal, m.modalScroll = ModalBackup, 0
	var cmds []tea.Cmd
	if !m.catLoaded && !m.catLoading && !m.isPublicOnlyMode() {
		m.catLoading = true
		cmds = append(cmds, m.cmdLoadCatalog(false))
	}
	if m.backup.inv == nil {
		cmds = append(cmds, m.cmdSortBackup(false))
	}
	return tea.Batch(append(cmds, m.askSeasons(), m.startBackupScan())...)
}

func (m *Model) handleBackupKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	b := &m.backup
	a := b.focused()
	switch key := msg.String(); key {
	case "esc", "q", "D":
		m.modal = ModalNone
	case "up", "k":
		b.move(-1)
	case "down", "j":
		b.move(1)
	case "pgup", "ctrl+b":
		b.move(-8)
	case "pgdown", "ctrl+f":
		b.move(8)
	case "home", "g":
		b.move(-b.rows(b.section))
	case "end", "G":
		b.move(b.rows(b.section))
	case "left", "h", "right", "l":
		step := backupSection(1)
		if key == "left" || key == "h" {
			step = backupSections - 1
		}
		b.section, b.picked = (b.section+step)%backupSections, true
		m.modalScroll = 0
	case "tab", "shift+tab":
		step := 1
		if key == "shift+tab" {
			step = len(backupStatuses) - 1
		}
		b.status = (b.status + step) % len(backupStatuses)
		clear(b.marked)
		m.modalScroll = 0
		m.refreshBackup()
	case "r":
		if b.feed != nil {
			m.setToast("O backup ainda está sendo lido", false)
			return m, nil
		}
		return m, m.startBackupScan()
	case " ", "space":
		if a != nil && b.section != backupWhole {
			if b.marked == nil {
				b.marked = make(map[string]bool)
			}
			if k := backupKey(*a); b.marked[k] {
				delete(b.marked, k)
			} else {
				b.marked[k] = true
			}
			b.move(1)
		}
	case "enter":
		cs := b.containers(b.section)
		switch {
		case a != nil && b.section == backupWhole:
			return m, m.openBackupContainer(a.Containers[0])
		case a != nil && a.Folder != "":
			return m, m.openPathInBrowser(a.Folder, false)
		case a != nil:
			return m, m.searchBackupTitle(*a)
		case b.cur[b.section] < len(cs):
			return m, m.openBackupContainer(cs[b.cur[b.section]])
		}
	case "c":
		if a != nil && len(a.Containers) > 0 {
			return m, m.openBackupContainer(a.Containers[0])
		}
	case "f":
		if a != nil {
			return m, m.searchBackupTitle(*a)
		}
	case "s", "d", "F":
		if a == nil || b.section == backupWhole {
			return m, nil
		}
		if b.finding {
			m.setToast("Ainda procurando as pastas", false)
			return m, nil
		}
		b.finding = true
		return m, m.cmdBackupFolders(key, b.chosen())
	}
	return m, nil
}

// openBackupContainer shows a container in the Remoto tab.
func (m *Model) openBackupContainer(c backup.Container) tea.Cmd {
	dir, name := archive.SplitRemoteParent(c.Target)
	m.modal = ModalNone
	m.tab = TabRemote
	m.remoteFilter = ""
	return m.loadRemoteDirFocus(dir, name)
}

// searchBackupTitle looks for what is missing of an anime on Nyaa.
func (m *Model) searchBackupTitle(a backup.Anime) tea.Cmd {
	title := a.Name
	if lacks := a.Lacks(); len(lacks) > 0 {
		title = lacks[0].Name()
	}
	m.modal = ModalNone
	m.openNyaaSearch()
	m.gSearchFocused = false
	m.gSearchInput.Blur()
	m.gSearchInput.SetValue(title)
	m.nyaaPage = 1
	return m.cmdNyaaSearch(title)
}

// cmdBackupFolders finds the folders on Anitsu of what the backup lacks: of
// an anime with a folder for each season, only those.
func (m *Model) cmdBackupFolders(key string, anime []backup.Anime) tea.Cmd {
	client, ctx, list := m.client, m.ctx, m.backupList
	if list == nil {
		list = func(ctx context.Context, folder string) (dirs []string, err error) {
			if client == nil {
				return nil, errors.New("não autenticado")
			}
			l, err := client.List(ctx, folder)
			if err != nil {
				return nil, err
			}
			for _, f := range l.Files {
				if f.IsDirectory {
					dirs = append(dirs, f.Name)
				}
			}
			return dirs, nil
		}
	}
	return func() tea.Msg {
		out := msgBackupFolders{key: key, anime: anime}
		for _, a := range anime {
			if a.Folder == "" {
				out.lost = append(out.lost, a.Name)
				continue
			}
			if paths.IsWorldsubTarget(a.Folder) {
				out.targets = append(out.targets, a.Folder)
				continue
			}
			dirs, err := list(ctx, a.Folder)
			if err != nil {
				out.err = err
				return out
			}
			targets, lost := a.Wanted(ctx, dirs)
			out.targets = append(out.targets, targets...)
			out.lost = append(out.lost, lost...)
		}
		return out
	}
}

func (m *Model) handleBackupFolders(msg msgBackupFolders) tea.Cmd {
	b := &m.backup
	b.finding = false
	if m.modal != ModalBackup { // the user went on to something else
		return nil
	}
	one := len(msg.anime) == 1
	switch {
	case msg.err != nil:
		m.setToast("Não deu para ver as pastas: "+msg.err.Error(), true)
		return nil
	case len(msg.targets) == 0 && one && msg.anime[0].Folder != "":
		cmd := m.openPathInBrowser(msg.anime[0].Folder, false)
		m.setToast("Não achei a pasta de "+msg.lost[0]+". Escolha aqui.", true)
		return cmd
	case len(msg.targets) == 0:
		m.setToast("Não está no Anitsu. f procura no Nyaa.", true)
		return nil
	}
	clear(b.marked)
	var cmd tea.Cmd
	if msg.key == "F" {
		cmd = m.openCompare(msg.targets)
	} else {
		cmd, _ = m.dispatchTargetAction(msg.key, msg.targets, false, false)
	}
	if c := b.rep.Home(msg.anime[0]); msg.key == "s" && one && c != nil {
		// Next to what there is of it, whatever the container is called.
		dir, name := archive.SplitRemoteParent(c.Target)
		m.streamContainerIn.SetValue(strings.TrimSuffix(name, ".tar.enc"))
		m.streamContainerIn.CursorEnd()
		m.streamRemoteIn.SetValue(dir)
		m.streamRemoteIn.CursorEnd()
	}
	if len(msg.lost) > 0 {
		m.setToast("Sem pasta no Anitsu, ficou de fora: "+strings.Join(msg.lost, ", "), true)
	}
	return cmd
}

// --- Drawing ---

func (m *Model) viewBackupModal(w, h, boxW, innerW int) string {
	b := &m.backup
	var lines []string
	add := func(l ...string) { lines = append(lines, l...) }

	if r := b.rep; r != nil {
		remotes := make([]string, 0, 2)
		for _, s := range m.settings.Remotes() {
			remotes = append(remotes, shortRemote(s, m.settings.Remotes()))
		}
		add(styleMuted.Render(fmt.Sprintf("%d animes no backup · %s · %s", len(b.marks.Partial)+len(b.marks.Whole), transfer.FormatBytes(r.Size), strings.Join(remotes, " + "))))
	}
	switch {
	case b.feed != nil && b.total > 0:
		add(styleCyan.Render(m.spin()) + styleMuted.Render(fmt.Sprintf(" Lendo os contêineres: %d de %d", b.done, b.total)))
		if b.inv != nil {
			if slow := backup.Slow(b.inv.Containers); slow != "" {
				add(styleMuted.Render(slow))
			}
		}
	case b.feed != nil:
		add(styleCyan.Render(m.spin()) + styleMuted.Render(" Vendo o que mudou no backup…"))
	case b.finding:
		add(styleCyan.Render(m.spin()) + styleMuted.Render(" Procurando as pastas…"))
	}
	if b.err != "" {
		add(styleRed.Render(glyphErr + " " + b.err))
	}
	if b.warning != "" {
		add(styleAmber.Render(b.warning))
	}
	if b.inv != nil && b.inv.Warning != "" && b.feed == nil {
		add(styleAmber.Render(b.inv.Warning))
	}
	focusLine := -1
	if b.rep != nil {
		add("", m.backupPills())
		add(m.backupTabs(innerW)...)
		if k := b.keys(); k != "" {
			add("", styleDim.Render(k))
		}
		add("")
		focusLine = m.backupRows(&lines, innerW)
	} else if b.feed == nil && b.err == "" {
		add(styleMuted.Render("Nenhum contêiner .tar.enc no backup ainda."))
	}
	return m.renderScrollableModal(w, h, boxW, backupTitle, lines, m.backupHint(), focusLine)
}

func (m *Model) backupPills() string {
	var out []string
	for i, s := range backupStatuses {
		if i == m.backup.status {
			out = append(out, styleTabActive.Render(s.label))
		} else {
			out = append(out, styleDim.Render(s.label))
		}
	}
	return strings.Join(out, " ")
}

// backupTabs names the sections, on as many lines as they take.
func (m *Model) backupTabs(innerW int) (lines []string) {
	b := &m.backup
	line, width := "", 0
	for s, label := range [backupSections]string{"Faltam", "Incompletos", "No backup", "Repetidos", "Não lidos"} {
		n := b.rows(backupSection(s))
		if s == int(backupCopies) {
			n = len(b.rep.Copies)
		}
		text, st := fmt.Sprintf("%s %d", label, n), styleDim
		if backupSection(s) == b.section {
			text, st = "› "+text, styleAccent
		}
		w := ansi.StringWidth(text)
		switch {
		case width == 0:
		case width+3+w > innerW:
			lines, line, width = append(lines, line), "", 0
		default:
			line, width = line+styleDim.Render(" · "), width+3
		}
		line, width = line+st.Render(text), width+w
	}
	return append(lines, line)
}

// backupRows draws the section on screen and returns the line in focus.
func (m *Model) backupRows(lines *[]string, innerW int) (focusLine int) {
	b := &m.backup
	focusLine = -1
	add := func(l ...string) { *lines = append(*lines, l...) }
	name := func(focused bool, text string) {
		if focused { // whole: nothing else shows it
			focusLine = len(*lines)
			add(styleAccent.Render("› " + text))
		} else {
			if b.section != backupCopies && b.section != backupUnread { // of a container the end tells
				text = truncW(text, innerW-2)
			}
			add(styleRowNormal.Render("  " + text))
		}
	}
	cur := b.cur[b.section]
	if c := b.rep.Caveat(); c != "" && b.section == backupMissing && b.rows(backupMissing) > 0 {
		add(styleAmber.Render(c), "")
	}
	for i, a := range b.anime(b.section) {
		text := a.Name
		if b.section != backupWhole {
			mark := glyphUnchecked
			if b.marked[backupKey(a)] {
				mark = glyphChecked
			}
			text = mark + " " + text
		}
		name(i == cur, text)
		if s := a.Summary(); s != "" {
			add(styleDim.Render("    " + s))
		}
		if b.section == backupPartial {
			for _, l := range a.Gaps() {
				st := styleAmber
				if strings.HasPrefix(l, "?") {
					st = styleMuted
				}
				add(st.Render("    " + l))
			}
		}
		if i == cur && b.section == backupMissing && len(a.Items) > 1 {
			for _, it := range a.Items {
				add(styleMuted.Render("    " + it.Name()))
			}
		}
		if i == cur && len(a.Containers) > 0 {
			for _, c := range a.Containers {
				add(styleMuted.Render("    " + glyphArchive + " " + c.Target))
			}
		}
	}
	switch b.section {
	case backupCopies:
		at := 0
		if n := b.rep.Spare(); n > 0 {
			add(styleMuted.Render(transfer.FormatBytes(n)+" ocupados à toa. Confira antes de apagar algum."), "")
		}
		for _, c := range b.rep.Copies {
			add(styleAmber.Render(c.Summary()))
			for _, k := range c.Containers {
				name(at == cur, k.Target)
				at++
			}
		}
	case backupUnread:
		for i, c := range b.rep.Unread {
			name(i == cur, c.Target)
			why := c.Err
			if why == "" {
				why = "ainda não lido"
			}
			add(styleRed.Render("    " + why))
		}
	}
	if b.rows(b.section) == 0 {
		add(styleMuted.Render(m.backupNothing()))
	}
	return focusLine
}

// backupNothing says why a section is empty.
func (m *Model) backupNothing() string {
	what := backupStatuses[m.backup.status].empty
	switch s := m.backup.section; {
	case (s == backupMissing || s == backupPartial) && m.malLoading:
		return "Carregando a sua lista do MyAnimeList…"
	case s == backupMissing && !m.malConnected:
		return "Conecte o MyAnimeList na aba " + tabNames[TabMAL] + " para ver o que falta no backup."
	case s == backupMissing:
		return "Tudo " + what + " está no backup."
	case s == backupPartial:
		return "Nenhum anime pela metade."
	case s == backupCopies:
		return "Nada guardado mais de uma vez."
	case s == backupUnread:
		return "Todos os contêineres foram lidos."
	}
	return "Nada no backup ainda."
}

// keys says what can be done with the row in focus, which the edge of the
// window has no room for on a phone.
func (b *backupState) keys() string {
	a := b.focused()
	out := []string{}
	switch {
	case a != nil && b.section != backupWhole && a.Folder != "":
		out = append(out, "s envia o que falta", "d baixa", "F compara", "f procura no Nyaa")
		if len(a.Containers) > 0 {
			out = append(out, "c abre o contêiner")
		}
	case a != nil && b.section != backupWhole:
		out = append(out, "Enter procura no Nyaa")
	case b.rows(b.section) > 0:
		out = append(out, "Enter abre o contêiner")
	}
	return strings.Join(append(out, "←→ muda a seção", "Tab o status do MAL", "r lê de novo"), " · ")
}

func (m *Model) backupHint() string {
	b := &m.backup
	switch a := b.focused(); {
	case b.rep == nil || b.rows(b.section) == 0:
		return "r Reler · Esc"
	case a == nil || b.section == backupWhole:
		return "↵ Abrir · Esc"
	}
	return "↵ Abrir · Espaço Marcar · Esc"
}
