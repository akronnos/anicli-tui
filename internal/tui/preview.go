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
	p.memory = nil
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
	typed := p.key != "" && m.streamFocus <= 2
	p.halt()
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
	jobs := m.streamJobs(m.streamTargets, remote, strings.TrimSpace(m.streamContainerIn.Value()),
		m.streamCovers, m.streamOST, m.streamPerEntry, m.streamReencoding())
	for i := range jobs {
		jobs[i].RemoteChosen, jobs[i].IfExists, jobs[i].StageFirst = chosen, "", false
	}
	return jobs
}

func (m *Model) lookAhead() tea.Cmd {
	p := &m.preview
	jobs := m.previewJobs()
	env := m.queueEnv(m.streamPassword(), m.effectiveRemotePassword(""), nil)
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
	why  []string // what goes wrong
	// why in a line each, for where there is no room for it
	short []string
}

func (t previewText) all() []string { return slices.Concat(t.is, t.name, t.does, t.why) }

// within is as much of it as at most room lines can tell.
func (t previewText) within(room int) []string {
	for _, some := range [][][]string{{t.is, t.name, t.does, t.why}, {t.is, t.does, t.why}, {t.is, t.does, t.short}, {t.does, t.short}, {t.does}} {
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
		t.short = append(t.short, wrapped(styleRed, glyphErr+" "+short+" (ver última opção)", w, 0)...)
	}
	switch {
	case p.key == "" && !m.streamSizeLoading:
		return t
	case p.err != nil:
		t.does = wrapped(styleAmber, "? Não deu para ver o que já está lá: "+p.err.Error(), w, 0)
		return t
	case p.seen == nil:
		t.does = wrapped(styleMuted, m.spin()+" Vendo o que já está lá", w, 0)
		return t
	}
	s := addUp(p.seen, m.streamIfExists)
	switch {
	case s.uploads == 0:
		wrong("Não dá para enviar", "Não dá para enviar: "+s.failed.Error())
		return t
	case s.uploads+s.failedMany == 1:
		u := p.seen.Uploads[0]
		is, st := "Contêiner novo", styleAccent
		if u.There != nil {
			is, st = "Já existe", styleCyan
		}
		place := u.Place
		if on, rest, ok := archive.BackupRemoteOf(u.Place); ok {
			is += " em " + strings.Join(m.previewRemotes(u, on), " e ")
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
		text := count(s.uploads, "contêiner", "contêineres") + ": "
		switch fresh := s.uploads - s.there; {
		case s.there == 0:
			text += "nenhum existe ainda"
		case fresh == 0:
			text += "já existem todos"
		default:
			text += count(fresh, "novo", "novos") + " e " + count(s.there, "que já existe", "que já existem")
		}
		t.is = wrapped(styleCyan, text, w, 0)
	}
	text, st := s.does(m.streamIfExists, p.big)
	if to := m.previewMoves(p.seen); to != "" {
		text += ". Vai para " + to
	}
	t.does = wrapped(st, text, w, 0)
	if s.failed != nil {
		some := count(s.failedMany, "não dá", "não dão") + " para enviar"
		wrong(some, some+": "+s.failed.Error())
	}
	if why := p.seen.NoRoom[m.streamIfExists]; why != "" {
		wrong("Não cabe", "Não cabe "+why)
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
			return ", até " + transfer.FormatBytes(n.Bytes)
		}
		return ", " + transfer.FormatBytes(n.Bytes)
	}
	some := func(n archive.UploadSending) string {
		return fmt.Sprintf("%d de %s", n.Files, count(s.all.Files, "arquivo", "arquivos"))
	}
	replaces := answer == archive.IfExistsReplace && s.there > 0
	if s.sent.Files+s.sent.Folders == 0 {
		switch {
		case answer == archive.IfExistsSkip && s.uploads == 1 && s.unread == nil && s.present+s.changed == 0:
			if s.all.Files == 1 {
				return "Nada será enviado. O arquivo não está lá", styleAmber
			}
			return fmt.Sprintf("Nada será enviado. Lá não há nenhum destes %d arquivos", s.all.Files), styleAmber
		case answer == archive.IfExistsSkip && s.lacks.Files > 0:
			return "Nada será enviado. Lá " + map[bool]string{true: "falta ", false: "faltam "}[s.lacks.Files == 1] + some(s.lacks) + size(s.lacks), styleAmber
		case answer == archive.IfExistsSkip:
			return "Nada será enviado", styleMuted
		case s.unread != nil:
			return glyphErr + " " + s.unread.Error(), styleRed
		case s.all.Files == 1:
			return "✓ Nada a enviar: o arquivo já está lá", styleGreen
		}
		return fmt.Sprintf("✓ Nada a enviar: os %d arquivos já estão lá", s.all.Files), styleGreen
	}

	text, st := "", styleRowNormal
	switch n := s.sent; {
	case n.Files == 0:
		text = map[bool]string{true: "Vai só ", false: "Vão só "}[n.Folders == 1] + count(n.Folders, "pasta vazia", "pastas vazias")
	case n.Files < s.all.Files:
		text = map[bool]string{true: "Vai ", false: "Vão "}[n.Files == 1] + some(n) + size(n)
	case n.Files == 1:
		text = "Vai 1 arquivo" + size(n)
	case n.Files == 2:
		text = "Vão os 2 arquivos" + size(n)
	default:
		text = fmt.Sprintf("Vão todos os %d arquivos", n.Files) + size(n)
	}
	switch {
	case replaces && s.lost > 0:
		text = "! " + text + ", no lugar do que está lá: " + count(s.lost, "arquivo que só existe lá se perde", "arquivos que só existem lá se perdem")
		st = styleAmber
	case replaces && s.unread != nil:
		text, st = "! "+text+", no lugar do que está lá, e não deu para ver o que se perde", styleAmber
	case replaces:
		text += ", no lugar do que está lá. Nada se perde"
	case answer == archive.IfExistsSkip && s.there > 0:
		text += ", só dos que ainda não existem"
	case s.uploads == 1 && s.there == 1 && s.present+s.changed == 0 && s.unread == nil && s.sent.Files > 0:
		switch others := count(s.lost, "outro", "outros"); {
		case s.all.Files == 1 && s.lost > 0:
			text += ". Lá há " + others
		case s.lost > 0:
			text += ". Nenhum deles está lá, só " + others
		case s.all.Files > 1:
			text += ". Nenhum deles está lá"
		}
	case s.changed > 0:
		text += ". " + count(s.changed, "deles já está lá com outro tamanho", "deles já estão lá com outro tamanho")
	}
	if s.unread != nil && !replaces && answer != archive.IfExistsSkip {
		text, st = "! "+text+". "+count(s.unreads, "não dá", "não dão")+" para completar: "+s.unread.Error(), styleAmber
	}
	return text, st
}

// replaceWarning is what is asked before an upload that takes the place of
// what is there.
func (m *Model) replaceWarning() []string {
	const instead = "“Adicionar” envia só o que falta e não apaga nada."
	if seen := m.preview.seen; seen != nil && len(seen.Failed) == 0 {
		switch s := addUp(seen, archive.IfExistsReplace); {
		case s.unread != nil:
		case s.there == 0:
			return []string{"Ainda não há nada no remoto que este envio substitua."}
		case s.lost > 0:
			return []string{count(s.lost, "arquivo só existe no que já está no remoto, e se perde.", "arquivos só existem no que já está no remoto, e se perdem."), instead}
		default:
			return []string{"O que já está no remoto dá lugar a este envio, que tem todos os arquivos dele.", instead}
		}
	}
	return []string{"Se já houver um no remoto, este envio toma o lugar dele. O que só existe lá se perde.", instead}
}
