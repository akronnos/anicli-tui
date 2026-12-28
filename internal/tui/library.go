package tui

import (
	"errors"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/library"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

// libraryState is the library for phones and TVs (B): a network folder that
// stays on, at the same address, until it is turned off or the app quits.
type libraryState struct {
	srv     *library.Server
	err     string
	tracker *transfer.Tracker  // measures the speed
	addrs   []player.ShareAddr // this device's, when the library was turned on
}

func (m *Model) openLibrary() {
	m.modal = ModalLibrary
	m.modalScroll = 0
}

// startLibrary turns the library on; it reports whether it is.
func (m *Model) startLibrary() bool {
	l := &m.library
	if l.srv != nil {
		return true
	}
	if m.settings.LibraryPassword == "" {
		m.settings.LibraryPassword = library.NewPassword()
		m.saveSettings("")
	}
	*l = libraryState{tracker: transfer.NewTracker("", nil), addrs: m.lanAddrsFunc()()}
	share := ""
	if a, ok := player.PickShareAddr(l.addrs, m.settings.PlayerShareIP, m.settings.PlayerShareIface); ok {
		share = a.IP
	}
	m.shareLibrarySources()
	srv, err := library.Start(m.ctx, library.Options{
		Bind:       m.libraryBind,
		Port:       m.settings.LibraryPort,
		ShareIP:    share,
		Password:   m.settings.LibraryPassword,
		Sources:    func() library.Sources { return *m.librarySources.Load() },
		OnBytes:    l.tracker.AddBytes,
		Watch:      m.watch,
		CoverSongs: m.settings.SongCovers,
	})
	if err != nil {
		l.err = err.Error()
		return false
	}
	l.srv = srv
	return true
}

func (m *Model) stopLibrary() {
	if m.library.srv != nil {
		m.library.srv.Close()
	}
	m.library = libraryState{}
}

// restartLibrary applies a new port or password.
func (m *Model) restartLibrary() {
	if m.library.srv != nil {
		m.stopLibrary()
		m.startLibrary()
	}
}

// toggleSongCovers has the players get songs with their covers, or as they are.
// Someone who listens to the library isn't cut for that.
func (m *Model) toggleSongCovers() {
	m.settings.SongCovers = !m.settings.SongCovers
	msg := i18n.T("Songs go to the player as they are")
	if m.settings.SongCovers {
		msg = i18n.T("Songs go to the player with the album's cover")
	}
	when := i18n.T(" (from the next P on)")
	if srv := m.library.srv; srv != nil && srv.Stats().Active > 0 {
		when = i18n.T(" (from the next P on, and once the library is turned on again)")
	} else {
		m.restartLibrary()
	}
	m.saveSettings(msg + when)
}

// shareLibrarySources hands the library, which reads it from other
// goroutines, the session, remote, folders and password in use now.
func (m *Model) shareLibrarySources() {
	s := library.SourcesOf(m.settings, m.client, m.effectiveRemotePassword(""))
	m.librarySources.Store(&s)
}

func (m *Model) toggleLibrary() {
	if m.library.srv == nil {
		if m.startLibrary() {
			m.setToast(i18n.F("Library on at %s:%s", m.library.srv.Host(), m.library.srv.Port()), false)
		}
		return
	}
	off := func() tea.Cmd {
		m.stopLibrary()
		m.setToast(i18n.T("Library off"), false)
		return nil
	}
	if m.library.srv.Stats().Active == 0 {
		off()
		return
	}
	m.openConfirm(confirmState{
		title:    i18n.T("Turn the library off?"),
		lines:    []string{i18n.T("Someone is watching through it now: the video will stop.")},
		yesLabel: i18n.T("Turn off"),
		danger:   true,
		onYes:    off,
	})
}

func (m *Model) handleLibraryKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	l := &m.library
	switch msg.String() {
	case "esc", "q", "B":
		m.modal = ModalNone
		if l.srv != nil {
			m.setToast(i18n.T("The library stays on (B opens it)"), false)
		}
	case "enter", " ":
		m.toggleLibrary()
	case "a":
		m.toggleLibraryEnabled()
	case "i":
		m.cycleShareIPSetting()
	case "y":
		if l.srv == nil {
			m.setToast(i18n.T("Turn the library on first (Enter)"), true)
			return m, nil
		}
		return m, m.cmdCopy(l.srv.URL(), i18n.T("URL of the library"))
	case "n":
		m.openConfirm(confirmState{
			title:    i18n.T("Change the library's password?"),
			lines:    []string{i18n.T("The apps that have the present password will need the new one.")},
			yesLabel: i18n.T("Change"),
			danger:   true,
			onYes: func() tea.Cmd {
				m.settings.LibraryPassword = library.NewPassword()
				m.saveSettings(i18n.T("New password: change it in the app too"))
				m.restartLibrary()
				return nil
			},
		})
	case "up", "k":
		m.modalScroll = max(0, m.modalScroll-1)
	case "down", "j":
		m.modalScroll++
	}
	return m, nil
}

// libraryKeys says what can be done with the library while it is on.
func (m *Model) libraryKeys() [][2]string {
	l := &m.library
	if l.srv == nil {
		return nil
	}
	out := [][2]string{{"Enter", i18n.T("turns it off")}, {"y", i18n.T("copies its URL")}, {"n", i18n.T("changes the password")}, {"a", i18n.T("turns it on with aniCLI, or not")}}
	if len(l.addrs) > 1 {
		out = append(out, [2]string{"i", i18n.T("changes the IP of the link")})
	}
	return out
}

