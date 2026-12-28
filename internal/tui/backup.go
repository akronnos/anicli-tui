package tui

import (
	"context"
	"fmt"
	"maps"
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
	"anicli-tui/internal/i18n"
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
	marked  map[string]bool // anime, by backupKey, and containers by their target
	finding bool            // folders are being looked for
	short   bool            // there is little room, as with a phone's keyboard on
	help    bool            // the keys are on screen, in place of the rows

	gone []string          // deleted since the reading going on began
	only map[string]string // what each container there twice has that would be lost, if the marked ones went too

	second    *backup.Second
	secondErr string    // why the second place couldn't be listed
	looked    string    // the second place that was listed last
	lookedAt  time.Time // when
	seen      int64     // m.secondsDone when second was worked out
	seenAt    time.Time // when

	folder backupFolder

	ups upgradesState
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
	backupUpgrades
	backupSecond
	backupUnread
	backupSections
)

var backupStatuses = []struct {
	label, empty i18n.Text
	want         func(status string) bool
}{
	{"Completed##many", "that you completed", func(s string) bool { return s == mal.StatusCompleted }},
	{"Watching##backup", "that you are watching", func(s string) bool { return s == mal.StatusWatching }},
	{"Planned", "that you plan to watch", func(s string) bool { return s == mal.StatusPlanToWatch }},
	{"All", "of your list", nil},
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
		b.err = i18n.F("No remote is set. Set the default destination in tab %s.", i18n.T(tabNames[TabSettings]))
		return nil
	case opts.Password == "":
		b.err = i18n.F("The containers' password is missing. Give it in tab %s, or save a default one in %s.", i18n.T(tabNames[TabRemote]), i18n.T(tabNames[TabSettings]))
		return nil
	}
	b.uploads = m.uploadsDone.Load()
	b.done, b.total, b.gone = 0, 0, nil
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
		if b.inv = msg.inv; len(b.gone) > 0 { // it was listed before
			b.inv = b.inv.Drop(b.gone)
		}
		m.refreshBackup()
	}
	if !msg.finished {
		return tea.Batch(m.waitBackup(msg.feed), m.askSeasons())
	}
	b.feed = nil
	b.warning = msg.warning
	if msg.err != nil {
		b.err = i18n.F("Couldn't read the backup: %s", msg.err)
	}
	var cmds []tea.Cmd
	if gone := b.gone; len(gone) > 0 { // meanwhile, and the reading kept them again
		b.gone = nil
		cmds = append(cmds, func() tea.Msg { backup.Forget(gone); return nil })
	}
	if msg.catalogs != b.catalogs {
		cmds = append(cmds, m.cmdSortBackup(false))
	}
	return tea.Batch(append(cmds, m.judgeTrash())...)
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
	m.stats.stale = true // they go by the same
	if b.inv == nil {
		return
	}
	list := m.backupMatched()
	b.marks = b.inv.Report(list, backupSeen)
	b.rep = b.inv.Report(list, backupStatuses[b.status].want)
	m.seeSecond()
	if !b.picked {
		b.section = b.first()
	}
	for s := range b.cur {
		b.cur[s] = max(0, min(b.cur[s], b.rows(backupSection(s))-1))
	}
	b.weigh()
}

