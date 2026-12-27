package tui

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"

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
}

type lookingInside struct{ done, total atomic.Int32 }

type msgLookedInside struct {
	found *releases.Upgrades
	of    *backup.Report
	err   error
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
	if m.modal != ModalBackup || b.section != backupUpgrades || u.busy || b.marks == nil || b.marks == u.of || b.feed != nil && u.of != nil {
		return nil
	}
	of, anew, ctx := b.marks, u.anew, m.ctx
	u.busy, u.anew = true, false
	return func() tea.Msg {
		found, err := releases.FindUpgrades(ctx, of, anew)
		return msgUpgrades{found, of, anew, err}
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
	return tea.Batch(m.cmdUpgrades(), m.cmdLookInside())
}

// setUpgrades shows found, unless it is nil, with the same season in focus. Who
// is still at the top stays there.
func (b *backupState) setUpgrades(found *releases.Upgrades) {
	if found == nil {
		return
	}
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

// cmdLookInside reads the headers of the files whose names leave a verdict
// open, once for each reading of the backup.
func (m *Model) cmdLookInside() tea.Cmd {
	u := &m.backup.ups
	opts := releases.LookOptions{Password: m.effectiveRemotePassword(""), RcloneBin: m.settings.RcloneBin, RcloneFlags: m.settings.RcloneFlags, FFmpegBin: m.settings.FFmpegBin}
	if u.found == nil || u.found.Unsure() == 0 || u.look != nil || u.looked == u.of || opts.Password == "" {
		return nil
	}
	look, found, of, ctx := &lookingInside{}, u.found, u.of, m.ctx
	look.total.Store(int32(found.Unsure()))
	opts.On = func(done, total int) {
		look.done.Store(int32(done))
		look.total.Store(int32(total))
	}
	u.look, u.looked, u.lookErr = look, of, ""
	return func() tea.Msg {
		found, err := releases.LookInside(ctx, of, found, opts)
		return msgLookedInside{found, of, err}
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
		row(focused, up.Group.Name())
		add(styleAmber.Render("    " + up.Gain()))
		if focused {
			for _, r := range up.To {
				add(styleRowNormal.Render("    " + r.Label()))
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
