package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/auth"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/bench"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/childproc"
	"anicli-tui/internal/compare"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/gdrive"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/library"
	"anicli-tui/internal/lists"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/notify"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

// TUILauncher is injected from main/tui to avoid import cycles.
type TUILauncher func(ctx context.Context) error

func NewRootCmd(launchTUI TUILauncher) *cobra.Command {
	root := &cobra.Command{
		Use:   "anicli",
		Short: i18n.T("Fast CLI/TUI client for the Anitsu Cloud collection"),
		Long: i18n.T(`aniCLI — AniGUI for the terminal (CLI + a TUI that fits 9:20 screens).
Discord/Anitsu login, browsing and catalog, download lists, automatic covers,
parallel downloads and encrypted upload streams with rclone.`),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if launchTUI == nil {
				return cmd.Help()
			}
			return launchTUI(cmd.Context())
		},
	}

	root.AddCommand(
		newTUICmd(launchTUI),
		newLoginCmd(),
		newLogoutCmd(),
		newStatusCmd(),
		newLsCmd(),
		newSearchCmd(),
		newCatalogCmd(),
		newInspectCmd(),
		newPlayCmd(),
		newLibraryCmd(),
		newSizeCmd(),
		newMALCmd(),
		newDownloadCmd(),
		newStreamCmd(),
		newUploadCmd(),
		newMuxCmd(),
		newRemoteCmd(),
		newRemotesCmd(),
		newContinueCmd(),
		newCompareCmd(),
		newBackupCmd(),
		newReleasesCmd(),
		newStatsCmd(),
		newQueueCmd(),
		newSyncCmd(),
		newNyaaCmd(),
		newToshoCmd(),
		newCoversCmd(),
		newListCmd(),
		newDecryptCmd(),
		newConfigCmd(),
		newBenchCmd(),
	)
	return root
}

func Execute(launchTUI TUILauncher) int {
	archive.EnableWarmServePool(true)
	defer archive.CloseWarmServes()

	ctx, stop := runContext()
	defer stop()

	if settings, err := config.Load(); err == nil {
		i18n.Use(settings.Language)
		archive.SetBackupRemotes(settings.Remotes())
		notify.SetOff(!settings.Sound)
	}
	cmd := NewRootCmd(launchTUI)
	err := cmd.ExecuteContext(ctx)
	if err != nil && !errors.Is(err, context.Canceled) {
		i18n.Fprintf(os.Stderr, "Error: %v\n", err)
	}
	ring(ctx, err)
	if err != nil {
		return 1
	}
	return 0
}

func newTUICmd(launchTUI TUILauncher) *cobra.Command {
	return &cobra.Command{
		Use:   "tui",
		Short: i18n.T("Open the interactive terminal interface (TUI)"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if launchTUI == nil {
				return i18n.Error("TUI unavailable")
			}
			return launchTUI(cmd.Context())
		},
	}
}

func requireClient(ctx context.Context) (*anitsu.Client, config.Settings, error) {
	return requireClientForTargets(ctx, nil)
}

func requireClientForTargets(ctx context.Context, targets []string) (*anitsu.Client, config.Settings, error) {
	settings, err := config.Load()
	if err != nil {
		return nil, settings, err
	}
	if config.IsWorldsubBaseURL(settings.BaseURL) {
		return anitsu.NewPublicClient(settings.BaseURL), settings, nil
	}
	sess, err := auth.LoadSession()
	if err != nil {
		if errors.Is(err, auth.ErrNoSess) {
			if len(targets) > 0 && paths.AllWorldsubTargets(targets) {
				return anitsu.NewPublicClient(""), settings, nil
			}
			return nil, settings, i18n.Error("you aren't signed in; run `anicli login` first")
		}
		return nil, settings, err
	}
	if auth.NeedsRefresh(sess, time.Now().Unix()) {
		if refreshed, rerr := auth.Refresh(ctx, sess); rerr == nil {
			sess = refreshed
			_ = auth.SaveSession(sess)
		}
	}
	client, err := anitsu.NewClientWithSession(settings.BaseURL, sess, true)
	if err != nil {
		return nil, settings, err
	}
	return client, settings, nil
}

func tryOptionalAnitsuClient(ctx context.Context) *anitsu.Client {
	settings, err := config.Load()
	if err != nil {
		return nil
	}
	sess, err := auth.LoadSession()
	if err != nil {
		return nil
	}
	if auth.NeedsRefresh(sess, time.Now().Unix()) {
		if refreshed, rerr := auth.Refresh(ctx, sess); rerr == nil {
			sess = refreshed
			_ = auth.SaveSession(sess)
		}
	}
	base := settings.BaseURL
	if config.IsWorldsubBaseURL(base) {
		base = ""
	}
	client, err := anitsu.NewClientWithSession(base, sess, true)
	if err != nil {
		return nil
	}
	return client
}

func loadCombinedCatalogForTargets(ctx context.Context, targets []string, refresh bool) []catalog.Entry {
	wantAnitsu := len(targets) == 0
	wantWorldsub := len(targets) == 0
	for _, t := range targets {
		pt := paths.ParseTarget(t)
		switch pt.Kind {
		case paths.TargetRemotePartial, paths.TargetLocal, paths.TargetNyaa:
			wantAnitsu = true
			wantWorldsub = true
		case paths.TargetDir:
			continue
		default:
			if paths.IsWorldsubTarget(t) {
				wantWorldsub = true
			} else if strings.Contains(pt.AnitsuPath, ":") && !strings.HasPrefix(strings.ToLower(pt.AnitsuPath), "http") {
				wantAnitsu = true
				wantWorldsub = true
			} else if strings.TrimSpace(t) != "" {
				wantAnitsu = true
			}
		}
	}
	var anitsuEntries, wsEntries []catalog.Entry
	if wantAnitsu {
		anitsuEntries, _ = loadCatalog(ctx, refresh)
	}
	if wantWorldsub {
		wsEntries, _ = loadWorldsub(ctx, refresh)
	}
	return catalog.MergeEntries(anitsuEntries, wsEntries)
}

// --- Auth commands ---

func newLoginCmd() *cobra.Command {
	var (
		noBrowser bool
		cookieIn  string
	)
	cmd := &cobra.Command{
		Use:   "login",
		Short: i18n.T("Sign in to Anitsu with Discord OAuth PKCE (by hand if need be)"),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if strings.TrimSpace(cookieIn) != "" {
				sess, err := auth.SessionFromCookie(cookieIn)
				if err != nil {
					return i18n.Errorf("invalid cookie: %w", err)
				}
				sess, err = auth.NormalizeSession(sess, time.Now().Unix())
				if err != nil {
					return err
				}
				if err := auth.SaveSession(sess); err != nil {
					return err
				}
				i18n.Printf("Session imported (%s).\n", auth.DisplayUser(sess))
				return nil
			}

			verifier, challenge, err := auth.PKCEPair()
			if err != nil {
				return err
			}
			authURL := auth.AuthorizeURL(challenge)

			cb, cbErr := auth.StartCallbackServer()
			if cb != nil {
				defer cb.Close()
			}

			fmt.Println(i18n.T("Open the URL below to sign in to Anitsu with your Discord account:"))
			fmt.Println()
			fmt.Println("  " + authURL)
			fmt.Println()

			if !noBrowser {
				if err := auth.OpenBrowser(authURL); err != nil {
					i18n.Fprintf(os.Stderr, "Warning: %v\n", err)
				}
			}

			if cbErr != nil {
				i18n.Fprintf(os.Stderr, "Warning: %v\n", cbErr)
				fmt.Println(i18n.T("Once you authorised it in the browser, paste the final URL (localhost:3000/auth/callback?code=...) or the code here:"))
			} else {
				fmt.Println(i18n.T("Waiting for the return at http://localhost:3000/auth/callback ..."))
				fmt.Println(i18n.T("(Over SSH/Termux/headless, you can also paste the return URL or code and press Enter)"))
			}

			manualCh := make(chan string, 1)
			go func() {
				sc := bufio.NewScanner(os.Stdin)
				for sc.Scan() {
					line := strings.TrimSpace(sc.Text())
					if line != "" {
						manualCh <- line
						return
					}
				}
			}()

			timeout := time.NewTimer(auth.LoginTimeout)
			defer timeout.Stop()

			var code string
			var cbCodeCh <-chan string
			var cbErrCh <-chan error
			if cb != nil {
				cbCodeCh = cb.CodeChan()
				cbErrCh = cb.ErrChan()
			}

			for code == "" {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-timeout.C:
					return auth.ErrTimeout
				case err := <-cbErrCh:
					return err
				case c := <-cbCodeCh:
					code = c
				case raw := <-manualCh:
					extracted, err := auth.ExtractCodeFromInput(raw)
					if err != nil {
						i18n.Fprintf(os.Stderr, "Invalid input: %v. Try again:\n", err)
						go func() {
							sc := bufio.NewScanner(os.Stdin)
							if sc.Scan() {
								if l := strings.TrimSpace(sc.Text()); l != "" {
									manualCh <- l
								}
							}
						}()
						continue
					}
					code = extracted
				}
			}

			fmt.Println(i18n.T("Trading the code for a session..."))
			sess, err := auth.ExchangeCode(ctx, code, verifier)
			if err != nil {
				return err
			}
			if err := auth.SaveSession(sess); err != nil {
				return err
			}
			i18n.Printf("Signed in! Connected as: %s\n", auth.DisplayUser(sess))
			return nil
		},
	}
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, i18n.T("Don't try to open the browser by itself"))
	cmd.Flags().StringVar(&cookieIn, "cookie", "", i18n.T("Import a session from an sb-auth-auth-token cookie"))
	return cmd
}

func newLogoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: i18n.T("Remove the session saved on this device"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := auth.ClearSession(); err != nil {
				return err
			}
			fmt.Println(i18n.T("Session removed."))
			return nil
		},
	}
}

func newStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: i18n.T("Show the state of the login, the settings and rclone"),
		RunE: func(cmd *cobra.Command, args []string) error {
			settings, _ := config.Load()
			sess, err := auth.LoadSession()
			if err != nil {
				fmt.Println(i18n.T("Login:          not signed in (run `anicli login`)"))
			} else {
				expStr := i18n.T("unknown##expiry")
				if exp, ok := auth.ExpiresAt(sess); ok {
					expStr = exp.Local().Format(i18n.T("2006-01-02 15:04:05"))
				}
				i18n.Printf("Login:          signed in (%s)\n", auth.DisplayUser(sess))
				i18n.Printf("Expires:        %s\n", expStr)
			}
			remote := settings.DefaultRemote
			if remote == "" {
				remote = i18n.T("(not set)")
			}
			passStatus := i18n.T("not set")
			if os.Getenv(config.EnvPasswordVar) != "" {
				passStatus = i18n.F("set by %s", config.EnvPasswordVar)
			} else if settings.DefaultPassword != "" {
				passStatus = i18n.T("set in the settings")
			}
			i18n.Printf("Local folder:   %s\n", settings.DownloadDir)
			i18n.Printf("Default remote: %s%s\n", "", remote)
			if len(settings.ExtraRemotes) > 0 {
				i18n.Printf("Others:         %s\n", strings.Join(settings.ExtraRemotes, ", "))
			}
			i18n.Printf("Password:       %s\n", passStatus)
			i18n.Printf("Covers:         %v\n", settings.IncludeCovers)
			i18n.Printf("Performance:    %d threads | %d at a time | RAM %d MiB | drive-chunk %s\n",
				settings.Threads, settings.Concurrency, settings.RAMBufferMB, settings.DriveChunkSize)

			if out, err := childproc.Output(exec.Command(settings.RcloneBin, "version")); err == nil {
				firstLine := strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0]
				i18n.Printf("rclone:         %s\n", firstLine)
			} else {
				fmt.Println(i18n.T("rclone:         NOT FOUND in PATH"))
			}
			if tok, err := mal.LoadToken(); err == nil {
				i18n.Printf("MyAnimeList:    connected (@%s)\n", nonEmpty(tok.Username, "MAL"))
			} else {
				fmt.Println(i18n.T("MyAnimeList:    not connected (run `anicli mal login`)"))
			}
			return nil
		},
	}
}

// --- Browse & Catalog commands ---

func newLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   i18n.T("ls [path]"),
		Short: i18n.T("List folders and files of the Anitsu cloud"),
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			remotePath := ""
			if len(args) > 0 {
				remotePath = args[0]
			}
			var targetCheck []string
			if strings.TrimSpace(remotePath) != "" {
				targetCheck = []string{remotePath}
			}
			client, _, err := requireClientForTargets(cmd.Context(), targetCheck)
			if err != nil {
				return err
			}
			var listing *anitsu.DirectoryListing
			normWS := paths.NormalizeWorldsubTarget(remotePath)
			if normWS == paths.WorldsubTargetPrefix || normWS == paths.WorldsubTargetPrefix+"/0:" || (remotePath == "" && client.IsPublicOnly()) {
				entries, werr := loadWorldsub(cmd.Context(), false)
				if werr != nil {
					return werr
				}
				wsFiles := make([]anitsu.FileInfo, 0, len(entries))
				for _, e := range entries {
					rel := strings.TrimPrefix(e.Folder(), paths.WorldsubTargetPrefix+"/0:/")
					wsFiles = append(wsFiles, anitsu.FileInfo{
						Name:        rel,
						IsDirectory: true,
					})
				}
				listing = &anitsu.DirectoryListing{
					Path:  paths.WorldsubTargetPrefix + "/0:",
					Files: wsFiles,
				}
			} else {
				listing, err = client.List(tellingWaits(cmd.Context()), remotePath)
				if err != nil {
					return err
				}
			}
			files := append([]anitsu.FileInfo(nil), listing.Files...)
			sort.Slice(files, func(i, j int) bool {
				if files[i].IsDirectory != files[j].IsDirectory {
					return files[i].IsDirectory
				}
				return paths.NaturalCompare(files[i].Name, files[j].Name) < 0
			})
			var totalBytes int64
			fileCount := 0
			for _, f := range files {
				if !f.IsDirectory {
					fileCount++
					if f.Size > 0 {
						totalBytes += f.Size
					}
				}
			}
			sizeNote := ""
			if fileCount > 0 {
				sizeNote = i18n.F(" • %s in %d files", transfer.FormatBytes(totalBytes), fileCount)
			}
			if listing.Path != "" {
				i18n.Printf("Folder: /%s (%d items%s)\n", listing.Path, len(files), sizeNote)
			} else {
				i18n.Printf("Root (%d items%s)\n", len(files), sizeNote)
			}
			for _, f := range files {
				if f.IsDirectory {
					fmt.Printf("  [DIR]  %s/\n", f.Name)
				} else {
					fmt.Printf("  %7s  %s\n", transfer.FormatBytes(f.Size), f.Name)
				}
			}
			return nil
		},
	}
}

func newSearchCmd() *cobra.Command {
	var (
		useServer    bool
		useLocal     bool
		worldsubOnly bool
		refresh      bool
		limit        int
	)
	cmd := &cobra.Command{
		Use:   i18n.T("search <query>"),
		Short: i18n.T("Search the local catalog (Anitsu + World Cloud) and /api/search"),
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			query := strings.Join(args, " ")
			ctx := cmd.Context()

			var localHits []catalog.Entry
			var serverHits []catalog.ServerHit

			if !useServer {
				var entries []catalog.Entry
				var err error
				if worldsubOnly {
					entries, err = loadWorldsub(ctx, refresh)
				} else {
					entries, err = loadCatalog(ctx, refresh)
					if err != nil {
						if useLocal {
							i18n.Fprintf(os.Stderr, "Warning: Anitsu catalog unavailable (%v)\n", err)
						}
					}
					wsEntries, werr := loadWorldsub(ctx, refresh)
					if werr != nil && len(entries) == 0 {
						err = werr
					} else {
						err = nil
						entries = catalog.MergeEntries(entries, wsEntries)
					}
				}
				if err != nil {
					if useLocal || worldsubOnly {
						return err
					}
					i18n.Fprintf(os.Stderr, "Warning: local catalog unavailable (%v)\n", err)
				} else {
					localHits = catalog.Search(entries, query)
				}
			}

			if !useLocal && !worldsubOnly {
				client, _, err := requireClient(ctx)
				if err != nil {
					if useServer {
						return err
					}
				} else if !client.IsPublicOnly() || useServer {
					if res, serr := client.Search(ctx, query); serr != nil {
						if useServer {
							return serr
						}
						i18n.Fprintf(os.Stderr, "Warning: searching the cloud failed (%v)\n", serr)
					} else {
						serverHits = make([]catalog.ServerHit, len(res.Results))
						for i, r := range res.Results {
							serverHits[i] = catalog.ServerHit{Name: r.Name, Path: r.Path, Kind: r.Kind}
						}
					}
				}
			}

			hits := catalog.MergeSearch(query, localHits, serverHits)
			if len(hits) == 0 {
				fmt.Println(i18n.T("Nothing found."))
				return nil
			}
			shownApproxHeader := false
			for i, h := range hits {
				if limit > 0 && i >= limit {
					i18n.Printf("... (showing %d of %d; use --limit 0 for all)\n", limit, len(hits))
					break
				}
				if h.Approx && !shownApproxHeader {
					shownApproxHeader = true
					fmt.Println(i18n.T("\nOther results (close to it):"))
				}
				var metaParts []string
				if paths.IsWorldsubTarget(h.Path) {
					metaParts = append(metaParts, "World Cloud")
				}
				if h.Kind != "" {
					metaParts = append(metaParts, h.Kind)
				}
				if h.Year != nil {
					metaParts = append(metaParts, strconv.FormatInt(*h.Year, 10))
				}
				if h.Episodes != nil {
					metaParts = append(metaParts, fmt.Sprintf("%d eps", *h.Episodes))
				}
				if h.Score != nil {
					metaParts = append(metaParts, fmt.Sprintf("★%.1f", *h.Score))
				}
				meta := ""
				if len(metaParts) > 0 {
					meta = " (" + strings.Join(metaParts, " • ") + ")"
				}
				fmt.Printf("%3d. %s%s\n     %s\n", i+1, h.Name, meta, h.Path)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&useServer, "server", false, i18n.T("Only ask /api/search on Anitsu's server"))
	cmd.Flags().BoolVar(&useLocal, "local", false, i18n.T("Only search the local catalog (no login)"))
	cmd.Flags().BoolVar(&worldsubOnly, "worldsub", false, i18n.T("Only search World Cloud's catalog (worldfansub.xyz)"))
	cmd.Flags().BoolVar(&refresh, "refresh", false, i18n.T("Fetch the catalog again before searching"))
	cmd.Flags().IntVar(&limit, "limit", 30, i18n.T("How many results to show at most (0 = all)"))
	return cmd
}

func formatCatalogMeta(e catalog.Entry) string {
	var parts []string
	if e.Year != nil {
		parts = append(parts, strconv.FormatInt(*e.Year, 10))
	}
	if e.Episodes != nil {
		parts = append(parts, fmt.Sprintf("%d eps", *e.Episodes))
	}
	if e.Score != nil {
		parts = append(parts, fmt.Sprintf("★%.1f", *e.Score))
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, " • ") + ")"
}

// --- Inspect video command ---

func newInspectCmd() *cobra.Command {
	var (
		asJSON        bool
		askPassword   bool
		passwordStdin bool
	)
	cmd := &cobra.Command{
		Use:   i18n.T("inspect <remote-or-local-path>"),
		Short: i18n.T("Look into a video (Anitsu, local, remote:.tar.enc|file, rclone: or torrent nyaa:/tosho:/magnet) and rate it without downloading it all"),
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			raw := args[0]
			pt := paths.ParseTarget(raw)

			var (
				info inspect.VideoInfo
				err  error
			)
			switch {
			case pt.Kind == paths.TargetLocal:
				info, err = inspect.InspectLocal(ctx, pt.LocalPath)
			case pt.Kind == paths.TargetNyaa:
				settings, _ := config.Load()
				opts, oerr := compareOptions(ctx, settings, []string{raw}, askPassword, passwordStdin)
				if oerr != nil {
					return oerr
				}
				fmt.Fprintln(os.Stderr, i18n.T("Reading an episode of the torrent (only the pieces that its header takes)..."))
				s := compare.Read(ctx, raw, opts)
				if s.Err != "" {
					return errors.New(s.Err)
				}
				i18n.Fprintf(os.Stderr, "Release: %s · %d video(s), %d episode(s) · %s\n", s.Label, s.Videos, s.Episodes, transfer.FormatBytes(s.Size))
				info = s.Info
			case pt.Kind == paths.TargetRemotePartial:
				settings, _ := config.Load()
				pass, perr := config.ResolvePassword(settings, config.PasswordOptions{
					AskInteractive: askPassword,
					FromStdin:      passwordStdin,
					PromptLabel:    i18n.T("Password of the container (.tar.enc)"),
				})
				if perr != nil {
					return perr
				}
				i18n.Fprintf(os.Stderr, "Looking into encrypted remote entry: %s...\n", pt.Raw)
				info, _, err = archive.InspectRemoteEntry(ctx, pt.RemoteArchive, pt.InnerPath, archive.RemoteInspectOptions{
					Password:    pass,
					FFprobeBin:  settings.FFmpegBin,
					RcloneBin:   settings.RcloneBin,
					RcloneFlags: settings.RcloneFlags,
				})
			default:
				if st, serr := os.Stat(raw); serr == nil && !st.IsDir() {
					info, err = inspect.InspectLocal(ctx, raw)
				} else if strings.Contains(raw, ":") && !strings.HasPrefix(strings.ToLower(raw), "http") && !paths.IsWorldsubTarget(raw) {
					settings, _ := config.Load()
					i18n.Fprintf(os.Stderr, "Looking into rclone remote file: %s...\n", raw)
					info, err = archive.InspectRemotePlainFile(ctx, raw, archive.RemoteInspectOptions{
						FFprobeBin:  settings.FFmpegBin,
						RcloneBin:   settings.RcloneBin,
						RcloneFlags: settings.RcloneFlags,
					})
				} else {
					client, _, cerr := requireClientForTargets(ctx, []string{pt.AnitsuPath})
					if cerr != nil {
						return cerr
					}
					i18n.Fprintf(os.Stderr, "Reading the header over HTTP Range: %s...\n", pt.AnitsuPath)
					info, err = inspect.InspectRemote(ctx, client, pt.AnitsuPath)
				}
			}
			if err != nil {
				return err
			}

			if asJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(info)
			}

			printVideoReport(info)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, i18n.T("Show the whole report as JSON"))
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, i18n.T("Ask for the .tar.enc password"))
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, i18n.T("Read the .tar.enc password from stdin"))
	return cmd
}

