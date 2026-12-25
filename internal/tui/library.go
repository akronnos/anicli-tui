package tui

import (
	"errors"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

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
	msg := "Músicas vão para o player como são"
	if m.settings.SongCovers {
		msg = "Músicas vão para o player com a capa do álbum"
	}
	when := " (vale para o próximo P)"
	if srv := m.library.srv; srv != nil && srv.Stats().Active > 0 {
		when = " (vale para o próximo P e quando a biblioteca for religada)"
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
			m.setToast("Biblioteca ligada em "+m.library.srv.Host()+":"+m.library.srv.Port(), false)
		}
		return
	}
	off := func() tea.Cmd {
		m.stopLibrary()
		m.setToast("Biblioteca desligada", false)
		return nil
	}
	if m.library.srv.Stats().Active == 0 {
		off()
		return
	}
	m.openConfirm(confirmState{
		title:    "Desligar a biblioteca?",
		lines:    []string{"Alguém está assistindo por ela agora: o vídeo vai parar."},
		yesLabel: "Desligar",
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
			m.setToast("A biblioteca continua ligada (B abre)", false)
		}
	case "enter", " ":
		m.toggleLibrary()
	case "a":
		m.toggleLibraryEnabled()
	case "i":
		m.cycleShareIPSetting()
	case "y":
		if l.srv == nil {
			m.setToast("Ligue a biblioteca primeiro (Enter)", true)
			return m, nil
		}
		return m, m.cmdCopy(l.srv.URL(), "URL da biblioteca")
	case "n":
		m.openConfirm(confirmState{
			title:    "Trocar a senha da biblioteca?",
			lines:    []string{"Os apps que já têm a senha atual vão precisar da nova."},
			yesLabel: "Trocar",
			danger:   true,
			onYes: func() tea.Cmd {
				m.settings.LibraryPassword = library.NewPassword()
				m.saveSettings("Senha nova: troque também no app")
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

func (m *Model) toggleLibraryEnabled() {
	m.settings.LibraryEnabled = !m.settings.LibraryEnabled
	msg := "A biblioteca só liga com Enter (B)"
	if m.settings.LibraryEnabled {
		msg = "A biblioteca liga junto com o aniCLI"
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
		say(styleRowNormal, "Mostra o acervo, o backup (com os .tar.enc abertos), as listas e os baixados como uma pasta de rede no celular ou na TV, sempre no mesmo endereço.")
		lines = append(lines, "")
		say(styleMuted, "Serve para apps que abrem pastas SMB ou WebDAV: mpvRex, Kodi, Infuse, nPlayer… É só leitura e pede senha. Use em redes suas (Wi-Fi de casa, Tailscale): a conexão não é criptografada.")
		lines = append(lines, "", m.libraryEnabledLine())
		return m.renderScrollableModal(w, h, boxW, "Biblioteca", lines, "[Enter] Ligar · a Automático · Esc Fechar", -1)
	}

	st := l.srv.Stats()
	say(styleGreen, "● Ligada")
	if st.Active > 0 || st.Served > 0 {
		reading := "ninguém assistindo"
		if st.Active > 0 {
			reading = fmt.Sprintf("⇄ %d em leitura", st.Active)
			if snap := l.tracker.Snapshot(); snap.SpeedBPS > 0 {
				reading += " · " + transfer.FormatSpeed(snap.SpeedBPS)
			}
		}
		say(styleCyan, reading+" · "+transfer.FormatBytes(st.Served)+" enviados")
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
	say(styleRowNormal, "No app, adicione uma conexão de rede (mpvRex: Rede › Adicionar conexão):")
	fields([2]string{"Protocolo", "SMB"}, [2]string{"Host/IP", l.srv.Host()}, [2]string{"Porta", l.srv.Port()},
		[2]string{"Caminho", library.Share}, [2]string{"Usuário", library.User}, [2]string{"Senha", m.settings.LibraryPassword})
	say(styleMuted, "WebDAV também funciona, com os mesmos dados, mas nele o mpvRex não passa para o próximo episódio.")
	lines = append(lines, "")
	lines = append(lines, styleMuted.Render("No navegador:"), "  "+styleRowNormal.Render(l.srv.URL()), "")
	if m.effectiveRemotePassword("") == "" {
		say(styleAmber, "⚠ Sem a senha dos contêineres, os .tar.enc não abrem: 9 Config. › Senha padrão")
	}
	if m.settings.DefaultRemote == "" {
		say(styleAmber, "⚠ Sem remoto padrão, o backup não aparece: 9 Config. › Remoto nuvem padrão")
	}
	if len(l.addrs) > 1 {
		lines = append(lines, styleMuted.Render(shareIPLine(l.addrs, l.srv.Host(), innerW)))
	}
	lines = append(lines, m.libraryEnabledLine())
	return m.renderScrollableModal(w, h, boxW, "Biblioteca", lines, "[Enter] Desligar · y URL · n Senha · Esc", -1)
}

func (m *Model) libraryEnabledLine() string {
	mark := glyphUnchecked
	if m.settings.LibraryEnabled {
		mark = glyphChecked
	}
	return styleMuted.Render(mark + " Ligar junto com o aniCLI (a)")
}

// --- Settings rows ---

func (m *Model) librarySettingValue() string {
	switch {
	case m.library.srv != nil:
		return "Ligada · " + m.library.srv.Host() + ":" + m.library.srv.Port()
	case m.library.err != "":
		return "Não ligou (Enter mostra)"
	}
	return "Desligada"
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
			return fmt.Errorf("porta inválida %q (1–65535, vazio = %d)", val, library.DefaultPort)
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
