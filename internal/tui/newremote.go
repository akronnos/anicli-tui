package tui

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/auth"
	"anicli-tui/internal/config"
	"anicli-tui/internal/gdrive"
	"anicli-tui/internal/i18n"
)

// newRemoteState is the window that signs in to a Google Drive and makes its
// remote.
type newRemoteState struct {
	seq    int  // of the window: what comes for one that was closed is dropped
	looked bool // known and clients are there
	err    string
	told   string // the one that was read, once the focus went on from there

	wanted  []string // remotes that the backup is on, the one in focus first
	known   []gdrive.Remote
	clients []gdrive.Known
	client  int // in clients, and after them: one that is typed, and rclone's own

	focus int // a newRemoteField
	in    [nrFields]textinput.Model

	of     gdrive.New
	login  *gdrive.Login
	making bool // the access was given
}

const (
	nrName = iota
	nrFolder
	nrClient
	nrFile
	nrStart
	nrPaste // once there is a link
	nrFields
)

type (
	msgNewRemoteKnown struct {
		seq     int
		known   []gdrive.Remote
		clients []gdrive.Known
		err     error
	}
	msgNewRemoteLogin struct {
		seq   int
		login *gdrive.Login
		err   error
	}
	msgNewRemotePasted struct {
		seq int
		err error
	}
	msgNewRemoteToken struct {
		seq   int
		token string
		err   error
	}
	msgNewRemoteMade struct {
		seq int
		err error
	}
	msgNewRemoteDoubts struct {
		name, text string
	}
)

func (m *Model) rclone() gdrive.Rclone {
	return gdrive.Rclone{Bin: m.settings.RcloneBin, Flags: slices.Clone(m.settings.RcloneFlags)}
}

// openNewRemote opens the window, for the remote of the backup in focus if
// rclone doesn't know that one here.
func (m *Model) openNewRemote(focused string) tea.Cmd {
	n := &m.newRemote
	*n = newRemoteState{seq: n.seq + 1}
	for i := range n.in {
		n.in[i] = textinput.New()
		n.in[i].Prompt = ""
	}
	n.wanted = append([]string{focused}, m.settings.Remotes()...)
	n.in[nrFile].Placeholder = i18n.T("e.g. ~/Downloads")
	m.modal, m.modalScroll = ModalNewRemote, 0
	n.move(0)
	seq, ctx, r, s := n.seq, m.ctx, m.rclone(), m.settings
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		known, err := r.Remotes(ctx)
		if err != nil {
			return msgNewRemoteKnown{seq: seq, err: err}
		}
		return msgNewRemoteKnown{seq: seq, known: known, clients: r.Choices(ctx, s, s.DownloadDir)}
	}
}

// typed reports whether the client is one that is typed, and own whether it is
// rclone's.
func (n *newRemoteState) typed() bool { return n.client == len(n.clients) }
func (n *newRemoteState) own() bool   { return n.client > len(n.clients) }

// move goes by to another row.
func (n *newRemoteState) move(by int) {
	if by != 0 {
		n.told = n.err
	}
	n.in[n.focus].Blur()
	for {
		n.focus = min(max(0, n.focus+by), nrStart)
		if n.focus != nrFile || n.typed() || by == 0 {
			break
		}
	}
	n.in[n.focus].Focus()
}

// close ends the sign-in, if somebody still waits for one.
func (n *newRemoteState) close() {
	n.seq++
	if l := n.login; l != nil {
		go l.Close()
	}
	n.login = nil
}

func (m *Model) handleNewRemoteKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	n := &m.newRemote
	key := msg.String()
	switch {
	case key == "esc":
		if n.making { // it is a moment
			return m, nil
		}
		n.close()
		m.modal, m.modalScroll = ModalRemotes, 0
		return m, nil
	case !n.looked || n.making:
		return m, nil
	case n.login != nil:
		return m, m.handleSignInKey(msg)
	}
	switch key {
	case "enter":
		return m, m.startSignIn()
	case "tab", "down":
		n.move(1)
		return m, nil
	case "shift+tab", "up":
		n.move(-1)
		return m, nil
	}
	switch n.focus {
	case nrStart:
	case nrClient:
		all := len(n.clients) + 2
		switch key {
		case "left", "h":
			n.client = (n.client + all - 1) % all
		case "right", "l", " ":
			n.client = (n.client + 1) % all
		}
	default:
		var cmd tea.Cmd
		n.in[n.focus], cmd = n.in[n.focus].Update(msg)
		return m, cmd
	}
	return m, nil
}

