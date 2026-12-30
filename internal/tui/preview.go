package tui

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/once"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

// The upload window tells what it would do: whether the container is there,
// and how much of what was chosen it lacks. That is looked up in the background
// and again with every choice that changes it. The upload doesn't wait for it,
// and looks for itself.

// previewRest is how long what is typed has to rest before it is looked up.
const previewRest = 700 * time.Millisecond

// previewLeaves is how many lines what it tells leaves to the choices.
const previewLeaves = 7

type previewState struct {
	key    string // what seen is about, or is being looked up; "" if nothing can be
	seq    int
	seen   *queue.Preview
	err    error
	big    bool // videos are re-encoded: nobody knows how large they get
	memory *once.Memory
	cancel context.CancelFunc

	// The containers that have the anime of what would make a new one, of the
	// open window: see homes.go.
	among  archive.HomesOf
	home   homeChoice
	each   map[string]archive.Home // of several uploads, by what each is of
	toEach bool                    // these go there
	atOnce bool                    // homeKey changed the fields: nobody is typing
}

type msgPreviewRest struct{ seq int }

type msgPreview struct {
	seq  int
	seen *queue.Preview
	err  error
}

// asked is what the open window asked so far, so that it asks for it once.
func (p *previewState) asked() *once.Memory {
	if p.memory == nil {
		p.memory = &once.Memory{}
	}
	return p.memory
}

// halt forgets what is known, and gives up what is being looked up.
func (p *previewState) halt() {
	if p.cancel != nil {
		p.cancel()
	}
	p.key, p.seen, p.err, p.cancel = "", nil, nil, nil
	p.seq++
}

// stop is halt for a window that closes, or opens.
func (p *previewState) stop() {
	p.halt()
	p.memory, p.among, p.home, p.each, p.toEach, p.atOnce = nil, nil, homeChoice{}, nil, false, false
}

func (p *previewState) busy() bool { return p.key != "" && p.seen == nil && p.err == nil }

// syncPreview looks up what the open upload window would do, if that isn't
// known or something else was chosen.
func (m *Model) syncPreview() tea.Cmd {
	p := &m.preview
	switch {
	case m.modal == ModalNone:
		if p.key != "" || p.memory != nil {
			p.stop()
		}
		return nil
	case m.modal != ModalStream: // one over it, that goes back to it
		return nil
	case m.streamSizeLoading: // which asks for the same: one after the other
		if p.key != "" {
			p.halt()
		}
		return nil
	}
	jobs := m.previewJobs()
	if len(jobs) == 0 {
		p.halt()
		return nil
	}
	saved, _ := json.Marshal(jobs) // all that the queue goes by
	key := strings.Join([]string{string(saved), m.streamPassword(), m.effectiveRemotePassword("")}, "\n")
	if key == p.key {
		return nil
	}
	typed := p.key != "" && m.streamFocus <= 2 && !p.atOnce
	p.halt()
	p.atOnce = false
	p.key, p.big = key, m.streamReencode
	if typed {
		seq := p.seq
		return tea.Tick(previewRest, func(time.Time) tea.Msg { return msgPreviewRest{seq} })
	}
	return m.lookAhead()
}

// previewJobs is what the window would start, without what makes no difference
// to what is looked up.
func (m *Model) previewJobs() []queue.Job {
	remote, chosen := m.destination(m.streamRemoteIn)
	if remote == "" || len(m.streamTargets) == 0 {
		return nil
	}
	jobs := m.streamJobs(m.streamInto(), remote, m.streamCovers, m.streamOST, m.streamReencoding())
	for i := range jobs {
		jobs[i].RemoteChosen, jobs[i].IfExists, jobs[i].StageFirst = chosen, "", false
	}
	return jobs
}

