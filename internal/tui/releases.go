package tui

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/releases"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/watch"
)

// relView is what the window of the releases that are waited for shows.
type relView int

const (
	relList    relView = iota // what is waited for
	relOne                    // what came out of one of them
	relAdd                    // which anime to wait for
	relEdit                   // what will do, of one of them
	relSuggest                // what else to wait for
)

// releasesState is the window with the releases that the user waits for (L),
// and the search for them, which goes on without the window.
type releasesState struct {
	store *releases.Store
	view  relView
	back  relView         // where relEdit goes back to
	help  bool            // the keys take the place of the list, on short windows
	short bool            // there is no room for them otherwise
	waits []releases.Wait // as they were read last
	cur   int             // in waits
	err   string          // why they can't be read
	news  int             // how many of them have something that wasn't shown yet
	fresh map[string]bool // what is shown for the first time since the window was opened, by the releases' keys

	at     int             // in what came out of the one in focus
	marked map[string]bool // some of that, by target

	field int // in what will do
	words textinput.Model

	add     relAdding
	suggest relSuggesting

	// The search
	next   time.Time // when to look whether it is time for one
	busy   bool
	asked  bool                          // by the user
	step   atomic.Pointer[releases.Step] // how far it has come
	shown  int                           // how far it had, as the list was read
	queued []string                      // to search for after it
	pause  time.Duration                 // between requests; 0 is as long as it should be

	mu      sync.Mutex
	brought []string // the anime that transfers brought, for the screen to tell
}

// relAdding looks for an anime to wait for.
type relAdding struct {
	seq    int
	in     textinput.Model
	of     string // whose family is listed, when nothing was typed
	asked  string // what was searched for
	found  []seasons.Anime
	cur    int
	busy   bool // looking them up
	adding bool // the one in focus
	err    string
}

type msgReleases struct {
	news []releases.News
	err  error
}

type msgReleaseAnime struct {
	seq   int
	found []seasons.Anime
	at    int // in found, where the cursor goes
	err   error
}

type msgReleaseAdded struct {
	seq   int
	wait  releases.Wait
	added bool
	err   error
}

// --- The list ---

func (m *Model) openReleases() tea.Cmd {
	r := &m.releases
	r.view, r.help, r.cur, r.at = relList, false, 0, 0
	r.waits, r.marked, r.fresh = nil, nil, make(map[string]bool)
	m.modal, m.modalScroll = ModalReleases, 0
	m.refreshReleases()
	return m.cmdSuggest()
}

// readReleases reads the list again. The rows that are there stay in their
// place, so that none moves away from under the cursor.
func (m *Model) readReleases() {
	r := &m.releases
	list, err := r.store.List()
	if err != nil {
		r.err = err.Error()
		return
	}
	on := ""
	if w := r.focus(); w != nil {
		on = w.ID
	}
	place := make(map[string]int, len(r.waits))
	for i, w := range r.waits {
		place[w.ID] = i + 1
	}
	slices.SortStableFunc(list, func(a, b releases.Wait) int { return cmp.Compare(place[a.ID], place[b.ID]) }) // new ones on top
	r.waits, r.err, r.news = list, "", 0
	for _, w := range list {
		if len(w.New()) > 0 {
			r.news++
		}
	}
	if i := slices.IndexFunc(list, func(w releases.Wait) bool { return w.ID == on }); i >= 0 {
		r.cur = i
	} else {
		r.cur = max(0, min(r.cur, len(list)-1))
		if r.view == relOne || r.view == relEdit { // another device took it off
			r.view = relList
		}
	}
	if w := r.focus(); w != nil {
		r.at = max(0, min(r.at, len(relRows(*w))-1))
	}
}

// refreshReleases reads the list for who sees it: what is new in it counts as
// seen, and keeps its mark until the window is opened again.
func (m *Model) refreshReleases() {
	r := &m.releases
	m.readReleases()
	if m.modal != ModalReleases || r.news == 0 {
		return
	}
	for _, w := range r.waits {
		for _, rel := range w.New() {
			r.fresh[rel.Key] = true
		}
	}
	if r.store.Saw(r.waits) == nil {
		m.readReleases()
	}
}

func (r *releasesState) focus() *releases.Wait {
	if r.cur < len(r.waits) {
		return &r.waits[r.cur]
	}
	return nil
}

// relRow is something that came out, and why it isn't what the user waits
// for: "" when it is.
type relRow struct {
	releases.Release
	why string
}