// handleSignInKey is for the page with the link. What is pasted there is the
// address where the browser of another device ended.
func (m *Model) handleSignInKey(msg tea.KeyMsg) tea.Cmd {
	n := &m.newRemote
	in := &n.in[nrPaste]
	key := msg.String()
	if !in.Focused() && !msg.Paste {
		switch key {
		case "c", "y":
			return m.cmdCopy(n.login.URL, i18n.T("Link"))
		case "enter", "i":
			in.Focus()
		}
		return nil
	}
	if key == "enter" {
		if strings.TrimSpace(in.Value()) == "" {
			in.Blur()
			return nil
		}
		n.err = ""
		seq, ctx, l, address := n.seq, m.ctx, n.login, in.Value()
		return func() tea.Msg { return msgNewRemotePasted{seq, l.Paste(ctx, address)} }
	}
	in.Focus()
	next, cmd := in.Update(msg)
	*in = next
	return cmd
}

// startSignIn starts the sign-in, once all that was typed makes sense.
func (m *Model) startSignIn() tea.Cmd {
	n := &m.newRemote
	of := gdrive.New{Name: strings.TrimSpace(n.in[nrName].Value()), Folder: n.in[nrFolder].Value()}
	n.err = ""
	switch {
	case n.typed():
		c, err := gdrive.ReadClient(n.in[nrFile].Value())
		if err != nil {
			n.err = err.Error()
			n.move(0)
			return nil
		}
		of.Client = c
	case !n.own():
		of.Client = n.clients[n.client].Client
	}
	if err := of.Check(m.settings, n.known); err != nil {
		n.err = err.Error()
		return nil
	}
	n.of, n.looked = of, false
	seq, ctx, r := n.seq, m.ctx, m.rclone()
	open := m.openBrowser
	return func() tea.Msg {
		l, err := r.SignIn(ctx, of.Client)
		if err == nil {
			_ = open(l.URL) // the link is on the screen
		}
		return msgNewRemoteLogin{seq, l, err}
	}
}

// openBrowser opens a link on this device. Tests replace it.
func (m *Model) openBrowser(link string) error {
	if m.browser != nil {
		return m.browser(link)
	}
	return auth.OpenBrowser(link)
}

// newRemoteMsg takes the answers that come for the window.
func (m *Model) newRemoteMsg(msg tea.Msg) tea.Cmd {
	n := &m.newRemote
	switch msg := msg.(type) {
	case msgNewRemoteKnown:
		if msg.seq != n.seq {
			return nil
		}
		n.looked, n.known, n.clients = true, msg.known, msg.clients
		if msg.err != nil {
			n.err = msg.err.Error()
		}
		if len(n.clients) == 0 {
			n.client = 1 // rclone's own needs nothing
		}
		is := gdrive.Suggest(m.settings, n.known, n.wanted...)
		n.in[nrName].SetValue(is.Name)
		n.in[nrFolder].SetValue(is.Folder)

	case msgNewRemoteLogin:
		if msg.seq != n.seq {
			if msg.login != nil {
				go msg.login.Close()
			}
			return nil
		}
		n.looked = true
		if msg.err != nil {
			n.err = msg.err.Error()
			return nil
		}
		n.login = msg.login
		n.in[nrPaste].SetValue("")
		n.in[nrPaste].Blur()
		return func() tea.Msg {
			token, err := msg.login.Token()
			return msgNewRemoteToken{msg.seq, token, err}
		}

	case msgNewRemotePasted:
		if msg.seq == n.seq && msg.err != nil {
			n.err = msg.err.Error()
			n.in[nrPaste].SetValue("")
		}

	case msgNewRemoteToken:
		if msg.seq != n.seq {
			return nil
		}
		n.login = nil
		if msg.err != nil {
			n.err = msg.err.Error()
			return nil
		}
		n.making, n.err = true, ""
		ctx, r, of := m.ctx, m.rclone(), n.of
		return func() tea.Msg { return msgNewRemoteMade{msg.seq, r.Create(ctx, of.Name, of.Client, msg.token)} }

	case msgNewRemoteMade:
		if msg.seq != n.seq {
			return nil
		}
		n.making = false
		if msg.err != nil {
			n.err = msg.err.Error()
			return nil
		}
		others := m.settings.Remotes()
		of, done := n.of, i18n.F("%s is now part of the backup", n.of.Target())
		if of.In(m.settings) {
			done = i18n.F("%s works on this device now", of.Target())
		}
		if !m.changeRemotes(func(s *config.Settings, _ string) error { return of.Join(s) }, "", done) {
			n.known = append(n.known, gdrive.Remote{Name: of.Name, Type: "drive"})
			return nil
		}
		m.openRemotesAt(slices.Index(m.settings.Remotes(), of.Target()))
		ctx, r := m.ctx, m.rclone()
		return tea.Batch(m.cmdRemoteRoom(), func() tea.Msg {
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			return msgNewRemoteDoubts{of.Target(), r.Doubts(ctx, of, others)}
		})

	case msgNewRemoteDoubts:
		m.remotes.doubts = map[string]string{msg.name: msg.text}
	}
	return nil
}

