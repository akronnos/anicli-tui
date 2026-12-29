package tui

import (
	"cmp"
	"context"
	"errors"
	"os"
	"slices"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/tally"
	"anicli-tui/internal/traffic"
	"anicli-tui/internal/transfer"
)

// Transfers are kept in the queue file while they are not done, so closing
// aniCLI does not lose them: the next one offers to resume them. Those that
// fail from the network or a remote are tried again by themselves.

func openQueue() *queue.Store {
	q, err := queue.Open()
	if err != nil {
		return nil // transfers still run; they just don't survive closing
	}
	return q
}

// idle reports whether j waits for its time or for someone to run it.
// Called with jobsMu held.
func (j *TransferJob) idle() bool {
	return !j.Running && !j.Done && (j.left || !j.retryAt.IsZero())
}

// typedPassword reports whether pass was typed for a transfer: not the one
// aniCLI would find by itself again.
func (m *Model) typedPassword(pass string) bool {
	return pass != "" && pass != os.Getenv(config.EnvPasswordVar) && pass != m.settings.DefaultPassword
}

func (m *Model) queueEnv(pass, srcPass string, indexed *archive.ArchiveIndex) queue.Env {
	idx := make(map[string]*archive.ArchiveIndex, len(m.peekCache))
	for k, v := range m.peekCache {
		idx[k] = v
	}
	return queue.Env{
		Client:         m.client,
		Settings:       m.settings,
		Catalog:        append([]catalog.Entry(nil), m.allCatalogEntries()...),
		Password:       pass,
		SourcePassword: srcPass,
		Index:          idx,
		Indexed:        indexed,
		Aside:          m.othersWait,
	}
}

// giveWay puts a long transfer that stopped to let others go first behind them.
func (m *Model) giveWay(q *queuedTransferJob) bool {
	if !errors.Is(q.job.err, archive.ErrAside) || q.ctx.Err() != nil {
		return false
	}
	m.jobsMu.Lock()
	q.job.Running, q.job.err = false, nil
	m.jobQueue = append(m.jobQueue, q)
	m.refreshQueueMessagesLocked()
	m.jobsMu.Unlock()
	m.secondsDone.Add(1)
	return true
}

// enqueueSaved queues j and keeps it in the queue file. pass is what the
// job's containers open with, srcPass what its sources' do.
func (m *Model) enqueueSaved(j queue.Job, pass, srcPass string, indexed *archive.ArchiveIndex) *TransferJob {
	if pass != "" {
		j.Password, j.Typed = true, m.typedPassword(pass)
	}
	return m.queueSaved(-1, m.keep(j), pass, srcPass, indexed)
}

// keep puts j in the queue file.
func (m *Model) keep(j queue.Job) queue.Job {
	if m.queue == nil {
		return j
	}
	added, err := m.queue.Add(j)
	if err != nil {
		m.setToast(i18n.F("Queue: couldn't keep %s for after closing: %s", j.Label, err), true)
		return j
	}
	return added
}

// shelve lists j, which waits for a password to be typed (openQueuePass).
func (m *Model) shelve(j queue.Job) *TransferJob {
	j.Password, j.Typed = true, true
	j = m.keep(j)
	tj, _ := m.addJobAt(-1, j.Kind, j.Label, &j, "", "")
	m.jobsMu.Lock()
	tj.left = true
	m.jobsMu.Unlock()
	tj.Tracker.SetStage(transfer.StageIdle, i18n.T("The password is missing"))
	return tj
}

// queueSaved queues a run of j, at position at of the list (-1: on top).
func (m *Model) queueSaved(at int, j queue.Job, pass, srcPass string, indexed *archive.ArchiveIndex) *TransferJob {
	env := m.queueEnv(pass, srcPass, indexed)
	run := m.runSaved
	if run == nil {
		run = queue.Run
	}
	saved := j
	return m.enqueueJobAt(at, j.Kind, j.Label, &saved, pass, srcPass, func(ctx context.Context, tj *TransferJob) {
		tj.err = run(ctx, j, env, tj.Tracker)
	})
}

// forget drops j from the queue file: it is done, or nobody wants it.
func (m *Model) forget(j *TransferJob) {
	if m.queue != nil && j.saved != nil && j.saved.ID != "" {
		_ = m.queue.Remove(j.saved.ID)
	}
}