// relRows are all that came out of w, what the user waits for first.
func relRows(w releases.Wait) []relRow {
	var out, rest []relRow
	for _, r := range w.Found {
		if why := w.Why(r); why != "" {
			rest = append(rest, relRow{r, why})
		} else {
			out = append(out, relRow{r, ""})
		}
	}
	return append(out, rest...)
}

func (r *releasesState) rows() []relRow {
	if w := r.focus(); w != nil {
		return relRows(*w)
	}
	return nil
}

func (r *releasesState) move(by int) {
	switch r.view {
	case relList:
		r.cur = max(0, min(r.cur+by, len(r.waits)-1))
	case relOne:
		r.at = max(0, min(r.at+by, len(r.rows())-1))
	case relAdd:
		r.add.cur = max(0, min(r.add.cur+by, len(r.add.found)-1))
	case relSuggest:
		r.suggest.cur = max(0, min(r.suggest.cur+by, len(r.suggest.found)-1))
	case relEdit:
		r.field = max(0, min(r.field+by, 2))
		if r.field == 2 {
			r.words.Focus()
		} else {
			r.words.Blur()
		}
	}
}

// --- Searching for what came out ---

// releasesTick looks about once a minute whether it is time to search for
// something. Other processes may have found or changed something, too.
func (m *Model) releasesTick(now time.Time) tea.Cmd {
	r := &m.releases
	if r.store == nil || m.closing.Load() {
		return nil
	}
	m.tellBrought()
	if r.busy {
		if s := r.step.Load(); s != nil && s.Done != r.shown {
			r.shown = s.Done
			m.refreshReleases()
		}
		return nil
	}
	if now.Before(r.next) {
		return nil
	}
	r.next = now.Add(time.Minute)
	m.refreshReleases()
	if !m.settings.ReleaseChecks {
		return nil
	}
	var due []string
	for _, w := range r.waits {
		if w.Due(now.UTC()) {
			due = append(due, w.ID)
		}
	}
	return m.searchReleases(due, false)
}

// searchReleases asks the sites about the waits with these IDs, once the
// search that is going on is done.
func (m *Model) searchReleases(ids []string, asked bool) tea.Cmd {
	r := &m.releases
	switch {
	case len(ids) == 0:
		return nil
	case r.busy:
		r.queued = append(r.queued, ids...)
		return nil
	}
	r.busy, r.asked, r.shown = true, asked, 0
	r.step.Store(nil)
	opts := releases.Options{
		NyaaURL: m.settings.NyaaBaseURL,
		Pause:   r.pause,
		Which:   func(w releases.Wait) bool { return slices.Contains(ids, w.ID) },
		OnStep:  func(s releases.Step) { r.step.Store(&s) },
	}
	store, ctx := r.store, m.ctx
	return func() tea.Msg {
		news, err := store.Check(ctx, opts)
		return msgReleases{news, err}
	}
}

func (m *Model) onReleases(msg msgReleases) tea.Cmd {
	r := &m.releases
	asked, queued := r.asked, r.queued
	r.busy, r.asked, r.queued = false, false, nil
	r.step.Store(nil)
	m.refreshReleases()
	switch {
	case m.ctx.Err() != nil:
		return nil
	case len(msg.news) > 0:
		m.tellReleases(msg.news)
	case !asked:
	case msg.err != nil:
		m.setToast(msg.err.Error(), !errors.Is(msg.err, releases.ErrChecking))
	case len(queued) == 0:
		m.setToast(i18n.T("Nothing new for now"), false)
	}
	return m.searchReleases(queued, true)
}

// tellReleases says what came out. There is no sound for what was out already
// when the user began to wait for it.
func (m *Model) tellReleases(news []releases.News) {
	title, text := i18n.F("Out: %s", news[0].Wait.Name()), news[0].Releases[0].About(time.Now())
	if len(news) > 1 {
		names := make([]string, len(news))
		for i, n := range news {
			names[i] = n.Wait.Name()
		}
		title, text = i18n.F("%d releases that you wait for are out", len(news)), strings.Join(names, ", ")
	}
	where := i18n.T(" · L shows them")
	if m.modal == ModalReleases {
		where = ""
	}
	m.setToast(title+where, false)
	if m.sound != nil && !m.closing.Load() && slices.ContainsFunc(news, func(n releases.News) bool { return !n.First }) {
		m.sound(title, text)
	}
}

// gotReleases marks as the user's what a transfer brought, when they waited
// for it. Run by the queue's runner, once j is done.
func (m *Model) gotReleases(j *TransferJob) {
	r := &m.releases
	if r.store == nil || j.outcome() != nil {
		return
	}
	targets := j.uses
	if j.saved != nil {
		if j.Kind != queue.Download && j.Kind != queue.Stream || j.saved.WhatFits { // some of it may be missing
			return
		}
		targets = j.saved.Targets
	} else if j.Kind != "mux" {
		return
	}
	got, _ := r.store.GotBy(targets)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, w := range got {
		r.brought = append(r.brought, w.Name())
	}
}