func printVideoReport(info inspect.VideoInfo) {
	sc := info.Score
	i18n.Printf("File:       %s\n", info.Target)
	i18n.Printf("Container:  %s  |  Engine: %s\n", info.Container, info.Engine)
	dur := transfer.FormatDuration(time.Duration(info.DurationSec * float64(time.Second)))
	br := "—"
	if info.OverallBitrateBPS > 0 {
		br = fmt.Sprintf("%.2f Mbps", float64(info.OverallBitrateBPS)/1_000_000.0)
	}
	i18n.Printf("Size:       %s  |  Duration: %s  |  Bitrate: %s\n", transfer.FormatBytes(info.FileSize), dur, br)
	if info.FolderTotalBytes > 0 && info.FolderFileCount > 1 {
		avgStr := ""
		if info.FolderVideoCount > 0 {
			avgStr = i18n.F(" (~%s/video)", transfer.FormatBytes(info.FolderTotalBytes/int64(info.FolderVideoCount)))
		}
		i18n.Printf("Folder:     %s in %d file(s) (%d video(s))%s\n",
			transfer.FormatBytes(info.FolderTotalBytes), info.FolderFileCount, info.FolderVideoCount, avgStr)
	}
	if info.FontCount > 0 || info.ChapterCount > 0 {
		i18n.Printf("Extras:     %d font(s) inside  |  %d chapter(s)\n", info.FontCount, info.ChapterCount)
	}

	bar := renderBar(float64(sc.Total), 20)
	i18n.Printf("\nQuality:    [%s] %d/100 (Grade %s)\n", bar, sc.Total, sc.Grade)
	i18n.Printf("Rating:     %s\n", sc.Summary)
	i18n.Printf("Details:    Res %d/25 • Codec %d/25 • Bitrate %d/20 • Audio %d/15 • Sub %d/15\n",
		sc.Breakdown.Resolution, sc.Breakdown.CodecAndDepth, sc.Breakdown.Bitrate, sc.Breakdown.Audio, sc.Breakdown.Subtitles)
	if len(sc.Tags) > 0 {
		fmt.Printf("Tags:       [%s]\n", strings.Join(sc.Tags, "] ["))
	}

	if len(info.Video) > 0 {
		fmt.Println(i18n.T("\nVideo:"))
		for i, v := range info.Video {
			var parts []string
			parts = append(parts, v.Codec)
			if v.Profile != "" {
				parts = append(parts, v.Profile)
			}
			if v.Width > 0 && v.Height > 0 {
				parts = append(parts, fmt.Sprintf("%dx%d", v.Width, v.Height))
			}
			if v.BitDepth > 0 {
				parts = append(parts, fmt.Sprintf("%d-bit", v.BitDepth))
			}
			if v.HDR {
				parts = append(parts, "HDR")
			}
			if v.FPS > 0 {
				parts = append(parts, fmt.Sprintf("%.3f fps", v.FPS))
			}
			if v.BitrateBPS > 0 {
				parts = append(parts, fmt.Sprintf("%.2f Mbps", float64(v.BitrateBPS)/1_000_000.0))
			}
			fmt.Printf("  #%d %s\n", i+1, strings.Join(parts, " • "))
		}
	}

	i18n.Printf("\nAudio (%d):\n", len(info.Audio))
	if len(info.Audio) == 0 {
		fmt.Println(i18n.T("  (no audio track)"))
	}
	for i, a := range info.Audio {
		var parts []string
		parts = append(parts, nonEmpty(a.Language, "und"))
		parts = append(parts, a.Codec)
		if a.Layout != "" {
			parts = append(parts, a.Layout)
		} else if a.Channels > 0 {
			parts = append(parts, fmt.Sprintf("%dch", a.Channels))
		}
		if a.SampleRate > 0 {
			parts = append(parts, fmt.Sprintf("%.1f kHz", float64(a.SampleRate)/1000.0))
		}
		if a.BitrateBPS > 0 {
			parts = append(parts, fmt.Sprintf("%d kbps", a.BitrateBPS/1000))
		}
		if a.Title != "" {
			parts = append(parts, fmt.Sprintf("%q", a.Title))
		}
		if a.Default {
			parts = append(parts, i18n.T("[default]"))
		}
		if a.Forced {
			parts = append(parts, i18n.T("[forced]"))
		}
		fmt.Printf("  #%d %s\n", i+1, strings.Join(parts, " • "))
	}

	i18n.Printf("\nSubtitles (%d):\n", len(info.Subtitles))
	if len(info.Subtitles) == 0 {
		fmt.Println(i18n.T("  (no subtitle track)"))
	}
	for i, s := range info.Subtitles {
		var parts []string
		parts = append(parts, nonEmpty(s.Language, "und"))
		parts = append(parts, s.Codec)
		if s.Title != "" {
			parts = append(parts, fmt.Sprintf("%q", s.Title))
		}
		if s.Default {
			parts = append(parts, i18n.T("[default]"))
		}
		if s.Forced {
			parts = append(parts, i18n.T("[forced]##subtitle"))
		}
		fmt.Printf("  #%d %s\n", i+1, strings.Join(parts, " • "))
	}
}

// --- Size (du) command ---

func newSizeCmd() *cobra.Command {
	var (
		listFile string
		asJSON   bool
	)
	cmd := &cobra.Command{
		Use:   i18n.T("size [paths...]"),
		Short: i18n.T("Compute the total size of videos/folders/lists (Anitsu, Remote, Local, Nyaa and AnimeTosho)"),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			targets, err := collectTargets(args, listFile)
			if err != nil {
				return err
			}
			tg := paths.PartitionAllTargets(targets)

			var (
				client   *anitsu.Client
				settings config.Settings
			)
			if len(tg.Anitsu) > 0 {
				client, settings, err = requireClientForTargets(ctx, tg.Anitsu)
				if err != nil {
					return err
				}
			} else {
				settings, _ = config.Load()
			}

			i18n.Fprintf(os.Stderr, "Computing the size of %d target(s)...\n", len(targets))
			var sum inspect.SizeSummary
			if len(tg.Locals) == 0 && len(tg.Remotes) == 0 && len(tg.Nyaas) == 0 {
				sum, err = inspect.ComputeSize(tellingWaits(ctx), client, tg.Anitsu, func(n int) {
					i18n.Fprintf(os.Stderr, "Items mapped: %d", n)
				})
				fmt.Fprintln(os.Stderr)
			} else {
				pass := os.Getenv(config.EnvPasswordVar)
				if pass == "" {
					pass = settings.DefaultPassword
				}
				sum, err = archive.ComputeMixedSize(tellingWaits(ctx), client, targets, nil, settings.RcloneBin, settings.RcloneFlags, pass)
			}
			if err != nil {
				return err
			}

			if asJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(sum)
			}

			i18n.Printf("Total:      %s (%d file(s), %d video(s))\n",
				transfer.FormatBytes(sum.TotalBytes), sum.TotalFiles, sum.VideoFiles)
			if sum.VideoFiles > 0 {
				i18n.Printf("Videos:     %s total  |  average %s/video  |  min %s  |  max %s\n",
					transfer.FormatBytes(sum.VideoBytes),
					transfer.FormatBytes(sum.AvgVideoBytes),
					transfer.FormatBytes(sum.MinVideoBytes),
					transfer.FormatBytes(sum.MaxVideoBytes),
				)
			}
			i18n.Printf("Container:  ~%s (.tar.enc estimate)\n", transfer.FormatBytes(sum.EstimatedTar))
			if len(sum.Subfolders) > 1 {
				fmt.Println(i18n.T("\nBy folder:"))
				for _, sf := range sum.Subfolders {
					i18n.Printf("  %9s  (%3d files / %3d videos)  %s\n",
						transfer.FormatBytes(sf.TotalBytes), sf.Files, sf.Videos, sf.Path)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&listFile, "list", "l", "", i18n.T("Compute the total size of a saved list"))
	cmd.Flags().BoolVar(&asJSON, "json", false, i18n.T("Show the result as JSON"))
	return cmd
}

// --- Shared CLI flags for covers, OST, and FFmpeg re-encode ---

type cliExtrasFlags struct {
	covers   bool
	noCovers bool
	ost      bool
	noOST    bool
	format   ostFormatFlag
}

// ostFormatFlag is the value of --ost-format, which has the OST come along too.
type ostFormatFlag struct {
	given bool
	val   string // config.OSTFLAC, config.OSTMP3 or "" for all
}

func (f *ostFormatFlag) Type() string { return "string" }

func (f *ostFormatFlag) String() string { return f.val }

func (f *ostFormatFlag) Set(s string) error {
	format, ok := config.ParseOSTFormat(s)
	if !ok || strings.TrimSpace(s) == "" {
		return badOSTFormat()
	}
	f.given, f.val = true, format
	return nil
}

func badOSTFormat() error {
	return i18n.Errorf("use %s", strings.Join(config.OSTFormats, ", "))
}

func (f *ostFormatFlag) register(cmd *cobra.Command) {
	cmd.Flags().Var(f, "ost-format", i18n.T("Format of the OST for the albums that are there in both: flac, mp3 or all. Implies --ost"))
}

// or is the format to use, that of the settings if none was given.
func (f *ostFormatFlag) or(settings config.Settings) string {
	if f.given {
		return f.val
	}
	return settings.OSTFormat
}

func (f *cliExtrasFlags) register(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&f.covers, "covers", true, i18n.T("Include the cover (cover.jpg) of the anime, that of each season and that of each OST album without a picture"))
	cmd.Flags().BoolVar(&f.noCovers, "no-covers", false, i18n.T("Don't include covers with the files"))
	cmd.Flags().BoolVar(&f.ost, "ost", false, i18n.T("Also download/include the anime's OST when there is one"))
	cmd.Flags().BoolVar(&f.noOST, "no-ost", false, i18n.T("Don't include the OST with the anime"))
	f.format.register(cmd)
}

func (f *cliExtrasFlags) resolve(cmd *cobra.Command, settings config.Settings) (includeCovers, includeOST bool) {
	includeCovers = settings.IncludeCovers
	if cmd.Flags().Changed("covers") {
		includeCovers = f.covers
	}
	if f.noCovers {
		includeCovers = false
	}
	includeOST = settings.IncludeOST || f.format.given
	if cmd.Flags().Changed("ost") {
		includeOST = f.ost
	}
	if f.noOST {
		includeOST = false
	}
	return includeCovers, includeOST
}

type cliReencodeFlags struct {
	reencode      bool
	noReencode    bool
	forceReencode bool
	skipSameCodec bool
	skipCodecs    []string
	tempDir       string
	tempRemote    string
	httpInput     bool
	vcodec        string
	crf           int
	preset        string
	threads       int
	acodec        string
	extraArgs     string
}

func (f *cliReencodeFlags) register(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&f.reencode, "reencode", false, i18n.T("Re-encode videos with FFmpeg before saving/sending"))
	cmd.Flags().BoolVar(&f.noReencode, "no-reencode", false, i18n.T("Don't re-encode with FFmpeg"))
	cmd.Flags().BoolVar(&f.forceReencode, "force-reencode", false, i18n.T("Re-encode all videos and audio tracks (whatever codecs are to be skipped, and even when it doesn't make them smaller)"))
	cmd.Flags().BoolVar(&f.skipSameCodec, "skip-same-codec", true, i18n.T("Skip the re-encode if the video has the target codec already"))
	cmd.Flags().StringSliceVar(&f.skipCodecs, "skip-codecs", nil, i18n.T("More video codecs to skip the re-encode for (e.g. av1,av2,h266; none clears it)"))
	cmd.Flags().StringVar(&f.tempDir, "temp-dir", "", i18n.T("Temporary folder for re-encodes (default: the largest disk there is)"))
	cmd.Flags().StringVar(&f.tempRemote, "temp-remote", "", i18n.T("Temporary rclone remote for batches of FFmpeg (e.g. gdrive:.anicli-tmp)"))
	cmd.Flags().BoolVar(&f.httpInput, "http-input", true, i18n.T("Let FFmpeg read remote/torrent/.tar.enc entries directly over loopback HTTP"))
	cmd.Flags().StringVar(&f.vcodec, "vcodec", "", i18n.T("FFmpeg video codec (default setting: libx265)"))
	cmd.Flags().IntVar(&f.crf, "crf", -1, i18n.T("FFmpeg quality CRF (0–51; default setting: 24)"))
	cmd.Flags().StringVar(&f.preset, "preset", "", i18n.T("FFmpeg preset (e.g. fast, medium, slow)"))
	cmd.Flags().IntVar(&f.threads, "ffmpeg-threads", -1, i18n.T("FFmpeg threads (0 = auto, leaving some for the system)"))
	cmd.Flags().StringVar(&f.acodec, "acodec", "", i18n.T("FFmpeg audio codec (default setting: copy)"))
	cmd.Flags().StringVar(&f.extraArgs, "ffmpeg-args", "", i18n.T("Extra arguments given to FFmpeg"))
}

func (f *cliReencodeFlags) resolve(cmd *cobra.Command, settings config.Settings) transfer.ReencodeOptions {
	out := transfer.ReencodeOptionsFromSettings(settings)
	if cmd.Flags().Changed("reencode") {
		out.Enabled = f.reencode
	}
	if f.noReencode {
		out.Enabled = false
	}
	if cmd.Flags().Changed("skip-same-codec") {
		out.DisableSkipSameCodec = !f.skipSameCodec
	}
	if cmd.Flags().Changed("skip-codecs") {
		out.SkipCodecs = config.ParseSkipCodecs(f.skipCodecs...)
	}
	if f.forceReencode {
		out.ForceSameCodec = true
	}
	if strings.TrimSpace(f.tempDir) != "" {
		out.TempDir = strings.TrimSpace(f.tempDir)
	}
	if cmd.Flags().Changed("temp-remote") {
		out.TempRemote = strings.TrimSpace(f.tempRemote)
	}
	if cmd.Flags().Changed("http-input") {
		out.HTTPInput = f.httpInput
	}
	if strings.TrimSpace(f.vcodec) != "" {
		out.VideoCodec = strings.TrimSpace(f.vcodec)
	}
	if f.crf >= 0 {
		out.CRF = f.crf
	}
	if strings.TrimSpace(f.preset) != "" {
		out.Preset = strings.TrimSpace(f.preset)
	}
	if f.threads >= 0 {
		out.Threads = f.threads
	}
	if strings.TrimSpace(f.acodec) != "" {
		out.AudioCodec = strings.TrimSpace(f.acodec)
	}
	if strings.TrimSpace(f.extraArgs) != "" {
		out.ExtraArgs = strings.Fields(f.extraArgs)
	}
	return out
}