func (m *Model) lookAhead() tea.Cmd {
	p := &m.preview
	jobs := m.previewJobs()
	env := m.queueEnv(m.streamPassword(), m.effectiveRemotePassword(""), nil)
	if p.among == nil {
		p.among = m.homesAmong()
	}
	env.Homes = p.among
	ctx, cancel := context.WithCancel(once.With(m.ctx, p.asked()))
	p.cancel = cancel
	seq, look := p.seq, m.previewWith
	if look == nil {
		look = queue.PreviewUploads
	}
	return func() tea.Msg {
		defer cancel()
		seen, err := look(ctx, jobs, env)
		return msgPreview{seq, seen, err}
	}
}

func (m *Model) onPreview(msg msgPreview) {
	if msg.seq == m.preview.seq {
		m.preview.seen, m.preview.err = msg.seen, msg.err
		if msg.seen != nil {
			m.seeAuto(msg.seen)
			m.seeHomes(msg.seen)
			m.joinBatches(msg.seen)
		}
	}
}

// inAll adds up the uploads of a window.
type inAll struct {
	uploads, there      int
	present             int
	all, sent, lacks    archive.UploadSending
	changed, lost       int
	unread              error // of the first that couldn't be compared
	failed              error // of the first of which nothing is known
	unreads, failedMany int
}

func addUp(p *queue.Preview, answer archive.IfExists) (s inAll) {
	add := func(to *archive.UploadSending, n archive.UploadSending) {
		to.Files, to.Folders, to.Bytes = to.Files+n.Files, to.Folders+n.Folders, to.Bytes+n.Bytes
	}
	for _, u := range p.Uploads {
		s.uploads++
		add(&s.all, u.All)
		add(&s.sent, u.Sends(answer))
		if u.There == nil {
			continue
		}
		s.there++
		s.changed += u.Changed
		s.present += u.Present
		s.lost += u.Lost
		add(&s.lacks, u.Lacks)
		if u.Unread != nil {
			s.unreads++
			s.unread = cmp.Or(s.unread, u.Unread)
		}
	}
	s.failedMany = len(p.Failed)
	s.failed = errors.Join(p.Failed[:min(1, s.failedMany)]...)
	return s
}

func count(n int, one, more string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, more)
}

// previewText is what the upload window tells about what it would do, in lines.
type previewText struct {
	is   []string // whether the container is there
	name []string
	does []string // what is sent, and what that does
	home []string // where the anime is already, or could go as well
	why  []string // what goes wrong
	// why and home in a line each, for where there is no room for them
	short, homeShort []string
}

func (t previewText) all() []string { return slices.Concat(t.is, t.name, t.does, t.home, t.why) }

// within is as much of it as at most room lines can tell.
func (t previewText) within(room int) []string {
	for _, some := range [][][]string{
		{t.is, t.name, t.does, t.home, t.why}, {t.is, t.name, t.does, t.homeShort, t.why}, {t.is, t.does, t.homeShort, t.why}, {t.is, t.does, t.homeShort, t.short},
		{t.does, t.homeShort, t.short}, {t.does, t.short}, {t.does},
	} {
		if lines := slices.Concat(some...); len(lines) <= room {
			return lines
		}
	}
	return nil
}

