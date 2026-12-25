package cli

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/library"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
	"anicli-tui/internal/watch"
)

func newLibraryCmd() *cobra.Command {
	var (
		bind          string
		shareIP       string
		port          int
		newPassword   bool
		askPassword   bool
		passwordStdin bool
	)
	cmd := &cobra.Command{
		Use:     "library",
		Aliases: []string{"biblioteca", "smb", "webdav"},
		Short:   "Mostra o acervo e o backup como uma pasta de rede no celular ou na TV (SMB e WebDAV)",
		Long: "Liga uma pasta de rede, só de leitura, num endereço que não muda. Um app com SMB\n" +
			"ou WebDAV (mpvRex, Kodi, Infuse, nPlayer...) navega nela:\n\n" +
			"  Anitsu, World Cloud   as nuvens\n" +
			"  Backup                o remoto padrão; cada .tar.enc aparece como uma pasta\n" +
			"  Listas                as listas salvas, com os torrents delas\n" +
			"  Baixados              a pasta de downloads\n\n" +
			"Os vídeos tocam direto da fonte, com busca, sem gravar nada em disco; só os de\n" +
			"torrents passam pela pasta temporária. MP3 e FLAC sem imagem chegam com a capa\n" +
			"do álbum dentro (song_covers). Na TUI, a tecla B faz o mesmo.\n\n" +
			"Prefira SMB: no mpvRex, só nele há próximo e anterior e o episódio seguinte\n" +
			"começa sozinho. A senha pedida pelo app é criada na primeira vez e não é a dos\n" +
			"contêineres (essa vem de ANICLI_PASSWORD, default_password ou --ask-password).\n" +
			"A conexão não é criptografada: use em redes suas (Wi-Fi de casa, Tailscale).",
		Example: "  anicli library\n" +
			"  anicli library --ip tailscale0\n" +
			"  anicli library --new-password",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			settings, err := config.Load()
			if err != nil {
				return err
			}
			if settings.LibraryPassword == "" || newPassword {
				settings.LibraryPassword = library.NewPassword()
				if err := config.Save(settings); err != nil {
					return err
				}
			}
			password := cmp.Or(os.Getenv(config.EnvPasswordVar), settings.DefaultPassword)
			if askPassword || passwordStdin {
				password, err = config.ResolvePassword(settings, config.PasswordOptions{
					AskInteractive: askPassword,
					FromStdin:      passwordStdin,
					PromptLabel:    "Senha dos contêineres (.tar.enc)",
				})
				if err != nil {
					return err
				}
			} else if password == "" {
				fmt.Fprintln(os.Stderr, "Aviso: sem a senha dos contêineres, os .tar.enc não abrem (--ask-password, ANICLI_PASSWORD ou default_password).")
			}
			var client *anitsu.Client
			if c, _, cerr := requireClientForTargets(ctx, nil); cerr != nil {
				fmt.Fprintf(os.Stderr, "Aviso: %v. Da nuvem, só o World Cloud aparece.\n", cerr)
			} else {
				client = c
			}

			addrs := player.LANAddrs()
			share := ""
			if shareIP != "" {
				if share, err = resolveShareIP(shareIP, addrs); err != nil {
					return err
				}
			} else if a, ok := player.PickShareAddr(addrs, settings.PlayerShareIP, settings.PlayerShareIface); ok {
				share = a.IP
			}
			if !cmd.Flags().Changed("port") {
				port = settings.LibraryPort
			}
			archive.EnableRemoteListDaemon(true) // stopped by Execute, with the serve pool
			store := watch.Open()
			defer func() { _ = store.Flush() }()
			srv, err := library.Start(ctx, library.Options{
				Watch:      store,
				Bind:       bind,
				Port:       port,
				ShareIP:    share,
				Password:   settings.LibraryPassword,
				CoverSongs: settings.SongCovers,
				Sources: func() library.Sources {
					// What changed since (the remote, the folders) counts too.
					if s, err := config.Load(); err == nil {
						archive.SetBackupRemotes(s.Remotes())
						return library.SourcesOf(s, client, password)
					}
					return library.SourcesOf(settings, client, password)
				},
			})
			if err != nil {
				return err
			}
			defer srv.Close()
			printLibrary(os.Stdout, srv, settings.LibraryPassword, addrs)
			fmt.Fprintln(os.Stderr, "Ligada — Ctrl+C para desligar.")

			status := newStatusLine(os.Stderr)
			news := make(chan string)
			go keepSynced(ctx, store, news)
			tick := time.NewTicker(time.Second)
			defer tick.Stop()
			var last int64
			var trouble string
			var speed float64
			for on := true; on; {
				select {
				case <-srv.Done():
					on = false
				case text := <-news:
					status.Clear()
					fmt.Fprintln(os.Stderr, text)
				case ev := <-store.Changes():
					if ev.Finished {
						status.Clear()
						fmt.Fprintf(os.Stderr, "Assistido: %s %s (o MAL: anicli continuar mal)\n", ev.Episode.Anime, ev.Episode.Label())
					}
				case <-tick.C:
					st := srv.Stats()
					speed = speed*0.6 + float64(st.Served-last)*0.4
					last = st.Served
					if st.Err != "" && st.Err != trouble { // apps rarely say why
						status.Clear()
						fmt.Fprintln(os.Stderr, "Aviso: "+st.Err)
					}
					trouble = st.Err
					if st.Served > 0 || st.Active > 0 {
						what := st.Last
						if st.Swarm != "" {
							what += " · " + st.Swarm
						}
						status.Set(formatPlayStats(player.Stats{Active: st.Active, BytesServed: st.Served, Source: what}, speed))
					}
				}
			}
			status.Clear()
			st := srv.Stats()
			fmt.Fprintf(os.Stderr, "Biblioteca desligada — %s enviados em %s.\n", transfer.FormatBytes(st.Served), transfer.FormatElapsed(st.Uptime))
			_ = store.Flush()
			syncAfter(ctx)
			return nil
		},
	}
	cmd.Flags().IntVar(&port, "port", 0, fmt.Sprintf("Porta desta execução (0 = library_port ou %d)", library.DefaultPort))
	cmd.Flags().StringVar(&bind, "bind", "lan", "Quem acessa: lan (a rede), local (só este dispositivo) ou um IP")
	cmd.Flags().StringVar(&shareIP, "ip", "", "IP ou interface (ex.: tailscale0) mostrado no endereço")
	cmd.Flags().BoolVar(&newPassword, "new-password", false, "Trocar a senha que o app pede")
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, "Perguntar a senha dos .tar.enc interativamente")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Ler a senha dos .tar.enc do stdin")
	return cmd
}

func printLibrary(w io.Writer, srv *library.Server, password string, addrs []player.ShareAddr) {
	fmt.Fprintln(w, "No app do celular ou da TV, crie uma conexão de rede:")
	for _, f := range [][2]string{
		{"Protocolo", "SMB (ou WebDAV)"}, {"Endereço (host)", srv.Host()}, {"Porta", srv.Port()},
		{"Caminho (path)", library.Share}, {"Usuário", library.User}, {"Senha", password},
	} {
		fmt.Fprintf(w, "  %-16s %s\n", f[0], f[1])
	}
	fmt.Fprintf(w, "No navegador: %s\n", srv.URL())
	cur := player.ShareAddrIndex(addrs, srv.Host(), "")
	if cur < 0 || len(addrs) < 2 {
		return
	}
	var others []player.ShareAddr
	for i, a := range addrs {
		if i != cur {
			others = append(others, a)
		}
	}
	fmt.Fprintf(w, "Outros IPs deste dispositivo: %s (--ip troca)\n", shareAddrList(others))
}