// settleSaved keeps in the queue file how a run of j ended, and plans its
// next try. It reports whether j waits for one. Run by the queue's runner.
func (m *Model) settleSaved(j *TransferJob) (waits bool) {
	if j.saved == nil || m.closing.Load() || m.ctx.Err() != nil {
		return false // closing: it is left for the next aniCLI
	}
	err := j.outcome()
	if err == nil || errors.Is(err, context.Canceled) { // cancelled by hand
		m.forget(j)
		return false
	}
	m.jobsMu.Lock()
	queue.Failure(j.saved, err)
	s := *j.saved
	d, again := queue.RetryIn(s)
	if again {
		j.retryAt = time.Now().Add(d)
	}
	m.jobsMu.Unlock()
	if m.queue != nil && s.ID != "" {
		_ = m.queue.Update(s.ID, func(q *queue.Job) {
			q.Attempts, q.Error, q.Retry, q.NoRoom, q.Gone = s.Attempts, s.Error, s.Retry, s.NoRoom, s.Gone
		})
	}
	return again
}

// outcome tells how j's last run ended: context.Canceled if it was cancelled.
func (j *TransferJob) outcome() error {
	snap := j.Tracker.Snapshot()
	switch {
	case snap.Stage == transfer.StageCancelled:
		return context.Canceled
	case j.err != nil || snap.Stage != transfer.StageError:
		return j.err
	}
	return cmp.Or(snap.Err, errors.New(snap.Message))
}

// ring makes a sound, as j ended: well, or for good.
func (m *Model) ring(j *TransferJob) {
	err := j.outcome()
	if m.sound != nil && !m.closing.Load() && !errors.Is(err, context.Canceled) {
		m.sound(j.Tracker.Snapshot().Ended(err))
	}
}

// noteWork counts for the statistics what j did since the last time. ended
// says that this run of it is over.
func (m *Model) noteWork(j *TransferJob, ended bool) {
	_ = j.meter.Note(m.tally, j.Tracker.Snapshot().Work, ended) // else next time
}

// noteEnd counts j, which ended: well, or for good.
func (m *Model) noteEnd(j *TransferJob) {
	switch err := j.outcome(); {
	case err == nil:
		_ = m.tally.Add(tally.Day{Done: 1})
	case !m.closing.Load() && !errors.Is(err, context.Canceled):
		_ = m.tally.Add(tally.Day{Failed: 1})
	}
}

// noteEvery is how often what goes on is counted, so that a transfer of days
// has each day's share, and little is missing if aniCLI is killed.
const noteEvery = 5 * time.Minute

func (m *Model) tallyTick(now time.Time) {
	if now.Sub(m.tallied) < noteEvery {
		return
	}
	m.tallied = now
	for _, j := range m.going() {
		go m.noteWork(j, false)
	}
}

// going are the transfers that go on. What is played isn't one.
func (m *Model) going() (out []*TransferJob) {
	m.jobsMu.Lock()
	defer m.jobsMu.Unlock()
	for _, j := range m.jobs {
		if j.Running && j.Kind != jobKindPlay {
			out = append(out, j)
		}
	}
	return out
}

// queueTick offers what was left unfinished, once the main screen shows,
// and tries again what failed once its time comes.
func (m *Model) queueTick(now time.Time) {
	if m.queue != nil && !m.leftOffered && m.loggedIn && !m.authLoading && m.modal == ModalNone {
		m.offerLeft()
	}
	m.jobsMu.Lock()
	var due []*TransferJob
	for _, j := range m.jobs {
		if !j.Done && !j.Running && !j.retryAt.IsZero() && !now.Before(j.retryAt) {
			due = append(due, j)
		}
	}
	m.jobsMu.Unlock()
	for _, j := range due {
		m.retryJob(j, false)
	}
}

