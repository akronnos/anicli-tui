package tui

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/releases"
)

// upgradesState is the section of the backup's window with the seasons that
// have a clearly better release than the one there.
type upgradesState struct {
	found *releases.Upgrades // nil until it was looked for
	of    *backup.Report     // what it was looked for in
	err   string
	busy  bool
	anew  bool // SeaDex is asked again, however short ago it was

	look    *lookingInside // while files whose names don't tell are read
	looked  *backup.Report // what they were last read of
	lookErr string

	// What came out since the user last saw the section
	next  time.Time       // when to look whether something did
	news  int             // how many seasons have one that wasn't shown yet
	fresh map[string]bool // what is shown for the first time since the window was opened, by target
}

type lookingInside struct{ done, total atomic.Int32 }

type msgLookedInside struct {
	found *releases.Upgrades
	of    *backup.Report
	err   error
}

// msgBetter is msgUpgrades for a look that nobody asked for.
type msgBetter struct {
	msgUpgrades
	news []releases.Upgrade
}

type msgUpgrades struct {
	found *releases.Upgrades
	of    *backup.Report
	anew  bool
	err   error
}

// upgradesCompared is how many releases are compared with the user's own:
// a torrent has to find who has it before it tells anything.
const upgradesCompared = 3

// cmdUpgrades looks for better releases while that section is on screen, when
// the backup isn't the one that they were looked for in. The first time
// doesn't wait until the backup was read: what it was before is known.
func (m *Model) cmdUpgrades() tea.Cmd {
	b := &m.backup
	u := &b.ups
	if !m.upgradesShown() || u.busy {
		return nil
	}
	saw := m.sawUpgrades()
	if b.marks == nil || b.marks == u.of || b.feed != nil && u.of != nil {
		return tea.Batch(saw, m.cmdLookInside())
	}
	of, anew, ctx, store := b.marks, u.anew, m.ctx, m.releases.store
	u.busy, u.anew = true, false
	return tea.Batch(saw, func() tea.Msg {
		found, err := releases.FindUpgrades(ctx, of, anew)
		if found != nil && store != nil {
			_ = store.MarkNew(found) // without it, nothing is marked
		}
		return msgUpgrades{found, of, anew, err}
	})
}

// upgradesShown reports whether the section is on screen.
func (m *Model) upgradesShown() bool {
	return m.modal == ModalBackup && m.backup.section == backupUpgrades
}

// sawUpgrades records that what is new was shown, which it is.
func (m *Model) sawUpgrades() tea.Cmd {
	u, store := &m.backup.ups, m.releases.store
	if u.news == 0 {
		return nil
	}
	u.news = 0
	found := &releases.Upgrades{List: slices.Clone(u.found.List)}
	return func() tea.Msg {
		_ = store.SawBetter(found) // else they are new once more, the next time
		return nil
	}
}

// betterTick looks now and then whether SeaDex has something new for the
// backup, with the search for the releases that are waited for. It goes by
// the backup as it was read last, and waits for the user's list, which tells
// what was dropped.
func (m *Model) betterTick(now time.Time) tea.Cmd {
	b := &m.backup
	u, store := &b.ups, m.releases.store
	if store == nil || !m.settings.ReleaseChecks || m.closing.Load() || !m.malTried || m.malLoading || b.marks == nil || b.feed != nil || u.busy || u.look != nil || now.Before(u.next) {
		return nil
	}
	of, opts, ctx := b.marks, m.lookOptions(), m.ctx
	u.busy = true
	return func() tea.Msg {
		found, news, err := store.CheckBetter(ctx, of, opts)
		return msgBetter{msgUpgrades{found: found, of: of, err: err}, news}
	}
}

func (m *Model) handleBetter(msg msgBetter) tea.Cmd {
	u := &m.backup.ups
	u.busy, u.next = false, time.Now().Add(releases.BetterEvery)
	if msg.err != nil {
		u.next = time.Now().Add(releases.BetterAgain)
	}
	if msg.found == nil { // who opens the section is told why
		return m.cmdUpgrades()
	}
	if len(msg.news) > 0 && context.Cause(m.ctx) == nil {
		m.tellBetter(msg.news)
	}
	return m.handleUpgrades(msg.msgUpgrades)
}

// tellBetter says that there is something better than what is in the backup.
func (m *Model) tellBetter(news []releases.Upgrade) {
	title, text := i18n.F("Better release: %s", news[0].Group.Name()), news[0].To[0].Label()
	if len(news) > 1 {
		names := make([]string, len(news))
		for i, up := range news {
			names[i] = up.Group.Name()
		}
		title, text = i18n.F("%d seasons in the backup have a better release now", len(news)), strings.Join(names, ", ")
	}
	where := i18n.T(" · D shows it")
	if m.upgradesShown() {
		where = ""
	}
	m.setToast(title+where, false)
	if m.sound != nil && !m.closing.Load() {
		m.sound(title, text)
	}
}

func (m *Model) handleUpgrades(msg msgUpgrades) tea.Cmd {
	b := &m.backup
	u := &b.ups
	u.busy, u.of, u.err = false, msg.of, ""
	if msg.err != nil && context.Cause(m.ctx) == nil {
		u.err = i18n.F("Couldn't look for better releases: %s", strings.ReplaceAll(msg.err.Error(), "\n", " · "))
		u.anew = u.anew || msg.anew // that it is asked again is still to be done
	}
	b.setUpgrades(msg.found)
	return m.cmdUpgrades()
}

