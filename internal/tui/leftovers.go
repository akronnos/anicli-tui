package tui

import (
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mux"
)

// A merge that took the place of old episodes only changes the container that it
// goes to. When the backup was read again after it, its card says which others still
// have the old ones, and Enter opens the window that deletes them.

// noteReplaced keeps what the merge j took the place of. The runner calls it.
func (m *Model) noteReplaced(j *TransferJob, rs []mux.Replaced) {
	backup.NoteReplaced(rs)
	m.jobsMu.Lock()
	defer m.jobsMu.Unlock()
	j.replaced = rs
}

// seeLeftovers looks in the backup, as it was last read, for what is left of the old
// episodes of each merge.
func (m *Model) seeLeftovers() {
	m.jobsMu.Lock()
	defer m.jobsMu.Unlock()
	for _, j := range m.jobs {
		if len(j.replaced) == 0 {
			j.old = nil // run again, it may have found nothing to do
			continue
		}
		j.old = m.backup.inv.Leftovers(j.replaced)
		if len(j.old) > 0 && !j.oldTold {
			j.oldTold = true
			m.setToast(i18n.F("%s: the old version is still in another container", j.Label), false)
		}
	}
}

// seeksLeftovers reports whether a merge took the place of something.
func (m *Model) seeksLeftovers() bool {
	m.jobsMu.Lock()
	defer m.jobsMu.Unlock()
	return slices.ContainsFunc(m.jobs, func(j *TransferJob) bool { return len(j.replaced) > 0 })
}

// leftoversOf counts the containers with the old episodes of j: those that can go
// without losing anything, and the others.
func (m *Model) leftoversOf(j *TransferJob) (spare, others int) {
	if j == nil {
		return 0, 0
	}
	m.jobsMu.Lock()
	defer m.jobsMu.Unlock()
	if !j.Done {
		return 0, 0
	}
	targets, _ := backup.Spare(j.old)
	return len(targets), len(j.old) - len(targets)
}

// leftoverNote is what the card of a merge says of them.
func leftoverNote(old []backup.Leftover) string {
	spare, others := backup.LeftBehind(old)
	if spare != "" {
		return strings.TrimSpace(spare + " " + i18n.T("Enter deletes it, after asking.") + " " + others)
	}
	return others + " " + i18n.T("Enter goes there.")
}

// openLeftovers asks whether to delete those that can go. If there are only others,
// it goes to the first of them, whose old episodes can be deleted inside it.
func (m *Model) openLeftovers(j *TransferJob) tea.Cmd {
	spare, others := m.leftoversOf(j)
	if spare+others == 0 {
		return nil
	}
	m.jobsMu.Lock()
	targets, _ := backup.Spare(j.old)
	first := j.old[0].Container
	m.jobsMu.Unlock()
	if len(targets) > 0 {
		return m.deleteRemote(targets)
	}
	return m.openBackupContainer(first)
}