func (m *Model) tellBrought() {
	r := &m.releases
	r.mu.Lock()
	names := r.brought
	r.brought = nil
	r.mu.Unlock()
	if len(names) > 0 {
		m.refreshReleases()
		m.setToast(i18n.F("You have %s: not looked for any more (L)", strings.Join(names, ", ")), false)
	}
}

// releasesLabel is what the settings show about the searches.
func (m *Model) releasesLabel() string {
	if !m.settings.ReleaseChecks {
		return i18n.T("No")
	}
	var last time.Time
	for _, w := range m.releases.waits {
		if w.Checked.After(last) {
			last = w.Checked
		}
	}
	if last.IsZero() {
		return i18n.T("Yes")
	}
	return i18n.F("Yes (last time: %s)", watch.Ago(last, time.Now()))
}

// --- Keys ---

func (m *Model) handleReleasesKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	r, key := &m.releases, msg.String()
	switch r.view {
	case relAdd:
		return m, m.handleRelAddKey(msg)
	case relEdit:
		return m, m.handleRelEditKey(msg)
	}
	switch help := r.help && r.short; {
	case key == "?":
		r.help, m.modalScroll = r.short && !r.help, 0
		return m, nil
	case help && (key == "up" || key == "k"):
		m.modalScroll--
		return m, nil
	case help && (key == "down" || key == "j"):
		m.modalScroll++
		return m, nil
	case help:
		if r.help, m.modalScroll = false, 0; key == "esc" || key == "q" {
			return m, nil
		}
	}
	if r.view == relSuggest {
		if cmd, done := m.handleRelSuggestKey(key); done {
			return m, cmd
		}
	}
	switch key {
	case "q", "L":
		m.modal = ModalNone
		return m, nil
	case "up", "k":
		r.move(-1)
		return m, nil
	case "down", "j":
		r.move(1)
		return m, nil
	case "pgup", "ctrl+b":
		r.move(-8)
		return m, nil
	case "pgdown", "ctrl+f":
		r.move(8)
		return m, nil
	case "home", "g":
		r.move(-1 << 20)
		return m, nil
	case "end", "G":
		r.move(1 << 20)
		return m, nil
	case "a", "+":
		return m, m.openRelAdd()
	}
	switch {
	case r.view == relSuggest:
		return m, nil
	case r.view == relList && key == "s":
		return m, m.openSuggestions()
	}
	w := r.focus()
	if w == nil {
		if key == "esc" {
			m.modal = ModalNone
		} else if key == "enter" {
			return m, m.openRelAdd()
		}
		return m, nil
	}
	switch key {
	case "e":
		r.back, r.view, r.field, m.modalScroll = r.view, relEdit, 0, 0
		if r.words.Placeholder == "" {
			r.words = textinput.New()
			r.words.Prompt = ""
			r.words.CharLimit = 80
		}
		r.words.Placeholder = i18n.T("any##filter")
		r.words.SetValue(w.Words)
		r.words.CursorEnd()
		r.words.Blur()
		return m, nil
	case "t":
		m.toggleGot(*w)
		return m, nil
	case "x", "delete":
		if err := r.store.Change(w.ID, func(w *releases.Wait) { w.State = releases.Gone }); err != nil {
			m.setToast(err.Error(), true)
		} else {
			m.setToast(i18n.F("%s is off the list; a puts it back", w.Name()), false)
		}
		r.view, m.modalScroll = relList, 0
		m.refreshReleases()
		return m, nil
	}
	if r.view == relOne {
		return m, m.handleRelOneKey(key, *w)
	}
	switch key {
	case "esc":
		m.modal = ModalNone
	case "enter", "l", "right":
		r.view, r.at, r.marked, m.modalScroll = relOne, 0, nil, 0
	case "r":
		var ids []string
		for _, w := range r.waits {
			if w.State == releases.Waiting {
				ids = append(ids, w.ID)
			}
		}
		if len(ids) == 0 {
			m.setToast(i18n.T("You have everything on the list already"), false)
		}
		return m, m.searchReleases(ids, true)
	}
	return m, nil
}

