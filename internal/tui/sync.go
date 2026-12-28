package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/appsync"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
)

type msgAppSyncDone struct {
	seq    int
	report *appsync.Report
	err    error
	dryRun bool
}

func newAppSyncInputs() (remoteIn, passIn textinput.Model) {
	remoteIn = textinput.New()
	remoteIn.CharLimit = 256

	passIn = textinput.New()
	passIn.EchoMode = textinput.EchoPassword
	passIn.EchoCharacter = '•'
	passIn.CharLimit = 256
	return remoteIn, passIn
}

func (m *Model) syncModeAt(idx int) appsync.Mode {
	switch idx {
	case 1:
		return appsync.ModePush
	case 2:
		return appsync.ModePull
	case 3:
		return appsync.ModeStatus
	default:
		return appsync.ModeMerge
	}
}

func syncModeLabel(idx int) string {
	switch idx {
	case 1:
		return i18n.T("Push ↑ (local -> cloud)")
	case 2:
		return i18n.T("Pull ↓ (cloud -> local)")
	case 3:
		return i18n.T("Status (read-only)")
	default:
		return i18n.T("3-way merge (recommended)")
	}
}

func (m *Model) syncConflictAt(idx int) appsync.ConflictPolicy {
	switch idx {
	case 1:
		return appsync.ConflictLocal
	case 2:
		return appsync.ConflictRemote
	case 3:
		return appsync.ConflictKeepBoth
	default:
		return appsync.ConflictMerge
	}
}

func syncConflictLabel(idx int) string {
	switch idx {
	case 1:
		return i18n.T("Local wins")
	case 2:
		return i18n.T("Remote wins")
	case 3:
		return i18n.T("Keep a copy (.conflict)")
	default:
		return i18n.T("Merge lists + fields")
	}
}

func (m *Model) openAppSyncModal(preferPull bool) {
	m.syncModeIdx = 0
	if preferPull {
		m.syncModeIdx = 2
	}
	m.syncConflictIdx = 0
	left := appsync.Left()
	m.syncLists = !slices.Contains(left, appsync.KindList)
	m.syncSettings = !slices.Contains(left, appsync.KindSettings)
	m.syncSessions = !slices.Contains(left, appsync.KindSession)
	m.syncWatched = !slices.Contains(left, appsync.KindWatched)
	m.syncReleases = !slices.Contains(left, appsync.KindReleases)
	m.syncStats = !slices.Contains(left, appsync.KindStats)
	m.readSyncStatus()
	m.syncForce = false
	m.syncLoading = false
	m.syncErr = ""
	m.syncReport = nil
	m.modalScroll = 0

	m.syncRemoteIn.SetValue(m.settings.SyncRemote)
	if m.settings.DefaultRemote != "" {
		m.syncRemoteIn.Placeholder = i18n.F("(empty = %s/.anicli)", m.settings.DefaultRemote)
	} else {
		m.syncRemoteIn.Placeholder = i18n.T("e.g. gdrive:AnitsuSync")
	}
	m.syncPassIn.SetValue("")

	m.syncFocus = 2
	if strings.TrimSpace(m.settings.SyncRemote) == "" && strings.TrimSpace(m.settings.DefaultRemote) == "" {
		m.syncFocus = 0
	} else if m.effectiveRemotePassword("") == "" {
		m.syncFocus = 1
	}
	m.syncAppSyncFocus()
	m.modal = ModalAppSync
}

// syncPlaces are what ←→ go through, in the field of the remote.
func (m *Model) syncPlaces() []string {
	return append([]string{""}, m.targets("sync_remote")...)
}

func (m *Model) syncAppSyncFocus() {
	m.syncRemoteIn.Blur()
	m.syncPassIn.Blur()
	switch m.syncFocus {
	case 0:
		m.syncRemoteIn.Focus()
	case 1:
		m.syncPassIn.Focus()
	}
}