func (m *Model) toggleLibraryEnabled() {
	m.settings.LibraryEnabled = !m.settings.LibraryEnabled
	msg := i18n.T("The library is only turned on with Enter (B)")
	if m.settings.LibraryEnabled {
		msg = i18n.T("The library is turned on with aniCLI")
	}
	m.saveSettings(msg)
}

func (m *Model) viewLibraryModal(w, h, boxW, innerW int) string {
	l := &m.library
	var lines []string
	say := func(st lipgloss.Style, text string) { lines = append(lines, st.Render(text)) } // the window wraps
	fields := func(rows ...[2]string) {
		for _, r := range rows {
			lines = append(lines, "  "+styleMuted.Render(padRightW(r[0], 10))+styleRowNormal.Render(r[1]))
		}
	}
	if l.srv == nil {
		if l.err != "" {
			say(styleRed, glyphErr+" "+l.err)
			lines = append(lines, "")
		}
		say(styleRowNormal, i18n.T("Shows the cloud, the backup (with the .tar.enc open), the lists and the downloads as a network folder on the phone or the TV, always at the same address."))
		lines = append(lines, "")
		say(styleMuted, i18n.T("For apps that open SMB or WebDAV folders: mpvRex, Kodi, Infuse, nPlayer… It is read-only and asks for a password. Use it on networks of your own (home Wi-Fi, Tailscale): the connection isn't encrypted."))
		lines = append(lines, "", m.libraryEnabledLine())
		return m.renderScrollableModal(w, h, boxW, i18n.T("Library"), lines, i18n.T("[Enter] Turn on · a Automatic · Esc Close"), -1)
	}

	st := l.srv.Stats()
	say(styleGreen, i18n.T("● On"))
	if st.Active > 0 || st.Served > 0 {
		reading := i18n.T("nobody is watching")
		if st.Active > 0 {
			reading = i18n.F("⇄ %d reading", st.Active)
			if snap := l.tracker.Snapshot(); snap.SpeedBPS > 0 {
				reading += " · " + transfer.FormatSpeed(snap.SpeedBPS)
			}
		}
		say(styleCyan, i18n.F("%s · %s sent", reading, transfer.FormatBytes(st.Served)))
		if st.Last != "" {
			lines = append(lines, styleDim.Render(truncW("» "+st.Last, innerW)))
		}
		if st.Swarm != "" {
			say(styleDim, st.Swarm)
		}
	}
	if st.Err != "" { // apps rarely say why
		say(styleAmber, "⚠ "+st.Err)
	}
	lines = append(lines, "")
	say(styleRowNormal, i18n.T("In the app, add a network connection (mpvRex: Network › Add connection):"))
	fields([2]string{i18n.T("Protocol"), "SMB"}, [2]string{i18n.T("Host/IP"), l.srv.Host()}, [2]string{i18n.T("Port"), l.srv.Port()},
		[2]string{i18n.T("Path##short"), library.Share}, [2]string{i18n.T("User"), library.User}, [2]string{i18n.T("Password"), m.settings.LibraryPassword})
	say(styleMuted, i18n.T("WebDAV works too, with the same details, but with it mpvRex doesn't go on to the next episode."))
	lines = append(lines, "")
	lines = append(lines, styleMuted.Render(i18n.T("In a browser:")), "  "+styleRowNormal.Render(l.srv.URL()), "")
	if m.effectiveRemotePassword("") == "" {
		say(styleAmber, i18n.T("⚠ Without the containers' password, the .tar.enc don't open: 9 Settings › Default password"))
	}
	if m.settings.DefaultRemote == "" {
		say(styleAmber, i18n.T("⚠ Without a default remote, the backup doesn't show: 9 Settings › Default cloud remote"))
	}
	if len(l.addrs) > 1 {
		lines = append(lines, tapKey("i", styleMuted.Render(shareIPLine(l.addrs, l.srv.Host(), innerW))))
	}
	lines = append(lines, m.libraryEnabledLine())
	return m.renderScrollableModal(w, h, boxW, i18n.T("Library"), lines, i18n.T("[Enter] Stop · y URL · n Password · Esc"), -1)
}

func (m *Model) libraryEnabledLine() string {
	mark := glyphUnchecked
	if m.settings.LibraryEnabled {
		mark = glyphChecked
	}
	return tapKey("a", styleMuted.Render(i18n.F("%s Turn on with aniCLI (a)", mark)))
}

// --- Settings rows ---

func (m *Model) librarySettingValue() string {
	switch {
	case m.library.srv != nil:
		return i18n.F("On · %s:%s", m.library.srv.Host(), m.library.srv.Port())
	case m.library.err != "":
		return i18n.T("Didn't turn on (Enter shows why)")
	}
	return i18n.T("Off")
}

func libraryPortLabel(port int) string {
	if port <= 0 {
		port = library.DefaultPort
	}
	return fmt.Sprint(port)
}

// setLibraryPort is the settings row: the library moves to the new port.
func (m *Model) setLibraryPort(val string) error {
	n := 0
	if val = strings.TrimSpace(val); val != "" {
		if _, err := fmt.Sscanf(val, "%d", &n); err != nil || n < 0 || n > 65535 || fmt.Sprint(n) != val {
			return i18n.Errorf("invalid port %q (1–65535, empty = %d)", val, library.DefaultPort)
		}
	}
	old, on := m.settings.LibraryPort, m.library.srv != nil
	m.settings.LibraryPort = n
	m.restartLibrary()
	if on && m.library.srv == nil {
		err := errors.New(m.library.err)
		m.settings.LibraryPort = old
		m.startLibrary()
		return err
	}
	return nil
}
