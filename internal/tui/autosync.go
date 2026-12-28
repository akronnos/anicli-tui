package tui

import (
	"context"
	"errors"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/appsync"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/watch"
)

// autoSync is what the TUI knows of the syncs that nobody asks for: as aniCLI
// opens, once something was changed, when someone is back after a while, and
// as it closes.
type autoSync struct {
	looks   appsync.Auto // of the one that is under way, while busy
	busy    bool
	next    time.Time // when to look again
	touched time.Time // the last key or tap
	back    bool      // that was after a while
	told    string    // the trouble that was shown last
	leaving bool      // aniCLI closes once the sync that is under way is done

	last   time.Time // when this device was synced last
	whyNot string    // why it isn't by itself; "" = it is
}

type msgAutoSynced struct {
	report *appsync.Report // nil: there was no reason to sync
	err    error
}

// touch notes that someone is there.
func (m *Model) touch(now time.Time) {
	a := &m.auto
	if !a.touched.IsZero() && now.Sub(a.touched) >= appsync.AWhile {
		a.back = true
	}
	a.touched = now
}

// autoSyncTick looks, about once a minute, whether there is something to sync.
func (m *Model) autoSyncTick(now time.Time) tea.Cmd {
	a := &m.auto
	if a.busy || a.leaving || m.syncLoading || now.Before(a.next) && !a.back {
		return nil
	}
	back := a.back
	a.busy, a.back, a.next = true, false, now.Add(time.Minute)
	ctx, store := m.syncCtx, m.watch
	return func() tea.Msg {
		_ = store.Flush() // what is playing goes too
		rep, err := a.looks.Look(ctx, back)
		return msgAutoSynced{report: rep, err: err}
	}
}

// leave closes aniCLI, once what was changed here is synced. Whoever doesn't
// want to wait for that may close it at once.
func (m *Model) leave() tea.Cmd {
	m.cancelAllJobs()
	_ = m.watch.Flush()
	a := &m.auto
	if !a.busy && (a.looks.Failing() || !appsync.Due(appsync.Never)) {
		return tea.Quit
	}
	if a.busy && !appsync.Sending() && !appsync.Due(appsync.Never) {
		return tea.Quit // it only looks what others changed
	}
	a.leaving = true
	m.modal, m.modalScroll = ModalLeaving, 0
	if a.busy {
		return nil // the last one, once this one is done
	}
	return m.lastSync()
}

func (m *Model) lastSync() tea.Cmd {
	ctx, store, playing := m.syncCtx, m.watch, &m.playWG
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		ended := make(chan struct{})
		go func() {
			playing.Wait() // the players note how far they got as they end
			close(ended)
		}()
		select {
		case <-ended:
		case <-time.After(2 * time.Second):
		}
		_ = store.Flush()
		_, _ = appsync.Automatic(ctx, appsync.Never) // else it is done next time
		return tea.QuitMsg{}
	}
}

func (m *Model) onAutoSynced(msg msgAutoSynced) tea.Cmd {
	a := &m.auto
	a.busy = false
	m.readSyncStatus()
	if a.leaving {
		return m.lastSync()
	}
	if msg.err != nil {
		text := msg.err.Error()
		if text != a.told && !queue.Retryable(msg.err) && !errors.Is(msg.err, context.Canceled) && m.statusMsg == "" {
			a.told = text
			m.setToast(i18n.F("Automatic sync: %s", text), true)
		}
		return nil
	}
	a.told = ""
	if msg.report == nil || !msg.report.Pulled {
		return nil
	}
	if what := msg.report.Brought(); what != "" && m.statusMsg == "" {
		m.setToast(i18n.F("Came from another device: %s", what), false)
	}
	return m.takeSynced()
}

// readSyncStatus reads again when this device was synced last.
func (m *Model) readSyncStatus() {
	m.auto.last, m.auto.whyNot = appsync.AutomaticStatus(m.settings)
}

// autoSyncLabel says how syncs by themselves are going.
func (m *Model) autoSyncLabel() string {
	switch a := &m.auto; {
	case !m.settings.AutoSync:
		return i18n.T("No")
	case a.whyNot != "":
		return i18n.F("Yes (%s)", a.whyNot)
	default:
		return i18n.F("Yes (last: %s)", watch.Ago(a.last, time.Now()))
	}
}

func (m *Model) toggleAutoSync() {
	m.settings.AutoSync = !m.settings.AutoSync
	msg := i18n.T("Syncs only when you ask, with Y")
	if m.settings.AutoSync {
		msg = i18n.T("Automatic sync is on")
	}
	m.saveSettings(msg)
}

func (m *Model) handleLeavingKey(key string) tea.Cmd {
	switch key {
	case "enter", " ", "esc", "q", "y", "Y", "s", "S":
		return tea.Quit
	}
	return nil
}

func (m *Model) viewLeavingModal(w, h, boxW, innerW int) string {
	body := []string{styleRowNormal.Render(i18n.T("What changed here (lists, settings, watched episodes) goes to your other devices. It takes a few seconds.")),
		"", styleMuted.Render(i18n.T("If you close now, it goes the next time you open aniCLI."))}
	end := buttonRow([]button{{i18n.T("Close now"), true, false, "enter"}}, innerW)
	return m.renderPinnedModal(w, h, min(boxW, 60), i18n.F("%s Syncing before it closes", m.spin()), body, end, "Enter")
}

// takeSynced has the TUI go by what a sync changed on this device.
func (m *Model) takeSynced() tea.Cmd {
	m.refreshWatch()
	m.refreshReleases()
	if s, err := config.Load(); err == nil {
		m.takeSettings(s)
	}
	return m.cmdLoadLists()
}