func (m *Model) handleAppSyncModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	const maxFocus = 9

	switch key {
	case "tab", "down":
		m.syncFocus = (m.syncFocus + 1) % (maxFocus + 1)
		m.syncAppSyncFocus()
		return m, nil
	case "shift+tab", "up":
		m.syncFocus = (m.syncFocus + maxFocus) % (maxFocus + 1)
		m.syncAppSyncFocus()
		return m, nil
	case "pgup":
		m.modalScroll = max(0, m.modalScroll-4)
		return m, nil
	case "pgdown":
		m.modalScroll += 4
		return m, nil
	case "left":
		if m.syncFocus == 0 && cycleRemote(&m.syncRemoteIn, key, m.syncPlaces()) {
			return m, nil
		}
		if m.syncFocus == 2 {
			m.syncModeIdx = (m.syncModeIdx + 3) % 4
			return m, nil
		}
		if m.syncFocus == maxFocus && m.syncModeIdx == 0 {
			m.syncConflictIdx = (m.syncConflictIdx + 3) % 4
			return m, nil
		}
	case "right":
		if m.syncFocus == 0 && cycleRemote(&m.syncRemoteIn, key, m.syncPlaces()) {
			return m, nil
		}
		if m.syncFocus == 2 {
			m.syncModeIdx = (m.syncModeIdx + 1) % 4
			return m, nil
		}
		if m.syncFocus == maxFocus && m.syncModeIdx == 0 {
			m.syncConflictIdx = (m.syncConflictIdx + 1) % 4
			return m, nil
		}
	case " ":
		switch m.syncFocus {
		case 2:
			m.syncModeIdx = (m.syncModeIdx + 1) % 4
			return m, nil
		case 3:
			m.syncLists = !m.syncLists
			return m, nil
		case 4:
			m.syncSettings = !m.syncSettings
			return m, nil
		case 5:
			m.syncSessions = !m.syncSessions
			return m, nil
		case 6:
			m.syncWatched = !m.syncWatched
			return m, nil
		case 7:
			m.syncReleases = !m.syncReleases
			return m, nil
		case 8:
			m.syncStats = !m.syncStats
			return m, nil
		case maxFocus:
			if m.syncModeIdx == 0 {
				m.syncConflictIdx = (m.syncConflictIdx + 1) % 4
			} else if m.syncModeIdx == 1 || m.syncModeIdx == 2 {
				m.syncForce = !m.syncForce
			}
			return m, nil
		}
	case "enter":
		if m.syncLoading {
			return m, nil
		}
		remoteOverride := strings.TrimSpace(m.syncRemoteIn.Value())
		if _, _, err := appsync.ResolveSyncTarget(m.settings, remoteOverride); err != nil {
			m.syncErr = err.Error()
			m.syncFocus = 0
			m.syncAppSyncFocus()
			return m, nil
		}
		pass := m.effectiveRemotePassword(m.syncPassIn.Value())
		if pass == "" {
			m.syncErr = i18n.T("Give a password (or set ANICLI_PASSWORD / a default password)")
			m.syncFocus = 1
			m.syncAppSyncFocus()
			return m, nil
		}
		if !m.syncLists && !m.syncSettings && !m.syncSessions && !m.syncWatched && !m.syncReleases && !m.syncStats {
			m.syncErr = i18n.T("Mark at least one of the items")
			m.syncFocus = 3
			m.syncAppSyncFocus()
			return m, nil
		}
		return m, m.startAppSyncCmd(remoteOverride, pass)
	}

	var cmd tea.Cmd
	switch m.syncFocus {
	case 0:
		m.syncRemoteIn, cmd = m.syncRemoteIn.Update(msg)
	case 1:
		m.syncPassIn, cmd = m.syncPassIn.Update(msg)
	}
	return m, cmd
}