type cliLayoutFlags struct {
	mkdirs  []string
	renames []string
	unwrap  []string
	wrapAll string
}

func (f *cliLayoutFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringArrayVar(&f.mkdirs, "mkdir", nil, i18n.T("Create new empty folder(s) in the container/destination (repeatable)"))
	cmd.Flags().StringArrayVar(&f.renames, "rename", nil, i18n.T("Rename a folder of the layout: old_folder=new_name (repeatable)"))
	cmd.Flags().StringArrayVar(&f.unwrap, "unwrap", nil, i18n.T("Take a subfolder level out of the layout (repeatable)"))
	cmd.Flags().StringVar(&f.wrapAll, "wrap", "", i18n.T("Group all the items under a common root folder"))
}

func (f cliLayoutFlags) apply(targets []string) ([]string, error) {
	out := append([]string(nil), targets...)
	for _, dir := range f.mkdirs {
		out, _ = paths.LayoutCreateFolder(out, dir)
	}
	for _, spec := range f.renames {
		oldDir, newName, err := paths.ParseRenameSpec(spec)
		if err != nil {
			return nil, err
		}
		out, _ = paths.LayoutRenameFolder(out, oldDir, newName)
	}
	for _, uw := range f.unwrap {
		out, _ = paths.LayoutUnwrapFolder(out, uw)
	}
	if strings.TrimSpace(f.wrapAll) != "" {
		out, _ = paths.LayoutWrapAll(out, f.wrapAll)
	}
	return out, nil
}

// --- Download command ---

func newDownloadCmd() *cobra.Command {
	var (
		listFile      string
		outDir        string
		threads       int
		concurrency   int
		seedRatio     float64
		force         bool
		whatFits      bool
		askPassword   bool
		passwordStdin bool
		extras        cliExtrasFlags
		reencFlags    cliReencodeFlags
		layoutFlags   cliLayoutFlags
	)
	cmd := &cobra.Command{
		Use:   i18n.T("download [paths...]"),
		Short: i18n.T("Download folders/files, keeping their first common folder at the top"),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			targets, err := collectTargets(args, listFile)
			if err != nil {
				return err
			}
			targets, err = layoutFlags.apply(targets)
			if err != nil {
				return err
			}
			tg := paths.PartitionAllTargets(targets)
			anitsuT, localT, remoteT, nyaaT, emptyDirs := tg.Anitsu, tg.Locals, tg.Remotes, tg.Nyaas, tg.EmptyDirs

			var (
				client   *anitsu.Client
				settings config.Settings
			)
			if len(anitsuT) > 0 {
				client, settings, err = requireClientForTargets(ctx, anitsuT)
				if err != nil {
					return err
				}
			} else {
				settings, err = config.Load()
				if err != nil {
					return err
				}
				if _, wantOST := extras.resolve(cmd, settings); wantOST {
					client = tryOptionalAnitsuClient(ctx)
				}
			}

			if outDir == "" {
				outDir = settings.DownloadDir
			}
			if threads <= 0 {
				threads = settings.Threads
			}
			if concurrency <= 0 {
				concurrency = settings.Concurrency
			}
			includeCovers, includeOST := extras.resolve(cmd, settings)
			reenc := reencFlags.resolve(cmd, settings)
			if client == nil && includeOST && len(nyaaT) > 0 {
				if c, _, cerr := requireClient(ctx); cerr == nil {
					client = c
				}
			}
			effSeedRatio := settings.TorrentSeedRatio
			if cmd.Flags().Changed("seed-ratio") {
				effSeedRatio = seedRatio
			}

			if len(localT) > 0 || len(remoteT) > 0 || len(nyaaT) > 0 || len(emptyDirs) > 0 || tg.HasCustomLayout() {
				var remotePass string
				if len(remoteT) > 0 {
					remotePass, err = config.ResolvePassword(settings, config.PasswordOptions{
						AskInteractive: askPassword,
						FromStdin:      passwordStdin,
						PromptLabel:    i18n.T("Password of the container (.tar.enc)"),
					})
					if err != nil {
						return err
					}
				}
				var catEntries []catalog.Entry
				if includeCovers || includeOST {
					catEntries = loadCombinedCatalogForTargets(ctx, targets, false)
				}
				renderer := NewProgressRenderer(os.Stderr)
				tracker := transfer.NewTracker("Download", renderer.Update)
				err = archive.DownloadMixed(ctx, client, targets, archive.MixedDownloadOptions{
					DestDir:          outDir,
					RemotePassword:   remotePass,
					IncludeCovers:    includeCovers,
					IncludeOST:       includeOST,
					OSTFormat:        extras.format.or(settings),
					Force:            force,
					Threads:          threads,
					Concurrency:      concurrency,
					RcloneBin:        settings.RcloneBin,
					RcloneFlags:      settings.RcloneFlags,
					Reencode:         reenc,
					Catalog:          catEntries,
					NyaaBaseURL:      settings.NyaaBaseURL,
					TorrentSeedRatio: effSeedRatio,
					Tracker:          tracker,
					WhatFits:         whatFits,
				})
				snap := tracker.Snapshot()
				renderer.Finish(snap)
				if err != nil {
					return hintWhatFits(err, whatFits)
				}
				i18n.Printf("Download done: %d file(s) (%s in %s • average %s) in %s\n",
					snap.DoneFiles,
					transfer.FormatBytes(snap.DoneBytes),
					transfer.FormatElapsed(snap.Elapsed),
					transfer.FormatSpeed(snap.AvgSpeedBPS),
					outDir,
				)
				if !whatFits {
					gotReleases(os.Stdout, targets)
				}
				return nil
			}

			i18n.Fprintf(os.Stderr, "Mapping %d target(s) of the cloud...\n", len(targets))
			files, err := client.ResolveTargets(tellingWaits(ctx), targets, func(n int) {
				i18n.Fprintf(os.Stderr, "Items found: %d", n)
			})
			fmt.Fprintln(os.Stderr)
			if err != nil {
				return err
			}
			if len(files) == 0 {
				return i18n.Error("no file found in the given paths")
			}

			var catEntries []catalog.Entry
			if includeCovers || includeOST {
				catEntries = loadCombinedCatalogForTargets(ctx, targets, false)
			}
			status := newStatusLine(os.Stderr)
			plan := transfer.BuildPlanWithExtras(ctx, files, transfer.PlanExtrasOptions{
				Client:        client,
				Catalog:       catEntries,
				IncludeCovers: includeCovers,
				IncludeOST:    includeOST,
				OSTFormat:     extras.format.or(settings),
				OnStatus:      status.Set,
				OnMissing:     warnOfOST(status),
			})
			status.Clear()

			i18n.Fprintf(os.Stderr, "Root folder kept: %s (%d file(s))\n", nonEmpty(plan.CommonDirName, i18n.T("(root)")), len(plan.Items))

			renderer := NewProgressRenderer(os.Stderr)
			tracker := transfer.NewTracker("Download", renderer.Update)

			err = transfer.DownloadLocal(ctx, client, plan, transfer.LocalDownloadOptions{
				DestDir:     outDir,
				Threads:     threads,
				Concurrency: concurrency,
				Force:       force,
				Reencode:    reenc,
				Tracker:     tracker,
				WhatFits:    whatFits,
			})
			snap := tracker.Snapshot()
			renderer.Finish(snap)
			if err != nil {
				return hintWhatFits(err, whatFits)
			}
			i18n.Printf("Download done: %d file(s) (%s in %s • average %s) in %s\n",
				snap.DoneFiles,
				transfer.FormatBytes(snap.DoneBytes),
				transfer.FormatElapsed(snap.Elapsed),
				transfer.FormatSpeed(snap.AvgSpeedBPS),
				outDir,
			)
			return nil
		},
	}
	cmd.Flags().StringVarP(&listFile, "list", "l", "", i18n.T("File or name of a download list"))
	cmd.Flags().StringVarP(&outDir, "out", "o", "", i18n.T("Local destination directory"))
	extras.register(cmd)
	reencFlags.register(cmd)
	layoutFlags.register(cmd)
	cmd.Flags().IntVarP(&threads, "threads", "t", 0, i18n.T("HTTP Range connections per file"))
	cmd.Flags().IntVarP(&concurrency, "concurrency", "c", 0, i18n.T("Files at the same time"))
	cmd.Flags().BoolVar(&force, "force", false, i18n.T("Overwrite files that exist already"))
	cmd.Flags().BoolVar(&whatFits, "what-fits", false, i18n.T(whatFitsUsage))
	cmd.Flags().Float64Var(&seedRatio, "seed-ratio", 0, i18n.T("Seed ratio for torrents (Nyaa/AnimeTosho; 0 = stop; -1 = go on)"))
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, i18n.T("Ask for the password of remote items"))
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, i18n.T("Read the password of remote items from stdin"))
	return cmd
}

const whatFitsUsage i18n.Text = "If not everything fits on the disk, bring the files that do (without this, none comes)"

// hintWhatFits adds to err, if it is that not everything fits, what can be
// done about it.
func hintWhatFits(err error, given bool) error {
	var full *transfer.NoRoomError
	if errors.As(err, &full) && !given {
		return i18n.Errorf("%w. With --what-fits, what fits comes", err)
	}
	return err
}

// --- Stream command ---

