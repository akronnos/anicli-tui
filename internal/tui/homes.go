package tui

import (
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/queue"
)

// An upload that would make a new container may be of an anime that the backup has
// in one with another name. The windows that upload say in which, and one key sends
// it there: into the fields of the container and the remote, to be seen. The key
// goes on to the next one that has the anime, and then back to what was there.

// homeKey is that key in the upload window, where letters are typed. The merge that
// was checked has homeLetter as well.
const (
	homeKey    = "ctrl+t"
	homeName   = "Ctrl+T"
	homeLetter = "c"
)

type homeChoice struct {
	homes []archive.Home // of the last upload that was to make a new container
	own   [2]string      // the fields without any of them
}

// homesAmong is how the containers with an anime are found.
func (m *Model) homesAmong() archive.HomesOf {
	known := backup.Known
	if m.backup.inv != nil {
		cs := slices.Clone(m.backup.inv.Containers) // it is read while the window goes on
		known = func() []backup.Container { return cs }
	}
	return backup.HomesAmong(known, m.backupEntries())
}

func fieldsNow(name, remote *textinput.Model) [2]string {
	return [2]string{strings.TrimSpace(name.Value()), strings.TrimSpace(remote.Value())}
}

func (c *homeChoice) fields(h archive.Home) [2]string {
	to := [2]string{h.Container, c.own[1]}
	if h.RemoteDir != "" {
		to[1] = h.RemoteDir
	}
	return to
}

// at is which of the containers the fields say, or -1.
func (c *homeChoice) at(name, remote *textinput.Model) int {
	now := fieldsNow(name, remote)
	for i, h := range c.homes {
		if c.fields(h) == now {
			return i
		}
	}
	return -1
}

// next puts the next one into the fields.
func (c *homeChoice) next(name, remote *textinput.Model) {
	at := c.at(name, remote)
	if at < 0 {
		c.own = fieldsNow(name, remote)
	}
	to := c.own
	if at+1 < len(c.homes) {
		to = c.fields(c.homes[at+1])
	}
	for i, in := range []*textinput.Model{name, remote} {
		in.SetValue(to[i])
		in.CursorEnd()
	}
}

// offers says in which container the anime is, and does what the key does with it.
// Once one was chosen, it is only what the key does next. short is it in less.
func (c *homeChoice) offers(name, remote *textinput.Model) (says, does, short string) {
	at := c.at(name, remote)
	switch {
	case len(c.homes) == 0:
		return "", "", ""
	case at < 0:
		h := c.homes[0]
		return h.Tells(), i18n.T("Send there"), i18n.F("This anime is in %s", h.Container)
	case at+1 < len(c.homes):
		return "", i18n.F("Send to %s, which has it too", c.homes[at+1].Container), ""
	}
	return "", i18n.T("Back to a new container"), ""
}

// --- The upload window ---

// seeHomes keeps the containers that the uploads just looked up could go to.
func (m *Model) seeHomes(seen *queue.Preview) {
	p := &m.preview
	if len(seen.Uploads)+len(seen.Failed) > 1 {
		for _, u := range seen.Uploads {
			if u.There == nil && len(u.Homes) > 0 {
				if p.each == nil {
					p.each = make(map[string]archive.Home)
				}
				p.each[u.Of[0]] = u.Homes[0]
			}
		}
		return
	}
	if len(seen.Uploads) == 1 && p.home.at(&m.streamContainerIn, &m.streamRemoteIn) < 0 { // else the key goes on from there
		p.home.homes = seen.Uploads[0].Homes // none, if it goes to one that exists
	}
}

// homesOfEach counts the uploads that have such a container.
func (m *Model) homesOfEach() (n int) {
	for _, b := range m.streamBatches {
		if _, ok := m.preview.each[b.Targets[0]]; ok {
			n++
		}
	}
	return n
}