// offerLeft lists the transfers no running aniCLI has, and asks whether to
// resume them.
func (m *Model) offerLeft() {
	m.leftOffered = true
	left, err := m.queue.Left()
	if err != nil {
		m.setToast(err.Error(), true)
	}
	if len(left) == 0 {
		return
	}
	jobs := make([]*TransferJob, len(left))
	for i := len(left) - 1; i >= 0; i-- { // the first queued on top
		j := left[i]
		tj, _ := m.addJobAt(-1, j.Kind, j.Label, &j, "", "")
		m.jobsMu.Lock()
		tj.left = true
		m.jobsMu.Unlock()
		msg := i18n.T("Left from last time")
		if j.Failed() {
			msg += i18n.F(" · failed: %s", j.Error)
		}
		tj.Tracker.SetStage(transfer.StageIdle, msg)
		jobs[i] = tj
	}
	lines := []string{i18n.F("%d transfer(s) were left unfinished last time:", len(left))}
	for i, j := range left {
		if i == 4 && len(left) > 5 {
			lines = append(lines, i18n.F("… and %d more", len(left)-4))
			break
		}
		lines = append(lines, "• "+j.Label)
	}
	lines = append(lines, "", i18n.T("They go on from where they stopped: what was done is skipped."),
		i18n.T("Later: they stay in tab 8, where r resumes and x discards."))
	m.openConfirm(confirmState{
		title:    i18n.T("Resume transfers?"),
		lines:    lines,
		yesLabel: i18n.T("Resume"),
		noLabel:  i18n.T("Later"),
		focusYes: true,
		onYes: func() tea.Cmd {
			m.retry(jobs)
			return nil
		},
	})
}

// retry runs jobs again, asking first for the password of those that were
// sent with one typed for them.
func (m *Model) retry(jobs []*TransferJob) {
	var ask []*TransferJob
	for _, j := range jobs {
		m.jobsMu.Lock()
		need := j.saved != nil && j.saved.Password && j.password == "" &&
			(j.saved.Typed || m.effectiveRemotePassword("") == "")
		m.jobsMu.Unlock()
		if need {
			ask = append(ask, j)
		} else {
			m.retryJob(j, true)
		}
	}
	if len(ask) > 0 {
		m.openQueuePass(ask)
	}
}

// retryJob runs old again, in its place in the list. By hand, it gets its
// tries by itself back.
func (m *Model) retryJob(old *TransferJob, manual bool) {
	m.jobsMu.Lock()
	if old.Running || old.saved == nil || slices.ContainsFunc(m.jobQueue, func(q *queuedTransferJob) bool { return q.job == old }) {
		m.jobsMu.Unlock()
		return
	}
	spec := *old.saved
	pass, src := old.password, old.srcPass
	old.retryAt = time.Time{}
	m.jobsMu.Unlock()
	if spec.Password && pass == "" {
		pass = m.effectiveRemotePassword("")
	}
	if src == "" {
		src = m.effectiveRemotePassword("")
	}
	if m.queue != nil && spec.ID != "" {
		got, err := m.queue.Claim(spec.ID)
		switch {
		case err != nil:
			m.setToast(i18n.F("Queue: %s", err), true)
		case len(got) == 1:
			spec.Owner = got[0].Owner
		default: // another aniCLI has it, or it was dropped
			if jobs, _ := m.queue.Jobs(); slices.ContainsFunc(jobs, func(j queue.Job) bool { return j.ID == spec.ID }) {
				m.jobsMu.Lock()
				old.Done, old.left = true, false
				m.jobsMu.Unlock()
				old.Tracker.SetStage(transfer.StageCancelled, i18n.T("Another aniCLI already has this transfer"))
				return
			}
			spec.ID = ""
			if added, err := m.queue.Add(spec); err == nil {
				spec = added
			}
		}
	}
	if manual {
		spec.ByHand()
		if m.queue != nil && spec.ID != "" {
			_ = m.queue.Update(spec.ID, func(q *queue.Job) { q.Attempts, q.WhatFits, q.Tried = 0, spec.WhatFits, spec.Tried })
		}
	}
	m.jobsMu.Lock()
	at := slices.Index(m.jobs, old)
	if at >= 0 {
		m.jobs = slices.Delete(m.jobs, at, at+1)
	}
	old.Done, old.left = true, false
	m.jobsMu.Unlock()
	if old.Cancel != nil {
		old.Cancel()
	}
	nj := m.queueSaved(at, spec, pass, src, nil)
	if !manual {
		nj.Tracker.Warn(i18n.F("Try %d of %d: the last one failed (%s)", spec.Attempts+1, len(queue.Delays)+1, spec.Error))
	}
}