// setUpgrades shows found, unless it is nil, with the same season in focus. Who
// is still at the top stays there.
func (b *backupState) setUpgrades(found *releases.Upgrades) {
	if found == nil || found == b.ups.found {
		return
	}
	b.ups.news = 0
	for _, up := range found.List {
		for _, r := range up.To {
			if r.New {
				if b.ups.fresh == nil {
					b.ups.fresh = make(map[string]bool)
				}
				b.ups.fresh[r.Target] = true
			}
		}
		if up.New() {
			b.ups.news++
		}
	}
	found.PutFirst(func(r releases.Better) bool { return b.ups.fresh[r.Target] }) // also those that were shown just now
	cur := &b.cur[backupUpgrades]
	if u := b.ups.found; u != nil && *cur > 0 && *cur < len(u.List) {
		id := u.List[*cur].Group.MALID
		if i := slices.IndexFunc(found.List, func(o releases.Upgrade) bool { return o.Group.MALID == id }); i >= 0 {
			*cur = i
		}
	}
	b.ups.found = found
	*cur = max(0, min(*cur, len(found.List)-1))
}

func (m *Model) lookOptions() releases.LookOptions {
	return releases.LookOptions{Password: m.effectiveRemotePassword(""), RcloneBin: m.settings.RcloneBin, RcloneFlags: m.settings.RcloneFlags, FFmpegBin: m.settings.FFmpegBin}
}

// cmdLookInside reads the headers of the files whose names leave a verdict
// open, once for each reading of the backup.
func (m *Model) cmdLookInside() tea.Cmd {
	u := &m.backup.ups
	opts := m.lookOptions()
	if u.found == nil || u.found.Unsure() == 0 || u.look != nil || u.looked == u.of || opts.Password == "" {
		return nil
	}
	look, found, of, ctx, store := &lookingInside{}, u.found, u.of, m.ctx, m.releases.store
	look.total.Store(int32(found.Unsure()))
	opts.On = func(done, total int) {
		look.done.Store(int32(done))
		look.total.Store(int32(total))
	}
	u.look, u.looked, u.lookErr = look, of, ""
	return func() tea.Msg {
		now, err := releases.LookInside(ctx, of, found, opts)
		if now != found && store != nil {
			_ = store.MarkNew(now)
		}
		return msgLookedInside{now, of, err}
	}
}

func (m *Model) handleLookedInside(msg msgLookedInside) tea.Cmd {
	b := &m.backup
	u := &b.ups
	u.look = nil
	if msg.err != nil && context.Cause(m.ctx) == nil {
		u.lookErr = msg.err.Error()
	}
	if msg.of == u.of {
		b.setUpgrades(msg.found)
	} else { // the backup was read again meanwhile, and what was learned is about it too
		u.of = nil
	}
	return m.cmdUpgrades()
}

// upgrade is the one in focus, if that section is on screen.
func (b *backupState) upgrade() *releases.Upgrade {
	if b.section != backupUpgrades || b.ups.found == nil || b.cur[b.section] >= len(b.ups.found.List) {
		return nil
	}
	return &b.ups.found.List[b.cur[b.section]]
}

// handleUpgradeKey does what a key does with u, the row in focus.
func (m *Model) handleUpgradeKey(key string, u *releases.Upgrade) tea.Cmd {
	switch key {
	case "enter", "F":
		name := u.Group.Name()
		for _, r := range u.To { // until the torrent says what it is called
			if m.nyaaTitleCache[r.Target] == "" {
				m.cacheNyaaTitle(r.Target, "["+r.Group+"] "+name)
			}
		}
		return m.openCompare(u.Targets(upgradesCompared))
	case "c":
		dir, name := archive.SplitRemoteParent(u.Own.Container)
		m.modal, m.tab, m.remoteFilter = ModalNone, TabRemote, ""
		return m.loadRemoteDirFocus(dir, name)
	case "f":
		return m.searchNyaaFor(u.Group.Name())
	}
	return nil
}

// drawUpgrades draws the section: row begins one, and done ends it.
func (m *Model) drawUpgrades(add func(...string), row func(focused bool, text string), done func(focused bool)) {
	b := &m.backup
	u := &b.ups
	if u.err != "" {
		add(styleAmber.Render("! "+u.err), "")
	}
	switch {
	case u.busy && u.found == nil:
		add(styleCyan.Render(m.spin()) + styleMuted.Render(" "+i18n.T("Asking SeaDex for the best releases…")))
		return
	case u.found == nil && u.err == "":
		add(styleMuted.Render(i18n.T("Nothing in the backup yet.")))
		return
	case u.found == nil:
		return
	}
	add(styleMuted.Render(u.found.Summary()))
	switch {
	case u.look != nil:
		add(styleCyan.Render(m.spin()) + styleMuted.Render(" "+i18n.F("Reading the files whose names don't say how they were made: %d of %d", u.look.done.Load(), u.look.total.Load())))
	case u.lookErr != "":
		add(styleAmber.Render("! " + u.lookErr))
	}
	add("")
	for i, up := range u.found.List {
		focused := i == b.cur[backupUpgrades]
		isNew := func(r releases.Better) string {
			if u.fresh[r.Target] {
				return i18n.T(" · new")
			}
			return ""
		}
		row(focused, up.Group.Name()+isNew(up.To[0]))
		add(styleAmber.Render("    " + up.Gain()))
		if focused {
			for _, r := range up.To {
				add(styleRowNormal.Render("    "+r.Label()) + styleAmber.Render(isNew(r)))
				if why := r.Flaws(); len(why) > 0 {
					add(styleMuted.Render("      " + strings.Join(why, ", ")))
				}
			}
			if up.Score > 0 {
				add(styleMuted.Render(i18n.F("    Your score: %d", up.Score)))
			}
			add(styleMuted.Render("    " + glyphArchive + " " + up.Own.Container))
		}
		done(focused)
	}
}
