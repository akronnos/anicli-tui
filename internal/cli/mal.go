package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/auth"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/lists"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

func requireMALClient() (*mal.Client, config.Settings, error) {
	settings, err := config.Load()
	if err != nil {
		return nil, settings, err
	}
	tok, err := mal.LoadToken()
	if err != nil {
		return nil, settings, err
	}
	client := mal.NewClient(settings.EffectiveMALClientID(), settings.EffectiveMALClientSecret(), tok, true)
	return client, settings, nil
}

func newMALCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mal",
		Short: i18n.T("MyAnimeList account (OAuth2, list, matching with Anitsu, download/stream and editing)"),
	}
	cmd.AddCommand(
		newMALLoginCmd(),
		newMALLogoutCmd(),
		newMALStatusCmd(),
		newMALListCmd(),
		newMALExportCmd(),
		newMALDownloadCmd(),
		newMALStreamCmd(),
		newMALUpdateCmd(),
		newMALDeleteCmd(),
	)
	return cmd
}

func newMALLoginCmd() *cobra.Command {
	var (
		clientID     string
		clientSecret string
		redirectURI  string
		noBrowser    bool
	)
	cmd := &cobra.Command{
		Use:   "login",
		Short: i18n.T("Connect your MyAnimeList account with OAuth2 PKCE (by hand in Termux/SSH)"),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, err := config.Load()
			if err != nil {
				return err
			}

			if strings.TrimSpace(clientID) == "" {
				clientID = settings.EffectiveMALClientID()
			}
			if strings.TrimSpace(clientSecret) == "" {
				clientSecret = settings.EffectiveMALClientSecret()
			}
			if strings.TrimSpace(redirectURI) == "" {
				redirectURI = settings.MALRedirectURI
			}
			if strings.TrimSpace(redirectURI) == "" {
				redirectURI = config.DefaultMALRedirect
			}

			if strings.TrimSpace(clientID) == "" {
				fmt.Println(i18n.T("To connect your MyAnimeList account, create a free Client ID:"))
				fmt.Println(i18n.T("  1. Open: https://myanimelist.net/apiconfig"))
				fmt.Println(i18n.T("  2. Click 'Create ID' (App Type: other)"))
				fmt.Printf("  3. App Redirect URL: %s\n\n", redirectURI)
				fmt.Print(i18n.T("Paste your MAL Client ID (or set ANICLI_MAL_CLIENT_ID): "))
				sc := bufio.NewScanner(os.Stdin)
				if sc.Scan() {
					clientID = strings.TrimSpace(sc.Text())
				}
				if clientID == "" {
					return mal.ErrNoClient
				}
			}

			settings.MALClientID = strings.TrimSpace(clientID)
			if strings.TrimSpace(clientSecret) != "" {
				settings.MALClientSecret = strings.TrimSpace(clientSecret)
			}
			settings.MALRedirectURI = strings.TrimSpace(redirectURI)
			if err := config.Save(settings); err != nil {
				return err
			}

			verifier, state, err := mal.GeneratePKCE()
			if err != nil {
				return err
			}
			authURL := mal.AuthorizeURL(mal.DefaultOAuthBase, clientID, redirectURI, verifier, state)

			cb, cbErr := mal.StartCallbackServer(redirectURI, state)
			if cb != nil {
				defer cb.Close()
			}

			fmt.Println(i18n.T("\nOpen the URL below to authorise your MyAnimeList account:"))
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
				fmt.Println(i18n.T("Once you authorised it in the browser, paste the return URL or the code here:"))
			} else {
				i18n.Printf("Waiting for the return at %s ...\n", redirectURI)
				fmt.Println(i18n.T("(Over SSH/Termux/headless, paste the final URL or the `code` and press Enter)"))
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

			timeout := time.NewTimer(mal.LoginTimeout)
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
					return mal.ErrTimeout
				case err := <-cbErrCh:
					return err
				case c := <-cbCodeCh:
					code = c
				case raw := <-manualCh:
					extracted, gotState, err := mal.ExtractCodeFromInput(raw)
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
					if gotState != "" && gotState != state {
						fmt.Fprintln(os.Stderr, i18n.T("Warning: the state parameter isn't the expected one; going on with the given code."))
					}
					code = extracted
				}
			}

			fmt.Println(i18n.T("Trading the code for a MAL token..."))
			tok, err := mal.ExchangeCode(ctx, mal.DefaultOAuthBase, clientID, clientSecret, redirectURI, code, verifier)
			if err != nil {
				return err
			}
			mc := mal.NewClient(clientID, clientSecret, tok, true)
			if prof, perr := mc.GetMe(ctx); perr == nil {
				tok.Username = prof.Name
				tok.UserID = prof.ID
			}
			if err := mal.SaveToken(tok); err != nil {
				return err
			}
			i18n.Printf("MyAnimeList connected! User: @%s\n", nonEmpty(tok.Username, "MAL"))
			return nil
		},
	}
	cmd.Flags().StringVar(&clientID, "client-id", "", i18n.T("MAL API v2 Client ID (saved in the settings, 0600)"))
	cmd.Flags().StringVar(&clientSecret, "client-secret", "", i18n.T("MAL Client Secret (optional; only for App Type Web)"))
	cmd.Flags().StringVar(&redirectURI, "redirect-uri", "", i18n.T("Redirect URL registered on MAL (default: http://localhost:3001/mal/callback)"))
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, i18n.T("Don't try to open the browser"))
	return cmd
}

func newMALLogoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: i18n.T("Disconnect the MyAnimeList account saved on this device"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := mal.ClearToken(); err != nil {
				return err
			}
			fmt.Println(i18n.T("MyAnimeList session removed."))
			return nil
		},
	}
}

func newMALStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: i18n.T("Show the connected MyAnimeList profile and statistics of your list"),
		RunE: func(cmd *cobra.Command, args []string) error {
			mc, settings, err := requireMALClient()
			if err != nil {
				i18n.Printf("MyAnimeList: not connected (%v)\n", err)
				if cid := settings.EffectiveMALClientID(); cid != "" {
					fmt.Println(i18n.T("Client ID:   set"))
				} else {
					fmt.Println(i18n.T("Client ID:   not set (create one for free at https://myanimelist.net/apiconfig)"))
				}
				return nil
			}
			prof, err := mc.GetMe(cmd.Context())
			if err != nil {
				return err
			}
			tok := mc.CurrentToken()
			expStr := i18n.T("unknown##expiry")
			if tok.ExpiresAt > 0 {
				expStr = time.Unix(tok.ExpiresAt, 0).Local().Format(i18n.T("2006-01-02 15:04"))
			}
			st := prof.Statistics
			fmt.Printf("MyAnimeList:  @%s (ID %d)\n", prof.Name, prof.ID)
			i18n.Printf("Token expires: %s (renewed by itself)\n", expStr)
			i18n.Printf("Total anime: %d (Mean score: %.2f • %d episodes)\n", st.NumItems, st.MeanScore, st.NumEpisodes)
			i18n.Printf("  Watching: %d  |  Plan to Watch: %d  |  Completed: %d  |  On Hold: %d  |  Dropped: %d\n",
				st.NumItemsWatching, st.NumItemsPlanToWatch, st.NumItemsCompleted, st.NumItemsOnHold, st.NumItemsDropped)
			return nil
		},
	}
}

func anitsuCloudListFunc(client *anitsu.Client) catalog.CloudListFunc {
	if client == nil {
		return nil
	}
	return func(ctx context.Context, remotePath string) ([]catalog.CloudDirItem, error) {
		listing, err := client.List(ctx, remotePath)
		if err != nil {
			return nil, err
		}
		out := make([]catalog.CloudDirItem, len(listing.Files))
		for i, f := range listing.Files {
			out[i] = catalog.CloudDirItem{Name: f.Name, IsDirectory: f.IsDirectory}
		}
		return out, nil
	}
}

func uniqueMatchedFolders(matched []mal.MatchedAnime) []string {
	seen := make(map[string]struct{}, len(matched))
	out := make([]string, 0, len(matched))
	for _, m := range matched {
		f := strings.Trim(strings.TrimSpace(m.AnitsuFolder()), "/")
		if f == "" {
			continue
		}
		key := strings.ToLower(f)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, f)
	}
	return out
}

// matchingEntries is what titles are recognised by: the catalog, and the
// folders on Anitsu that aren't in it yet.
func matchingEntries(ctx context.Context, forceRefresh bool) []catalog.Entry {
	entries, _ := loadCatalog(ctx, forceRefresh)
	var listFn catalog.CloudListFunc
	if client, _, err := requireClient(ctx); err == nil && client != nil {
		listFn = anitsuCloudListFunc(client)
	}
	cloud, _ := catalog.FetchCloudFolders(tellingWaits(ctx), forceRefresh, listFn)
	return catalog.MergeEntries(entries, cloud)
}