// toggleGot marks w as something that the user has, or waits for it again.
func (m *Model) toggleGot(w releases.Wait) {
	r := &m.releases
	to, text := releases.Got, i18n.T(": you have it; not looked for any more")
	if w.State == releases.Got {
		to, text = releases.Waiting, i18n.T(" is waited for again")
	}
	if err := r.store.Change(w.ID, func(w *releases.Wait) { w.State = to }); err != nil {
		m.setToast(err.Error(), true)
		return
	}
	m.setToast(w.Name()+text, false)
	r.next = time.Time{} // it may be time to search for it
	m.refreshReleases()
}

// handleRelOneKey acts on what came out of w.
func (m *Model) handleRelOneKey(key string, w releases.Wait) tea.Cmd {
	r := &m.releases
	switch key {
	case "esc", "backspace", "left", "h":
		r.view, m.modalScroll = relList, 0
		return nil
	case "r":
		if w.State != releases.Waiting {
			m.setToast(i18n.T("You have it; t waits for it again"), false)
			return nil
		}
		return m.searchReleases([]string{w.ID}, true)
	}
	rows := r.rows()
	if r.at >= len(rows) {
		return nil
	}
	row := rows[r.at]
	if key == " " {
		if r.marked == nil {
			r.marked = make(map[string]bool)
		}
		r.marked[row.Target] = !r.marked[row.Target]
		r.move(1)
		return nil
	}
	var targets []string
	for _, row := range rows {
		m.cacheNyaaTitle(row.Target, row.Title)
		if r.marked[row.Target] {
			targets = append(targets, row.Target)
		}
	}
	if len(targets) == 0 {
		targets = []string{row.Target}
	}
	var cmd tea.Cmd
	switch key {
	case "enter", "l", "right":
		cmd = m.startNyaaPeek(row.Target, row.Title, row.Size)
	case "i":
		return m.openInspectModalFrom(ModalReleases, row.Target)
	case "P":
		return m.startPlay(playRequest{targets: targets, ret: ModalReleases})
	case "F":
		cmd = m.openCompare(targets)
	case "d", "s", "w":
		cmd, _ = m.dispatchTargetAction(key, targets, false, false)
	default:
		return nil
	}
	m.backTo = ModalReleases
	return cmd
}

// handleRelEditKey changes what will do for the wait in focus.
func (m *Model) handleRelEditKey(msg tea.KeyMsg) tea.Cmd {
	r, key := &m.releases, msg.String()
	w := r.focus()
	if w == nil {
		r.view = relList
		return nil
	}
	change := func(f func(w *releases.Wait)) {
		if err := r.store.Change(w.ID, f); err != nil {
			m.setToast(err.Error(), true)
		}
		m.refreshReleases()
	}
	switch {
	case key == "up", key == "shift+tab", key == "k" && r.field != 2:
		r.move(-1)
	case key == "down", key == "tab", key == "j" && r.field != 2:
		r.move(1)
	case key == "esc", r.field == 2 && key == "enter", r.field != 2 && key == "q":
		id, words := w.ID, strings.Join(strings.Fields(r.words.Value()), " ")
		r.words.Blur()
		r.view, m.modalScroll = r.back, 0
		if words != w.Words {
			change(func(w *releases.Wait) { w.Words = words })
		}
		if w := r.focus(); w != nil && w.ID == id && w.State == releases.Waiting && w.Checked.IsZero() {
			return m.searchReleases([]string{id}, true) // what is searched for changed
		}
	case r.field == 2:
		var cmd tea.Cmd
		r.words, cmd = r.words.Update(msg)
		return cmd
	case key == " " || key == "enter":
		field := r.field
		change(func(w *releases.Wait) {
			if field == 0 {
				w.Web = !w.Web
			} else {
				w.Every = !w.Every
			}
		})
	}
	return nil
}

// --- Adding ---

// openRelAdd asks which anime to wait for: one of the family of the anime in
// focus on the screen behind, or any by its name.
func (m *Model) openRelAdd() tea.Cmd {
	r := &m.releases
	a := &r.add
	if a.in.Placeholder == "" {
		a.in = textinput.New()
		a.in.Prompt = ""
		a.in.CharLimit = 120
	}
	a.in.Placeholder = i18n.T("Name of the anime or film")
	a.in.SetValue("")
	a.in.Focus()
	a.of, a.asked, a.found, a.cur, a.err, a.busy, a.adding = "", "", nil, 0, "", false, false
	a.seq++
	r.view, r.help, m.modalScroll = relAdd, false, 0
	malID, name := m.relFocus()
	switch {
	case malID != 0:
		a.of, a.busy = name, true
		seq, ctx, itself := a.seq, m.ctx, m.tab == TabMAL // the catalog has only the first season
		return func() tea.Msg {
			family, _, err := seasons.Family(ctx, malID)
			if len(family) > 0 {
				err = nil // as it was told before
			}
			family = relFamily(family)
			at := slices.IndexFunc(family, func(a seasons.Anime) bool {
				return itself && a.MALID == malID || !itself && a.Year != 0 && a.Status != "NOT_YET_RELEASED"
			})
			return msgReleaseAnime{seq, family, max(0, at), err}
		}
	case name != "":
		a.of = name
		return m.searchRelAnime(name)
	}
	return nil
}