// previewText tells what the upload window would do.
func (m *Model) previewText(w int) (t previewText) {
	p := &m.preview
	wrong := func(short, text string) {
		t.why = append(t.why, wrapped(styleRed, glyphErr+" "+text, w, 0)...)
		t.short = append(t.short, wrapped(styleRed, glyphErr+" "+i18n.F("%s (see the end)", short), w, 0)...)
	}
	switch {
	case p.key == "" && !m.streamSizeLoading:
		return t
	case p.err != nil:
		t.does = wrapped(styleAmber, i18n.F("? Couldn't see what is there already: %s", p.err), w, 0)
		return t
	case p.seen == nil:
		t.does = wrapped(styleMuted, m.spin()+" "+m.orCloudWait(i18n.T("Looking at what is there already")), w, 0)
		return t
	}
	s := addUp(p.seen, m.streamIfExists)
	switch {
	case s.uploads == 0:
		wrong(i18n.T("Can't be sent"), i18n.F("Can't be sent: %s", s.failed))
		return t
	case s.uploads+s.failedMany == 1:
		u := p.seen.Uploads[0]
		is, st := i18n.T("New container"), styleAccent
		if u.There != nil {
			is, st = i18n.T("Exists already"), styleCyan
		}
		place := u.Place
		if on, rest, ok := archive.BackupRemoteOf(u.Place); ok {
			is += i18n.F(" on %s", strings.Join(m.previewRemotes(u, on), i18n.T(" and ")))
			place = strings.Trim(rest, "/")
		}
		t.is = wrapped(st, is+":", w, 0)
		name := wrapName(place, w)
		if len(name) > 2 { // its folder is only that of its letter
			name = wrapName("…/"+u.Name, w)
		}
		for _, l := range name {
			t.name = append(t.name, styleRowNormal.Render(l))
		}
	default:
		text := count(s.uploads, i18n.T("container"), i18n.T("containers")) + ": "
		switch fresh := s.uploads - s.there; {
		case s.there == 0:
			text += i18n.T("none exists yet")
		case fresh == 0:
			text += i18n.T("all exist already")
		default:
			text += count(fresh, i18n.T("new"), i18n.T("new##many")) + i18n.T(" and ") + count(s.there, i18n.T("that exists already"), i18n.T("that exist already"))
		}
		t.is = wrapped(styleCyan, text, w, 0)
	}
	text, st := s.does(m.streamIfExists, p.big)
	if to := m.previewMoves(p.seen); to != "" {
		text += i18n.F(". Goes to %s", to)
	}
	t.does = wrapped(st, text, w, 0)
	t.home, t.homeShort = m.homeLines(w)
	if s.failed != nil {
		some := i18n.F("%s sent", count(s.failedMany, i18n.T("can't be##one"), i18n.T("can't be##many")))
		wrong(some, some+": "+s.failed.Error())
	}
	if why := p.seen.NoRoom[m.streamIfExists]; why != "" {
		wrong(i18n.T("Doesn't fit"), i18n.F("Doesn't fit %s", why))
	}
	return t
}

// previewRemotes names the remotes that what is there of u is on. Its place is
// on.
func (m *Model) previewRemotes(u *archive.UploadPreview, on string) []string {
	remotes := []string{on}
	if u.There != nil {
		if r := u.There.Remotes(); len(r) > 0 {
			remotes = r
		}
	}
	names := make([]string, len(remotes))
	for i, r := range remotes {
		names[i] = shortRemote(r, m.settings.Remotes())
	}
	return names
}

// previewMoves names the remote that an upload goes to when its container is
// on others.
func (m *Model) previewMoves(p *queue.Preview) string {
	if len(p.Uploads) != 1 || p.Uploads[0].There == nil {
		return ""
	}
	u := p.Uploads[0]
	s := u.Sends(m.streamIfExists)
	to, _, ok := archive.BackupRemoteOf(s.Target)
	if !ok || s.Files+s.Folders == 0 || slices.Contains(u.There.Remotes(), to) {
		return ""
	}
	return shortRemote(to, m.settings.Remotes())
}