func loadMatchedMAL(ctx context.Context, statusRaw, sortBy string, availableOnly, forceRefresh, resolveRelations bool) ([]mal.MatchedAnime, error) {
	status, err := mal.ParseStatus(statusRaw)
	if err != nil {
		return nil, err
	}
	mc, _, err := requireMALClient()
	if err != nil {
		return nil, err
	}
	items, err := mc.GetUserAnimeList(ctx, status, sortBy)
	if err != nil {
		return nil, err
	}
	allEntries := matchingEntries(ctx, forceRefresh)

	rels := mal.LoadRelationsCache()
	matched := mal.MatchAgainstCatalogWithRelations(items, allEntries, rels)
	if resolveRelations {
		if updatedRels, changed := mal.ResolveMissingRelations(ctx, mc, matched, 30); changed {
			matched = mal.MatchAgainstCatalogWithRelations(items, allEntries, updatedRels)
		}
	}
	if !availableOnly {
		return matched, nil
	}
	filtered := make([]mal.MatchedAnime, 0, len(matched))
	for _, m := range matched {
		if m.AvailableInAnitsu() {
			filtered = append(filtered, m)
		}
	}
	return filtered, nil
}

func newMALListCmd() *cobra.Command {
	var (
		status        string
		sortBy        string
		availableOnly bool
		unmatchedOnly bool
		noRelations   bool
		forceRefresh  bool
		limit         int
		asJSON        bool
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: i18n.T("List the anime of your MAL account, matched with Anitsu's"),
		RunE: func(cmd *cobra.Command, args []string) error {
			matched, err := loadMatchedMAL(cmd.Context(), status, sortBy, availableOnly, forceRefresh, !noRelations)
			if err != nil {
				return err
			}
			counts := make(map[string]int, len(mal.EditableStatuses))
			availCount := 0
			for _, m := range matched {
				counts[m.Item.ListStatus.Status]++
				if m.AvailableInAnitsu() {
					availCount++
				}
			}
			viewList := matched
			if unmatchedOnly && !availableOnly {
				viewList = make([]mal.MatchedAnime, 0, len(matched)-availCount)
				for _, m := range matched {
					if !m.AvailableInAnitsu() {
						viewList = append(viewList, m)
					}
				}
			}
			if asJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(viewList)
			}
			i18n.Printf("MAL [%s]: %d anime (%d available on Anitsu)\n",
				mal.StatusLabel(status), len(matched), availCount)
			if status == "all" || status == "" {
				i18n.Printf("  Watching: %d | Plan to Watch: %d | Completed: %d | On Hold: %d | Dropped: %d\n",
					counts[mal.StatusWatching], counts[mal.StatusPlanToWatch], counts[mal.StatusCompleted],
					counts[mal.StatusOnHold], counts[mal.StatusDropped])
			}
			for i, m := range viewList {
				if limit > 0 && i >= limit {
					i18n.Printf("... (showing %d of %d; use --limit 0 for all)\n", limit, len(viewList))
					break
				}
				it := m.Item
				avail := "—"
				if m.AvailableInAnitsu() {
					avail = "✓"
				}
				epStr := fmt.Sprintf("%d/?", it.ListStatus.NumEpisodesWatched)
				if it.Node.NumEpisodes > 0 {
					epStr = fmt.Sprintf("%d/%d", it.ListStatus.NumEpisodesWatched, it.Node.NumEpisodes)
				}
				scStr := ""
				if it.ListStatus.Score > 0 {
					scStr = fmt.Sprintf(" ★%d", it.ListStatus.Score)
				}
				fmt.Printf("%3d. [%s] %s (%s • %s%s) [MAL:%d]\n",
					i+1, avail, it.Node.Title, mal.StatusShortTag(it.ListStatus.Status), epStr, scStr, it.Node.ID)
				if m.AvailableInAnitsu() {
					extra := ""
					if m.IsFranchiseMatch() {
						extra = i18n.T(" (folder of the franchise)")
					}
					fmt.Printf("     %s%s\n", m.AnitsuFolder(), extra)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&status, "status", "s", "all", i18n.T("Filter by status (all, watching, plan_to_watch, completed, on_hold, dropped)"))
	cmd.Flags().StringVar(&sortBy, "sort", "list_updated_at", i18n.T("MAL order (list_updated_at, list_score, anime_title, anime_start_date)"))
	cmd.Flags().BoolVarP(&availableOnly, "available-only", "a", false, i18n.T("Show only anime found on Anitsu"))
	cmd.Flags().BoolVar(&unmatchedOnly, "unmatched", false, i18n.T("Show only anime not found on Anitsu yet"))
	cmd.Flags().BoolVar(&noRelations, "no-relations", false, i18n.T("Don't ask MAL for relations to link sequels/specials"))
	cmd.Flags().BoolVar(&forceRefresh, "refresh", false, i18n.T("Fetch the catalog and the folder index of the Anitsu cloud again"))
	cmd.Flags().IntVar(&limit, "limit", 50, i18n.T("How many items to show at most (0 = all)"))
	cmd.Flags().BoolVar(&asJSON, "json", false, i18n.T("Show as JSON"))
	return cmd
}

func newMALExportCmd() *cobra.Command {
	var status string
	cmd := &cobra.Command{
		Use:   i18n.T("export <list-name-or-file>"),
		Short: i18n.T("Export the anime of your MAL list that Anitsu has to an aniCLI download list"),
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			matched, err := loadMatchedMAL(cmd.Context(), status, "anime_title", true, false, true)
			if err != nil {
				return err
			}
			folders := uniqueMatchedFolders(matched)
			if len(folders) == 0 {
				return i18n.Errorf("no anime of MAL [%s] was found on Anitsu", mal.StatusLabel(status))
			}
			savedPath, err := lists.Save(args[0], folders)
			if err != nil {
				return err
			}
			i18n.Printf("Exported %d folder(s) of MAL [%s] to %s.\n", len(folders), mal.StatusLabel(status), savedPath)
			return nil
		},
	}
	cmd.Flags().StringVarP(&status, "status", "s", "plan_to_watch", i18n.T("MAL status to export (plan_to_watch, watching, completed, on_hold, dropped, all)"))
	return cmd
}

func newMALDownloadCmd() *cobra.Command {
	var (
		status      string
		outDir      string
		threads     int
		concurrency int
		force       bool
		whatFits    bool
		extras      cliExtrasFlags
		reencFlags  cliReencodeFlags
	)
	cmd := &cobra.Command{
		Use:   "download",
		Short: i18n.T("Download all the anime of a status of your MAL list that Anitsu has"),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, settings, err := requireClient(ctx)
			if err != nil {
				return err
			}
			matched, err := loadMatchedMAL(ctx, status, "anime_title", true, false, true)
			if err != nil {
				return err
			}
			targets := uniqueMatchedFolders(matched)
			if len(targets) == 0 {
				return i18n.Errorf("no anime of MAL [%s] is available on Anitsu", mal.StatusLabel(status))
			}
			i18n.Fprintf(os.Stderr, "MAL [%s]: %d anime found on Anitsu. Mapping files...\n",
				mal.StatusLabel(status), len(targets))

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

			files, err := client.ResolveTargets(tellingWaits(ctx), targets, func(n int) {
				i18n.Fprintf(os.Stderr, "Items found: %d", n)
			})
			fmt.Fprintln(os.Stderr)
			if err != nil {
				return err
			}
			var catEntries []catalog.Entry
			if includeCovers || includeOST {
				catEntries, _ = loadCatalog(ctx, false)
			}
			status := newStatusLine(os.Stderr)
			plan := transfer.BuildPlanWithExtras(ctx, files, transfer.PlanExtrasOptions{
				Client:        client,
				Catalog:       catEntries,
				IncludeCovers: includeCovers,
				IncludeOST:    includeOST,
				OnStatus:      status.Set,
				OnMissing:     warnOfOST(status),
			})
			status.Clear()
			renderer := NewProgressRenderer(os.Stderr)
			tracker := transfer.NewTracker("MAL Download", renderer.Update)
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
	cmd.Flags().StringVarP(&status, "status", "s", "plan_to_watch", i18n.T("MAL status to download (plan_to_watch, watching, completed, ...)"))
	cmd.Flags().StringVarP(&outDir, "out", "o", "", i18n.T("Local destination directory"))
	extras.register(cmd)
	reencFlags.register(cmd)
	cmd.Flags().IntVarP(&threads, "threads", "t", 0, i18n.T("HTTP Range threads per file"))
	cmd.Flags().IntVarP(&concurrency, "concurrency", "c", 0, i18n.T("Files at the same time"))
	cmd.Flags().BoolVar(&force, "force", false, i18n.T("Overwrite those that exist"))
	cmd.Flags().BoolVar(&whatFits, "what-fits", false, i18n.T(whatFitsUsage))
	return cmd
}

func newMALStreamCmd() *cobra.Command {
	var (
		status         string
		perEntry       bool
		containerName  string
		remoteDir      string
		threads        int
		ramMB          int
		driveChunkSize string
		askPassword    bool
		passwordStdin  bool
		ifExists       ifExistsFlags
		flat           bool
		extras         cliExtrasFlags
		reencFlags     cliReencodeFlags
	)
	cmd := &cobra.Command{
		Use:   "stream",
		Short: i18n.T("Stream anime of your MAL list directly to Google Drive (.tar.enc with rclone)"),
		RunE: func(cmd *cobra.Command, args []string) error {
			policy, err := ifExists.resolve(cmd)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			client, settings, err := requireClient(ctx)
			if err != nil {
				return err
			}
			remoteChosen := strings.TrimSpace(remoteDir) != ""
			if !remoteChosen {
				remoteDir = settings.DefaultRemote
			}
			if strings.TrimSpace(remoteDir) == "" {
				return i18n.Error("set `--remote`, or `anicli config set default_remote gdrive:folder`")
			}
			pass, err := config.ResolvePassword(settings, config.PasswordOptions{
				AskInteractive: askPassword,
				FromStdin:      passwordStdin,
				PromptLabel:    i18n.T("Password of the container (.tar.enc)"),
			})
			if err != nil {
				return err
			}
			matched, err := loadMatchedMAL(ctx, status, "anime_title", true, false, true)
			if err != nil {
				return err
			}
			targets := uniqueMatchedFolders(matched)
			if len(targets) == 0 {
				return i18n.Errorf("no anime of MAL [%s] is available on Anitsu", mal.StatusLabel(status))
			}

			if threads <= 0 {
				threads = settings.Threads
			}
			if ramMB <= 0 {
				ramMB = settings.RAMBufferMB
			}
			if driveChunkSize == "" {
				driveChunkSize = settings.DriveChunkSize
			}
			includeCovers, includeOST := extras.resolve(cmd, settings)
			reenc := reencFlags.resolve(cmd, settings)
			var catEntries []catalog.Entry
			if includeCovers || includeOST {
				catEntries, _ = loadCatalog(ctx, false)
			}

			var batches [][]string
			if perEntry && len(targets) > 1 {
				for _, t := range targets {
					batches = append(batches, []string{t})
				}
			} else {
				batches = [][]string{targets}
			}

			for idx, batch := range batches {
				i18n.Fprintf(os.Stderr, "\n[%d/%d] Mapping: %s\n", idx+1, len(batches), batch[0])
				files, err := client.ResolveTargets(tellingWaits(ctx), batch, nil)
				if err != nil {
					return err
				}
				if len(files) == 0 {
					continue
				}
				status := newStatusLine(os.Stderr)
				plan := transfer.BuildPlanWithExtras(ctx, files, transfer.PlanExtrasOptions{
					Client:        client,
					Catalog:       catEntries,
					IncludeCovers: includeCovers,
					IncludeOST:    includeOST,
					OnStatus:      status.Set,
					OnMissing:     warnOfOST(status),
				})
				status.Clear()
				cName := containerName
				if perEntry && len(batches) > 1 {
					cName = ""
				}
				finalName := paths.ContainerFilename(cName, plan.DefaultContainerName())
				renderer := NewProgressRenderer(os.Stderr)
				tracker := transfer.NewTracker(finalName, renderer.Update)
				res, err := archive.Upload(ctx, client, plan, transfer.StreamOptions{
					RemoteDir:      remoteDir,
					RemoteChosen:   remoteChosen,
					ContainerName:  cName,
					Flat:           flat,
					Password:       pass,
					Threads:        threads,
					ChunkSizeMB:    settings.ChunkSizeMB,
					RAMBufferMB:    ramMB,
					DriveChunkSize: driveChunkSize,
					RcloneBin:      settings.RcloneBin,
					RcloneFlags:    settings.RcloneFlags,
					Reencode:       reenc,
					Tracker:        tracker,
				}, policy)
				renderer.Finish(tracker.Snapshot())
				if err != nil {
					return err
				}
				printUpload(res)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&status, "status", "s", "plan_to_watch", i18n.T("MAL status to stream"))
	cmd.Flags().BoolVar(&perEntry, "per-entry", true, i18n.T("A separate .tar.enc container per anime (use --per-entry=false to combine them)"))
	cmd.Flags().StringVarP(&containerName, "container", "n", "", i18n.T("Container name (when combined)"))
	cmd.Flags().StringVarP(&remoteDir, "remote", "r", "", i18n.T("rclone destination (e.g. gdrive:Animes)"))
	extras.register(cmd)
	reencFlags.register(cmd)
	cmd.Flags().IntVarP(&threads, "threads", "t", 0, i18n.T("HTTP Range threads"))
	cmd.Flags().IntVar(&ramMB, "ram-mb", 0, i18n.T("RAM limit in MiB"))
	cmd.Flags().StringVar(&driveChunkSize, "drive-chunk-size", "", i18n.T("Google Drive chunk"))
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, i18n.T("Ask for a password"))
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, i18n.T("Read a password from stdin"))
	ifExists.register(cmd)
	cmd.Flags().BoolVar(&flat, "flat", false, i18n.T("Send directly to the remote folder, without Anitsu's subfolder (0-9 / Letra X)"))
	return cmd
}

func resolveMALIDArg(ctx context.Context, arg string) (int64, string, error) {
	if id, err := strconv.ParseInt(strings.TrimSpace(arg), 10, 64); err == nil && id > 0 {
		return id, fmt.Sprintf("MAL #%d", id), nil
	}
	entries, err := loadCatalog(ctx, false)
	if err == nil {
		// Try exact folder match first
		clean := strings.ToLower(strings.Trim(arg, "/"))
		for _, e := range entries {
			if e.MALID > 0 && strings.ToLower(strings.Trim(e.Folder(), "/")) == clean {
				return e.MALID, e.Title, nil
			}
		}
		hits := catalog.Search(entries, arg)
		for _, h := range hits {
			if h.MALID > 0 {
				return h.MALID, h.Title, nil
			}
		}
	}
	return 0, "", i18n.Errorf("couldn't find the MAL ID of %q (give the number of the MAL ID, or update the catalog with `anicli catalog --refresh`)", arg)
}

func newMALUpdateCmd() *cobra.Command {
	var (
		status   string
		score    int
		episodes int
	)
	cmd := &cobra.Command{
		Use:   i18n.T("update <mal-id-or-title>"),
		Short: i18n.T("Update the status, score (0–10) or watched episodes on MyAnimeList"),
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			mc, _, err := requireMALClient()
			if err != nil {
				return err
			}
			malID, label, err := resolveMALIDArg(ctx, args[0])
			if err != nil {
				return err
			}
			var input mal.UpdateInput
			if cmd.Flags().Changed("status") {
				parsed, err := mal.ParseStatus(status)
				if err != nil || parsed == "" {
					return i18n.Errorf("invalid status: %q", status)
				}
				input.Status = parsed
			}
			if cmd.Flags().Changed("score") {
				input.Score = &score
			}
			if cmd.Flags().Changed("episodes") {
				input.EpisodesWatched = &episodes
			}
			st, err := mc.UpdateAnimeStatus(ctx, malID, input)
			if err != nil {
				return err
			}
			i18n.Printf("MAL updated (%s • #%d): %s | ★%d | %d ep(s)\n",
				label, malID, mal.StatusLabel(st.Status), st.Score, st.NumEpisodesWatched)
			return nil
		},
	}
	cmd.Flags().StringVarP(&status, "status", "s", "", i18n.T("New status (watching, plan_to_watch, completed, on_hold, dropped)"))
	cmd.Flags().IntVar(&score, "score", 0, i18n.T("Score from 0 to 10"))
	cmd.Flags().IntVarP(&episodes, "episodes", "e", 0, i18n.T("Episodes watched"))
	return cmd
}

func newMALDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   i18n.T("delete <mal-id-or-title>"),
		Short: i18n.T("Remove an anime from your MyAnimeList list"),
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			mc, _, err := requireMALClient()
			if err != nil {
				return err
			}
			malID, label, err := resolveMALIDArg(ctx, args[0])
			if err != nil {
				return err
			}
			if err := mc.DeleteAnimeStatus(ctx, malID); err != nil {
				return err
			}
			i18n.Printf("Removed from your MAL list: %s (#%d).\n", label, malID)
			return nil
		},
	}
}