// relFocus is the anime in focus on the tab behind the window.
func (m *Model) relFocus() (malID int64, name string) {
	if m.tab == TabMAL && m.malConnected && m.malCur < len(m.malVis) {
		n := m.malVis[m.malCur].Item.Node
		return n.ID, n.Title
	}
	if e, ok := m.focusedAnime(); ok {
		return e.MALID, cmp.Or(e.Title, e.Name)
	}
	return 0, ""
}

// relFamily puts the latest first, and before all else the seasons and films.
func relFamily(family []seasons.Anime) []seasons.Anime {
	out := slices.DeleteFunc(slices.Clone(family), func(a seasons.Anime) bool { return a.Format == "MUSIC" || a.Status == "CANCELLED" })
	side := func(a seasons.Anime) int {
		if a.Series() || a.Film() {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(out, func(a, b seasons.Anime) int {
		switch c := cmp.Compare(side(a), side(b)); {
		case c != 0:
			return c
		case b.Before(a):
			return -1
		case a.Before(b):
			return 1
		}
		return 0
	})
	return out
}

func (m *Model) searchRelAnime(name string) tea.Cmd {
	a := &m.releases.add
	a.seq++
	a.asked, a.busy, a.err, a.found, a.cur = name, true, "", nil, 0
	seq, ctx := a.seq, m.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		found, err := seasons.Search(ctx, name)
		return msgReleaseAnime{seq, slices.DeleteFunc(found, func(a seasons.Anime) bool { return a.Format == "MUSIC" }), 0, err}
	}
}

func (m *Model) onReleaseAnime(msg msgReleaseAnime) {
	a := &m.releases.add
	if msg.seq != a.seq {
		return
	}
	a.busy, a.found, a.cur = false, msg.found, msg.at
	if msg.err != nil {
		a.err = i18n.F("AniList didn't answer: %s", strings.TrimPrefix(msg.err.Error(), "AniList: "))
	}
}

func (m *Model) handleRelAddKey(msg tea.KeyMsg) tea.Cmd {
	r, key := &m.releases, msg.String()
	a := &r.add
	switch key {
	case "esc":
		a.seq++ // what is still being looked up isn't wanted any more
		a.in.Blur()
		r.view, m.modalScroll = relList, 0
		return nil
	case "up", "ctrl+k", "shift+tab":
		r.move(-1)
		return nil
	case "down", "ctrl+j", "tab":
		r.move(1)
		return nil
	case "pgup":
		r.move(-8)
		return nil
	case "pgdown":
		r.move(8)
		return nil
	case "enter":
		if typed := strings.TrimSpace(a.in.Value()); typed != "" && typed != a.asked {
			m.modalScroll = 0
			return m.searchRelAnime(typed)
		}
		if a.adding || a.cur >= len(a.found) {
			return nil
		}
		a.adding, a.err = true, ""
		return m.cmdAddRelease(a.found[a.cur])
	}
	var cmd tea.Cmd
	a.in, cmd = a.in.Update(msg)
	return cmd
}

// cmdAddRelease puts a on the list. Its relatives tell which releases aren't
// of it: without them, the first search asks again.
func (m *Model) cmdAddRelease(a seasons.Anime) tea.Cmd {
	seq, ctx, store := m.releases.add.seq, m.ctx, m.releases.store
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		family, at, _ := seasons.Family(ctx, a.MALID)
		if len(family) == 0 {
			family, at = []seasons.Anime{a}, time.Time{}
		}
		w, added, err := store.Add(releases.Wait{Anime: releases.Of(family[0], family), AnimeAt: at, Image: family[0].Image})
		return msgReleaseAdded{seq, w, added, err}
	}
}