// sendHome does what homeKey does in the upload window.
func (m *Model) sendHome() {
	p := &m.preview
	switch {
	case m.severalUploads() && m.homesOfEach() > 0:
		p.toEach = !p.toEach
	case !m.severalUploads() && len(p.home.homes) > 0:
		p.home.next(&m.streamContainerIn, &m.streamRemoteIn)
	default:
		return
	}
	p.atOnce = true
}

// sentHome makes j, which is one of several uploads, go to the container that has
// its anime, if that was chosen.
func (m *Model) sentHome(j *queue.Job) {
	h, ok := m.preview.each[j.Targets[0]]
	if !ok || !m.preview.toEach {
		return
	}
	j.Container = h.Container
	if h.RemoteDir != "" {
		j.RemoteDir = h.RemoteDir
	}
}

// homeOffer is homeChoice.offers of the upload window.
func (m *Model) homeOffer() (says, does, short string) {
	p := &m.preview
	if !m.severalUploads() {
		return p.home.offers(&m.streamContainerIn, &m.streamRemoteIn)
	}
	switch n := m.homesOfEach(); {
	case n == 0:
		return "", "", ""
	case p.toEach:
		return "", i18n.T("Back to new containers"), ""
	default:
		says = i18n.F("Of the new ones, the backup has %d already, under another name", n)
		return says, i18n.T("Send there"), i18n.F("%d there already, under another name", n)
	}
}

// homeLines are what the upload window says of that, and in less.
func (m *Model) homeLines(w int) (lines, short []string) {
	says, does, brief := m.homeOffer()
	if does == "" {
		return nil, nil
	}
	button := func(does string) []string {
		out := wrapped(styleMuted, homeName+" "+does, w, 0)
		for i, l := range out {
			out[i] = tapKey(homeKey, l)
		}
		return out
	}
	if says == "" {
		return button(does), nil
	}
	lines = append(wrapped(styleAmber, "! "+says, w, 0), button(does)...)
	return lines, append(wrapped(styleAmber, "! "+brief, w, 0), button(does)...)
}

const streamHint i18n.Text = "[Enter] Start · [Ctrl+L] Layout · [Esc]"

// streamKeys are the keys of the upload window, when that is one of them. Space is
// for the row in focus, which isn't a field then.
func (m *Model) streamKeys() [][2]string {
	out := append(hintKeys(i18n.T(streamHint)), [2]string{i18n.T("Space"), i18n.T("changes it")})
	if _, does, _ := m.homeOffer(); does != "" {
		out = append(out, [2]string{homeName, does})
	}
	return out
}

// --- The merge that was checked ---

// homeOffer is what the check of a merge says of the containers with its anime.
func (s *muxState) homeOffer() (says, does string) {
	if s.phase != muxReview || !s.req.stream || s.hold == nil {
		return "", ""
	}
	says, does, _ = s.home.offers(s.in[mfContainer], s.in[mfRemote])
	if says != "" && s.req.ifExists == archive.IfExistsUpgrade {
		says += i18n.T(". There the new episodes take the place of the old ones")
	}
	return says, does
}

// muxHome has the merge go to the next container with its anime, and looks at what
// it does there. The marks stay.
func (m *Model) muxHome() tea.Cmd {
	s := &m.mux
	if _, does := s.homeOffer(); does == "" {
		return nil
	}
	s.home.next(s.in[mfContainer], s.in[mfRemote])
	at := ""
	if s.cur < len(s.review.rows) {
		at = s.review.rows[s.cur].id
	}
	req := s.req
	m.muxTo(&req)
	return m.checkAgain(i18n.T("Looking at what is there already"), req, at, nil)
}

// muxTo has req go where the fields say.
func (m *Model) muxTo(req *muxRequest) {
	name, remote := m.mux.in[mfContainer], m.mux.in[mfRemote]
	req.to = fieldsNow(name, remote)
	req.upload.ContainerName = typedName(*name, m.mux.put)
	req.upload.Automatic = m.oneContainer(m.mux.src[muxVideo]).Container
	req.upload.RemoteDir, req.upload.RemoteChosen = m.destination(*remote)
}
