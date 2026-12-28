package cli

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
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
		Use:     i18n.T("play <targets...>"),
		Aliases: []string{"watch"},
		Short:   i18n.T("Watch videos of any source in an external player through a URL (mpv, VLC, MX Player...)"),
		Long: i18n.T(`Serves videos of all sources from a local HTTP server with seeking (Range) and an M3U
playlist, and opens the player that is set. Works with Anitsu Cloud, World Cloud, local
files, rclone remotes, entries of .tar.enc containers (decrypted on demand) and torrents
of Nyaa and AnimeTosho (downloaded on demand).

Folders become playlists (in natural order); without videos, the audio plays (e.g. OST).
MP3 and FLAC files without a picture go with the album's cover inside (song_covers).
Nothing is written to disk, but for the temporary cache of torrents, deleted at the end.
Player: player_cmd (auto|none|android|command with {url}); in Termux the default opens
Android's video app with the playlist (or just the episode, if the app opens no
playlists). Use --lan to watch on a TV/phone of the network; --ip picks the IP put in
the URLs (e.g. Tailscale's, when the default route is another network).`),
		Example: i18n.T(`  anicli play "Animes/Letra F/Frieren"
  anicli play --start 5 worldsub:/0:/Animes/Show
  anicli play ~/Downloads/Anitsu/Show
  anicli play "remote:gdrive:Backup/Letra F/Frieren.tar.enc|Frieren/Season 1"
  anicli play nyaa:1234567 --player "mpv --fs"
  anicli play "tosho:686871|Season 1/ep01.mkv"
  anicli play -l my-list --lan --url-only
  anicli play "Animes/Letra F/Frieren" --ip tailscale0`),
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
					i18n.Fprintf(os.Stderr, "Warning: %v\n", cerr)
				} else {
					client = c
				}
			}
			var password string
			if needs.Password {
				password, err = config.ResolvePassword(settings, config.PasswordOptions{
					AskInteractive: askPassword,
					FromStdin:      passwordStdin,
					PromptLabel:    i18n.T("Password of the container (.tar.enc)"),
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
				i18n.Fprintf(os.Stderr, "Warning: %s\n", w)
			}
			if i := player.FocusIndex(lib.Items, from); from != "" && i >= 0 {
				start = i + 1
				if next && i+1 < len(lib.Items) {
					start++
				} else if next {
					fmt.Fprintln(os.Stderr, i18n.T("That was the last episode of the folder."))
				}
			}
			if start < 1 || start > len(lib.Items) {
				lib.Close()
				return i18n.Errorf("--start %d is out of range (1–%d)", start, len(lib.Items))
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
					i18n.Fprintf(os.Stderr, "Warning: %v — open the URL above in your player.\n", lerr)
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
				i18n.Fprintf(os.Stderr, "Opening %s from %d. %s...\n", launcher.Label(), start, sess.Items()[start-1].Title)
				launch(start-1, true)
			} else {
				fmt.Fprintln(os.Stderr, i18n.T("No player is set or was found: open the playlist or a URL above in your player (player_cmd sets one)."))
			}

			// Live status only while no player shares the terminal.
			showStatus := proc == nil || launcher.Detach
			if showStatus {
				fmt.Fprintln(os.Stderr, i18n.T("Serving — Ctrl+C to end."))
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
					i18n.Fprintf(os.Stderr, "The player didn't open the playlist: opening only %d. %s (the other URLs are above).\n", start, sess.Items()[start-1].Title)
					launch(start-1, false)
				case <-procDone:
					procDone = nil
					if perr := proc.Err(); perr != nil && launcher.Detach {
						status.Clear()
						i18n.Fprintf(os.Stderr, "Warning: %s failed (%v) — open the URL above yourself.\n", launcher.Label(), perr)
					}
					if !proc.HandedOff() {
						break loop // the player played and was closed
					}
					if !launcher.Detach {
						fmt.Fprintln(os.Stderr, i18n.T("The player handed playback to another instance; the server goes on — Ctrl+C to end."))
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
							i18n.Fprintf(os.Stderr, "Warning: %s\n", st.Trouble)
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
			i18n.Fprintf(os.Stderr, "Playback ended — %s served in %s.\n",
				transfer.FormatBytes(st.BytesServed), transfer.FormatElapsed(st.Uptime))
			_ = store.Flush()
			syncAfter(ctx)
			return nil
		},
	}
	cmd.Flags().StringVarP(&listFile, "list", "l", "", i18n.T("Play the items of a saved list (name or path)"))
	cmd.Flags().StringVar(&playerCmd, "player", "", i18n.T("Player for this run: auto, none, android or a command (e.g. \"mpv --fs\", \"vlc {url}\")"))
	cmd.Flags().BoolVar(&urlOnly, "url-only", false, i18n.T("Don't open a player: only serve and show the URLs"))
	cmd.Flags().StringVar(&bind, "bind", "", i18n.T("Address of the server: empty (only this device), lan or an IP"))
	cmd.Flags().BoolVar(&lan, "lan", false, i18n.T("Allow access from the local network (TV, phone, tablet); short for --bind lan"))
	cmd.Flags().StringVar(&shareIP, "ip", "", i18n.T("IP or interface (e.g. tailscale0) put in the URLs for other devices; implies --lan"))
	cmd.Flags().IntVar(&port, "port", 0, i18n.T("Fixed port of the server (0 = random)"))
	cmd.Flags().IntVar(&start, "start", 1, i18n.T("Begin with item N of the playlist (1 = first)"))
	cmd.Flags().StringVar(&from, "from", "", i18n.T("Begin with the item of this target (e.g. the episode where you stopped)"))
	cmd.Flags().BoolVar(&next, "next", false, i18n.T("With --from, begin with the item after it"))
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, i18n.T("Ask for the password of the .tar.enc container"))
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, i18n.T("Read the password of the .tar.enc container from stdin"))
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
	return "", i18n.Errorf("--ip %q: it is neither an IP nor an active interface (%s)", v, shareAddrList(addrs))
}

