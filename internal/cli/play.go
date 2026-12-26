package cli

import (
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/config"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
	"anicli-tui/internal/watch"
)

func newPlayCmd() *cobra.Command {
	var (
		listFile      string
		playerCmd     string
		urlOnly       bool
		bind          string
		lan           bool
		shareIP       string
		port          int
		start         int
		from          string
		next          bool
		askPassword   bool
		passwordStdin bool
	)
	cmd := &cobra.Command{
		Use:     "play <alvos...>",
		Aliases: []string{"assistir", "watch"},
		Short:   "Assiste vídeos de qualquer fonte num player externo via URL (mpv, VLC, MX Player...)",
		Long: "Serve vídeos de todas as fontes por um servidor HTTP local com suporte a busca\n" +
			"(Range) e playlist M3U, e abre o player configurado. Funciona com Anitsu Cloud,\n" +
			"World Cloud, arquivos locais, remotos rclone, entradas de contêineres .tar.enc\n" +
			"(descriptografadas sob demanda) e torrents do Nyaa e do AnimeTosho (baixados\n" +
			"sob demanda).\n\n" +
			"Pastas viram playlists (em ordem natural); sem vídeos, toca o áudio (ex.: OST).\n" +
			"MP3 e FLAC sem imagem vão com a capa do álbum dentro (song_covers).\n" +
			"Nada é gravado em disco, exceto o cache temporário de torrents, apagado ao sair.\n" +
			"Player: player_cmd (auto|none|android|comando com {url}); no Termux o padrão\n" +
			"abre o app de vídeo do Android com a playlist (se o app não abrir playlists,\n" +
			"abre só o episódio). Use --lan para assistir na TV/celular da rede; --ip escolhe\n" +
			"o IP posto nas URLs (ex.: o do Tailscale, quando a rota padrão é outra rede).",
		Example: "  anicli play \"Animes/Letra F/Frieren\"\n" +
			"  anicli play --start 5 worldsub:/0:/Animes/Show\n" +
			"  anicli play ~/Downloads/Anitsu/Show\n" +
			"  anicli play \"remote:gdrive:Backup/Letra F/Frieren.tar.enc|Frieren/Season 1\"\n" +
			"  anicli play nyaa:1234567 --player \"mpv --fs\"\n" +
			"  anicli play \"tosho:686871|Season 1/ep01.mkv\"\n" +
			"  anicli play -l minha-lista --lan --url-only\n" +
			"  anicli play \"Animes/Letra F/Frieren\" --ip tailscale0",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			targets, err := collectTargets(args, listFile)
			if err != nil {
				return err
			}
			settings, err := config.Load()
			if err != nil {
				return err
			}
			spec := settings.PlayerCmd
			if cmd.Flags().Changed("player") {
				spec = playerCmd
			}
			if urlOnly {
				spec = "none"
			}
			launcher, err := player.ResolveLauncher(spec)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("bind") {
				settings.PlayerBind = bind
			}
			if lan {
				settings.PlayerBind = "lan"
			}
			if cmd.Flags().Changed("port") {
				settings.PlayerPort = port
			}
			var lanAddrs []player.ShareAddr
			shareAddr := ""
			if cmd.Flags().Changed("ip") {
				if settings.PlayerBind == "" {
					settings.PlayerBind = "lan"
				}
				lanAddrs = player.LANAddrs()
				if shareAddr, err = resolveShareIP(shareIP, lanAddrs); err != nil {
					return err
				}
			} else if settings.PlayerBind != "" {
				lanAddrs = player.LANAddrs()
				if a, ok := player.PickShareAddr(lanAddrs, settings.PlayerShareIP, settings.PlayerShareIface); ok {
					shareAddr = a.IP
				}
			}

			needs := player.NeedsFor(targets)
			var client *anitsu.Client
			if len(needs.Anitsu) > 0 {
				c, _, cerr := requireClientForTargets(ctx, needs.Anitsu)
				if cerr != nil {
					fmt.Fprintf(os.Stderr, "Aviso: %v\n", cerr)
				} else {
					client = c
				}
			}
			var password string
			if needs.Password {
				password, err = config.ResolvePassword(settings, config.PasswordOptions{
					AskInteractive: askPassword,
					FromStdin:      passwordStdin,
					PromptLabel:    "Senha do contêiner (.tar.enc)",
				})
				if err != nil {
					return err
				}
			}

			status := newStatusLine(os.Stderr)
			ro := transfer.ReencodeOptionsFromSettings(settings)
			lib, err := player.Resolve(ctx, targets, player.ResolveOptions{
				Client:          client,
				Password:        password,
				RcloneBin:       settings.RcloneBin,
				RcloneFlags:     settings.RcloneFlags,
				NyaaBaseURL:     settings.NyaaBaseURL,
				TempDir:         ro.TempDir,
				FallbackTempDir: ro.FallbackTempDir,
				OnStatus:        status.Set,
			})
			status.Clear()
			if err != nil {
				return err
			}
			for _, w := range lib.Warnings {
				fmt.Fprintf(os.Stderr, "Aviso: %s\n", w)
			}
			if i := player.FocusIndex(lib.Items, from); from != "" && i >= 0 {
				start = i + 1
				if next && i+1 < len(lib.Items) {
					start++
				} else if next {
					fmt.Fprintln(os.Stderr, "Esse era o último episódio da pasta.")
				}
			}
			if start < 1 || start > len(lib.Items) {
				lib.Close()
				return fmt.Errorf("--start %d fora do intervalo (1–%d)", start, len(lib.Items))
			}

			store := watch.Open()
			defer func() { _ = store.Flush() }()
			sess, err := player.Serve(ctx, lib, player.ServeOptions{
				Bind:    settings.PlayerBind,
				Port:    settings.PlayerPort,
				ShareIP: shareAddr,
				Watch:   store.Hook,

				CoverSongs: settings.SongCovers,
			})
			if err != nil {
				return err
			}
			defer sess.Close()
			sess.Expect(start - 1)
			printPlaySession(os.Stdout, sess, start-1, lanAddrs)

			var (
				proc     *player.Process
				procDone <-chan struct{}
				ignored  chan struct{} // closed when the player could not read the playlist
			)
			launch := func(idx int, playlist bool) {
				u, mime, isPlaylist := sess.LaunchFor(launcher, idx, playlist)
				mark := sess.Mark()
				p, lerr := launcher.Launch(u, mime, sess.Items()[idx].Title, true)
				if lerr != nil {
					fmt.Fprintf(os.Stderr, "Aviso: %v — abra a URL acima no seu player.\n", lerr)
					return
				}
				if proc != nil {
					proc.Kill()
				}
				proc, procDone, ignored = p, p.Done(), nil
				if isPlaylist {
					ch := make(chan struct{})
					ignored = ch
					go func() {
						if sess.WatchPlaylist(ctx, mark, player.PlaylistGrace, 3*time.Minute) {
							close(ch)
						}
					}()
				}
			}
			defer func() {
				if proc != nil {
					proc.Kill()
				}
			}()
			if launcher.Enabled() {
				fmt.Fprintf(os.Stderr, "Abrindo %s a partir de %d. %s...\n", launcher.Label(), start, sess.Items()[start-1].Title)
				launch(start-1, true)
			} else {
				fmt.Fprintln(os.Stderr, "Nenhum player configurado/detectado: abra a playlist ou uma URL acima no seu player (player_cmd define um).")
			}

			// Live status only while no player shares the terminal.
			showStatus := proc == nil || launcher.Detach
			if showStatus {
				fmt.Fprintln(os.Stderr, "Servindo — Ctrl+C para encerrar.")
			}
			tick := time.NewTicker(time.Second)
			defer tick.Stop()
			var lastBytes int64
			var speed float64
			var warned string
		loop:
			for {
				select {
				case <-ctx.Done():
					break loop
				case <-sess.Done():
					break loop
				case <-ignored:
					ignored = nil
					status.Clear()
					fmt.Fprintf(os.Stderr, "O player não abriu a playlist: abrindo só %d. %s (as outras URLs estão acima).\n", start, sess.Items()[start-1].Title)
					launch(start-1, false)
				case <-procDone:
					procDone = nil
					if perr := proc.Err(); perr != nil && launcher.Detach {
						status.Clear()
						fmt.Fprintf(os.Stderr, "Aviso: %s falhou (%v) — abra a URL acima manualmente.\n", launcher.Label(), perr)
					}
					if !proc.HandedOff() {
						break loop // the player played and was closed
					}
					if !launcher.Detach {
						fmt.Fprintln(os.Stderr, "O player repassou a reprodução a outra instância; o servidor continua ativo — Ctrl+C para encerrar.")
					}
					showStatus = true
				case <-tick.C:
					st := sess.Stats()
					delta := float64(st.BytesServed - lastBytes)
					lastBytes = st.BytesServed
					speed = speed*0.6 + delta*0.4
					// Said once, not every time that its numbers change.
					if what, _, _ := strings.Cut(st.Trouble, ": "); what != warned {
						if warned = what; what != "" {
							status.Clear()
							fmt.Fprintf(os.Stderr, "Aviso: %s\n", st.Trouble)
						}
					}
					if showStatus {
						status.Set(formatPlayStats(st, speed))
					}
				}
			}
			status.Clear()
			st := sess.Stats()
			sess.Close()
			fmt.Fprintf(os.Stderr, "Reprodução encerrada — %s servidos em %s.\n",
				transfer.FormatBytes(st.BytesServed), transfer.FormatElapsed(st.Uptime))
			_ = store.Flush()
			syncAfter(ctx)
			return nil
		},
	}
	cmd.Flags().StringVarP(&listFile, "list", "l", "", "Reproduzir os itens de uma lista salva (nome ou caminho)")
	cmd.Flags().StringVar(&playerCmd, "player", "", "Player desta execução: auto, none, android ou comando (ex.: \"mpv --fs\", \"vlc {url}\")")
	cmd.Flags().BoolVar(&urlOnly, "url-only", false, "Não abrir player: só servir e mostrar as URLs")
	cmd.Flags().StringVar(&bind, "bind", "", "Endereço do servidor: vazio (só este dispositivo), lan ou um IP")
	cmd.Flags().BoolVar(&lan, "lan", false, "Permitir acesso pela rede local (TV, celular, tablet); atalho de --bind lan")
	cmd.Flags().StringVar(&shareIP, "ip", "", "IP ou interface (ex.: tailscale0) posto nas URLs para outros dispositivos; implica --lan")
	cmd.Flags().IntVar(&port, "port", 0, "Porta fixa do servidor (0 = aleatória)")
	cmd.Flags().IntVar(&start, "start", 1, "Começar pelo item N da playlist (1 = primeiro)")
	cmd.Flags().StringVar(&from, "from", "", "Começar pelo item deste alvo (ex.: o episódio em que parou)")
	cmd.Flags().BoolVar(&next, "next", false, "Com --from, começar pelo item seguinte a ele")
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, "Perguntar a senha do .tar.enc interativamente")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Ler a senha do .tar.enc do stdin")
	return cmd
}