// does tells what is sent, and what that does to what is there.
func (s inAll) does(answer archive.IfExists, big bool) (string, lipgloss.Style) {
	size := func(n archive.UploadSending) string {
		if n.Bytes == 0 {
			return ""
		}
		if big {
			return i18n.F(", up to %s", transfer.FormatBytes(n.Bytes))
		}
		return ", " + transfer.FormatBytes(n.Bytes)
	}
	some := func(n archive.UploadSending) string {
		return i18n.F("%d of %s", n.Files, count(s.all.Files, i18n.T("file"), i18n.T("files")))
	}
	replaces := answer == archive.IfExistsReplace && s.there > 0
	if s.sent.Files+s.sent.Folders == 0 {
		switch {
		case answer == archive.IfExistsSkip && s.uploads == 1 && s.unread == nil && s.present+s.changed == 0:
			if s.all.Files == 1 {
				return i18n.T("Nothing will be sent. The file isn't there"), styleAmber
			}
			return i18n.F("Nothing will be sent. None of these %d files is there", s.all.Files), styleAmber
		case answer == archive.IfExistsSkip && s.lacks.Files > 0:
			if s.lacks.Files == 1 {
				return i18n.F("Nothing will be sent. It lacks %s%s##one", some(s.lacks), size(s.lacks)), styleAmber
			}
			return i18n.F("Nothing will be sent. It lacks %s%s##many", some(s.lacks), size(s.lacks)), styleAmber
		case answer == archive.IfExistsSkip:
			return i18n.T("Nothing will be sent"), styleMuted
		case s.unread != nil:
			return glyphErr + " " + s.unread.Error(), styleRed
		case s.all.Files == 1:
			return i18n.T("✓ Nothing to send: the file is there already"), styleGreen
		}
		return i18n.F("✓ Nothing to send: the %d files are there already", s.all.Files), styleGreen
	}

	text, st := "", styleRowNormal
	switch n := s.sent; {
	case n.Files == 0 && n.Folders == 1:
		text = i18n.T("Only 1 empty folder goes")
	case n.Files == 0:
		text = i18n.F("Only %d empty folders go", n.Folders)
	case n.Files < s.all.Files && n.Files == 1:
		text = i18n.F("%s goes%s", some(n), size(n))
	case n.Files < s.all.Files:
		text = i18n.F("%s go%s", some(n), size(n))
	case n.Files == 1:
		text = i18n.F("1 file goes%s", size(n))
	case n.Files == 2:
		text = i18n.F("Both files go%s", size(n))
	default:
		text = i18n.F("All %d files go%s", n.Files, size(n))
	}
	switch {
	case replaces && s.lost > 0:
		text = i18n.F("! %s, in place of what is there: %s", text, count(s.lost, i18n.T("file that is only there is lost"), i18n.T("files that are only there are lost")))
		st = styleAmber
	case replaces && s.unread != nil:
		text, st = i18n.F("! %s, in place of what is there, and what is lost couldn't be seen", text), styleAmber
	case replaces:
		text += i18n.T(", in place of what is there. Nothing is lost")
	case answer == archive.IfExistsSkip && s.there > 0:
		text += i18n.T(", only of those that don't exist yet")
	case s.uploads == 1 && s.there == 1 && s.present+s.changed == 0 && s.unread == nil && s.sent.Files > 0:
		switch others := count(s.lost, i18n.T("other##one"), i18n.T("others##many")); {
		case s.all.Files == 1 && s.lost > 0:
			text += i18n.F(". There it has %s", others)
		case s.lost > 0:
			text += i18n.F(". None of them is there, only %s", others)
		case s.all.Files > 1:
			text += i18n.T(". None of them is there")
		}
	case s.changed > 0:
		text += ". " + count(s.changed, i18n.T("is there with another size"), i18n.T("are there with another size"))
	}
	if s.unread != nil && !replaces && answer != archive.IfExistsSkip {
		text, st = i18n.F("! %s. %s completed: %s", text, count(s.unreads, i18n.T("can't be##one"), i18n.T("can't be##many")), s.unread), styleAmber
	}
	return text, st
}

// replaceWarning is what is asked before an upload that takes the place of
// what is there.
func (m *Model) replaceWarning() []string {
	instead := i18n.T("“Add” sends only what is missing and deletes nothing.")
	if seen := m.preview.seen; seen != nil && len(seen.Failed) == 0 {
		switch s := addUp(seen, archive.IfExistsReplace); {
		case s.unread != nil:
		case s.there == 0:
			return []string{i18n.T("There is nothing on the remote yet for this upload to replace.")}
		case s.lost > 0:
			return []string{count(s.lost, i18n.T("file is only in what is on the remote, and is lost."), i18n.T("files are only in what is on the remote, and are lost.")), instead}
		default:
			return []string{i18n.T("What is on the remote gives way to this upload, which has all of its files."), instead}
		}
	}
	return []string{i18n.T("If there is one on the remote already, this upload takes its place. What is only there is lost."), instead}
}