// weigh works out what only one of the containers that are there twice has:
// if the marked ones go, the others have more that is nowhere else.
func (b *backupState) weigh() {
	b.only = make(map[string]string)
	if b.inv == nil {
		return
	}
	cs := b.containers(backupCopies)
	var marked []string
	for _, c := range cs {
		if b.marked[c.Target] && !slices.Contains(marked, c.Target) {
			marked = append(marked, c.Target)
		}
	}
	for _, c := range cs {
		if _, ok := b.only[c.Target]; !ok {
			others := slices.DeleteFunc(slices.Clone(marked), func(t string) bool { return t == c.Target })
			b.only[c.Target] = b.inv.After(append([]string{c.Target}, others...), nil)[0].Short()
		}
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
	return m.cmdUpgrades()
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

// folderMark is the mark of a folder in the Browse tab: an anime's, or a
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
		return i18n.F("%s complete", k.String())
	case backup.Part:
		return i18n.F("%s in part (D shows what is missing)", k.String())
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
// are copies of each other follow one another, and then those that have the
// same in different releases. One may be there more than once.
func (b *backupState) containers(s backupSection) (out []backup.Container) {
	switch {
	case b.rep == nil:
	case s == backupUnread:
		return b.rep.Unread
	case s == backupSecond:
		for _, r := range b.secondRows() {
			out = append(out, r.Container)
		}
	case s == backupCopies:
		for _, c := range b.rep.Copies {
			out = append(out, c.Containers...)
		}
		for _, v := range b.rep.Versions {
			for _, r := range v.Releases {
				out = append(out, r.Containers...)
			}
		}
	}
	return out
}

// versions are the releases that the row in focus is one of, if it is.
func (b *backupState) versions() *backup.Versions {
	if b.rep == nil || b.section != backupCopies {
		return nil
	}
	at := b.cur[backupCopies]
	for _, c := range b.rep.Copies {
		at -= len(c.Containers)
	}
	if at < 0 {
		return nil
	}
	for i, v := range b.rep.Versions {
		for _, r := range v.Releases {
			at -= len(r.Containers)
		}
		if at < 0 {
			return &b.rep.Versions[i]
		}
	}
	return nil
}

// chosenContainers are the ones marked in this section, or else the one in
// focus.
func (b *backupState) chosenContainers() (out []string) {
	cs := b.containers(b.section)
	for _, c := range cs {
		if b.marked[c.Target] && !slices.Contains(out, c.Target) {
			out = append(out, c.Target)
		}
	}
	if at := b.cur[b.section]; len(out) == 0 && at < len(cs) {
		out = append(out, cs[at].Target)
	}
	return out
}

func (b *backupState) rows(s backupSection) int {
	if s == backupUpgrades && b.ups.found != nil {
		return len(b.ups.found.List)
	}
	return len(b.anime(s)) + len(b.containers(s))
}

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

func (b *backupState) unmarkAnime() {
	maps.DeleteFunc(b.marked, func(k string, _ bool) bool { return strings.Contains(k, "\x00") })
}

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
	m.modal, m.modalScroll, m.backup.help = ModalBackup, 0, false
	if u := &m.backup.ups; u.news > 0 {
		m.backup.section, m.backup.picked, m.backup.cur[backupUpgrades] = backupUpgrades, true, 0
	} else {
		u.fresh = nil // they were shown
	}
	var cmds []tea.Cmd
	if !m.catLoaded && !m.catLoading && !m.isPublicOnlyMode() {
		m.catLoading = true
		cmds = append(cmds, m.cmdLoadCatalog(false))
	}
	if m.backup.inv == nil {
		cmds = append(cmds, m.cmdSortBackup(false))
	}
	return tea.Batch(append(cmds, m.askSeasons(), m.startBackupScan(), m.lookAtSecond(), m.cmdUpgrades())...)
}

func (m *Model) handleBackupKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	b := &m.backup
	a := b.focused()
	key := msg.String()
	switch help := b.help && b.short; {
	case key == "?" && b.short:
		b.help, m.modalScroll = !b.help, 0
		return m, nil
	case help && (key == "up" || key == "k"):
		m.modalScroll--
		return m, nil
	case help && (key == "down" || key == "j"):
		m.modalScroll++
		return m, nil
	case help:
		if b.help, m.modalScroll = false, 0; key == "esc" || key == "q" {
			return m, nil
		}
	}
	if up := b.upgrade(); up != nil {
		switch key {
		case "enter", "F", "c", "f":
			return m, m.handleUpgradeKey(key, up)
		}
	}
	switch key {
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
		return m, m.showBackupSection((b.section + step) % backupSections)
	case "tab", "shift+tab":
		step := 1
		if key == "shift+tab" {
			step = len(backupStatuses) - 1
		}
		m.showBackupStatus((b.status + step) % len(backupStatuses))
	case "r":
		if b.feed != nil {
			m.setToast(i18n.T("The backup is still being read"), false)
			return m, nil
		}
		b.looked = ""
		b.ups.of, b.ups.anew = nil, b.section == backupUpgrades
		return m, tea.Batch(m.startBackupScan(), m.lookAtSecond(), m.cmdUpgrades())
	case " ", "space":
		k := ""
		if cs := b.containers(b.section); a != nil && b.section != backupWhole {
			k = backupKey(*a)
		} else if at := b.cur[b.section]; at < len(cs) {
			k = cs[at].Target
		}
		if k == "" {
			return m, nil
		}
		if b.marked == nil {
			b.marked = make(map[string]bool)
		}
		if b.marked[k] {
			delete(b.marked, k)
		} else {
			b.marked[k] = true
		}
		b.move(1)
		b.weigh()
	case "x", "delete":
		if a == nil && b.section != backupSecond { // which is about what there is only once
			return m, m.deleteRemote(b.chosenContainers())
		}
	case "enter":
		cs := b.containers(b.section)
		switch {
		case b.section == backupSecond && m.settings.SecondCopy == "" && len(cs) == 0:
			return m, m.editSetting("second_copy")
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
		switch {
		case a != nil && len(a.Containers) > 0:
			return m, m.openBackupContainer(a.Containers[0])
		case b.section == backupSecond && b.rows(b.section) > 0:
			return m, m.openSecond(b.chosenContainers())
		}
	case "C":
		if b.second != nil && len(b.second.Lacks) > 0 {
			return m, m.openSecond(nil)
		}
	case "v":
		if b.section == backupSecond {
			m.checkSecond()
		}
	case "o":
		if b.section == backupSecond && m.settings.SecondCopy != "" {
			m.modal, m.tab, m.remoteFilter = ModalNone, TabRemote, ""
			return m, m.loadRemoteDir(m.settings.SecondCopy)
		}
	case "f":
		if a != nil {
			return m, m.searchBackupTitle(*a)
		}
	case "s", "d", "F":
		if v := b.versions(); v != nil && key == "F" {
			var targets []string
			for _, r := range v.Releases {
				targets = append(targets, r.Target())
			}
			return m, m.openCompare(targets)
		}
		if b.section == backupCopies && key == "F" && b.rows(b.section) > 0 {
			m.setToast(i18n.T("They are the same files: there is nothing to compare"), false)
		}
		if a == nil || b.section == backupWhole {
			return m, nil
		}
		if b.finding {
			m.setToast(i18n.T("Still looking for the folders"), false)
			return m, nil
		}
		b.finding = true
		return m, m.cmdBackupFolders(key, b.chosen())
	}
	return m, nil
}

func (m *Model) showBackupSection(s backupSection) tea.Cmd {
	m.backup.section, m.backup.picked = s, true
	m.modalScroll = 0
	return m.cmdUpgrades()
}

func (m *Model) showBackupStatus(i int) {
	m.backup.status = i
	m.backup.unmarkAnime()
	m.modalScroll = 0
	m.refreshBackup()
}

// openBackupContainer shows a container in the Remote tab.
func (m *Model) openBackupContainer(c backup.Container) tea.Cmd {
	dir, name := archive.SplitRemoteParent(c.Target)
	m.modal = ModalNone
	m.tab = TabRemote
	m.remoteFilter = ""
	return m.loadRemoteDirFocus(dir, name)
}

// searchBackupTitle looks for what is missing of an anime on Nyaa.
func (m *Model) searchBackupTitle(a backup.Anime) tea.Cmd {
	if lacks := a.Lacks(); len(lacks) > 0 {
		return m.searchNyaaFor(lacks[0].Name())
	}
	return m.searchNyaaFor(a.Name)
}

func (m *Model) searchNyaaFor(title string) tea.Cmd {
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
				return nil, i18n.Error("not signed in")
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
		m.setToast(i18n.F("Couldn't look at the folders: %s", msg.err), true)
		return nil
	case len(msg.targets) == 0 && one && msg.anime[0].Folder != "":
		cmd := m.openPathInBrowser(msg.anime[0].Folder, false)
		m.setToast(i18n.F("Couldn't find the folder of %s. Choose it here.", msg.lost[0]), true)
		return cmd
	case len(msg.targets) == 0:
		m.setToast(i18n.T("It isn't on Anitsu. f searches Nyaa."), true)
		return nil
	}
	b.unmarkAnime()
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
		m.setToast(i18n.F("Without a folder on Anitsu, left out: %s", strings.Join(msg.lost, ", ")), true)
	}
	return cmd
}