// jobNote says what an idle or failed kept job waits for, and why one that runs
// is slow. Called with jobsMu held.
func (m *Model) jobNote(j *TransferJob, now time.Time) string {
	switch {
	case j.Done && len(j.old) > 0:
		return leftoverNote(j.old)
	case j.Running && !j.Done && !j.Tracker.IsPaused() && traffic.StandingBack():
		return i18n.T("Slowly: the player waits for data")
	case j.saved == nil || j.Running:
		return ""
	case j.saved.NoRoom && (j.left || j.Done && j.Tracker.Snapshot().Stage == transfer.StageError):
		return i18n.T("It is kept: r brings what fits · x discards")
	case j.saved.Gone && j.Done && j.Tracker.Snapshot().Stage == transfer.StageError:
		return i18n.T("It is kept: with the disk connected, r tries again · x discards")
	case j.left:
		return i18n.T("It doesn't start by itself: r resumes · x discards")
	case !j.Done && !j.retryAt.IsZero():
		return i18n.F("↻ Next try %s (%d of %d) · r tries now", soon(j.retryAt.Sub(now)), j.saved.Attempts, len(queue.Delays))
	case j.Done && j.Tracker.Snapshot().Stage == transfer.StageError:
		return i18n.T("It is kept: r tries again · x discards")
	}
	return ""
}

func soon(d time.Duration) string {
	switch {
	case d < 5*time.Second:
		return i18n.T("now")
	case d < time.Minute:
		return i18n.F("in %d s", int(d.Seconds()))
	}
	return i18n.F("in %d min", int(d.Minutes()+0.99))
}

// queuePassState asks for the password of transfers that were sent with
// one typed for them, which is never kept.
type queuePassState struct {
	jobs []*TransferJob
	why  string // when they are new ("": they are resumed)
	in   textinput.Model
}

func (m *Model) openQueuePass(jobs []*TransferJob) {
	in := textinput.New()
	in.EchoMode = textinput.EchoPassword
	in.EchoCharacter = '•'
	in.Placeholder = i18n.T("Password of the .tar.enc")
	in.Focus()
	m.queuePass = queuePassState{jobs: jobs, in: in}
	m.modal = ModalQueuePass
}

func (m *Model) handleQueuePassKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	q := &m.queuePass
	switch msg.String() {
	case "esc":
		m.modal = ModalNone
		m.setToast(i18n.T("They stay in tab 8 Transf.: r resumes, x discards"), false)
		return m, nil
	case "enter":
		pass := q.in.Value()
		if pass == "" {
			m.setToast(i18n.T("Type the password (or Esc to leave it for later)"), true)
			return m, nil
		}
		m.modal = ModalNone
		for _, j := range q.jobs {
			m.jobsMu.Lock()
			j.password = pass
			m.jobsMu.Unlock()
			m.retryJob(j, true)
		}
		q.jobs = nil
		return m, nil
	}
	var cmd tea.Cmd
	q.in, cmd = q.in.Update(msg)
	return m, cmd
}

func (m *Model) viewQueuePassModal(w, h, boxW, innerW int) string {
	q := &m.queuePass
	title, why, does := i18n.T("Password to resume"), i18n.F("%d transfer(s) were sent with a password typed in, which aniCLI doesn't keep. Type it again to resume:", len(q.jobs)), i18n.T("Resume")
	if q.why != "" {
		title, why, does = i18n.T("Password of the containers"), q.why, i18n.T("Go on")
	}
	lines := []string{why, ""}
	for _, j := range q.jobs {
		lines = append(lines, "• "+j.Label)
	}
	q.in.Width = max(8, innerW-4)
	lines = append(lines, "", q.in.View())
	return m.renderScrollableModal(w, h, boxW, title, lines, i18n.F("↵ %s · Esc Later", does), -1)
}

// quitting counts the transfers that closing stops: the kept ones go on
// next time, the others are lost.
func (m *Model) quitting() (saved, lost int) {
	m.jobsMu.Lock()
	defer m.jobsMu.Unlock()
	for _, j := range m.jobs {
		switch {
		case j.Done || j.idle() || j.Kind == jobKindPlay:
		case j.saved != nil && m.queue != nil:
			saved++
		default:
			lost++
		}
	}
	return saved, lost
}