func (m *Model) onReleaseAdded(msg msgReleaseAdded) tea.Cmd {
	r := &m.releases
	r.add.adding = false
	if msg.err != nil {
		r.add.err = msg.err.Error()
		return nil
	}
	if msg.seq == r.add.seq && r.view == relAdd {
		r.add.in.Blur()
		r.view, m.modalScroll = relList, 0
	}
	r.suggest.stale = true // it may have been among them
	m.refreshReleases()
	if i := slices.IndexFunc(r.waits, func(w releases.Wait) bool { return w.ID == msg.wait.ID }); i >= 0 && r.view == relList {
		r.cur = i
	}
	if !msg.added {
		m.setToast(i18n.F("%s is on the list already", msg.wait.Name()), false)
		return nil
	}
	m.setToast(i18n.F("Waiting for the BD of %s · e changes what will do", msg.wait.Name()), false)
	return m.searchReleases([]string{msg.wait.ID}, true)
}

// --- Drawing ---

const relTitle i18n.Text = "Awaited releases"

func (m *Model) viewReleasesModal(w, h, boxW, innerW int) string {
	r := &m.releases
	r.short = h < 24
	r.help = r.help && r.short
	switch r.view {
	case relAdd:
		return m.viewRelAdd(w, h, boxW, innerW)
	case relEdit:
		return m.viewRelEdit(w, h, boxW, innerW)
	case relSuggest:
		return m.viewRelSuggest(w, h, boxW)
	}
	title := i18n.T(relTitle)
	if r.busy {
		title = m.spin() + " " + title
	}
	if r.help {
		return m.renderListModal(w, h, boxW, title, keyLines(r.keys()), i18n.T("? Back to the list · Esc"), inView{first: -1})
	}
	if r.view == relOne && r.focus() != nil {
		return m.viewRelOne(w, h, boxW, innerW, title)
	}
	return m.viewRelList(w, h, boxW, title)
}

// keyLines lists keys and what they do, for windows that have no room to
// show both that and their list.
func keyLines(keys [][2]string) []string {
	var out []string
	for _, k := range keys {
		key := ""
		if in := keysIn(k[0]); in != nil {
			key = in[len(in)-1].key
		}
		out = append(out, tapKey(key, styleKey.Render(padRightW(k[0], 7))+styleMuted.Render(k[1])))
	}
	return out
}

// keyLine is keyLines on a line, which goes above the list.
func keyLine(keys [][2]string) string {
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = tapHint(k[0] + " " + k[1])
	}
	return styleDim.Render(strings.Join(out, " · "))
}

// keys says what can be done in the window.
func (r *releasesState) keys() [][2]string {
	if r.view == relOne {
		got := [2]string{"t", i18n.T("I have it")}
		if w := r.focus(); w != nil && w.State == releases.Got {
			got[1] = i18n.T("waits again")
		}
		if len(r.rows()) == 0 {
			return [][2]string{{"r", i18n.T("looks now")}, {"e", i18n.T("what will do")}, got, {"x", i18n.T("takes off the list")}}
		}
		return [][2]string{{"Enter", i18n.T("files")}, {"d", i18n.T("downloads")}, {"s", i18n.T("sends")}, {"P", i18n.T("watches")}, {"i", i18n.T("video")}, {"F", i18n.T("compares")}, {i18n.T("Space"), i18n.T("marks")},
			{"w", i18n.T("saves in a list")}, {"r", i18n.T("looks now")}, {"e", i18n.T("what will do")}, got}
	}
	if r.view == relSuggest {
		return [][2]string{{"Enter", i18n.T("waits")}, {i18n.T("Space"), i18n.T("marks")}, {"a", i18n.T("all##preset subtitles")}, {"x", i18n.T("doesn't suggest it any more")}, {"D", "backup"}}
	}
	if len(r.waits) == 0 {
		return [][2]string{{"a", i18n.T("waits for a release")}}
	}
	return [][2]string{{"a", i18n.T("adds")}, {"s", i18n.T("suggestions")}, {"Enter", i18n.T("what is out")}, {"e", i18n.T("what will do")}, {"t", i18n.T("I have it")}, {"x", i18n.T("takes off the list")}, {"r", i18n.T("looks now")}}
}

// hint is for the edge of the window: acts, and how to see the other keys
// when they aren't on the screen.
func (r *releasesState) hint(acts ...string) string {
	if r.short {
		acts = append(acts, i18n.T("? More"))
	}
	return strings.Join(append(acts, "Esc"), " · ")
}