func (m *Model) startAppSyncCmd(remoteOverride, pass string) tea.Cmd {
	m.syncSeq++
	seq := m.syncSeq
	m.syncLoading = true
	m.syncErr = ""

	mode := m.syncModeAt(m.syncModeIdx)
	dryRun := mode == appsync.ModeStatus
	opts := appsync.Options{
		RemoteOverride:  remoteOverride,
		Password:        pass,
		Mode:            mode,
		Conflict:        m.syncConflictAt(m.syncConflictIdx),
		IncludeLists:    m.syncLists,
		IncludeSettings: m.syncSettings,
		IncludeSessions: m.syncSessions,
		IncludeWatched:  m.syncWatched,
		IncludeReleases: m.syncReleases,
		IncludeStats:    m.syncStats,
		Force:           m.syncForce && (mode == appsync.ModePush || mode == appsync.ModePull),
		DryRun:          dryRun,
	}
	ctx, store := m.syncCtx, m.watch
	return func() tea.Msg {
		_ = store.Flush() // what is playing goes too
		rep, err := appsync.Run(ctx, opts)
		return msgAppSyncDone{seq: seq, report: &rep, err: err, dryRun: dryRun}
	}
}

func (m *Model) handleAppSyncDone(msg msgAppSyncDone) tea.Cmd {
	if msg.seq != m.syncSeq {
		return nil
	}
	m.syncLoading = false
	was := m.auto.whyNot
	m.readSyncStatus()
	if msg.err != nil {
		m.syncErr = msg.err.Error()
		m.setToast(i18n.F("Sync failed: %s", msg.err), true)
		return nil
	}
	m.syncErr = ""
	m.syncReport = msg.report

	if msg.dryRun || msg.report == nil {
		return nil
	}
	m.remoteLists.forget() // the sync may have changed remote folders
	cmds := []tea.Cmd{m.takeSynced()}
	if msg.report.Pulled && m.syncSessions {
		cmds = append(cmds, m.cmdInitMAL())
		if !m.loggedIn {
			cmds = append(cmds, m.cmdInitAuth())
		}
	}

	push, pull, merge, delLoc, delRem, same := msg.report.SummaryCounts()
	done := fmt.Sprintf("Sync ok (↑%d ↓%d ⇄%d -%d =%d)", push, pull, merge, delLoc+delRem, same)
	if was != "" && m.auto.whyNot == "" {
		done += i18n.T(". From now on it happens by itself")
	}
	m.setToast(done, false)
	if !m.loggedIn && msg.report.Pulled {
		m.modal = ModalNone
	}
	return tea.Batch(cmds...)
}

// takeSettings goes by s, which is what the file has.
func (m *Model) takeSettings(s config.Settings) {
	before := m.settings.Remotes()
	m.settings, m.asSaved = s, s.Clone()
	spoke := i18n.Lang()
	if applySettings(s); i18n.Lang() != spoke {
		m.writeExamples()
	}
	m.readSyncStatus()
	if len(before) > 0 && !slices.Equal(before, s.Remotes()) {
		m.remotesChanged()
	}
	if strings.TrimSpace(m.remoteDir) == "" && strings.TrimSpace(s.DefaultRemote) != "" {
		m.remoteDir = strings.TrimSpace(s.DefaultRemote)
		m.remoteLoaded = false
	}
}