func shareAddrList(addrs []player.ShareAddr) string {
	if len(addrs) == 0 {
		return i18n.T("no network address found")
	}
	names := make([]string, len(addrs))
	for i, a := range addrs {
		names[i] = a.String()
	}
	return strings.Join(names, ", ")
}

func printPlaySession(w io.Writer, sess *player.Session, start int, addrs []player.ShareAddr) {
	items := sess.Items()
	scope := i18n.T("only this device")
	if sess.Shared() {
		scope = i18n.T("reachable from the local network")
	}
	i18n.Fprintf(w, "▶ %d item(s) ready · %s\n", len(items), scope)
	for i, it := range items {
		fmt.Fprintf(w, "%3d. %s %s · %s\n     %s\n", i+1, it.Badge, it.Title, transfer.FormatBytes(it.Size), sess.ShareItemURL(i))
	}
	if len(items) > 1 {
		label := i18n.T("Playlist:")
		if start > 0 && start < len(items) {
			label = i18n.F("Playlist (from %d):", start+1)
		}
		fmt.Fprintf(w, "%s %s\n", label, sess.SharePlaylistURL(start))
	}
	if sess.Shared() {
		i18n.Fprintf(w, "Page:     %s\n", sess.IndexURL())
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
		i18n.Fprintf(w, "IP:       %s · others: %s (--ip changes it; player_share_ip keeps it)\n", label, shareAddrList(others))
	}
}

func formatPlayStats(st player.Stats, speed float64) string {
	conns := i18n.F("%s connections", strconv.FormatInt(st.Active, 10))
	if st.Active == 1 {
		conns = i18n.T("1 connection")
	}
	parts := []string{conns, i18n.F("%s served", transfer.FormatBytes(st.BytesServed))}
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
	at   time.Time // when it was printed
	cols int
}

// tellingWaits says on the terminal when the cloud makes wait what is asked with
// the context.
func tellingWaits(ctx context.Context) context.Context {
	var mu sync.Mutex // several may wait
	status := newStatusLine(os.Stderr)
	return anitsu.OnWait(ctx, func(left time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		if left == 0 {
			status.Clear()
			return
		}
		status.Set(anitsu.AboutWait(left))
	})
}

// logEvery is how often a line with other numbers in it goes to a log.
const logEvery = 10 * time.Second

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
	if !s.tty {
		if withoutDigits(msg) != withoutDigits(s.last) || time.Since(s.at) >= logEvery {
			s.last, s.at = msg, time.Now()
			fmt.Fprintln(s.out, msg)
		}
		return
	}
	s.last = msg
	if s.cols > 1 {
		msg = ansi.Truncate(msg, s.cols-1, "…")
	}
	fmt.Fprintf(s.out, "\r\x1b[2K%s", msg)
}

func withoutDigits(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return -1
		}
		return r
	}, s)
}

func (s *statusLine) Clear() {
	if s.tty && s.last != "" {
		fmt.Fprint(s.out, "\r\x1b[2K")
	}
	s.last = ""
}