func (m *Model) viewRelList(w, h, boxW int, title string) string {
	r := &m.releases
	now := time.Now()
	var lines []string
	if r.err != "" {
		lines = append(lines, styleRed.Render(glyphErr+" "+r.err), "")
	}
	if len(r.waits) == 0 {
		lines = append(lines,
			styleRowNormal.Render(i18n.T("The BD of a season or film may take months to come out. Put here what you are waiting for: aniCLI looks on Nyaa and AnimeTosho and tells you when it is out.")),
			"",
			styleMuted.Render(i18n.T("a shows the seasons and films of the anime in focus, and searches any other by name. s suggests, by what your backup lacks.")))
		return m.renderListModal(w, h, boxW, title, lines, i18n.T("a Add · Esc"), inView{first: -1, head: r.suggestLine()})
	}
	if !r.short {
		lines = append(lines, keyLine(r.keys()), "")
	}
	if !m.settings.ReleaseChecks {
		lines = append(lines, styleMuted.Render(i18n.T("aniCLI only looks with r: “Look for releases” is off in 9 Settings.")), "")
	}
	keep := inView{first: -1, top: r.cur == 0, head: r.suggestLine()}
	for i, wait := range r.waits {
		focused, row := i == r.cur, tapRow(i, "enter")
		if focused {
			keep.first = len(lines)
			lines = append(lines, row+styleAccent.Render("› "+wait.Name()))
		} else {
			st := styleRowNormal
			if wait.State == releases.Got {
				st = styleMuted
			}
			lines = append(lines, row+st.Render("  "+wait.Name()))
		}
		lines = append(lines, m.relStatus(wait, now)...)
		if focused {
			lines = append(lines, relDetails(wait, now)...)
			keep.last = len(lines) - 1
		}
		if !r.short && i+1 < len(r.waits) {
			lines = append(lines, "")
		}
	}
	return m.renderListModal(w, h, boxW, title, lines, r.hint(i18n.T("↵ See"), i18n.T("a Add")), keep)
}

// relStatus says how far w is, under its name.
func (m *Model) relStatus(w releases.Wait, now time.Time) []string {
	r := &m.releases
	line := func(st lipgloss.Style, text string) []string { return []string{st.Render("  " + text)} }
	if s := r.step.Load(); r.busy && s != nil && s.Wait.ID == w.ID {
		return line(styleCyan, i18n.T("Looking…"))
	}
	out := w.Out()
	fresh := 0
	for _, rel := range out {
		if r.fresh[rel.Key] {
			fresh++
		}
	}
	text := w.Status(now)
	switch {
	case w.State == releases.Got:
		return line(styleDim, glyphOK+" "+text)
	case len(out) > 0:
		status := styleGreen.Render("  " + text)
		if fresh > 0 {
			status += styleAmber.Render(i18n.T(" · new"))
		}
		return []string{status, styleMuted.Render("  " + out[0].About(now))}
	case len(w.Found) > 0:
		return line(styleCyan, text)
	}
	return line(styleMuted, text)
}

func relDetails(w releases.Wait, now time.Time) []string {
	out := []string{styleDim.Render(i18n.F("  Will do: %s", w.Wants()))}
	if w.State == releases.Got {
		return out
	}
	if !w.Checked.IsZero() {
		out = append(out, styleDim.Render(i18n.F("  Looked for %s", watch.Ago(w.Checked, now))))
	}
	if w.Trouble != "" {
		out = append(out, styleAmber.Render("  "+w.Trouble))
	}
	return out
}

func (m *Model) viewRelOne(w, h, boxW, innerW int, title string) string {
	r := &m.releases
	now := time.Now()
	wait := *r.focus()
	rows := r.rows()
	lines := []string{styleAccent.Render(wait.Name())}
	if len(rows) == 0 {
		lines = append(lines, m.relStatus(wait, now)...)
	}
	lines = append(append(lines, relDetails(wait, now)...), "")
	if !r.short {
		lines = append(lines, keyLine(r.keys()), "")
	}
	keep := inView{first: -1, top: r.at == 0}
	out := slices.IndexFunc(rows, func(row relRow) bool { return row.why != "" })
	if out < 0 {
		out = len(rows)
	}
	for i, row := range rows {
		switch {
		case i == 0 && out > 0:
			lines = append(lines, styleSection.Render(i18n.F("What will do (%d)", out)))
		case i == out:
			if i > 0 {
				lines = append(lines, rowsEnd)
			}
			lines = append(lines, styleSection.Render(i18n.F("Won't do (%d)", len(rows)-out)))
		}
		name := row.Title
		if r.marked[row.Target] {
			name = glyphChecked + " " + name
		}
		about := styleMuted.Render("    " + row.About(now))
		if row.why != "" {
			about = styleAmber.Render("    "+row.why) + styleMuted.Render(" · "+row.About(now))
		} else if r.fresh[row.Key] {
			about = styleAmber.Render(i18n.T("    new")) + styleMuted.Render(" · "+row.About(now))
		}
		if i == r.at { // whole: nothing else shows the title
			keep.first = len(lines)
			lines = append(lines, tapRow(i, "enter")+styleAccent.Render("› "+name), about)
			keep.last = len(lines) - 1
		} else {
			lines = append(lines, tapRow(i, "enter")+styleRowNormal.Render(truncW("  "+name, innerW)), about)
		}
	}
	acts := []string{i18n.T("d Download"), i18n.T("s Send")}
	if len(rows) == 0 {
		acts = []string{i18n.T("r Look")}
	}
	return m.renderListModal(w, h, boxW, title, lines, r.hint(acts...), keep)
}