func newStreamCmd() *cobra.Command {
	var (
		listFile       string
		perEntry       bool
		containerName  string
		remoteDir      string
		threads        int
		chunkMB        int
		ramMB          int
		driveChunkSize string
		rcloneFlags    []string
		askPassword    bool
		passwordStdin  bool
		ifExists       ifExistsFlags
		flat           bool
		stageFirst     bool
		extras         cliExtrasFlags
		reencFlags     cliReencodeFlags
		layoutFlags    cliLayoutFlags
	)
	cmd := &cobra.Command{
		Use:   i18n.T("stream [paths...]"),
		Short: i18n.T("Stream directly to Google Drive as .tar.enc (OpenSSL AES-256-CBC) with rclone, writing nothing to disk"),
		RunE: func(cmd *cobra.Command, args []string) error {
			policy, err := ifExists.resolve(cmd)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			targets, err := collectTargets(args, listFile)
			if err != nil {
				return err
			}
			targets, err = layoutFlags.apply(targets)
			if err != nil {
				return err
			}
			anitsuAll, _, _ := paths.PartitionTargets(targets)
			var (
				client   *anitsu.Client
				settings config.Settings
			)
			if len(anitsuAll) > 0 {
				client, settings, err = requireClientForTargets(ctx, anitsuAll)
				if err != nil {
					return err
				}
			} else {
				settings, err = config.Load()
				if err != nil {
					return err
				}
				if _, wantOST := extras.resolve(cmd, settings); wantOST {
					client = tryOptionalAnitsuClient(ctx)
				}
			}

			remoteChosen := strings.TrimSpace(remoteDir) != ""
			if !remoteChosen {
				remoteDir = settings.DefaultRemote
			}
			if strings.TrimSpace(remoteDir) == "" {
				return i18n.Error("no remote path was given (use --remote, or set `anicli config set default_remote gdrive:folder`)")
			}

			pass, err := config.ResolvePassword(settings, config.PasswordOptions{
				AskInteractive: askPassword,
				FromStdin:      passwordStdin,
				PromptLabel:    i18n.T("Password of the container (.tar.enc)"),
			})
			if err != nil {
				return err
			}

			if threads <= 0 {
				threads = settings.Threads
			}
			if chunkMB <= 0 {
				chunkMB = settings.ChunkSizeMB
			}
			if ramMB <= 0 {
				ramMB = settings.RAMBufferMB
			}
			if strings.TrimSpace(driveChunkSize) == "" {
				driveChunkSize = settings.DriveChunkSize
			}
			extraFlags := append([]string(nil), settings.RcloneFlags...)
			extraFlags = append(extraFlags, rcloneFlags...)

			includeCovers, includeOST := extras.resolve(cmd, settings)
			reenc := reencFlags.resolve(cmd, settings)

			var catEntries []catalog.Entry
			if includeCovers || includeOST {
				catEntries = loadCombinedCatalogForTargets(ctx, targets, false)
			}

			// Decide batches: single combined container (default) or one per anime (--per-entry).
			batches := []backup.Batch{{Targets: targets}}
			if perEntry {
				batches = apart(ctx, targets, settings)
			} else if containerName == "" {
				batches[0].Container = automatic(ctx, targets, settings)
			}

			of := homes(ctx)
			for idx, b := range batches {
				batch := b.Targets
				if len(batches) > 1 {
					what := batch[0]
					if len(batch) > 1 {
						what = nonEmpty(b.Anime, what)
					}
					i18n.Fprintf(os.Stderr, "\n[%d/%d] Preparing: %s\n", idx+1, len(batches), what)
				}

				tgBatch := paths.PartitionAllTargets(batch)
				localPart, remPart, nyaaPart := tgBatch.Locals, tgBatch.Remotes, tgBatch.Nyaas
				cName := containerName
				if len(batches) > 1 {
					cName = ""
				}

				var res transfer.StreamResult
				if len(localPart) > 0 || len(remPart) > 0 || len(nyaaPart) > 0 || tgBatch.HasCustomLayout() {
					if client == nil && includeOST && len(nyaaPart) > 0 {
						if c, _, cerr := requireClient(ctx); cerr == nil {
							client = c
						}
					}
					i18n.Fprintf(os.Stderr, "Preparing mixed stream (%d target(s))...\n", len(batch))
					renderer := NewProgressRenderer(os.Stderr)
					tracker := transfer.NewTracker(nonEmpty(cName, nonEmpty(b.Container, "Stream")), renderer.Update)
					res, err = archive.StreamMixed(ctx, client, batch, archive.MixedStreamOptions{
						StreamOptions: transfer.StreamOptions{
							RemoteDir:      remoteDir,
							RemoteChosen:   remoteChosen,
							ContainerName:  cName,
							Automatic:      b.Container,
							Flat:           flat,
							Password:       pass,
							Threads:        threads,
							ChunkSizeMB:    chunkMB,
							RAMBufferMB:    ramMB,
							DriveChunkSize: driveChunkSize,
							RcloneBin:      settings.RcloneBin,
							RcloneFlags:    extraFlags,
							Reencode:       reenc,
							Tracker:        tracker,
							OnNew:          tellHomes(ctx, of, batch, len(batches) == 1, renderer.Say),
							Batch:          togetherAs,
						},
						IfExists:       policy,
						IncludeCovers:  includeCovers,
						IncludeOST:     includeOST,
						OSTFormat:      extras.format.or(settings),
						Catalog:        catEntries,
						NyaaBaseURL:    settings.NyaaBaseURL,
						NyaaStageFirst: stageFirst,
					})
					renderer.Finish(tracker.Snapshot())
				} else {
					if len(batches) == 1 {
						i18n.Fprintf(os.Stderr, "Mapping %d target(s) of the cloud...\n", len(batch))
					}

					files, rerr := client.ResolveTargets(tellingWaits(ctx), batch, func(n int) {
						i18n.Fprintf(os.Stderr, "Items found: %d", n)
					})
					fmt.Fprintln(os.Stderr)
					if rerr != nil {
						return rerr
					}
					if len(files) == 0 {
						i18n.Fprintf(os.Stderr, "Warning: no file in %v (skipped)\n", batch)
						continue
					}

					status := newStatusLine(os.Stderr)
					plan := transfer.BuildPlanWithExtras(ctx, files, transfer.PlanExtrasOptions{
						Client:        client,
						Catalog:       catEntries,
						IncludeCovers: includeCovers,
						IncludeOST:    includeOST,
						OSTFormat:     extras.format.or(settings),
						OnStatus:      status.Set,
						OnMissing:     warnOfOST(status),
					})
					status.Clear()

					finalContainer := paths.ContainerFilename(nonEmpty(cName, b.Container), plan.DefaultContainerName())
					i18n.Fprintf(os.Stderr, "Container: %s | Folder inside: %s/ | %d file(s)\n",
						finalContainer, nonEmpty(plan.CommonDirName, "."), len(plan.Items))

					renderer := NewProgressRenderer(os.Stderr)
					tracker := transfer.NewTracker(finalContainer, renderer.Update)

					res, err = archive.Upload(ctx, client, plan, transfer.StreamOptions{
						RemoteDir:      remoteDir,
						RemoteChosen:   remoteChosen,
						ContainerName:  cName,
						Automatic:      b.Container,
						Flat:           flat,
						Password:       pass,
						Threads:        threads,
						ChunkSizeMB:    chunkMB,
						RAMBufferMB:    ramMB,
						DriveChunkSize: driveChunkSize,
						RcloneBin:      settings.RcloneBin,
						RcloneFlags:    extraFlags,
						Reencode:       reenc,
						Tracker:        tracker,
						OnNew:          tellHomes(ctx, of, batch, len(batches) == 1, renderer.Say),
						Batch:          togetherAs,
					}, policy)
					renderer.Finish(tracker.Snapshot())
				}
				if err != nil {
					return err
				}
				printUpload(res)
				gotReleases(os.Stdout, batch)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&listFile, "list", "l", "", i18n.T("File or name of a download list"))
	cmd.Flags().BoolVar(&perEntry, "per-entry", false, i18n.T("Make a separate .tar.enc container for each anime of the list"))
	cmd.Flags().StringVarP(&containerName, "container", "n", "", i18n.T("Container name (default: the anime's name)"))
	cmd.Flags().StringVarP(&remoteDir, "remote", "r", "", i18n.T("rclone destination (e.g. gdrive:Animes)"))
	extras.register(cmd)
	reencFlags.register(cmd)
	layoutFlags.register(cmd)
	cmd.Flags().IntVarP(&threads, "threads", "t", 0, i18n.T("Parallel HTTP Range connections feeding the RAM buffer"))
	cmd.Flags().IntVar(&chunkMB, "chunk-mb", 0, i18n.T("Size of the HTTP Range block in MiB"))
	cmd.Flags().IntVar(&ramMB, "ram-mb", 0, i18n.T("Limit of the RAM buffer in MiB (zero disk)"))
	cmd.Flags().StringVar(&driveChunkSize, "drive-chunk-size", "", i18n.T("Size of rclone's Google Drive chunk (e.g. 64M)"))
	cmd.Flags().StringArrayVar(&rcloneFlags, "rclone-flag", nil, i18n.T("Extra flag given to rclone rcat (repeatable)"))
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, i18n.T("Ask for the password, whatever env and default have"))
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, i18n.T("Read the password from the first line of stdin"))
	ifExists.register(cmd)
	cmd.Flags().BoolVar(&flat, "flat", false, i18n.T("Send directly to the remote folder, without making Anitsu's subfolder (0-9 / Letra X)"))
	cmd.Flags().BoolVar(&stageFirst, "stage-first", false, i18n.T("For torrents (Nyaa/AnimeTosho): download whole pieces to temp_dir before sending"))
	return cmd
}

// --- Upload local directories/files command ---

func newUploadCmd() *cobra.Command {
	var (
		perEntry       bool
		containerName  string
		remoteDir      string
		driveChunkSize string
		rcloneFlags    []string
		askPassword    bool
		passwordStdin  bool
		ifExists       ifExistsFlags
		flat           bool
		stageFirst     bool
		reencFlags     cliReencodeFlags
		layoutFlags    cliLayoutFlags
	)
	cmd := &cobra.Command{
		Use:   i18n.T("upload <local-paths...>"),
		Short: i18n.T("Pack local folders/files and send them to the remote as .tar.enc (AES-256-CBC with rclone)"),
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			policy, err := ifExists.resolve(cmd)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			settings, _ := config.Load()

			remoteChosen := strings.TrimSpace(remoteDir) != ""
			if !remoteChosen {
				remoteDir = settings.DefaultRemote
			}
			if strings.TrimSpace(remoteDir) == "" {
				return i18n.Error("no remote path was given (use --remote, or set `anicli config set default_remote gdrive:folder`)")
			}

			pass, err := config.ResolvePassword(settings, config.PasswordOptions{
				AskInteractive: askPassword,
				FromStdin:      passwordStdin,
				PromptLabel:    i18n.T("Password of the container (.tar.enc)"),
			})
			if err != nil {
				return err
			}

			if strings.TrimSpace(driveChunkSize) == "" {
				driveChunkSize = settings.DriveChunkSize
			}
			extraFlags := append([]string(nil), settings.RcloneFlags...)
			extraFlags = append(extraFlags, rcloneFlags...)
			reenc := reencFlags.resolve(cmd, settings)

			var batches [][]string
			if perEntry && len(args) > 1 {
				for _, t := range args {
					batches = append(batches, []string{t})
				}
			} else {
				batches = [][]string{args}
			}

			of := homes(cmd.Context())
			for idx, batch := range batches {
				cName := containerName
				if perEntry && len(batches) > 1 {
					cName = ""
				}
				rawTargets := make([]string, 0, len(batch))
				for _, b := range batch {
					pt := paths.ParseTarget(b)
					switch pt.Kind {
					case paths.TargetLocal, paths.TargetDir:
						rawTargets = append(rawTargets, pt.Raw)
					default:
						formatted := paths.FormatLocalTarget(pt.AnitsuPath)
						if formatted != "" && pt.DestOverride != "" {
							formatted += " => " + pt.DestOverride
						}
						if formatted != "" {
							rawTargets = append(rawTargets, formatted)
						}
					}
				}
				rawTargets, lerr := layoutFlags.apply(rawTargets)
				if lerr != nil {
					return lerr
				}
				auto := ""
				if cName == "" {
					auto = automatic(cmd.Context(), rawTargets, settings)
				}
				tgBatch := paths.PartitionAllTargets(rawTargets)
				var res transfer.StreamResult
				if tgBatch.HasCustomLayout() {
					tree := paths.BuildLayoutTree(rawTargets)
					finalContainer := paths.ContainerFilename(nonEmpty(cName, auto), tree.ContainerName)
					i18n.Fprintf(os.Stderr, "Container of your own: %s | %d item(s)\n", finalContainer, len(rawTargets))
					renderer := NewProgressRenderer(os.Stderr)
					tracker := transfer.NewTracker(finalContainer, renderer.Update)
					res, err = archive.StreamMixed(ctx, nil, rawTargets, archive.MixedStreamOptions{
						StreamOptions: transfer.StreamOptions{
							RemoteDir:      remoteDir,
							RemoteChosen:   remoteChosen,
							ContainerName:  cName,
							Automatic:      auto,
							Flat:           flat,
							Password:       pass,
							Threads:        settings.Threads,
							ChunkSizeMB:    settings.ChunkSizeMB,
							RAMBufferMB:    settings.RAMBufferMB,
							DriveChunkSize: driveChunkSize,
							RcloneBin:      settings.RcloneBin,
							RcloneFlags:    extraFlags,
							Reencode:       reenc,
							Tracker:        tracker,
							OnNew:          tellHomes(cmd.Context(), of, rawTargets, len(batches) == 1, renderer.Say),
							Batch:          togetherAs,
						},
						IfExists: policy,
					})
					renderer.Finish(tracker.Snapshot())
				} else {
					plan, perr := transfer.BuildLocalPlan(batch)
					if perr != nil {
						return perr
					}
					finalContainer := paths.ContainerFilename(nonEmpty(cName, auto), plan.DefaultContainerName())
					if len(batches) > 1 {
						i18n.Fprintf(os.Stderr, "\n[%d/%d] Sending: %s (%d file(s))\n", idx+1, len(batches), finalContainer, len(plan.Items))
					} else {
						i18n.Fprintf(os.Stderr, "Container: %s | Folder inside: %s/ | %d file(s)\n",
							finalContainer, nonEmpty(plan.CommonDirName, "."), len(plan.Items))
					}

					renderer := NewProgressRenderer(os.Stderr)
					tracker := transfer.NewTracker(finalContainer, renderer.Update)

					res, err = archive.Upload(ctx, nil, plan, transfer.StreamOptions{
						RemoteDir:      remoteDir,
						RemoteChosen:   remoteChosen,
						ContainerName:  cName,
						Automatic:      auto,
						Flat:           flat,
						Password:       pass,
						Threads:        settings.Threads,
						ChunkSizeMB:    settings.ChunkSizeMB,
						RAMBufferMB:    settings.RAMBufferMB,
						DriveChunkSize: driveChunkSize,
						RcloneBin:      settings.RcloneBin,
						RcloneFlags:    extraFlags,
						Reencode:       reenc,
						Tracker:        tracker,
						OnNew:          tellHomes(cmd.Context(), of, batch, len(batches) == 1, renderer.Say),
						Batch:          togetherAs,
					}, policy)
					renderer.Finish(tracker.Snapshot())
				}
				if err != nil {
					return err
				}
				printUpload(res)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&perEntry, "per-entry", false, i18n.T("Make a separate .tar.enc container for each argument"))
	cmd.Flags().StringVarP(&containerName, "container", "n", "", i18n.T("Container name (default: the anime's name)"))
	cmd.Flags().StringVarP(&remoteDir, "remote", "r", "", i18n.T("rclone destination (e.g. gdrive:Animes)"))
	reencFlags.register(cmd)
	layoutFlags.register(cmd)
	cmd.Flags().StringVar(&driveChunkSize, "drive-chunk-size", "", i18n.T("Size of rclone's Google Drive chunk (e.g. 64M)"))
	cmd.Flags().StringArrayVar(&rcloneFlags, "rclone-flag", nil, i18n.T("Extra flag given to rclone rcat (repeatable)"))
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, i18n.T("Ask for the password"))
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, i18n.T("Read the password from the first line of stdin"))
	ifExists.register(cmd)
	cmd.Flags().BoolVar(&flat, "flat", false, i18n.T("Send directly to the remote folder, without making Anitsu's subfolder (0-9 / Letra X)"))
	cmd.Flags().BoolVar(&stageFirst, "stage-first", false, i18n.T("For torrents (Nyaa/AnimeTosho): download whole pieces to temp_dir before sending"))
	return cmd
}

