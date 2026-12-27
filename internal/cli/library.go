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
	"anicli-tui/internal/i18n"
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
		Aliases: []string{"smb", "webdav"},
		Short:   i18n.T("Show the cloud and the backup as a network folder on the phone or the TV (SMB and WebDAV)"),
		Long: i18n.T(`Turns on a network folder, read-only, at an address that doesn't change. An app with SMB
or WebDAV (mpvRex, Kodi, Infuse, nPlayer...) browses it:

  Anitsu, World Cloud   the clouds
  Backup                the default remote; each .tar.enc looks like a folder
  Lists                 the saved lists, with their torrents
  Downloads             the downloads folder

Videos play straight from their source, with seeking, and nothing is written to disk;
only those of torrents go through the temporary folder. MP3 and FLAC files without a
picture arrive with the album's cover inside (song_covers). In the TUI, B does the same.

Prefer SMB: in mpvRex only that has next and previous, and starts the next episode by
itself. The password that the app asks for is made the first time and isn't that of the
containers (that comes from ANICLI_PASSWORD, default_password or --ask-password).
The connection isn't encrypted: use it on networks of your own (home Wi-Fi, Tailscale).`),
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
					PromptLabel:    i18n.T("Password of the containers (.tar.enc)"),
				})
				if err != nil {
					return err
				}
			} else if password == "" {
				fmt.Fprintln(os.Stderr, i18n.T("Warning: without the containers' password, the .tar.enc don't open (--ask-password, ANICLI_PASSWORD or default_password)."))
			}
			var client *anitsu.Client
			if c, _, cerr := requireClientForTargets(ctx, nil); cerr != nil {
				i18n.Fprintf(os.Stderr, "Warning: %v. Of the clouds, only World Cloud shows.\n", cerr)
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
			fmt.Fprintln(os.Stderr, i18n.T("On — Ctrl+C to turn it off."))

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
						i18n.Fprintf(os.Stderr, "Watched: %s %s (for MAL: anicli continue mal)\n", ev.Episode.Anime, ev.Episode.Label())
					}
				case <-tick.C:
					st := srv.Stats()
					speed = speed*0.6 + float64(st.Served-last)*0.4
					last = st.Served
					if st.Err != "" && st.Err != trouble { // apps rarely say why
						status.Clear()
						fmt.Fprintln(os.Stderr, i18n.F("Warning: %s", st.Err))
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
			i18n.Fprintf(os.Stderr, "Library off — %s sent in %s.\n", transfer.FormatBytes(st.Served), transfer.FormatElapsed(st.Uptime))
			_ = store.Flush()
			syncAfter(ctx)
			return nil
		},
	}
	cmd.Flags().IntVar(&port, "port", 0, i18n.F("Port for this run (0 = library_port or %d)", library.DefaultPort))
	cmd.Flags().StringVar(&bind, "bind", "lan", i18n.T("Who can reach it: lan (the network), local (only this device) or an IP"))
	cmd.Flags().StringVar(&shareIP, "ip", "", i18n.T("IP or interface (e.g. tailscale0) shown in the address"))
	cmd.Flags().BoolVar(&newPassword, "new-password", false, i18n.T("Change the password that the app asks for"))
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, i18n.T("Ask for the password of the .tar.enc"))
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, i18n.T("Read the password of the .tar.enc from stdin"))
	return cmd
}

func printLibrary(w io.Writer, srv *library.Server, password string, addrs []player.ShareAddr) {
	fmt.Fprintln(w, i18n.T("In the app on the phone or the TV, create a network connection:"))
	for _, f := range [][2]string{
		{i18n.T("Protocol"), i18n.T("SMB (or WebDAV)")}, {i18n.T("Address (host)"), srv.Host()}, {i18n.T("Port"), srv.Port()},
		{i18n.T("Path"), library.Share}, {i18n.T("User"), library.User}, {i18n.T("Password"), password},
	} {
		fmt.Fprintf(w, "  %-16s %s\n", f[0], f[1])
	}
	i18n.Fprintf(w, "In a browser: %s\n", srv.URL())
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
	i18n.Fprintf(w, "Other IPs of this device: %s (--ip picks one)\n", shareAddrList(others))
}