func (m *Model) viewRelEdit(w, h, boxW, innerW int) string {
	r := &m.releases
	wait := r.focus()
	if wait == nil {
		return ""
	}
	box := func(on bool, text string) string {
		if on {
			return "[✓] " + text
		}
		return "[ ] " + text
	}
	fields := []string{box(wait.Web, i18n.T("A complete WEB version too")), box(wait.Every, i18n.T("Discs too (BDMV), without subtitles or with subtitles in another language"))}
	lines := []string{styleAccent.Render(wait.Name()), "", styleMuted.Render(i18n.T("A complete BD with English or Portuguese subtitles always will do. Will these do too?")), ""}
	keep := inView{first: -1, top: true}
	for i, f := range fields {
		if i == r.field {
			keep.first, keep.last = len(lines), len(lines)
			lines = append(lines, tapRow(i, " ")+styleAccent.Render("› "+f))
		} else {
			lines = append(lines, tapRow(i, " ")+styleRowNormal.Render("  "+f))
		}
	}
	r.words.Width = max(8, innerW-4)
	label := styleRowNormal.Render(i18n.T("  Only if it has:"))
	if r.field == 2 {
		label = styleAccent.Render(i18n.T("› Only if it has:"))
		keep.first, keep.last = len(lines)+1, len(lines)+3
	}
	lines = append(lines, rowsEnd, tapRow(2, "")+label, "  "+inputView(r.words),
		styleDim.Render(i18n.T("  E.g. dual 1080p -remux. The minus sign is for what it can't have. Any word of the title will do, and also hevc, 4k, pt-br, seadex.")))
	hint := i18n.T("␣ Change · ↑↓ · Esc Done")
	if r.field == 2 {
		hint = i18n.T("↵ Done · ↑↓ · Esc")
	}
	return m.renderListModal(w, h, boxW, i18n.T("What will do"), lines, hint, keep)
}

func (m *Model) viewRelAdd(w, h, boxW, innerW int) string {
	r := &m.releases
	a := &r.add
	a.in.Width = max(8, innerW-3)
	keep := inView{first: -1, head: []string{inputView(a.in), dividerLine(innerW)}, top: a.cur == 0, fill: true}
	var lines []string
	if a.asked == "" && a.of != "" {
		lines = append(lines, styleMuted.Render(i18n.F("Of the anime in focus, %s:", a.of)))
	}
	switch {
	case a.busy:
		lines = append(lines, styleCyan.Render(m.spin())+styleMuted.Render(i18n.T(" Asking AniList…")))
	case a.err != "":
		lines = append(lines, styleRed.Render(a.err))
	case len(a.found) == 0 && a.asked != "":
		lines = append(lines, styleMuted.Render(i18n.T("Nothing has that name on AniList.")))
	case len(a.found) == 0 && a.of == "":
		lines = append(lines, styleMuted.Render(i18n.T("Type the name and press Enter. That of the season helps: “classroom of the elite 4”.")))
	}
	waits := make(map[int64]bool)
	for _, w := range r.waits {
		if w.State == releases.Waiting {
			waits[w.Anime.AniList] = true
		}
	}
	for i, an := range a.found {
		about := an.About()
		if waits[an.AniList] {
			about = glyphOK + " " + i18n.F("on the list · %s", about)
		}
		mark, st := "  ", styleRowNormal
		if i == a.cur {
			keep.first, keep.last = len(lines), len(lines)+1
			mark, st = "› ", styleAccent
		}
		lines = append(lines, tapRow(i, "enter")+st.Render(mark+an.Title), styleMuted.Render("  "+about))
	}
	hint := i18n.T("↵ Wait · ↑↓ · Esc Back")
	switch typed := strings.TrimSpace(a.in.Value()); {
	case a.adding:
		hint = i18n.F("%s Adding… · Esc", m.spin())
	case typed != "" && typed != a.asked || len(a.found) == 0:
		hint = i18n.T("↵ Look up · Esc Back")
	}
	return m.renderListModal(w, h, boxW, i18n.T("Wait for the release of"), lines, hint, keep)
}