// --- Covers standalone command ---

func newCoversCmd() *cobra.Command {
	var (
		listFile string
		outDir   string
		refresh  bool
	)
	cmd := &cobra.Command{
		Use:   i18n.T("covers [paths...]"),
		Short: i18n.T("Get only the covers (cover.jpg) for Anitsu, World Cloud, Nyaa/AnimeTosho, local or remote (.tar.enc / rclone)"),
		Long: i18n.T(`Saves the cover of the anime and that of each season.

OST albums without a picture get theirs next to the songs: the one close by, that of
Apple's store, or that of the season or the anime. For what is downloaded already, give
the folder: anicli covers "local:<folder>". Those that got the anime's cover are looked
up again.`),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, _ := config.Load()
			targets, err := collectTargets(args, listFile)
			if err != nil {
				return err
			}
			if outDir == "" {
				outDir = settings.DownloadDir
			}
			entries := loadCombinedCatalogForTargets(ctx, targets, refresh)
			if len(entries) == 0 {
				return i18n.Error("no catalog available to look for covers")
			}
			var client *anitsu.Client
			if slices.ContainsFunc(targets, transfer.IsOST) {
				client = tryOptionalAnitsuClient(ctx)
			}
			progress := newLineProgress(os.Stderr, false)
			saved, err := transfer.DownloadCoversOnly(ctx, client, targets, entries, outDir, func(done, total int, name string) {
				progress(i18n.F("Covers [%d/%d] %s", done, total, name))
			})
			progress("")
			if err != nil {
				return err
			}
			fmt.Println(transfer.CoversSaved(saved, outDir) + ".")
			return nil
		},
	}
	cmd.Flags().StringVarP(&listFile, "list", "l", "", i18n.T("List of remote paths"))
	cmd.Flags().StringVarP(&outDir, "out", "o", "", i18n.T("Local destination folder"))
	cmd.Flags().BoolVar(&refresh, "refresh", false, i18n.T("Fetch the catalog again before getting covers"))
	return cmd
}

// --- Lists management command ---

func newListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: i18n.T("Create, edit and manage download lists in plain text"),
	}

	cmd.AddCommand(
		&cobra.Command{
			Use:   "ls",
			Short: i18n.T("List all the saved lists"),
			RunE: func(cmd *cobra.Command, args []string) error {
				saved, err := lists.ListSaved()
				if err != nil {
					return err
				}
				if len(saved) == 0 {
					i18n.Printf("No list saved in %s.\n", config.ListsDir())
					return nil
				}
				for _, l := range saved {
					i18n.Printf("  %-24s %3d item(s)  %s\n", l.Name, l.Count, l.Modified.Format(i18n.T("Jan 2 15:04")))
				}
				return nil
			},
		},
		&cobra.Command{
			Use:   i18n.T("create <name-or-file> [paths...]"),
			Short: i18n.T("Create or overwrite a download list"),
			Args:  cobra.MinimumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				p, err := lists.Save(args[0], args[1:])
				if err != nil {
					return err
				}
				i18n.Printf("List saved in %s (%d item(s)).\n", p, len(args[1:]))
				return nil
			},
		},
		&cobra.Command{
			Use:   i18n.T("add <name-or-file> <paths...>"),
			Short: i18n.T("Add remote paths to a list"),
			Args:  cobra.MinimumNArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				p, count, err := lists.Add(args[0], args[1:])
				if err != nil {
					return err
				}
				i18n.Printf("List updated: %s (%d item(s) in all).\n", p, count)
				return nil
			},
		},
		&cobra.Command{
			Use:   i18n.T("remove <name-or-file> <paths...>"),
			Short: i18n.T("Remove remote paths from a list"),
			Args:  cobra.MinimumNArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				n, err := lists.Remove(args[0], args[1:])
				if err != nil {
					return err
				}
				i18n.Printf("%d item(s) removed.\n", n)
				return nil
			},
		},
		&cobra.Command{
			Use:   i18n.T("show <name-or-file>"),
			Short: i18n.T("Show what a list has"),
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				items, err := lists.Load(args[0])
				if err != nil {
					return err
				}
				for i, it := range items {
					fmt.Printf("%3d. %s\n", i+1, it)
				}
				return nil
			},
		},
		&cobra.Command{
			Use:   i18n.T("delete <name-or-file>"),
			Short: i18n.T("Delete a saved list"),
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := lists.Delete(args[0]); err != nil {
					return err
				}
				fmt.Println(i18n.T("List deleted."))
				return nil
			},
		},
	)

	var importMerge bool
	impCmd := &cobra.Command{
		Use:   i18n.T("import <source-file> [destination-name]"),
		Short: i18n.T("Import an outside list (.txt/.list) into the saved lists"),
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			destName := ""
			if len(args) > 1 {
				destName = args[1]
			}
			savedPath, count, err := lists.Import(args[0], destName, importMerge)
			if err != nil {
				return err
			}
			i18n.Printf("List imported to %s (%d item(s)).\n", savedPath, count)
			return nil
		},
	}
	impCmd.Flags().BoolVar(&importMerge, "merge", false, i18n.T("Merge with the list that is there instead of overwriting it"))

	expCmd := &cobra.Command{
		Use:   i18n.T("export <name-or-list> <destination-file|->"),
		Short: i18n.T("Export a saved list to a plain text file (or stdout with '-')"),
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[1] == "-" {
				_, err := lists.ExportToWriter(args[0], os.Stdout)
				return err
			}
			written, count, err := lists.Export(args[0], args[1])
			if err != nil {
				return err
			}
			i18n.Printf("List exported to %s (%d item(s)).\n", written, count)
			return nil
		},
	}
	cmd.AddCommand(impCmd, expCmd)
	return cmd
}

// --- Decrypt command ---

func newDecryptCmd() *cobra.Command {
	var (
		outDir        string
		toStdout      bool
		listOnly      bool
		only          []string
		force         bool
		whatFits      bool
		askPassword   bool
		passwordStdin bool
	)
	cmd := &cobra.Command{
		Use:   i18n.T("decrypt <file.tar.enc | ->"),
		Short: i18n.T("Decrypt, look into (--list) or extract a .tar.enc container, all of it or a part (--only)"),
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, _ := config.Load()

			inputPath := args[0]
			if inputPath == "-" && passwordStdin {
				return i18n.Error("`--password-stdin` can't be used with input `-` (stdin); use ANICLI_PASSWORD or the default password")
			}
			if inputPath == "-" && (listOnly || len(only) > 0) {
				return i18n.Error("`--list` and `--only` need a local or remote file (not `-` stdin)")
			}

			pass, err := config.ResolvePassword(settings, config.PasswordOptions{
				AskInteractive: askPassword,
				FromStdin:      passwordStdin,
				PromptLabel:    i18n.T("Password to decrypt"),
			})
			if err != nil {
				return err
			}

			if listOnly {
				idx, err := archive.Peek(ctx, inputPath, archive.PeekOptions{
					Password:    pass,
					RcloneBin:   settings.RcloneBin,
					RcloneFlags: settings.RcloneFlags,
				})
				if err != nil {
					return err
				}
				entries := idx.Entries
				if len(only) > 0 {
					entries = archive.FilterEntries(entries, only)
				}
				var files int
				var totalBytes int64
				for _, e := range entries {
					if e.IsDir {
						continue
					}
					files++
					totalBytes += e.Size
					fmt.Printf("  %10s  %s\n", transfer.FormatBytes(e.Size), e.Path)
				}
				i18n.Printf("Total: %d file(s), %s (container %s)\n", files, transfer.FormatBytes(totalBytes), transfer.FormatBytes(idx.TotalCipherSize()))
				for _, w := range idx.Warnings {
					fmt.Fprintln(os.Stderr, i18n.F("Warning: %s", w))
				}
				return nil
			}

			inParts := false // a container with files added later
			if _, serr := os.Stat(inputPath); serr == nil && !toStdout {
				parts, err := archive.ContainerParts(ctx, inputPath, settings.RcloneBin, settings.RcloneFlags)
				if err != nil {
					return err
				}
				inParts = len(parts) > 0
			}
			if outDir == "" {
				outDir = "."
			}
			// What fits, or whether all does once it replaces what is there,
			// takes knowing the files.
			tight := false
			if info, serr := os.Stat(inputPath); serr == nil && !toStdout {
				tight = whatFits || !transfer.RoomAt(outDir).Fits(info.Size())
			}
			if len(only) > 0 || inParts || tight {
				pr := NewProgressRenderer(os.Stderr)
				tracker := transfer.NewTracker(filepath.Base(inputPath), pr.Update)
				res, err := archive.Restore(ctx, inputPath, archive.RestoreOptions{
					DestDir:     outDir,
					Password:    pass,
					SelectPaths: only,
					Force:       force || len(only) == 0 && !whatFits,
					RcloneBin:   settings.RcloneBin,
					RcloneFlags: settings.RcloneFlags,
					Tracker:     tracker,
					WhatFits:    whatFits,
				})
				snap := tracker.Snapshot()
				pr.Finish(snap)
				if err != nil {
					return hintWhatFits(err, whatFits)
				}
				kind := i18n.T("Partial extraction done")
				if len(only) == 0 {
					kind = i18n.T("Extraction done")
				}
				i18n.Printf("%s: %d file(s) (%s in %s • average %s) in %s.\n",
					kind,
					res.Files,
					transfer.FormatBytes(res.Bytes),
					transfer.FormatElapsed(res.Duration),
					transfer.FormatSpeed(snap.AvgSpeedBPS),
					res.DestDir,
				)
				return nil
			}

			var src io.Reader
			if inputPath == "-" {
				src = os.Stdin
			} else {
				f, err := os.Open(inputPath)
				if err != nil {
					return err
				}
				defer f.Close()
				src = f
			}

			if toStdout {
				n, err := crypto.DecryptStream(ctx, src, os.Stdout, pass)
				if err != nil {
					return err
				}
				i18n.Fprintf(os.Stderr, "Decrypted %s to stdout.\n", transfer.FormatBytes(n))
				return nil
			}

			stats, err := crypto.DecryptAndExtractTar(ctx, src, pass, outDir, func(name string, size int64) {
				i18n.Fprintf(os.Stderr, "  extracted: %s (%s)\n", name, transfer.FormatBytes(size))
			})
			if err != nil {
				return err
			}
			absOut, _ := filepath.Abs(outDir)
			i18n.Printf("Extraction done: %d file(s), %s in %s.\n", stats.Files, transfer.FormatBytes(stats.Bytes), absOut)
			return nil
		},
	}
	cmd.Flags().StringVarP(&outDir, "out", "o", ".", i18n.T("Output directory for the tar's files"))
	cmd.Flags().BoolVar(&toStdout, "to-stdout", false, i18n.T("Write the decrypted tar stream straight to stdout"))
	cmd.Flags().BoolVarP(&listOnly, "list", "l", false, i18n.T("List what the .tar.enc has without extracting it (random access)"))
	cmd.Flags().StringArrayVar(&only, "only", nil, i18n.T("Extract/filter only certain paths, folders or globs (repeatable)"))
	cmd.Flags().BoolVar(&force, "force", false, i18n.T("Overwrite files that exist already (with --only)"))
	cmd.Flags().BoolVar(&whatFits, "what-fits", false, i18n.T(whatFitsUsage))
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, i18n.T("Ask for the password"))
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, i18n.T("Read the password from the first line of stdin"))
	return cmd
}