func (m *Model) viewAppSyncModal(w, h, boxW, innerW int) string {
	lbl := func(idx int, text string) string {
		row := tapRow(idx, syncKey(idx))
		if m.syncFocus == idx {
			return row + styleAccent.Render("› "+text)
		}
		return row + styleMuted.Render("  "+text)
	}
	chk := func(b bool) string {
		if b {
			return "[✓]"
		}
		return "[ ]"
	}

	m.syncRemoteIn.Width = max(14, innerW-3)
	m.syncPassIn.Width = max(14, innerW-3)

	lines := []string{
		lbl(0, i18n.T("Sync remote (empty = Remote/.anicli):")),
		inputView(m.syncRemoteIn),
	}
	if m.syncFocus == 0 && len(m.syncPlaces()) > 1 {
		lines = append(lines, styleDim.Render("  "+i18n.T("←→ chooses among rclone's remotes")))
	}
	lines = append(lines,
		lbl(1, i18n.T(".tar.enc password (empty = ENV/default):")),
		inputView(m.syncPassIn),
		lbl(2, i18n.F("Mode: %s", syncModeLabel(m.syncModeIdx))),
		lbl(3, i18n.F("%s Saved lists (Space)", chk(m.syncLists))),
		lbl(4, i18n.F("%s Portable settings (Space)", chk(m.syncSettings))),
		lbl(5, i18n.F("%s Anitsu & MAL sessions (Space)", chk(m.syncSessions))),
		lbl(6, i18n.F("%s What you watched (Space)", chk(m.syncWatched))),
		lbl(7, i18n.F("%s Awaited releases (Space)", chk(m.syncReleases))),
		lbl(8, i18n.F("%s Statistics (Space)", chk(m.syncStats))),
	)

	switch m.syncModeIdx {
	case 0:
		lines = append(lines, lbl(9, i18n.F("Conflicts: %s", syncConflictLabel(m.syncConflictIdx))))
	case 1, 2:
		lines = append(lines, lbl(9, i18n.F("%s Force overwriting (--force)", chk(m.syncForce))))
	default:
		lines = append(lines, lbl(9, i18n.T("Conflicts: only shown")))
	}

	focusLine := m.syncFocus + 2 // the first two have a line of their own to type in
	if m.syncFocus < 2 {
		focusLine = 1 + 2*m.syncFocus
	}

	lines = append(lines, rowsEnd+styleMuted.Render(i18n.F("  Automatic: %s", m.autoSyncLabel())))

	if m.syncLoading {
		lines = append(lines, "", styleCyan.Render(i18n.T("Syncing .tar.enc with rclone...")))
	} else if m.syncErr != "" {
		lines = append(append(lines, ""), wrapped(styleRed, i18n.F("Error: %s", m.syncErr), innerW, 0)...)
	} else if m.syncReport != nil {
		lines = append(lines, "")
		lines = append(lines, formatSyncReportLines(*m.syncReport, innerW)...)
	}

	footer := i18n.T("[Enter] Run · [Tab] Field · [Space] Change · [Esc]")
	return m.renderScrollableModal(w, h, boxW, i18n.T("Encrypted Sync (rclone)"), lines, footer, focusLine)
}

func formatSyncReportLines(rep appsync.Report, innerW int) []string {
	push, pull, merge, delLoc, delRem, same := rep.SummaryCounts()
	state := i18n.T("new on the remote")
	if rep.RemoteExists {
		state = i18n.T("remote ok")
		if !rep.RemoteUpdatedAt.IsZero() {
			state = rep.RemoteUpdatedAt.Local().Format(i18n.T("Jan 2 15:04"))
		}
	}
	head := fmt.Sprintf("%s · ↑%d ↓%d ⇄%d -%d =%d", state, push, pull, merge, delLoc+delRem, same)
	out := []string{
		styleCyan.Render(rep.RemoteTarget),
		styleGreen.Render(head),
	}
	for _, it := range rep.Items {
		tag := "[=]"
		st := styleMuted
		switch it.Action {
		case appsync.ActionPush:
			tag = "[↑]"
			st = styleCyan
		case appsync.ActionPull:
			tag = "[↓]"
			st = styleGreen
		case appsync.ActionMerge:
			tag = "[⇄]"
			st = styleAccent
		case appsync.ActionDeleteLocal, appsync.ActionDeleteRemote:
			tag = "[-]"
			st = styleAmber
		}
		txt := fmt.Sprintf("%s %s", tag, it.Key)
		if it.Detail != "" {
			txt += " · " + it.Detail
		}
		out = append(out, st.Render(txt))
	}
	return out
}