// resolveShareIP turns --ip into the address of the shared URLs: an IP is
// used as given (it may be a port forward to this device, as in WSL's NAT
// mode), an interface name becomes its current address.
func resolveShareIP(v string, addrs []player.ShareAddr) (string, error) {
	v = strings.Trim(strings.TrimSpace(v), "[]")
	if ip := net.ParseIP(v); ip != nil && !ip.IsUnspecified() {
		return ip.String(), nil
	}
	if i := player.ShareAddrIndex(addrs, "", v); i >= 0 {
		return addrs[i].IP, nil
	}
	return "", fmt.Errorf("--ip %q: não é um IP nem uma interface ativa (%s)", v, shareAddrList(addrs))
}

func shareAddrList(addrs []player.ShareAddr) string {
	if len(addrs) == 0 {
		return "nenhum endereço de rede encontrado"
	}
	names := make([]string, len(addrs))
	for i, a := range addrs {
		names[i] = a.String()
	}
	return strings.Join(names, ", ")
}

func printPlaySession(w io.Writer, sess *player.Session, start int, addrs []player.ShareAddr) {
	items := sess.Items()
	scope := "somente este dispositivo"
	if sess.Shared() {
		scope = "acessível na rede local"
	}
	fmt.Fprintf(w, "▶ %d item(s) prontos · %s\n", len(items), scope)
	for i, it := range items {
		fmt.Fprintf(w, "%3d. %s %s · %s\n     %s\n", i+1, it.Badge, it.Title, transfer.FormatBytes(it.Size), sess.ShareItemURL(i))
	}
	if len(items) > 1 {
		label := "Playlist:"
		if start > 0 && start < len(items) {
			label = fmt.Sprintf("Playlist (do %d):", start+1)
		}
		fmt.Fprintf(w, "%s %s\n", label, sess.SharePlaylistURL(start))
	}
	if sess.Shared() {
		fmt.Fprintf(w, "Página:   %s\n", sess.IndexURL())
	}
	if sess.ShareIPSelectable() && len(addrs) > 1 {
		cur := player.ShareAddrIndex(addrs, sess.ShareIP(), "")
		label := sess.ShareIP()
		var others []player.ShareAddr
		for i, a := range addrs {
			if i == cur {
				label = a.String()
			} else {
				others = append(others, a)
			}
		}
		fmt.Fprintf(w, "IP:       %s · outros: %s (--ip troca; player_share_ip fixa)\n", label, shareAddrList(others))
	}
}