// --- Config command ---

func newConfigCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: i18n.T("Show and change settings, the default remote and the default password"),
	}

	cmd.AddCommand(
		&cobra.Command{
			Use:   "path",
			Short: i18n.T("Show where the settings and data files are"),
			Run: func(cmd *cobra.Command, args []string) {
				i18n.Printf("Settings: %s\n", config.SettingsPath())
				i18n.Printf("Session:  %s\n", config.SessionPath())
				i18n.Printf("Lists:    %s\n", config.ListsDir())
				i18n.Printf("Cache:    %s\n", config.CacheDir())
			},
		},
		&cobra.Command{
			Use:   "show",
			Short: i18n.T("Show all the current settings"),
			RunE: func(cmd *cobra.Command, args []string) error {
				s, err := config.Load()
				if err != nil {
					return err
				}
				passMask := i18n.T("(not set)##feminine")
				if s.DefaultPassword != "" {
					passMask = i18n.T("******** (saved in 0600)")
				}
				fmt.Printf("download_dir     = %s\n", s.DownloadDir)
				fmt.Printf("temp_dir         = %s\n", nonEmpty(s.TempDir, i18n.T("(automatic — largest disk)")))
				fmt.Printf("temp_remote      = %s\n", nonEmpty(s.TempRemote, i18n.T("(off)")))
				fmt.Printf("mux_tag          = %s\n", nonEmpty(s.MuxTag, i18n.T("(no tag)")))
				fmt.Printf("default_remote   = %s\n", nonEmpty(s.DefaultRemote, i18n.T("(not set)")))
				fmt.Printf("extra_remotes    = %s\n", nonEmpty(strings.Join(s.ExtraRemotes, ", "), i18n.T("(none — see `anicli remotes`)")))
				fmt.Printf("google_client    = %s\n", nonEmpty(gdrive.Client{ID: s.GoogleClientID}.Short(), i18n.T("(none — see `anicli remotes create --help`)")))
				syncDisplay := s.SyncRemote
				if syncDisplay == "" && s.DefaultRemote != "" {
					syncDisplay = transfer.JoinRclonePath(s.DefaultRemote, ".anicli") + " (auto)"
				}
				fmt.Printf("sync_remote      = %s\n", nonEmpty(syncDisplay, i18n.T("(not set)")))
				fmt.Printf("second_copy      = %s\n", nonEmpty(s.SecondCopy, i18n.T("(none — see `anicli backup copy --help`)")))
				fmt.Printf("default_password = %s\n", passMask)
				fmt.Printf("include_covers    = %v\n", s.IncludeCovers)
				fmt.Printf("show_covers       = %v\n", s.ShowCovers)
				fmt.Printf("player_first      = %v\n", s.PlayerFirst)
				fmt.Printf("song_covers       = %v\n", s.SongCovers)
				lang, _ := i18n.Parse(s.Language)
				fmt.Printf("language          = %s\n", lang)
				fmt.Printf("sound             = %v\n", s.Sound)
				fmt.Printf("auto_sync         = %v\n", s.AutoSync)
				fmt.Printf("release_checks    = %v\n", s.ReleaseChecks)
				fmt.Printf("cover_half_blocks = %v\n", s.CoverHalfBlocks)
				coverGraphics, _ := config.NormalizeCoverGraphics(s.CoverGraphics)
				fmt.Printf("cover_graphics    = %s\n", coverGraphics)
				fmt.Printf("include_ost       = %v\n", s.IncludeOST)
				fmt.Printf("ost_format        = %s\n", nonEmpty(s.OSTFormat, config.OSTFormats[0]))
				fmt.Printf("ffmpeg_reencode        = %v\n", s.FFmpegReencode)
				fmt.Printf("ffmpeg_http_input      = %v\n", s.FFmpegHTTPInput)
				fmt.Printf("ffmpeg_skip_same_codec = %v\n", s.FFmpegSkipSameCodec)
				fmt.Printf("ffmpeg_skip_codecs     = %s\n", nonEmpty(config.FormatSkipCodecs(s.FFmpegSkipCodecs), i18n.T("(none)")))
				fmt.Printf("ffmpeg_bin             = %s\n", s.FFmpegBin)
				fmt.Printf("ffmpeg_codec      = %s\n", s.FFmpegCodec)
				fmt.Printf("ffmpeg_crf        = %d\n", s.FFmpegCRF)
				fmt.Printf("ffmpeg_preset     = %s\n", s.FFmpegPreset)
				fmt.Printf("ffmpeg_threads    = %d\n", s.FFmpegThreads)
				fmt.Printf("ffmpeg_audio      = %s\n", s.FFmpegAudio)
				fmt.Printf("ffmpeg_extra_args = %s\n", s.FFmpegExtraArgs)
				fmt.Printf("threads          = %d\n", s.Threads)
				fmt.Printf("concurrency      = %d\n", s.Concurrency)
				fmt.Printf("chunk_size_mb    = %d\n", s.ChunkSizeMB)
				fmt.Printf("ram_buffer_mb    = %d\n", s.RAMBufferMB)
				fmt.Printf("drive_chunk_size = %s\n", s.DriveChunkSize)
				fmt.Printf("rclone_bin       = %s\n", s.RcloneBin)
				fmt.Printf("rclone_flags     = %s\n", strings.Join(s.RcloneFlags, " "))
				fmt.Printf("base_url           = %s\n", s.BaseURL)
				fmt.Printf("nyaa_base_url      = %s\n", s.NyaaBaseURL)
				fmt.Printf("nyaa_category      = %s\n", s.NyaaCategory)
				fmt.Printf("nyaa_filter        = %s\n", s.NyaaFilter)
				fmt.Printf("torrent_seed_ratio = %.2f\n", s.TorrentSeedRatio)
				malIDMask := i18n.T("(not set)")
				if s.EffectiveMALClientID() != "" {
					malIDMask = i18n.T("set##done")
				}
				fmt.Printf("mal_client_id    = %s\n", malIDMask)
				fmt.Printf("mal_redirect_uri = %s\n", s.MALRedirectURI)
				fmt.Printf("player_cmd       = %s\n", nonEmpty(s.PlayerCmd, "auto"))
				fmt.Printf("player_bind      = %s\n", nonEmpty(s.PlayerBind, i18n.T("(only this device)")))
				playerPort := i18n.T("(random)")
				if s.PlayerPort > 0 {
					playerPort = strconv.Itoa(s.PlayerPort)
				}
				fmt.Printf("player_port      = %s\n", playerPort)
				fmt.Printf("player_share_ip  = %s\n", nonEmpty(player.ShareAddr{IP: s.PlayerShareIP, Iface: s.PlayerShareIface}.String(), i18n.T("auto (default route)")))
				libPort := library.DefaultPort
				if s.LibraryPort > 0 {
					libPort = s.LibraryPort
				}
				fmt.Printf("library_enabled  = %v\n", s.LibraryEnabled)
				fmt.Printf("library_port     = %d\n", libPort)
				fmt.Printf("library_password = %s\n", nonEmpty(s.LibraryPassword, i18n.T("(made when the library is turned on)")))
				return nil
			},
		},
		&cobra.Command{
			Use:   i18n.T("set <key> <value>"),
			Short: i18n.T("Change a setting (e.g. default_remote gdrive:Animes)"),
			Args:  cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				s, err := config.Load()
				if err != nil {
					return err
				}
				key := strings.ToLower(strings.TrimSpace(args[0]))
				val := args[1]
				switch key {
				case "download_dir":
					s.DownloadDir = val
				case "temp_dir":
					s.TempDir = val
				case "temp_remote":
					s.TempRemote = val
				case "mux_tag":
					s.MuxTag = val
				case "default_remote", "remote":
					s.EditDefaultRemote(val)
				case "extra_remotes":
					s.ExtraRemotes = nil
					for r := range strings.SplitSeq(val, ",") {
						if r = strings.TrimSpace(r); r == "" {
							continue
						}
						if err := s.AddRemote(r); err != nil {
							return err
						}
					}
				case "google_client":
					var c gdrive.Client
					if strings.TrimSpace(val) != "" {
						if c, err = gdrive.ReadClient(val); err != nil {
							return err
						}
					}
					s.GoogleClientID, s.GoogleClientSecret = c.ID, c.Secret
				case "sync_remote", "sync_dir":
					s.SyncRemote = val
				case "second_copy":
					if err := s.SetSecondCopy(val); err != nil {
						return err
					}
					for _, note := range []string{s.SecondCopyNote(), archive.SecondNote(s.SecondCopy)} {
						if note != "" {
							i18n.Fprintf(cmd.ErrOrStderr(), "Warning: %s\n", note)
						}
					}
				case "default_password", "password":
					s.DefaultPassword = val
				case "include_covers", "covers":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return i18n.Errorf("invalid boolean value: %w", err)
					}
					s.IncludeCovers = b
				case "show_covers":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return i18n.Errorf("invalid boolean value: %w", err)
					}
					s.ShowCovers = b
				case "player_first":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return i18n.Errorf("invalid boolean value: %w", err)
					}
					s.PlayerFirst = b
				case "song_covers":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return i18n.Errorf("invalid boolean value: %w", err)
					}
					s.SongCovers = b
				case "language":
					lang, ok := i18n.Parse(val)
					if !ok {
						return i18n.Errorf("unknown language %q (use %s)", val, strings.Join(i18n.Langs, ", "))
					}
					s.Language = lang
					i18n.Use(lang)
				case "sound":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return i18n.Errorf("invalid boolean value: %w", err)
					}
					s.Sound = b
				case "auto_sync":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return i18n.Errorf("invalid boolean value: %w", err)
					}
					s.AutoSync = b
				case "release_checks":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return i18n.Errorf("invalid boolean value: %w", err)
					}
					s.ReleaseChecks = b
				case "cover_half_blocks":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return i18n.Errorf("invalid boolean value: %w", err)
					}
					s.CoverHalfBlocks = b
				case "cover_graphics":
					mode, ok := config.NormalizeCoverGraphics(val)
					if !ok {
						return fmt.Errorf("cover_graphics: use %s", strings.Join(config.CoverGraphicsModes, ", "))
					}
					if mode == "auto" {
						mode = ""
					}
					s.CoverGraphics = mode
				case "include_ost", "ost":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return i18n.Errorf("invalid boolean value: %w", err)
					}
					s.IncludeOST = b
				case "ost_format":
					format, ok := config.ParseOSTFormat(val)
					if !ok {
						return fmt.Errorf("ost_format: %w", badOSTFormat())
					}
					s.OSTFormat = format
				case "ffmpeg_reencode", "reencode":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return i18n.Errorf("invalid boolean value: %w", err)
					}
					s.FFmpegReencode = b
				case "ffmpeg_http_input", "http_input":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return i18n.Errorf("invalid boolean value: %w", err)
					}
					s.FFmpegHTTPInput = b
				case "ffmpeg_skip_same_codec", "skip_same_codec":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return i18n.Errorf("invalid boolean value: %w", err)
					}
					s.FFmpegSkipSameCodec = b
				case "ffmpeg_skip_codecs", "skip_codecs", "ffmpeg_skip_codec":
					s.FFmpegSkipCodecs = config.ParseSkipCodecs(val)
				case "ffmpeg_bin":
					s.FFmpegBin = val
				case "ffmpeg_codec", "vcodec":
					s.FFmpegCodec = val
				case "ffmpeg_crf", "crf":
					n, err := strconv.Atoi(val)
					if err != nil {
						return err
					}
					s.FFmpegCRF = n
				case "ffmpeg_preset", "preset":
					s.FFmpegPreset = val
				case "ffmpeg_threads":
					n, err := strconv.Atoi(val)
					if err != nil {
						return err
					}
					s.FFmpegThreads = n
				case "ffmpeg_audio", "acodec":
					s.FFmpegAudio = val
				case "ffmpeg_extra_args", "ffmpeg_args":
					s.FFmpegExtraArgs = val
				case "threads":
					n, err := strconv.Atoi(val)
					if err != nil {
						return err
					}
					s.Threads = n
				case "concurrency":
					n, err := strconv.Atoi(val)
					if err != nil {
						return err
					}
					s.Concurrency = n
				case "chunk_size_mb":
					n, err := strconv.Atoi(val)
					if err != nil {
						return err
					}
					s.ChunkSizeMB = n
				case "ram_buffer_mb":
					n, err := strconv.Atoi(val)
					if err != nil {
						return err
					}
					s.RAMBufferMB = n
				case "drive_chunk_size":
					s.DriveChunkSize = val
				case "rclone_bin":
					s.RcloneBin = val
				case "rclone_flags":
					if strings.TrimSpace(val) == "" {
						s.RcloneFlags = nil
					} else {
						s.RcloneFlags = strings.Fields(val)
					}
				case "base_url":
					s.BaseURL = val
				case "nyaa_base_url", "nyaa_url":
					s.NyaaBaseURL = val
				case "nyaa_category":
					s.NyaaCategory = val
				case "nyaa_filter":
					s.NyaaFilter = val
				case "torrent_seed_ratio", "seed_ratio":
					f, err := strconv.ParseFloat(val, 64)
					if err != nil {
						return i18n.Errorf("invalid number: %w", err)
					}
					s.TorrentSeedRatio = f
				case "mal_client_id":
					s.MALClientID = val
				case "mal_client_secret":
					s.MALClientSecret = val
				case "mal_redirect_uri":
					s.MALRedirectURI = val
				case "player_cmd", "player":
					s.PlayerCmd = val
				case "player_bind", "bind":
					s.PlayerBind = val
				case "player_port":
					n, err := strconv.Atoi(strings.TrimSpace(val))
					if err != nil || n < 0 || n > 65535 {
						return i18n.Errorf("invalid port %q (0 = random, 1–65535)", val)
					}
					s.PlayerPort = n
				case "library_enabled", "library":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return i18n.Errorf("invalid boolean value: %w", err)
					}
					s.LibraryEnabled = b
				case "library_port":
					n, err := strconv.Atoi(strings.TrimSpace(val))
					if err != nil || n < 0 || n > 65535 {
						return i18n.Errorf("invalid port %q (0 = %d, 1–65535)", val, library.DefaultPort)
					}
					s.LibraryPort = n
				case "library_password":
					if v := strings.TrimSpace(val); v != "" {
						if err := library.CheckPassword(v); err != nil {
							return fmt.Errorf("library_password: %w", err)
						}
					}
					s.LibraryPassword = val
				case "player_share_ip", "share_ip", "ip":
					v := strings.TrimSpace(val)
					if v == "" || strings.EqualFold(v, "auto") {
						s.PlayerShareIP, s.PlayerShareIface = "", ""
						break
					}
					addrs := player.LANAddrs()
					ip, err := resolveShareIP(v, addrs)
					if err != nil {
						return i18n.Errorf("player_share_ip: use auto, an IP or an active interface (%s)", shareAddrList(addrs))
					}
					s.PlayerShareIP, s.PlayerShareIface = ip, ""
					if i := player.ShareAddrIndex(addrs, ip, ""); i >= 0 {
						s.PlayerShareIface = addrs[i].Iface // keeps the choice when DHCP changes the address
					}
				default:
					return i18n.Errorf("unknown key %q (use `anicli config show` to see the keys)", key)
				}
				if err := config.Save(s); err != nil {
					return err
				}
				i18n.Printf("Setting `%s` updated.\n", key)
				return nil
			},
		},
		newSetPasswordCmd(),
		newConfigResetCmd(),
		&cobra.Command{
			Use:   "clear-password",
			Short: i18n.T("Remove the default password saved in the settings"),
			RunE: func(cmd *cobra.Command, args []string) error {
				s, err := config.Load()
				if err != nil {
					return err
				}
				s.DefaultPassword = ""
				if err := config.Save(s); err != nil {
					return err
				}
				fmt.Println(i18n.T("Default password removed."))
				return nil
			},
		},
	)
	return cmd
}