func (m *Model) viewNewRemote(w, h, boxW, innerW int) string {
	n := &m.newRemote
	title := i18n.T("New Google Drive")
	if n.login != nil {
		return m.viewSignIn(w, h, boxW, innerW, title)
	}
	var lines []string
	keep := inView{first: -1, top: n.focus == nrName}
	row := func(f int, text string) {
		tap := tapRow(f, map[int]string{nrClient: "right", nrStart: "enter"}[f])
		if !n.looked || n.making { // as with the keys, there is only the way back
			tap = ""
		}
		if n.focus == f {
			keep.first, keep.last = len(lines), len(lines)
			lines = append(lines, tap+styleAccent.Render("› "+text))
		} else {
			lines = append(lines, tap+styleRowNormal.Render("  "+text))
		}
	}
	input := func(f int, label string) {
		row(f, label)
		in := n.in[f]
		in.Width = max(8, innerW-5)
		lines = append(lines, "    "+inputView(in))
		if n.focus == f {
			keep.last = len(lines) - 1
		}
	}
	dim := func(text string) { lines = append(lines, wrapStyled(styleDim.Render("    "+text), innerW)...) }

	input(nrName, i18n.T("Name in rclone:"))
	input(nrFolder, i18n.T("Folder of the backup:"))
	lines = append(lines, "")
	of := i18n.T("rclone's own")
	switch {
	case !n.looked && n.known == nil:
		of = m.spin()
	case n.typed():
		of = i18n.T("from a file")
	case !n.own():
		of = n.clients[n.client].From()
	}
	row(nrClient, i18n.F("Google client: ‹ %s ›", of))
	switch {
	case !n.looked && n.known == nil:
	case n.typed():
		input(nrFile, i18n.T("Its client_secret.json:"))
		if n.focus == nrFile {
			dim(i18n.T("The file, its folder, or paste what is in it. It is kept for the next ones."))
			keep.last = len(lines) - 1
		}
	case n.own():
		dim(i18n.T("Everybody shares it, and Google slows it down. Yours is free: the guide tells how (Backup on several remotes)."))
	default:
		dim(n.clients[n.client].Name())
	}
	lines = append(lines, "")
	switch {
	case n.making:
		lines = append(lines, styleCyan.Render(m.spin()+" "+i18n.F("Making %s", n.of.Name)))
	case !n.looked && n.known != nil:
		lines = append(lines, styleCyan.Render(m.spin()+" "+i18n.T("Asking Google…")))
	default:
		row(nrStart, i18n.T("▶ Sign in to Google"))
	}
	if n.err != "" {
		at := len(lines)
		lines = append(lines, wrapped(styleRed, glyphErr+" "+n.err, innerW, 0)...)
		lines[at] = rowsEnd + lines[at]
		if n.err != n.told {
			keep = inView{first: at, last: len(lines) - 1}
		}
	}
	hint := i18n.T("↵ Sign in · ↑↓ · Esc")
	if n.focus == nrClient {
		hint = i18n.T("←→ Change · ↵ Sign in · Esc")
	}
	return m.renderListModal(w, h, boxW, title, lines, hint, keep)
}

// viewSignIn shows the link that waits for somebody to allow the access.
func (m *Model) viewSignIn(w, h, boxW, innerW int, title string) string {
	n := &m.newRemote
	in := n.in[nrPaste]
	lines := wrapped(styleRowNormal, i18n.T("Open this link and allow the access, with the Google account that the files are to go to:"), innerW, 0)
	link := strings.Split(wrapHard(n.login.URL, innerW), "\n")
	if h < 34 && len(link) > 2 { // c copies all of it
		link = append(link[:1], truncW(link[1]+link[2], innerW))
	}
	for _, l := range link {
		l = styleCyan.Render(l)
		if !in.Focused() {
			l = tapKey("c", l)
		}
		lines = append(lines, l)
	}
	lines = append(lines, "", styleCyan.Render(m.spin()+" "+i18n.T("Waiting for the browser…")))
	lines = append(lines, wrapped(styleDim, i18n.T("In the browser of another device, the page at the end doesn't open. Copy its address and paste it here:"), innerW, 0)...)
	in.Width = max(8, innerW-3)
	in.Placeholder = shortExample("http://127.0.0.1:53682/?…", in.Width-2)
	at := len(lines)
	lines = append(lines, inputView(in))
	if n.err != "" {
		lines = append(lines, wrapped(styleRed, glyphErr+" "+n.err, innerW, 0)...)
	}
	hint := i18n.T("c Copy the link · ↵ Paste · Esc Cancel")
	if in.Focused() {
		hint = i18n.T("↵ Go on · Esc Cancel")
	}
	return m.renderListModal(w, h, boxW, title, lines, hint, inView{first: at, last: len(lines) - 1})
}