func formatPlayStats(st player.Stats, speed float64) string {
	conns := strconv.FormatInt(st.Active, 10) + " conexões"
	if st.Active == 1 {
		conns = "1 conexão"
	}
	parts := []string{conns, transfer.FormatBytes(st.BytesServed) + " servidos"}
	if speed >= 1024 {
		parts = append(parts, transfer.FormatBytes(int64(speed))+"/s")
	}
	if st.Source != "" {
		parts = append(parts, st.Source)
	}
	return "⇄ " + strings.Join(parts, " · ")
}

// statusLine rewrites a single status line on terminals and prints plain
// lines elsewhere (logs, pipes).
type statusLine struct {
	out  *os.File
	tty  bool
	last string
	cols int
}

func newStatusLine(f *os.File) *statusLine {
	s := &statusLine{out: f}
	if f != nil && term.IsTerminal(int(f.Fd())) {
		s.tty = true
		if w, _, err := term.GetSize(int(f.Fd())); err == nil && w > 0 {
			s.cols = w
		}
	}
	return s
}

func (s *statusLine) Set(msg string) {
	msg = strings.TrimSpace(msg)
	if msg == "" || msg == s.last {
		return
	}
	s.last = msg
	if !s.tty {
		fmt.Fprintln(s.out, msg)
		return
	}
	if s.cols > 1 {
		msg = ansi.Truncate(msg, s.cols-1, "…")
	}
	fmt.Fprintf(s.out, "\r\x1b[2K%s", msg)
}

func (s *statusLine) Clear() {
	if s.tty && s.last != "" {
		fmt.Fprint(s.out, "\r\x1b[2K")
	}
	s.last = ""
}