func newConfigResetCmd() *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:   "reset",
		Short: i18n.T("Put the performance settings (or all, with --all) back to their recommended defaults"),
		RunE: func(cmd *cobra.Command, args []string) error {
			def := config.DefaultSettings()
			if all {
				if err := os.Remove(config.SettingsPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				if err := config.Save(def); err != nil {
					return err
				}
				fmt.Println(i18n.T("All settings are back to their defaults."))
			} else {
				s, err := config.Load()
				if err != nil {
					return err
				}
				s.Threads = def.Threads
				s.Concurrency = def.Concurrency
				s.ChunkSizeMB = def.ChunkSizeMB
				s.RAMBufferMB = def.RAMBufferMB
				s.DriveChunkSize = def.DriveChunkSize
				if err := config.Save(s); err != nil {
					return err
				}
				fmt.Println(i18n.T("Speed settings are back to their defaults (account/remote/password were kept):"))
			}
			fmt.Printf("  threads          = %d\n", def.Threads)
			fmt.Printf("  concurrency      = %d\n", def.Concurrency)
			fmt.Printf("  chunk_size_mb    = %d\n", def.ChunkSizeMB)
			fmt.Printf("  ram_buffer_mb    = %d\n", def.RAMBufferMB)
			fmt.Printf("  drive_chunk_size = %s\n", def.DriveChunkSize)
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, i18n.T("Put all settings back (remote, folder and default password included)"))
	return cmd
}

func newSetPasswordCmd() *cobra.Command {
	var fromStdin bool
	cmd := &cobra.Command{
		Use:   "set-password",
		Short: i18n.T("Set the default encryption password (saved in a 0600 file)"),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := config.Load()
			if err != nil {
				return err
			}
			var pass string
			if fromStdin {
				pass, err = config.ResolvePassword(s, config.PasswordOptions{FromStdin: true})
			} else {
				pass, err = config.PromptPassword(i18n.T("New default password"), true, os.Stderr)
			}
			if err != nil {
				return err
			}
			s.DefaultPassword = pass
			if err := config.Save(s); err != nil {
				return err
			}
			i18n.Printf("Default password saved (0600) in %s.\n", config.SettingsPath())
			return nil
		},
	}
	cmd.Flags().BoolVar(&fromStdin, "stdin", false, i18n.T("Read the new password from stdin"))
	return cmd
}

// --- Bench command ---

func newBenchCmd() *cobra.Command {
	var (
		sizeMB      int
		live        bool
		skipOffline bool
		liveMB      int
		uploadMB    int
		liveFile    string
		remoteDir   string
		applyBest   bool
	)
	cmd := &cobra.Command{
		Use:   "bench",
		Short: i18n.T("Run speed benchmarks (offline, synthetic + optionally --live on Anitsu/GDrive)"),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, _ := config.Load()

			if !skipOffline || !live {
				i18n.Printf("=== Offline benchmark (%d MiB, synthetic) ===\n", sizeMB)
				off, err := bench.RunOffline(ctx, sizeMB, settings.RcloneBin, func(step string) {
					fmt.Fprintf(os.Stderr, "› %s\n", step)
				})
				if err != nil {
					return err
				}
				printMeasurements(i18n.T("OpenSSL AES-256-CBC encryption"), off.CryptoResults)
				printMeasurements(i18n.T("Local parallel download (WriteAt)"), off.DownloadResults)
				printMeasurements(i18n.T("Zero-disk stream (RAM ring -> tar -> AES)"), off.StreamResults)
				if off.RcloneResult != nil {
					printMeasurements(i18n.T("Whole pipeline with rclone rcat (local)"), []bench.Measurement{*off.RcloneResult})
				}
				i18n.Printf("\nOffline suggestion: threads=%d | ram_buffer_mb=%d\n", off.BestThreads, off.BestRAMMB)
			}

			if !live {
				return nil
			}

			effUploadMB := uploadMB
			if effUploadMB <= 0 {
				effUploadMB = liveMB
			}
			i18n.Printf("\n=== Live benchmark (Download %d MiB / Upload %d MiB) ===\n", liveMB, effUploadMB)
			var client *anitsu.Client
			if liveFile != "" {
				c, _, cerr := requireClient(ctx)
				if cerr != nil {
					i18n.Fprintf(os.Stderr, "Warning (Anitsu live left out): %v\n", cerr)
				} else {
					client = c
				}
			}
			if remoteDir == "" {
				remoteDir = settings.DefaultRemote
			}
			if client == nil && remoteDir == "" {
				return i18n.Error("for `--live`, give `--file <anitsu_remote_path>` and/or `--remote <gdrive:folder>` (or set default_remote)")
			}

			liveRep, err := bench.RunLive(ctx, bench.LiveOptions{
				Client:      client,
				RemoteFile:  liveFile,
				RemoteDir:   remoteDir,
				RcloneBin:   settings.RcloneBin,
				RcloneFlags: settings.RcloneFlags,
				DownloadMB:  liveMB,
				UploadMB:    effUploadMB,
				ChunkSizeMB: settings.ChunkSizeMB,
				OnStep: func(step string) {
					fmt.Fprintf(os.Stderr, "› %s\n", step)
				},
			})
			if err != nil {
				return err
			}
			if len(liveRep.AnitsuResults) > 0 {
				printMeasurements(fmt.Sprintf("Anitsu Download Live (%d MiB)", liveRep.DownloadMB), liveRep.AnitsuResults)
			}
			if len(liveRep.RcloneDriveResults) > 0 {
				printMeasurements(fmt.Sprintf("rclone Upload Live (%d MiB)", liveRep.UploadMB), liveRep.RcloneDriveResults)
			}
			if liveRep.RecommendedThreads > 0 || liveRep.RecommendedChunk != "" {
				recThreads := settings.Threads
				if liveRep.RecommendedThreads > 0 {
					recThreads = liveRep.RecommendedThreads
				}
				recChunk := nonEmpty(liveRep.RecommendedChunk, settings.DriveChunkSize)
				i18n.Printf("\nLive suggestion: threads=%d | drive_chunk_size=%s\n", recThreads, recChunk)
				if applyBest {
					oldThreads := settings.Threads
					oldChunk := settings.DriveChunkSize
					settings.Threads = recThreads
					settings.DriveChunkSize = recChunk
					if err := config.Save(settings); err != nil {
						return err
					}
					i18n.Printf("Applied: threads %d -> %d | drive_chunk_size %s -> %s\n", oldThreads, settings.Threads, oldChunk, settings.DriveChunkSize)
					fmt.Println(i18n.T("(Use `anicli config reset` to go back to the defaults.)"))
				}
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&sizeMB, "size-mb", 32, i18n.T("Size in MiB of the offline benchmark"))
	cmd.Flags().BoolVar(&live, "live", false, i18n.T("Also run real tests on Anitsu and/or Google Drive"))
	cmd.Flags().BoolVar(&skipOffline, "skip-offline", false, i18n.T("Leave the offline benchmark out when running `--live`"))
	cmd.Flags().IntVar(&liveMB, "live-mb", 64, i18n.T("Size in MiB of the sample for live downloads/uploads (use 128+ to test larger chunks)"))
	cmd.Flags().IntVar(&uploadMB, "upload-mb", 0, i18n.T("Size in MiB of the sample just for the rclone upload test (default: --live-mb)"))
	cmd.Flags().StringVar(&liveFile, "file", "", i18n.T("Remote file on Anitsu to test download threads with"))
	cmd.Flags().StringVar(&remoteDir, "remote", "", i18n.T("rclone remote to test --drive-chunk-size with (its temporary file is deleted after the test)"))
	cmd.Flags().BoolVar(&applyBest, "apply", false, i18n.T("Save the suggested values in the settings"))
	return cmd
}

func printMeasurements(title string, list []bench.Measurement) {
	if len(list) == 0 {
		return
	}
	fmt.Printf("\n[%s]\n", title)
	for _, m := range list {
		fmt.Printf("  %-36s %8.1f MiB/s  (%s)\n", m.Name, m.MBPerSec, m.Duration.Round(time.Millisecond))
	}
}

func collectTargets(args []string, listFile string) ([]string, error) {
	var targets []string
	if strings.TrimSpace(listFile) != "" {
		items, err := lists.Load(listFile)
		if err != nil {
			return nil, err
		}
		targets = append(targets, items...)
	}
	for _, a := range args {
		if strings.TrimSpace(a) != "" {
			targets = append(targets, a)
		}
	}
	if len(targets) == 0 {
		return nil, i18n.Error("give at least one remote path, or use `--list <list>`")
	}
	return targets, nil
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