// --- Drawing ---

func (m *Model) viewBackupModal(w, h, boxW, innerW int) string {
	b := &m.backup
	b.short = h < 24
	b.help = b.help && b.short
	var lines []string
	add := func(l ...string) { lines = append(lines, l...) }

	var reading []string
	switch {
	case b.feed != nil && b.total > 0:
		reading = append(reading, i18n.F("Reading the containers: %d of %d", b.done, b.total))
		if b.inv != nil {
			if slow := backup.Slow(b.inv.Containers); slow != "" {
				add(styleMuted.Render(slow))
			}
		}
	case b.feed != nil:
		reading = append(reading, i18n.T("Looking at what changed in the backup…"))
	case b.finding:
		reading = append(reading, i18n.T("Looking for the folders…"))
	}
	for i, l := range reading {
		reading[i] = styleCyan.Render(m.spin()) + styleMuted.Render(" "+l)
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
	if b.rep == nil {
		if b.feed == nil && b.err == "" {
			add(styleMuted.Render(i18n.T("No .tar.enc container in the backup yet.")))
		}
		return m.renderListModal(w, h, boxW, backupTitle, append(reading, lines...), m.backupHint(boxW-6), inView{first: -1})
	}

	// Going from one section to another, the user has to see which one is on
	// screen: what tells it stays put, and so does the window.
	keep := inView{first: -1}
	var head []string
	switch {
	case b.short && b.help:
		head, lines = append(head, m.backupNow(innerW)), nil
		add(keyLines(b.keys(true))...)
	case b.short:
		head = append(append(head, m.backupNow(innerW)), reading...)
		keep = m.backupRows(&lines, innerW)
	default:
		remotes := make([]string, 0, 2)
		for _, s := range m.settings.Remotes() {
			remotes = append(remotes, shortRemote(s, m.settings.Remotes()))
		}
		sum := i18n.F("%d anime in the backup · %s · %s", len(b.marks.Partial)+len(b.marks.Whole), transfer.FormatBytes(b.rep.Size), strings.Join(remotes, " + "))
		head = slices.Concat([]string{styleMuted.Render(sum), "", m.backupPills()}, m.backupTabs(innerW), reading, []string{""})
		if len(lines) > 0 {
			add("")
		}
		add(keyLine(b.keys(false)), "")
		keep = m.backupRows(&lines, innerW)
	}
	keep.head, keep.fill = head, true
	return m.renderListModal(w, h, boxW, backupTitle, lines, m.backupHint(boxW-6), keep)
}

// backupNow is the section on screen, on a line, for when there isn't room
// for the names of all.
func (m *Model) backupNow(innerW int) string {
	b := &m.backup
	status := ""
	if b.section < backupCopies { // the others don't go by the user's list
		status = " " + tapKey("tab", styleDim.Render(i18n.T(backupStatuses[b.status].label)))
	}
	w := 0 // of the longest name
	for s := range backupSections {
		w = max(w, ansi.StringWidth(b.label(s))+4)
	}
	return tapSides(styleTabActive, "‹ "+b.label(b.section)+" ›", min(w, innerW-ansi.StringWidth(status))) + status
}

// label is the name of a section, with how much there is in it.
func (b *backupState) label(s backupSection) string {
	n := b.rows(s)
	switch {
	case s == backupCopies:
		n = len(b.rep.Copies) + len(b.rep.Versions)
	case s == backupSecond && n == 0 && b.second != nil && b.second.Have > 0:
		return i18n.F("2nd copy %s", glyphOK)
	case s == backupSecond && n == 0:
		return i18n.T("2nd copy –")
	case s == backupUpgrades && b.ups.found == nil:
		return i18n.T("Upgrades –")
	}
	return fmt.Sprintf("%s %d", [backupSections]string{i18n.T("Missing"), i18n.T("Incomplete"), i18n.T("In the backup"), i18n.T("Repeated"), i18n.T("Upgrades"), i18n.T("2nd copy"), i18n.T("Not read")}[s], n)
}

func (m *Model) backupPills() string {
	var out []string
	for i, s := range backupStatuses {
		st := styleDim
		if i == m.backup.status {
			st = styleTabActive
		}
		out = append(out, tapKey(fmt.Sprint("status ", i), st.Render(s.label.String())))
	}
	return strings.Join(out, " ")
}

func (m *Model) backupTabs(innerW int) []string {
	var names []string
	for s := range backupSections {
		names = append(names, m.backup.label(s))
	}
	return sectionNames(names, int(m.backup.section), innerW)
}

// backupRows draws the section on screen and returns the row in focus.
func (m *Model) backupRows(lines *[]string, innerW int) (keep inView) {
	b := &m.backup
	keep = inView{first: -1, top: b.cur[b.section] == 0}
	n, ended := 0, false // rows so far, and whether what comes is of none of them
	add := func(l ...string) {
		if ended {
			*lines, ended = append(*lines, rowsEnd+l[0]), false
			l = l[1:]
		}
		*lines = append(*lines, l...)
	}
	done := func(focused bool) { // with a row
		if ended = true; focused {
			keep.last = len(*lines) - 1
		}
	}
	name := func(focused bool, text string) {
		row := tapRow(n, "enter")
		n, ended = n+1, false
		if focused { // whole: nothing else shows it
			keep.first = len(*lines)
			add(row + styleAccent.Render("› "+text))
		} else {
			if b.section != backupCopies && b.section != backupUnread && b.section != backupUpgrades { // of a container, and of a season, the end tells
				text = truncW(text, innerW-2)
			}
			add(row + styleRowNormal.Render("  "+text))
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
		done(i == cur)
	}
	box := func(focused bool, c backup.Container) {
		mark := glyphUnchecked
		if b.marked[c.Target] {
			mark = glyphChecked
		}
		name(focused, mark+" "+c.Target)
	}
	switch b.section {
	case backupUpgrades:
		m.drawUpgrades(add, name, done)
		return keep
	case backupCopies:
		at := 0
		// What only it has is told of each; that it has nothing, where asked.
		only := func(focused bool, c backup.Container) {
			switch s := b.only[c.Target]; {
			case strings.HasPrefix(s, "✗"):
				add(styleRed.Render("    " + s))
			case s != "" && focused:
				add(styleGreen.Render("    " + s))
			}
		}
		if n := b.rep.Spare(); n > 0 {
			add(styleMuted.Render(i18n.F("Equal copies: %s for nothing", transfer.FormatBytes(n))), "")
		}
		for _, c := range b.rep.Copies {
			add(styleAmber.Render(c.Summary()))
			for _, k := range c.Containers {
				box(at == cur, k)
				only(at == cur, k)
				done(at == cur)
				at++
			}
		}
		if len(b.rep.Versions) > 0 {
			if at > 0 {
				add("")
			}
			add(styleMuted.Render(i18n.T("In different versions:")), "")
		}
		for _, v := range b.rep.Versions {
			add(styleAmber.Render(v.Group.Name()))
			for _, r := range v.Releases {
				for _, k := range r.Containers {
					box(at == cur, k)
					add(styleDim.Render("    " + r.Summary()))
					if at == cur && k.Size > r.Size+r.Size/10 {
						add(styleDim.Render(i18n.F("    The whole container has %s", transfer.FormatBytes(k.Size))))
					}
					only(at == cur, k)
					done(at == cur)
					at++
				}
			}
		}
	case backupSecond:
		m.drawSecond(add, func(focused bool, c backup.Container, text string) {
			mark := glyphUnchecked
			if b.marked[c.Target] {
				mark = glyphChecked
			}
			name(focused, mark+" "+text)
		}, done)
		return keep
	case backupUnread:
		for i, c := range b.rep.Unread {
			box(i == cur, c)
			why := c.Err
			if why == "" {
				why = i18n.T("not read yet")
			}
			add(styleRed.Render("    " + why))
			done(i == cur)
		}
	}
	if b.rows(b.section) == 0 {
		add(styleMuted.Render(m.backupNothing()))
	}
	return keep
}

// backupNothing says why a section is empty.
func (m *Model) backupNothing() string {
	what := i18n.T(backupStatuses[m.backup.status].empty)
	switch s := m.backup.section; {
	case (s == backupMissing || s == backupPartial) && m.malLoading:
		return i18n.T("Loading your MyAnimeList list…")
	case s == backupMissing && !m.malConnected:
		return i18n.F("Connect MyAnimeList in tab %s to see what the backup lacks.", i18n.T(tabNames[TabMAL]))
	case s == backupMissing:
		return i18n.F("Everything %s is in the backup.", what)
	case s == backupPartial:
		return i18n.T("No anime is there only in part.")
	case s == backupCopies:
		return i18n.T("Nothing is stored more than once.")
	case s == backupUnread:
		return i18n.T("All the containers were read.")
	}
	return i18n.T("Nothing in the backup yet.")
}

// keys says what can be done with the row in focus, which the edge of the
// window has no room for on a phone. With all, what is there is here too.
func (b *backupState) keys(all bool) (out [][2]string) {
	add := func(key, what string) { out = append(out, [2]string{key, what}) }
	switch a := b.focused(); {
	case a != nil && b.section != backupWhole:
		if a.Folder == "" {
			add("Enter", i18n.T("searches Nyaa"))
		} else {
			add("s", i18n.T("sends what is missing"))
			add("d", i18n.T("downloads"))
			add("F", i18n.T("compares"))
			add("f", i18n.T("searches Nyaa"))
			if len(a.Containers) > 0 {
				add("c", i18n.T("opens the container"))
			}
			if all {
				add("Enter", i18n.T("opens the folder"))
			}
		}
		if all {
			add(i18n.T("Space"), i18n.T("marks"))
		}
	case b.section == backupUpgrades:
		if b.rows(b.section) > 0 {
			add("Enter", i18n.T("compares yours with them"))
			add("c", i18n.T("opens the container"))
			add("f", i18n.T("searches Nyaa"))
		}
	case b.section == backupSecond:
		if b.rows(b.section) > 0 {
			add(i18n.T("Space"), i18n.T("marks"))
			add("c", i18n.T("copies"))
			add("C", i18n.T("copies them all"))
			add("Enter", i18n.T("opens the container"))
		}
		if b.second != nil && b.second.Have > 0 {
			add("v", i18n.T("checks those there"))
			add("o", i18n.T("opens the second copy"))
		}
	case b.rows(b.section) > 0:
		if a == nil {
			add(i18n.T("Space"), i18n.T("marks"))
			add("x", i18n.T("deletes (asks first)"))
		}
		if b.versions() != nil {
			add("F", i18n.T("compares the versions"))
		}
		add("Enter", i18n.T("opens the container"))
	}
	add("←→", i18n.T("changes the section"))
	if !all || b.section < backupCopies { // nothing to see in the others
		add("Tab", i18n.T("changes the MAL status"))
	}
	add("r", i18n.T("reads again"))
	return out
}

// backupHint is for the edge of the window, w wide.
func (m *Model) backupHint(w int) string {
	b := &m.backup
	acts := []string{i18n.T("↵ Open"), i18n.T("Space Mark")}
	switch a := b.focused(); {
	case b.short && b.help:
		return i18n.T("? Back to the list · Esc")
	case b.rep == nil || b.rows(b.section) == 0:
		acts = []string{i18n.T("r Read again")}
		if b.rep != nil && b.section == backupSecond && m.settings.SecondCopy == "" {
			acts = []string{i18n.T("↵ Choose")}
		}
	case b.section == backupUpgrades:
		acts = []string{i18n.T("↵ Compare")}
	case b.section == backupSecond:
		acts = []string{i18n.T("c Copy"), i18n.T("C All")}
	case a == nil:
		acts = []string{i18n.T("x Delete"), i18n.T("␣ Mark")}
	case b.section == backupWhole:
		acts = acts[:1]
	case b.short && a.Folder != "":
		acts = []string{i18n.T("s Send"), i18n.T("d Download")}
	}
	if b.short && b.rep != nil {
		more := i18n.T("? More")
		if ansi.StringWidth(strings.Join(append(slices.Clone(acts), more, "Esc"), " · ")) > w {
			acts = acts[:1]
		}
		acts = append(acts, more)
	}
	return strings.Join(append(acts, "Esc"), " · ")
}
